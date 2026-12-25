package vdi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/bootc"
)

var (
	accountPool     = poolKind{name: "accounts", ephemeral: true, accounts: true}
	accountHomePool = poolKind{name: "accounts and homes", ephemeral: true, accounts: true, home: true}
)

// hasSession checks that member runs with the session disk of who.
func (s *simKube) hasSession(member, who string) {
	s.t.Helper()
	log := func() string { return strings.Join(s.log, "\n") }
	vmi, l := s.vmis[member], s.objects["lease/"+leaseName(member)]
	if vmi == nil || l == nil || s.holder(member) != who {
		s.t.Fatalf("%s: holder %q, VMI %v, want %s\n%s", member, s.holder(member), vmi, who, log())
	}
	name := sessionOf(vmi.volumes)
	secret := s.objects["secret/"+name]
	if vmi.session != meta(l)["uid"] || secret == nil || sessionOf(templateSpec(s.objects["vm/"+member])["volumes"]) != name {
		s.t.Fatalf("%s runs with session %q of claim %q, the claim is %v\n%s", member, name, vmi.session, meta(l)["uid"], log())
	}
	login, err := base64.StdEncoding.DecodeString(secret["data"].(simObject)[bootc.SessionFileLogin].(string))
	if err != nil || string(login) != sessionLogin(who) {
		s.t.Fatalf("%s signs in %q, want %s", member, login, sessionLogin(who))
	}
}

// noSessionsLeft waits for Kubernetes to clean up, and checks that no Secret of
// a claim is left.
func (s *simKube) noSessionsLeft() {
	s.t.Helper()
	for range 1000 {
		s.tick()
	}
	for key := range s.objects {
		if strings.HasPrefix(key, "secret/") {
			s.t.Fatalf("%s is still there\n%s", key, strings.Join(s.log, "\n"))
		}
	}
}

func TestSessionLogin(t *testing.T) {
	for identity, want := range map[string]string{
		"alice@example.com":         "alice",
		"Alice.B@example.com":       "alice-b",
		"o'brien+vdi@example.com":   "o-brien-vdi",
		"root":                      "u-root",
		"Root@example.com":          "u-root",
		"postgres@example.com":      "u-postgres",
		"systemd-x@example.com":     "u-systemd-x",
		"42@example.com":            "u-42",
		"@example.com":              "u",
		"--root /@example.com":      "u-root",
		"$(reboot)@example.com":     "reboot",
		"a\nroot:x:0:0@example.com": "a-root-x-0-0",
		"élodie@example.com":        "lodie",
		"名前@example.com":            "u",
		strings.Repeat("ab-", 20):   strings.Repeat("ab-", 10) + "ab",
	} {
		if got := sessionLogin(identity); got != want {
			t.Errorf("sessionLogin(%q) = %q, want %q", identity, got, want)
		}
	}
	valid := regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`) // what the guest takes
	for _, name := range systemLogins {
		if got := sessionLogin(name); got == name || !valid.MatchString(got) {
			t.Errorf("sessionLogin(%q) = %q", name, got)
		}
	}
}

func FuzzSessionLogin(f *testing.F) {
	f.Add("alice@example.com")
	f.Add("-_root\x00")
	valid := regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	f.Fuzz(func(t *testing.T, identity string) {
		if got := sessionLogin(identity); !valid.MatchString(got) || got == "root" {
			t.Errorf("sessionLogin(%q) = %q", identity, got)
		}
	})
}

func TestAccounts_EachClaimHasItsOwnSession(t *testing.T) {
	for _, pool := range []poolKind{accountPool, accountHomePool} {
		t.Run(pool.name, func(t *testing.T) {
			s := pool.make(t, 1, 1)
			s.noGC = true // a release that works leaves nothing to clean up
			seen := map[string]bool{}
			for _, who := range []string{"alice@example.com", "bob@example.com", "alice@example.com"} {
				m, err := Claim(simNS, "desk", who)
				if err != nil {
					t.Fatal(err)
				}
				pool.has(s, m, who)
				name := sessionOf(s.vmis[m].volumes)
				if seen[name] || strings.Contains(name, "alice") {
					t.Fatalf("session %s: used before, or it names the person", name)
				}
				seen[name] = true
				// A retry changes nothing.
				if again, err := Claim(simNS, "desk", who); again != m || err != nil || sessionOf(s.vmis[m].volumes) != name {
					t.Fatalf("a second claim = %s, %v", again, err)
				}
				if err := Release(simNS, m, who); err != nil {
					t.Fatal(err)
				}
				s.isFree(m)
				s.noSessionsLeft()
			}
		})
	}
}

func TestAccounts_NothingAboutThePersonInTheVM(t *testing.T) {
	s := accountPool.make(t, 1, 1)
	m, err := Claim(simNS, "desk", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(s.objects["vm/"+m]["spec"])
	if err != nil || strings.Contains(string(spec), "alice") {
		t.Errorf("the VM definition names the person: %s, %v", spec, err)
	}
	disks := templateSpec(s.objects["vm/"+m])["domain"].(simObject)["devices"].(simObject)["disks"].([]any)
	last := disks[len(disks)-1].(simObject)
	if last["serial"] != "corral-session" || last["disk"].(simObject)["readonly"] != true {
		t.Errorf("session disk = %v", last)
	}
}

func TestAccounts_RunningFreeMemberIsStoppedFirst(t *testing.T) {
	s := accountPool.make(t, 1, 1)
	if err := s.power("start", "desk-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(simNS, "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	s.hasSession("desk-1", "alice")
}

func TestAccounts_PersistentPoolIsRefused(t *testing.T) {
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 1, Accounts: true}); !errors.Is(err, ErrAccountsPersistent) {
		t.Errorf("create = %v", err)
	}
	s := poolKind{accounts: true}.make(t, 1, 1)
	if _, err := Claim(simNS, "desk", "alice"); !errors.Is(err, ErrAccountsPersistent) || s.holder("desk-1") != "" {
		t.Errorf("claim = %v, holder %q", err, s.holder("desk-1"))
	}
}

func TestAccounts_NewPoolHasTheMarkBeforeAnybodyCanClaim(t *testing.T) {
	s := newSim(t, 1)
	s.addVM("golden", nil, nil)
	s.inject = func(int, string) simFault {
		if vm := s.objects["vm/desk-1"]; vm != nil && sub(meta(vm), "labels")[labelPool] != nil && sub(meta(vm), "annotations")[annoAccounts] != accountsOn {
			t.Error("a member is in the pool without the mark")
		}
		return simOK
	}
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 1, Ephemeral: true, Accounts: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(simNS, "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	s.hasSession("desk-1", "alice")
}

// A Secret with this name that says something else must not sign that person in.
func TestAccounts_ForeignSecretIsRefused(t *testing.T) {
	s := accountPool.make(t, 1, 1)
	s.inject = func(_ int, cmd string) simFault {
		if l := s.objects["lease/"+leaseName("desk-1")]; l != nil {
			var claim lease
			claim.Metadata.UID = meta(l)["uid"].(string)
			if name := sessionName(claim); s.objects["secret/"+name] == nil && !strings.HasPrefix(cmd, "kubectl delete") {
				s.put("secret", simObject{"metadata": simObject{"name": name, "ownerReferences": []any{simObject{"uid": claim.Metadata.UID}}},
					"data": simObject{"version": "MQ==", "login": base64.StdEncoding.EncodeToString([]byte("mallory"))}})
			}
		}
		return simOK
	}
	if _, err := Claim(simNS, "desk", "alice"); err == nil || !strings.Contains(err.Error(), "for another person") {
		t.Fatalf("claim = %v", err)
	}
	if s.vmis["desk-1"] != nil {
		t.Fatal("the desktop runs")
	}
}

func TestAccounts_ReleaseKeepsTheClaimWhileTheDesktopRuns(t *testing.T) {
	s := accountPool.make(t, 1, 1)
	if _, err := Claim(simNS, "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	restore := patience(t, 5*time.Millisecond)
	s.vmis["desk-1"].stuck = true
	if err := Release(simNS, "desk-1", "alice"); err == nil || s.holder("desk-1") != "alice" {
		t.Fatalf("release = %v, holder %q", err, s.holder("desk-1"))
	}
	if err := DeletePool(simNS, "desk"); err == nil || s.holder("desk-1") != "alice" {
		t.Fatalf("delete pool = %v, holder %q: the console is open to others", err, s.holder("desk-1"))
	}
	s.vmis["desk-1"].stuck = false
	restore()
	if err := Release(simNS, "desk-1", "alice"); err != nil {
		t.Fatal(err)
	}
	s.isFree("desk-1")
}

func TestAccounts_DeletePoolLeavesNoSession(t *testing.T) {
	s := accountPool.make(t, 1, 2)
	if _, err := Claim(simNS, "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := DeletePool(simNS, "desk"); err != nil {
		t.Fatal(err)
	}
	s.noSessionsLeft()
}

func TestAccounts_UpdatePoolKeepsThem(t *testing.T) {
	s := accountPool.make(t, 1, 1)
	s.addVM("golden-2", nil, nil)
	if template, err := TemplateOf(simNS, "desk"); err != nil || !template.Accounts {
		t.Fatalf("template = %+v, %v", template, err)
	}
	if _, err := UpdatePool(simNS, "desk", "golden-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(simNS, "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	s.hasSession("desk-1", "alice")
}

func TestKubeCluster_ClaimRoundTripKeepsTheAccountsMark(t *testing.T) {
	var l lease
	l.Metadata.Annotations = map[string]string{annoAccounts: accountsOn}
	if got := claimLease(claimOf(simNS, l)).Metadata.Annotations[annoAccounts]; got != accountsOn {
		t.Fatalf("after round trip: %q", got)
	}
}

// Each command of a claim and of a release fails or kills Corral once. After
// that, each person still gets their own account, and no Secret is left.
func TestAccounts_FaultAtEachStep(t *testing.T) {
	for _, pool := range []poolKind{accountPool, accountHomePool} {
		for _, fault := range []simFault{simFailBefore, simFailAfter, simCrash} {
			for _, op := range []string{"claim", "release"} {
				step := 1
				for accountFaultAt(t, pool, fault, op, step) {
					step++
				}
				if step < 10 {
					t.Errorf("%s has only %d steps", op, step)
				}
			}
		}
	}
}

// accountFaultAt reports false when the operation has fewer than step commands.
func accountFaultAt(t *testing.T, pool poolKind, fault simFault, op string, step int) bool {
	s := pool.make(t, int64(step), 1)
	if op == "release" {
		if _, err := Claim(simNS, "desk", "alice"); err != nil {
			t.Fatal(err)
		}
	}
	base, hit := s.calls, false
	s.inject = func(n int, _ string) simFault {
		if n == base+step {
			hit = true
			return fault
		}
		return simOK
	}
	s.runAll(func() {
		if op == "claim" {
			_, _ = Claim(simNS, "desk", "alice")
		} else {
			_ = Release(simNS, "desk-1", "alice")
		}
	})
	s.inject = nil
	if !hit {
		return false
	}
	if s.holder("desk-1") != "" {
		if err := Unassign(simNS, "desk-1"); err != nil {
			t.Fatalf("unassign after a fault at step %d of the %s: %v\n%s", step, op, err, strings.Join(s.log, "\n"))
		}
	}
	for _, who := range []string{"bob", "alice"} {
		if _, err := Claim(simNS, "desk", who); err != nil {
			t.Fatalf("claim of %s after a fault at step %d of the %s: %v\n%s", who, step, op, err, strings.Join(s.log, "\n"))
		}
		pool.has(s, "desk-1", who)
		if err := Release(simNS, "desk-1", who); err != nil {
			t.Fatal(err)
		}
		s.isFree("desk-1")
	}
	s.noSessionsLeft()
	return true
}

// One process starts a desktop again while another one releases it, and a third
// takes it next. The first must not leave the session disk of a claim that is
// over, or take the one of the next person away.
func TestAccounts_StartDuringARelease(t *testing.T) {
	defer patience(t, 20*time.Millisecond)() // a release can wait for a VM that was started again
	lateStarts := 0
	for seed := range int64(400) {
		s := accountPool.make(t, seed, 1)
		lockMember = func(string, string) (func(), error) { return func() {}, nil } // two processes
		if _, err := Claim(simNS, "desk", "alice"); err != nil {
			t.Fatal(err)
		}
		if err := s.power("stop", "desk-1"); err != nil { // the person shuts it down
			t.Fatal(err)
		}
		for s.vmis["desk-1"] != nil {
			s.tick()
		}
		l, err := readLease(simNS, leaseName("desk-1"))
		if err != nil {
			t.Fatal(err)
		}
		s.runAll(
			func() {
				if errors.Is(startClaimed(claimOf(simNS, l)), errClaimEnds) {
					lateStarts++
				}
			},
			func() { _ = Release(simNS, "desk-1", "alice") },
		)
		if s.holder("desk-1") != "" { // the start came in between
			if err := Release(simNS, "desk-1", "alice"); err != nil {
				t.Fatal(err)
			}
		}
		if have := sessionOf(templateSpec(s.objects["vm/desk-1"])["volumes"]); have != "" {
			t.Fatalf("seed %d: the free desktop has the session disk %s\n%s", seed, have, strings.Join(s.log, "\n"))
		}
		if _, err := Claim(simNS, "desk", "bob"); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		s.hasSession("desk-1", "bob")
	}
	if lateStarts == 0 {
		t.Error("no start was refused because the release began")
	}
}

// Two processes claim for the same person, and one fails and gives the desktop
// back. The other must not start it after that. TestHome_Random found this with
// 700 seeds; this test is made to find it with fewer.
func TestAccounts_FailedClaimWhileAnotherProcessStarts(t *testing.T) {
	for seed := range int64(1500) {
		s := accountPool.make(t, seed, 1)
		lockMember = func(string, string) (func(), error) { return func() {}, nil }
		s.failBefore = 0.08
		claim := func() { _, _ = Claim(simNS, "desk", "alice") }
		restore := patience(t, 20*time.Millisecond)
		s.runAll(claim, claim) // the simulation checks after each command
		restore()              // nobody starts it again from here, so a slow machine has time
		s.failBefore = 0
		if err := Unassign(simNS, "desk-1"); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		s.isFree("desk-1")
	}
}
