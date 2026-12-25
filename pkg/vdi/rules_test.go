package vdi

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/shell"
)

const allThings = "clipboard,files,folder,printer"

// showing gives a VM the integrated display with everything on.
func (s *simKube) showing(vm string) {
	s.t.Helper()
	if err := kubevirt.KubeWith(s).SetDisplay(simNS, vm, "display", strings.Split(allThings, ",")...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *simKube) allows(vm string) string {
	allows, _ := templateMarks(s.objects["vm/"+vm])["corral.dev/display-allows"].(string)
	return allows
}

// startedWith is what the display of a running VM allows.
func (s *simKube) startedWith(vm string) string {
	s.t.Helper()
	if s.vmis[vm] == nil {
		s.t.Fatalf("%s does not run", vm)
	}
	allows, _ := s.vmis[vm].marks.(simObject)["corral.dev/display-allows"].(string)
	return allows
}

func setRules(t *testing.T, value string) (later []string) {
	t.Helper()
	if _, err := ChangeSettings(simNS, "desk", func(s *PoolSettings) error { return s.SetRules(value) }); err != nil {
		t.Fatal(err)
	}
	later, err := ApplyPoolRules(simNS, "desk")
	if err != nil {
		t.Fatal(err)
	}
	return later
}

// displayPool is a pool whose desktops have the display with everything on.
func displayPool(t *testing.T, ephemeral bool) *simKube {
	t.Helper()
	s := newSim(t, 1)
	s.addVM("golden", nil, nil)
	s.showing("golden")
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 2, Ephemeral: ephemeral}); err != nil {
		t.Fatal(err)
	}
	return s
}

func takeDesk(t *testing.T, who string) string {
	t.Helper()
	name, err := Claim(simNS, "desk", who)
	if err != nil {
		t.Fatalf("claim for %s: %v", who, err)
	}
	return name
}

func TestSetRules(t *testing.T) {
	var s PoolSettings
	for _, step := range []struct{ set, want string }{
		{"usb=off, clipboard=off", "clipboard,usb"},
		{"files=off,usb=on", "clipboard,files"},
		{"printers=on", "clipboard,files"},
		{"", ""},
	} {
		if err := s.SetRules(step.set); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(s.RulesOff(), ","); got != step.want {
			t.Errorf("after %q: %q, want %q", step.set, got, step.want)
		}
	}
	if s.Rules != nil {
		t.Error("a pool without rules has an empty list of them in its settings")
	}
	for _, bad := range []string{"clipboard", "clipboard=no", "sound=off", "Clipboard=off"} {
		if err := s.SetRules(bad); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
	for _, bad := range []map[string]string{{"sound": "off"}, {"usb": "on"}, {"usb": ""}} {
		s := PoolSettings{Version: 1, Rules: bad, Source: PoolSource{Mode: PoolModePersistent}}
		if s.Validate() == nil {
			t.Errorf("rules %v are accepted", bad)
		}
	}
}

// Each rule reaches the display of each member, and goes again with what the
// VM itself allowed.
func TestApplyPoolRules_DisplaySwitches(t *testing.T) {
	for rule, want := range map[string]string{
		"clipboard": "files,folder,printer", "files": "clipboard,folder,printer", "folders": "clipboard,files,printer",
		"printers": "clipboard,files,folder", "usb": allThings,
	} {
		t.Run(rule, func(t *testing.T) {
			s := displayPool(t, false)
			setRules(t, rule+"=off")
			for _, vm := range []string{"desk-1", "desk-2"} {
				if got := s.allows(vm); got != want {
					t.Errorf("%s allows %q, want %q", vm, got, want)
				}
				if r := RulesOf(s, simNS, vm, nil); !slices.Equal(r.List(), []string{rule}) {
					t.Errorf("rules of %s = %+v", vm, r)
				}
			}
			setRules(t, rule+"=on")
			if got := s.allows("desk-1"); got != allThings {
				t.Errorf("without the rule the desktop allows %q", got)
			}
			if r := RulesOf(s, simNS, "desk-1", nil); r.Any() {
				t.Errorf("rules = %+v", r)
			}
		})
	}
}

// A new claim never starts on a desktop that allows more than the rules. One
// that its holder uses goes on, and `pool set` names it.
func TestClaim_KeepsTheRules(t *testing.T) {
	s := displayPool(t, false)
	name := takeDesk(t, "alice")
	if got := s.startedWith(name); got != allThings {
		t.Fatalf("a pool without rules allows %q", got)
	}
	if later := setRules(t, "clipboard=off"); !slices.Equal(later, []string{name}) {
		t.Errorf("later = %v, want %s", later, name)
	}
	if takeDesk(t, "alice"); s.startedWith(name) != allThings {
		t.Error("the desktop of alice stopped under her")
	}
	if err := s.power("start", "desk-2"); err != nil {
		t.Fatal(err)
	}
	s.vmis["desk-2"].marks = s.vmis[name].marks // it started before the rule
	if got := s.startedWith(takeDesk(t, "bob")); got != "files,folder,printer" {
		t.Errorf("bob got a desktop that allows %q", got)
	}
	if err := Release(simNS, name, "alice"); err != nil {
		t.Fatal(err)
	}
	if got := s.startedWith(takeDesk(t, "carol")); got != "files,folder,printer" {
		t.Errorf("carol got a desktop that allows %q", got)
	}
}

// Somebody can write the settings with another program. The next start obeys.
func TestRules_WrittenWithoutCorral(t *testing.T) {
	s := displayPool(t, false)
	s.setData("spec", `{"version":1,"rules":{"files":"off"},"source":{"from":"golden","mode":"persistent"}}`)
	name := takeDesk(t, "alice")
	if got := s.startedWith(name); got != "clipboard,folder,printer" {
		t.Errorf("allows %q", got)
	}
	s.setData("spec", `{"version":1,"rules":{"clipboard":"off"},"source":{"from":"golden","mode":"persistent"}}`)
	delete(s.vmis, name)
	c := MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: name}, Pool: "desk", Holder: "alice"}
	if err := KubeCluster().StartMember(c); err != nil {
		t.Fatal(err)
	}
	if got := s.startedWith(name); got != "files,folder,printer" {
		t.Errorf("after a start it allows %q", got)
	}
}

// Settings that are gone or make no sense turn everything off, in the display
// too. A pool that never had rules goes on without a ConfigMap.
func TestRules_WithoutReadableSettings(t *testing.T) {
	broken := func(s *simKube) { s.setData("spec", `{"version":1,"rulez":{}}`) }
	gone := func(s *simKube) { delete(s.objects, "configmap/corral-vdi-pool-desk") }
	for _, tt := range []struct {
		name, rule string
		harm       func(*simKube)
		off        bool
	}{
		{"broken", "usb=off", broken, true}, {"broken, no rules before", "", broken, true},
		{"gone", "usb=off", gone, true}, {"gone, no rules before", "", gone, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := displayPool(t, true)
			setRules(t, tt.rule)
			tt.harm(s)
			r := RulesOf(s, simNS, "desk-1", nil)
			if want := map[bool]int{true: len(RuleNames)}[tt.off]; len(r.List()) != want {
				t.Fatalf("off: %v, want %d things", r.List(), want)
			}
			want := map[bool]string{true: "", false: allThings}[tt.off]
			name := takeDesk(t, "alice")
			if got := s.startedWith(name); got != want {
				t.Errorf("the display allows %q, want %q", got, want)
			}
			// The desktop is made again, and that must not forget it.
			if err := Release(simNS, name, "alice"); err != nil {
				t.Fatal(err)
			}
			if r := RulesOf(s, simNS, name, nil); r.Any() != tt.off {
				t.Errorf("after a release the rules are %+v", r)
			}
			pools, err := KubeCluster().Pools(simNS)
			if err != nil || len(pools) != 1 || pools[0].RulesUnread != tt.off || len(pools[0].Rules) != len(r.List()) {
				t.Errorf("pools = %+v, %v", pools, err)
			}
		})
	}
}

func TestRules_SettingsComeBackWithTheRules(t *testing.T) {
	s := displayPool(t, false)
	setRules(t, "clipboard=off,usb=off")
	delete(s.objects, "configmap/corral-vdi-pool-desk")
	if _, err := SetAccess(simNS, "desk", nil, describe("Design")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.spec(), `"rules":{"clipboard":"off","usb":"off"}`) {
		t.Errorf("spec = %s", s.spec())
	}
}

// While a release makes a member again, it has no label, and its claim says
// which pool it is in.
func TestRulesOf_MemberWithoutItsLabel(t *testing.T) {
	s := displayPool(t, true)
	setRules(t, "files=off")
	s.addVM("desk-1", nil, nil)
	if RulesOf(s, simNS, "desk-1", nil).Any() {
		t.Error("a VM of no pool has rules")
	}
	c := MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk-1"}, Pool: "desk"}
	claimed := func() (MemberClaim, bool, error) { return c, true, nil }
	if r := RulesOf(s, simNS, "desk-1", claimed); !r.Off(RuleFiles) || r.Off(RuleUSB) {
		t.Errorf("rules = %+v", r)
	}
	c.Rules = "files"
	delete(s.objects, "configmap/corral-vdi-pool-desk")
	if r := RulesOf(s, simNS, "desk-1", claimed); !r.Off(RuleUSB) || !errors.Is(r.Err(RuleUSB), ErrRuleOff) {
		t.Errorf("rules without settings = %+v", r)
	}
	if got := claimOf(simNS, claimLease(c)).Rules; got != "files" {
		t.Errorf("the Lease keeps %q", got)
	}
}

// A server with the rights of an older manifest cannot read the settings. Its
// pools work, except for those that are marked.
func TestPoolRules_Forbidden(t *testing.T) {
	fake := shell.NewFake()
	fake.AddPrefixResponse("kubectl get configmap", `Error from server (Forbidden): configmaps "x" is forbidden`, errors.New("exit status 1"))
	if r := PoolRules(fake, "ns", "desk", ""); r.Any() {
		t.Errorf("rules = %+v", r)
	}
	if r := PoolRules(fake, "ns", "desk", "usb"); len(r.List()) != len(RuleNames) {
		t.Errorf("rules of a marked pool = %+v", r)
	}
	fake.AddPrefixResponse("kubectl get configmap", "", errors.New("timeout"))
	if r := PoolRules(fake, "ns", "desk", ""); len(r.List()) != len(RuleNames) {
		t.Errorf("rules after an error = %+v", r)
	}
}

func TestClaim_GivesBackWhatItCannotLimit(t *testing.T) {
	s := displayPool(t, false)
	setRules(t, "clipboard=off")
	s.objects["vm/desk-1"]["spec"].(simObject)["template"].(simObject)["metadata"].(simObject)["annotations"].(simObject)["hooks.kubevirt.io/hookSidecars"] = "{"
	if name, err := Claim(simNS, "desk", "alice"); err == nil {
		t.Fatalf("Claim gave %s, whose display nobody can limit", name)
	}
	s.isFree("desk-1")
	if s.vmis["desk-1"] != nil {
		t.Error("the desktop runs")
	}
}

// A desktop that a scale adds has the rules before somebody can claim it.
func TestRules_OfADesktopThatAScaleAdds(t *testing.T) {
	s := displayPool(t, true)
	setRules(t, "clipboard=off,files=off")
	if _, err := ScalePool(simNS, "desk", ScaleOpts{Size: 3}); err != nil {
		t.Fatal(err)
	}
	v, _, err := getVM(simNS, "desk-3")
	if err != nil || v.Metadata.Annotations[annoRules] != "clipboard,files" {
		t.Errorf("the marks are %v, %v", v.Metadata.Annotations, err)
	}
	for _, who := range []string{"alice", "bob", "carol"} {
		name := takeDesk(t, who)
		if got := s.startedWith(name); got != "folder,printer" {
			t.Errorf("%s allows %q", name, got)
		}
	}
}
