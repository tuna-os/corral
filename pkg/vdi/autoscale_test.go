package vdi

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestScaleRule_Wanted(t *testing.T) {
	r := ScaleRule{Min: 5, Max: 40, Ready: 3}
	for claimed, want := range map[int]int{0: 5, 2: 5, 3: 6, 10: 13, 37: 40, 38: 40, 41: 40} {
		if got := r.Wanted(claimed); got != want {
			t.Errorf("Wanted(%d) = %d, want %d", claimed, got, want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for i, w := range want {
		if got := retryAfter(i + 1); got != w {
			t.Errorf("after %d failures: %s, want %s", i+1, got, w)
		}
	}
	if retryAfter(1_000_000) != scaleRetryMax {
		t.Error("the wait has no limit")
	}
}

// fakePool is a pool that one broker looks at, with a clock of its own.
type fakePool struct {
	*scaledPool
	now time.Time
}

func newFakePool(rule ScaleRule, report ScaleReport) *fakePool {
	f := &fakePool{&scaledPool{ref: PoolRef{Kind: PoolKindVM, Namespace: "vdi", Name: "desk"}, jobs: map[string]scaleJob{}}, time.Unix(1e9, 0)}
	f.view = PoolView{Rule: rule, Report: report}
	return f
}

// see is a pass that finds these members: c is claimed, f free, u free with
// files, m being made by another broker, h held by an update. It returns the
// steps, such as +desk-3 and -desk-2.
func (f *fakePool) see(members string, after time.Duration) string {
	f.now = f.now.Add(after)
	v := PoolView{Rule: f.view.Rule, Report: f.view.Report}
	for i, c := range members {
		m := ViewMember{Name: fmt.Sprintf("desk-%d", i+1)}
		switch c {
		case '-':
			continue
		case 'c':
		case 'f':
			m.Use, m.Spare = MemberFree, true
		case 'u':
			m.Use = MemberFree
		case 'm':
			m.Use, m.By, m.Version = MemberMaking, "other", "1"
		case 'h':
			m.Use = MemberHeld
		}
		v.Members = slices.Insert(v.Members, 0, m)
	}
	f.observe(v, f.now)
	var out []string
	for _, s := range f.plan("me", f.now) {
		sign := map[bool]string{true: "+", false: "-"}[s.grow]
		if s.takeUp != "" {
			sign = "take up "
		}
		out = append(out, sign+strings.TrimPrefix(s.name, "desk-"))
	}
	return strings.Join(out, " ")
}

func TestScaledPool_Grows(t *testing.T) {
	for _, c := range []struct{ members, want string }{
		{"", "+1 +2"},
		{"ff", ""},
		{"cc", "+3 +4"},
		{"cf", "+3"},
		{"cm", "+3"}, // the one of the other broker counts
		{"c-c", "+2 +4"},
		{"cccc", "+5"}, // the maximum
		{"ccccc", ""},
		{"cch", "+4 +5"}, // an update has one: it is not ready, and counts for the maximum
		{"uu", ""},
	} {
		if got := newFakePool(ScaleRule{Min: 2, Max: 5, Ready: 2}, ScaleReport{}).see(c.members, 0); got != c.want {
			t.Errorf("with %q: %q, want %q", c.members, got, c.want)
		}
	}
}

func TestScaledPool_Shrinks(t *testing.T) {
	type pass struct {
		after         time.Duration
		members, want string
	}
	const m = time.Minute
	for name, passes := range map[string][]pass{
		"after ten minutes, the newest first": {{0, "cffff", ""}, {9 * m, "cffff", ""}, {m, "cffff", "-5 -4 -3"}, {m, "cfff", "-4 -3"}, {m, "cf", ""}},
		"needed for a moment":                 {{0, "cff", ""}, {9 * m, "ccf", ""}, {m, "cff", ""}, {9 * m, "cff", ""}, {m, "cff", "-3"}},
		"one more has its own ten minutes":    {{0, "cff", ""}, {9 * m, "cfff", ""}, {m, "cfff", "-4"}, {m, "cff", ""}, {9 * m, "cff", ""}, {m, "cff", "-3"}},
		"files of somebody stay":              {{0, "cuuf", ""}, {10 * m, "cuuf", "-4"}, {m, "cuu", ""}, {30 * m, "cuu", ""}, {30 * m, "cuu", ""}},
	} {
		f := newFakePool(ScaleRule{Min: 1, Max: 9, Ready: 1}, ScaleReport{})
		for i, p := range passes {
			if got := f.see(p.members, p.after); got != p.want {
				t.Errorf("%s: pass %d: %q, want %q", name, i+1, got, p.want)
			}
		}
	}
	// Not after a time when nobody could read the pool.
	f := newFakePool(ScaleRule{Min: 1, Max: 9, Ready: 1}, ScaleReport{})
	f.see("cfff", 0)
	f.forget("no answer")
	if steps := f.plan("me", f.now.Add(time.Hour)); steps != nil {
		t.Errorf("a pool that nobody can read: %v", steps)
	}
	if got := f.see("cfff", time.Hour); got != "" {
		t.Errorf("at once after it: %q", got)
	}
}

func TestScaledPool_Backoff(t *testing.T) {
	f := newFakePool(ScaleRule{Min: 3, Max: 9, Ready: 1}, ScaleReport{})
	fail := func(started time.Time) {
		if err := f.ended("desk-1", scaleJob{grow: true, started: started}, errors.New("disk\nfull"), f.now); err == nil {
			t.Error("nobody hears of the failure")
		}
	}
	started := f.now
	f.see("", time.Second)
	fail(started)
	f.now = f.now.Add(time.Second)
	fail(started) // the other of the two that began together
	if r := f.report(); r.Failures != 1 || r.Reason != "desk-1: disk full" || r.NextTry.Sub(*r.FailedAt) != scaleRetryMin {
		t.Errorf("report = %+v", r)
	}
	if got := f.see("", 29*time.Second); got != "" {
		t.Errorf("too early: %q", got)
	}
	if got := f.see("", time.Second); got != "+1" { // one try, not three
		t.Errorf("after the wait: %q", got)
	}
	fail(f.now)
	if got := f.see("", 59*time.Second) + f.see("", time.Second); got != "+1" {
		t.Errorf("the second wait: %q", got)
	}

	// Another process reads that from the status, and waits as long.
	old := f.report()
	f = newFakePool(f.view.Rule, old)
	if got := f.see("", 0) + f.see("", 59*time.Second); got != "" {
		t.Errorf("after a restart: %q", got)
	}
	if got := f.see("", time.Second); got != "+1" {
		t.Errorf("after a restart and the wait: %q", got)
	}
	f.view.Report = ScaleReport{} // the other broker made one
	if got := f.see("f", 0); got != "+2 +3" {
		t.Errorf("after the other broker had success: %q", got)
	}
}

func TestScaledPool_TakesUpWhatABrokerLeft(t *testing.T) {
	f := newFakePool(ScaleRule{Min: 2, Max: 3, Ready: 1}, ScaleReport{})
	if got := f.see("fm", 0) + f.see("fm", brokerGone-time.Second); got != "" {
		t.Errorf("while the other may be at work: %q", got)
	}
	if got := f.see("fm", time.Second); got != "take up 2" {
		t.Errorf("after it: %q", got)
	}
}

func TestScaledPool_Waiters(t *testing.T) {
	f := newFakePool(ScaleRule{Min: 1, Max: 3, Ready: 0}, ScaleReport{})
	f.see("c", 0)
	ask := func(who string) error {
		answer, _ := f.claimEnded(who, ErrPoolExhausted, true, "me", f.now)
		return answer
	}
	making := func(err error) bool { return errors.As(err, new(*MakingError)) }
	if first, again := ask("bob"), ask("bob"); !making(first) || !making(again) || !making(ask("carol")) {
		t.Fatal("no place for two")
	}
	if err := ask("dave"); making(err) || !errors.Is(err, ErrPoolExhausted) {
		t.Errorf("the third of two places: %v", err)
	}
	if got := f.see("c", 0); got != "+2 +3" {
		t.Errorf("two wait: %q", got)
	}
	if !making(ask("bob")) {
		t.Error("bob lost his place")
	}
	f.now = f.now.Add(waitForgotten - time.Second)
	if !making(ask("carol")) {
		t.Error("carol lost her place")
	}
	if got := f.see("c", time.Second); got != "+2" { // bob closed the page
		t.Errorf("one waits: %q", got)
	}
}

// slowScaler is a cluster where making a desktop takes ten minutes.
type slowScaler struct {
	Cluster
	pools []string
}

func (c *slowScaler) ScalingPools(ns string) (refs []PoolRef, err error) {
	for _, p := range c.pools {
		refs = append(refs, PoolRef{Kind: PoolKindVM, Namespace: ns, Name: p})
	}
	return refs, nil
}

func (c *slowScaler) PoolView(PoolRef) (PoolView, error) {
	return PoolView{Rule: ScaleRule{Min: 5, Max: 5, Ready: 0}}, nil
}
func (c *slowScaler) ShrinkPool(PoolRef, string, ScaleJob) error { return nil }
func (c *slowScaler) ReportScaling(PoolRef, ScaleReport) error   { return nil }
func (c *slowScaler) GrowPool(_ PoolRef, _ string, _ ScaleJob) error {
	time.Sleep(10 * time.Minute)
	return nil
}

// Clones never take all the jobs, so a release does not wait for one. And each
// pool gets its turn.
func TestScaling_LeavesJobsForReleases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := NewBroker(&slowScaler{pools: []string{"a", "b"}}, BrokerConfig{Namespaces: []string{"vdi"}})
		pass := func() []*job {
			jobs, err := b.scalePass()
			if err != nil {
				t.Fatal(err)
			}
			return jobs
		}
		if jobs := pass(); len(jobs) != DefaultMaxJobs/2 {
			t.Fatalf("%d jobs", len(jobs))
		}
		for _, p := range b.scaled.pools {
			if len(p.jobs) != 1 {
				t.Errorf("pool %s has %d jobs", p.ref.Name, len(p.jobs))
			}
		}
		synctest.Wait()
		if jobs := pass(); len(jobs) != 0 {
			t.Errorf("%d more jobs in the next pass", len(jobs))
		}
		began := time.Now()
		for i := range DefaultMaxJobs / 2 {
			release, _ := b.jobs.start(fmt.Sprintf("vm/vdi/x-%d", i), "release", func(turn func() error) error { return turn() })
			<-release.done
		}
		if waited := time.Since(began); waited != 0 {
			t.Errorf("a release waited %s for clones", waited)
		}
		time.Sleep(time.Hour) // the jobs end
	})
	if n := newJobRunner(1).scaleJobs(); n != 1 {
		t.Errorf("with one job at a time: %d", n)
	}
}

func TestShortReason(t *testing.T) {
	if got := shortReason(errors.New("a\n  b\t" + strings.Repeat("x", 1000))); len([]rune(got)) != 301 || !strings.HasPrefix(got, "a b x") {
		t.Errorf("reason = %q", got)
	}
}

func (*slowScaler) Access(PoolRef) (PoolAccess, error) { return PoolAccess{}, nil }
