package bootc

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSessionDiskProvisionScript_IsValidShell(t *testing.T) {
	for name, script := range map[string]string{"provision": SessionDiskProvisionScript(), "guest": sessionDiskScript} {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
	for _, want := range []string{"virtio-corral-session", "Before=systemd-user-sessions.service", "systemd-user-sessions.service.requires/corral-session.service"} {
		if !strings.Contains(SessionDiskProvisionScript(), want) {
			t.Errorf("the script has no %q", want)
		}
	}
}

// guest is a desktop: an /etc and a /home of its own. The scripts run in a
// mount namespace with those two in place of the real ones, so real tools make
// real accounts and the machine of the test does not change.
type guest struct {
	t               *testing.T
	dir, etc, home  string
	script, wrapper string
}

func newGuest(t *testing.T) *guest {
	t.Helper()
	if os.Getuid() != 0 {
		t.Skip("needs root to make accounts and mounts")
	}
	for _, tool := range []string{"unshare", "useradd", "getent", "mkfs.ext4", "mount"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	dir := t.TempDir()
	g := &guest{t: t, dir: dir, etc: filepath.Join(dir, "etc"), home: filepath.Join(dir, "home"),
		script: filepath.Join(dir, "session-disk.sh"), wrapper: filepath.Join(dir, "in-guest.sh")}
	g.write(g.script, sessionDiskScript)
	// Each bind must work, or nothing runs: the script would change this machine.
	g.write(g.wrapper, `set -eu
mount --make-rprivate /
mount --bind "$1/etc" /etc
mount --bind "$1/home" /home
mount -t tmpfs tmpfs /run
[ -e /etc/corral-test-guest ]
shift
exec "$@"
`)
	g.reset()
	if out, err := g.run("true"); err != nil {
		t.Skipf("no mount namespaces here: %v: %s", err, out)
	}
	return g
}

func (g *guest) write(path, text string) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *guest) sh(name string, args ...string) {
	g.t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		g.t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
}

const gdmConf = `# the image's own
[daemon]
WaylandEnable=true
AutomaticLoginEnable=True
AutomaticLogin=kiosk

[debug]
Enable=false
`

// reset is a new desktop from the image. The home folder stays, as a home disk
// does.
func (g *guest) reset() {
	g.t.Helper()
	if err := os.RemoveAll(g.etc); err != nil {
		g.t.Fatal(err)
	}
	g.write(filepath.Join(g.etc, "passwd"), "root:x:0:0:root:/root:/bin/sh\npostgres:x:26:26::/var/lib/pgsql:/bin/sh\n")
	g.write(filepath.Join(g.etc, "group"), "root:x:0:\npostgres:x:26:\nvideo:x:39:\nwheel:x:10:\n")
	g.write(filepath.Join(g.etc, "shadow"), "root:*:19000:0:99999:7:::\npostgres:!:19000::::::\n")
	g.write(filepath.Join(g.etc, "gshadow"), "root:*::\npostgres:!::\nvideo:*::\nwheel:*::\n")
	g.write(filepath.Join(g.etc, "login.defs"), "UID_MIN 1000\nGID_MIN 1000\n")
	g.write(filepath.Join(g.etc, "nsswitch.conf"), "passwd: files\ngroup: files\nshadow: files\n")
	g.write(filepath.Join(g.etc, "skel/.bashrc"), "from skel")
	g.write(filepath.Join(g.etc, "gdm/custom.conf"), gdmConf)
	g.write(filepath.Join(g.etc, "corral-test-guest"), "")
	if _, err := os.Stat("/etc/alternatives"); err == nil { // where Debian finds awk
		g.sh("cp", "-a", "/etc/alternatives", g.etc)
	}
	for _, dir := range []string{g.home, filepath.Join(g.etc, "corral")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *guest) run(args ...string) (string, error) {
	out, err := exec.Command("unshare", append([]string{"--mount", "sh", g.wrapper, g.dir}, args...)...).CombinedOutput()
	return string(out), err
}

// disk makes a session disk with the files on it.
func (g *guest) disk(files map[string]string) string {
	g.t.Helper()
	src, img := filepath.Join(g.dir, "files"), filepath.Join(g.dir, "session.img")
	if err := os.RemoveAll(src); err != nil {
		g.t.Fatal(err)
	}
	for name, text := range files {
		g.write(filepath.Join(src, name), text)
	}
	if err := os.MkdirAll(src, 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.RemoveAll(img); err != nil {
		g.t.Fatal(err)
	}
	g.write(img, "")
	if err := os.Truncate(img, 4<<20); err != nil {
		g.t.Fatal(err)
	}
	g.sh("mkfs.ext4", "-q", "-d", src, img)
	return img
}

func (g *guest) person(login string) string {
	return g.disk(map[string]string{SessionFileVersion: SessionVersion, SessionFileLogin: login})
}

func (g *guest) boot(disk string) (string, error) { return g.run("sh", g.script, disk) }

func (g *guest) file(name string) string {
	g.t.Helper()
	data, err := os.ReadFile(filepath.Join(g.etc, name))
	if err != nil {
		g.t.Fatal(err)
	}
	return string(data)
}

var autoLogin = regexp.MustCompile(`(?m)^AutomaticLogin=(.*)$`)

// signedIn is who GDM signs in by itself.
func (g *guest) signedIn() string {
	conf := g.file("gdm/custom.conf")
	if m := autoLogin.FindAllStringSubmatch(conf, -1); len(m) > 0 {
		if len(m) > 1 || !strings.Contains(conf, "AutomaticLoginEnable=True") {
			g.t.Fatalf("custom.conf:\n%s", conf)
		}
		return m[0][1]
	}
	if strings.Contains(conf, "AutomaticLoginEnable") {
		g.t.Fatalf("custom.conf:\n%s", conf)
	}
	return ""
}

// signsIn boots and checks everything about the account.
func (g *guest) signsIn(disk, login string) {
	g.t.Helper()
	if out, err := g.boot(disk); err != nil {
		g.t.Fatalf("start for %s: %v: %s", login, err, out)
	}
	if got := g.signedIn(); got != login {
		g.t.Fatalf("signed in: %q, want %q", got, login)
	}
	if !strings.Contains(g.file("passwd"), "\n"+login+":x:1000:1000::/home/person:/bin/bash\n") {
		g.t.Errorf("passwd:\n%s", g.file("passwd"))
	}
	if !strings.Contains(g.file("shadow"), "\n"+login+":!") {
		g.t.Errorf("the account has a password:\n%s", g.file("shadow"))
	}
	if out, err := g.run("id", "-G", login); err != nil || strings.TrimSpace(out) != "1000" {
		g.t.Errorf("groups of %s: %q, %v", login, out, err)
	}
}

func (g *guest) refuses(disk, why string) {
	g.t.Helper()
	passwd := g.file("passwd")
	out, err := g.boot(disk)
	if err == nil {
		g.t.Errorf("the desktop started: %s", out)
	}
	if !strings.Contains(out, why) {
		g.t.Errorf("said %q, want %q", out, why)
	}
	if got := g.signedIn(); got != "" {
		g.t.Errorf("%q is signed in", got)
	}
	if g.file("passwd") != passwd {
		g.t.Errorf("it made an account:\n%s", g.file("passwd"))
	}
}

func TestSessionDiskScript_SignsThePersonIn(t *testing.T) {
	g := newGuest(t)
	alice := g.person("alice")
	g.signsIn(alice, "alice")
	conf := g.file("gdm/custom.conf")
	for _, want := range []string{"WaylandEnable=true", "[debug]\nEnable=false", "InitialSetupEnable=False"} {
		if !strings.Contains(conf, want) {
			t.Errorf("custom.conf has no %q:\n%s", want, conf)
		}
	}
	if out, err := g.run("stat", "-c", "%u:%g %a", "/home/person", "/home/person/.bashrc"); err != nil || out != "1000:1000 700\n1000:1000 644\n" {
		t.Errorf("the home folder: %q, %v", out, err)
	}
	if out, err := g.run("stat", "-c", "%u", "/home/person/.config/gnome-initial-setup-done"); err != nil || out != "1000\n" {
		t.Errorf("GNOME asks a new person for its first setup: %q, %v", out, err)
	}
	g.write(filepath.Join(g.home, "person/letter"), "hello")
	g.write(filepath.Join(g.home, "person/.bashrc"), "changed")

	// The desktop starts again under the same person, for example for an update.
	g.signsIn(alice, "alice")
	if strings.Count(g.file("gdm/custom.conf"), "[daemon]") != 1 {
		t.Errorf("custom.conf grows:\n%s", g.file("gdm/custom.conf"))
	}
	// Another desktop with the home disk of the same person, who has a new login.
	g.reset()
	g.signsIn(g.person("alice-b"), "alice-b")
	for name, want := range map[string]string{"letter": "hello", ".bashrc": "changed"} {
		if data, err := os.ReadFile(filepath.Join(g.home, "person", name)); err != nil || string(data) != want {
			t.Errorf("%s = %q, %v", name, data, err)
		}
	}
}

func TestSessionDiskScript_FreeDesktopSignsNobodyIn(t *testing.T) {
	g := newGuest(t)
	passwd := g.file("passwd")
	if out, err := g.boot("/dev/disk/by-id/virtio-not-here"); err != nil {
		t.Fatalf("a free desktop does not start: %v: %s", err, out)
	}
	if got := g.signedIn(); got != "" {
		t.Errorf("%q is signed in", got) // the image signs in "kiosk"
	}
	if g.file("passwd") != passwd {
		t.Error("a free desktop has a new account")
	}
	// The disk goes away under a person: the account stays locked and out.
	g.signsIn(g.person("alice"), "alice")
	if _, err := g.boot("/dev/disk/by-id/virtio-not-here"); err != nil || g.signedIn() != "" {
		t.Errorf("without the disk, %q is signed in (%v)", g.signedIn(), err)
	}
}

func TestSessionDiskScript_RefusesABadDisk(t *testing.T) {
	g := newGuest(t)
	file := func(version, login string) map[string]string {
		return map[string]string{SessionFileVersion: version, SessionFileLogin: login}
	}
	for name, tc := range map[string]struct {
		files map[string]string
		why   string
	}{
		"empty disk":      {nil, "no version"},
		"no login":        {map[string]string{SessionFileVersion: "1"}, "no login"},
		"no version":      {map[string]string{SessionFileLogin: "alice"}, "no version"},
		"later version":   {file("2", "alice"), "does not know the version"},
		"long version":    {file("11", "alice"), "does not know the version"},
		"empty login":     {file("1", ""), "no login"},
		"long login":      {file("1", strings.Repeat("a", 33)), "no login"},
		"line end":        {file("1", "alice\n"), "no login"},
		"two lines":       {file("1", "alice\nAutomaticLogin=root"), "no login"},
		"zero byte":       {file("1", "al\x00ice"), "no login"},
		"command":         {file("1", "$(touch /etc/owned)"), "not allowed"},
		"quote":           {file("1", "a';touch /etc/owned;'"), "not allowed"},
		"colon":           {file("1", "a:x:0:0"), "not allowed"},
		"option":          {file("1", "--root"), "not allowed"},
		"upper case":      {file("1", "Alice"), "not allowed"},
		"not ASCII":       {file("1", "alicé"), "not allowed"},
		"path":            {file("1", "../root"), "not allowed"},
		"root":            {file("1", "root"), "an account or a group with this login"},
		"system account":  {file("1", "postgres"), "an account or a group with this login"},
		"group of system": {file("1", "wheel"), "an account or a group with this login"},
	} {
		t.Run(name, func(t *testing.T) {
			g.t = t
			g.reset()
			g.refuses(g.disk(tc.files), tc.why)
			if _, err := os.Stat(filepath.Join(g.etc, "owned")); err == nil {
				t.Error("the login ran as a command")
			}
		})
	}
	g.t = t
	g.reset()
	garbage := filepath.Join(g.dir, "garbage.img")
	g.write(garbage, strings.Repeat("x", 1<<20))
	g.refuses(garbage, "does not mount")
}

func TestSessionDiskScript_RefusesADesktopOfSomebodyElse(t *testing.T) {
	g := newGuest(t)
	for name, tc := range map[string]struct {
		prepare func()
		why     string
	}{
		"user ID in use": {func() {
			g.write(filepath.Join(g.etc, "passwd"), g.file("passwd")+"bob:x:1000:1000::/home/bob:/bin/bash\n")
		}, "somebody else has the user ID"},
		"group ID in use": {func() {
			g.write(filepath.Join(g.etc, "group"), g.file("group")+"bob:x:1000:\n")
		}, "somebody else has the user ID"},
		// An image with an account that has the login, and maybe a password that others know.
		"account of the image": {func() {
			g.write(filepath.Join(g.etc, "passwd"), g.file("passwd")+"alice:x:1000:1000::/home/alice:/bin/bash\n")
		}, "an account or a group with this login"},
		"made for bob": {func() { g.write(filepath.Join(g.etc, "corral/session-login"), "bob\n") }, "made for somebody else"},
	} {
		t.Run(name, func(t *testing.T) {
			g.t = t
			g.reset()
			tc.prepare()
			g.refuses(g.person("alice"), tc.why)
		})
	}

	g.t = t
	g.reset()
	alice := g.person("alice")
	g.signsIn(alice, "alice")
	g.write(filepath.Join(g.etc, "shadow"), strings.Replace(g.file("shadow"), "alice:!", "alice:$6$abc$def", 1))
	g.refuses(alice, "has a password")
}

func TestSessionDiskScript_FollowsNoLinkInTheHome(t *testing.T) {
	g := newGuest(t)
	secret := filepath.Join(g.dir, "secret")
	g.write(filepath.Join(secret, "file"), "root's")
	owner := func() string {
		out, err := exec.Command("stat", "-c", "%u %a", secret, filepath.Join(secret, "file")).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	before := owner()
	person := filepath.Join(g.home, "person")

	for name, tc := range map[string]struct {
		prepare func() error
		why     string
	}{
		"link as the home folder": {func() error { return os.Symlink(secret, person) }, "is not a folder"},
		"file as the home folder": {func() error { return os.WriteFile(person, nil, 0o600) }, "is not a folder"},
		"folder of root":          {func() error { return os.Mkdir(person, 0o755) }, "belongs to somebody else"},
	} {
		t.Run(name, func(t *testing.T) {
			g.t = t
			g.reset()
			if err := os.RemoveAll(person); err != nil {
				t.Fatal(err)
			}
			if err := tc.prepare(); err != nil {
				t.Fatal(err)
			}
			out, err := g.boot(g.person("alice"))
			if err == nil || !strings.Contains(out, tc.why) || g.signedIn() != "" {
				t.Errorf("start = %v, %q; signed in: %q", err, out, g.signedIn())
			}
		})
	}
	g.t = t

	// Links inside belong to the person, and a new home from a skeleton with one.
	g.reset()
	if err := os.RemoveAll(person); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(g.etc, "skel/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(g.home, ".corral-person")); err != nil {
		t.Fatal(err)
	}
	alice := g.person("alice")
	g.signsIn(alice, "alice")
	g.signsIn(alice, "alice")
	if got := owner(); got != before {
		t.Errorf("a link was followed: owner %q, was %q", got, before)
	}
}

func TestSessionDiskProvisionScript_PreparesAnImage(t *testing.T) {
	g := newGuest(t)
	script := filepath.Join(g.dir, "provision.sh")
	g.write(script, SessionDiskProvisionScript())
	if out, err := g.run("bash", script); err != nil {
		t.Fatalf("provision: %v: %s", err, out)
	}
	if g.file("corral/session-disk.sh") != sessionDiskScript || g.file("systemd/system/corral-session.service") != sessionDiskUnit {
		t.Error("the image has another script or unit")
	}
	if got := g.signedIn(); got != "" {
		t.Errorf("the image still signs in %q", got)
	}
	if _, err := os.Stat(filepath.Join(g.etc, "systemd/system/systemd-user-sessions.service.requires/corral-session.service")); err != nil {
		t.Error(err)
	}

	g.reset()
	g.write(filepath.Join(g.etc, "passwd"), g.file("passwd")+"tuna:x:1000:1000::/home/tuna:/bin/bash\n")
	if out, err := g.run("bash", script); err == nil || !strings.Contains(out, "ID 1000") {
		t.Errorf("an image with an account: %v: %s", err, out)
	}
	g.reset()
	if err := os.RemoveAll(filepath.Join(g.etc, "gdm")); err != nil {
		t.Fatal(err)
	}
	if out, err := g.run("bash", script); err == nil || !strings.Contains(out, "no GDM") {
		t.Errorf("an image without GDM: %v: %s", err, out)
	}
}

func TestSessionDiskScript_RefusesWithoutTheHomeDisk(t *testing.T) {
	g := newGuest(t)
	bin := filepath.Join(g.dir, "bin")
	g.write(filepath.Join(bin, "systemctl"), "#!/bin/sh\n[ \"$*\" = 'is-failed --quiet corral-home.service' ]\n")
	if err := os.Chmod(filepath.Join(bin, "systemctl"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	g.refuses(g.person("alice"), "the home disk does not mount")
}

// The settings that turn off the screen lock work only with a profile that
// reads them.
func TestSessionDiskProvisionScript_ProfileReadsTheLockSettings(t *testing.T) {
	g := newGuest(t)
	script, bin := filepath.Join(g.dir, "provision.sh"), filepath.Join(g.dir, "bin")
	g.write(script, SessionDiskProvisionScript())
	g.write(filepath.Join(bin, "dconf"), "#!/bin/sh\n[ \"$*\" = update ] && touch /etc/dconf-updated\n")
	if err := os.Chmod(filepath.Join(bin, "dconf"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	const fedora = "user-db:user\nsystem-db:local\nsystem-db:site\n"
	for name, tc := range map[string]struct{ have, want string }{
		"no profile":     {"", "user-db:user\n\nsystem-db:local\n"},
		"without local":  {"user-db:user\nsystem-db:distro", "user-db:user\nsystem-db:distro\nsystem-db:local\n"},
		"has it already": {fedora, fedora},
	} {
		t.Run(name, func(t *testing.T) {
			g.t = t
			g.reset()
			if tc.have != "" {
				g.write(filepath.Join(g.etc, "dconf/profile/user"), tc.have)
			}
			if out, err := g.run("bash", script); err != nil {
				t.Fatalf("provision: %v: %s", err, out)
			}
			if got := g.file("dconf/profile/user"); got != tc.want {
				t.Errorf("profile = %q, want %q", got, tc.want)
			}
			if !strings.Contains(g.file("dconf/db/local.d/90-corral-session"), "disable-lock-screen=true") {
				t.Error("no lock settings")
			}
			g.file("dconf-updated")
		})
	}
}

// A home disk has one key for the keyring, and each boot gives it to GDM.
func TestSessionDiskScript_KeepsAKeyForTheKeyring(t *testing.T) {
	g := newGuest(t)
	bin := filepath.Join(g.dir, "bin")
	got := filepath.Join(g.dir, "got")
	g.write(filepath.Join(bin, "keyctl"), "#!/bin/sh\n[ \"$*\" = \"padd user cryptsetup @u\" ] || exit 1\ncat >"+got+"\necho 42\n")
	g.sh("chmod", "0755", filepath.Join(bin, "keyctl"))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	key := filepath.Join(g.home, ".corral-keyring")
	boot := func(login string) string {
		t.Helper()
		if err := os.RemoveAll(got); err != nil {
			t.Fatal(err)
		}
		out, err := g.boot(g.person(login))
		if err != nil || g.signedIn() != login {
			t.Fatalf("%v: %s", err, out)
		}
		data, err := os.ReadFile(got)
		if err != nil {
			return ""
		}
		return string(data)
	}
	first := boot("alice")
	if !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(first) {
		t.Fatalf("the key is %q", first)
	}
	if info, err := os.Stat(key); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v, %v: only root may read the key", info, err)
	}
	g.reset()
	if again := boot("alice"); again != first {
		t.Fatalf("another desktop has the key %q, not %q", again, first)
	}
	// Somebody else has another home disk.
	g.reset()
	g.sh("rm", "-rf", g.home)
	if err := os.Mkdir(g.home, 0o755); err != nil {
		t.Fatal(err)
	}
	if other := boot("bob"); len(other) != 64 || other == first {
		t.Fatalf("the key of bob is %q", other)
	}
	// A key that others can read, or a link, is not used, and nobody is kept out.
	for _, bad := range []string{"chmod 0644 " + key, "rm " + key + " && ln -s /etc/hostname " + key} {
		g.reset()
		g.sh("sh", "-c", bad)
		if used := boot("bob"); used != "" {
			t.Errorf("after %s, the key is %q", bad, used)
		}
	}
}
