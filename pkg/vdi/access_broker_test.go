package vdi_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

func poolIDs(t *testing.T, b *vdi.Broker, a vdi.Actor) []string {
	t.Helper()
	pools, err := b.Pools(a)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, p := range pools {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestPoolAccess_ListAndClaim(t *testing.T) {
	b, c, events := newBroker(t)
	c.SetAccess(vmPool, vdi.PoolAccess{Allow: []string{alice.Identity}})
	if got := poolIDs(t, b, alice); !slices.Contains(got, vmPool.ID()) {
		t.Errorf("alice sees %v", got)
	}
	if got := poolIDs(t, b, bob); !slices.Equal(got, []string{ctPool.ID()}) {
		t.Errorf("bob sees %v", got)
	}

	// The same answer as for a pool that is not there.
	nothing := vdi.PoolRef{Kind: vmPool.Kind, Namespace: vmPool.Namespace, Name: "none"}
	_, refused := b.Claim(bob, vmPool)
	_, missing := b.Claim(bob, nothing)
	if !errors.Is(refused, vdi.ErrPoolNotFound) || !errors.Is(missing, vdi.ErrPoolNotFound) ||
		refused.Error() != "pool not found: "+vmPool.ID() || missing.Error() != "pool not found: "+nothing.ID() {
		t.Errorf("refused: %v; missing: %v", refused, missing)
	}
	if e := (*events)[0]; e.Err == nil || e.Err.Error() != refused.Error() || !e.Restricted {
		t.Errorf("audit of the refused claim = %+v", e)
	}
	if (*events)[1].Restricted {
		t.Error("the event of a pool without a rule is hidden")
	}
	if c.Holder(desk1) != "" {
		t.Error("bob has a desktop")
	}

	mustClaim(t, b, alice, vmPool)
	if _, err := b.Desktop(bob, desk1); !errors.Is(err, vdi.ErrNotFound) {
		t.Errorf("bob asks for a desktop of a pool that he may not see: %v", err)
	}
	pools, err := b.Pools(admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pools {
		if p.PoolRef == vmPool && (p.Open || !slices.Equal(p.Allow, []string{alice.Identity})) || p.PoolRef == ctPool && !p.Open {
			t.Errorf("an admin sees %+v", p)
		}
	}
	mine, err := b.Pools(alice)
	if err != nil || slices.ContainsFunc(mine, func(p vdi.PoolStatus) bool { return p.Allow != nil || p.AccessError != "" }) {
		t.Errorf("alice sees who else may use a pool: %+v, %v", mine, err)
	}

	c.FailAccess(vmPool, vdi.ErrPoolSettings)
	if got := poolIDs(t, b, alice); slices.Contains(got, vmPool.ID()) {
		t.Errorf("alice sees a pool with unreadable settings: %v", got)
	}
	if pools, err = b.Pools(admin); err != nil || !slices.ContainsFunc(pools, func(p vdi.PoolStatus) bool { return p.PoolRef == vmPool && p.AccessError != "" && !p.Open }) {
		t.Errorf("an admin does not see the trouble: %+v, %v", pools, err)
	}
	mustClaim(t, b, admin, vmPool)
}

// A person who left the group keeps the claim, and only an admin can end it.
func TestPoolAccess_PersonWhoLeft(t *testing.T) {
	probe := func(vdi.MemberClaim) (string, error) { return "", errors.New("closed") }
	for what, shut := range map[string]func(b *vdi.Broker) error{
		"start":   func(b *vdi.Broker) error { _, err := b.Start(alice, desk1); return err },
		"update":  func(b *vdi.Broker) error { _, err := b.Update(alice, desk1); return err },
		"connect": func(b *vdi.Broker) error { _, err := b.Connect(alice, desk1, probe); return err },
		"console": func(b *vdi.Broker) error { return b.AuthorizeConsole(alice, "vdi", "desk-1") },
	} {
		b, c, _ := newBroker(t)
		c.SetAccess(vmPool, vdi.PoolAccess{Allow: []string{alice.Identity}})
		mustClaim(t, b, alice, vmPool)
		if err := shut(b); err != nil && !errors.Is(err, vdi.ErrNoUpdate) {
			t.Errorf("%s while alice is on the list: %v", what, err)
		}
		for _, change := range []func(){
			func() { c.SetAccess(vmPool, vdi.PoolAccess{Allow: []string{"group:design"}}) },
			func() { c.FailAccess(vmPool, vdi.ErrPoolSettings) },
		} {
			change()
			if err := shut(b); !errors.Is(err, vdi.ErrNoAccess) {
				t.Errorf("%s after alice left: %v", what, err)
			}
			if _, err := b.Claim(alice, vmPool); !errors.Is(err, vdi.ErrPoolNotFound) {
				t.Errorf("claim after alice left: %v", err)
			}
			mine, err := b.Desktops(alice, false)
			if err != nil || len(mine) != 1 || mine[0].AccessError == "" {
				t.Errorf("alice sees %+v, %v", mine, err)
			}
			if err := b.Reconcile(); err != nil || c.Holder(desk1) != alice.Identity {
				t.Errorf("the claim is gone: %v", err)
			}
			if err := b.AuthorizeConsole(admin, "vdi", "desk-1"); err != nil {
				t.Errorf("an admin: %v", err)
			}
		}
		if err := release(t, b, alice, desk1); !errors.Is(err, vdi.ErrKeepsFiles) {
			t.Errorf("alice gives the desktop back: %v", err)
		}
		if err := release(t, b, admin, desk1); err != nil || c.Holder(desk1) != "" {
			t.Errorf("an admin cannot take the desktop back: %v", err)
		}
	}
}

func TestPoolAccess_ServerWithoutAdmins(t *testing.T) {
	_, c, _ := newBroker(t)
	b := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, EveryoneAdmin: true})
	anybody := vdi.Actor{Identity: "alice@example.com", Admin: true}
	mustClaim(t, b, anybody, vmPool)
	c.SetAccess(vmPool, vdi.PoolAccess{Allow: []string{anybody.Identity}})
	probe := func(vdi.MemberClaim) (string, error) { return "", errors.New("closed") }
	for what, call := range map[string]func() error{
		"claim":                    func() error { _, err := b.Claim(anybody, vmPool); return err },
		"start":                    func() error { _, err := b.Start(anybody, desk1); return err },
		"connect":                  func() error { _, err := b.Connect(anybody, desk1, probe); return err },
		"console":                  func() error { return b.AuthorizeConsole(anybody, "vdi", "desk-1") },
		"console of a free member": func() error { return b.AuthorizeConsole(anybody, "vdi", "desk-2") },
	} {
		if err := call(); !errors.Is(err, vdi.ErrAccessNeedsAdmins) {
			t.Errorf("%s: %v", what, err)
		}
	}
	mustClaim(t, b, anybody, ctPool)
	if err := b.AuthorizeConsole(anybody, "vdi", "some-vm"); err != nil {
		t.Errorf("a VM of no pool: %v", err)
	}
	pools, err := b.Pools(anybody)
	if err != nil || len(pools) != 2 || pools[1].AccessError == "" {
		t.Errorf("the list does not say why: %+v, %v", pools, err)
	}
	if err := release(t, b, anybody, desk1); err != nil {
		t.Errorf("release: %v", err)
	}
}

func TestPoolAccess_AnotherServer(t *testing.T) {
	b, c, _ := newBroker(t)
	peer := vdi.Actor{Identity: "corral-peer", Admin: true, Service: true}
	mustClaim(t, b, alice, vmPool)
	for _, name := range []string{"desk-1", "desk-2", "some-vm"} {
		if err := b.AuthorizeConsole(peer, "vdi", name); err != nil {
			t.Errorf("%s of an open pool: %v", name, err)
		}
	}
	c.SetAccess(vmPool, vdi.PoolAccess{Allow: []string{alice.Identity}})
	for _, name := range []string{"desk-1", "desk-2"} {
		if err := b.AuthorizeConsole(peer, "vdi", name); !errors.Is(err, vdi.ErrNoAccess) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := b.AuthorizeConsole(peer, "vdi", "some-vm"); err != nil {
		t.Errorf("a VM of no pool: %v", err)
	}
}
