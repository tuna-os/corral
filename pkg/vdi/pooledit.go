package vdi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// What an admin changes in the form of the dashboard. It writes the same
// settings as `pool set`. The form holds all of them at once, so it says which
// ones it was filled with: two admins must not undo each other without a word.

var (
	// ErrPoolEdit is returned for a form that says something wrong.
	ErrPoolEdit = errors.New("these settings cannot be used")
	// ErrPoolChanged is returned when the settings are not those that the admin saw.
	ErrPoolChanged = errors.New("somebody changed the settings of the pool meanwhile: look at them again")
	// ErrNotAdmin is returned to somebody who may not see or change the settings of pools.
	ErrNotAdmin = errors.New("only an admin may do this")
)

// PoolEdit is the form: the settings of a VM pool that need no work on its size
// or its image.
type PoolEdit struct {
	// Version stands for the values that the admin saw.
	Version     string `json:"version"`
	Description string `json:"description"`
	// Everybody opens the pool to everybody who signs in. Allow is empty then,
	// and only then: an empty list must not open a pool by accident.
	Everybody       bool     `json:"everybody"`
	Allow           []string `json:"allow"`
	RulesOff        []string `json:"rulesOff"`
	Idle            string   `json:"idle"`
	DisconnectGrace string   `json:"disconnectGrace"`
}

// PoolEdited is the form after a change.
type PoolEdited struct {
	PoolEdit
	// Later names the desktops that keep the old rule for the clipboard until
	// they start next.
	Later []string `json:"later,omitempty"`
	// Warning says what is written and not yet on every desktop.
	Warning string `json:"warning,omitempty"`
}

// PoolEditor is a Cluster whose VM pools have settings.
type PoolEditor interface {
	PoolForm(pool PoolRef) (PoolEdit, error)
	EditPool(pool PoolRef, e PoolEdit) (PoolEdited, error)
}

// FormOf fills the form.
func FormOf(s PoolSettings) (PoolEdit, error) {
	e := PoolEdit{
		Description: s.Description, Everybody: len(s.Allow) == 0, Allow: append([]string{}, s.Allow...),
		RulesOff: append([]string{}, s.RulesOff()...), Idle: s.Idle, DisconnectGrace: s.DisconnectGrace,
	}
	version, err := versionOf(e)
	e.Version = version
	return e, err
}

// versionOf stands for the values of a form that has no version yet.
func versionOf(form any) (string, error) {
	data, err := json.Marshal(form)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8]), nil
}

// Apply writes the form into s, which must still have what the admin saw. A form
// that is in s already is no error: the answer to the first try can get lost.
func (e PoolEdit) Apply(s *PoolSettings) error {
	seen, err := FormOf(*s)
	if err != nil {
		return err
	}
	next := *s
	if err := e.fill(&next); err != nil {
		return err
	}
	want, err := FormOf(next)
	if err != nil {
		return err
	}
	if seen.Version != e.Version && seen.Version != want.Version {
		return ErrPoolChanged
	}
	*s = next
	return nil
}

func (e PoolEdit) fill(s *PoolSettings) error {
	if e.Everybody != (len(e.Allow) == 0) {
		return fmt.Errorf("%w: say who may use the pool, or open it to everybody, and not both", ErrPoolEdit)
	}
	s.Description, s.Idle, s.DisconnectGrace = e.Description, e.Idle, e.DisconnectGrace
	s.Allow, s.Rules = nil, nil
	if !e.Everybody {
		s.Allow = append(AllowList{}, e.Allow...)
	}
	for _, what := range e.RulesOff {
		if err := s.SetRules(what + "=" + ruleOff); err != nil {
			return fmt.Errorf("%w: %w", ErrPoolEdit, err)
		}
	}
	return nil
}

// check finds what the admin wrote wrong, before anything asks the cluster.
func (e PoolEdit) check() error {
	s := PoolSettings{Version: poolSettingsVersion, Source: PoolSource{Mode: PoolModePersistent}}
	if err := e.fill(&s); err != nil {
		return err
	}
	if err := s.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrPoolEdit, err)
	}
	return nil
}

// settingsToEdit returns the settings of a pool that is there.
func settingsToEdit(pool PoolRef) (PoolSettings, error) {
	c, err := SettingsOf(pool.Namespace, pool.Name)
	if err == nil && !c.Found { // an older Corral made it, or it is not there
		var items []vmListItem
		if items, err = listPoolVMs(pool.Namespace, pool.Name); err == nil && len(items) == 0 {
			err = fmt.Errorf("%w: %s", ErrPoolNotFound, pool.ID())
		}
	}
	return c.Settings, err
}

func (kubeBrokerCluster) PoolForm(pool PoolRef) (PoolEdit, error) {
	s, err := settingsToEdit(pool)
	if err != nil {
		return PoolEdit{}, err
	}
	return FormOf(s)
}

func (kubeBrokerCluster) EditPool(pool PoolRef, e PoolEdit) (PoolEdited, error) {
	if AllowList(e.Allow).hasGroup() {
		if err := ensureGroups(pool.Namespace); err != nil {
			return PoolEdited{}, err
		}
	}
	c, err := ChangeSettings(pool.Namespace, pool.Name, e.Apply)
	if err != nil {
		return PoolEdited{}, err
	}
	var done PoolEdited
	if done.PoolEdit, err = FormOf(c.Settings); err != nil {
		return done, err
	}
	// Always: a try before this one can have stopped here.
	if done.Later, err = ApplyPoolRules(pool.Namespace, pool.Name); err != nil {
		done.Warning = "the rules are in the settings, but not yet on every desktop. Save again: " + err.Error()
	}
	return done, nil
}

// mayEdit lets an admin at the VM pools that the broker serves.
func (b *Broker) mayEdit(a Actor, pool PoolRef) error {
	if err := checkActor(a); err != nil {
		return err
	}
	if !a.Admin {
		return ErrNotAdmin
	}
	if pool.Kind != PoolKindVM || !b.serves(pool.Namespace) || pool.Name == "" {
		return fmt.Errorf("%w: %s", ErrPoolNotFound, pool.ID())
	}
	return nil
}

// poolEditor returns who can change this pool, for an admin.
func (b *Broker) poolEditor(a Actor, pool PoolRef) (PoolEditor, error) {
	if err := b.mayEdit(a, pool); err != nil {
		return nil, err
	}
	editor, ok := b.cluster.(PoolEditor)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrPoolNotFound, pool.ID())
	}
	return editor, nil
}

// PoolForm returns the settings of a VM pool to an admin.
func (b *Broker) PoolForm(a Actor, pool PoolRef) (PoolEdit, error) {
	editor, err := b.poolEditor(a, pool)
	if err != nil {
		return PoolEdit{}, err
	}
	return editor.PoolForm(pool)
}

// EditPool changes the settings of a VM pool for an admin.
func (b *Broker) EditPool(a Actor, pool PoolRef, e PoolEdit) (PoolEdited, error) {
	editor, err := b.poolEditor(a, pool)
	if err != nil {
		return PoolEdited{}, err
	}
	if err := e.check(); err != nil {
		return PoolEdited{}, err
	}
	if !e.Everybody && b.everyoneAdmin {
		return PoolEdited{}, ErrAccessNeedsAdmins // it would be closed to everybody
	}
	done, err := editor.EditPool(pool, e)
	b.audit(AuditEvent{Action: "pool-settings", Actor: a.Identity, Target: pool.ID(), Err: err, Restricted: true})
	return done, err
}
