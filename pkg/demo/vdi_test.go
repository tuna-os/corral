package demo

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/vdi"
)

// The updates of the demo desktops end by themselves.
func TestDesktopUpdatesEnd(t *testing.T) {
	d := newDemoCluster()
	d.addDesktopPools("you@example.com", "ben@example.com")
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	d.desks.now = func() time.Time { return now }
	d.advance()

	mine := d.desks.leases["corral-vdi-office-1"]
	mine.Annotations[nowMark] = mine.Annotations[readyMark] // the yes
	d.advance()
	now = now.Add(restartTime)
	d.advance()
	if mine.Annotations[readyMark] != "" || mine.Annotations[nowMark] != "" {
		t.Errorf("the update after a yes did not end: %v", mine.Annotations)
	}

	now = now.Add(awayTime)
	d.advance()
	other := d.desks.leases["corral-vdi-office-2"]
	if other.Annotations[releaseMark] != "" || other.Annotations[stoppedMark] == "" {
		t.Errorf("the update of the desktop that nobody uses did not end: %v", other.Annotations)
	}
	if v := d.find("office-2", poolNS); v.Status != "Stopped" {
		t.Errorf("office-2 is %s", v.Status)
	}
	if d.desks.leases["corral-vdi-lab-3"] != nil {
		t.Error("the free desktop is still reserved")
	}
}

// The demo has a newer template for its ephemeral pool.
func TestDemoPoolGetsNewImage(t *testing.T) {
	d := newDemoCluster()
	d.addDesktopPools("you@example.com", "ben@example.com")
	vdi.SetRunner(d)
	t.Cleanup(func() { vdi.SetRunner(shell.Real{}) })
	done, err := vdi.GiveImage(poolNS, "lab", vdi.NewImage{From: labTemplate + "-2"})
	if err != nil || strings.Join(done.Renewed, " ") != "lab-1 lab-2" || strings.Join(done.Later, " ") != "lab-3" {
		t.Fatalf("%+v, %v", done, err)
	}
	if now, err := vdi.TemplateOf(poolNS, "lab"); err != nil || now.Golden != labTemplate+"-2" {
		t.Errorf("%+v, %v", now, err)
	}
}

// A pool of the demo gets the size that somebody enters, up and down.
func TestDemoPoolFollowsTheDemand(t *testing.T) {
	d := newDemoCluster()
	d.addDesktopPools("you@example.com", "ben@example.com")
	vdi.SetRunner(d)
	var later atomic.Int64 // a pool gets smaller only after some minutes
	now := func() time.Time { return time.Now().Add(time.Duration(later.Load())) }
	b := vdi.NewBroker(vdi.KubeCluster(), vdi.BrokerConfig{Now: now, Namespaces: []string{poolNS}, EveryoneAdmin: true})
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		b.Run(ctx, 50*time.Millisecond, func(err error) { t.Log(err) })
	}()
	t.Cleanup(func() {
		stop()
		<-ended
		vdi.SetRunner(shell.Real{})
	})

	root, pool := vdi.Actor{Identity: "you@example.com", Admin: true}, vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: poolNS, Name: "office"}
	for _, ready := range []int{3, 1} { // two people have one already
		form, err := b.PoolSize(root, pool)
		if err != nil {
			t.Fatal(err)
		}
		form.Fixed, form.Min, form.Max, form.Ready = false, 1, 6, ready
		if _, err := b.SizePool(root, pool, form); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(60 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			pools, err := b.Pools(root)
			if err != nil {
				t.Fatal(err)
			}
			if p := pools[1]; p.Name == "office" && p.Members == 2+ready && p.Claimed == 2 {
				break
			}
			if ready == 1 {
				later.Add(int64(20 * time.Second))
			}
			if time.Now().After(end) {
				t.Fatalf("%d ready: %+v", ready, pools)
			}
		}
	}
}
