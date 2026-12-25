package vdi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tuna-os/corral/pkg/bootc"
)

// Accounts (#926, docs/rfc/0006-desktop-accounts.md). In a pool that has them,
// a desktop makes an account for the person who has it, and signs the person in
// without a password. It learns who that is from a small disk, which comes from
// a Secret with two files: a version and a login. There is no secret in it.
//
// A desktop must never run with the session disk of a person who does not hold
// it. The Secret therefore belongs to one claim and not to a member: its name
// comes from the UID of the claim's Lease, which no other claim ever has. A VM
// that still names the Secret of an older claim does not start, because that
// Secret is gone. A start writes the disk into the VM only if the claim was
// still there after it read the VM, and looks at the claim again before the VM
// starts. A release writes on the claim that it began, before it does anything.
//
// The release deletes the Secret before the claim ends. If it crashes in
// between, Kubernetes deletes it, because the Lease owns it.

const (
	// annoAccounts is on each member of the pool, and on the claim's Lease,
	// because a member that is made again loses its marks.
	annoAccounts = AnnotationAccounts
	accountsOn   = "true"

	labelSession  = "corral.dev/vdi-session"
	sessionPrefix = "corral-session-"
	// sessionVolume names the volume and the disk in the VM.
	sessionVolume = bootc.SessionDiskSerial
)

// AnnotationAccounts marks a VM that signs its person in without a password.
const AnnotationAccounts = "corral.dev/vdi-accounts"

var (
	// ErrAccountsNeedAdmins refuses desktops that sign people in by
	// themselves on a server where everybody may open every console.
	ErrAccountsNeedAdmins = errors.New("the desktops of this pool sign their person in without a password, and this server lets everybody open every console: set CORRAL_ADMINS first")

	// ErrAccountsNeedBroker refuses the console of a desktop that signs its
	// person in, when this server cannot tell whose desktop it is.
	ErrAccountsNeedBroker = errors.New("this desktop signs its person in without a password, and this server does not know who has it: open it on the server that gave it out, with the VDI broker on")

	// ErrAccountsPersistent refuses accounts for desktops that keep the files
	// of the person before.
	ErrAccountsPersistent = errors.New("accounts are for ephemeral pools only: a persistent desktop would give the next person the files of the one before")

	errRunsWithoutAccount = errors.New("the desktop runs without your account; release it and claim one again")
	errClaimEnds          = errors.New("the claim ended or its release began; release the desktop again if it is still yours")
)

// accountsMark says whether a pool has accounts. One member with the mark is
// enough.
func accountsMark(items []vmListItem) string {
	for _, v := range items {
		if v.Metadata.Annotations[annoAccounts] == accountsOn {
			return accountsOn
		}
	}
	return ""
}

func markAccounts(ns, member, mark string) error {
	if mark == "" {
		return nil
	}
	_, err := run("kubectl", "annotate", "vm", member, "-n", ns, annoAccounts+"="+mark, "--overwrite")
	return err
}

// systemLogins are names that an image is likely to have as an account or a
// group. The guest refuses each name that it really has; this list only spares
// people with such a name that refusal.
var systemLogins = strings.Fields(`
	abrt adm admin apache audio avahi backup bin bluetooth brlapi cdrom chrony clevis colord cups daemon dbus
	dialout dip disk dnsmasq docker flatpak floppy ftp games gdm geoclue git gluster gnats greeter halt http
	incus input irc kmem kvm libvirt libvirtdbus list lock lp lxd mail man messagebus mysql named news nfsnobody nobody
	nogroup ntp openvpn operator pcscd pipewire plugdev polkitd postfix postgres proxy pulse qemu radvd render root rpc
	rpcuser rtkit saslauth saned sddm sgx shadow shutdown ssh sshd sssd staff stapdev stapusr sudo sync sys syslog
	systemd tape tcpdump toor trusty tss tty unbound usbmuxd user users utempter utmp uucp uuidd video voice wheel
	wireshark wpa www www-data`)

// sessionLogin makes a login from an identity: the part before the @, with
// a-z, 0-9, _ and - only. Two people can have the same one, because they are
// never on one desktop.
func sessionLogin(identity string) string {
	name, _, _ := strings.Cut(strings.ToLower(identity), "@")
	var b strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		} else if s := b.String(); s != "" && !strings.HasSuffix(s, "-") {
			b.WriteByte('-')
		}
	}
	login := strings.Trim(b.String(), "-_")
	if login == "" || login[0] < 'a' || slices.Contains(systemLogins, login) || strings.HasPrefix(login, "systemd-") {
		login = "u-" + login
	}
	return strings.Trim(login[:min(len(login), 32)], "-_")
}

// sessionName is the Secret of a claim.
func sessionName(l lease) string {
	if l.Metadata.UID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(l.Metadata.UID))
	return sessionPrefix + hex.EncodeToString(sum[:12])
}

func sessionData(identity string) map[string]string {
	return map[string]string{
		bootc.SessionFileVersion: base64.StdEncoding.EncodeToString([]byte(bootc.SessionVersion)),
		bootc.SessionFileLogin:   base64.StdEncoding.EncodeToString([]byte(sessionLogin(identity))),
	}
}

// ensureSession makes the Secret of a claim. One that is there must say the
// same.
func ensureSession(namespace string, l lease) error {
	name, want := sessionName(l), sessionData(l.Spec.HolderIdentity)
	if name == "" {
		return fmt.Errorf("the claim %s has no UID", l.Metadata.Name)
	}
	manifest, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "immutable": true,
		"metadata": map[string]any{
			"name": name, "namespace": namespace, "labels": map[string]string{labelSession: "true"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "coordination.k8s.io/v1", "kind": "Lease", "name": l.Metadata.Name, "uid": l.Metadata.UID,
			}},
		},
		"data": want,
	})
	if err != nil {
		return err
	}
	out, createErr := runner.RunStdin(string(manifest), "kubectl", "create", "-f", "-")
	if createErr == nil {
		return nil
	}
	createErr = withOutput(out, createErr)
	out, err = run("kubectl", "get", "secret", name, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return fmt.Errorf("make the session of %s: %w", l.Metadata.Name, errors.Join(createErr, err))
	}
	var have struct {
		Data map[string]string `json:"data"`
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return fmt.Errorf("make the session of %s: %w", l.Metadata.Name, createErr)
	}
	if err := json.Unmarshal(out, &have); err != nil {
		return fmt.Errorf("decode the session %s: %w", name, err)
	}
	for key, value := range want {
		if have.Data[key] != value || len(have.Data) != len(want) {
			return fmt.Errorf("the Secret %s in ns/%s is for another person", name, namespace)
		}
	}
	return nil
}

func deleteSession(namespace, name string) error {
	if !strings.HasPrefix(name, sessionPrefix) {
		return nil // somebody else's Secret under our volume name
	}
	if _, err := run("kubectl", "delete", "secret", name, "-n", namespace, "--ignore-not-found"); err != nil {
		return fmt.Errorf("delete the session %s: %w", name, err)
	}
	return nil
}

// stillClaimed reports an error unless l is still the claim on its member and
// no release began.
func stillClaimed(namespace string, l lease) error {
	now, found, err := findLease(namespace, l.Metadata.Name)
	switch {
	case err != nil:
		return fmt.Errorf("read the claim %s: %w", l.Metadata.Name, err)
	case !found || now.Metadata.UID != l.Metadata.UID || now.Spec.HolderIdentity != l.Spec.HolderIdentity || now.Metadata.Annotations[annoGolden] != "":
		return fmt.Errorf("%w: %s", errClaimEnds, l.Metadata.Name)
	}
	return nil
}

// attachSession puts the session disk of the claim l into its member. mayStop
// and stopped are as in attachHome.
func attachSession(namespace, member string, l lease, mayStop bool) (stopped bool, err error) {
	name := sessionName(l)
	if err := ensureSession(namespace, l); err != nil {
		return false, err
	}
	volumes, runs, err := runningVolumes(namespace, member)
	if err != nil {
		return false, err
	}
	if have := volumeClaim(volumes, sessionVolume); runs && have != name || !runs && mayStop {
		// The disk of somebody else goes in any case.
		if have == "" && !mayStop {
			return false, errRunsWithoutAccount
		}
		if err := stopAndWait(namespace, member); err != nil {
			return false, err
		}
		stopped = true
	}
	claimed := func() error { return stillClaimed(namespace, l) }
	if _, err := setDisk(namespace, member, sessionVolume, name, claimed); err != nil {
		return stopped, err
	}
	if err := claimed(); err != nil {
		return stopped, errors.Join(err, dropDisk(namespace, member, sessionVolume, name), deleteSession(namespace, name))
	}
	return stopped, nil
}
