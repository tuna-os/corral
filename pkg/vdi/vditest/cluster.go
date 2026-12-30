// Package vditest provides an in-memory vdi.Cluster for tests of the VDI
// broker and its HTTP surface. Claims follow the Lease rules the real
// cluster enforces: one holder per member, a re-claim by the holder returns
// the same member, and a release must name the current holder and version.
package vditest

import (
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
)

type member struct {
	ref        vdi.MemberRef
	pool       string
	running    bool
	noVNC      bool
	noTerminal bool
	waits      string
}

type pool struct {
	ref     vdi.PoolRef
	mode    string
	members []string // member IDs, in claim order

	accounts  bool
	access    vdi.PoolAccess
	accessErr error
	settings  vdi.PoolSettings
}

// Cluster is an in-memory vdi.Cluster. The zero value is not usable; call
// New.
type Cluster struct {
	mu      sync.Mutex
	now     func() time.Time
	pools   map[string]*pool
	members map[string]*member
	claims  map[string]vdi.MemberClaim
	rv      int

	startFailures   map[string]int
	releaseFailures map[string]int
	updateFailures  int
	stateFailures   int
	updates         int
	starts          map[string]int
	stops           map[string]int
	recreates       map[string]int
}

// New returns an empty cluster that stamps claims with now.
func New(now func() time.Time) *Cluster {
	return &Cluster{
		now: now, pools: map[string]*pool{}, members: map[string]*member{}, claims: map[string]vdi.MemberClaim{},
		startFailures: map[string]int{}, releaseFailures: map[string]int{},
		starts: map[string]int{}, stops: map[string]int{}, recreates: map[string]int{},
	}
}

// AddPool defines a pool with stopped members named <pool>-1..<pool>-size.
func (c *Cluster) AddPool(ref vdi.PoolRef, mode string, size int) {
	var names []string
	for i := 1; i <= size; i++ {
		names = append(names, ref.Name+"-"+strconv.Itoa(i))
	}
	c.AddPoolOf(ref, mode, names...)
}

// AddPoolOf defines a pool with these stopped members.
func (c *Cluster) AddPoolOf(ref vdi.PoolRef, mode string, names ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := &pool{ref: ref, mode: mode}
	for _, name := range names {
		m := &member{ref: vdi.MemberRef{Kind: ref.Kind, Namespace: ref.Namespace, Name: name}, pool: ref.Name}
		c.members[m.ref.ID()] = m
		p.members = append(p.members, m.ref.ID())
	}
	c.pools[ref.ID()] = p
}

// SetAccounts makes the desktops of a pool sign their person in.
func (c *Cluster) SetAccounts(ref vdi.PoolRef) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pools[ref.ID()].accounts = true
}

// SetAccess says who may use a pool.
func (c *Cluster) SetAccess(ref vdi.PoolRef, access vdi.PoolAccess) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pools[ref.ID()].access, c.pools[ref.ID()].accessErr = access, nil
}

// FailAccess makes it unknown who may use a pool.
func (c *Cluster) FailAccess(ref vdi.PoolRef, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pools[ref.ID()].accessErr = err
}

// Access implements vdi.Cluster. A pool that is not there has no rule.
func (c *Cluster) Access(ref vdi.PoolRef) (vdi.PoolAccess, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.pools[ref.ID()]; ok {
		return p.access, p.accessErr
	}
	return vdi.PoolAccess{}, nil
}

// PoolForm implements vdi.PoolEditor.
func (c *Cluster) PoolForm(ref vdi.PoolRef) (vdi.PoolEdit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pools[ref.ID()]
	if !ok {
		return vdi.PoolEdit{}, vdi.ErrPoolNotFound
	}
	return vdi.FormOf(p.settings)
}

// EditPool implements vdi.PoolEditor. The list of people counts at once.
func (c *Cluster) EditPool(ref vdi.PoolRef, e vdi.PoolEdit) (vdi.PoolEdited, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pools[ref.ID()]
	if !ok {
		return vdi.PoolEdited{}, vdi.ErrPoolNotFound
	}
	if err := e.Apply(&p.settings); err != nil {
		return vdi.PoolEdited{}, err
	}
	p.access.Allow = p.settings.Allow
	form, err := vdi.FormOf(p.settings)
	return vdi.PoolEdited{PoolEdit: form}, err
}

// PoolSize implements vdi.PoolSizer.
func (c *Cluster) PoolSize(ref vdi.PoolRef) (vdi.PoolSize, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pools[ref.ID()]
	if !ok {
		return vdi.PoolSize{}, vdi.ErrPoolNotFound
	}
	return vdi.PoolSizeOf(p.settings)
}

// SizePool implements vdi.PoolSizer. It keeps the rule, and makes no desktops.
func (c *Cluster) SizePool(ref vdi.PoolRef, e vdi.PoolSize) (vdi.PoolSize, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pools[ref.ID()]
	if !ok {
		return vdi.PoolSize{}, vdi.ErrPoolNotFound
	}
	if err := e.Apply(&p.settings); err != nil {
		return vdi.PoolSize{}, err
	}
	return vdi.PoolSizeOf(p.settings)
}

// ImageNow implements vdi.PoolImager.
func (c *Cluster) ImageNow(ref vdi.PoolRef) (vdi.ImageNow, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pools[ref.ID()]
	if !ok {
		return vdi.ImageNow{}, vdi.ErrPoolNotFound
	}
	if p.mode != vdi.PoolModeEphemeral {
		return vdi.ImageNow{}, vdi.ErrPersistentPool
	}
	return vdi.ImageNow{Template: p.settings.Source.From}, nil
}

// GiveImage implements vdi.PoolImager. It builds, and keeps the template, and makes
// no desktops.
func (c *Cluster) GiveImage(ref vdi.PoolRef, n vdi.NewImage) (vdi.ImageDone, error) {
	done := vdi.ImageDone{New: n.From}
	if n.Image != "" {
		done.New = vdi.GoldenName(ref.Name) + "-2"
		n.Say(vdi.StepBuild, done.New)
		if err := n.Build(vdi.TemplateBuild{Name: done.New, Namespace: ref.Namespace, Image: n.Image}); err != nil {
			return done, err
		}
	}
	n.Say(vdi.StepGive, done.New)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pools[ref.ID()].settings.Source.From = done.New
	return done, nil
}

// PoolOf implements vdi.Cluster.
func (c *Cluster) PoolOf(ref vdi.MemberRef) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.members[ref.ID()]; ok {
		return m.pool, nil
	}
	return "", nil
}

// FailStarts makes the next n starts of member fail.
func (c *Cluster) FailStarts(ref vdi.MemberRef, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.startFailures[ref.ID()] = n
}

// FailReleases makes the next n releases or stops of member fail.
func (c *Cluster) FailReleases(ref vdi.MemberRef, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseFailures[ref.ID()] = n
}

// Holder returns the identity that holds member ("" when free).
func (c *Cluster) Holder(ref vdi.MemberRef) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.claims[ref.ID()].Holder
}

// Running reports whether member runs.
func (c *Cluster) Running(ref vdi.MemberRef) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.members[ref.ID()]
	return ok && m.running
}

// Counts returns how often member was started, stopped, and recreated.
func (c *Cluster) Counts(ref vdi.MemberRef) (starts, stops, recreates int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.starts[ref.ID()], c.stops[ref.ID()], c.recreates[ref.ID()]
}

// SetClaim installs a claim directly, e.g. to model state left by an
// earlier broker process.
func (c *Cluster) SetClaim(claim vdi.MemberClaim) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rv++
	claim.Version = strconv.Itoa(c.rv)
	c.claims[claim.Member.ID()] = claim
}

// Pools implements vdi.Cluster.
func (c *Cluster) Pools(namespace string) ([]vdi.PoolStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []vdi.PoolStatus
	for _, p := range c.pools {
		if p.ref.Namespace != namespace {
			continue
		}
		s := vdi.PoolStatus{ID: p.ref.ID(), PoolRef: p.ref, Mode: p.mode, Members: len(p.members), Accounts: p.accounts}
		for _, id := range p.members {
			if _, held := c.claims[id]; held {
				s.Claimed++
			} else {
				s.Free++
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Claims implements vdi.Cluster.
func (c *Cluster) Claims(namespace string) ([]vdi.MemberClaim, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []vdi.MemberClaim
	for _, cl := range c.claims {
		if cl.Member.Namespace == namespace && cl.Holder != vdi.CTReconcilerHolder {
			out = append(out, cl)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Member.ID() < out[j].Member.ID() })
	return out, nil
}

// UnfinishedReleases implements vdi.Cluster.
func (c *Cluster) UnfinishedReleases(namespace string) ([]vdi.MemberClaim, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []vdi.MemberClaim
	for _, cl := range c.claims {
		if cl.Member.Namespace == namespace && cl.Holder == vdi.CTReconcilerHolder && cl.Expired(c.now()) {
			out = append(out, cl)
		}
	}
	return out, nil
}

// GetClaim implements vdi.Cluster.
func (c *Cluster) GetClaim(ref vdi.MemberRef) (vdi.MemberClaim, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cl, ok := c.claims[ref.ID()]
	return cl, ok, nil
}

// ClaimMember implements vdi.Cluster.
func (c *Cluster) ClaimMember(ref vdi.PoolRef, identity string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pools[ref.ID()]
	if !ok {
		return "", fmt.Errorf("%w: %s", vdi.ErrPoolNotFound, ref.ID())
	}
	chosen := ""
	for _, id := range p.members {
		if c.claims[id].Holder == identity {
			chosen = id
			break
		}
	}
	if chosen == "" {
		for _, id := range p.members {
			if _, held := c.claims[id]; !held {
				chosen = id
				break
			}
		}
	}
	if chosen == "" {
		return "", fmt.Errorf("%w: %s", vdi.ErrPoolExhausted, ref.ID())
	}
	if c.claims[chosen].Release.Asked() {
		return "", fmt.Errorf("%s: %w", chosen, c.claims[chosen].Release.Busy())
	}
	m := c.members[chosen]
	if _, held := c.claims[chosen]; !held {
		now := c.now().UTC()
		c.rv++
		mark := ""
		if p.accounts {
			mark = "true"
		}
		c.claims[chosen] = vdi.MemberClaim{Accounts: mark, Member: m.ref, Pool: m.pool, Holder: identity, AcquiredAt: now, RenewedAt: now, Duration: time.Hour, Version: strconv.Itoa(c.rv)}
	}
	if err := c.startLocked(m); err != nil {
		return m.ref.Name, &vdi.StartError{Member: m.ref.Name, Err: err}
	}
	return m.ref.Name, nil
}

func (c *Cluster) startLocked(m *member) error {
	if m.running {
		return nil
	}
	if c.startFailures[m.ref.ID()] > 0 {
		c.startFailures[m.ref.ID()]--
		return fmt.Errorf("insufficient memory on every node")
	}
	c.starts[m.ref.ID()]++
	m.running = true
	return nil
}

// MemberState implements vdi.Cluster.
func (c *Cluster) MemberState(cl vdi.MemberClaim) (vdi.MemberState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.members[cl.Member.ID()]
	if !ok {
		return vdi.MemberState{Phase: "Missing"}, nil
	}
	if c.stateFailures > 0 {
		c.stateFailures--
		return vdi.MemberState{}, fmt.Errorf("the API server timed out")
	}
	s := vdi.MemberState{Phase: "Stopped", VNC: !m.noVNC && m.ref.Kind == vdi.PoolKindVM, Terminal: !m.noTerminal}
	if m.running {
		s.Phase, s.Running = "Running", true
	}
	s.Stopped, s.Ephemeral = !m.running, c.ephemeral(m)
	if m.running && m.waits != "" {
		s.Phase, s.Running, s.Unschedulable = "ErrorUnschedulable", false, m.waits
	}
	return s, nil
}

// SetConsoles says which consoles member offers (all, by default; a CT
// member never offers VNC).
func (c *Cluster) SetConsoles(ref vdi.MemberRef, vnc, terminal bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.members[ref.ID()]; ok {
		m.noVNC, m.noTerminal = !vnc, !terminal
	}
}

// SetUnschedulable makes a member that was started fit on no node, with the
// message of the scheduler. An empty message ends it.
func (c *Cluster) SetUnschedulable(ref vdi.MemberRef, message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.members[ref.ID()]; ok {
		m.waits = message
	}
}

// SetRunning starts or stops member out of band, e.g. a guest shutdown.
func (c *Cluster) SetRunning(ref vdi.MemberRef, running bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.members[ref.ID()]; ok {
		m.running = running
	}
}

// StartMember implements vdi.Cluster.
func (c *Cluster) StartMember(cl vdi.MemberClaim) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.members[cl.Member.ID()]
	if !ok {
		return fmt.Errorf("no member %s", cl.Member.ID())
	}
	return c.startLocked(m)
}

func (c *Cluster) ephemeral(m *member) bool {
	p := c.pools[vdi.PoolRef{Kind: m.ref.Kind, Namespace: m.ref.Namespace, Name: m.pool}.ID()]
	return p != nil && p.mode == vdi.PoolModeEphemeral
}

// FailStates makes the next n MemberState calls fail.
func (c *Cluster) FailStates(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stateFailures = n
}

// StopMember implements vdi.Cluster.
func (c *Cluster) StopMember(cl vdi.MemberClaim) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := cl.Member.ID()
	m, ok := c.members[id]
	if !ok || c.claims[id].Holder != cl.Holder {
		return fmt.Errorf("%s has no claim of %q", id, cl.Holder)
	}
	if c.releaseFailures[id] > 0 {
		c.releaseFailures[id]--
		return fmt.Errorf("stop %s: the API server timed out", id)
	}
	if m.running {
		m.running = false
		c.stops[id]++
	}
	return nil
}

// UpdateClaim implements vdi.Cluster.
func (c *Cluster) UpdateClaim(cl vdi.MemberClaim) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.updateFailures > 0 {
		c.updateFailures--
		return false, fmt.Errorf("the API server timed out")
	}
	cur, ok := c.claims[cl.Member.ID()]
	if !ok || cur.Version != cl.Version || cur.Holder != cl.Holder {
		return false, nil
	}
	c.rv++
	cl.Version = strconv.Itoa(c.rv)
	c.claims[cl.Member.ID()] = cl
	c.updates++
	return true, nil
}

// FailUpdates makes the next n UpdateClaim calls fail.
func (c *Cluster) FailUpdates(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updateFailures = n
}

// Updates counts successful UpdateClaim calls.
func (c *Cluster) Updates() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.updates
}

// Claim returns member's claim.
func (c *Cluster) Claim(ref vdi.MemberRef) (vdi.MemberClaim, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cl, ok := c.claims[ref.ID()]
	return cl, ok
}

// WipeSource implements vdi.Cluster.
func (c *Cluster) WipeSource(vdi.MemberClaim) (string, error) { return "golden", nil }

// ReleaseMember implements vdi.Cluster.
func (c *Cluster) ReleaseMember(cl vdi.MemberClaim) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := cl.Member.ID()
	cur, ok := c.claims[id]
	if !ok || cur.Holder != cl.Holder || cur.Version != cl.Version {
		return fmt.Errorf("claim on %s changed concurrently; not released", id)
	}
	if c.releaseFailures[id] > 0 {
		c.releaseFailures[id]--
		return fmt.Errorf("stop %s: the API server timed out", id)
	}
	if m, ok := c.members[id]; ok {
		m.running = false
		c.stops[id]++
		if c.ephemeral(m) || cl.Wipe != "" {
			c.recreates[id]++
		}
	}
	delete(c.claims, id)
	return nil
}
