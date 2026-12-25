package vdi_test

import (
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
	"github.com/tuna-os/corral/pkg/vdi/vditest"
)

// lateCluster takes 14 minutes for the first write of a mark.
type lateCluster struct {
	*vditest.Cluster
	clk  *clock
	late bool
	left time.Duration // of the mark, when the release begins
}

func (c *lateCluster) UpdateClaim(cl vdi.MemberClaim) (bool, error) {
	if !c.late && cl.Release.Asked() {
		c.late = true
		c.clk.Advance(14 * time.Minute)
	}
	return c.Cluster.UpdateClaim(cl)
}

func (c *lateCluster) ReleaseMember(cl vdi.MemberClaim) error {
	c.left = cl.Release.Until.Sub(c.clk.Now())
	return c.Cluster.ReleaseMember(cl)
}

// A mark that was written late would let another server begin the same release
// while it runs. So it is written again before the release begins.
func TestRelease_AMarkThatCameLateIsRenewed(t *testing.T) {
	clk := &clock{now: t0}
	c := &lateCluster{Cluster: vditest.New(clk.Now), clk: clk}
	c.AddPool(vmPool, vdi.PoolModeEphemeral, 1)
	b := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, DisconnectGrace: grace})
	if _, err := b.Claim(person(1), vmPool); err != nil {
		t.Fatal(err)
	}
	b.ConsoleOpened("vdi", "desk-1")()
	clk.Advance(grace)
	if err := b.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if c.Holder(desk1) != "" || c.left != 15*time.Minute {
		t.Errorf("the desktop belongs to %q, and the release began with %v left", c.Holder(desk1), c.left)
	}
}
