package vdi

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// The whole decision, as a table: whom a pool lets in.
func TestPoolAccess_Decide(t *testing.T) {
	const oidc = "https://idp.example.com|Ab12"
	broken := errors.New("cannot read")
	alice := Actor{Identity: "alice@example.com"}
	design := []string{"group:design"}
	list := map[string][]string{"design": {"Alice@Example.com", "basic|dora"}}
	for _, tc := range []struct {
		what     string
		actor    Actor
		access   PoolAccess
		readErr  error
		everyone bool // everybody is an admin
		want     error
	}{
		{"no rule", alice, PoolAccess{}, nil, false, nil},
		{"no rule, no admins on the server", alice, PoolAccess{}, nil, true, nil},
		{"no rule, another server", Actor{Identity: "corral-peer", Admin: true, Service: true}, PoolAccess{}, nil, false, nil},

		{"their login", alice, PoolAccess{Allow: []string{"bob", "alice@example.com"}}, nil, false, nil},
		{"their login in other letters", Actor{Identity: "ALICE@example.com"}, PoolAccess{Allow: []string{"Alice@Example.com"}}, nil, false, nil},
		{"their verified email", Actor{Identity: oidc, Email: "alice@example.com"}, PoolAccess{Allow: []string{"alice@example.com"}}, nil, false, nil},
		{"their OIDC login", Actor{Identity: oidc}, PoolAccess{Allow: []string{oidc}}, nil, false, nil},
		{"another login", alice, PoolAccess{Allow: []string{"bob@example.com"}}, nil, false, ErrNoAccess},
		{"a part of the login", alice, PoolAccess{Allow: []string{"alice"}}, nil, false, ErrNoAccess},
		{"no login and no email", Actor{}, PoolAccess{Allow: []string{"alice@example.com"}}, nil, false, ErrNoAccess},

		{"a group of the sign-in", Actor{Identity: oidc, Groups: []string{"ops", "design"}}, PoolAccess{Allow: design}, nil, false, nil},
		{"a group in other letters", Actor{Identity: oidc, Groups: []string{"Design"}}, PoolAccess{Allow: design}, nil, false, ErrNoAccess},
		{"no groups", alice, PoolAccess{Allow: design}, nil, false, ErrNoAccess},
		{"a group on the list of Corral", alice, PoolAccess{Allow: design, Groups: list}, nil, false, nil},
		{"a password login on the list", Actor{Identity: "basic|dora"}, PoolAccess{Allow: design, Groups: list}, nil, false, nil},
		{"not on the list", Actor{Identity: "bob"}, PoolAccess{Allow: design, Groups: list}, nil, false, ErrNoAccess},
		{"the list wins over the sign-in", Actor{Identity: oidc, Groups: []string{"design"}}, PoolAccess{Allow: design, Groups: list}, nil, false, ErrNoAccess},
		{"an empty group on the list wins too", Actor{Identity: oidc, Groups: []string{"design"}}, PoolAccess{Allow: design, Groups: map[string][]string{"design": nil}}, nil, false, ErrNoAccess},
		{"another group on the list changes nothing", Actor{Identity: oidc, Groups: []string{"design"}}, PoolAccess{Allow: design, Groups: map[string][]string{"ops": nil}}, nil, false, nil},

		{"a login that looks like the group", Actor{Identity: "group:design"}, PoolAccess{Allow: design}, nil, false, ErrNoAccess},
		{"a login with the name of the group", Actor{Identity: "design", Email: "design"}, PoolAccess{Allow: design}, nil, false, ErrNoAccess},
		{"a group with the name of the login", Actor{Identity: oidc, Groups: []string{"alice@example.com"}}, PoolAccess{Allow: []string{"alice@example.com"}}, nil, false, ErrNoAccess},

		{"an admin", Actor{Identity: "root", Admin: true}, PoolAccess{Allow: design}, nil, false, nil},
		{"another server", Actor{Identity: "corral-peer", Admin: true, Service: true}, PoolAccess{Allow: design}, nil, false, ErrNoAccess},
		{"another server that is on the list", Actor{Identity: "corral-peer", Admin: true, Service: true}, PoolAccess{Allow: []string{"corral-peer"}}, nil, false, ErrNoAccess},
		{"no admins on the server", Actor{Identity: "alice@example.com", Admin: true}, PoolAccess{Allow: []string{"alice@example.com"}}, nil, true, ErrAccessNeedsAdmins},

		{"unreadable", alice, PoolAccess{}, broken, false, ErrNoAccess},
		{"unreadable, on what is known of the list", alice, PoolAccess{Allow: []string{"alice@example.com"}}, broken, false, ErrNoAccess},
		{"unreadable, an admin", Actor{Identity: "root", Admin: true}, PoolAccess{}, broken, false, nil},
		{"unreadable, another server", Actor{Identity: "corral-peer", Admin: true, Service: true}, PoolAccess{}, broken, false, ErrNoAccess},
		{"unreadable, no admins on the server", Actor{Identity: "root", Admin: true}, PoolAccess{}, broken, true, ErrAccessNeedsAdmins},
		{"an entry that is wrong after one that fits", alice, PoolAccess{Allow: []string{"alice@example.com", "Group:design"}}, nil, false, ErrNoAccess},
		{"an entry that is wrong, an admin", Actor{Identity: "root", Admin: true}, PoolAccess{Allow: []string{""}}, nil, false, nil},
	} {
		if got := decideAccess(tc.actor, tc.access, tc.readErr, tc.everyone); !errors.Is(got, tc.want) || (tc.want == nil) != (got == nil) {
			t.Errorf("%s: %v, want %v", tc.what, got, tc.want)
		}
	}
}

func TestPoolAccess_Entries(t *testing.T) {
	for _, ok := range []string{"alice", "alice@example.com", "alice@github", "https://idp.example.com:8443/realm|a b,c", "basic|alice", "passkey|Ab_-", "group:design", "group:/design, print", "group:alice@example.com"} {
		if _, err := parseAllow(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", " ", " alice", "alice ", "alice\n", "a\x00b", "\xff", "alice,bob", "alice bob", "group:", "group: ", "group: design", "Group:design", "GROUP:design", "groups:design", "Group:a|b", "team:design", "group:a\tb"} {
		if e, err := parseAllow(bad); err == nil {
			t.Errorf("%q is accepted as %+v", bad, e)
		}
	}
}

func setAllow(t *testing.T, allow ...string) {
	t.Helper()
	if _, err := SetAccess(simNS, "desk", allow, func(*PoolSettings) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func claimDesk(t *testing.T, who string) {
	t.Helper()
	if _, err := Claim(simNS, "desk", who); err != nil {
		t.Fatal(err)
	}
}

var deskPool = PoolRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk"}

// letsIn asks the broker on the cluster of s.
func letsIn(a Actor) bool {
	return NewBroker(KubeCluster(), BrokerConfig{Namespaces: []string{simNS}}).mayUse(a, deskPool) == nil
}

func TestPoolAccess_SetAndOpenAgain(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1, Ephemeral: true})
	alice, bob := Actor{Identity: "alice"}, Actor{Identity: "bob"}
	if !letsIn(bob) {
		t.Fatal("a new pool is not open")
	}
	setAllow(t, "alice", "group:design")
	if !strings.Contains(s.spec(), `"allow":["alice","group:design"]`) || s.objects["configmap/"+groupsConfig] == nil {
		t.Fatalf("spec = %s, groups = %v", s.spec(), s.objects["configmap/"+groupsConfig])
	}
	if !letsIn(alice) || letsIn(bob) || !letsIn(Actor{Identity: "https://idp|1", Groups: []string{"design"}}) {
		t.Error("the rule does not decide")
	}
	if err := AddToGroup(simNS, "design", []string{"bob", "BOB", "carol"}); err != nil {
		t.Fatal(err)
	}
	if list, err := GroupsOf(simNS); err != nil || !slices.Equal(list.Groups["design"], []string{"bob", "carol"}) {
		t.Fatalf("groups = %+v, %v", list, err)
	}
	if !letsIn(bob) || letsIn(Actor{Identity: "https://idp|1", Groups: []string{"design"}}) {
		t.Error("the list of Corral does not decide about its own group")
	}
	if err := DeleteGroup(simNS, "design"); err == nil || !strings.Contains(err.Error(), `"desk"`) {
		t.Errorf("a group that a pool uses was deleted: %v", err)
	}
	if err := RemoveFromGroup(simNS, "design", []string{"Bob", "carol"}); err != nil || letsIn(bob) {
		t.Errorf("bob left the group and gets in: %v", err)
	}
	if err := RemoveFromGroup(simNS, "design", []string{"bob"}); err == nil {
		t.Error("removed somebody who is not there")
	}
	// Another setting does not touch the rule.
	if _, err := ChangeSettings(simNS, "desk", describe("Design")); err != nil || letsIn(bob) {
		t.Errorf("a new description opened the pool: %v", err)
	}
	if _, err := UpdatePool(simNS, "desk", "golden-2"); err != nil || letsIn(bob) {
		t.Errorf("an update opened the pool: %v", err)
	}
	setAllow(t)
	if !letsIn(bob) || strings.Contains(s.spec(), "allow") {
		t.Errorf("the pool is not open again: %s", s.spec())
	}
	if err := DeleteGroup(simNS, "design"); err != nil {
		t.Error(err)
	}
	for _, bad := range [][]string{{}, {""}, {"alice", "Group:design"}} {
		if _, err := SetAccess(simNS, "desk", bad, func(*PoolSettings) error { return nil }); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
}

// Every way to lose or break the settings leaves only the admins.
func TestPoolAccess_UnreadableIsForAdminsOnly(t *testing.T) {
	alice, root := Actor{Identity: "alice", Groups: []string{"design"}}, Actor{Identity: "root", Admin: true}
	spec := func(allow string) string {
		return `{"version":1,` + allow + `"source":{"from":"golden","mode":"persistent"}}`
	}
	groups := func(s *simKube, data string) {
		o := s.objects["configmap/"+groupsConfig]
		sub(o, "data")["spec"] = data
		s.put("configmap", o)
	}
	for what, breakIt := range map[string]func(s *simKube){
		"the ConfigMap is gone":       func(s *simKube) { delete(s.objects, "configmap/corral-vdi-pool-desk") },
		"no spec":                     func(s *simKube) { delete(sub(s.config(), "data"), "spec") },
		"not JSON":                    func(s *simKube) { s.setData("spec", "{") },
		"an unknown field":            func(s *simKube) { s.setData("spec", spec(`"alow":["alice"],`)) },
		"allow is empty":              func(s *simKube) { s.setData("spec", spec(`"allow":[],`)) },
		"allow is null":               func(s *simKube) { s.setData("spec", spec(`"allow":null,`)) },
		"allow is a text":             func(s *simKube) { s.setData("spec", spec(`"allow":"alice",`)) },
		"an entry is null":            func(s *simKube) { s.setData("spec", spec(`"allow":["alice",null],`)) },
		"an entry is wrong":           func(s *simKube) { s.setData("spec", spec(`"allow":["alice","Group:design"],`)) },
		"allow, and allow again":      func(s *simKube) { s.setData("spec", spec(`"allow":["alice"],"allow":null,`)) },
		"a newer version":             func(s *simKube) { s.setData("spec", `{"version":2}`) },
		"the label is gone":           func(s *simKube) { delete(sub(meta(s.config()), "labels"), labelPool) },
		"the list of groups is gone":  func(s *simKube) { delete(s.objects, "configmap/"+groupsConfig) },
		"the list is not JSON":        func(s *simKube) { groups(s, "x") },
		"the list has no groups":      func(s *simKube) { groups(s, `{"version":1}`) },
		"the list has a wrong login":  func(s *simKube) { groups(s, `{"version":1,"groups":{"ops":["group:design"]}}`) },
		"the list has a wrong name":   func(s *simKube) { groups(s, `{"version":1,"groups":{" design":["alice"]}}`) },
		"the list is of a newer one":  func(s *simKube) { groups(s, `{"version":2,"groups":{}}`) },
		"the list has another field":  func(s *simKube) { groups(s, `{"version":1,"groups":{},"x":1}`) },
		"the API server is not there": func(s *simKube) { s.failBefore = 1 },
	} {
		t.Run(what, func(t *testing.T) {
			s := settingsPool(t, CreateOpts{Size: 2})
			setAllow(t, "alice", "group:design")
			if !letsIn(alice) {
				t.Fatal("alice is on the list and does not get in")
			}
			breakIt(s)
			if letsIn(alice) {
				t.Error("alice gets in")
			}
			if !letsIn(root) {
				t.Error("an admin does not get in")
			}
			everyone := NewBroker(KubeCluster(), BrokerConfig{Namespaces: []string{simNS}, EveryoneAdmin: true})
			if err := everyone.mayUse(root, deskPool); !errors.Is(err, ErrAccessNeedsAdmins) {
				t.Errorf("on a server without admins: %v", err)
			}
		})
	}
}

// A pool whose ConfigMap is gone stays closed, whatever happens to its members,
// until an admin says again who may use it.
func TestPoolAccess_SettingsThatAreGone(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		s := settingsPool(t, CreateOpts{Size: 1, Ephemeral: ephemeral})
		setAllow(t, "alice")
		claimDesk(t, "alice")
		delete(s.objects, "configmap/corral-vdi-pool-desk")
		bob := Actor{Identity: "bob"}
		closed := func(when string) {
			t.Helper()
			if letsIn(bob) {
				t.Errorf("ephemeral %v: bob gets in %s", ephemeral, when)
			}
		}
		closed("while alice has the desktop")
		// While the only member is made again, there is only the claim.
		vm := s.objects["vm/desk-1"]
		delete(s.objects, "vm/desk-1")
		closed("while the desktop is made again")
		s.objects["vm/desk-1"] = vm
		if err := Release(simNS, "desk-1", "alice"); err != nil {
			t.Fatal(err)
		}
		closed("after the release")
		if _, err := ChangeSettings(simNS, "desk", describe("x")); !errors.Is(err, ErrPoolSettings) || !strings.Contains(err.Error(), "--allow") {
			t.Errorf("a new description on a pool without its settings = %v", err)
		}
		if _, err := DescribePool(simNS, "desk"); !errors.Is(err, ErrPoolSettings) {
			t.Errorf("pool show = %v", err)
		}
		if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 1, Ephemeral: ephemeral}); !errors.Is(err, ErrPoolSettings) {
			t.Errorf("pool create again = %v", err)
		}
		closed("after commands that say nothing about access")
		setAllow(t)
		if !letsIn(bob) {
			t.Error("the admin opened the pool, and bob does not get in")
		}
	}
}

// The first setting of an old pool marks its members, and a claim that somebody
// has then keeps the mark on the next change of its Lease.
func TestPoolAccess_MarksAnOldPool(t *testing.T) {
	s := newSim(t, 1)
	s.addPool("desk", 2, true, "")
	bob := Actor{Identity: "bob"}
	if !letsIn(bob) {
		t.Fatal("a pool without settings is not open")
	}
	setAllow(t, "alice")
	claimDesk(t, "alice")
	c, _, err := KubeCluster().GetClaim(MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk-1"})
	if err != nil || c.Settings == "" {
		t.Fatalf("the claim has no mark: %+v, %v", c, err)
	}
	if ok, err := KubeCluster().UpdateClaim(c); err != nil || !ok || meta(s.objects["lease/corral-vdi-desk-1"])["annotations"].(simObject)[annoSettings] != settingsOn {
		t.Errorf("a renewal loses the mark: %v, %v", ok, err)
	}
	if _, err := UpdatePool(simNS, "desk", "golden"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"desk-1", "desk-2"} {
		if meta(s.objects["vm/"+name])["annotations"].(simObject)[annoSettings] != settingsOn {
			t.Errorf("%s has no mark", name)
		}
	}
}

func TestPoolAccess_PoolOf(t *testing.T) {
	settingsPool(t, CreateOpts{Size: 1})
	for name, want := range map[string]string{"desk-1": "desk", "golden": "", "nothing": ""} {
		if got, err := KubeCluster().PoolOf(MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: name}); err != nil || got != want {
			t.Errorf("PoolOf(%s) = %q, %v; want %q", name, got, err, want)
		}
	}
}

// A desktop that a scale adds, and its reservation, have the mark too. It can be
// the only one that is left when the settings get lost.
func TestPoolAccess_ScaledPoolStaysClosed(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		s := settingsPool(t, CreateOpts{Size: 1, Ephemeral: ephemeral})
		setAllow(t, "alice")
		scaleTo(t, s, ScaleOpts{Size: 3})
		for _, name := range []string{"desk-1", "desk-2"} {
			delete(s.objects, "vm/"+name)
		}
		delete(s.objects, "configmap/corral-vdi-pool-desk")
		if letsIn(Actor{Identity: "bob"}) {
			t.Errorf("ephemeral %v: bob gets in through a desktop that the scale added", ephemeral)
		}
		ref := reservationRef(simNS, "desk-3", memberSpec{pool: "desk", settings: settingsOn, leaving: "true"})
		if ref.Annotations[annoSettings] == "" || ref.Annotations[annoLeaving] == "" {
			t.Errorf("marks of a reservation = %v", ref.Annotations)
		}
	}
}
