package vdi

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// A desktop that the broker makes is like the others: it knows that the pool has
// settings and rules, and it holds its node.
func TestScaling_NewDesktopsHaveAllMarks(t *testing.T) {
	for _, ephemeral := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			s := scalingPool(t, 1, CreateOpts{Size: 1, Ephemeral: ephemeral}, ScaleRule{Min: 1, Max: 3, Ready: 0}, 10*time.Millisecond)
			setRules(t, "clipboard=off,usb=off")
			setRule(t, ScaleRule{Min: 2, Max: 3, Ready: 0})
			_, stop := runBroker()
			defer stop()
			time.Sleep(5 * time.Minute)
			s.has("desk-1 desk-2")
			s.look(func() {
				vm := s.objects["vm/desk-2"]
				marks := sub(meta(vm), "annotations")
				if marks[annoSettings] != "true" || marks[annoRules] != "clipboard,usb" {
					t.Errorf("ephemeral %v: the marks of the new desktop are %v", ephemeral, marks)
				}
				if !hasMarks(templateMarks(vm)) {
					t.Errorf("ephemeral %v: an autoscaler can empty the node of the new desktop", ephemeral)
				}
			})
		})
	}
}

// A person whom the pool does not let in cannot see it, nor make it grow.
func TestScaling_OnlyForPeopleOfThePool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := scalingPool(t, 1, CreateOpts{Size: 1}, ScaleRule{Min: 1, Max: 3, Ready: 0}, 10*time.Millisecond)
		if _, err := ChangeSettings(simNS, "desk", func(p *PoolSettings) error { p.Allow = AllowList{"alice"}; return nil }); err != nil {
			t.Fatal(err)
		}
		b, stop := runBroker()
		defer stop()
		time.Sleep(time.Minute)
		if _, err := b.Claim(Actor{Identity: "alice"}, deskPool); err != nil {
			t.Fatal(err)
		}
		bob := Actor{Identity: "bob"}
		if pools, err := b.Pools(bob); err != nil || len(pools) != 0 {
			t.Errorf("bob sees %+v, %v", pools, err)
		}
		if _, err := b.Claim(bob, deskPool); !errors.Is(err, ErrPoolNotFound) || errors.As(err, new(*MakingError)) {
			t.Errorf("bob's claim = %v", err)
		}
		time.Sleep(10 * time.Minute)
		s.has("desk-1")
		if pools, err := b.Pools(Actor{Identity: "alice"}); err != nil || len(pools) != 1 || pools[0].Scale == nil {
			t.Errorf("alice sees %+v, %v", pools, err)
		}
	})
}

// The last desktop of a pool is taken, and the next person hears at once that
// the pool is full. The broker does not look at the pool in between.
func TestScaling_FullAfterTheLastClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := scalingPool(t, 1, CreateOpts{Size: 2}, ScaleRule{Min: 1, Max: 2, Ready: 1}, time.Millisecond)
		b := simBroker(0)
		if err := b.Reconcile(); err != nil {
			t.Fatal(err)
		}
		for _, who := range []string{"alice", "bob"} {
			if _, err := b.Claim(Actor{Identity: who}, deskPool); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := b.Claim(Actor{Identity: "carol"}, deskPool); !errors.Is(err, ErrPoolExhausted) || errors.As(err, new(*MakingError)) {
			t.Errorf("claim of a full pool = %v", err)
		}
		s.has("desk-1 desk-2")
	})
}
