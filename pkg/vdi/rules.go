package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/shell"
)

// The rules of a VM pool (#961): what may not go between a desktop and the
// computer of the person who uses it. A rule is an upper limit. It can turn a
// thing off that the VM itself allows, and never on.
//
// The display of the VM holds the rules for the clipboard and files, so
// LimitMember writes them into the VM. The routes of `corral web` hold those for
// folders, USB devices and printers too, and ask RulesOf at each request.
//
// The mark annoRules on a member says that its pool has rules. A pool with the
// mark and without its settings has lost them, and then everything is off.

const annoRules = "corral.dev/vdi-rules"

// What a rule can be about.
const (
	RuleClipboard = "clipboard"
	RuleFiles     = "files"
	RuleFolders   = "folders"
	RuleUSB       = "usb"
	RulePrinters  = "printers"
)

// RuleNames are all of them, in the order in which Corral shows them.
var RuleNames = []string{RuleClipboard, RuleFiles, RuleFolders, RuleUSB, RulePrinters}

// ruleOff is the only value in the settings: a thing without a rule is as the
// switches of each VM say.
const ruleOff = "off"

// ErrRuleOff is returned for something that the rules of a pool turn off.
var ErrRuleOff = errors.New("the rules of the desktop pool turn this off")

// ErrGuestRDP is returned for RDP to a server in the guest, in a pool that has a
// rule. The session is encrypted up to the guest, and carries the clipboard,
// drives, printers and USB devices.
var ErrGuestRDP = fmt.Errorf("%w: Corral cannot see what an RDP server in the guest lets through, so a pool with rules has none. Open the desktop with Corral's display or over VNC", ErrRuleOff)

// Rules is what a pool turns off.
type Rules struct {
	Pool string
	off  []string
	// Unread is why the rules are not known. Then everything is off.
	Unread error
}

// NoRules is for a VM that is in no pool, or in a pool without rules.
var NoRules = Rules{}

// UnknownRules turns everything off.
func UnknownRules(pool string, why error) Rules {
	return Rules{Pool: pool, off: RuleNames, Unread: why}
}

// Off reports whether the rules turn something off.
func (r Rules) Off(what string) bool { return slices.Contains(r.off, what) }

// Any reports whether the rules turn anything off.
func (r Rules) Any() bool { return len(r.off) > 0 }

// List is what the rules turn off.
func (r Rules) List() []string { return slices.Clone(r.off) }

// Err is why something is off, or nil if it is not.
func (r Rules) Err(what string) error {
	switch {
	case !r.Off(what):
		return nil
	case r.Unread != nil:
		return fmt.Errorf("%w: %s (nobody can read the rules of the pool, so all are off: %w)", ErrRuleOff, what, r.Unread)
	}
	return fmt.Errorf("%w: %s, in pool %q", ErrRuleOff, what, r.Pool)
}

// GuestRDP is why nobody gets to an RDP server in the guest, or nil.
func (r Rules) GuestRDP() error {
	if r.Unread != nil {
		return fmt.Errorf("%w (nobody can read the rules of the pool, so all are off: %w)", ErrGuestRDP, r.Unread)
	}
	if r.Any() {
		return ErrGuestRDP
	}
	return nil
}

func (r Rules) mark() string { return strings.Join(r.off, ",") }

// displayOff is what of it the display of a VM knows.
func (r Rules) displayOff() []string {
	var off []string
	for _, w := range []struct{ rule, allow string }{
		{RuleClipboard, kubevirt.AllowClipboard}, {RuleFiles, kubevirt.AllowFiles},
		{RuleFolders, kubevirt.AllowFolder}, {RulePrinters, kubevirt.AllowPrinter},
	} {
		if r.Off(w.rule) {
			off = append(off, w.allow)
		}
	}
	return off
}

func validateRules(rules map[string]string) error {
	for _, what := range slices.Sorted(maps.Keys(rules)) {
		if !slices.Contains(RuleNames, what) {
			return fmt.Errorf("rule %q: want one of %s", what, strings.Join(RuleNames, ", "))
		}
		if rules[what] != ruleOff {
			return fmt.Errorf("rule %s is %q: want %s, or no rule", what, rules[what], ruleOff)
		}
	}
	return nil
}

// SetRules changes the rules that value names, such as "clipboard=off,usb=on",
// and leaves the others. on takes a rule away: it allows nothing that the
// switches of a VM do not. An empty value takes all rules away.
func (s *PoolSettings) SetRules(value string) error {
	rules := maps.Clone(s.Rules)
	if rules == nil || strings.TrimSpace(value) == "" {
		rules = map[string]string{}
	}
	for _, one := range strings.Split(value, ",") {
		if strings.TrimSpace(one) == "" {
			continue
		}
		what, to, ok := strings.Cut(strings.TrimSpace(one), "=")
		switch {
		case !ok:
			return fmt.Errorf("%q: want <what>=off or <what>=on", one)
		case !slices.Contains(RuleNames, what):
			return fmt.Errorf("%q: want one of %s", what, strings.Join(RuleNames, ", "))
		case to == ruleOff:
			rules[what] = ruleOff
		case to == "on":
			delete(rules, what)
		default:
			return fmt.Errorf("%s=%s: want off or on", what, to)
		}
	}
	if len(rules) == 0 {
		rules = nil
	}
	s.Rules = rules
	return nil
}

// RulesOff lists what the settings turn off.
func (s PoolSettings) RulesOff() []string {
	var off []string
	for _, what := range RuleNames {
		if s.Rules[what] == ruleOff {
			off = append(off, what)
		}
	}
	return off
}

// rulesMark is the mark of a pool that has rules. One member with it is enough.
func rulesMark(items []vmListItem) string {
	for _, v := range items {
		if mark := v.Metadata.Annotations[annoRules]; mark != "" {
			return mark
		}
	}
	return ""
}

// rulesFor is the mark that a new member gets.
func rulesFor(config PoolConfig, items []vmListItem) string {
	return either(Rules{off: config.Settings.RulesOff()}.mark(), rulesMark(items))
}

// rulesOfMark makes the rules from the marks of the members. Settings that got
// lost come back with them, and not without rules.
func rulesOfMark(items []vmListItem) map[string]string {
	mark := rulesMark(items)
	if mark == "" {
		return nil
	}
	rules := map[string]string{}
	for _, what := range strings.Split(mark, ",") {
		rules[what] = ruleOff
	}
	return rules
}

// PoolRules reads the rules of a VM pool. mark is annoRules of a member. A doubt
// is never "no rules": when the settings are gone or make no sense, all is off.
func PoolRules(r shell.Runner, namespace, pool, mark string) Rules {
	c, err := settingsWith(r, namespace, pool)
	switch {
	case errors.Is(err, errSettingsGone) && mark == "":
		// It had settings and no rules. Only admins get in now: see access.go.
		return NoRules
	case err != nil && mark == "" && isForbidden(err):
		// A server that an older manifest installed has no right to read
		// settings, and nothing says that this pool has rules. `pool set`
		// writes the mark on all members.
		if _, said := forbiddenOnce.LoadOrStore(namespace+"/"+pool, true); said {
			return NoRules
		}
		slog.Warn("vdi: this server may not read the settings of the pool, and nothing says that it has rules", "pool", pool, "namespace", namespace, "error", err)
		return NoRules
	case err != nil:
		return UnknownRules(pool, err)
	case c.Found:
		return Rules{Pool: pool, off: c.Settings.RulesOff()}
	case mark != "": // its members have no mark of settings
		return UnknownRules(pool, fmt.Errorf("%w: ConfigMap %s is gone", ErrPoolSettings, poolConfigName(pool)))
	}
	return NoRules
}

// PoolKey names a VM pool in a cluster.
type PoolKey struct{ Namespace, Name string }

// RulesOfPools reads the rules of pools with one command for those whose
// settings are there. marks has annoRules of a member of each. It is for views:
// a pool whose ConfigMap lost its label looks like one without rules here.
func RulesOfPools(r shell.Runner, namespace string, marks map[PoolKey]string) map[PoolKey]Rules {
	if len(marks) == 0 {
		return nil
	}
	configs, err := listPoolSettings(r, namespace)
	found := map[PoolKey]PoolConfig{}
	for _, c := range configs {
		found[PoolKey{c.Namespace, c.Name}] = c
	}
	rules := map[PoolKey]Rules{}
	for key, mark := range marks {
		if c, ok := found[key]; ok {
			rules[key] = Rules{Pool: key.Name, off: c.Settings.RulesOff()}
		} else if mark != "" || err != nil {
			rules[key] = PoolRules(r, key.Namespace, key.Name, mark)
		}
	}
	return rules
}

// marksOf collects the pools that vms are in.
func marksOf(namespace string, vms []vmListItem) map[PoolKey]string {
	marks := map[PoolKey]string{}
	for _, v := range vms {
		key := PoolKey{namespace, v.Metadata.Labels[labelPool]}
		marks[key] = either(marks[key], v.Metadata.Annotations[annoRules])
	}
	return marks
}

// forbiddenOnce holds the pools for which the log has the warning.
var forbiddenOnce sync.Map

func isForbidden(err error) bool {
	return strings.Contains(err.Error(), "(Forbidden)")
}

// RulesOf reads the rules that hold for one VM. For a VM that carries no pool
// it asks claimed, if that is not nil, for the claim that the broker has on it:
// a member that is being made again has no label for a while.
func RulesOf(r shell.Runner, namespace, vm string, claimed func() (MemberClaim, bool, error)) Rules {
	v, err := readMember(r, namespace, vm)
	if err != nil {
		return UnknownRules("", fmt.Errorf("read the VM %s: %w", vm, err))
	}
	pool, mark := v.Metadata.Labels[labelPool], v.Metadata.Annotations[annoRules]
	if pool == "" && claimed != nil {
		c, ok, err := claimed()
		if err != nil {
			return UnknownRules("", fmt.Errorf("read the claim of %s: %w", vm, err))
		}
		if ok && c.Member.Kind == PoolKindVM {
			pool, mark = c.Pool, either(mark, c.Rules)
		}
	}
	if pool == "" {
		return NoRules // A VM of no pool, a CT, or nothing.
	}
	return PoolRules(r, namespace, pool, mark)
}

// readMember reads a VM. It is empty when there is none, also in a cluster
// without KubeVirt.
func readMember(r shell.Runner, namespace, name string) (v vmListItem, err error) {
	out, err := r.Run("kubectl", "get", "vm", "--ignore-not-found", name, "-n", namespace, "-o", "json")
	if err != nil {
		if strings.Contains(string(out), "the server doesn't have a resource type") {
			return v, nil
		}
		return v, withOutput(out, err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return v, nil
	}
	return v, json.Unmarshal(out, &v)
}

// limitMember writes the rules on a member, for its next start: the mark, and
// what its display allows. It writes nothing that is there already, so a pool
// that never had rules costs nothing.
func limitMember(r shell.Runner, namespace string, v vmListItem, rules Rules) error {
	name, mark := v.Metadata.Name, rules.mark()
	if had := v.Metadata.Annotations[annoRules]; had != mark && rules.Unread == nil {
		change := annoRules + "=" + mark
		if mark == "" {
			change = annoRules + "-"
		}
		if out, err := r.Run("kubectl", "annotate", "vm", name, "-n", namespace, change, "--overwrite"); err != nil {
			return fmt.Errorf("write the rules on %s: %w", name, withOutput(out, err))
		}
	}
	display := kubevirt.DisplaySwitchesOf(v.Spec.Template.Metadata.Annotations)
	if !display.Has || (!rules.Any() && len(display.Held) == 0) {
		return nil
	}
	if _, err := kubevirt.KubeWith(r).LimitDisplay(namespace, name, rules.displayOff()...); err != nil {
		return fmt.Errorf("limit the display of %s: %w", name, err)
	}
	return nil
}

// LimitMember writes the rules of its pool on a VM before something starts it.
// It does nothing for a VM that is in no pool.
func LimitMember(r shell.Runner, namespace, name string) error {
	v, err := readMember(r, namespace, name)
	if err != nil {
		return fmt.Errorf("read the VM %s: %w", name, err)
	}
	pool := v.Metadata.Labels[labelPool]
	if pool == "" {
		return nil
	}
	return limitMember(r, namespace, v, PoolRules(r, namespace, pool, v.Metadata.Annotations[annoRules]))
}

// limitClone gives a new member of a pool the rules before anybody can claim
// it. mark is what the member before it had.
func limitClone(namespace, name, pool, mark string) error {
	rules := PoolRules(runner, namespace, pool, mark)
	if rules.Unread != nil && mark != "" {
		rules = Rules{Pool: pool, off: strings.Split(mark, ",")} // The mark must stay.
	}
	if !rules.Any() {
		return nil
	}
	v, found, err := getVM(namespace, name)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	if !found {
		return nil // Then the pool label, which comes next, fails.
	}
	return limitMember(runner, namespace, v, rules)
}

// limitClaimed makes the rules of the pool hold for a member that somebody just
// claimed. If a new claim gets a desktop that started with more than the rules
// allow, it stops it, and the claim starts it again.
func limitClaimed(m *heldMember) error {
	if err := limitMember(runner, m.Namespace, m.vm, m.Rules); err != nil {
		return err
	}
	off := m.Rules.displayOff()
	if !m.Fresh || len(off) == 0 || m.Phase == "Stopped" {
		return nil
	}
	started, runs, err := kubevirt.KubeWith(runner).StartedDisplay(m.Namespace, m.Name)
	if err != nil {
		return err
	}
	if !runs || !slices.ContainsFunc(started.Allows, func(what string) bool { return slices.Contains(off, what) }) {
		return nil
	}
	if err := stopAndWait(m.Namespace, m.Name); err != nil {
		return err
	}
	m.Phase = "Stopped"
	return nil
}

// ApplyPoolRules writes the rules of a pool on its members. It is safe to run
// again when it stopped half way. later names the desktops that started before
// and keep the old rules for the clipboard until they start next.
func ApplyPoolRules(namespace, pool string) (later []string, err error) {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return nil, err
	}
	rules := PoolRules(runner, namespace, pool, rulesMark(items))
	if rules.Unread != nil {
		return nil, rules.Unread
	}
	var errs []error
	for _, v := range items {
		name := v.Metadata.Name
		if err := limitMember(runner, namespace, v, rules); err != nil {
			errs = append(errs, err)
			continue
		}
		want := kubevirt.DisplaySwitchesOf(v.Spec.Template.Metadata.Annotations).Limited(rules.displayOff())
		if v.Status.PrintableStatus == "Stopped" || !want.Has {
			continue
		}
		started, runs, err := kubevirt.KubeWith(runner).StartedDisplay(namespace, name)
		if err != nil {
			errs = append(errs, err)
		} else if runs && started.Has && !slices.Equal(started.Allows, want.Allows) {
			later = append(later, name)
		}
	}
	return later, errors.Join(errs...)
}
