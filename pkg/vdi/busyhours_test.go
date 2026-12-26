package vdi

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestBusyHours(t *testing.T) {
	for _, c := range []struct {
		when, at string // at is in UTC. 2026-12-28 is a Monday.
		want     bool
	}{
		{"mon-fri 07:00-10:00 UTC", "2026-12-28T06:59:59Z", false},
		{"mon-fri 07:00-10:00 UTC", "2026-12-28T07:00:00Z", true},
		{"mon-fri 07:00-10:00 UTC", "2026-12-28T09:59:59Z", true},
		{"mon-fri 07:00-10:00 UTC", "2026-12-28T10:00:00Z", false},
		{"mon-fri 07:00-10:00 UTC", "2026-12-27T08:00:00Z", false},
		{"Mon,WED 07:00-10:00 UTC", "2026-12-30T08:00:00Z", true},
		{"mon,wed 07:00-10:00 UTC", "2026-12-29T08:00:00Z", false},
		{"sat-mon 07:00-10:00 UTC", "2026-12-27T08:00:00Z", true},
		{"sat-mon 07:00-10:00 UTC", "2026-12-29T08:00:00Z", false},
		{"daily 00:00-24:00 UTC", "2026-12-29T23:59:59Z", true},
		// The day is the one on which the hours begin.
		{"mon 22:00-06:00 UTC", "2026-12-28T23:00:00Z", true},
		{"mon 22:00-06:00 UTC", "2026-12-29T05:59:00Z", true},
		{"mon 22:00-06:00 UTC", "2026-12-28T05:00:00Z", false},
		{"mon 22:00-06:00 UTC", "2026-12-29T22:00:00Z", false},
		{"sat 22:00-06:00 UTC", "2026-12-27T05:00:00Z", true}, // into Sunday
		// 07:00 stays 07:00 when the clocks change.
		{"mon-fri 07:00-10:00 Europe/Berlin", "2026-07-06T05:00:00Z", true},
		{"mon-fri 07:00-10:00 Europe/Berlin", "2026-12-28T05:00:00Z", false},
		{"mon-fri 07:00-10:00 Europe/Berlin", "2026-12-28T06:00:00Z", true},
		{"mon 07:00-10:00 Pacific/Auckland", "2026-12-27T18:00:00Z", true},
	} {
		w, err := parseBusyHours(c.when)
		if err != nil {
			t.Errorf("%s: %v", c.when, err)
			continue
		}
		at, err := time.Parse(time.RFC3339, c.at)
		if err != nil {
			t.Fatal(err)
		}
		if got := w.holds(at); got != c.want {
			t.Errorf("%s at %s = %v", c.when, c.at, got)
		}
	}
	for _, bad := range []string{
		"", "mon-fri", "mon-fri 07:00-10:00", "mon-fri 07:00-10:00 Local", "mon-fri 07:00-10:00 Europe/Nowhere", "mon-fri 07:00-10:00 ../UTC",
		"mo 07:00-10:00 UTC", "mon- 07:00-10:00 UTC", ",mon 07:00-10:00 UTC", "mon 7-10 UTC", "mon 7:00-10:00 UTC", "mon 07:00 UTC", "mon 07:60-10:00 UTC",
		"mon 07:00-24:01 UTC", "mon 24:00-07:00 UTC", "mon 07:00-07:00 UTC", "mon +7:00-10:00 UTC", "mon 07:00-10:00 UTC x",
	} {
		if _, err := parseBusyHours(bad); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
}

// The clock of a synctest starts on Saturday, 2000-01-01 at 00:00 UTC.
func TestScaling_BusyHours(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := scalingPool(t, 1, CreateOpts{Size: 1, Ephemeral: true}, ScaleRule{Min: 1, Max: 6, Ready: 1}, time.Second)
		n, when := func(i int) *int { return &i }, "sat 07:00-10:00 UTC"
		if _, err := SetScaling(simNS, "desk", ScaleChange{Busy: &when, BusyMin: n(4)}); err != nil {
			t.Fatal(err)
		}
		b, stop := runBroker()
		defer stop()
		status := func() PoolScaling {
			t.Helper()
			pools, err := b.Pools(Actor{Identity: "alice"})
			if err != nil || len(pools) != 1 || pools[0].Scale == nil {
				t.Fatalf("pools = %+v, %v", pools, err)
			}
			return *pools[0].Scale
		}
		time.Sleep(6*time.Hour + 55*time.Minute)
		s.has("desk-1")
		if got := status(); got.Busy || got.Min != 1 {
			t.Errorf("before: %+v", got)
		}
		time.Sleep(15 * time.Minute) // 07:10
		s.has("desk-1 desk-2 desk-3 desk-4")
		if got := status(); !got.Busy || got.Min != 4 {
			t.Errorf("in the busy hours: %+v", got)
		}
		// People who come use up the desktops that are there, and no more are made.
		for _, who := range []string{"alice", "bob"} {
			if _, err := b.Claim(Actor{Identity: who}, deskPool); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(2 * time.Hour) // 09:10
		s.has("desk-1 desk-2 desk-3 desk-4")
		time.Sleep(55 * time.Minute) // 10:05: too many, but not long enough
		s.has("desk-1 desk-2 desk-3 desk-4")
		time.Sleep(15 * time.Minute) // 10:20: two people, and one ready
		s.look(func() {
			if got := s.members(); len(got) != 3 {
				s.fatalf("after the busy hours: %v", got)
			}
		})
		if got := status(); got.Busy || got.InUse != 2 || got.Free != 1 {
			t.Errorf("after: %+v", got)
		}
	})
}

func TestSetScaling_BusyHours(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := scalingPool(t, 1, CreateOpts{Size: 1}, ScaleRule{Min: 2, Max: 9, Ready: 1}, time.Millisecond)
		n, str := func(i int) *int { return &i }, func(s string) *string { return &s }
		when := "mon-fri 07:00-10:00 Europe/Berlin"
		for name, c := range map[string]ScaleChange{
			"no minimum": {Busy: &when}, "no hours": {BusyMin: n(5)}, "not more": {Busy: &when, BusyMin: n(2)},
			"over the maximum": {Busy: &when, BusyMin: n(10)}, "no time zone": {Busy: str("mon 07:00-10:00"), BusyMin: n(5)},
		} {
			if _, err := SetScaling(simNS, "desk", c); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
		if strings.Contains(s.spec(), "busy") {
			t.Errorf("without busy hours, an older Corral must read it: %s", s.spec())
		}
		rule, err := SetScaling(simNS, "desk", ScaleChange{Busy: &when, BusyMin: n(5)})
		if err != nil || rule.String() != "2 to 9, with 1 ready; at least 5 mon-fri 07:00-10:00 Europe/Berlin" {
			t.Errorf("rule = %q, %v", rule, err)
		}
		if _, err := SetScaling(simNS, "desk", ScaleChange{Max: n(4)}); err == nil {
			t.Error("a maximum below the busy hours is accepted")
		}
		if rule, err = SetScaling(simNS, "desk", ScaleChange{BusyMin: n(6)}); err != nil || rule.Busy != (BusyHours{When: when, Min: 6}) {
			t.Errorf("another minimum = %v, %v", rule, err)
		}
		if rule, err = SetScaling(simNS, "desk", ScaleChange{Busy: str("")}); err != nil || rule != (ScaleRule{Min: 2, Max: 9, Ready: 1}) {
			t.Errorf("none = %v, %v", rule, err)
		}
	})
}
