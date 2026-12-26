package vdi

import (
	"errors"
	"fmt"
	"time"
)

// A pool that grows and shrinks by itself (#955, RFC-0007). The rule is in the
// settings of the pool, the broker keeps it (autoscale.go), and autoscale_kube.go
// does the work on the cluster.

const (
	// shrinkAfter is how long a pool must have too many desktops, without a
	// break, before one is deleted.
	shrinkAfter = 10 * time.Minute
	// A clone that failed is tried again after scaleRetryMin, then after twice
	// as long each time, up to scaleRetryMax.
	scaleRetryMin = 30 * time.Second
	scaleRetryMax = 30 * time.Minute
)

// ErrPoolScales refuses to give a size to a pool that scales by itself.
var ErrPoolScales = errors.New("the pool grows and shrinks by itself")

var (
	// errNotScaling is for a pool that lost its rule, or never had one.
	errNotScaling = errors.New("the pool has a fixed size")
	errNoMax      = errors.New("a pool that grows by itself needs a maximum: --max")
)

// ScaleRule is the size of a pool that grows and shrinks by itself: as many
// desktops as people have, and Ready more, but at least Min and at most Max.
type ScaleRule struct {
	Min   int `json:"min"`
	Max   int `json:"max"`
	Ready int `json:"ready"`
	// Busy has a higher minimum for some hours: see busyhours.go. In a rule of now,
	// it is empty outside of them.
	Busy BusyHours `json:"busy,omitzero"`
}

// Wanted is the number of desktops for this many that people have or wait for.
func (r ScaleRule) Wanted(claimed int) int { return min(r.Max, max(r.Min, claimed+r.Ready)) }

func (r ScaleRule) String() string {
	s := fmt.Sprintf("%d to %d, with %d ready", r.Min, r.Max, r.Ready)
	if r.Busy != (BusyHours{}) {
		s += "; " + r.Busy.String()
	}
	return s
}

// Validate checks what a person can write wrong. A pool keeps one desktop,
// because its desktops say what the pool is.
func (r ScaleRule) Validate() error {
	switch {
	case r.Max < 1:
		return errNoMax
	case r.Min < 1 || r.Min > r.Max:
		return fmt.Errorf("the minimum is %d: want 1 to the maximum, %d", r.Min, r.Max)
	case r.Ready < 0 || r.Ready > r.Max:
		return fmt.Errorf("%d desktops ready: want 0 to the maximum, %d", r.Ready, r.Max)
	case r.Busy == (BusyHours{}):
		return nil
	case r.Busy.When == "":
		return fmt.Errorf("a minimum for busy hours needs the hours, with --busy: %w", errBusyHours)
	case r.Busy.Min <= r.Min || r.Busy.Min > r.Max:
		return fmt.Errorf("the minimum for busy hours is %d: want more than the other minimum, %d, and at most %d (--busy-min)", r.Busy.Min, r.Min, r.Max)
	}
	_, err := parseBusyHours(r.Busy.When)
	return err
}

// retryAfter is how long to wait after this many failures in a row.
func retryAfter(failures int) time.Duration {
	wait := scaleRetryMin
	for range failures - 1 {
		if wait *= 2; wait >= scaleRetryMax {
			return scaleRetryMax
		}
	}
	return wait
}

// ScaleReport is what the broker says in the status of a pool that scales. A
// broker that starts goes on with the number of failures. The times are for
// people: a program that reads them does not trust the clock that wrote them.
type ScaleReport struct {
	// Failures counts the desktops that could not be made since the last one
	// that could.
	Failures int        `json:"failures"`
	FailedAt *time.Time `json:"failedAt,omitempty"`
	NextTry  *time.Time `json:"nextTry,omitempty"`
	// Reason says why the pool does not have the size that it should have.
	Reason string `json:"reason,omitempty"`
}

func (r ScaleReport) equal(o ScaleReport) bool {
	same := func(a, b *time.Time) bool { return a == b || a != nil && b != nil && a.Equal(*b) }
	return r.Failures == o.Failures && r.Reason == o.Reason && same(r.FailedAt, o.FailedAt) && same(r.NextTry, o.NextTry)
}

// ScaleChange is what an admin wants to change of the rule. Nil: leave it.
type ScaleChange struct {
	Min, Max, Ready, BusyMin *int
	// Busy is the When of the busy hours. Empty ends them.
	Busy *string
	// From is the VM to clone, for a persistent pool that does not know it.
	From string
}

// SetScaling lets a pool grow and shrink by itself, or changes its rule. A pool
// that had a fixed size needs a maximum. The others are then 1 if nobody says
// them.
func SetScaling(namespace, pool string, change ScaleChange) (ScaleRule, error) {
	if change.From != "" {
		if err := templateExists(namespace, change.From); err != nil {
			return ScaleRule{}, err
		}
	}
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return ScaleRule{}, err
	}
	config, err := ChangeSettings(namespace, pool, func(s *PoolSettings) error {
		rule := ScaleRule{Min: 1, Ready: 1}
		if s.Scale != nil {
			rule = *s.Scale
		}
		for _, c := range []struct{ to, want *int }{{&rule.Min, change.Min}, {&rule.Max, change.Max}, {&rule.Ready, change.Ready}, {&rule.Busy.Min, change.BusyMin}} {
			if c.want != nil {
				*c.to = *c.want
			}
		}
		if change.Busy != nil {
			rule.Busy.When = *change.Busy
			if rule.Busy.When == "" {
				rule.Busy = BusyHours{}
			}
		}
		source, err := sourceOf(items, s.Source)
		if err != nil {
			return err
		}
		if change.From != "" && change.From != source.From {
			if source.Mode == PoolModeEphemeral {
				return fmt.Errorf("its desktops are made from %q: to change that, run: corral vdi pool update %s --from %s", source.From, pool, change.From)
			}
			source.From, s.Source.From = change.From, change.From
		}
		if source.From == "" {
			return ErrNoTemplate
		}
		s.Scale = &rule
		return rule.Validate()
	})
	if err != nil {
		return ScaleRule{}, fmt.Errorf("pool %q: %w", pool, err)
	}
	return *config.Settings.Scale, nil
}

// FixSize ends the scaling of a pool. It keeps the desktops that it has.
func FixSize(namespace, pool string) error {
	config, err := SettingsOf(namespace, pool)
	if err != nil {
		return err
	}
	if config.Settings.Scale == nil {
		items, err := listPoolVMs(namespace, pool)
		if err == nil && !config.Found && len(items) == 0 {
			err = fmt.Errorf("%w: %q in ns/%s", ErrPoolNotFound, pool, namespace)
		}
		return err
	}
	_, err = ChangeSettings(namespace, pool, func(s *PoolSettings) error { s.Scale = nil; return nil })
	return err
}

// stopScaling is for a pool that is about to go: the broker would make its
// desktops again. It does not touch settings that nobody can read, because the
// broker does nothing with those.
func stopScaling(namespace, pool string) error {
	config, err := SettingsOf(namespace, pool)
	if err != nil || config.Settings.Scale == nil {
		return nil
	}
	return FixSize(namespace, pool)
}

// TrimPool deletes the free desktops that a pool which scales has too many, now
// and also those that somebody had, with the files on them. The broker never
// deletes those.
func TrimPool(namespace, pool string) (PoolScale, error) {
	sc, view, err := readScaling(namespace, pool)
	if errors.Is(err, errNotScaling) {
		return PoolScale{}, fmt.Errorf("pool %q: %w: say how many desktops it should have, with --size", pool, err)
	}
	if err != nil {
		return PoolScale{}, err
	}
	sc.opts = ScaleOpts{Size: sc.rule.Wanted(view.count(MemberClaimed)), DeleteUsed: true}
	if have := countSlots(sc.slots, ""); have > sc.opts.Size {
		err = sc.shrink(sc.slots, have-sc.opts.Size)
	}
	after, _, listErr := listSlots(namespace, pool)
	sc.done.Size = countSlots(after, "")
	for _, s := range after { // what a broker reserved is its own business
		if s.reserved() && s.lease.Metadata.Annotations[annoScaler] == "" {
			sc.done.Unfinished = append(sc.done.Unfinished, s.name)
		}
	}
	err = errors.Join(err, listErr)
	if n := len(sc.done.Unfinished); err == nil && n > 0 {
		err = fmt.Errorf("%d desktops of pool %q are not finished: if nothing works on one, run: corral vdi unassign NAME", n, pool)
	}
	if len(sc.done.Deleted) > 0 || err != nil {
		reportPool(namespace, pool, "scale", err)
	}
	return sc.done, err
}

// ruleStands reports whether the pool still has a rule, or still has none. An
// admin can change that while a scale runs, and then the size that it goes to is
// not right any more.
func (sc *scaler) ruleStands() error {
	config, err := SettingsOf(sc.namespace, sc.pool)
	switch {
	case err != nil:
		return err
	case sc.rule == nil && config.Settings.Scale != nil:
		return fmt.Errorf("pool %q: %w since this scale began", sc.pool, ErrPoolScales)
	case sc.rule != nil && config.Settings.Scale == nil:
		return fmt.Errorf("pool %q: %w since this scale began", sc.pool, errNotScaling)
	}
	return nil
}
