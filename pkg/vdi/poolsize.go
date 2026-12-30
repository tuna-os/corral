package vdi

import (
	"errors"
	"fmt"
)

// The size of a pool in the form of the dashboard. It writes the rule of `pool
// scale`, and the broker does the work. A pool with a fixed size is made bigger or
// smaller on the command line: that takes minutes, and nobody waits for a form.

// PoolSize is the form with the size of a VM pool.
type PoolSize struct {
	// Version stands for the values that the admin saw.
	Version string `json:"version"`
	// Fixed ends the rule: the pool keeps the desktops that it has. The others
	// mean nothing then.
	Fixed bool `json:"fixed"`
	Min   int  `json:"min"`
	Max   int  `json:"max"`
	Ready int  `json:"ready"`
	// Busy is the hours in which BusyMin is the minimum. Empty: there are none.
	Busy    string `json:"busy"`
	BusyMin int    `json:"busyMin"`
}

// PoolSizer is a Cluster whose VM pools can follow the demand.
type PoolSizer interface {
	PoolSize(pool PoolRef) (PoolSize, error)
	SizePool(pool PoolRef, e PoolSize) (PoolSize, error)
}

// PoolSizeOf fills the form.
func PoolSizeOf(s PoolSettings) (PoolSize, error) {
	e := PoolSize{Fixed: s.Scale == nil}
	if r := s.Scale; r != nil {
		e.Min, e.Max, e.Ready, e.Busy, e.BusyMin = r.Min, r.Max, r.Ready, r.Busy.When, r.Busy.Min
	}
	version, err := versionOf(e)
	e.Version = version
	return e, err
}

func (e PoolSize) rule() (*ScaleRule, error) {
	if e.Fixed {
		return nil, nil
	}
	r := ScaleRule{Min: e.Min, Max: e.Max, Ready: e.Ready, Busy: BusyHours{When: e.Busy, Min: e.BusyMin}}
	if err := r.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPoolEdit, err)
	}
	return &r, nil
}

// Apply writes the form into s, which must still have what the admin saw, or
// already what the form says.
func (e PoolSize) Apply(s *PoolSettings) error {
	seen, err := PoolSizeOf(*s)
	if err != nil {
		return err
	}
	rule, err := e.rule()
	if err != nil {
		return err
	}
	next := *s
	next.Scale = rule
	want, err := PoolSizeOf(next)
	if err != nil {
		return err
	}
	if seen.Version != e.Version && seen.Version != want.Version {
		return ErrPoolChanged
	}
	*s = next
	return nil
}

func (kubeBrokerCluster) PoolSize(pool PoolRef) (PoolSize, error) {
	s, err := settingsToEdit(pool)
	if err != nil {
		return PoolSize{}, err
	}
	return PoolSizeOf(s)
}

func (kubeBrokerCluster) SizePool(pool PoolRef, e PoolSize) (PoolSize, error) {
	items, err := listPoolVMs(pool.Namespace, pool.Name)
	if err != nil {
		return PoolSize{}, err
	}
	c, err := ChangeSettings(pool.Namespace, pool.Name, func(s *PoolSettings) error {
		if err := e.Apply(s); err != nil || s.Scale == nil {
			return err
		}
		source, err := sourceOf(items, s.Source)
		if err == nil && source.From == "" {
			err = fmt.Errorf("%w: %w", ErrPoolEdit, errors.New("nothing says which VM the desktops are clones of. Name it once: corral vdi pool scale "+pool.Name+" --max N --from VM"))
		}
		return err
	})
	if err != nil {
		return PoolSize{}, err
	}
	return PoolSizeOf(c.Settings)
}

// poolSizer returns who can change the size of this pool, for an admin.
func (b *Broker) poolSizer(a Actor, pool PoolRef) (PoolSizer, error) {
	if err := b.mayEdit(a, pool); err != nil {
		return nil, err
	}
	sizer, ok := b.cluster.(PoolSizer)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrPoolNotFound, pool.ID())
	}
	return sizer, nil
}

// PoolSize returns the size of a VM pool to an admin.
func (b *Broker) PoolSize(a Actor, pool PoolRef) (PoolSize, error) {
	sizer, err := b.poolSizer(a, pool)
	if err != nil {
		return PoolSize{}, err
	}
	return sizer.PoolSize(pool)
}

// SizePool changes how a VM pool gets its size, for an admin.
func (b *Broker) SizePool(a Actor, pool PoolRef, e PoolSize) (PoolSize, error) {
	sizer, err := b.poolSizer(a, pool)
	if err != nil {
		return PoolSize{}, err
	}
	if _, err := e.rule(); err != nil { // before anything asks the cluster
		return PoolSize{}, err
	}
	done, err := sizer.SizePool(pool, e)
	b.audit(AuditEvent{Action: "pool-size", Actor: a.Identity, Target: pool.ID(), Err: err, Restricted: true})
	if err == nil {
		b.scaled.wake()
	}
	return done, err
}
