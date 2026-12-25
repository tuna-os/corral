package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tuna-os/corral/pkg/shell"
)

// Who may use a pool (#960, docs/rfc/0007-pools-that-scale.md). The setting
// "allow" of a VM pool lists logins and groups. A pool without it is open to
// everybody who signs in.
//
// decideAccess is the only place that decides. The broker asks it in the list
// of pools, at each claim, start, update and connect, and for each console and
// data route of a desktop (AuthorizeConsole). A release never asks: a person who
// may not come back can always give the desktop back. An open console stays open,
// because only the start of a connection asks.
//
// Every doubt closes the pool to all but the admins: settings or groups that
// cannot be read, an entry that nobody understands, and settings that are gone
// although the pool had some.
//
// A login matches without upper and lower case, as in CORRAL_ADMINS, and also as
// the verified email of an OIDC sign-in. A group matches exactly, as in
// corral-auth. "group:" says which of the two an entry is, so a login can never
// count as a group or the other way round.
//
// Groups have two sources: the OIDC sign-in, and the list of Corral. If a name is
// on the list of Corral, that list alone says who is in it, and a group of the
// sign-in with the same name counts for nothing. So whoever manages the groups of
// the sign-in cannot add people to a group that an admin of Corral wrote down.

const (
	groupPrefix = "group:"

	groupsConfig  = "corral-vdi-groups"
	groupsVersion = 1

	// annoSettings is on each member of a pool that has settings, and on the
	// claims. A pool with the mark and without a ConfigMap has lost its
	// settings. That is not the same as a pool that never had any.
	annoSettings = "corral.dev/vdi-settings"
	settingsOn   = "true"
)

var (
	// ErrNoAccess refuses a person whom the pool does not let in. The reason is
	// in the log of the server only.
	ErrNoAccess = errors.New("you may not use the pool of this desktop: ask an admin. You can still release the desktop")

	// ErrAccessNeedsAdmins refuses a pool that is not for everybody on a server
	// that cannot tell its admins from other people.
	ErrAccessNeedsAdmins = errors.New("this pool is not open to everybody, or its settings cannot be read, and on this server everybody is an admin: set CORRAL_ADMINS first")

	// ErrGroups is returned when the list of groups in Corral cannot be read.
	ErrGroups = errors.New("the list of groups cannot be read")
)

// PoolAccess is what a pool says about who may use it.
type PoolAccess struct {
	// Allow lists logins and groups. Empty: everybody who signs in.
	Allow []string
	// Groups are the groups on the list of Corral, with the logins in each.
	Groups map[string][]string
}

// decideAccess says whether a may use a pool. readErr is the error of reading
// access. everyoneAdmin says that the server has no list of admins.
func decideAccess(a Actor, access PoolAccess, readErr error, everyoneAdmin bool) error {
	if readErr == nil && len(access.Allow) == 0 {
		return nil
	}
	allowed := false
	if readErr == nil {
		allowed, readErr = access.lists(a)
	}
	switch {
	case everyoneAdmin && readErr != nil:
		return fmt.Errorf("%w (%w)", ErrAccessNeedsAdmins, readErr)
	case everyoneAdmin:
		return ErrAccessNeedsAdmins
	case a.Service: // another server, which may let everybody in
		return ErrNoAccess
	case a.Admin, readErr == nil && allowed:
		return nil
	}
	return ErrNoAccess
}

// lists reports whether a is on the list, as a person or through a group.
func (p PoolAccess) lists(a Actor) (bool, error) {
	allowed := false
	for _, text := range p.Allow {
		e, err := parseAllow(text) // all of them: one that is wrong closes the pool
		if err != nil {
			return false, err
		}
		if e.group == "" {
			allowed = allowed || a.is(e.login)
		} else if people, ours := p.Groups[e.group]; ours {
			allowed = allowed || slices.ContainsFunc(people, a.is)
		} else {
			allowed = allowed || slices.Contains(a.Groups, e.group)
		}
	}
	return allowed, nil
}

// is reports whether login names the actor.
func (a Actor) is(login string) bool {
	login = strings.ToLower(login)
	return login != "" && (login == strings.ToLower(a.Identity) || login == strings.ToLower(a.Email))
}

// allowEntry is one entry of a rule: a login or a group, never both.
type allowEntry struct{ login, group string }

func parseAllow(text string) (allowEntry, error) {
	if name, ok := strings.CutPrefix(text, groupPrefix); ok {
		return allowEntry{group: name}, checkGroupName(name)
	}
	return allowEntry{login: text}, checkLogin(text)
}

func checkName(what, name string) error {
	if name == "" || name != strings.TrimSpace(name) || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%q is not a usable %s", name, what)
	}
	return nil
}

func checkGroupName(name string) error { return checkName("group name", name) }

// checkLogin refuses what can only be a typing error. A login with a "|" is from
// corral-auth, and what is behind the "|" can be anything.
func checkLogin(login string) error {
	if err := checkName("login", login); err != nil {
		return err
	}
	if kind, _, _ := strings.Cut(strings.ToLower(login), ":"); kind == "group" || kind == "groups" {
		return fmt.Errorf("%q is not a login: write a group as %sNAME, in lower case", login, groupPrefix)
	}
	if !strings.Contains(login, "|") && (strings.ContainsAny(login, ":,") || strings.ContainsFunc(login, unicode.IsSpace)) {
		return fmt.Errorf("%q is not one login: give each login and each group on its own", login)
	}
	return nil
}

// AllowList is the setting "allow". Nil means everybody. A list without entries
// is an error, because it can also mean nobody.
type AllowList []string

// UnmarshalJSON implements json.Unmarshaler.
func (l *AllowList) UnmarshalJSON(data []byte) error {
	var entries []string
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	*l = append(AllowList{}, entries...)
	return l.validate()
}

func (l AllowList) validate() error {
	if l != nil && len(l) == 0 {
		return errors.New("allow has no entries: take it away to open the pool to everybody")
	}
	for _, text := range l {
		if _, err := parseAllow(text); err != nil {
			return fmt.Errorf("allow: %w", err)
		}
	}
	return nil
}

// hasGroup reports whether an entry is a group.
func (l AllowList) hasGroup() bool {
	return slices.ContainsFunc(l, func(text string) bool { return strings.HasPrefix(text, groupPrefix) })
}

// accessOf reads who may use a VM pool.
func accessOf(namespace, pool string) (PoolAccess, error) {
	c, err := SettingsOf(namespace, pool)
	if err != nil {
		return PoolAccess{}, err
	}
	access := PoolAccess{Allow: c.Settings.Allow}
	if !c.Settings.Allow.hasGroup() {
		return access, nil
	}
	list, err := GroupsOf(namespace)
	if err == nil && !list.Found {
		// The rule was written together with a list. Without it, nobody knows
		// which names were on it.
		err = fmt.Errorf("%w: the ConfigMap %s in ns/%s is missing: make the groups again with corral vdi group add", ErrGroups, groupsConfig, namespace)
	}
	access.Groups = list.Groups
	return access, err
}

// mayUse decides whether a may use pool.
func (b *Broker) mayUse(a Actor, pool PoolRef) error {
	access, readErr := b.cluster.Access(pool)
	err := decideAccess(a, access, readErr, b.everyoneAdmin)
	if err != nil {
		logRefusal(a, pool, readErr)
	}
	return err
}

func logRefusal(a Actor, pool PoolRef, readErr error) {
	if readErr != nil {
		slog.Warn("vdi: only admins may use the pool", "pool", pool.ID(), "login", a.Identity, "error", readErr)
		return
	}
	slog.Info("vdi: the pool is not for this person", "pool", pool.ID(), "login", a.Identity)
}

// record sends e to the audit log. An event of a pool that is not for everybody
// is marked, so that its name does not reach other people.
func (b *Broker) record(pool PoolRef, e AuditEvent) {
	access, err := b.cluster.Access(pool)
	e.Restricted = err != nil || len(access.Allow) > 0
	b.audit(e)
}

func (c MemberClaim) poolRef() PoolRef {
	return PoolRef{Kind: c.Member.Kind, Namespace: c.Member.Namespace, Name: c.Pool}
}

// GroupList is the list of groups in Corral, a ConfigMap in the namespace of the
// pools. It works with every kind of sign-in.
type GroupList struct {
	Found   bool
	Groups  map[string][]string // name → logins
	version string              // resourceVersion
}

type groupSpec struct {
	Version int                 `json:"version"`
	Groups  map[string][]string `json:"groups"`
}

func (s groupSpec) validate() error {
	if s.Version != groupsVersion {
		return fmt.Errorf("format version %d: want %d", s.Version, groupsVersion)
	}
	if s.Groups == nil {
		return errors.New("it has no groups")
	}
	for name, logins := range s.Groups {
		if err := checkGroupName(name); err != nil {
			return err
		}
		for _, login := range logins {
			if err := checkLogin(login); err != nil {
				return fmt.Errorf("group %q: %w", name, err)
			}
		}
	}
	return nil
}

// GroupsOf reads the list of groups. A missing list is not an error: Found is
// false. Every other doubt is an ErrGroups.
func GroupsOf(namespace string) (GroupList, error) {
	m, found, err := readConfigMap(runner, namespace, groupsConfig)
	if err != nil {
		return GroupList{}, fmt.Errorf("%w: %w", ErrGroups, err)
	}
	if !found {
		return GroupList{}, nil
	}
	var s groupSpec
	if err = m.onlyKeys("spec"); err == nil {
		err = decodeSpec(m.Data["spec"], groupsVersion, &s)
	}
	if err == nil {
		err = s.validate()
	}
	if err != nil {
		return GroupList{}, fmt.Errorf("%w: ConfigMap %s in ns/%s: %w", ErrGroups, groupsConfig, namespace, err)
	}
	return GroupList{Found: true, Groups: s.Groups, version: m.Metadata.ResourceVersion}, nil
}

// ChangeGroups lets change edit the list of groups, and makes the list if there
// is none. If somebody else wrote in between, change is asked once more.
func ChangeGroups(namespace string, change func(groups map[string][]string) error) error {
	last := "none"
	for range 5 {
		list, err := GroupsOf(namespace)
		if err != nil {
			return err
		}
		s := groupSpec{Version: groupsVersion, Groups: list.Groups}
		if s.Groups == nil {
			s.Groups = map[string][]string{}
		}
		if err := change(s.Groups); err != nil {
			return err
		}
		if err := s.validate(); err != nil {
			return err
		}
		spec, err := json.Marshal(s)
		if err != nil {
			return err
		}
		writeErr := writeConfigMap(configMapRef{name: groupsConfig, namespace: namespace, version: list.version, found: list.Found}, "spec", string(spec))
		if writeErr == nil {
			return nil
		}
		if last == list.version { // it failed twice, and nobody else wrote
			return fmt.Errorf("write the list of groups: %w", writeErr)
		}
		last = list.version
	}
	return errors.New("the list of groups keeps changing, try again")
}

// ensureGroups makes an empty list of groups if there is none. Each rule with a
// group has a list beside it, so that a list that is gone can be noticed.
func ensureGroups(namespace string) error {
	list, err := GroupsOf(namespace)
	if err != nil || list.Found {
		return err
	}
	return ChangeGroups(namespace, func(map[string][]string) error { return nil })
}

// AddToGroup puts logins into a group on Corral's list, and makes the group.
func AddToGroup(namespace, group string, logins []string) error {
	return ChangeGroups(namespace, func(groups map[string][]string) error {
		people := append([]string{}, groups[group]...)
		for _, login := range logins {
			if !slices.ContainsFunc(people, sameLogin(login)) {
				people = append(people, login)
			}
		}
		groups[group] = people
		return nil
	})
}

// RemoveFromGroup takes logins out of a group. The group stays, also when it is
// empty: then nobody is in it.
func RemoveFromGroup(namespace, group string, logins []string) error {
	return ChangeGroups(namespace, func(groups map[string][]string) error {
		people, ok := groups[group]
		if !ok {
			return fmt.Errorf("there is no group %q on the list of ns/%s", group, namespace)
		}
		for _, login := range logins {
			if !slices.ContainsFunc(people, sameLogin(login)) {
				return fmt.Errorf("%q is not in group %q", login, group)
			}
			people = slices.DeleteFunc(slices.Clone(people), sameLogin(login))
		}
		groups[group] = append([]string{}, people...)
		return nil
	})
}

// DeleteGroup takes a group off Corral's list. It refuses while a pool names the
// group: the name would then mean the group of the sign-in, with other people.
func DeleteGroup(namespace, group string) error {
	configs, err := ListPoolSettings(namespace)
	if err != nil {
		return fmt.Errorf("cannot tell which pools use group %q: %w", group, err)
	}
	for _, c := range configs {
		if slices.Contains(c.Settings.Allow, groupPrefix+group) {
			return fmt.Errorf("pool %q uses group %q: change who may use the pool first, or take people out of the group", c.Name, group)
		}
	}
	return ChangeGroups(namespace, func(groups map[string][]string) error {
		if _, ok := groups[group]; !ok {
			return fmt.Errorf("there is no group %q on the list of ns/%s", group, namespace)
		}
		delete(groups, group)
		return nil
	})
}

func sameLogin(login string) func(string) bool { return Actor{Identity: login}.is }

// settingsMark says whether a pool has, or had, settings. One member with the
// mark is enough.
func settingsMark(items []vmListItem) string {
	for _, v := range items {
		if v.Metadata.Annotations[annoSettings] != "" {
			return settingsOn
		}
	}
	return ""
}

func markSettings(ns, member, mark string) error {
	if mark == "" {
		return nil
	}
	_, err := run("kubectl", "annotate", "vm", member, "-n", ns, annoSettings+"="+mark, "--overwrite")
	return err
}

// markPoolSettings writes the mark on the members that do not have it.
func markPoolSettings(namespace, pool string) error {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return err
	}
	for _, v := range items {
		if v.Metadata.Annotations[annoSettings] != "" {
			continue
		}
		if err := markSettings(namespace, v.Metadata.Name, settingsOn); err != nil && !isNotFound(nil, err) {
			return fmt.Errorf("mark %s as a member with settings: %w", v.Metadata.Name, err)
		}
	}
	return nil
}

// hadSettings reports whether a pool without a ConfigMap had one. While the only
// member of a pool is made again, its claim has the mark.
func hadSettings(r shell.Runner, namespace, pool string) (bool, error) {
	items, err := poolVMs(r, namespace, pool)
	if err != nil || settingsMark(items) != "" {
		return err == nil, err
	}
	if len(items) > 0 {
		return false, nil
	}
	leases, err := leasesOfPool(r, namespace, pool)
	return slices.ContainsFunc(leases, func(l lease) bool { return l.Metadata.Annotations[annoSettings] != "" }), err
}
