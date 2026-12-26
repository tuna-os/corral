package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

// The size of a pool on the cluster, for the broker (autoscale.go). It works as
// `pool scale` does (poolscale.go), with the same reservation, and with two
// things more. The reservation says which broker made it, and that broker renews
// it as long as it works: so another one can finish what a dead one began. And
// nobody is there to repair a member, so a clone that failed is taken away.

const (
	// annoScaler is the broker that makes or deletes the member of a reservation.
	annoScaler = "corral.dev/vdi-scaler"
	// annoCloning is on the reservation from before the clone was asked for. A
	// VM with that name is then the clone, and nobody can have had it.
	annoCloning = "corral.dev/vdi-cloning"
)

func (kubeBrokerCluster) ScalingPools(namespace string) ([]PoolRef, error) {
	configs, err := ListPoolSettings(namespace)
	var refs []PoolRef
	for _, c := range configs {
		if c.Settings.Scale != nil {
			refs = append(refs, PoolRef{Kind: PoolKindVM, Namespace: namespace, Name: c.Name})
		}
	}
	return refs, err
}

func (kubeBrokerCluster) PoolView(pool PoolRef) (PoolView, error) {
	_, v, err := readScaling(pool.Namespace, pool.Name)
	return v, err
}

func (kubeBrokerCluster) ReportScaling(pool PoolRef, r ScaleReport) error {
	var err error
	for range 3 { // an admin may change the settings in this moment
		m, found, readErr := readPoolConfigMap(runner, pool.Namespace, pool.Name)
		if readErr != nil || !found {
			return readErr
		}
		data, mergeErr := mergeFields(m.Data["status"], struct {
			Scaling ScaleReport `json:"scaling"`
		}{r})
		if mergeErr != nil {
			return mergeErr
		}
		c := PoolConfig{Name: pool.Name, Namespace: pool.Namespace, Found: true, version: m.Metadata.ResourceVersion}
		if err = writePoolConfig(c, "status", data); err == nil {
			return nil
		}
	}
	return err
}

// readScaling reads a pool that scales. It fails with errNotScaling for one that
// has no rule.
func readScaling(namespace, pool string) (*scaler, PoolView, error) {
	config, err := SettingsOf(namespace, pool)
	if err != nil {
		return nil, PoolView{}, err
	}
	if config.Settings.Scale == nil {
		return nil, PoolView{}, errNotScaling
	}
	slots, items, err := listSlots(namespace, pool)
	if err != nil {
		return nil, PoolView{}, err
	}
	// The reservation of an update program does not have to name the pool.
	reserved, err := reservedMembers(namespace)
	if err != nil {
		return nil, PoolView{}, fmt.Errorf("list reserved members: %w", err)
	}
	source, err := sourceOf(items, config.Settings.Source)
	if err != nil {
		return nil, PoolView{}, err
	}
	rule, err := config.Settings.Scale.at(time.Now())
	if err != nil {
		return nil, PoolView{}, err
	}
	sc := &scaler{namespace: namespace, pool: pool, source: source, rule: &rule, slots: slots, hasSettings: true, rules: rulesFor(config, items)}
	v := PoolView{Rule: rule, Mode: source.Mode}
	if config.Status != nil && config.Status.Scaling != nil {
		v.Report = *config.Status.Scaling
	}
	for _, s := range slots {
		v.Members = append(v.Members, sc.viewMember(s, reserved[s.name]))
	}
	return sc, v, nil
}

func (sc *scaler) viewMember(s poolSlot, reserved bool) ViewMember {
	m := ViewMember{Name: s.name}
	marks := map[string]string{}
	isReservation := false
	if s.lease != nil {
		marks = s.lease.Metadata.Annotations
		isReservation = s.lease.Metadata.Labels[labelReserved] != ""
	}
	if s.reserved() && marks[annoScaler] != "" {
		m.By, m.Version = marks[annoScaler], s.lease.Metadata.ResourceVersion
	}
	switch {
	case s.lease != nil && !isReservation, s.vm != nil && assignedIdentity(*s.vm) != "":
		m.Use = MemberClaimed
	case marks[annoLeaving] != "", s.lease == nil && s.leaves():
		m.Use = MemberLeaving
	case m.By != "":
		m.Use = MemberMaking
	case s.lease != nil || reserved:
		m.Use = MemberHeld
	default:
		m.Use, m.Spare = MemberFree, !sc.mayHaveFiles(*s.vm)
	}
	return m
}

// others are the counts of a view without one member, for a job that has
// reserved that one.
func (v PoolView) others(name string) (total, claimed, have int) {
	for _, m := range v.Members {
		if m.Name == name {
			continue
		}
		total++
		switch m.Use {
		case MemberClaimed:
			claimed++
			have++
		case MemberFree, MemberMaking:
			have++
		}
	}
	return total, claimed, have
}

// hold is the reservation of a member that a broker makes or deletes.
type hold struct {
	namespace, name string
	job             ScaleJob
	l               lease
	golden          string    // what the pool is made from, on an ephemeral one
	renewed         time.Time // by the clock of this process
}

// takeHold reserves a member, or takes up the reservation that a broker left. It
// fails with errNameTaken when somebody else was first. After another error the
// reservation can be there. It has the mark of this broker then, and a later pass
// goes on with it.
func takeHold(namespace, name string, spec memberSpec, j ScaleJob) (*hold, error) {
	h := &hold{namespace: namespace, name: name, job: j, golden: spec.golden, renewed: time.Now()}
	if j.TakeUp == "" {
		ref := reservationRef(namespace, name, spec)
		ref.Annotations[annoScaler] = j.By
		created, _, err := createLease(ref, PoolUpdateHolder, claimDuration, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		if !created {
			return nil, errNameTaken
		}
		return h, h.read()
	}
	l, found, err := findLease(namespace, leaseName(name))
	if err != nil {
		return nil, err
	}
	if !found || l.Metadata.ResourceVersion != j.TakeUp || l.Metadata.Annotations[annoScaler] == "" {
		return nil, errNameTaken
	}
	h.l, h.golden = l, l.Metadata.Annotations[annoGolden]
	h.write(annoScaler, j.By)
	if err := h.read(); errors.Is(err, errLostHold) {
		return nil, errNameTaken
	} else if err != nil {
		return nil, err
	}
	return h, nil
}

// read reads the reservation again. It fails when it is not this one any more.
func (h *hold) read() error {
	l, found, err := findLease(h.namespace, leaseName(h.name))
	switch {
	case err != nil:
		return err
	case !found, l.Spec.HolderIdentity != PoolUpdateHolder, l.Metadata.Annotations[annoScaler] != h.job.By:
		return errLostHold
	}
	h.l = l
	if l.Metadata.Annotations[annoGolden] != h.golden {
		return errNewImage // `pool update` wrote it
	}
	return nil
}

// write writes a mark on the version of the reservation that was read, and renews
// it. The answer can get lost, so only a read says whether it worked.
func (h *hold) write(key, value string) (renewTime string) {
	l := h.l
	l.Metadata.Annotations = maps.Clone(h.l.Metadata.Annotations)
	l.Metadata.Annotations[key] = value
	l.Spec.RenewTime = leaseTime(time.Now())
	updateLease(h.namespace, l)
	return l.Spec.RenewTime
}

// mark is write and read, until the mark is there.
func (h *hold) mark(key, value string) error {
	for range 3 { // `pool update` writes to it too
		renewed := h.write(key, value)
		if err := h.read(); err != nil {
			return err
		}
		if h.l.Metadata.Annotations[key] == value && h.l.Spec.RenewTime == renewed {
			h.renewed = time.Now()
			return nil
		}
	}
	return errors.New("the reservation keeps changing")
}

// keep renews the reservation, so that everybody sees that this broker is at
// work. It fails when the broker should stop that.
func (h *hold) keep() error {
	if h.job.Stopping != nil && h.job.Stopping() {
		return errJobsStopped
	}
	if time.Since(h.renewed) < holdBeat {
		return nil
	}
	err := h.mark(annoScaler, h.job.By)
	switch {
	case errors.Is(err, errLostHold), errors.Is(err, errNewImage):
		return err
	case err != nil && time.Since(h.renewed) > brokerGone/2:
		return fmt.Errorf("%w: it could not be renewed: %w", errLostHold, err)
	}
	return nil // the API server may answer the next time
}

// giveBack ends the reservation. Unless always is set, it does not when the pool
// got another template: then the member must not go into the pool.
func (h *hold) giveBack(always bool) error {
	for range 3 {
		if err := deleteLease(h.namespace, leaseName(h.name), h.l.Metadata.ResourceVersion); err == nil {
			return nil
		}
		switch err := h.read(); {
		case errors.Is(err, errLostHold):
			return nil // it is gone: the answer got lost, or somebody ended it
		case err != nil && (!always || !errors.Is(err, errNewImage)):
			return err
		}
	}
	return fmt.Errorf("the reservation of %s keeps changing", h.name)
}

// GrowPool makes one member. The reservation comes first, then the count: so two
// brokers that make the last one see each other. The number of the member is at
// most the maximum, so there cannot be more members than that even if a count
// misses one.
func (kubeBrokerCluster) GrowPool(pool PoolRef, name string, j ScaleJob) error {
	sc, _, err := readScaling(pool.Namespace, pool.Name)
	if err != nil {
		return err
	}
	h, err := takeHold(pool.Namespace, name, sc.spec(), j)
	if err != nil {
		return err
	}
	if err = growHeld(pool, name, h); err == nil {
		err = h.giveBack(false)
		if err == nil || !errors.Is(err, errNewImage) {
			return err // after an error the member is good, and the next pass goes on
		}
	}
	if errors.Is(err, errJobsStopped) || errors.Is(err, errLostHold) {
		return err // the next broker goes on, or it is not ours
	}
	// Nobody could get it so far, so it can go.
	if h.l.Metadata.Annotations[annoCloning] != "" {
		if goneErr := removeVM(pool.Namespace, name, true, cloneWaitTimeout); goneErr != nil {
			return fmt.Errorf("%w (and taking it away failed: %w)", err, goneErr)
		}
	}
	if backErr := h.giveBack(true); backErr != nil {
		return fmt.Errorf("%w (and its reservation stays: %w)", err, backErr)
	}
	return err
}

// growHeld makes the member of a reservation, or goes on with it.
func growHeld(pool PoolRef, name string, h *hold) error {
	sc, v, err := readScaling(pool.Namespace, pool.Name)
	if err != nil {
		return err
	}
	begun := h.l.Metadata.Annotations[annoCloning] != ""
	total, claimed, have := v.others(name)
	if number := ctMemberIndex(pool.Name, name); number < 1 || number > sc.rule.Max || total >= sc.rule.Max {
		return errNotNeeded
	}
	if !begun && have >= sc.rule.Wanted(claimed+h.job.Waiting) {
		return errNotNeeded
	}
	spec := sc.spec()
	if spec.golden != h.golden {
		return errNewImage
	}
	from := sc.source.From
	if from == "" {
		return ErrNoTemplate
	}
	_, there, err := getVM(pool.Namespace, name)
	switch {
	case err != nil:
		return err
	case there && !begun:
		return errNameTaken
	case !there:
		if err := startClone(sc, from, name, begun, h); err != nil {
			return err
		}
	}
	if err := waitForVMWhile(pool.Namespace, name, poolCloneTimeout, h.keep); err != nil {
		return err
	}
	if err := switchOff(pool.Namespace, name); err != nil {
		return err
	}
	h.renewed = time.Time{} // somebody else may have the name since: look now
	if err := h.keep(); err != nil {
		return err
	}
	spec.golden = from
	if err := stampMember(pool.Namespace, name, spec, true); err != nil {
		return err
	}
	// `pool delete` ends the scaling and then lists the members. So either it
	// sees this one, or this sees that the pool does not scale any more.
	return sc.ruleStands()
}

// startClone asks for the clone, unless one is on its way.
func startClone(sc *scaler, from, name string, begun bool, h *hold) error {
	if begun {
		out, err := run("kubectl", "get", "vmclone", "-n", sc.namespace, "-l", kubevirt.VMLabel+"="+name, "-o", "name")
		if err != nil {
			return err
		}
		if len(strings.TrimSpace(string(out))) > 0 {
			return nil
		}
	}
	if err := templateExists(sc.namespace, from); err != nil {
		return err
	}
	// The slots have this member already, as one that is off.
	if err := sc.checkDevices(sc.slots, from, 0); err != nil {
		return err
	}
	if err := h.mark(annoCloning, "true"); err != nil {
		return err
	}
	return kubevirt.NewClient(sc.namespace).Clone(from, name)
}

func templateExists(namespace, name string) error {
	_, found, err := getVM(namespace, name)
	if err == nil && !found {
		err = fmt.Errorf("template VM %q not found in ns/%s", name, namespace)
	}
	return err
}

// switchOff makes sure that a new member is off: a clone of a VM that runs can
// start by itself.
func switchOff(namespace, name string) error {
	out, err := run("kubectl", "get", "vm", name, "-n", namespace, "-o", "json")
	if err != nil {
		return err
	}
	var vm struct {
		Spec struct {
			Running  bool   `json:"running"`
			Strategy string `json:"runStrategy"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &vm); err != nil {
		return fmt.Errorf("decode VM %s: %w", name, err)
	}
	if !vm.Spec.Running && slices.Contains([]string{"", "Halted", "Manual"}, vm.Spec.Strategy) {
		return nil
	}
	if err := kubevirt.NewClient(namespace).StopVM(name); err != nil && !isNotRunning(err) {
		return fmt.Errorf("switch %s off: %w", name, err)
	}
	return nil
}

// ShrinkPool deletes one member that is free and that nobody had. It reserves it
// first, and looks again then: nobody can get it from there on.
func (kubeBrokerCluster) ShrinkPool(pool PoolRef, name string, j ScaleJob) error {
	sc, _, err := readScaling(pool.Namespace, pool.Name)
	if err != nil {
		return err
	}
	spec := sc.spec()
	spec.leaving = "true"
	h, err := takeHold(pool.Namespace, name, spec, j)
	if err != nil {
		return err
	}
	if err = mayGo(pool, name, h); err == nil {
		if err = removeVM(pool.Namespace, name, true, cloneWaitTimeout); err != nil {
			return err // the reservation stays, and a later pass goes on
		}
	}
	return errors.Join(err, h.giveBack(true))
}

// mayGo looks at a member again that is reserved for its end.
func mayGo(pool PoolRef, name string, h *hold) error {
	sc, v, err := readScaling(pool.Namespace, pool.Name)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(sc.slots, func(s poolSlot) bool { return s.name == name && s.vm != nil })
	if at < 0 {
		// The VM is gone. If its broker is too, its disks can still be there.
		_, foreign, err := getVM(pool.Namespace, name)
		if err == nil && (foreign || h.job.TakeUp == "") {
			err = errNotNeeded
		}
		return err
	}
	vm := *sc.slots[at].vm
	if vm.Metadata.Deleted != "" {
		return nil
	}
	// One that is being made may fail, so it does not count here.
	_, claimed, have := v.others(name)
	if assignedIdentity(vm) != "" || sc.mayHaveFiles(vm) || have-v.count(MemberMaking) < sc.rule.Wanted(claimed+h.job.Waiting) {
		return errNotNeeded
	}
	return nil
}
