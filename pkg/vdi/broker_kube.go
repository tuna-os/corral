package vdi

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

// KubeCluster is the production Cluster. It drives the VM pool primitives
// (Claim, Release) and the CT pool primitives (ClaimCTMember,
// ReleaseCTMember) through kubectl, so the broker inherits their Lease
// compare-and-swap guarantees unchanged.
func KubeCluster() Cluster { return kubeBrokerCluster{} }

type kubeBrokerCluster struct{}

// listClaimLeases lists every VM and CT member Lease in namespace. Both
// kinds carry the member label.
func listClaimLeases(namespace string) ([]lease, error) {
	out, err := run("kubectl", "get", "lease", "-n", namespace, "-l", labelVDIMember, "-o", "json")
	if err != nil {
		return nil, err
	}
	var res struct {
		Items []lease `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("decode claims: %w", err)
	}
	return res.Items, nil
}

// reservedMembers lists the VM members whose Lease another program holds. Its
// label is not labelVDIMember, so nothing here takes the Lease for a session.
func reservedMembers(namespace string) (map[string]bool, error) {
	out, err := run("kubectl", "get", "lease", "-n", namespace, "-l", labelReserved, "-o",
		"jsonpath={range .items[*]}{.metadata.labels."+strings.ReplaceAll(labelReserved, ".", `\.`)+`}{"\n"}{end}`)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, name := range strings.Fields(string(out)) {
		names[name] = true
	}
	return names, nil
}

// claimOf converts a member Lease to a MemberClaim. A Lease with a CT pool label
// belongs to a CT pool member; any other belongs to a VM pool member.
func claimOf(namespace string, l lease) MemberClaim {
	c := MemberClaim{
		Member:   MemberRef{Kind: PoolKindVM, Namespace: namespace, Name: l.Metadata.Labels[labelVDIMember]},
		Pool:     l.Metadata.Labels[labelPool],
		Holder:   l.Spec.HolderIdentity,
		Duration: time.Duration(l.Spec.LeaseDurationSeconds) * time.Second,
		Version:  l.Metadata.ResourceVersion,
	}
	if pool := l.Metadata.Labels[labelCTPool]; pool != "" {
		c.Member.Kind, c.Pool = PoolKindCT, pool
	}
	c.AcquiredAt, _ = time.Parse(time.RFC3339Nano, l.Spec.AcquireTime)
	c.RenewedAt, _ = time.Parse(time.RFC3339Nano, l.Spec.RenewTime)
	c.Session.ConnectedAt, _ = time.Parse(time.RFC3339Nano, l.Metadata.Annotations[annoConnectedAt])
	c.Session.DisconnectedAt, _ = time.Parse(time.RFC3339Nano, l.Metadata.Annotations[annoDisconnectedAt])
	c.Session.StartedAt, _ = time.Parse(time.RFC3339Nano, l.Metadata.Annotations[annoStartedAt])
	c.Session.StoppedAt, _ = time.Parse(time.RFC3339Nano, l.Metadata.Annotations[annoStoppedAt])
	c.Golden, c.Home = l.Metadata.Annotations[annoGolden], l.Metadata.Annotations[annoHome]
	c.Accounts, c.Settings, c.Rules = l.Metadata.Annotations[annoAccounts], l.Metadata.Annotations[annoSettings], l.Metadata.Annotations[annoRules]
	c.Release = parseReleaseMark(l.Metadata.Annotations[annoRelease])
	c.Wipe, c.Visit = l.Metadata.Annotations[annoWipe], parseVisitMark(l.Metadata.Annotations[annoVisit])
	c.Update = UpdateMarks{Ready: l.Metadata.Annotations[annoUpdateReady], Now: l.Metadata.Annotations[annoUpdateNow]}
	c.Update.By, _ = time.Parse(time.RFC3339Nano, l.Metadata.Annotations[annoUpdateBy])
	return c
}

// claimLease renders c as its Lease, the inverse of claimOf.
func claimLease(c MemberClaim) lease {
	ref := vmLeaseRef(c.Member.Namespace, c.Pool, c.Member.Name)
	if c.Member.Kind == PoolKindCT {
		ref = ctLeaseRef(c.Member.Namespace, c.Pool, c.Member.Name)
	}
	var l lease
	l.Metadata.Name, l.Metadata.ResourceVersion, l.Metadata.Labels = ref.Name, c.Version, ref.Labels
	l.Spec.HolderIdentity = c.Holder
	l.Spec.AcquireTime = leaseTime(c.AcquiredAt)
	l.Spec.RenewTime = leaseTime(c.RenewedAt)
	l.Spec.LeaseDurationSeconds = int32(c.Duration / time.Second)
	marks := map[string]string{}
	for key, at := range map[string]time.Time{annoConnectedAt: c.Session.ConnectedAt, annoDisconnectedAt: c.Session.DisconnectedAt, annoStartedAt: c.Session.StartedAt, annoStoppedAt: c.Session.StoppedAt, annoUpdateBy: c.Update.By} {
		if !at.IsZero() {
			marks[key] = at.UTC().Format(time.RFC3339Nano)
		}
	}
	for key, value := range map[string]string{annoRelease: c.Release.String(), annoWipe: c.Wipe, annoVisit: c.Visit.String(), annoGolden: c.Golden, annoHome: c.Home, annoAccounts: c.Accounts, annoSettings: c.Settings, annoRules: c.Rules, annoUpdateReady: c.Update.Ready, annoUpdateNow: c.Update.Now} {
		if value != "" {
			marks[key] = value
		}
	}
	if len(marks) > 0 {
		l.Metadata.Annotations = marks
	}
	return l
}

func (kubeBrokerCluster) Pools(namespace string) ([]PoolStatus, error) {
	vms, err := listPoolVMs(namespace, "")
	if err != nil {
		return nil, fmt.Errorf("list VM pool members: %w", err)
	}
	leases, err := listClaimLeases(namespace)
	if err != nil {
		return nil, fmt.Errorf("list claims: %w", err)
	}
	now := time.Now().UTC()
	live := map[string]bool{}
	for _, l := range leases {
		if l.Metadata.Labels[labelCTPool] == "" && !leaseExpired(l, now) {
			live[l.Metadata.Labels[labelVDIMember]] = true
		}
	}
	reserved, err := reservedMembers(namespace)
	if err != nil {
		return nil, fmt.Errorf("list reserved members: %w", err)
	}
	rules := RulesOfPools(runner, namespace, marksOf(namespace, vms))
	byPool := map[string]*PoolStatus{}
	for _, v := range vms {
		name := v.Metadata.Labels[labelPool]
		p, ok := byPool[name]
		if !ok {
			ref := PoolRef{Kind: PoolKindVM, Namespace: namespace, Name: name}
			p = &PoolStatus{ID: ref.ID(), PoolRef: ref, Mode: PoolModePersistent, Rules: rules[PoolKey{namespace, name}].List(), RulesUnread: rules[PoolKey{namespace, name}].Unread != nil}
			byPool[name] = p
		}
		if v.Metadata.Labels[labelMode] == PoolModeEphemeral {
			p.Mode = PoolModeEphemeral
		}
		if p.Home == "" {
			if s, err := parseHome(v.Metadata.Annotations[annoHome]); err == nil {
				p.Home = s.Size
			}
		}
		p.Accounts = p.Accounts || v.Metadata.Annotations[annoAccounts] == accountsOn
		p.Members++
		switch {
		case live[v.Metadata.Name]:
			p.Claimed++
		case reserved[v.Metadata.Name]:
			p.Reserved++
		case assignedIdentity(v) == "":
			p.Free++
		}
	}
	out := make([]PoolStatus, 0, len(byPool))
	for _, p := range byPool {
		out = append(out, *p)
	}

	specs, _, err := ListCTPools(namespace)
	if err != nil {
		return nil, fmt.Errorf("list CT pools: %w", err)
	}
	for _, spec := range specs {
		members, claims, err := observeCTPool(spec)
		if err != nil {
			return nil, err
		}
		s := ctPoolStatus(spec, members, claims, ctNow())
		ref := PoolRef{Kind: PoolKindCT, Namespace: namespace, Name: spec.Name}
		out = append(out, PoolStatus{ID: ref.ID(), PoolRef: ref, Mode: spec.Mode, Members: s.Desired, Claimed: s.Claimed, Free: s.Free})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (kubeBrokerCluster) Claims(namespace string) ([]MemberClaim, error) {
	leases, err := listClaimLeases(namespace)
	if err != nil {
		return nil, err
	}
	var out []MemberClaim
	for _, l := range leases {
		if c := claimOf(namespace, l); c.Member.Name != "" && c.Holder != "" && c.Holder != CTReconcilerHolder {
			out = append(out, c)
		}
	}
	return out, nil
}

// UnfinishedReleases finds CT members only: a VM member keeps its holder until
// the end of the release, with a ReleaseMark.
func (kubeBrokerCluster) UnfinishedReleases(namespace string) ([]MemberClaim, error) {
	leases, err := listClaimLeases(namespace)
	if err != nil {
		return nil, err
	}
	var out []MemberClaim
	for _, l := range leases {
		c := claimOf(namespace, l)
		if c.Member.Kind == PoolKindCT && c.Member.Name != "" && c.Holder == CTReconcilerHolder && leaseExpired(l, ctNow()) {
			out = append(out, c)
		}
	}
	return out, nil
}

func claimLeaseName(ref MemberRef) string {
	if ref.Kind == PoolKindCT {
		return ctLeasePrefix + ref.Name
	}
	return leaseName(ref.Name)
}

func (kubeBrokerCluster) GetClaim(ref MemberRef) (MemberClaim, bool, error) {
	l, found, err := findLease(ref.Namespace, claimLeaseName(ref))
	if err != nil || !found {
		return MemberClaim{}, false, err
	}
	c := claimOf(ref.Namespace, l)
	if c.Member.Kind != ref.Kind || c.Member.Name != ref.Name {
		// A Lease of the other kind (or a foreign one) under the same name.
		return MemberClaim{}, false, nil
	}
	return c, true, nil
}

// Access reads who may use a pool. CT pools have no such setting.
func (kubeBrokerCluster) Access(pool PoolRef) (PoolAccess, error) {
	if pool.Kind == PoolKindCT {
		return PoolAccess{}, nil
	}
	if pool.Name == "" {
		return PoolAccess{}, fmt.Errorf("%w: a claim without the name of its pool", ErrPoolSettings)
	}
	return accessOf(pool.Namespace, pool.Name)
}

func (kubeBrokerCluster) PoolOf(ref MemberRef) (string, error) {
	if ref.Kind != PoolKindVM {
		return "", nil
	}
	return kubevirt.NewClient(ref.Namespace).VMLabel(ref.Name, labelPool)
}

func (kubeBrokerCluster) ClaimMember(pool PoolRef, identity string) (string, error) {
	if pool.Kind == PoolKindCT {
		return ClaimCTMember(pool.Namespace, pool.Name, identity)
	}
	return Claim(pool.Namespace, pool.Name, identity)
}

func (kubeBrokerCluster) MemberState(c MemberClaim) (MemberState, error) {
	if c.Member.Kind == PoolKindCT {
		members, err := ctc.ListMembers(c.Member.Namespace, c.Pool)
		if err != nil {
			return MemberState{}, err
		}
		for _, m := range members {
			if m.Name == c.Member.Name {
				state := m.state()
				return MemberState{Phase: string(state), Running: state == CTMemberReady, Terminal: true, Ephemeral: true, Unschedulable: m.waits()}, nil
			}
		}
		return MemberState{Phase: string(CTMemberMissing), Ephemeral: true}, nil
	}
	out, err := run("kubectl", "get", "vm", c.Member.Name, "-n", c.Member.Namespace, "-o", "json")
	if isNotFound(out, err) && err != nil {
		// The other members say what it was.
		spec, err := memberSpecOf(c.Member.Namespace, c.Member.Name, vmListItem{}, false, claimLease(c))
		return MemberState{Phase: string(CTMemberMissing), Stopped: true, Ephemeral: spec.ephemeral}, err
	}
	if err != nil {
		return MemberState{}, err
	}
	var v struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Metadata struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
				Spec struct {
					Domain struct {
						Devices struct {
							Graphics *bool `json:"autoattachGraphicsDevice"`
							Serial   *bool `json:"autoattachSerialConsole"`
						} `json:"devices"`
					} `json:"domain"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
		Status struct {
			PrintableStatus string        `json:"printableStatus"`
			Conditions      []vmCondition `json:"conditions"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return MemberState{}, fmt.Errorf("decode VM %s: %w", c.Member.Name, err)
	}
	phase := v.Status.PrintableStatus
	if phase == "" {
		phase = "Unknown"
	}
	// KubeVirt attaches both devices unless the VM opts out.
	devices := v.Spec.Template.Spec.Domain.Devices
	running, integrated, oldRules := phase == "Running", false, false
	if running {
		var d kubevirt.Display
		d, integrated = kubevirt.InContext("").FindDisplay(c.Member.Namespace, c.Member.Name)
		held := kubevirt.DisplaySwitchesOf(v.Spec.Template.Metadata.Annotations).Held
		oldRules = integrated && slices.ContainsFunc(held, d.Allowed)
	}
	return MemberState{
		Phase: phase, Running: running, Integrated: integrated, OldRules: oldRules, Unschedulable: unschedulable(phase, v.Status.Conditions), Stopped: phase == "Stopped",
		Ephemeral: v.Metadata.Labels[labelMode] == PoolModeEphemeral || c.Golden != "" && c.Wipe == "",
		VNC:       devices.Graphics == nil || *devices.Graphics, Terminal: devices.Serial == nil || *devices.Serial,
	}, nil
}

func (kubeBrokerCluster) StartMember(c MemberClaim) error {
	if c.Member.Kind == PoolKindCT {
		return ctc.StartMember(c.Member.Namespace, c.Member.Name)
	}
	return startClaimed(c)
}

func (kubeBrokerCluster) StopMember(c MemberClaim) error {
	ns, name := c.Member.Namespace, c.Member.Name
	if c.Member.Kind != PoolKindVM {
		return fmt.Errorf("%s: a CT desktop has nothing to keep; release it", c.Member.ID())
	}
	unlock, err := lockMember(ns, name)
	if err != nil {
		return err
	}
	defer unlock()
	switch l, err := readLease(ns, leaseName(name)); {
	case err != nil:
		return fmt.Errorf("read claim for %s: %w", name, err)
	case l.Spec.HolderIdentity != c.Holder:
		return fmt.Errorf("member %s is claimed by %q, not %q", name, l.Spec.HolderIdentity, c.Holder)
	}
	if err := kubevirt.NewClient(ns).StopVM(name); err != nil && !isNotRunning(err) {
		if _, found, getErr := getVM(ns, name); getErr == nil && !found {
			return nil // somebody deleted it
		}
		return fmt.Errorf("stop %s: %w (its user keeps it)", name, err)
	}
	return nil
}

func (kubeBrokerCluster) UpdateClaim(c MemberClaim) (bool, error) {
	if c.Version == "" {
		return false, fmt.Errorf("claim of %s has no resourceVersion", c.Member.ID())
	}
	return updateLease(c.Member.Namespace, claimLease(c)), nil
}

func (kubeBrokerCluster) WipeSource(c MemberClaim) (string, error) {
	return wipeSource(c.Member.Namespace, c.Pool)
}

func (kubeBrokerCluster) ReleaseMember(c MemberClaim) error {
	if c.Member.Kind == PoolKindCT {
		return ReleaseCTMember(c.Member.Namespace, c.Pool, c.Member.Name, c.Holder, false)
	}
	return Release(c.Member.Namespace, c.Member.Name, c.Holder)
}
