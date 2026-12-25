package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

// The size of a VM pool (#954). Growing clones new members, shrinking deletes
// free ones.
//
// Each member, the new one and the old one, first gets the reservation of a pool
// update (reserveMember): the Lease that a claim needs too. Only one of a claim
// and a shrink can have it, so a desktop that somebody has is never deleted.
//
// Two admins can scale a pool at the same time. A shrink writes on its
// reservation that the member leaves. After that it counts the others, and
// deletes nothing if too few would stay. Of two, the later one to write sees the
// mark of the other. A growing pool counts the reservations as members in the
// same way.

// annoLeaving is on the reservation of a member that a shrink deletes.
const annoLeaving = "corral.dev/vdi-leaving"

// ErrNoTemplate refuses to grow a pool when nobody knows what to clone.
var ErrNoTemplate = errors.New("nothing says which VM the desktops of the pool are clones of; name it with --from")

// ScaleOpts say what a pool should become.
type ScaleOpts struct {
	Size int
	// From is the VM to clone, for a persistent pool. Corral remembers it.
	From string
	// DeleteUsed also deletes free desktops of a persistent pool that somebody
	// had, or may have had, with the files on them.
	DeleteUsed bool
}

// PoolScale says what ScalePool did.
type PoolScale struct {
	Size    int // desktops that the pool has now
	Added   []string
	Deleted []string
	// These are the ones that a shrink wanted and did not delete.
	InUse []string // somebody has it, or an update program works on it
	Used  []string // it is free, and can have the files of a person
	// Unfinished are reserved by another update or scale that runs, or that
	// stopped half way.
	Unfinished []string
}

// poolSlot is a member, or a name that a claim or a reservation of the pool
// keeps while its VM is not there.
type poolSlot struct {
	name  string
	vm    *vmListItem
	lease *lease
}

// leaves reports a member that is about to be gone.
func (s poolSlot) leaves() bool {
	return s.vm != nil && s.vm.Metadata.Deleted != "" || s.lease != nil && s.lease.Metadata.Annotations[annoLeaving] != ""
}

// reserved reports a member that a pool update or a scale holds.
func (s poolSlot) reserved() bool {
	return s.lease != nil && s.lease.Spec.HolderIdentity == PoolUpdateHolder
}

// listSlots reads the Leases first. The other way round, a member that another
// shrink deletes between the two reads would still have its VM and have lost its
// mark, and would count as one that stays.
func listSlots(namespace, pool string) ([]poolSlot, []vmListItem, error) {
	leases, err := poolLeases(namespace, pool)
	if err != nil {
		return nil, nil, err
	}
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return nil, nil, err
	}
	byName := map[string]*poolSlot{}
	at := func(name string) *poolSlot {
		if byName[name] == nil {
			byName[name] = &poolSlot{name: name}
		}
		return byName[name]
	}
	for i := range items {
		at(items[i].Metadata.Name).vm = &items[i]
	}
	for i, l := range leases {
		if name := either(l.Metadata.Labels[labelVDIMember], l.Metadata.Labels[labelReserved]); name != "" {
			at(name).lease = &leases[i]
		}
	}
	slots := make([]poolSlot, 0, len(byName))
	for _, s := range byName {
		slots = append(slots, *s)
	}
	// The highest number first, so that a shrink takes the newest.
	sort.Slice(slots, func(i, j int) bool {
		a, b := ctMemberIndex(pool, slots[i].name), ctMemberIndex(pool, slots[j].name)
		if a != b {
			return a > b
		}
		return slots[i].name > slots[j].name
	})
	return slots, items, nil
}

// countSlots counts the members that stay, except for one.
func countSlots(slots []poolSlot, except string) (n int) {
	for _, s := range slots {
		if s.name != except && !s.leaves() {
			n++
		}
	}
	return n
}

// countVMs is countSlots without the members that have no VM now: a clone that is
// still to come may fail.
func countVMs(slots []poolSlot, except string) int {
	there := slices.DeleteFunc(slices.Clone(slots), func(s poolSlot) bool { return s.vm == nil })
	return countSlots(there, except)
}

// ScalePool gives a VM pool another size. It does what it can: when a shrink
// finds too few desktops that it may delete, or a step fails, the result says
// what happened and the error says why. It can run again.
func ScalePool(namespace, pool string, opts ScaleOpts) (PoolScale, error) {
	if opts.Size < 1 {
		return PoolScale{}, errors.New("--size must be >= 1")
	}
	config, err := SettingsOf(namespace, pool)
	if err != nil {
		return PoolScale{}, err
	}
	slots, items, err := listSlots(namespace, pool)
	if err != nil {
		return PoolScale{}, err
	}
	if !config.Found && len(items) == 0 {
		return PoolScale{}, fmt.Errorf("%w: %q in ns/%s", ErrPoolNotFound, pool, namespace)
	}
	source, err := sourceOf(items, config.Settings.Source)
	if err != nil {
		return PoolScale{}, fmt.Errorf("pool %q: %w", pool, err)
	}
	if rule := config.Settings.Scale; rule != nil {
		return PoolScale{}, fmt.Errorf("pool %q: %w: %s desktops", pool, ErrPoolScales, rule)
	}
	sc := scaler{namespace: namespace, pool: pool, opts: opts, source: source, recorded: config.Settings.Source.From, hasSettings: config.Found,
		rules: rulesFor(config, items)}
	switch have := countSlots(slots, ""); {
	case have < opts.Size:
		err = sc.grow(slots, opts.Size-have)
	case have > opts.Size:
		err = sc.shrink(slots, have-opts.Size)
	}
	if after, _, listErr := listSlots(namespace, pool); listErr != nil {
		err = errors.Join(err, listErr)
	} else {
		sc.done.Size = countSlots(after, "")
		missing := 0
		for _, s := range after {
			if s.reserved() {
				sc.done.Unfinished = append(sc.done.Unfinished, s.name)
				if s.vm == nil && !s.leaves() {
					missing++
				}
			}
		}
		switch {
		case err != nil:
		case sc.done.Size != opts.Size:
			err = fmt.Errorf("pool %q has %d desktops, not %d", pool, sc.done.Size, opts.Size)
		case missing > 0:
			err = fmt.Errorf("%d of the %d desktops of pool %q are not finished", missing, sc.done.Size, pool)
		}
	}
	if len(sc.done.Added)+len(sc.done.Deleted) > 0 || err != nil {
		reportPool(namespace, pool, "scale", err)
	}
	return sc.done, err
}

type scaler struct {
	namespace, pool string
	opts            ScaleOpts
	source          PoolSource
	recorded        string // the template in the settings
	rule            *ScaleRule
	slots           []poolSlot // only from readScaling
	hasSettings     bool
	rules           string // annoRules
	done            PoolScale
}

// spec is what the members are. A reservation must have the golden VM only in
// an ephemeral pool: a release takes a member with that mark for an ephemeral
// one.
func (sc *scaler) spec() memberSpec {
	s := memberSpec{pool: sc.pool, rules: sc.rules, home: sc.source.homeMark(), ephemeral: sc.source.Mode == PoolModeEphemeral}
	if s.ephemeral {
		s.golden = sc.source.From
	}
	if sc.source.Accounts {
		s.accounts = accountsOn
	}
	if sc.hasSettings {
		s.settings = settingsOn
	}
	return s
}

func (sc *scaler) grow(slots []poolSlot, add int) error {
	from := sc.source.From
	if sc.opts.From != "" && sc.opts.From != from {
		if sc.source.Mode == PoolModeEphemeral {
			return fmt.Errorf("the desktops of pool %q are made from %q: to change that, run: corral vdi pool update %s --from %s", sc.pool, from, sc.pool, sc.opts.From)
		}
		from = sc.opts.From
	}
	if from == "" {
		return fmt.Errorf("pool %q: %w", sc.pool, ErrNoTemplate)
	}
	names, err := VMNames(sc.namespace)
	if err != nil {
		return err
	}
	if !names[from] {
		return fmt.Errorf("template VM %q not found in ns/%s", from, sc.namespace)
	}
	if err := sc.checkDevices(slots, from, add); err != nil {
		return err
	}
	if from != sc.recorded && sc.opts.From != "" {
		if _, err := ChangeSettings(sc.namespace, sc.pool, func(s *PoolSettings) error { s.Source.From = from; return nil }); err != nil {
			return err
		}
		sc.hasSettings = true
	}
	for _, s := range slots {
		names[s.name] = true
	}
	for i := 1; add > 0; i++ {
		name := memberName(sc.pool, i)
		if names[name] {
			continue
		}
		added, enough, err := sc.addMember(name, from)
		if err != nil {
			return err
		}
		if enough {
			return nil
		}
		if added {
			sc.done.Added = append(sc.done.Added, name)
			add--
		}
	}
	return nil
}

// checkDevices refuses to grow past the devices, such as graphics cards, that
// are free. A member that is off has none now, and needs its own to start.
func (sc *scaler) checkDevices(slots []poolSlot, from string, add int) error {
	reqs, err := vmDeviceRequests(sc.namespace, from)
	if err != nil || len(reqs) == 0 {
		return err
	}
	out, err := run("kubectl", "get", "vmi", "-n", sc.namespace, "-o", "json")
	if err != nil {
		return fmt.Errorf("list the desktops that run: %w", err)
	}
	var res struct {
		Items []vmiResourceItem `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return fmt.Errorf("decode the desktops that run: %w", err)
	}
	runs := map[string]bool{}
	for _, vmi := range res.Items {
		// One that waits for a node has no device yet.
		placed := either(vmi.Status.NodeName, vmi.Spec.NodeName) != ""
		runs[vmi.Metadata.Name] = placed && vmi.Status.Phase != "Failed" && vmi.Status.Phase != "Succeeded"
	}
	off := 0
	for _, s := range slots {
		if !s.leaves() && !runs[s.name] {
			off++
		}
	}
	if reports, err := checkDeviceCapacity(reqs, add+off); err != nil {
		if reports != nil {
			err = &deviceLimit{err}
		}
		return fmt.Errorf("pool %q cannot get %d more desktops (%d that are off need devices too): %w", sc.pool, add, off, err)
	}
	return nil
}

// addMember makes one member. enough says that another scale made the last one
// that was missing. Neither means that the name is taken.
func (sc *scaler) addMember(name, from string) (added, enough bool, err error) {
	spec := sc.spec()
	created, _, err := createLease(reservationRef(sc.namespace, name, spec), PoolUpdateHolder, claimDuration, time.Now().UTC())
	if err != nil || !created {
		return false, false, err
	}
	l, err := readLease(sc.namespace, leaseName(name))
	if err != nil {
		return false, false, sc.stuck(name, err)
	}
	giveBack := func() error {
		if err := deleteLease(sc.namespace, leaseName(name), l.Metadata.ResourceVersion); err != nil {
			return sc.stuck(name, err)
		}
		return nil
	}
	slots, _, err := listSlots(sc.namespace, sc.pool)
	if err != nil {
		return false, false, errors.Join(err, giveBack())
	}
	if countSlots(slots, name) >= sc.opts.Size {
		return false, true, giveBack()
	}
	if err := sc.ruleStands(); err != nil {
		return false, false, errors.Join(err, giveBack())
	}
	if _, found, err := getVM(sc.namespace, name); err != nil || found {
		return false, false, errors.Join(err, giveBack())
	}
	if err := kubevirt.NewClient(sc.namespace).Clone(from, name); err != nil {
		return false, false, sc.stuck(name, err)
	}
	if err := waitForVM(sc.namespace, name, poolCloneTimeout); err != nil {
		return false, false, sc.stuck(name, err)
	}
	spec.golden = from
	if err := stampMember(sc.namespace, name, spec, true); err != nil {
		return false, false, sc.stuck(name, err)
	}
	// This fails when `pool update` wrote a new template on the reservation in
	// the meantime. The release then makes the member again from that.
	return true, false, giveBack()
}

// stuck says how to go on with a member that a failed step left reserved.
func (sc *scaler) stuck(name string, err error) error {
	return fmt.Errorf("%s: %w (nobody can claim it now; repair that with: corral vdi unassign %s, then scale again)", name, err, name)
}

// shrink deletes as many free members as there are too many.
func (sc *scaler) shrink(slots []poolSlot, remove int) error {
	var candidates, used []poolSlot
	for _, s := range slots {
		switch {
		case (s.leaves() || s.reserved()) && (!s.expired() || s.vm == nil):
			// On its way out already, or on the list of unfinished ones.
		case s.vm == nil || assignedIdentity(*s.vm) != "" || s.lease != nil && !s.reserved():
			sc.done.InUse = append(sc.done.InUse, s.name)
		case sc.mayHaveFiles(*s.vm):
			used = append(used, s)
		default:
			candidates = append(candidates, s)
		}
	}
	if sc.opts.DeleteUsed {
		candidates = append(candidates, used...)
	} else {
		for _, s := range used {
			sc.done.Used = append(sc.done.Used, s.name)
		}
	}
	var errs []error
	for _, s := range candidates {
		if remove == 0 {
			break
		}
		deleted, enough, err := sc.deleteMember(s.name)
		if err != nil {
			errs = append(errs, err)
		}
		if enough {
			break
		}
		if deleted && !s.leaves() { // one that left before was not counted
			remove--
		}
	}
	return errors.Join(errs...)
}

// expired reports a reservation whose program is gone.
func (s poolSlot) expired() bool {
	return s.reserved() && leaseExpired(*s.lease, time.Now().UTC())
}

// mayHaveFiles reports a member that keeps its disk between people, unless it is
// sure that nobody ever had it.
func (sc *scaler) mayHaveFiles(v vmListItem) bool {
	ephemeral := v.Metadata.Labels[labelMode] == PoolModeEphemeral
	return !ephemeral && v.Metadata.Annotations[annoClaimedAt] != neverClaimed
}

// deleteMember deletes a free member. enough says that the pool may not get
// smaller. Neither means that this member stays.
func (sc *scaler) deleteMember(name string) (deleted, enough bool, err error) {
	spec := sc.spec()
	spec.leaving = "true"
	l, ok, err := reserveMember(sc.namespace, name, spec)
	if err != nil {
		return false, false, err
	}
	if !ok {
		sc.done.InUse = append(sc.done.InUse, name)
		return false, false, nil
	}
	giveBack := func() error {
		if err := deleteLease(sc.namespace, leaseName(name), l.Metadata.ResourceVersion); err != nil {
			return sc.stuck(name, err)
		}
		return nil
	}
	// Somebody may have had it since the list was made. From here on, nobody
	// can get it.
	slots, _, err := listSlots(sc.namespace, sc.pool)
	if err != nil {
		return false, false, errors.Join(err, giveBack())
	}
	if countVMs(slots, name) < sc.opts.Size {
		return false, true, giveBack()
	}
	if err := sc.ruleStands(); err != nil {
		return false, false, errors.Join(err, giveBack())
	}
	var now poolSlot
	for _, s := range slots {
		if s.name == name {
			now = s
		}
	}
	switch {
	case now.lease == nil || now.lease.Metadata.ResourceVersion != l.Metadata.ResourceVersion:
		return false, false, fmt.Errorf("somebody ended the reservation of %s: it stays", name)
	case now.vm == nil: // somebody else deleted it
		return true, false, giveBack()
	case assignedIdentity(*now.vm) != "":
		sc.done.InUse = append(sc.done.InUse, name)
		return false, false, giveBack()
	case sc.mayHaveFiles(*now.vm) && !sc.opts.DeleteUsed:
		sc.done.Used = append(sc.done.Used, name)
		return false, false, giveBack()
	}
	if err := removeVM(sc.namespace, name, true, poolCloneTimeout); err != nil {
		return false, false, sc.stuck(name, fmt.Errorf("delete: %w", err))
	}
	sc.done.Deleted = append(sc.done.Deleted, name)
	return true, false, giveBack()
}

// Left says in words why a shrink stopped before the size that it was asked for.
func (p PoolScale) Left() string {
	var why []string
	if len(p.InUse) > 0 {
		why = append(why, "in use: "+strings.Join(p.InUse, ", "))
	}
	if len(p.Used) > 0 {
		why = append(why, "somebody had them, or may have: "+strings.Join(p.Used, ", "))
	}
	if len(p.Unfinished) > 0 {
		why = append(why, "reserved by an update or a scale: "+strings.Join(p.Unfinished, ", "))
	}
	return strings.Join(why, "; ")
}
