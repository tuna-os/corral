package vdi_test

import (
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

func TestVisit_ThePersonSeesIt(t *testing.T) {
	b, c, events := newBroker(t)
	mustClaim(t, b, alice, vmPool)
	open := func(a vdi.Actor) {
		t.Helper()
		if err := b.AuthorizeConsole(a, "vdi", "desk-1"); err != nil {
			t.Fatal(err)
		}
	}
	open(alice)
	if d, _ := b.Desktop(alice, desk1); d.Visitor != "" {
		t.Fatalf("alice visits herself: %+v", d)
	}
	open(admin)
	open(admin) // the page asks again
	if d, _ := b.Desktop(alice, desk1); d.Visitor != admin.Identity || d.VisitedAt == nil || !d.VisitedAt.Equal(t0) {
		t.Fatalf("desktop = %+v", d)
	}
	visits := 0
	for _, e := range *events {
		if e.Action == "visit" && e.Actor == admin.Identity && e.Holder == alice.Identity {
			visits++
		}
	}
	if visits != 1 {
		t.Errorf("%d visits in the audit log", visits)
	}
	if err := release(t, b, admin, desk1); err != nil {
		t.Fatal(err)
	}
	mustClaim(t, b, bob, vmPool)
	if d, _ := b.Desktop(bob, desk1); d.Visitor != "" {
		t.Error("bob sees a visit to alice")
	}
	c.FailUpdates(1)
	if err := b.AuthorizeConsole(admin, "vdi", "desk-1"); err == nil {
		t.Error("the screen opens although bob cannot hear of it")
	}
}
