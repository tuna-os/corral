package vdi

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/shell"
)

type simVM struct {
	labels, annotations map[string]string
	status              string
}

// sim is a cluster with state: the VMs and Leases that the commands change.
type sim struct {
	vms        map[string]*simVM
	leases     map[string]*lease
	clonedFrom map[string]string // VM → the golden VM of its last clone
	deleted    []string
	failClone  map[string]bool
	failLabel  map[string]bool // the clone works, its pool label does not
	cloneTakes time.Duration   // how long until a clone shows its VM
	pending    map[string]time.Time
	onClone    func(string) // runs once, while the clone of a VM is in flight
	onGetVM    func(string) // runs once, after a VM was read
	onList     func()       // runs once, after the VMs were listed
	onReplace  func(string) // runs once, before a Lease is written
	onDelete   func(string) // runs once, before a Lease is deleted
	clones     int
	version    int
}

// newSim is an ephemeral pool "devpool" of free, stopped members.
func newSim(t *testing.T, members ...string) *sim {
	t.Helper()
	s := &sim{vms: map[string]*simVM{}, leases: map[string]*lease{}, clonedFrom: map[string]string{}, failClone: map[string]bool{},
		failLabel: map[string]bool{}, pending: map[string]time.Time{}}
	for _, m := range members {
		s.vms[m] = &simVM{status: "Stopped",
			labels:      map[string]string{labelPool: "devpool", labelMode: PoolModeEphemeral},
			annotations: map[string]string{annoGolden: "golden"}}
	}
	SetRunner(s)
	timeout, poll := poolCloneTimeout, clonePollInterval
	poolCloneTimeout, clonePollInterval = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		SetRunner(shell.Real{})
		poolCloneTimeout, clonePollInterval = timeout, poll
	})
	return s
}

func (s *sim) hold(member, holder, label string) {
	l := &lease{}
	l.Metadata.Name, l.Metadata.ResourceVersion = leaseName(member), "1"
	l.Metadata.Labels = map[string]string{labelPool: "devpool", label: member}
	l.Spec.HolderIdentity, l.Spec.AcquireTime = holder, leaseTime(time.Now())
	l.Spec.RenewTime, l.Spec.LeaseDurationSeconds = l.Spec.AcquireTime, 3600
	s.leases[l.Metadata.Name] = l
}

// claim is what claimVM leaves behind.
func (s *sim) claim(member, user string) {
	s.hold(member, user, labelVDIMember)
	s.vms[member].labels[labelAssignedTo] = user
	s.vms[member].annotations[annoAssignedTo] = user
}

func (s *sim) LookPath(name string) (string, error) { return "/fake/bin/" + name, nil }

func selected(labels map[string]string, selector string) bool {
	for _, want := range strings.Split(selector, ",") {
		if absent, ok := strings.CutPrefix(want, "!"); ok {
			if _, has := labels[absent]; has {
				return false
			}
			continue
		}
		k, v, exact := strings.Cut(want, "=")
		if got, ok := labels[k]; !ok || exact && got != v {
			return false
		}
	}
	return true
}

func (s *sim) vmObject(name string) map[string]any {
	v := s.vms[name]
	return map[string]any{
		"metadata": map[string]any{"name": name, "labels": v.labels, "annotations": v.annotations},
		"status":   map[string]any{"printableStatus": v.status},
	}
}

func (s *sim) Run(_ string, args ...string) ([]byte, error) {
	all := strings.Join(args, " ")
	selector := ""
	if i := slices.Index(args, "-l"); i >= 0 {
		selector = args[i+1]
	}
	switch {
	case strings.HasPrefix(all, "get vm -"):
		items := []any{}
		for _, name := range slices.Sorted(maps.Keys(s.vms)) {
			if selected(s.vms[name].labels, selector) {
				items = append(items, s.vmObject(name))
			}
		}
		out, err := json.Marshal(map[string]any{"items": items})
		if hook := s.onList; hook != nil {
			s.onList = nil
			hook()
		}
		return out, err
	case strings.HasPrefix(all, "get vm "):
		name := args[2]
		if at, ok := s.pending[name]; ok && time.Now().After(at) {
			delete(s.pending, name)
			s.vms[name] = &simVM{status: "Stopped", labels: map[string]string{}, annotations: map[string]string{}}
		}
		var out []byte
		var err error
		switch {
		case s.vms[name] == nil && !strings.Contains(all, "--ignore-not-found"):
			err = errors.New("not found")
		case s.vms[name] != nil:
			out, err = json.Marshal(s.vmObject(name))
		}
		if hook := s.onGetVM; hook != nil && strings.Contains(all, "--ignore-not-found") {
			s.onGetVM = nil
			hook(name)
		}
		return out, err
	case strings.HasPrefix(all, "get vmclone"):
		if s.failClone[strings.TrimPrefix(selector, "corral.dev/vm=")] {
			return []byte("Failed"), nil
		}
	case strings.HasPrefix(all, "get lease -"):
		items := []*lease{}
		for _, name := range slices.Sorted(maps.Keys(s.leases)) {
			if selected(s.leases[name].Metadata.Labels, selector) {
				items = append(items, s.leases[name])
			}
		}
		if strings.Contains(all, "jsonpath=") {
			return nil, nil
		}
		return json.Marshal(map[string]any{"items": items})
	case strings.HasPrefix(all, "get lease "):
		if l := s.leases[args[2]]; l != nil {
			return json.Marshal(l)
		}
		if !strings.Contains(all, "--ignore-not-found") {
			return nil, errors.New("not found")
		}
	case strings.HasPrefix(all, "delete vm "):
		if s.vms[args[2]] != nil {
			delete(s.vms, args[2])
			s.deleted = append(s.deleted, args[2])
		}
	case strings.HasPrefix(all, "delete lease "):
		for name, l := range s.leases {
			if selected(l.Metadata.Labels, selector) {
				delete(s.leases, name)
			}
		}
	case strings.HasPrefix(all, "label vm "), strings.HasPrefix(all, "annotate vm "):
		v := s.vms[args[2]]
		if v == nil || s.failLabel[args[2]] && strings.Contains(all, labelPool+"=") {
			return nil, errors.New("not found")
		}
		m := v.labels
		if args[0] == "annotate" {
			m = v.annotations
		}
		for _, a := range args[5:] {
			if k, val, ok := strings.Cut(a, "="); ok {
				m[k] = val
			} else {
				delete(m, strings.TrimSuffix(a, "-"))
			}
		}
	}
	return nil, nil
}

func (s *sim) RunStdin(stdin, _ string, args ...string) ([]byte, error) {
	switch all := strings.Join(args, " "); {
	case all == "apply -f -":
		var c struct {
			Spec struct{ Source, Target struct{ Name string } }
		}
		if err := json.Unmarshal([]byte(stdin), &c); err != nil {
			return nil, err
		}
		name := c.Spec.Target.Name
		s.clones++
		if hook := s.onClone; hook != nil {
			s.onClone = nil
			hook(name)
		}
		switch {
		case s.failClone[name]:
		case s.cloneTakes > 0:
			s.pending[name] = time.Now().Add(s.cloneTakes)
			s.clonedFrom[name] = c.Spec.Source.Name
		default:
			s.vms[name] = &simVM{status: "Stopped", labels: map[string]string{}, annotations: map[string]string{}}
			s.clonedFrom[name] = c.Spec.Source.Name
		}
	case all == "create -f -", all == "replace -f -":
		l := &lease{}
		if err := json.Unmarshal([]byte(stdin), l); err != nil {
			return nil, err
		}
		if hook := s.onReplace; hook != nil && args[0] == "replace" {
			s.onReplace = nil
			hook(l.Metadata.Name)
		}
		old := s.leases[l.Metadata.Name]
		if args[0] == "create" && old != nil {
			return nil, errors.New("already exists")
		}
		if args[0] == "replace" && (old == nil || old.Metadata.ResourceVersion != l.Metadata.ResourceVersion) {
			return nil, errors.New("conflict")
		}
		s.version++
		l.Metadata.ResourceVersion = "v" + strconv.Itoa(s.version)
		s.leases[l.Metadata.Name] = l
	case strings.HasPrefix(all, "delete --raw"):
		name := args[2][strings.LastIndex(args[2], "/")+1:]
		if hook := s.onDelete; hook != nil {
			s.onDelete = nil
			hook(name)
		}
		if l := s.leases[name]; l != nil {
			if !strings.Contains(stdin, `"resourceVersion":"`+l.Metadata.ResourceVersion+`"`) {
				return nil, errors.New("conflict")
			}
			delete(s.leases, name)
		}
	}
	return nil, nil
}

func repoint(t *testing.T) error {
	t.Helper()
	if err := CheckRepoint("corral-vms", "devpool"); err != nil {
		t.Fatalf("CheckRepoint: %v", err)
	}
	return RepointPool("corral-vms", "devpool", "golden-2")
}

// wantNew checks that a member is free and was made again from golden-2.
func (s *sim) wantNew(t *testing.T, member string) {
	t.Helper()
	s.wantFrom(t, member, "golden-2")
}

func (s *sim) wantFrom(t *testing.T, member, golden string) {
	t.Helper()
	v := s.vms[member]
	if v == nil || s.clonedFrom[member] != golden || v.annotations[annoGolden] != golden || v.labels[labelPool] != "devpool" {
		t.Errorf("%s: cloned from %q, VM %+v; want a member from %s", member, s.clonedFrom[member], v, golden)
	}
	if l := s.leases[leaseName(member)]; l != nil {
		t.Errorf("%s: still held by %q", member, l.Spec.HolderIdentity)
	}
}

func TestRepointPool_RecreatesEveryFreeMember(t *testing.T) {
	for _, status := range []string{"Stopped", "Running", "CrashLoopBackOff"} {
		t.Run(status, func(t *testing.T) {
			s := newSim(t, "devpool-1")
			s.vms["devpool-1"].status = status
			if err := repoint(t); err != nil {
				t.Fatal(err)
			}
			s.wantNew(t, "devpool-1")
		})
	}
}

func TestRepointPool_KeepsClaimedMembers(t *testing.T) {
	s := newSim(t, "devpool-1", "devpool-2", "devpool-3")
	s.claim("devpool-1", "alice")
	s.claim("devpool-2", "bob")
	delete(s.leases, leaseName("devpool-2")) // a Phase 1 claim has no Lease
	if err := repoint(t); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.deleted, []string{"devpool-3"}) {
		t.Errorf("deleted %v, want only devpool-3", s.deleted)
	}
	// alice's release, later, uses the new template, with one clone.
	s.vms["devpool-1"].annotations[annoGolden] = "golden" // an older release wrote it late
	before := s.clones
	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
	s.wantNew(t, "devpool-1")
	if got := s.clones - before; got != 1 {
		t.Errorf("the release cloned %d times, want once", got)
	}
}

func TestRepointPool_ReportsFreeMembersHeldByOthers(t *testing.T) {
	for label, holder := range map[string]string{labelReserved: "bootc-vdi", labelVDIMember: "carol"} {
		t.Run(holder, func(t *testing.T) {
			s := newSim(t, "devpool-1", "devpool-2")
			s.hold("devpool-1", holder, label) // the member has no claim labels
			s.leases[leaseName("devpool-1")].Spec.RenewTime = "2000-01-01T00:00:00.000000Z"
			err := repoint(t)
			if err == nil || !strings.Contains(err.Error(), "devpool-1") || !strings.Contains(err.Error(), holder) {
				t.Errorf("err = %v, want it to name devpool-1 and %s", err, holder)
			}
			if a := s.leases[leaseName("devpool-1")].Metadata.Annotations; label == labelReserved && len(a) != 0 {
				t.Errorf("the update wrote %v on another program's Lease", a)
			}
			if !slices.Equal(s.deleted, []string{"devpool-2"}) {
				t.Errorf("deleted %v, want only devpool-2", s.deleted)
			}
		})
	}
}

func TestRepointPool_SecondRunRecoversAFailedClone(t *testing.T) {
	for _, members := range [][]string{{"devpool-1"}, {"devpool-1", "devpool-2"}} {
		s := newSim(t, members...)
		s.failClone["devpool-1"] = true
		if err := repoint(t); err == nil || !strings.Contains(err.Error(), "devpool-1") {
			t.Fatalf("err = %v, want the failed clone of devpool-1", err)
		}
		if len(members) > 1 {
			s.wantNew(t, "devpool-2") // one failure does not stop the others
		}
		s.failClone["devpool-1"] = false
		// The second run builds another template, and the member gets that one.
		if err := RepointPool("corral-vms", "devpool", "golden-3"); err != nil {
			t.Fatal(err)
		}
		s.wantFrom(t, "devpool-1", "golden-3")
	}
}

// A release that runs during the update ends with the new template.
func TestRepointPool_ReleaseInFlight(t *testing.T) {
	for _, when := range []string{"before the Lease is marked", "during the clone"} {
		t.Run(when, func(t *testing.T) {
			s := newSim(t, "devpool-1")
			s.claim("devpool-1", "alice")
			update := func(string) {
				if err := RepointPool("corral-vms", "devpool", "golden-2"); err != nil {
					t.Errorf("update: %v", err)
				}
			}
			if when == "during the clone" {
				s.onClone = update
			} else {
				s.onGetVM = update
			}
			if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
				t.Fatal(err)
			}
			s.wantNew(t, "devpool-1")
		})
	}
}

// A user can claim a free member before the update gets to it.
func TestRepointPool_ClaimDuringTheUpdate(t *testing.T) {
	s := newSim(t, "devpool-1", "devpool-2")
	s.onClone = func(string) {
		s.claim("devpool-2", "alice")
		s.vms["devpool-2"].annotations[annoGolden] = "golden" // an older release wrote it late
	}
	if err := repoint(t); err == nil || !strings.Contains(err.Error(), "devpool-2") {
		t.Errorf("err = %v, want it to name devpool-2", err)
	}
	if err := Release("corral-vms", "devpool-2", "alice"); err != nil {
		t.Fatal(err)
	}
	s.wantNew(t, "devpool-2")
}

func TestUpdateHolder_IsReserved(t *testing.T) {
	s := newSim(t, "devpool-1")
	if _, err := Claim("corral-vms", "devpool", updateHolder); err == nil {
		t.Error("a user claimed with the identity of the update")
	}
	if err := checkActor(Actor{Identity: updateHolder}); !errors.Is(err, ErrForbidden) {
		t.Errorf("checkActor = %v, want ErrForbidden", err)
	}
	s.failClone["devpool-1"] = true
	_ = repoint(t)
	// The broker does not take the update's Lease for a session.
	claims, err := KubeCluster().Claims("corral-vms")
	if err != nil || len(claims) != 0 {
		t.Errorf("Claims = %v, %v; want none", claims, err)
	}
}

func TestDeletePool_RemovesWhatAFailedUpdateLeft(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.failClone["devpool-1"] = true
	_ = repoint(t)
	if err := DeletePool("corral-vms", "devpool"); err != nil {
		t.Fatal(err)
	}
	if len(s.leases) != 0 {
		t.Errorf("leases left: %v", slices.Collect(maps.Keys(s.leases)))
	}
}

func TestCheckRepoint(t *testing.T) {
	s := newSim(t)
	check := func(want string) {
		t.Helper()
		err := CheckRepoint("corral-vms", "devpool")
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("CheckRepoint = %v, want %q", err, want)
		}
	}
	check("pool not found")
	s.vms["devpool-1"] = &simVM{labels: map[string]string{labelPool: "devpool"}}
	check("persistent")
	s.hold("devpool-1", updateHolder, labelReserved)
	check("") // a failed recreate lost the mode label
	delete(s.leases, leaseName("devpool-1"))
	s.vms["devpool-1"].labels[labelMode] = PoolModeEphemeral
	check("")
}

// Claims end with their pool: a later pool of the same name must not take its
// members for ephemeral ones and delete their disks.
func TestDeletePool_RemovesEveryClaim(t *testing.T) {
	s := newSim(t, "devpool-1", "devpool-2")
	s.claim("devpool-1", "alice")
	s.claim("devpool-2", "carol")
	if err := repoint(t); err != nil {
		t.Fatal(err)
	}
	delete(s.vms, "devpool-2") // its claim stays without a VM
	s.hold("other-1", "dave", labelVDIMember)
	s.leases[leaseName("other-1")].Metadata.Labels[labelPool] = "other"
	if err := DeletePool("corral-vms", "devpool"); err != nil {
		t.Fatal(err)
	}
	if got := slices.Collect(maps.Keys(s.leases)); !slices.Equal(got, []string{leaseName("other-1")}) {
		t.Errorf("leases left: %v, want only the other pool's", got)
	}
}

// A claim from a deleted pool can survive, for example after `corral delete`.
func TestRepointPool_StaleClaimDoesNotMakeAPersistentPoolEphemeral(t *testing.T) {
	s := newSim(t)
	for _, m := range []string{"devpool-1", "devpool-2"} {
		s.vms[m] = &simVM{status: "Stopped", labels: map[string]string{labelPool: "devpool"}, annotations: map[string]string{}}
	}
	s.claim("devpool-1", "alice")
	s.leases[leaseName("devpool-1")].Metadata.Annotations = map[string]string{annoGolden: "golden"}
	s.claim("devpool-2", "bob")
	if err := CheckRepoint("corral-vms", "devpool"); err == nil || !strings.Contains(err.Error(), "persistent") {
		t.Errorf("CheckRepoint = %v, want a refusal of the persistent pool", err)
	}
	// Also when the pool changed after the check.
	if err := RepointPool("corral-vms", "devpool", "golden-2"); err != nil {
		t.Fatal(err)
	}
	if g := s.leases[leaseName("devpool-2")].Metadata.Annotations[annoGolden]; g != "" {
		t.Errorf("the claim on a persistent member got golden %q", g)
	}
	if err := Release("corral-vms", "devpool-2", "bob"); err != nil {
		t.Fatal(err)
	}
	if len(s.deleted) != 0 {
		t.Errorf("deleted %v, want none", s.deleted)
	}
}

// A release can finish before the update marks anything that it reads.
func TestRepointPool_ReleaseFinishesDuringTheUpdate(t *testing.T) {
	for _, then := range []string{"stays free", "is claimed again", "has no Lease"} {
		t.Run(then, func(t *testing.T) {
			s := newSim(t, "devpool-1")
			s.claim("devpool-1", "alice")
			identity := "alice"
			if then == "has no Lease" { // an admin unassigns a Phase 1 claim
				delete(s.leases, leaseName("devpool-1"))
				identity = ""
			}
			read, resume, released := make(chan struct{}), make(chan struct{}), make(chan error)
			s.onGetVM = func(string) { close(read); <-resume }
			go func() { released <- Release("corral-vms", "devpool-1", identity) }()
			<-read // the release has read the old golden VM
			// The release runs to its end when the update has listed the member.
			s.onList = func() {
				close(resume)
				if err := <-released; err != nil {
					t.Errorf("release: %v", err)
				}
				if then == "is claimed again" {
					s.claim("devpool-1", "bob")
				}
			}
			if err := RepointPool("corral-vms", "devpool", "golden-2"); err != nil {
				t.Fatal(err)
			}
			if then == "is claimed again" {
				if err := Release("corral-vms", "devpool-1", "bob"); err != nil {
					t.Fatal(err)
				}
			}
			s.wantNew(t, "devpool-1")
		})
	}
}

// A held member has no user who waits, so its clone gets the long timeout.
func TestRepointPool_WaitsForASlowClone(t *testing.T) {
	s := newSim(t, "devpool-1")
	wait := cloneWaitTimeout
	t.Cleanup(func() { cloneWaitTimeout = wait })
	cloneWaitTimeout, poolCloneTimeout = time.Millisecond, 5*time.Second
	s.cloneTakes = 50 * time.Millisecond
	if err := repoint(t); err != nil {
		t.Fatal(err)
	}
	s.wantNew(t, "devpool-1")
}

// A recreate can fail after the clone and leave a VM without the pool label.
func TestDeletePool_RemovesAnUnlabelledMember(t *testing.T) {
	for _, failed := range []string{"update", "release"} {
		t.Run(failed, func(t *testing.T) {
			s := newSim(t, "devpool-1", "devpool-2")
			s.failLabel["devpool-1"] = true
			if failed == "update" {
				_ = repoint(t)
			} else {
				s.claim("devpool-1", "alice")
				_ = Release("corral-vms", "devpool-1", "alice")
			}
			if v := s.vms["devpool-1"]; v == nil || v.labels[labelPool] != "" {
				t.Fatalf("VM = %+v, want an unlabelled clone", v)
			}
			if err := DeletePool("corral-vms", "devpool"); err != nil {
				t.Fatal(err)
			}
			if len(s.vms) != 0 || len(s.leases) != 0 {
				t.Errorf("left: VMs %v, leases %v", slices.Collect(maps.Keys(s.vms)), slices.Collect(maps.Keys(s.leases)))
			}
		})
	}
}

// A claim writes its Lease before it labels the member. The update must not
// report such a member as one that keeps the old image.
func TestRepointPool_SkipsAClaimWithoutLabels(t *testing.T) {
	s := newSim(t, "devpool-1", "devpool-2")
	s.claim("devpool-1", "alice")
	s.onClone = func(string) {
		delete(s.vms["devpool-1"].labels, labelAssignedTo)
		delete(s.vms["devpool-1"].annotations, annoAssignedTo)
	}
	if err := repoint(t); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.deleted, []string{"devpool-2"}) {
		t.Errorf("deleted %v, want only devpool-2", s.deleted)
	}
}

// corralDelete is `corral delete`, and kubectlDelete goes around corral.
func corralDelete(t *testing.T, s *sim, member string) {
	t.Helper()
	if err := kubevirt.NewClient("corral-vms").DeleteVM(member); err != nil {
		t.Fatal(err)
	}
}

func kubectlDelete(_ *testing.T, s *sim, member string) { delete(s.vms, member) }

var deletions = map[string]func(*testing.T, *sim, string){"corral delete": corralDelete, "kubectl delete": kubectlDelete}

// A claim that the update marked can outlive its member. It must not make a
// later persistent member of the name ephemeral.
func TestRelease_StaleClaimKeepsAPersistentDisk(t *testing.T) {
	for how, remove := range deletions {
		for _, again := range []string{"CreatePool", "by hand"} {
			t.Run(how+", made again with "+again, func(t *testing.T) {
				s := newSim(t, "devpool-1")
				s.claim("devpool-1", "alice")
				if err := repoint(t); err != nil {
					t.Fatal(err)
				}
				remove(t, s, "devpool-1")
				if again == "CreatePool" {
					s.vms["base"] = &simVM{labels: map[string]string{}, annotations: map[string]string{}}
					if _, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "base", Size: 1}); err != nil {
						t.Fatal(err)
					}
					if l := s.leases[leaseName("devpool-1")]; l != nil {
						t.Errorf("the new member is still claimed by %q", l.Spec.HolderIdentity)
					}
				} else {
					s.vms["devpool-1"] = &simVM{labels: map[string]string{labelPool: "devpool"}, annotations: map[string]string{}}
				}
				s.deleted = nil
				if err := Release("corral-vms", "devpool-1", ""); err != nil {
					t.Fatal(err)
				}
				if len(s.deleted) != 0 {
					t.Errorf("deleted %v, want none", s.deleted)
				}
			})
		}
	}
}

// Without the claim, nothing says that an unrelated VM belongs to the pool.
func TestDeletePool_KeepsAnUnrelatedVM(t *testing.T) {
	for _, left := range []string{"claim marked by an update", "failed update", "failed release"} {
		for how, remove := range deletions {
			// A failed recreate leaves a mark that only corral can remove.
			if how == "kubectl delete" && left != "claim marked by an update" {
				continue
			}
			t.Run(left+", "+how, func(t *testing.T) {
				s := newSim(t, "devpool-1", "devpool-2")
				switch left {
				case "claim marked by an update":
					s.claim("devpool-1", "alice")
					_ = repoint(t)
				case "failed update":
					s.failClone["devpool-1"] = true
					_ = repoint(t)
				case "failed release":
					s.claim("devpool-1", "alice")
					s.failClone["devpool-1"] = true
					_ = Release("corral-vms", "devpool-1", "alice")
				}
				remove(t, s, "devpool-1")
				s.vms["devpool-1"] = &simVM{labels: map[string]string{}, annotations: map[string]string{}}
				if err := DeletePool("corral-vms", "devpool"); err != nil {
					t.Fatal(err)
				}
				if s.vms["devpool-1"] == nil {
					t.Error("DeletePool deleted a VM that is not in the pool")
				}
			})
		}
	}
}

// A new pool must not meet the Lease of a failed update: an update would
// recreate the persistent member that it names.
func TestCreatePool_RemovesTheLeaseOfAFailedUpdate(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.failClone["devpool-1"] = true
	_ = repoint(t)
	kubectlDelete(t, s, "devpool-1")
	s.failClone["devpool-1"] = false
	s.vms["base"] = &simVM{labels: map[string]string{}, annotations: map[string]string{}}
	if _, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "base", Size: 1}); err != nil {
		t.Fatal(err)
	}
	if err := CheckRepoint("corral-vms", "devpool"); err == nil {
		t.Error("CheckRepoint passed a persistent pool")
	}
}

// Another program's reservation is not corral's to remove.
func TestDeleteVM_KeepsAReservation(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.hold("devpool-1", "bootc-vdi", labelReserved)
	corralDelete(t, s, "devpool-1")
	if s.leases[leaseName("devpool-1")] == nil {
		t.Error("the reservation is gone")
	}
}

// Another holder, or the same holder again, can get the Lease while a release
// runs. The new claim must survive.
func TestRelease_ClaimChanges(t *testing.T) {
	for _, holder := range []string{"alice", "bob"} {
		for _, when := range []string{"before the Lease is marked", "during the clone"} {
			t.Run(holder+" "+when, func(t *testing.T) {
				s := newSim(t, "devpool-1")
				s.claim("devpool-1", "alice")
				change := func(string) {
					time.Sleep(time.Millisecond) // a later acquire time
					s.hold("devpool-1", holder, labelVDIMember)
					s.leases[leaseName("devpool-1")].Metadata.ResourceVersion = "new"
				}
				if when == "during the clone" {
					s.onClone = change
				} else {
					s.onGetVM = change
				}
				err := Release("corral-vms", "devpool-1", "alice")
				if err == nil || !strings.Contains(err.Error(), "claim changed") {
					t.Errorf("err = %v, want that the claim changed", err)
				}
				if l := s.leases[leaseName("devpool-1")]; l == nil || l.Metadata.ResourceVersion != "new" {
					t.Errorf("lease = %+v, want the new claim as it was", l)
				}
				if when != "during the clone" && len(s.deleted) != 0 {
					t.Errorf("deleted %v, want none", s.deleted)
				}
			})
		}
	}
}

// A renewal writes the Lease but keeps the claim.
func TestRelease_RenewalBeforeTheMark(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.claim("devpool-1", "alice")
	s.onReplace = func(name string) { s.leases[name].Metadata.ResourceVersion = "renewed" }
	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
	s.wantFrom(t, "devpool-1", "golden")
}

// A write between the read and the delete of the claim does not fail a release.
func TestRelease_RenewalBeforeTheDelete(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.claim("devpool-1", "alice")
	s.onDelete = func(name string) { s.leases[name].Metadata.ResourceVersion = "renewed" }
	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
	s.wantFrom(t, "devpool-1", "golden")
}

func TestRepointPool_RetriesALostLeaseWrite(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.claim("devpool-1", "alice")
	s.onReplace = func(name string) { s.leases[name].Metadata.ResourceVersion = "renewed" }
	if err := repoint(t); err != nil {
		t.Fatal(err)
	}
	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
	s.wantNew(t, "devpool-1")
}

// A release can have deleted the VM when the update gets to it.
func TestRepointPool_MemberDisappearsAfterTheListing(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.claim("devpool-1", "alice")
	s.onList = func() { delete(s.vms, "devpool-1") }
	if err := RepointPool("corral-vms", "devpool", "golden-2"); err != nil {
		t.Fatal(err)
	}
}

// The holder renews an expired claim: the new template of the update stays.
func TestClaim_RenewalKeepsTheNewTemplate(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.claim("devpool-1", "alice")
	if err := repoint(t); err != nil {
		t.Fatal(err)
	}
	s.vms["devpool-1"].annotations[annoGolden] = "golden" // an older release wrote it late
	s.leases[leaseName("devpool-1")].Spec.RenewTime = "2000-01-01T00:00:00.000000Z"
	if _, err := Claim("corral-vms", "devpool", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
	s.wantNew(t, "devpool-1")
}

// The broker writes a claim back to its Lease, for example at a renewal.
func TestClaimLease_KeepsTheNewTemplate(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.claim("devpool-1", "alice")
	if err := repoint(t); err != nil {
		t.Fatal(err)
	}
	c, found, err := KubeCluster().GetClaim(MemberRef{Kind: PoolKindVM, Namespace: "corral-vms", Name: "devpool-1"})
	if err != nil || !found {
		t.Fatal(found, err)
	}
	if got := claimLease(c).Metadata.Annotations[annoNextGolden]; got != "golden-2" {
		t.Errorf("%s = %q, want golden-2", annoNextGolden, got)
	}
}

// A failed recreate deletes the VM that had the home disk size, so the Lease
// of the update must keep it.
func TestRepointPool_SecondRunKeepsHomeDisks(t *testing.T) {
	s := newSim(t, "devpool-1")
	s.vms["devpool-1"].annotations[annoHomeSize] = "20Gi"
	s.failClone["devpool-1"] = true
	if err := repoint(t); err == nil {
		t.Fatal("want an error for the failed clone")
	}
	delete(s.failClone, "devpool-1")
	if err := repoint(t); err != nil {
		t.Fatal(err)
	}
	if got := s.vms["devpool-1"].annotations[annoHomeSize]; got != "20Gi" {
		t.Errorf("home size = %q, want 20Gi", got)
	}
}
