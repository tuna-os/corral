package vdi

import (
	"errors"
	"strings"
	"testing"
)

func TestPoolSize(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	root, b := Actor{Identity: "root", Admin: true}, simBroker(0)
	first, err := b.PoolSize(root, editPool)
	if err != nil || !first.Fixed || first.Version == "" {
		t.Fatalf("%+v, %v", first, err)
	}
	next := PoolSize{Version: first.Version, Min: 2, Max: 9, Ready: 1, Busy: "mon-fri 07:00-10:00 Europe/Berlin", BusyMin: 5}
	done, err := b.SizePool(root, editPool, next)
	if err != nil || done.Fixed || done.Max != 9 || done.BusyMin != 5 || done.Version == first.Version {
		t.Fatalf("%+v, %v", done, err)
	}
	config, err := SettingsOf(simNS, "desk")
	if err != nil || config.Settings.Scale == nil || config.Settings.Scale.String() != "2 to 9, with 1 ready; at least 5 mon-fri 07:00-10:00 Europe/Berlin" ||
		config.Settings.Source.From != "golden" {
		t.Fatalf("%+v, %v", config.Settings, err)
	}

	// The form that another admin still has open.
	if _, err := b.SizePool(root, editPool, PoolSize{Version: first.Version, Min: 1, Max: 3}); !errors.Is(err, ErrPoolChanged) {
		t.Errorf("an old form: %v", err)
	}
	if _, err := b.SizePool(root, editPool, next); err != nil {
		t.Errorf("the same form again: %v", err)
	}
	// The two forms are about different things, so one does not make the other old.
	form := formOf(t)
	fixed, err := b.SizePool(root, editPool, PoolSize{Version: done.Version, Fixed: true, Max: 40})
	if err != nil || fixed != first {
		t.Errorf("fixed: %+v, %v", fixed, err)
	}
	if _, err := b.EditPool(root, editPool, form); err != nil {
		t.Errorf("the other form: %v", err)
	}
	if n := len(s.members()); n != 1 {
		t.Errorf("a form made or deleted desktops: %d", n)
	}
}

func TestPoolSize_Refuses(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	root, b := Actor{Identity: "root", Admin: true}, simBroker(0)
	first, err := b.PoolSize(root, editPool)
	if err != nil {
		t.Fatal(err)
	}
	before, good := s.spec(), PoolSize{Version: first.Version, Min: 1, Max: 3, Ready: 1}
	if _, err := b.PoolSize(Actor{Identity: "alice"}, editPool); !errors.Is(err, ErrNotAdmin) {
		t.Errorf("alice reads: %v", err)
	}
	if _, err := b.SizePool(Actor{Identity: "alice"}, editPool, good); !errors.Is(err, ErrNotAdmin) {
		t.Errorf("alice writes: %v", err)
	}
	if _, err := b.SizePool(root, PoolRef{Kind: PoolKindVM, Namespace: "kube-system", Name: "desk"}, good); !errors.Is(err, ErrPoolNotFound) {
		t.Errorf("a namespace that the broker does not serve: %v", err)
	}
	for what, change := range map[string]func(*PoolSize){
		"nothing said":     func(e *PoolSize) { *e = PoolSize{Version: e.Version} },
		"no minimum":       func(e *PoolSize) { e.Min = 0 },
		"too many ready":   func(e *PoolSize) { e.Ready = 4 },
		"no time zone":     func(e *PoolSize) { e.Busy, e.BusyMin = "mon 07:00-10:00", 2 },
		"no hours":         func(e *PoolSize) { e.BusyMin = 2 },
		"no more desktops": func(e *PoolSize) { e.Busy, e.BusyMin = "daily 07:00-10:00 UTC", 1 },
	} {
		e := good
		change(&e)
		if _, err := b.SizePool(root, editPool, e); !errors.Is(err, ErrPoolEdit) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if s.spec() != before {
		t.Errorf("the pool changed: %s", s.spec())
	}

	// Nobody knows what a pool of an older Corral is made from.
	delete(s.objects, "configmap/corral-vdi-pool-desk")
	delete(sub(meta(s.objects["vm/desk-1"]), "annotations"), annoSettings)
	if _, err := b.SizePool(root, editPool, good); !errors.Is(err, ErrPoolEdit) || !strings.Contains(err.Error(), "--from") {
		t.Errorf("no template: %v", err)
	}
}
