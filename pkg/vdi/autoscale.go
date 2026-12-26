package vdi

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/logging"
)

// The broker keeps the size of the pools that have a ScaleRule (#955). At each
// pass it reads such a pool, decides, and starts jobs beside its loop. Nothing
// here is about a pool without a rule: the broker lists the ConfigMaps of the
// pools once in each pass to know which pools have one, and that is all.
//
// The decision needs only what is in the cluster. What this process remembers is
// about time: since when there are too many desktops, when a clone failed, who
// waits. All of it is counted by the clock of this process, so it starts again
// with a new one. Only the number of failures is in the ConfigMap too.
//
// The decision can be old when a job gets its turn, and another broker may have
// decided the same. So GrowPool and ShrinkPool reserve the member and then count
// again. Of two that do this, the later one sees the reservation of the other.

// PoolScaler is a Cluster that can change the size of a pool.
type PoolScaler interface {
	// ScalingPools lists the pools in namespace with a ScaleRule. The error
	// joins those of the pools whose settings it cannot read.
	ScalingPools(namespace string) ([]PoolRef, error)
	// PoolView reads the rule and the members of a pool.
	PoolView(pool PoolRef) (PoolView, error)
	// GrowPool makes the member name, switched off.
	GrowPool(pool PoolRef, name string, j ScaleJob) error
	// ShrinkPool deletes the member name if nobody has it or had it.
	ShrinkPool(pool PoolRef, name string, j ScaleJob) error
	// ReportScaling writes the status of the pool.
	ReportScaling(pool PoolRef, r ScaleReport) error
}

// ScaleJob is what GrowPool and ShrinkPool need to know of the broker.
type ScaleJob struct {
	By      string // the broker process
	Waiting int    // people who wait for a desktop at this broker
	// TakeUp is the Version of a reservation that a broker left behind, whose
	// work goes on. Empty for new work.
	TakeUp string
	// Stopping says that the process ends. A clone then stays for the next one.
	Stopping func() bool
}

// How GrowPool and ShrinkPool end without a failure.
var (
	errNotNeeded = errors.New("the pool has the right size without it")
	errNameTaken = errors.New("something else has the name")
	errLostHold  = errors.New("somebody ended the reservation")
	errNewImage  = errors.New("the pool got another template in the meantime")
)

// deviceLimit is an error for a pool that has a desktop for each device.
type deviceLimit struct{ error }

func (d *deviceLimit) Unwrap() error { return d.error }

// MemberUse says what a member of a pool is there for now.
type MemberUse int

const (
	MemberClaimed MemberUse = iota // somebody has it, also when it is stopped
	MemberFree                     // it is ready
	MemberMaking                   // a broker makes it
	MemberHeld                     // an update or an admin works on it
	MemberLeaving                  // it is about to be gone
)

// ViewMember is one member, or the name of one that is not there yet.
type ViewMember struct {
	Name string
	Use  MemberUse
	// Spare is a free member that the broker may delete: no person can have
	// files on it.
	Spare bool
	// By is the broker whose reservation it has, and Version changes as long as
	// that broker is at work.
	By, Version string
}

// PoolView is a pool as one decision sees it.
type PoolView struct {
	Rule    ScaleRule
	Mode    string
	Members []ViewMember // the highest number first
	Report  ScaleReport
}

func (v PoolView) count(use MemberUse) (n int) {
	for _, m := range v.Members {
		if m.Use == use {
			n++
		}
	}
	return n
}

// PoolScaling is what the dashboard shows of a pool that scales.
type PoolScaling struct {
	// InUse, Free and Making are the desktops, as the last pass of the broker
	// saw them. One of a person who does not come back counts as in use.
	InUse  int `json:"inUse"`
	Free   int `json:"free"`
	Min    int `json:"min"`
	Max    int `json:"max"`
	Ready  int `json:"ready"`
	Making int `json:"making"`
	// Busy says that Min is the minimum of the busy hours now.
	Busy bool `json:"busy,omitempty"`
	// CanGrow says that a person who asks gets a desktop, also if none is free.
	CanGrow bool `json:"canGrow"`
	// Failing says that the last try to make a desktop failed. NextTry is when
	// the next one comes. Reason is for admins only, see ForActor.
	Failing bool       `json:"failing,omitempty"`
	NextTry *time.Time `json:"nextTry,omitempty"`
	Reason  string     `json:"reason,omitempty"`
}

// ForActor leaves out what only an admin may read: a reason can name other VMs,
// nodes and storage.
func (p PoolStatus) ForActor(a Actor) PoolStatus {
	if p.Scale != nil && !a.Admin {
		scale := *p.Scale
		scale.Reason = ""
		p.Scale = &scale
	}
	return p
}

// MakingError is the answer to a claim when no desktop is free and the pool may
// grow. The claim did not fail: who asks again gets the desktop when it is there.
type MakingError struct {
	// NextTry is set when the last try failed.
	NextTry *time.Time
}

// MakingRetry is how long a person who waits should wait before the next claim.
const MakingRetry = 5 * time.Second

func (e *MakingError) Error() string {
	if e.NextTry != nil {
		return "your desktop is being made, but the last try failed; Corral tries again by itself. Ask again in a few minutes"
	}
	return "your desktop is being made. Ask again in a moment: you get it when it is there"
}

const (
	// waitForgotten is when somebody who does not ask again counts as gone. A
	// browser lets a page in the background run once a minute.
	waitForgotten = 3 * time.Minute
	// brokerGone is how long a reservation stays the same before its broker
	// counts as gone. A broker at work renews it every holdBeat.
	brokerGone = 3 * time.Minute
	holdBeat   = 30 * time.Second
	// limitRetry is when the broker looks again for a device, and tries a name
	// again that something else had.
	limitRetry = time.Minute
)

// runScale is the name of a job that makes or deletes a member.
const runScale = "scale"

type scaledPools struct {
	mu    sync.Mutex
	pools map[PoolRef]*scaledPool
	// said has the last error for each namespace, so that it is said once.
	said map[string]string
	// kick asks Run for a pass before the next tick.
	kick chan struct{}
}

func newScaledPools() *scaledPools {
	return &scaledPools{pools: map[PoolRef]*scaledPool{}, said: map[string]string{}, kick: make(chan struct{}, 1)}
}

func (s *scaledPools) wake() {
	select {
	case s.kick <- struct{}{}:
	default: // somebody asked already
	}
}

// scaledPool is what this process remembers of a pool.
type scaledPool struct {
	ref  PoolRef
	view PoolView
	// closed says why the broker makes and deletes nothing now: it could not
	// read the pool.
	closed string

	waiters []waiter // in the order in which they came
	jobs    map[string]scaleJob
	lastJob time.Time

	// There were too many desktops since then, and never fewer too many than
	// least.
	since time.Time
	least int
	goal  int // the size that it shrinks to now, or 0

	fail     ScaleReport // the failures, or zero
	failedAt time.Time   // when this process heard of the last one
	// seen is the status that the pool had, and said the one that this process
	// wanted it to have.
	seen, said ScaleReport

	limit        string // no device or no name is left
	limitedUntil time.Time
	stuck        string // a member that could not be deleted

	skip  map[string]time.Time // names not to touch before this time
	holds map[string]holdSeen
}

type scaleJob struct {
	grow    bool
	started time.Time
}

type waiter struct {
	who  string
	seen time.Time
}

// holdSeen is since when a reservation has had this version.
type holdSeen struct {
	version string
	at      time.Time
}

// scaleStep is one job: to make a member, or to delete it.
type scaleStep struct {
	name   string
	grow   bool
	takeUp string
}

// observe takes over what the cluster says about the pool.
func (p *scaledPool) observe(v PoolView, now time.Time) {
	first := p.holds == nil
	p.view, p.closed = v, ""
	holds := map[string]holdSeen{}
	for _, m := range v.Members {
		if m.By == "" {
			continue
		}
		seen := p.holds[m.Name]
		if seen.version != m.Version {
			seen = holdSeen{version: m.Version, at: now}
		}
		holds[m.Name] = seen
	}
	p.holds = holds
	r := v.Report
	switch {
	case first: // a restart must not hammer a storage that has a fault
		p.said, p.fail, p.failedAt = r, ScaleReport{}, now
		if r.Failures > 0 {
			next := now.Add(retryAfter(r.Failures)).UTC().Truncate(time.Second)
			p.fail = r
			p.fail.NextTry = &next
		}
	case !r.equal(p.seen) && !r.equal(p.said):
		// Another broker had a failure, or got over it. The wait starts now,
		// because its clock can be wrong.
		p.fail, p.failedAt = ScaleReport{}, now
		if r.Failures > 0 {
			p.fail = r
		}
		p.said = p.report()
	}
	p.seen = r
}

// forget drops what must not outlast a moment without knowledge of the pool.
func (p *scaledPool) forget(reason string) {
	p.closed, p.since, p.goal = reason, time.Time{}, 0
}

// gone reports a reservation whose broker is not at work any more.
func (p *scaledPool) gone(m ViewMember, by string, now time.Time) bool {
	if m.By == "" {
		return false
	}
	if _, runs := p.jobs[m.Name]; runs {
		return false
	}
	return m.By == by || now.Sub(p.holds[m.Name].at) >= brokerGone
}

// counts are the desktops of a pool, with the jobs that run.
type counts struct {
	total  int // every name in use: it may not pass the maximum
	making int
	free   int
	have   int // claimed, ready and being made: what the rule counts
	// places is how many people without a desktop the pool can still give one.
	places int
}

func (p *scaledPool) count(by string, now time.Time) counts {
	c := counts{total: len(p.view.Members)}
	seen := map[string]bool{}
	for _, m := range p.view.Members {
		seen[m.Name] = true
		job, runs := p.jobs[m.Name]
		switch {
		case m.Use == MemberClaimed:
			c.have++
		case runs && !job.grow, m.Use == MemberHeld, m.Use == MemberLeaving:
		case m.Use == MemberMaking && p.gone(m, by, now):
		case m.Use == MemberMaking, runs:
			c.making++
		default:
			c.free++
		}
	}
	for name, job := range p.jobs {
		if job.grow && !seen[name] { // it has no reservation yet
			c.total++
			c.making++
		}
	}
	c.have += c.free + c.making
	c.places = max(0, p.view.Rule.Max-c.total) + c.free + c.making
	return c
}

// waiting is how many people get a desktop when the pool has made it. The
// others have to wait until somebody gives one back, so nothing is made for them.
func (p *scaledPool) waiting(places int) int { return min(len(p.waiters), places) }

// plan says what to do now. It returns all that the rule asks for; the broker
// starts as much of it as it has room for.
func (p *scaledPool) plan(by string, now time.Time) []scaleStep {
	p.waiters = slices.DeleteFunc(p.waiters, func(w waiter) bool { return now.Sub(w.seen) >= waitForgotten })
	maps.DeleteFunc(p.skip, func(_ string, until time.Time) bool { return !now.Before(until) })
	if p.closed != "" {
		return nil
	}
	c := p.count(by, now)
	wanted := p.view.Rule.Wanted(p.view.count(MemberClaimed) + p.waiting(c.places))
	steps := p.grow(c, wanted, by, now)
	return append(steps, p.shrink(c, wanted, by, now)...)
}

func (p *scaledPool) grow(c counts, wanted int, by string, now time.Time) (steps []scaleStep) {
	missing := min(wanted-c.have, p.view.Rule.Max-c.total)
	if missing <= 0 && c.have >= wanted {
		p.limit = ""
		if now.Sub(p.failedAt) >= scaleRetryMax { // nothing is missing any more
			p.fail = ScaleReport{}
		}
	}
	room := len(p.view.Members) + p.view.Rule.Max // no limit but the plan
	if p.fail.Failures > 0 {
		// One try after each wait.
		room = 1
		if now.Before(p.failedAt.Add(retryAfter(p.fail.Failures))) {
			return nil
		}
		for _, job := range p.jobs {
			if job.grow {
				return nil
			}
		}
	}
	if now.Before(p.limitedUntil) {
		return nil
	}
	taken := map[string]bool{}
	for _, m := range p.view.Members {
		taken[m.Name] = true
		if m.Use == MemberMaking && p.gone(m, by, now) && len(steps) < room {
			// Each has its place in the total already. The job finishes it, or
			// takes it away if the pool does not need it.
			steps = append(steps, scaleStep{name: m.Name, grow: true, takeUp: m.Version})
			missing--
		}
	}
	skipped := false
	for i := 1; i <= p.view.Rule.Max && missing > 0 && len(steps) < room; i++ {
		name := memberName(p.ref.Name, i)
		_, runs := p.jobs[name]
		_, skip := p.skip[name]
		skipped = skipped || skip
		if taken[name] || runs || skip {
			continue
		}
		steps = append(steps, scaleStep{name: name, grow: true})
		missing--
	}
	if skipped && len(steps) == 0 && missing > 0 {
		p.limit = "other VMs or claims have the names of the missing desktops"
	}
	return steps
}

func (p *scaledPool) shrink(c counts, wanted int, by string, now time.Time) (steps []scaleStep) {
	stuck := false
	for _, m := range p.view.Members {
		if m.Use != MemberLeaving {
			continue
		}
		stuck = true
		if _, skip := p.skip[m.Name]; !skip && p.gone(m, by, now) {
			steps = append(steps, scaleStep{name: m.Name, takeUp: m.Version})
		}
	}
	if !stuck {
		p.stuck = ""
	}
	remove := p.tooMany(c.have-wanted, c.have, now)
	if remove == 0 {
		return steps
	}
	found := false
	for _, m := range p.view.Members {
		_, runs := p.jobs[m.Name]
		if m.Use != MemberFree || !m.Spare || runs {
			continue
		}
		found = true
		if _, skip := p.skip[m.Name]; !skip && remove > 0 {
			steps = append(steps, scaleStep{name: m.Name})
			remove--
		}
	}
	if !found { // what is left can have files of a person
		p.goal = 0
	}
	return steps
}

// tooMany returns how many desktops may go now. Only as many as there were too
// many all the time: what became free since then has its own ten minutes.
func (p *scaledPool) tooMany(extra, have int, now time.Time) int {
	if extra <= 0 {
		p.since, p.goal = time.Time{}, 0
		return 0
	}
	if p.goal > 0 && have > p.goal {
		return min(extra, have-p.goal)
	}
	if p.goal > 0 || p.since.IsZero() {
		p.goal, p.since, p.least = 0, now, extra
		return 0
	}
	p.least = min(p.least, extra)
	if now.Sub(p.since) < shrinkAfter {
		return 0
	}
	p.goal, p.since = have-p.least, time.Time{}
	return p.least
}

// ended takes in how the job of a member ended. It returns the error if somebody
// should hear about it.
func (p *scaledPool) ended(name string, job scaleJob, err error, now time.Time) error {
	delete(p.jobs, name)
	var devices *deviceLimit
	reason := func() string { return shortReason(fmt.Errorf("%s: %w", name, err)) }
	switch {
	case errors.Is(err, errJobsStopped), errors.Is(err, errNewImage), errors.Is(err, errLostHold), errors.Is(err, errNotNeeded), errors.Is(err, errNotScaling):
		return nil
	case errors.Is(err, errNameTaken):
		p.later(name, now)
		return nil
	case err == nil && job.grow:
		p.fail, p.limit = ScaleReport{}, ""
	case err == nil:
	case errors.As(err, &devices):
		p.fail = ScaleReport{}
		p.limit, p.limitedUntil = reason(), now.Add(limitRetry)
		return nil
	case !job.grow:
		p.stuck = "delete " + reason()
		p.later(name, now)
		return fmt.Errorf("delete %s: %w", name, err)
	default:
		n := p.fail.Failures
		if n == 0 || !job.started.Before(p.failedAt) { // not two for one fault
			n++
		}
		failed, next := now.UTC().Truncate(time.Second), now.Add(retryAfter(n)).UTC().Truncate(time.Second)
		p.failedAt, p.fail = now, ScaleReport{Failures: n, FailedAt: &failed, NextTry: &next, Reason: reason()}
		return fmt.Errorf("make %s: %w", name, err)
	}
	return nil
}

func (p *scaledPool) later(name string, now time.Time) {
	if p.skip == nil {
		p.skip = map[string]time.Time{}
	}
	p.skip[name] = now.Add(limitRetry)
}

// report is the status that people should see.
func (p *scaledPool) report() ScaleReport {
	if p.fail.Failures > 0 {
		return p.fail
	}
	return ScaleReport{Reason: cmp.Or(p.limit, p.stuck)}
}

// shortReason is an error in one line that fits into a table, without secrets.
func shortReason(err error) string {
	text := strings.Join(strings.Fields(logging.Redact(err.Error())), " ")
	if r := []rune(text); len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return text
}

// scaleJobs is how many of the jobs of a broker may change the size of pools. A
// clone can take half an hour, so the other half is for releases, and one is
// always free for them if there are two. A clone does not starve either: jobs get
// their turn in the order in which they asked, and it asks like a release.
func (r *jobRunner) scaleJobs() int { return max(1, cap(r.slots)/2) }

func (r *jobRunner) isStopping() bool {
	select {
	case <-r.stopping:
		return true
	default:
		return false
	}
}

// scalePass looks at each pool with a rule, and starts what there is to do. It
// returns the jobs that it started.
func (b *Broker) scalePass() ([]*job, error) {
	cluster, ok := b.cluster.(PoolScaler)
	if !ok {
		return nil, nil
	}
	var errs []error
	for _, ns := range b.namespaces {
		errs = append(errs, b.readScalingPools(cluster, ns))
	}
	started := b.startScaling(cluster)
	return started, errors.Join(append(errs, b.reportScaling(cluster))...)
}

// readScalingPools reads the pools of a namespace that have a rule. The settings
// of a pool that cannot be read are an error once, and not in each pass.
func (b *Broker) readScalingPools(cluster PoolScaler, ns string) error {
	refs, err := cluster.ScalingPools(ns)
	b.scaled.mu.Lock()
	for ref := range b.scaled.pools {
		// One that is not on the list lost its rule, or nobody can read it.
		if ref.Namespace == ns && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	b.scaled.mu.Unlock()
	errs := []error{err}
	for _, ref := range refs {
		view, err := cluster.PoolView(ref)
		b.scaled.mu.Lock()
		p := b.scaled.pools[ref]
		switch {
		case errors.Is(err, errNotScaling):
			delete(b.scaled.pools, ref)
		case err != nil:
			errs = append(errs, fmt.Errorf("size of pool %s: %w", ref.ID(), err))
			if p != nil {
				p.forget(shortReason(err))
			}
		default:
			if p == nil {
				p = &scaledPool{ref: ref, jobs: map[string]scaleJob{}}
				b.scaled.pools[ref] = p
			}
			p.observe(view, b.now())
		}
		b.scaled.mu.Unlock()
	}
	err, text := errors.Join(errs...), ""
	if err != nil {
		text = err.Error()
	}
	b.scaled.mu.Lock()
	defer b.scaled.mu.Unlock()
	if b.scaled.said[ns] == text {
		return nil
	}
	b.scaled.said[ns] = text
	return err
}

// startScaling starts jobs while there is room for them. The pool whose last job
// is longest ago comes first, and each gets one in turn.
func (b *Broker) startScaling(cluster PoolScaler) (started []*job) {
	b.scaled.mu.Lock()
	defer b.scaled.mu.Unlock()
	now, room := b.now(), b.jobs.scaleJobs()
	pools := slices.SortedFunc(maps.Values(b.scaled.pools), func(x, y *scaledPool) int {
		return cmp.Or(x.lastJob.Compare(y.lastJob), cmp.Compare(x.ref.ID(), y.ref.ID()))
	})
	steps := map[PoolRef][]scaleStep{}
	most := 0
	for _, p := range pools {
		steps[p.ref] = p.plan(b.id, now)
		most = max(most, len(steps[p.ref]))
		room -= len(p.jobs)
	}
	for i := range most {
		for _, p := range pools {
			if room <= 0 {
				return started
			}
			if i >= len(steps[p.ref]) {
				continue
			}
			if j := b.startScaleJob(cluster, p, steps[p.ref][i], now); j != nil {
				started = append(started, j)
				room--
			}
		}
	}
	return started
}

// startScaleJob needs the lock of b.scaled.
func (b *Broker) startScaleJob(cluster PoolScaler, p *scaledPool, step scaleStep, now time.Time) *job {
	member := MemberRef{Kind: p.ref.Kind, Namespace: p.ref.Namespace, Name: step.name}
	info := ScaleJob{By: b.id, TakeUp: step.takeUp, Stopping: b.jobs.isStopping}
	state := scaleJob{grow: step.grow, started: now}
	action, work := "delete", cluster.ShrinkPool
	if step.grow {
		action, work = "make", cluster.GrowPool
	}
	j, mine := b.jobs.start(member.ID(), runScale, func(turn func() error) error {
		err := turn()
		if err == nil {
			b.scaled.mu.Lock()
			info.Waiting = p.waiting(p.count(b.id, b.now()).places)
			b.scaled.mu.Unlock()
			err = work(p.ref, step.name, info)
		}
		b.scaled.mu.Lock()
		said := p.ended(step.name, state, err, b.now())
		b.scaled.mu.Unlock()
		if err == nil || said != nil {
			b.record(p.ref, AuditEvent{Action: action, Actor: ReclaimActor, Target: member.ID(), Reason: runScale, Err: err})
		}
		if err == nil || said != nil || errors.As(err, new(*deviceLimit)) {
			b.scaled.wake() // there may be more to do, or something to report
		}
		return said
	})
	if !mine { // a release of the same member still ends
		return nil
	}
	p.jobs[step.name], p.lastJob = state, now
	return j
}

// reportScaling writes the status of the pools where it changed.
func (b *Broker) reportScaling(cluster PoolScaler) error {
	b.scaled.mu.Lock()
	reports := map[PoolRef]ScaleReport{}
	for ref, p := range b.scaled.pools {
		if r := p.report(); p.closed == "" && !r.equal(p.said) {
			reports[ref] = r
		}
	}
	b.scaled.mu.Unlock()
	var errs []error
	for ref, r := range reports {
		if err := cluster.ReportScaling(ref, r); err != nil {
			errs = append(errs, fmt.Errorf("write the status of pool %s: %w", ref.ID(), err))
			continue
		}
		b.scaled.mu.Lock()
		if p := b.scaled.pools[ref]; p != nil {
			p.said = r
		}
		b.scaled.mu.Unlock()
	}
	return errors.Join(errs...)
}

// claimed notes that somebody got a member. So the next person hears whether the
// pool is full, without waiting for the next look at it.
func (v *PoolView) claimed(name string) {
	at := slices.IndexFunc(v.Members, func(m ViewMember) bool { return m.Name == name })
	if at < 0 { // made since the last look
		at = len(v.Members)
		v.Members = append(v.Members, ViewMember{Name: name})
	}
	v.Members[at] = ViewMember{Name: name, Use: MemberClaimed}
}

// afterClaim takes in how a claim of a pool that scales ended. When no desktop is
// free and one can be made for the person, the answer is a MakingError. It
// returns the error of the others as it is, with a word on why the pool does not
// grow.
func (b *Broker) afterClaim(a Actor, pool PoolRef, member string, err error) error {
	none := errors.Is(err, ErrPoolExhausted) || errors.Is(err, ErrPoolNotFound)
	if err != nil && !none && !errors.As(err, new(*StartError)) {
		return err
	}
	b.scaled.mu.Lock()
	p := b.scaled.pools[pool]
	if p == nil {
		b.scaled.mu.Unlock()
		return err
	}
	if !none {
		p.view.claimed(member)
	}
	answer, first := p.claimEnded(a.Identity, err, none, b.id, b.now())
	b.scaled.mu.Unlock()
	if first {
		b.record(pool, AuditEvent{Action: "claim", Actor: a.Identity, Target: pool.ID(), Reason: "waits for a new desktop"})
	}
	if first || !none { // the pool may need the next desktop
		b.scaled.wake()
	}
	return answer
}

// claimEnded is afterClaim for one pool. none says that no desktop was free, and
// first that the person waits from now on.
func (p *scaledPool) claimEnded(who string, err error, none bool, by string, now time.Time) (answer error, first bool) {
	at := slices.IndexFunc(p.waiters, func(w waiter) bool { return w.who == who })
	leave := func() {
		if at >= 0 {
			p.waiters = slices.Delete(p.waiters, at, at+1)
		}
	}
	rank := at
	if at < 0 {
		rank = len(p.waiters)
	}
	switch {
	case !none:
		leave()
		return err, false
	case p.closed != "" || p.limit != "":
		leave()
		return fmt.Errorf("%w: Corral cannot make another desktop now", err), false
	case rank >= p.count(by, now).places:
		leave()
		return fmt.Errorf("%w: the pool is full, it may have %d", err, p.view.Rule.Max), false
	case at < 0:
		p.waiters = append(p.waiters, waiter{who: who, seen: now})
	default:
		p.waiters[at].seen = now
	}
	return &MakingError{NextTry: p.fail.NextTry}, at < 0
}

// withScaling adds to the pools of a namespace what the broker does about their
// size. A pool whose last desktop is gone has no VM that says that it is there.
func (b *Broker) withScaling(ns string, pools []PoolStatus) []PoolStatus {
	b.scaled.mu.Lock()
	defer b.scaled.mu.Unlock()
	for ref, p := range b.scaled.pools {
		if ref.Namespace != ns {
			continue
		}
		at := slices.IndexFunc(pools, func(s PoolStatus) bool { return s.PoolRef == ref })
		if at < 0 {
			at = len(pools)
			pools = append(pools, PoolStatus{ID: ref.ID(), PoolRef: ref, Mode: p.view.Mode})
		}
		c, r, rule := p.count(b.id, b.now()), p.report(), p.view.Rule
		pools[at].Scale = &PoolScaling{
			Min: rule.Min, Max: rule.Max, Ready: rule.Ready, Busy: rule.Busy != (BusyHours{}),
			InUse: p.view.count(MemberClaimed), Free: c.free, Making: c.making,
			CanGrow: p.closed == "" && p.limit == "" && c.places > p.waiting(c.places),
			Failing: r.Failures > 0, NextTry: r.NextTry, Reason: cmp.Or(p.closed, r.Reason),
		}
	}
	return pools
}
