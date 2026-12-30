package vdi

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

var editPool = PoolRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk"}

func formOf(t *testing.T) PoolEdit {
	t.Helper()
	e, err := kubeBrokerCluster{}.PoolForm(editPool)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestPoolEdit(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	first := formOf(t)
	if !first.Everybody || len(first.Allow) != 0 || first.Version == "" {
		t.Fatalf("a new pool: %+v", first)
	}
	next := first
	next.Description, next.Everybody, next.Allow = "Design", false, []string{"alice", "group:design"}
	next.RulesOff, next.Idle, next.DisconnectGrace = []string{"usb", "clipboard"}, "30m", "4h"
	done, err := kubeBrokerCluster{}.EditPool(editPool, next)
	if err != nil || done.Warning != "" {
		t.Fatalf("%+v, %v", done, err)
	}
	now := formOf(t)
	if now.Version != done.Version || now.Version == first.Version || now.Description != "Design" || now.Everybody ||
		!slices.Equal(now.Allow, next.Allow) || !slices.Equal(now.RulesOff, []string{"clipboard", "usb"}) || now.Idle != "30m" || now.DisconnectGrace != "4h" {
		t.Errorf("now = %+v", now)
	}
	if !strings.Contains(s.spec(), `"source":{"from":"golden"`) {
		t.Errorf("the rest of the settings is gone: %s", s.spec())
	}
	if sub(meta(s.objects["vm/desk-1"]), "annotations")[annoRules] == nil {
		t.Error("the desktop has no mark for the rules")
	}

	// Another admin still sees the first form, and must not open the pool with it.
	old := first
	old.Description = "mine"
	if _, err := (kubeBrokerCluster{}).EditPool(editPool, old); !errors.Is(err, ErrPoolChanged) {
		t.Errorf("an old form: %v", err)
	}
	if got := formOf(t); got.Version != now.Version {
		t.Errorf("an old form changed the pool: %+v", got)
	}
	// The same form once more, because its answer got lost.
	if _, err := (kubeBrokerCluster{}).EditPool(editPool, next); err != nil {
		t.Errorf("the same form again: %v", err)
	}
}

// After each step that can fail, the pool is not open to more people than one of
// the two forms says, and the same form can be saved again.
func TestPoolEdit_FaultAtEachStep(t *testing.T) {
	for _, fault := range []simFault{simFailBefore, simFailAfter, simCrash} {
		for step := 1; ; step++ {
			s := settingsPool(t, CreateOpts{Size: 1})
			next := formOf(t)
			next.Everybody, next.Allow, next.RulesOff = false, []string{"group:design"}, []string{"clipboard"}
			base, hit := s.calls, false
			s.inject = func(n int, _ string) simFault {
				if n == base+step {
					hit = true
					return fault
				}
				return simOK
			}
			s.runAll(func() { _, _ = kubeBrokerCluster{}.EditPool(editPool, next) })
			s.inject = nil
			if !hit {
				if step < 5 {
					t.Errorf("only %d steps", step)
				}
				break
			}
			done, err := kubeBrokerCluster{}.EditPool(editPool, next)
			if err != nil || done.Warning != "" || done.Everybody {
				t.Fatalf("%v at step %d: %+v, %v\n%s", fault, step, done, err, strings.Join(s.log, "\n"))
			}
			if access, err := accessOf(simNS, "desk"); err != nil || !slices.Equal(access.Allow, next.Allow) {
				t.Fatalf("step %d: %+v, %v", step, access, err)
			}
			if sub(meta(s.objects["vm/desk-1"]), "annotations")[annoRules] == nil {
				t.Fatalf("step %d: the desktop has no mark for the rules", step)
			}
		}
	}
}

func TestPoolEdit_WhoMay(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	root, form := Actor{Identity: "root", Admin: true}, formOf(t)
	b := simBroker(0)
	list := form
	list.Everybody, list.Allow = false, []string{"alice"}
	before := s.spec()

	if _, err := b.PoolForm(Actor{Identity: "alice"}, editPool); !errors.Is(err, ErrNotAdmin) {
		t.Errorf("alice reads: %v", err)
	}
	if _, err := b.EditPool(Actor{Identity: "alice"}, editPool, list); !errors.Is(err, ErrNotAdmin) {
		t.Errorf("alice writes: %v", err)
	}
	if _, err := b.EditPool(Actor{Admin: true}, editPool, list); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("nobody writes: %v", err)
	}
	for _, other := range []PoolRef{{Kind: PoolKindCT, Namespace: simNS, Name: "desk"}, {Kind: PoolKindVM, Namespace: "kube-system", Name: "desk"}} {
		if _, err := b.EditPool(root, other, list); !errors.Is(err, ErrPoolNotFound) {
			t.Errorf("%s: %v", other.ID(), err)
		}
	}
	for what, change := range map[string]func(*PoolEdit){
		"nobody":             func(e *PoolEdit) { e.Everybody = false },
		"a list and all":     func(e *PoolEdit) { e.Allow = []string{"alice"} },
		"an empty name":      func(e *PoolEdit) { e.Everybody, e.Allow = false, []string{""} },
		"a rule nobody has":  func(e *PoolEdit) { e.RulesOff = []string{"sound"} },
		"a time":             func(e *PoolEdit) { e.Idle = "soon" },
		"two lines":          func(e *PoolEdit) { e.Description = "a\nb" },
		"a grace below zero": func(e *PoolEdit) { e.DisconnectGrace = "-1h" },
	} {
		e := form
		change(&e)
		if _, err := b.EditPool(root, editPool, e); !errors.Is(err, ErrPoolEdit) {
			t.Errorf("%s: %v", what, err)
		}
	}
	b.everyoneAdmin = true
	if _, err := b.EditPool(root, editPool, list); !errors.Is(err, ErrAccessNeedsAdmins) {
		t.Errorf("a server without admins: %v", err)
	}
	if s.spec() != before {
		t.Errorf("the pool changed: %s", s.spec())
	}
	b.everyoneAdmin = false
	if _, err := b.EditPool(root, editPool, list); err != nil {
		t.Error(err)
	}
}
