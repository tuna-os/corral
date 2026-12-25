package vdi

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// hasMarks reports whether annotations keep both autoscalers from a node.
func hasMarks(annotations simObject) bool {
	return annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false" && annotations["karpenter.sh/do-not-disrupt"] == "true"
}

func TestNodeMarks_NewAndRecycledMembersHaveThem(t *testing.T) {
	s := newSim(t, 1)
	s.addVM("golden", nil, nil)
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 2, Ephemeral: true}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"desk-1", "desk-2"} {
		if !hasMarks(templateMarks(s.objects["vm/"+m])) {
			t.Errorf("new member %s has no marks", m)
		}
		if s.vmis[m] != nil {
			t.Errorf("free member %s runs, so it holds a node", m)
		}
	}
	member, err := Claim(simNS, "desk", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !hasMarks(s.vmis[member].marks) {
		t.Errorf("%s runs without the marks", member)
	}
	uid := meta(s.objects["vm/"+member])["uid"]
	if err := Release(simNS, member, "alice"); err != nil {
		t.Fatal(err)
	}
	if vm := s.objects["vm/"+member]; meta(vm)["uid"] == uid || !hasMarks(templateMarks(vm)) {
		t.Errorf("%s was not made again with the marks", member)
	}
	if s.vmis[member] != nil {
		t.Errorf("%s still runs after its release", member)
	}
	// A pool update makes free members again.
	s.addVM("golden2", nil, nil)
	if done, err := UpdatePool(simNS, "desk", "golden2"); err != nil || len(done.Renewed) != 2 {
		t.Fatalf("update = %+v, %v", done, err)
	}
	for _, m := range []string{"desk-1", "desk-2"} {
		if !hasMarks(templateMarks(s.objects["vm/"+m])) {
			t.Errorf("updated member %s has no marks", m)
		}
	}
}

// Members of an older release have no marks. A claim and a start write them, in
// each kind of pool.
func TestNodeMarks_OlderMembersGetThemAtTheNextStart(t *testing.T) {
	for _, home := range []string{"", homeSettings} {
		s := newSim(t, 2)
		s.addPool("desk", 2, false, home)
		member, err := Claim(simNS, "desk", "alice")
		if err != nil {
			t.Fatal(err)
		}
		if !hasMarks(s.vmis[member].marks) {
			t.Errorf("home %q: %s runs without the marks after a claim", home, member)
		}

		// Claimed before the upgrade, then switched off.
		delete(templateOf(s.objects["vm/"+member]), "metadata")
		delete(s.vmis, member)
		c, _, err := KubeCluster().GetClaim(MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: member})
		if err != nil {
			t.Fatal(err)
		}
		if err := KubeCluster().StartMember(c); err != nil {
			t.Fatal(err)
		}
		if !hasMarks(s.vmis[member].marks) {
			t.Errorf("home %q: %s runs without the marks after a start", home, member)
		}
	}
}

func templateOf(vm simObject) simObject { return vm["spec"].(simObject)["template"].(simObject) }

// The marks are no reason to restart a desktop or to make one again.
func TestNodeMarks_DisturbNobody(t *testing.T) {
	s := newSim(t, 3)
	s.addPool("desk", 2, true, "")
	if err := s.power("start", "desk-1"); err != nil {
		t.Fatal(err)
	}
	if err := labelMember(simNS, "desk-1", "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	vmi, uid := s.vmis["desk-1"], meta(s.objects["vm/desk-2"])["uid"]
	if m, err := Claim(simNS, "desk", "alice"); err != nil || m != "desk-1" {
		t.Fatalf("claim = %q, %v", m, err)
	}
	if s.vmis["desk-1"] != vmi || vmi.stopping != 0 {
		t.Error("the marks restarted a desktop in use")
	}
	if !hasMarks(templateMarks(s.objects["vm/desk-1"])) {
		t.Error("the running desktop has no marks for its next start")
	}
	done, err := UpdatePool(simNS, "desk", "golden")
	if err != nil || !slices.Equal(done.Current, []string{"desk-1", "desk-2"}) {
		t.Errorf("one member has the marks and one does not, update = %+v, %v; want both current", done, err)
	}
	if meta(s.objects["vm/desk-2"])["uid"] != uid {
		t.Error("the update made a current member again")
	}
}

func TestNodeMarks_FailureDoesNotKeepADesktopFromStarting(t *testing.T) {
	s := newSim(t, 4)
	s.addPool("desk", 1, false, "")
	s.inject = func(_ int, cmd string) simFault {
		if strings.Contains(cmd, annoSafeToEvict) {
			return simFailBefore
		}
		return simOK
	}
	if m, err := Claim(simNS, "desk", "alice"); err != nil || s.vmis[m] == nil {
		t.Fatalf("claim = %q, %v", m, err)
	}
}

func TestNodeMarks_CTMembers(t *testing.T) {
	fake := withCTFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "pvc", "desk-1-data", "-n", "vdi", "--ignore-not-found", "-o", "json"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "", nil)
	// The spec of a member that an older release made.
	fake.AddPrefixResponse("kubectl get pvc desk-2-data", `{"image":"debian","cpu":1,"mem":"512Mi"}`, nil)
	if err := (kubeCTCluster{}).CreateMember(deskSpec(2), "desk-1"); err != nil {
		t.Fatal(err)
	}
	if err := (kubeCTCluster{}).StartMember("vdi", "desk-2"); err != nil {
		t.Fatal(err)
	}
	pods := map[any]bool{}
	for _, c := range fake.Calls() {
		var obj simObject
		if c.Args[0] != "apply" {
			continue
		}
		if err := json.Unmarshal([]byte(c.Stdin), &obj); err != nil {
			t.Fatal(err)
		}
		if marked := hasMarks(sub(meta(obj), "annotations")); obj["kind"] == "Pod" {
			pods[meta(obj)["name"]] = marked
		} else if marked {
			t.Errorf("the %v has the marks of a pod", obj["kind"])
		}
	}
	if !pods["desk-1"] || !pods["desk-2"] {
		t.Errorf("pods with the marks: %v", pods)
	}
}

func TestMemberState_WaitsForANode(t *testing.T) {
	const says = "0/1 nodes are available: 1 Insufficient memory."
	condition := func(reason, message string) string {
		return `[{"type":"Ready","status":"False","reason":"GuestNotRunning","message":"x"},{"type":"PodScheduled","status":"False","reason":"` + reason + `","message":"` + message + `"}]`
	}
	for name, tc := range map[string]struct{ phase, conditions, want string }{
		"no room":                       {"ErrorUnschedulable", condition("Unschedulable", says), says},
		"another reason":                {"ErrorUnschedulable", condition("SchedulerError", says), ""},
		"no message":                    {"ErrorUnschedulable", condition("Unschedulable", ""), ""},
		"no condition":                  {"ErrorUnschedulable", `[]`, ""},
		"stopped, the condition stayed": {"Stopped", condition("Unschedulable", says), ""},
		"the disk is missing":           {"ErrorPvcNotFound", condition("Unschedulable", says), ""},
	} {
		fake := withFake(t)
		fake.AddResponseKV("kubectl", []string{"get", "vm", "desk-1", "-n", "vdi", "-o", "json"},
			`{"status":{"printableStatus":"`+tc.phase+`","conditions":`+tc.conditions+`}}`, nil)
		s, err := KubeCluster().MemberState(MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: "desk-1"}, Pool: "desk"})
		if err != nil || s.Unschedulable != tc.want || s.Phase != tc.phase || s.Running {
			t.Errorf("%s: state = %+v, %v; want the message %q", name, s, err, tc.want)
		}
	}
}

func TestMemberState_CTWaitsForANode(t *testing.T) {
	withFake(t)
	f := newFakeCT(t)
	applyAndReconcile(t, deskSpec(1))
	f.member("desk-1").PodPhase, f.member("desk-1").Unschedulable = "Pending", "Insufficient cpu"
	c := MemberClaim{Member: MemberRef{Kind: PoolKindCT, Namespace: "vdi", Name: "desk-1"}, Pool: "desk"}
	if s, err := KubeCluster().MemberState(c); err != nil || s.Unschedulable != "Insufficient cpu" {
		t.Fatalf("state = %+v, %v", s, err)
	}
	f.member("desk-1").PodPhase = "" // stopped
	if s, err := KubeCluster().MemberState(c); err != nil || s.Unschedulable != "" {
		t.Fatalf("state of a stopped member = %+v, %v", s, err)
	}
}

func TestNotRunning_WaitingDesktopIsNotToldToStart(t *testing.T) {
	err := notRunning(MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: "desk-1"}, MemberState{Phase: vmUnschedulable, Unschedulable: "node-7 is full"})
	if !errors.Is(err, ErrNotRunning) || strings.Contains(err.Error(), "start it") || strings.Contains(err.Error(), "node-7") {
		t.Fatalf("error = %v", err)
	}
}
