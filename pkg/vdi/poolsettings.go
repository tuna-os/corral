package vdi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tuna-os/corral/pkg/shell"
)

// The settings of a VM pool (#952). They are in a ConfigMap for each pool, like
// those of a CT pool: the key "spec" is what an admin wants, the key "status" is
// what Corral reports. The names differ, so a CT pool and a VM pool can have one
// name.
//
// A pool that an older Corral made has no ConfigMap and works as it did. The
// marks on the members stay what a claim and a release go by. One of the marks
// says that the pool has settings, so a ConfigMap that is gone can be noticed.
//
// To add a setting:
//
//  1. Add a field to PoolSettings, with omitempty. Its zero value must mean "as
//     before", because pools without it exist.
//  2. Check it in Validate.
//  3. Add a line to poolSettings in cmd/corral-vdi/settings.go, which gives it a
//     flag of `pool set` and a line in `pool show`. Do it in the change that
//     makes something act on it: nobody may believe in a limit that is not there.
//
// A field that a program does not know is an error for that program, so an older
// Corral stops at the new setting and does not ignore it. poolSettingsVersion
// goes up only when a field that exists gets another meaning.
//
// Whatever enforces a setting must read it with SettingsOf and stop at an error.

const (
	poolConfigPrefix    = "corral-vdi-pool-"
	poolSettingsVersion = 1

	poolDescriptionMax = 200
)

// ErrPoolSettings is returned for a pool whose settings cannot be read. It never
// means that the pool has none.
var ErrPoolSettings = errors.New("the settings of the pool cannot be read")

// errSettingsGone is an ErrPoolSettings for a pool that had a ConfigMap.
var errSettingsGone = errors.New("they are gone")

// PoolSettings are what an admin wants of a VM pool.
type PoolSettings struct {
	Version int `json:"version"`
	// Description says to people what the pool is for.
	Description string `json:"description,omitempty"`
	// Scale lets the pool grow and shrink by itself. Nil: it has the size that
	// an admin gave it. See scalerule.go.
	Scale *ScaleRule `json:"scale,omitempty"`
	// Allow says who may use the pool: logins, and groups such as
	// "group:design". Nil: everybody who signs in. See access.go.
	Allow AllowList `json:"allow,omitempty"`
	// Rules turn things off for all desktops of the pool: see rules.go.
	Rules map[string]string `json:"rules,omitempty"`
	// Idle is how long nobody may use a key or the mouse before the consoles of
	// a desktop close, such as "30m". Empty: that never happens. See idle.go.
	Idle string `json:"idle,omitempty"`
	// Disconnect is how long a desktop runs on after its last console closed,
	// such as "8h", or DisconnectNever. Empty: what the server says. See
	// disconnect.go.
	Disconnect string `json:"disconnect,omitempty"`
	// Source is what new desktops are made from. `pool create` and `pool
	// update` write it.
	Source PoolSource `json:"source"`
}

// PoolSource is what the desktops of a VM pool are.
type PoolSource struct {
	// From is the VM that they are clones of. It is empty when Corral does not
	// know it: members of a persistent pool have no mark for it.
	From string `json:"from,omitempty"`
	// Mode is PoolModePersistent or PoolModeEphemeral.
	Mode     string        `json:"mode"`
	Home     *HomeSettings `json:"home,omitempty"`
	Accounts bool          `json:"accounts,omitempty"`
}

func (s PoolSource) equal(o PoolSource) bool {
	return s.From == o.From && s.Mode == o.Mode && s.Accounts == o.Accounts && s.homeMark() == o.homeMark()
}

func (s PoolSource) homeMark() string {
	if s.Home == nil {
		return ""
	}
	return s.Home.mark()
}

// Validate checks what a person can write wrong.
func (s PoolSettings) Validate() error {
	if s.Version != poolSettingsVersion {
		return fmt.Errorf("format version %d: want %d", s.Version, poolSettingsVersion)
	}
	if utf8.RuneCountInString(s.Description) > poolDescriptionMax || strings.ContainsFunc(s.Description, unicode.IsControl) {
		return fmt.Errorf("the description must be one line of at most %d characters", poolDescriptionMax)
	}
	if s.Scale != nil {
		if err := s.Scale.Validate(); err != nil {
			return err
		}
	}
	if err := validateRules(s.Rules); err != nil {
		return err
	}
	if err := s.Allow.validate(); err != nil {
		return err
	}
	if _, err := s.IdleTime(); err != nil {
		return err
	}
	if _, err := s.DisconnectTime(); err != nil {
		return err
	}
	if s.Source.Mode != PoolModePersistent && s.Source.Mode != PoolModeEphemeral {
		return fmt.Errorf("mode %q: want %s or %s", s.Source.Mode, PoolModePersistent, PoolModeEphemeral)
	}
	if s.Source.Accounts && s.Source.Mode != PoolModeEphemeral {
		return ErrAccountsPersistent
	}
	if s.Source.Home != nil {
		return s.Source.Home.Validate()
	}
	return nil
}

// PoolReport is what Corral says about a pool after it changed it. It is a note
// of that moment; DescribePool says what is there now.
type PoolReport struct {
	Version    int       `json:"version"`
	ObservedAt time.Time `json:"observedAt"`
	// Change is what Corral did: create, update, scale.
	Change string `json:"change"`
	PoolCount
	Errors []string `json:"errors"`
	// Scaling is the word of the broker, for a pool that scales by itself.
	Scaling *ScaleReport `json:"scaling,omitempty"`
}

// PoolCount counts the desktops of a pool.
type PoolCount struct {
	Members  int `json:"members"`
	Claimed  int `json:"claimed"`
	Reserved int `json:"reserved"` // held by an update, or on the way out
	Free     int `json:"free"`
}

// PoolConfig is the ConfigMap of a VM pool.
type PoolConfig struct {
	Name, Namespace string
	// Found is false for a pool without a ConfigMap. Settings are then zero.
	Found    bool
	Settings PoolSettings
	// Status is nil when Corral has reported nothing that can be read.
	Status *PoolReport

	version string // resourceVersion
}

func poolConfigName(pool string) string { return poolConfigPrefix + pool }

// poolConfigMap is a ConfigMap with settings of pools.
type poolConfigMap struct {
	Metadata struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		ResourceVersion string            `json:"resourceVersion"`
		Labels          map[string]string `json:"labels"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

// onlyKeys is an error for a ConfigMap with another key than these.
func (m poolConfigMap) onlyKeys(known ...string) error {
	for _, key := range slices.Sorted(maps.Keys(m.Data)) {
		if !slices.Contains(known, key) {
			return fmt.Errorf("unknown key %q: settings belong into spec", key)
		}
	}
	return nil
}

// decode reads the settings of pool. Everything that it does not understand is
// an error.
func (m poolConfigMap) decode(namespace, pool string) (PoolConfig, error) {
	c := PoolConfig{Name: pool, Namespace: namespace, Found: true, version: m.Metadata.ResourceVersion}
	fail := func(err error) (PoolConfig, error) {
		return c, fmt.Errorf("pool %q in ns/%s: %w: ConfigMap %s: %w", pool, namespace, ErrPoolSettings, m.Metadata.Name, err)
	}
	if got := m.Metadata.Labels[labelPool]; got != pool {
		return fail(fmt.Errorf("its label %s is %q", labelPool, got))
	}
	err := m.onlyKeys("spec", "status")
	if err != nil {
		return fail(err)
	}
	if c.Settings, err = decodePoolSettings(m.Data["spec"]); err != nil {
		return fail(fmt.Errorf("spec: %w", err))
	}
	var status PoolReport
	if json.Unmarshal([]byte(m.Data["status"]), &status) == nil {
		c.Status = &status
	}
	return c, nil
}

func decodePoolSettings(spec string) (PoolSettings, error) {
	var s PoolSettings
	if err := decodeSpec(spec, poolSettingsVersion, &s); err != nil {
		return PoolSettings{}, err
	}
	return s, s.Validate()
}

// decodeSpec reads a spec of at most this version into v. A field that v does not
// have is an error.
func decodeSpec(spec string, version int, v any) error {
	var format struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal([]byte(spec), &format); err != nil {
		return err
	}
	if format.Version > version {
		return fmt.Errorf("a newer Corral wrote it (format version %d, this one knows %d): update this Corral", format.Version, version)
	}
	d := json.NewDecoder(strings.NewReader(spec))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			err = fmt.Errorf("%w: a typing error, or a newer Corral wrote it: then update this Corral", err)
		}
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("there is something after the settings")
	}
	return nil
}

func readPoolConfigMap(r shell.Runner, namespace, pool string) (poolConfigMap, bool, error) {
	m, found, err := readConfigMap(r, namespace, poolConfigName(pool))
	if err != nil {
		err = fmt.Errorf("pool %q in ns/%s: %w: %w", pool, namespace, ErrPoolSettings, err)
	}
	return m, found, err
}

func readConfigMap(r shell.Runner, namespace, name string) (m poolConfigMap, found bool, err error) {
	out, err := r.Run("kubectl", "get", "configmap", name, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return m, false, withOutput(out, err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return m, false, nil
	}
	if err := json.Unmarshal(out, &m); err != nil {
		return m, false, fmt.Errorf("decode ConfigMap: %w", err)
	}
	return m, true, nil
}

// SettingsOf reads the settings of a VM pool. A pool that never had a ConfigMap
// is not an error: Found is false. Every other doubt is an ErrPoolSettings.
func SettingsOf(namespace, pool string) (PoolConfig, error) {
	return settingsWith(runner, namespace, pool)
}

// settingsWith is SettingsOf in the cluster of r.
func settingsWith(r shell.Runner, namespace, pool string) (PoolConfig, error) {
	m, found, err := readPoolConfigMap(r, namespace, pool)
	if err == nil && found {
		return m.decode(namespace, pool)
	}
	c := PoolConfig{Name: pool, Namespace: namespace}
	if err != nil {
		return c, err
	}
	had, err := hadSettings(r, namespace, pool)
	if err == nil && had {
		err = fmt.Errorf("%w: the ConfigMap %s is missing. Say who may use the pool, with corral vdi pool set %s and --allow or --everybody", errSettingsGone, poolConfigName(pool), pool)
	}
	if err != nil {
		return c, fmt.Errorf("pool %q in ns/%s: %w: %w", pool, namespace, ErrPoolSettings, err)
	}
	return c, nil
}

// ListPoolSettings reads the settings of all VM pools in a namespace, or
// everywhere if it is empty. The error joins those of the pools that it could
// not read, and the list has the others. It is for views: it does not see a
// ConfigMap that lost its label, and SettingsOf does.
func ListPoolSettings(namespace string) ([]PoolConfig, error) {
	return listPoolSettings(runner, namespace)
}

func listPoolSettings(r shell.Runner, namespace string) ([]PoolConfig, error) {
	configs, _, err := readAllSettings(r, namespace)
	return configs, err
}

// readAllSettings is listPoolSettings that also names the pools that it could not
// read.
func readAllSettings(r shell.Runner, namespace string) (configs []PoolConfig, unread []PoolRef, err error) {
	args := []string{"get", "configmap", "-A", "-l", labelPool, "-o", "json"}
	if namespace != "" {
		args = []string{"get", "configmap", "-n", namespace, "-l", labelPool, "-o", "json"}
	}
	out, err := r.Run("kubectl", args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list the settings of the pools: %w", withOutput(out, err))
	}
	var res struct {
		Items []poolConfigMap `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, nil, fmt.Errorf("decode the settings of the pools: %w", err)
	}
	var errs []error
	for _, m := range res.Items {
		pool, ok := strings.CutPrefix(m.Metadata.Name, poolConfigPrefix)
		if !ok {
			continue
		}
		c, err := m.decode(m.Metadata.Namespace, pool)
		if err != nil {
			errs = append(errs, err)
			unread = append(unread, PoolRef{Kind: PoolKindVM, Namespace: m.Metadata.Namespace, Name: pool})
			continue
		}
		configs = append(configs, c)
	}
	return configs, unread, errors.Join(errs...)
}

// ChangeSettings lets change edit the settings of a VM pool, and writes them if
// nobody else wrote in between. Otherwise it reads them again and asks change
// once more, so change must only depend on what it gets. A pool that has no
// ConfigMap gets one that says what its members are.
func ChangeSettings(namespace, pool string, change func(*PoolSettings) error) (PoolConfig, error) {
	return changeSettings(namespace, pool, false, change)
}

// SetAccess is ChangeSettings that sets who may use the pool. It also works on a
// pool whose settings are gone, because this is what nobody else could know. A
// nil allow opens the pool to everybody who signs in.
func SetAccess(namespace, pool string, allow []string, change func(*PoolSettings) error) (PoolConfig, error) {
	list := AllowList(allow)
	if err := list.validate(); err != nil {
		return PoolConfig{}, err
	}
	if list.hasGroup() {
		if err := ensureGroups(namespace); err != nil {
			return PoolConfig{}, err
		}
	}
	return changeSettings(namespace, pool, true, func(s *PoolSettings) error {
		s.Allow = list
		return change(s)
	})
}

// changeSettings does the work of ChangeSettings. again allows it to make
// settings that are gone.
func changeSettings(namespace, pool string, again bool, change func(*PoolSettings) error) (PoolConfig, error) {
	last := "none"
	for range 5 {
		c, err := SettingsOf(namespace, pool)
		if again && errors.Is(err, errSettingsGone) {
			err = nil
		}
		if err != nil {
			return c, err
		}
		s := c.Settings
		if !c.Found {
			items, err := listPoolVMs(namespace, pool)
			if err != nil {
				return c, err
			}
			if len(items) == 0 {
				return c, fmt.Errorf("%w: %q in ns/%s", ErrPoolNotFound, pool, namespace)
			}
			source, err := sourceOf(items, PoolSource{})
			if err != nil {
				return c, fmt.Errorf("pool %q: %w", pool, err)
			}
			s = PoolSettings{Version: poolSettingsVersion, Source: source, Rules: rulesOfMark(items)}
		}
		was, err := json.Marshal(c.Settings)
		if err != nil {
			return c, err
		}
		if err := change(&s); err != nil {
			return c, err
		}
		if err := s.Validate(); err != nil {
			return c, fmt.Errorf("pool %q: %w", pool, err)
		}
		spec, err := json.Marshal(s)
		if err != nil {
			return c, err
		}
		if c.Found { // the mark before the change, so that no rule is without it
			if err := markPoolSettings(namespace, pool); err != nil {
				return c, err
			}
		}
		if c.Found && bytes.Equal(was, spec) {
			return c, nil // also when the answer to our own write got lost
		}
		writeErr := writePoolConfig(c, "spec", string(spec))
		if writeErr == nil {
			made := !c.Found
			c.Found, c.Settings = true, s
			if made {
				if err := markPoolSettings(namespace, pool); err != nil {
					return c, fmt.Errorf("the settings of pool %q are written, but its desktops have no mark for them; run the command again: %w", pool, err)
				}
			}
			return c, nil
		}
		if last == c.version { // it failed twice, and nobody else wrote
			return c, fmt.Errorf("write the settings of pool %q: %w", pool, writeErr)
		}
		last = c.version
	}
	return PoolConfig{}, fmt.Errorf("the settings of pool %q keep changing, try again", pool)
}

// writePoolConfig writes one key of the ConfigMap, and leaves everything else
// in it alone. It fails when the ConfigMap is not the one that c was read from.
func writePoolConfig(c PoolConfig, key, value string) error {
	return writeConfigMap(configMapRef{
		name: poolConfigName(c.Name), namespace: c.Namespace, version: c.version, found: c.Found,
		labels: map[string]string{labelPool: c.Name},
	}, key, value)
}

// configMapRef is a ConfigMap as it was read, or one to make with these labels.
type configMapRef struct {
	name, namespace, version string
	found                    bool
	labels                   map[string]string
}

func writeConfigMap(c configMapRef, key, value string) error {
	data := map[string]string{key: value}
	if c.found {
		patch, err := json.Marshal(map[string]any{
			"metadata": map[string]string{"resourceVersion": c.version}, "data": data,
		})
		if err != nil {
			return err
		}
		_, err = run("kubectl", "patch", "configmap", c.name, "-n", c.namespace, "--type", "merge", "-p", string(patch))
		return err
	}
	labels := map[string]string{"app.kubernetes.io/managed-by": "corral-vdi"}
	maps.Copy(labels, c.labels)
	manifest, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": c.name, "namespace": c.namespace, "labels": labels},
		"data":     data,
	})
	if err != nil {
		return err
	}
	out, err := runner.RunStdin(string(manifest), "kubectl", "create", "-f", "-")
	return withOutput(out, err)
}

// recordNewPool writes the settings of a pool that is about to be made. A pool
// with settings keeps them when it is made of the same things, so a create that
// stopped half way can run again.
func recordNewPool(namespace, pool string, source PoolSource, allow AllowList) error {
	c, err := SettingsOf(namespace, pool)
	if err != nil {
		return err
	}
	if !c.Found {
		items, err := listPoolVMs(namespace, pool)
		if err != nil {
			return err
		}
		s := PoolSettings{Version: poolSettingsVersion, Source: source, Rules: rulesOfMark(items), Allow: allow}
		if err := s.Validate(); err != nil {
			return fmt.Errorf("pool %q: %w", pool, err)
		}
		spec, err := json.Marshal(s)
		if err != nil {
			return err
		}
		writeErr := writePoolConfig(c, "spec", string(spec))
		if writeErr == nil {
			return nil
		}
		if c, err = SettingsOf(namespace, pool); err != nil || !c.Found {
			return errors.Join(fmt.Errorf("write the settings of pool %q: %w", pool, writeErr), err)
		}
	}
	if !slices.Equal(c.Settings.Allow, allow) {
		return fmt.Errorf("pool %q in ns/%s has settings already, and lets other people in: see corral vdi pool show %s, and change it with corral vdi pool set %s", pool, namespace, pool, pool)
	}
	if !c.Settings.Source.equal(source) {
		return fmt.Errorf("pool %q in ns/%s has settings already, for desktops of another kind: see corral vdi pool show %s, or remove it with corral vdi pool delete %s", pool, namespace, pool, pool)
	}
	return nil
}

// sourceOf says what the desktops of a pool are. The marks on the members win,
// because a claim goes by them, and an older Corral changes only them. recorded
// is what the settings say, and fills in the rest.
func sourceOf(items []vmListItem, recorded PoolSource) (PoolSource, error) {
	if len(items) == 0 {
		return recorded, nil
	}
	s := PoolSource{From: recorded.From, Mode: PoolModePersistent, Accounts: accountsMark(items) != ""}
	if golden, ephemeral := goldenOf(items); ephemeral {
		s.From, s.Mode = golden, PoolModeEphemeral
	}
	if mark := homeMark(items); mark != "" {
		home, err := parseHome(mark)
		if err != nil {
			return s, err
		}
		s.Home = &home
	}
	return s, nil
}

// reportPool writes on the ConfigMap what Corral just did, if the pool has one.
// It is a note for people, so a report that fails does not fail the work.
func reportPool(namespace, pool, change string, workErr error) {
	if err := writeReport(namespace, pool, change, workErr); err != nil {
		slog.Warn("vdi: could not write the status of the pool", "pool", pool, "namespace", namespace, "error", err)
	}
}

func writeReport(namespace, pool, change string, workErr error) error {
	var err error
	for range 3 { // an admin may change the settings in this moment
		m, found, readErr := readPoolConfigMap(runner, namespace, pool)
		if readErr != nil || !found {
			return readErr
		}
		_, count, countErr := countPool(namespace, pool)
		if countErr != nil {
			return countErr
		}
		report := PoolReport{Version: poolSettingsVersion, ObservedAt: time.Now().UTC().Truncate(time.Second), Change: change, PoolCount: count, Errors: []string{}}
		if workErr != nil {
			report.Errors = append(report.Errors, workErr.Error())
		}
		data, mergeErr := mergeFields(m.Data["status"], report)
		if mergeErr != nil {
			return mergeErr
		}
		c := PoolConfig{Name: pool, Namespace: namespace, Found: true, version: m.Metadata.ResourceVersion}
		if err = writePoolConfig(c, "status", data); err == nil {
			return nil
		}
	}
	return err
}

// mergeFields writes the fields of v over those in old, and keeps the ones that
// v does not have: a newer Corral wrote them.
func mergeFields(old string, v any) (string, error) {
	fields := map[string]json.RawMessage{}
	if json.Unmarshal([]byte(old), &fields) != nil || fields == nil {
		fields = map[string]json.RawMessage{}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return "", err
	}
	data, err = json.Marshal(fields)
	return string(data), err
}

// countPool lists the members of a pool and counts who has them.
func countPool(namespace, pool string) ([]vmListItem, PoolCount, error) {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return nil, PoolCount{}, err
	}
	leases, err := poolLeases(namespace, pool)
	if err != nil {
		return nil, PoolCount{}, err
	}
	claimed := map[string]bool{}
	for _, l := range leases {
		if member := l.Metadata.Labels[labelVDIMember]; member != "" {
			claimed[member] = true
		}
	}
	reserved, err := reservedMembers(namespace)
	if err != nil {
		return nil, PoolCount{}, fmt.Errorf("list reserved members: %w", err)
	}
	count := PoolCount{Members: len(items)}
	for _, v := range items {
		switch {
		case claimed[v.Metadata.Name] || assignedIdentity(v) != "":
			count.Claimed++
		case reserved[v.Metadata.Name]:
			count.Reserved++
		default:
			count.Free++
		}
	}
	return items, count, nil
}

// PoolInfo is a VM pool as `pool show` prints it.
type PoolInfo struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	PoolCount
	// Source is what the desktops are now. Settings can say something else
	// after an older Corral changed the pool.
	Source PoolSource `json:"source"`
	// Settings is nil for a pool without a ConfigMap.
	Settings *PoolSettings `json:"settings,omitempty"`
	Status   *PoolReport   `json:"status,omitempty"`
}

// DescribePool says what a VM pool is, what an admin wants of it, and what
// Corral reported last. It changes nothing.
func DescribePool(namespace, pool string) (PoolInfo, error) {
	info := PoolInfo{Name: pool, Namespace: namespace}
	c, err := SettingsOf(namespace, pool)
	if err != nil {
		return info, err
	}
	items, count, err := countPool(namespace, pool)
	if err != nil {
		return info, err
	}
	if !c.Found && len(items) == 0 {
		return info, fmt.Errorf("%w: %q in ns/%s", ErrPoolNotFound, pool, namespace)
	}
	info.PoolCount, info.Status = count, c.Status
	if c.Found {
		info.Settings = &c.Settings
	}
	if info.Source, err = sourceOf(items, c.Settings.Source); err != nil {
		return info, fmt.Errorf("pool %q: %w", pool, err)
	}
	return info, nil
}

// deletePoolConfig removes the settings of a pool, also when nobody can read
// them.
func deletePoolConfig(namespace, pool string) error {
	if _, err := run("kubectl", "delete", "configmap", poolConfigName(pool), "-n", namespace, "--ignore-not-found"); err != nil {
		return fmt.Errorf("delete the settings of pool %q: %w", pool, err)
	}
	return nil
}
