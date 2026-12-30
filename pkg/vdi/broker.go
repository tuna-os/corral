package vdi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// The self-service broker (#227, ADR-0013). It turns a trusted caller
// identity into claim, start, inspect, and release operations on desktop
// pool members. The broker holds no ownership state of its own: every
// decision reads the member's Lease (#226), and every transition goes
// through the claim primitives of VM pools (Claim, Release) and CT pools
// (ClaimCTMember, ReleaseCTMember). The HTTP surface lives in pkg/web.

// PoolKind says what backs a pool's members.
type PoolKind string

const (
	PoolKindVM PoolKind = "vm" // KubeVirt VMs cloned from a golden VM
	PoolKindCT PoolKind = "ct" // Corral CTs created from an image (#230)
)

// Pool modes. A persistent member keeps its disks across claims; an
// ephemeral member is recreated from its source after each claim.
const (
	PoolModePersistent = "persistent"
	PoolModeEphemeral  = "ephemeral"
)

// PoolRef names a pool.
type PoolRef struct {
	Kind      PoolKind `json:"kind"`
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
}

// ID is the stable pool identifier: kind/namespace/name.
func (p PoolRef) ID() string { return string(p.Kind) + "/" + p.Namespace + "/" + p.Name }

// MemberRef names one pool member.
type MemberRef struct {
	Kind      PoolKind `json:"kind"`
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
}

// ID is the stable member identifier: kind/namespace/member. It survives
// claims and releases; SessionID tells claims of one member apart.
func (m MemberRef) ID() string { return string(m.Kind) + "/" + m.Namespace + "/" + m.Name }

// PoolStatus is what a user sees when choosing a pool.
type PoolStatus struct {
	ID string `json:"id"`
	PoolRef
	Mode    string `json:"mode"`
	Members int    `json:"members"`
	Claimed int    `json:"claimed"`
	Free    int    `json:"free"`
	// Reserved counts members that another program holds for a while, for
	// example to update them. Nobody can claim one.
	Reserved int `json:"reserved,omitempty"`
	// Home is the size of the home disk that each person gets in this pool.
	Home string `json:"home,omitempty"`
	// Accounts says that a desktop of this pool signs its person in by itself.
	Accounts bool `json:"accounts,omitempty"`
	// Scale is set for a pool that grows and shrinks by itself.
	Scale *PoolScaling `json:"scale,omitempty"`
	// Rules are the things that the pool turns off for its desktops.
	Rules []string `json:"rules,omitempty"`
	// RulesUnread says that they are off because nobody can read the settings.
	RulesUnread bool `json:"rulesUnread,omitempty"`
	// Open says that everybody who signs in may use the pool.
	Open bool `json:"open"`
	// Allow lists who may use a pool that is not open. AccessError says why
	// only admins, or nobody, can get in now. Only admins see the two.
	Allow       []string `json:"allow,omitempty"`
	AccessError string   `json:"accessError,omitempty"`
	// NewImage is the image that the pool gets now, or that failed. For admins.
	NewImage *ImageRun `json:"newImage,omitempty"`
}

// MemberClaim is the cluster-visible claim on a member: its Lease.
type MemberClaim struct {
	Member     MemberRef
	Pool       string
	Holder     string
	AcquiredAt time.Time
	RenewedAt  time.Time
	Duration   time.Duration
	// Version is the Lease resourceVersion.
	Version string
	// Session is the console presence the broker recorded on the Lease.
	Session SessionMarks
	// Update is what an update program and the holder say on the Lease.
	Update UpdateMarks
	// Golden is the golden VM that a Release of an ephemeral VM member
	// recorded on the Lease before it began to recycle the member. Empty
	// for all other claims.
	Golden string
	// Home is the mark with the home disk settings of the pool. It is here
	// because a member that is made again loses its own marks for a moment.
	Home string
	// Accounts is the mark of a pool whose desktops sign their person in.
	Accounts string
	// Rules is the mark of a pool that has rules.
	Rules string
	// Settings is the mark of a pool that has settings.
	Settings string
	// Release is the mark of a release or a stop that a broker began.
	Release ReleaseMark
	// Wipe is the mark of a release that makes a persistent member again from
	// Golden, without the files of its person.
	Wipe string
	// Visit says which admin opened the desktop last. See visit.go.
	Visit VisitMark
}

// UpdateMarks connect a desktop to the program that updates it, such as the
// bootc-vdi plugin (docs/vdi.md). That program sets Ready to the version that
// waits for the holder. When the holder says yes, Now gets the same value, and
// the program may restart the desktop. If the program set By, it may also do that
// from then on without a yes. All end with the claim.
type UpdateMarks struct {
	Ready, Now string
	By         time.Time
}

// Accepted reports a yes to the version that waits, not to an older one.
func (u UpdateMarks) Accepted() bool { return u.Ready != "" && u.Now == u.Ready }

// limit is the time after which the update that waits needs no yes, and how many
// seconds are left. Both are nil without a limit, and after a yes.
func (u UpdateMarks) limit(now time.Time) (*time.Time, *float64) {
	if u.Ready == "" || u.Accepted() || u.By.IsZero() {
		return nil, nil
	}
	left := max(0, u.By.Sub(now).Seconds())
	return &u.By, &left
}

// SessionMarks is the console presence of a claim, as the broker records
// it on the claim's Lease. It is presence, not activity: an open console
// says nothing about whether the user types.
type SessionMarks struct {
	// ConnectedAt is when the current or last connected period began.
	ConnectedAt time.Time
	// DisconnectedAt is when the last console closed; zero while connected
	// or if no console was ever opened.
	DisconnectedAt time.Time
	// StoppedAt is when the policy stopped the desktop and left it to its
	// holder. Zero if it did not, or if the desktop started again since.
	StoppedAt time.Time
	// StartedAt is when the holder started the desktop again. The policy counts
	// from there. Zero if that never happened.
	StartedAt time.Time
}

// SessionID identifies one claim of a member. A new claim, or a takeover
// of an expired one, gets a new acquisition time and so a new ID.
func (c MemberClaim) SessionID() string {
	sum := sha256.Sum256([]byte(c.Member.ID() + "\x00" + c.Holder + "\x00" + c.AcquiredAt.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:8])
}

// Expired reports a claim whose Lease another identity may take over.
func (c MemberClaim) Expired(now time.Time) bool {
	return c.Holder == "" || c.Duration <= 0 || now.After(c.RenewedAt.Add(c.Duration))
}

// MemberState is the observed lifecycle state of a member.
type MemberState struct {
	Phase   string `json:"phase"`
	Running bool   `json:"running"`
	// The consoles the member offers when it runs: VNC is a VM with a
	// graphics device; Terminal is a VM serial console or a CT shell.
	VNC      bool `json:"-"`
	Terminal bool `json:"-"`
	// Integrated is a VM whose screen Corral serves itself, over RDP. VNC
	// does not work for it.
	Integrated bool `json:"-"`
	// OldRules says that the desktop started before a rule of its pool, and
	// still allows what the rule turns off.
	OldRules bool `json:"-"`
	// Unschedulable is what the scheduler says when the member fits on no node.
	Unschedulable string `json:"-"`
	// Ephemeral is a member that a release makes again. A member that is not
	// keeps its disks, with the files of its person.
	Ephemeral bool `json:"-"`
	// Stopped is a member that does not run and does not start.
	Stopped bool `json:"-"`
}

// Cluster is everything the broker needs from Kubernetes. KubeCluster is
// the production implementation; vditest.Cluster is an in-memory fake.
type Cluster interface {
	// Pools lists the VM and CT pools in namespace.
	Pools(namespace string) ([]PoolStatus, error)
	// Claims lists the user claims on pool members in namespace.
	Claims(namespace string) ([]MemberClaim, error)
	// Access reads who may use pool. An error means that nobody can tell, and
	// never that the pool is open.
	Access(pool PoolRef) (PoolAccess, error)
	// PoolOf is the pool of a VM, or empty if it has none.
	PoolOf(ref MemberRef) (pool string, err error)
	// GetClaim reads one member's claim; found is false when it has none.
	GetClaim(ref MemberRef) (claim MemberClaim, found bool, err error)
	// ClaimMember atomically claims a member of pool for identity and
	// starts it. An identity that already holds a member gets it back.
	// It fails with ErrPoolNotFound or ErrPoolExhausted; a failed start
	// returns the member with a *StartError and keeps the claim.
	ClaimMember(pool PoolRef, identity string) (member string, err error)
	// MemberState reports the lifecycle state of a claimed member.
	MemberState(c MemberClaim) (MemberState, error)
	// StartMember starts a claimed member.
	StartMember(c MemberClaim) error
	// ReleaseMember ends c, provided c.Holder still holds it. A persistent
	// member stops and keeps its disks; an ephemeral one is recreated. On
	// a lifecycle failure the claim is kept, so the release can be retried.
	ReleaseMember(c MemberClaim) error
	// StopMember stops a claimed member, provided c.Holder still holds it. The
	// claim and the disks stay. It is no error if the member is stopped.
	StopMember(c MemberClaim) error
	// WipeSource is the VM that a release with a wipe makes the member of c again
	// from. It is an error if there is none.
	WipeSource(c MemberClaim) (golden string, err error)
	// UpdateClaim renews c to c.RenewedAt and records c.Session, provided
	// the claim is still at c.Version. updated is false when it changed.
	UpdateClaim(c MemberClaim) (updated bool, err error)
	// UnfinishedReleases lists the members in namespace whose release took
	// the claim from the user and then stopped, longer ago than any release
	// takes. ReleaseMember ends such a claim.
	UnfinishedReleases(namespace string) ([]MemberClaim, error)
}

// phaseUnknown is the phase of a member that the cluster says nothing about.
const phaseUnknown = "Unknown"

// Broker errors. pkg/web maps them to HTTP status codes.
var (
	ErrUnauthenticated = errors.New("VDI self-service needs an authenticated identity")
	ErrForbidden       = errors.New("the desktop belongs to another user")
	ErrNotFound        = errors.New("no claimed desktop by that ID")
	ErrNoUpdate        = errors.New("no update waits for this desktop")
	// ErrKeepsFiles and ErrNeedsWipe refuse a release that would leave the files of
	// a person to the next one.
	ErrKeepsFiles = errors.New("this desktop is yours and keeps your files, so you cannot give it back yourself: ask an admin")
	ErrNeedsWipe  = errors.New("this desktop has the files of its person: say that they can be deleted, with ?files=delete")
)

// Actor is the caller of a broker operation. Identity comes from the
// trusted identity contract (ADR-0003, ADR-0006), never from the request
// body. An admin may inspect, start, and release any user's desktop. Only an admin
// may release a persistent one, because that deletes the files of its person.
type Actor struct {
	Identity string
	Admin    bool
	// Email is the verified email of an OIDC sign-in. A pool can name it in
	// place of the login, as CORRAL_ADMINS can.
	Email string
	// Groups are those of an OIDC sign-in, by exact name. A pool can name them
	// (access.go).
	Groups []string
	// Service is another Corral server and not a person. It can have the
	// rights of an admin, but not in a pool that is not for everybody.
	Service bool
}

// AuditEvent records one broker decision.
type AuditEvent struct {
	Action string // claim, start, release, force-release, wipe, visit, reclaim, stop, disconnect
	Actor  string
	Target string // a pool or member ID
	Holder string // the claim holder, when it differs from Actor
	Reason string // why the policy acted, such as ReclaimDisconnected or DisconnectIdle
	Err    error
	// Restricted says that the pool is not for everybody. Only the actor and
	// the admins may see the event.
	Restricted bool
}

// BrokerConfig configures NewBroker.
type BrokerConfig struct {
	// Namespaces holds the pools the broker serves. Members elsewhere are
	// invisible to it, whatever their labels say.
	Namespaces []string
	// Now is the clock (default time.Now).
	Now func() time.Time
	// Audit receives every claim, start, release, and reclaim (optional).
	Audit func(AuditEvent)
	// DisconnectGrace is how long a claim survives after its last console
	// closes. A reconnect within it cancels the reclaim. Zero disables
	// disconnect reclaim.
	DisconnectGrace time.Duration
	// PoolGrace returns the grace time of a pool that has its own (#1058), in
	// place of DisconnectGrace. With an error, no disconnect ends a session
	// earlier than the last time that was read. Nil: no pool has one.
	PoolGrace func(PoolRef) (after time.Duration, set bool, err error)
	// MaxSession ends a session this long after the claim, or after the last
	// start, whether or not a console is open. Zero disables the ceiling.
	// A persistent desktop then stops and stays claimed.
	MaxSession time.Duration
	// MaxJobs is how many releases and stops run at the same time (default
	// DefaultMaxJobs). The others wait.
	MaxJobs int
	// PersistentRuns lets a persistent desktop run on after a disconnect, unless
	// its pool says something else. DisconnectGrace is then for the others.
	PersistentRuns bool
	// IdleTimes returns the idle time of each pool in namespace that has one
	// (#957). The broker asks before each Reconcile. Nil: no pool has one.
	IdleTimes IdleTimes
	// EveryoneAdmin says that the server has no list of admins, so every
	// caller is one. Pools with accounts are then refused.
	EveryoneAdmin bool
}

// Desktop is a claimed member as the API reports it.
type Desktop struct {
	ID           string    `json:"id"`
	SessionID    string    `json:"sessionId"`
	PoolID       string    `json:"poolId"`
	Kind         PoolKind  `json:"kind"`
	Namespace    string    `json:"namespace"`
	Pool         string    `json:"pool"`
	Member       string    `json:"member"`
	Owner        string    `json:"owner"`
	ClaimedAt    time.Time `json:"claimedAt"`
	ClaimExpired bool      `json:"claimExpired,omitempty"`
	// Mode is PoolModePersistent or PoolModeEphemeral, or empty if the cluster does
	// not say it.
	Mode string `json:"mode,omitempty"`
	// Release is what the caller can do to give the desktop back: ReleaseFree,
	// ReleaseWipe or ReleaseNo.
	Release string `json:"release,omitempty"`
	// LastUsedAt is when the last console closed, or when it opened if it is open. It
	// is absent if there never was one. Corral does not see people who connect to a
	// desktop without it.
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	// Visitor is the last admin who opened the desktop of somebody else, and
	// VisitedAt when that was.
	Visitor    string     `json:"visitor,omitempty"`
	VisitedAt  *time.Time `json:"visitedAt,omitempty"`
	Phase      string     `json:"phase"`
	Running    bool       `json:"running"`
	StartError string     `json:"startError,omitempty"`
	// AccessError says why the caller cannot start or open the desktop any
	// more, although the claim is theirs. They can release it.
	AccessError string `json:"accessError,omitempty"`
	// Waiting is a desktop that was started and fits on no node yet. WaitReason
	// is the scheduler's message, for admins only.
	Waiting    bool   `json:"waiting,omitempty"`
	WaitReason string `json:"waitReason,omitempty"`
	waitReason string
	// Connected reports an open console on this broker.
	Connected      bool       `json:"connected"`
	DisconnectedAt *time.Time `json:"disconnectedAt,omitempty"`
	// LastInputAt is when a key or the mouse was last used in the open consoles,
	// or when the last of them opened. InputUnknown reports an open console that
	// cannot be measured; such a desktop never counts as idle.
	LastInputAt  *time.Time `json:"lastInputAt,omitempty"`
	InputUnknown bool       `json:"inputUnknown,omitempty"`
	// ReclaimAt is when the policy will end the session if nothing changes, and
	// ReclaimReason why. ReclaimAction is ActionStop or ActionRelease.
	ReclaimAt     *time.Time `json:"reclaimAt,omitempty"`
	ReclaimReason string     `json:"reclaimReason,omitempty"`
	ReclaimAction string     `json:"reclaimAction,omitempty"`
	// StoppedAt is when the policy stopped the desktop. It stays with its
	// owner, who can start it again.
	StoppedAt *time.Time `json:"stoppedAt,omitempty"`
	// UpdateReady is the version of an update that restarts the desktop and
	// waits for the owner. UpdateAccepted is the owner's yes to it.
	UpdateReady    string `json:"updateReady,omitempty"`
	UpdateAccepted bool   `json:"updateAccepted,omitempty"`
	// UpdateBy is there if the update does not wait forever: from then on the
	// desktop restarts without a yes. UpdateIn is the same in seconds from now.
	UpdateBy *time.Time `json:"updateBy,omitempty"`
	UpdateIn *float64   `json:"updateIn,omitempty"`
	// Updating reports that the update runs now, while the owner is away. Until it
	// ends, they cannot start or open the desktop.
	Updating bool `json:"updating,omitempty"`
	// Home reports that the owner's files are on a home disk, which the owner
	// gets again with the next desktop of the pool.
	Home bool `json:"home,omitempty"`
	// OldRules says that a rule of the pool holds only after the next start.
	OldRules bool `json:"oldRules,omitempty"`
}

// Broker is the self-service layer over a Cluster.
type Broker struct {
	cluster    Cluster
	namespaces []string
	now        func() time.Time
	audit      func(AuditEvent)
	grace      time.Duration
	maxSession time.Duration
	started    time.Time

	everyoneAdmin bool

	idle   idlePools
	graces poolGraces

	persistentRuns bool

	mu       sync.Mutex
	presence map[string]*presence // namespace/member → open consoles
	modes    map[string]claimMode // namespace/member → what it is

	reconcileMu sync.Mutex

	id   string // tells this process apart from others, on a ReleaseMark
	jobs *jobRunner

	scaled *scaledPools
	images imageRuns
}

// NewBroker returns a broker that serves the pools in cfg.Namespaces.
func NewBroker(c Cluster, cfg BrokerConfig) *Broker {
	b := &Broker{cluster: c, now: cfg.Now, audit: cfg.Audit, grace: cfg.DisconnectGrace, maxSession: cfg.MaxSession, everyoneAdmin: cfg.EveryoneAdmin, presence: map[string]*presence{}, modes: map[string]claimMode{},
		persistentRuns: cfg.PersistentRuns,
		id:             rand.Text(), jobs: newJobRunner(cfg.MaxJobs), scaled: newScaledPools()}
	b.idle.times = cfg.IdleTimes
	b.graces.read = cfg.PoolGrace
	for _, ns := range cfg.Namespaces {
		if ns = strings.TrimSpace(ns); ns != "" && !slices.Contains(b.namespaces, ns) {
			b.namespaces = append(b.namespaces, ns)
		}
	}
	if b.now == nil {
		b.now = time.Now
	}
	if b.audit == nil {
		b.audit = func(AuditEvent) {}
	}
	b.started = b.now().UTC()
	return b
}

// Namespaces returns the namespaces the broker serves.
func (b *Broker) Namespaces() []string { return slices.Clone(b.namespaces) }

func (b *Broker) serves(ns string) bool { return slices.Contains(b.namespaces, ns) }

func validKind(k PoolKind) bool { return k == PoolKindVM || k == PoolKindCT }

func checkActor(a Actor) error {
	switch id := strings.TrimSpace(a.Identity); {
	case id == "":
		return ErrUnauthenticated
	case reservedIdentity(id):
		return fmt.Errorf("%w: identity %q is reserved", ErrForbidden, id)
	}
	return nil
}

// Pools lists the pools that the actor may use. An admin sees all of them, and
// who may use each.
func (b *Broker) Pools(a Actor) ([]PoolStatus, error) {
	var out []PoolStatus
	images := b.images.all()
	for _, ns := range b.namespaces {
		pools, err := b.cluster.Pools(ns)
		if err != nil {
			return nil, fmt.Errorf("list pools in ns/%s: %w", ns, err)
		}
		for _, p := range b.withScaling(ns, pools) {
			access, readErr := b.cluster.Access(p.PoolRef)
			err := decideAccess(a, access, readErr, b.everyoneAdmin)
			if errors.Is(err, ErrNoAccess) {
				if readErr != nil {
					logRefusal(a, p.PoolRef, readErr)
				}
				continue
			}
			p.Open = readErr == nil && len(access.Allow) == 0
			if a.Admin {
				p.Allow = access.Allow
				if run, ok := images[p.PoolRef]; ok {
					p.NewImage = &run
				}
				if err != nil {
					p.AccessError = err.Error()
				} else if readErr != nil {
					p.AccessError = "only admins may use it now: " + readErr.Error()
				}
			}
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Claim gives the actor a desktop from pool, starting it when needed. A
// retry returns the desktop the actor already holds. A failed start keeps
// the claim and reports it in Desktop.StartError.
func (b *Broker) Claim(a Actor, pool PoolRef) (Desktop, error) {
	if err := checkActor(a); err != nil {
		return Desktop{}, err
	}
	if !validKind(pool.Kind) || !b.serves(pool.Namespace) || pool.Name == "" {
		return Desktop{}, fmt.Errorf("%w: %s", ErrPoolNotFound, pool.ID())
	}
	err := b.accountsAllowed(pool)
	if err == nil {
		err = b.mayUse(a, pool)
	}
	if errors.Is(err, ErrNoAccess) {
		// The same answer as for a pool that is not there.
		err = fmt.Errorf("%w: %s", ErrPoolNotFound, pool.ID())
	}
	if err != nil {
		b.record(pool, AuditEvent{Action: "claim", Actor: a.Identity, Target: pool.ID(), Err: err})
		return Desktop{}, err
	}
	member, err := b.cluster.ClaimMember(pool, a.Identity)
	err = b.afterClaim(a, pool, member, err)
	if errors.As(err, new(*MakingError)) { // afterClaim wrote the audit
		return Desktop{}, err
	}
	var startErr *StartError
	if err != nil && !errors.As(err, &startErr) {
		if errors.Is(err, ErrPoolNotFound) && !a.Admin {
			err = fmt.Errorf("%w: %s", ErrPoolNotFound, pool.ID())
		}
		b.record(pool, AuditEvent{Action: "claim", Actor: a.Identity, Target: pool.ID(), Err: err})
		return Desktop{}, err
	}
	ref := MemberRef{Kind: pool.Kind, Namespace: pool.Namespace, Name: member}
	b.record(pool, AuditEvent{Action: "claim", Actor: a.Identity, Target: ref.ID(), Err: err})
	c, found, getErr := b.cluster.GetClaim(ref)
	if getErr != nil || !found || c.Holder != a.Identity {
		// The claim succeeded; report it even if it cannot be read back.
		now := b.now().UTC()
		c = MemberClaim{Member: ref, Pool: pool.Name, Holder: a.Identity, AcquiredAt: now, RenewedAt: now, Duration: claimDuration}
	}
	if marks, _ := b.sessionMarks(c); startErr == nil && !marks.StoppedAt.IsZero() {
		b.noteStart(c)
	}
	state := b.memberState(c)
	if err := b.cameBack(c, state); err != nil {
		return Desktop{}, err
	}
	d := b.desktopWithState(c, state)
	if startErr != nil {
		d.StartError = startErr.Error()
	}
	return d, nil
}

// accountsAllowed refuses a pool with accounts on a server without admins.
// There, everybody could open the desktop of everybody, and be that person.
func (b *Broker) accountsAllowed(pool PoolRef) error {
	if !b.everyoneAdmin {
		return nil
	}
	pools, err := b.cluster.Pools(pool.Namespace)
	if err != nil {
		return fmt.Errorf("read pool %s: %w", pool.ID(), err)
	}
	for _, p := range pools {
		if p.PoolRef == pool && p.Accounts {
			return ErrAccountsNeedAdmins
		}
	}
	return nil
}

// Desktops lists the actor's desktops; all lists every user's (admin only).
func (b *Broker) Desktops(a Actor, all bool) ([]Desktop, error) {
	if err := checkActor(a); err != nil {
		return nil, err
	}
	if all && !a.Admin {
		return nil, fmt.Errorf("%w: listing every desktop needs an admin", ErrForbidden)
	}
	out := []Desktop{}
	for _, ns := range b.namespaces {
		claims, err := b.cluster.Claims(ns)
		if err != nil {
			return nil, fmt.Errorf("list claims in ns/%s: %w", ns, err)
		}
		for _, c := range claims {
			if all || c.Holder == a.Identity {
				out = append(out, b.ownDesktop(a, c))
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// authorize returns ref's claim if the actor may act on it: the actor
// holds it, or is an admin.
func (b *Broker) authorize(a Actor, ref MemberRef) (MemberClaim, error) {
	if err := checkActor(a); err != nil {
		return MemberClaim{}, err
	}
	if !validKind(ref.Kind) || !b.serves(ref.Namespace) || ref.Name == "" {
		return MemberClaim{}, fmt.Errorf("%w: %s", ErrNotFound, ref.ID())
	}
	c, found, err := b.cluster.GetClaim(ref)
	if err != nil {
		return MemberClaim{}, fmt.Errorf("read claim of %s: %w", ref.ID(), err)
	}
	if !found || c.Holder == "" || c.Holder == CTReconcilerHolder {
		return MemberClaim{}, fmt.Errorf("%w: %s", ErrNotFound, ref.ID())
	}
	if c.Holder != a.Identity && !a.Admin {
		if err := b.mayUse(a, c.poolRef()); err != nil {
			return MemberClaim{}, fmt.Errorf("%w: %s", ErrNotFound, ref.ID())
		}
		return MemberClaim{}, fmt.Errorf("%w: %s", ErrForbidden, ref.ID())
	}
	return c, nil
}

// authorizeUse is authorize for what a person does with a desktop: the pool must
// let them in too. A release does not need that.
func (b *Broker) authorizeUse(a Actor, ref MemberRef) (MemberClaim, error) {
	c, err := b.authorize(a, ref)
	if err != nil {
		return c, err
	}
	return c, b.mayUse(a, c.poolRef())
}

// ownDesktop is a desktop in the list of a. It says so when the pool does not let
// its person in any more.
func (b *Broker) ownDesktop(a Actor, c MemberClaim) Desktop {
	d := b.desktop(c).forActor(a)
	if !a.Admin || b.everyoneAdmin {
		access, readErr := b.cluster.Access(c.poolRef())
		if err := decideAccess(a, access, readErr, b.everyoneAdmin); err != nil {
			d.AccessError = err.Error()
		}
	}
	return d
}

// Desktop inspects one desktop.
func (b *Broker) Desktop(a Actor, ref MemberRef) (Desktop, error) {
	c, err := b.authorize(a, ref)
	if err != nil {
		return Desktop{}, err
	}
	return b.ownDesktop(a, c), nil
}

// Start starts a claimed desktop, e.g. after a failed start at claim time.
// A running desktop is left alone.
func (b *Broker) Start(a Actor, ref MemberRef) (Desktop, error) {
	c, err := b.authorizeUse(a, ref)
	if err != nil {
		return Desktop{}, err
	}
	if c.Release.Asked() {
		return Desktop{}, fmt.Errorf("%s: %w", ref.ID(), c.Release.Busy())
	}
	if b.everyoneAdmin && c.Accounts != "" { // claimed while the server had admins
		return Desktop{}, ErrAccountsNeedAdmins
	}
	state := b.memberState(c)
	if err := b.cameBack(c, state); err != nil {
		return Desktop{}, err
	}
	if state.Running {
		if marks, _ := b.sessionMarks(c); !marks.StoppedAt.IsZero() { // started without the broker
			b.noteStart(c)
		}
		return b.desktop(c), nil
	}
	if err = b.cluster.StartMember(c); err == nil {
		b.noteStart(c)
	}
	b.record(c.poolRef(), AuditEvent{Action: "start", Actor: a.Identity, Target: ref.ID(), Holder: c.Holder, Err: err})
	d := b.desktop(c)
	if err != nil {
		d.StartError = err.Error()
	}
	return d, nil
}

// Update records the actor's yes to the update that waits. The program that
// offered it then restarts the desktop. A second yes changes nothing.
func (b *Broker) Update(a Actor, ref MemberRef) (Desktop, error) {
	for range 5 { // the update program and Reconcile write to the Lease too
		c, err := b.authorizeUse(a, ref)
		if err != nil {
			return Desktop{}, err
		}
		if c.Release.Asked() {
			return Desktop{}, fmt.Errorf("%s: %w", ref.ID(), c.Release.Busy())
		}
		if c.Update.Ready == "" {
			return Desktop{}, ErrNoUpdate
		}
		if c.Update.Accepted() {
			return b.desktop(c), nil
		}
		c.Update.Now = c.Update.Ready
		saved, err := b.cluster.UpdateClaim(c)
		if err != nil || saved {
			b.record(c.poolRef(), AuditEvent{Action: "update", Actor: a.Identity, Target: ref.ID(), Holder: c.Holder, Reason: c.Update.Ready, Err: err})
			return b.desktop(c), err
		}
	}
	return Desktop{}, fmt.Errorf("the claim on %s keeps changing, try again", ref.ID())
}

// What a caller can do to give a desktop back, as Desktop.Release says it.
const (
	ReleaseNo   = "no"   // it keeps their files, and an admin can take it back
	ReleaseFree = "yes"  // it is made again anyway
	ReleaseWipe = "wipe" // BeginWipe, which deletes the files on it
)

// releaseFor is Desktop.Release for the actor a.
func releaseFor(a Actor, mode string) string {
	switch {
	case mode == PoolModeEphemeral:
		return ReleaseFree
	case mode == PoolModePersistent && a.Admin:
		return ReleaseWipe
	}
	return ReleaseNo
}

// BeginRelease releases an ephemeral desktop. A persistent one has the files of its
// person, and the next one must not get them, so that needs BeginWipe.
func (b *Broker) BeginRelease(a Actor, ref MemberRef) (func() error, error) {
	return b.beginRelease(a, ref, false)
}

// BeginWipe is BeginRelease for an admin. It also releases a persistent desktop: all
// that is on its disks goes, and it is made again from its template. A home disk
// stays.
func (b *Broker) BeginWipe(a Actor, ref MemberRef) (func() error, error) {
	return b.beginRelease(a, ref, true)
}

// checkFiles decides whether a may release c, which must not leave files of its
// person to the next one. It returns c with the marks of a wipe if it needs one.
func (b *Broker) checkFiles(a Actor, c MemberClaim, wipe bool) (MemberClaim, error) {
	state, err := b.cluster.MemberState(c)
	if err != nil {
		return c, fmt.Errorf("read %s: %w", c.Member.ID(), err)
	}
	switch {
	case state.Ephemeral:
		return c, nil
	case !a.Admin:
		return c, fmt.Errorf("%s: %w", c.Member.ID(), ErrKeepsFiles)
	case !wipe:
		return c, fmt.Errorf("%s: %w", c.Member.ID(), ErrNeedsWipe)
	}
	golden, err := b.cluster.WipeSource(c)
	if err != nil {
		return c, fmt.Errorf("%s: %w", c.Member.ID(), err)
	}
	c.Golden, c.Wipe = golden, wipeOn
	return c, nil
}

// beginRelease authorizes the actor to release ref and returns the release
// itself, which may run for minutes (an ephemeral member is recreated).
// Callers run it in the background. It waits while MaxJobs others run. The
// holder keeps the desktop if the release fails, so it can be retried. After
// ErrCloneSlow, the broker retries it by itself.
func (b *Broker) beginRelease(a Actor, ref MemberRef, wipe bool) (func() error, error) {
	c, err := b.authorize(a, ref)
	if err != nil {
		return nil, err
	}
	if b.elsewhere(c) {
		return nil, fmt.Errorf("%s: %w", ref.ID(), c.Release.Busy())
	}
	if c, err = b.checkFiles(a, c, wipe); err != nil {
		return nil, err
	}
	action, holder := "release", ""
	if c.Holder != a.Identity {
		action, holder = "force-release", c.Holder
	}
	if c.Wipe != "" {
		action = "wipe"
	}
	return func() error {
		err := b.releaseNow(c)
		b.record(c.poolRef(), AuditEvent{Action: action, Actor: a.Identity, Target: ref.ID(), Holder: holder, Err: err})
		return err
	}, nil
}

func (b *Broker) desktop(c MemberClaim) Desktop {
	return b.desktopWithState(c, b.memberState(c))
}

func (b *Broker) memberState(c MemberClaim) MemberState {
	state, err := b.cluster.MemberState(c)
	if err != nil {
		return MemberState{Phase: phaseUnknown}
	}
	return state
}

func (b *Broker) desktopWithState(c MemberClaim, state MemberState) Desktop {
	d := Desktop{
		ID: c.Member.ID(), SessionID: c.SessionID(),
		PoolID: PoolRef{Kind: c.Member.Kind, Namespace: c.Member.Namespace, Name: c.Pool}.ID(),
		Kind:   c.Member.Kind, Namespace: c.Member.Namespace, Pool: c.Pool, Member: c.Member.Name,
		Owner: c.Holder, ClaimedAt: c.AcquiredAt, ClaimExpired: c.Expired(b.now()),
	}
	if state.Phase != phaseUnknown {
		b.noteMode(c, state)
		d.Mode = PoolModePersistent
		if state.Ephemeral {
			d.Mode = PoolModeEphemeral
		}
	}
	marks, connected := b.sessionMarks(c)
	d.Connected = connected
	d.LastUsedAt = lastUsed(c, marks)
	if !marks.DisconnectedAt.IsZero() {
		at := marks.DisconnectedAt
		d.DisconnectedAt = &at
	}
	if at, reason := b.reclaimAt(c, marks, connected); reason != "" && (state.Ephemeral || !state.Stopped) {
		d.ReclaimAt, d.ReclaimReason, d.ReclaimAction = &at, reason, ActionStop
		if state.Ephemeral {
			d.ReclaimAction = ActionRelease
		}
	}
	if !marks.StoppedAt.IsZero() {
		at := marks.StoppedAt
		d.StoppedAt = &at
	}
	b.reportInput(&d, c)
	if c.Visit.By != "" {
		at := c.Visit.At
		d.Visitor, d.VisitedAt = c.Visit.By, &at
	}
	d.Phase, d.Running = state.Phase, state.Running
	d.Waiting, d.waitReason = state.Unschedulable != "", state.Unschedulable
	d.Home, d.OldRules = c.Home != "", state.OldRules
	d.UpdateReady, d.UpdateAccepted = c.Update.Ready, c.Update.Accepted()
	d.UpdateBy, d.UpdateIn = c.Update.limit(b.now())
	d.Updating = b.updating(c)
	return d
}
