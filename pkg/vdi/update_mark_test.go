package vdi_test

import (
	"errors"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
)

// Another program updates the desktop of a person who is away. It runs in that
// time and restarts, so the person must not get into it, and the policy must not
// stop it.
func TestUpdateMark(t *testing.T) {
	clk, c, b := slowEnv(t, vdi.PoolModePersistent, 1, 0)
	holder, root := person(1), vdi.Actor{Identity: "root@example.com", Admin: true}
	cl, _ := c.Claim(desk1)
	cl.Release = vdi.ReleaseMark{By: "updater", Until: clk.Now().Add(20 * time.Minute), Action: vdi.ActionUpdate}
	c.SetClaim(cl)

	_, claimErr := b.Claim(holder, vmPool)
	_, startErr := b.Start(holder, desk1)
	_, connectErr := b.Connect(holder, desk1, nil)
	_, releaseErr := b.BeginRelease(holder, desk1)
	for what, err := range map[string]error{
		"claim": claimErr, "start": startErr, "connect": connectErr, "release": releaseErr,
		"console": b.AuthorizeConsole(holder, "vdi", "desk-1"),
	} {
		if !errors.Is(err, vdi.ErrUpdating) {
			t.Errorf("%s during the update: %v", what, err)
		}
	}
	if err := b.AuthorizeConsole(root, "vdi", "desk-1"); err != nil {
		t.Errorf("an admin: %v", err)
	}
	if err := b.AuthorizeConsole(person(2), "vdi", "desk-1"); !errors.Is(err, vdi.ErrForbidden) {
		t.Errorf("somebody else: %v", err)
	}
	if d, err := b.Desktop(holder, desk1); err != nil || !d.Updating {
		t.Errorf("the desktop: %+v, %v", d, err)
	}

	clk.Advance(19 * time.Minute)
	if err := b.Reconcile(); err != nil || !c.Running(desk1) {
		t.Fatalf("the policy stopped it during the update: %v", err)
	}

	// The program died. Corral stops the desktop, and its person has it again.
	clk.Advance(2 * time.Minute)
	if err := b.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if now, _ := c.Claim(desk1); c.Running(desk1) || now.Holder != holder.Identity || now.Release.Asked() {
		t.Fatalf("after the program died: running %v, claim %+v", c.Running(desk1), now)
	}
	if d, err := b.Start(holder, desk1); err != nil || !d.Running || d.Updating {
		t.Fatalf("start after it: %+v, %v", d, err)
	}
	if err := b.AuthorizeConsole(holder, "vdi", "desk-1"); err != nil {
		t.Errorf("console after it: %v", err)
	}
}
