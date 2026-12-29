package vdi

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
)

// settingsPool is a simulated cluster with a golden VM, and a pool that
// `pool create` made.
func settingsPool(t *testing.T, opts CreateOpts) *simKube {
	t.Helper()
	s := newSim(t, 1)
	s.addVM("golden", nil, nil)
	s.addVM("golden-2", nil, nil)
	opts.Name, opts.Namespace, opts.From = "desk", simNS, "golden"
	if _, err := CreatePool(opts); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *simKube) config() simObject { return s.objects["configmap/corral-vdi-pool-desk"] }

func (s *simKube) spec() string {
	s.t.Helper()
	if s.config() == nil {
		s.t.Fatal("the pool has no ConfigMap")
	}
	return s.config()["data"].(simObject)["spec"].(string)
}

func (s *simKube) setData(key, value string) {
	sub(s.config(), "data")[key] = value
	s.put("configmap", s.config())
}

func describe(text string) func(*PoolSettings) error {
	return func(s *PoolSettings) error { s.Description = text; return nil }
}

func TestPoolSettings_CreateSetShowDelete(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 2, Ephemeral: true, Home: &HomeSettings{Size: "20Gi"}})
	if want := `{"version":1,"source":{"from":"golden","mode":"ephemeral","home":{"size":"20Gi"}}}`; s.spec() != want {
		t.Fatalf("spec = %s\nwant   %s", s.spec(), want)
	}
	if _, err := ChangeSettings(simNS, "desk", describe("Design team")); err != nil {
		t.Fatal(err)
	}
	mustClaim(t, s, "alice")
	info, err := DescribePool(simNS, "desk")
	if err != nil {
		t.Fatal(err)
	}
	if info.Settings.Description != "Design team" || info.Source.From != "golden" || info.Source.Home.Size != "20Gi" ||
		info.PoolCount != (PoolCount{Members: 2, Claimed: 1, Free: 1}) {
		t.Errorf("info = %+v", info)
	}
	if info.Status == nil || info.Status.Change != "create" || info.Status.Members != 2 || len(info.Status.Errors) != 0 {
		t.Errorf("status = %+v", info.Status)
	}
	if err := DeletePool(simNS, "desk"); err != nil {
		t.Fatal(err)
	}
	if s.config() != nil {
		t.Error("the settings outlive the pool")
	}
	if _, err := DescribePool(simNS, "desk"); !errors.Is(err, ErrPoolNotFound) {
		t.Errorf("a deleted pool: %v", err)
	}
}

// What an older Corral made has marks only. It works, and gets settings only
// when an admin sets one.
func TestPoolSettings_PoolWithoutConfigMap(t *testing.T) {
	s := newSim(t, 1)
	s.addPool("desk", 2, true, homeSettings)
	s.addVM("golden-2", nil, nil)
	c, err := SettingsOf(simNS, "desk")
	if err != nil || c.Found {
		t.Fatalf("settings = %+v, %v", c, err)
	}
	info, err := DescribePool(simNS, "desk")
	if err != nil || info.Settings != nil || info.Source.From != "golden" || info.Source.Mode != PoolModeEphemeral || info.Members != 2 {
		t.Fatalf("info = %+v, %v", info, err)
	}
	m := mustClaim(t, s, "alice")
	if err := Release(simNS, m, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdatePool(simNS, "desk", "golden-2"); err != nil {
		t.Fatal(err)
	}
	if s.config() != nil {
		t.Fatal("a pool got settings that nobody set")
	}
	if _, err := ChangeSettings(simNS, "desk", describe("old")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.spec(), `"from":"golden-2","mode":"ephemeral"`) || !strings.Contains(s.spec(), `"description":"old"`) {
		t.Errorf("spec = %s", s.spec())
	}
	if _, err := ChangeSettings(simNS, "lab", describe("x")); !errors.Is(err, ErrPoolNotFound) {
		t.Errorf("settings for a pool that does not exist: %v", err)
	}
	if err := DeletePool(simNS, "desk"); err != nil {
		t.Fatal(err)
	}
}

// The pool in testdata is persistent, so nothing says what it was cloned from.
func TestUpgradeV060_PoolHasNoSettings(t *testing.T) {
	v060Cluster(t)
	fake := runner.(*shell.Fake)
	noPoolSettings(fake)
	fake.AddPrefixResponse("kubectl get lease -n "+upgradeNS+" -l "+labelPool+"=devpool", `{"items":[]}`, nil)
	info, err := DescribePool(upgradeNS, "devpool")
	if err != nil || info.Settings != nil || info.Source != (PoolSource{Mode: PoolModePersistent}) {
		t.Fatalf("info = %+v, %v", info, err)
	}
	if info.PoolCount != (PoolCount{Members: 3, Claimed: 2, Free: 1}) {
		t.Errorf("count = %+v", info.PoolCount)
	}
}

func TestPoolSettings_UnreadableIsAnError(t *testing.T) {
	good := `{"version":1,"source":{"mode":"persistent"}}`
	for name, breakIt := range map[string]func(*simKube){
		"no spec":         func(s *simKube) { delete(sub(s.config(), "data"), "spec") },
		"empty":           func(s *simKube) { s.setData("spec", "") },
		"null":            func(s *simKube) { s.setData("spec", "null") },
		"not JSON":        func(s *simKube) { s.setData("spec", "max: 5") },
		"half":            func(s *simKube) { s.setData("spec", good[:len(good)-2]) },
		"two":             func(s *simKube) { s.setData("spec", good+good) },
		"no version":      func(s *simKube) { s.setData("spec", `{"source":{"mode":"persistent"}}`) },
		"newer version":   func(s *simKube) { s.setData("spec", `{"version":2,"source":{"mode":"persistent"}}`) },
		"unknown field":   func(s *simKube) { s.setData("spec", `{"version":1,"max":5,"source":{"mode":"persistent"}}`) },
		"unknown inside":  func(s *simKube) { s.setData("spec", `{"version":1,"source":{"mode":"persistent","cards":1}}`) },
		"unknown mode":    func(s *simKube) { s.setData("spec", `{"version":1,"source":{"mode":"other"}}`) },
		"wrong type":      func(s *simKube) { s.setData("spec", `{"version":1,"description":5,"source":{"mode":"persistent"}}`) },
		"setting outside": func(s *simKube) { s.setData("max", "5") },
		"no label": func(s *simKube) {
			delete(sub(meta(s.config()), "labels"), labelPool)
			s.put("configmap", s.config())
		},
		"no answer": func(s *simKube) {
			s.inject = func(_ int, cmd string) simFault {
				if strings.HasPrefix(cmd, "kubectl get configmap") {
					return simFailBefore
				}
				return simOK
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := settingsPool(t, CreateOpts{Size: 1, Ephemeral: true})
			breakIt(s)
			before, err := json.Marshal(s.config())
			if err != nil {
				t.Fatal(err)
			}
			_, readErr := SettingsOf(simNS, "desk")
			_, showErr := DescribePool(simNS, "desk")
			_, setErr := ChangeSettings(simNS, "desk", describe("x"))
			_, createErr := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 1, Ephemeral: true})
			_, updateErr := UpdatePool(simNS, "desk", "golden-2")
			for what, err := range map[string]error{"read": readErr, "show": showErr, "set": setErr, "create": createErr, "update": updateErr} {
				if !errors.Is(err, ErrPoolSettings) || !strings.Contains(err.Error(), `"desk"`) {
					t.Errorf("%s = %v, want an error with the name of the pool", what, err)
				}
			}
			if after, err := json.Marshal(s.config()); err != nil || string(after) != string(before) {
				t.Errorf("the ConfigMap changed (%v)\nfrom %s\nto   %s", err, before, after)
			}
			if golden := sub(meta(s.objects["vm/desk-1"]), "annotations")[annoGolden]; golden != "golden" {
				t.Errorf("a refused update changed the template to %v", golden)
			}
			s.inject = nil
			if err := DeletePool(simNS, "desk"); err != nil || s.config() != nil {
				t.Errorf("a pool with broken settings cannot be deleted: %v", err)
			}
		})
	}
}

// What a newer Corral wrote beside the settings stays when this one writes.
func TestPoolSettings_KeepsWhatItDoesNotKnow(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1, Ephemeral: true})
	sub(meta(s.config()), "annotations")["corral.dev/new"] = "yes"
	s.setData("status", `{"version":1,"wanted":7,"errors":[]}`)
	if _, err := ChangeSettings(simNS, "desk", describe("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdatePool(simNS, "desk", "golden-2"); err != nil {
		t.Fatal(err)
	}
	status := s.config()["data"].(simObject)["status"].(string)
	if !strings.Contains(status, `"wanted":7`) || !strings.Contains(status, `"change":"update"`) {
		t.Errorf("status = %s", status)
	}
	if sub(meta(s.config()), "annotations")["corral.dev/new"] != "yes" {
		t.Error("an annotation got lost")
	}
	if !strings.Contains(s.spec(), `"from":"golden-2"`) || !strings.Contains(s.spec(), `"description":"x"`) {
		t.Errorf("spec after the update = %s", s.spec())
	}
}

func TestPoolSettings_TwoAdmins(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1, Ephemeral: true})
	asked := 0
	_, err := ChangeSettings(simNS, "desk", func(p *PoolSettings) error {
		if asked++; asked == 1 { // somebody else is faster
			if _, err := ChangeSettings(simNS, "desk", func(p *PoolSettings) error { p.Source.From = "golden-2"; return nil }); err != nil {
				return err
			}
		}
		p.Description = "x"
		return nil
	})
	if err != nil || asked != 2 || !strings.Contains(s.spec(), "golden-2") || !strings.Contains(s.spec(), `"x"`) {
		t.Fatalf("asked %d times, %v, spec %s", asked, err, s.spec())
	}
	// The answer to a write gets lost.
	lose := true
	s.inject = func(_ int, cmd string) simFault {
		if lose && strings.HasPrefix(cmd, "kubectl patch configmap") {
			lose = false
			return simFailAfter
		}
		return simOK
	}
	if _, err := ChangeSettings(simNS, "desk", describe("y")); err != nil || !strings.Contains(s.spec(), `"y"`) {
		t.Errorf("%v, spec %s", err, s.spec())
	}
	s.inject = func(_ int, cmd string) simFault {
		if strings.HasPrefix(cmd, "kubectl patch configmap") {
			return simFailBefore
		}
		return simOK
	}
	if _, err := ChangeSettings(simNS, "desk", describe("z")); err == nil {
		t.Error("a write that never works is reported as done")
	}
	s.inject = nil
	for _, bad := range []string{"two\nlines", strings.Repeat("a", 201)} {
		if _, err := ChangeSettings(simNS, "desk", describe(bad)); err == nil {
			t.Errorf("description %.20q is accepted", bad)
		}
	}
}

// A create that stopped can run again, and does not take over other settings.
func TestCreatePool_SettingsOfAnEarlierPool(t *testing.T) {
	s := newSim(t, 1)
	s.addVM("golden", nil, nil)
	opts := CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 1}
	s.inject = func(_ int, cmd string) simFault {
		if strings.HasPrefix(cmd, "kubectl apply") {
			return simFailBefore
		}
		return simOK
	}
	if _, err := CreatePool(opts); err == nil {
		t.Fatal("the create worked")
	}
	s.inject = nil
	info, err := DescribePool(simNS, "desk")
	if err != nil || info.Members != 0 || info.Status == nil || len(info.Status.Errors) != 1 {
		t.Fatalf("a pool without members: %+v, %v", info, err)
	}
	if configs, err := ListPoolSettings(""); err != nil || len(configs) != 1 || configs[0].Name != "desk" || configs[0].Namespace != simNS {
		t.Fatalf("list = %+v, %v", configs, err)
	}
	other := opts
	other.Ephemeral = true
	if _, err := CreatePool(other); err == nil || !strings.Contains(err.Error(), "another kind") {
		t.Errorf("another kind of pool: %v", err)
	}
	if _, err := ChangeSettings(simNS, "desk", describe("kept")); err != nil {
		t.Fatal(err)
	}
	if _, err := CreatePool(opts); err != nil || !strings.Contains(s.spec(), "kept") {
		t.Fatalf("create again: %v, spec %s", err, s.spec())
	}
	if err := DeletePool(simNS, "desk"); err != nil {
		t.Fatal(err)
	}
}

// A CT pool and a VM pool can have one name.
func TestPoolSettings_NamesDoNotMeet(t *testing.T) {
	for _, pool := range []string{"desk", "ct", "pool-desk", "ctpool-desk"} {
		for _, other := range []string{"desk", "ct", "pool-desk", "ctpool-desk"} {
			if poolConfigName(pool) == ctPoolConfigName(other) {
				t.Errorf("VM pool %s and CT pool %s share %s", pool, other, poolConfigName(pool))
			}
		}
	}
}

func TestPoolTimesOf_Idle(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	idle := func(value string) error {
		_, err := ChangeSettings(simNS, "desk", func(p *PoolSettings) error { p.Idle = value; return nil })
		return err
	}
	for _, wrong := range []string{"30", "0", "-5m", "30s", "200h", "soon"} {
		if err := idle(wrong); err == nil {
			t.Errorf("an idle time of %q is accepted", wrong)
		}
	}
	desk := PoolRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk"}
	for value, want := range map[string]time.Duration{"30m": 30 * time.Minute, "1h30m": 90 * time.Minute, "": 0} {
		if err := idle(value); err != nil {
			t.Fatal(err)
		}
		times, err := PoolTimesOf(simNS)
		if err != nil || times == nil || times[desk].Idle != want {
			t.Errorf("%q = %v, %v", value, times, err)
		}
	}
	s.setData("spec", `{"version":1,"idle":"soon","source":{"mode":"persistent"}}`)
	if times, err := PoolTimesOf(simNS); !errors.Is(err, ErrPoolSettings) || times[desk].Idle != 0 {
		t.Errorf("a wrong idle time in the ConfigMap = %v, %v", times, err)
	}
}

func TestPoolTimesOf_Disconnect(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	desk := PoolRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk"}
	set := func(value string) error {
		_, err := ChangeSettings(simNS, "desk", func(p *PoolSettings) error { p.Disconnect = value; return nil })
		return err
	}
	for _, wrong := range []string{"30", "0", "-5m", "30s", "3000h", "Never"} {
		if err := set(wrong); err == nil {
			t.Errorf("a disconnect time of %q is accepted", wrong)
		}
	}
	for value, want := range map[string]time.Duration{"8h": 8 * time.Hour, DisconnectNever: 0} {
		if err := set(value); err != nil {
			t.Fatal(err)
		}
		if times, err := PoolTimesOf(simNS); err != nil || times[desk].Disconnect == nil || *times[desk].Disconnect != want {
			t.Errorf("%q = %+v, %v", value, times, err)
		}
	}
	if err := set(""); err != nil {
		t.Fatal(err)
	}
	if times, err := PoolTimesOf(simNS); err != nil || times[desk].Disconnect != nil || len(times) != 1 {
		t.Errorf("no setting = %+v, %v", times, err)
	}
	// Nobody knows what the pool wants, so its desktops run on.
	s.setData("spec", `{"version":1,"disconnect":"soon","source":{"mode":"persistent"}}`)
	if times, err := PoolTimesOf(simNS); !errors.Is(err, ErrPoolSettings) || times[desk].Disconnect == nil || *times[desk].Disconnect != 0 {
		t.Errorf("a wrong time in the ConfigMap = %+v, %v", times, err)
	}
}

// Only those who are named get into a new pool, and a second run does not change it.
func TestCreatePool_Allow(t *testing.T) {
	opts := CreateOpts{Size: 1, Allow: AllowList{"alice@example.com"}}
	settingsPool(t, opts)
	access, err := accessOf(simNS, "desk")
	if err != nil || !slices.Equal(access.Allow, opts.Allow) {
		t.Fatalf("access = %+v, %v", access, err)
	}
	opts.Name, opts.Namespace, opts.From, opts.Allow = "desk", simNS, "golden", nil
	if _, err := CreatePool(opts); err == nil {
		t.Error("a second create opened the pool to everybody")
	}
}
