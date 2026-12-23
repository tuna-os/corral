package talos

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

// The fixtures keep the shape of talosctl 1.15 output: indented objects one
// after another, with the odd warning line in between.
const (
	specsJSON = `WARNING: server version is older than client version
{
    "metadata": {"id": "web"},
    "node": "10.0.0.5",
    "spec": {
        "cpu": {"count": 2, "topology": {"sockets": 1, "cores": 2, "threads": 1}},
        "memory": {"size": 4294967296},
        "powerState": "running",
        "firmware": {"type": "uefi", "secureBoot": false},
        "console": {"serial": true, "vnc": false},
        "cloudInit": {"userData": "password: hunter2"},
        "disks": [
            {"name": "install", "pool": "vms", "type": "cdrom", "bus": "sata"},
            {"name": "system", "pool": "vms", "size": 21474836480, "type": "disk", "bus": "virtio"}
        ]
    }
}
{
    "metadata": {"id": "db"},
    "node": "10.0.0.5",
    "spec": {"cpu": {"count": 1}, "memory": {"size": 536870912}, "powerState": "stopped", "firmware": {"type": "bios"},
        "disks": [{"name": "system", "pool": "vms", "size": 1073741824, "type": "disk"}]}
}
`
	statusesJSON = `{
    "metadata": {"id": "web"},
    "spec": {"powerState": "running", "stage": "ready", "addresses": ["127.0.0.1/8", "fe80::1/64", "fd00::5/64", "192.168.1.20/24"]}
}
{
    "metadata": {"id": "db"},
    "spec": {"powerState": "stopped", "stage": "ready"}
}
`
	poolRows = "NODE       NAME                SIZE\n10.0.0.5   web__system.qcow2   21 GB\n10.0.0.5   web__install__0a84f2.img    5.0 GB\n10.0.0.5   website__system.qcow2   5.0 GB\n"
	libRows  = "NODE       SHA256   NAMES               SIZE\n10.0.0.5   sha256:abc123   debian.iso,deb.iso   5.0 GB\n10.0.0.5   sha256:def456                        1.0 GB\n"
	noRows   = "NODE   NAME   SIZE\n"
	ready    = `{"metadata": {"id": "%s"}, "spec": {"phase": "ready"}}`
	target   = " --nodes=10.0.0.5"
	patchCmd = "talosctl patch machineconfig --mode=no-reboot --patch=@/dev/stdin" + target
)

func host(t *testing.T, o config.TalosContextConfig) (Client, *shell.Fake) {
	t.Helper()
	f := shell.NewFake()
	f.AddResponse("talosctl get virtualmachinespecs --output=json"+target, specsJSON, nil)
	f.AddResponse("talosctl get virtualmachinestatuses --output=json"+target, statusesJSON, nil)
	f.AddResponse("talosctl get storagepoolstatuses --output=json"+target, strings.Replace(ready, "%s", "vms", 1), nil)
	f.AddResponse("talosctl get contentlibrarystatuses --output=json"+target, strings.Replace(ready, "%s", "images", 1), nil)
	f.AddResponse("talosctl hypervisor storage-pool list vms"+target, poolRows, nil)
	f.AddResponse("talosctl hypervisor content-library list images"+target, libRows, nil)
	f.AddResponse(patchCmd, "patched", nil)
	return Client{Node: "10.0.0.5", Options: o}.WithRunner(f), f
}

func command(c shell.Call) string { return c.Name + " " + strings.Join(c.Args, " ") }

// patches returns the documents sent to the host.
func patches(f *shell.Fake) []string {
	var docs []string
	for _, c := range f.Calls() {
		if command(c) == patchCmd {
			docs = append(docs, c.Stdin)
		}
	}
	return docs
}

func wantError(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one with %q", parts)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q lacks %q", err, part)
		}
	}
}

func TestList(t *testing.T) {
	c, _ := host(t, config.TalosContextConfig{})
	vms, err := c.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 2 || vms[0].Name != "db" || vms[1].Name != "web" {
		t.Fatalf("vms = %+v", vms)
	}
	db, web := vms[0], vms[1]
	if db.Running || db.Status != "Stopped" || db.Mem != "512Mi" || db.Capabilities.TTY || db.Capabilities.VNC {
		t.Errorf("db = %+v", db)
	}
	if !web.Running || !web.Ready || web.CPU != 2 || web.Mem != "4Gi" || web.Disk != "20Gi" ||
		web.IP != "192.168.1.20" || web.Namespace != "talos" || web.Context != "10.0.0.5" {
		t.Errorf("web = %+v", web)
	}
	if !web.Capabilities.TTY || web.Capabilities.VNC || !web.Capabilities.Start {
		t.Errorf("web capabilities follow its consoles, got %+v", web.Capabilities)
	}
}

func TestDisplayStatus(t *testing.T) {
	for want, st := range map[string]status{
		"Running": {PowerState: "running", Stage: "pending"},
		"Stopped": {PowerState: "stopped", Stage: "ready"},
		"Error":   {PowerState: "stopped", Stage: "error"},
		"Pending": {PowerState: "stopped", Stage: "pending"},
	} {
		if got := displayStatus(st); got != want {
			t.Errorf("%+v = %q, want %q", st, got, want)
		}
	}
	if got := displayStatus(status{}); got != "Pending" {
		t.Errorf("a VM without a status = %q, want Pending", got)
	}
}

func TestDecodeRefusesTruncatedOutput(t *testing.T) {
	if _, err := decode[status]([]byte(statusesJSON[:len(statusesJSON)-20])); err == nil {
		t.Error("truncated output decoded without an error")
	}
	if found, err := decode[status](nil); err != nil || len(found) != 0 {
		t.Errorf("empty output = %v, %v", found, err)
	}
}

func TestInfoLeavesOutTheCloudInitSeed(t *testing.T) {
	c, _ := host(t, config.TalosContextConfig{})
	out, err := c.Info("web")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "hunter2") {
		t.Errorf("info shows the guest's password: %s", out)
	}
	_, err = c.Info("gone")
	wantError(t, err, `no VM "gone"`)
}

func TestTargetFlags(t *testing.T) {
	c := Client{Node: "10.0.0.5", Options: config.TalosContextConfig{Talosconfig: "/etc/t", TalosContext: "lab"}}
	args, err := c.args("get", "x")
	if got := strings.Join(args, " "); err != nil || got != "get x --nodes=10.0.0.5 --talosconfig=/etc/t --context=lab" {
		t.Errorf("args = %q, %v", got, err)
	}
	for _, node := range []string{"", "a,b", "--all", "a b"} {
		if _, err := (Client{Node: node}).args("get"); err == nil {
			t.Errorf("node %q accepted", node)
		}
	}
	for _, node := range []string{"hv1.example.net", "fd00::1"} {
		if _, err := (Client{Node: node}).args("get"); err != nil {
			t.Errorf("node %q refused: %v", node, err)
		}
	}
}

func TestNewClientReadsTheContext(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if err := config.AddContext(config.ContextConfig{Name: "hv1", Backend: "talos", Context: "10.0.0.5",
		Talos: &config.TalosContextConfig{Pool: "fast"}}); err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"", "10.0.0.5"} {
		if c := NewClient(node); c.Node != "10.0.0.5" || c.Options.Pool != "fast" {
			t.Errorf("NewClient(%q) = %+v", node, c)
		}
	}
	if c := NewClient("10.0.0.9"); c.Options.Pool != "" {
		t.Errorf("another host took hv1's settings: %+v", c)
	}
}

func TestPower(t *testing.T) {
	c, f := host(t, config.TalosContextConfig{})
	for verb, run := range map[string]func(string) error{"start": c.Start, "stop": c.Stop, "reboot": c.Restart} {
		cmd := "talosctl hypervisor " + verb + " web" + target
		f.AddResponse(cmd, "", nil)
		if err := run("web"); err != nil {
			t.Errorf("%s: %v", verb, err)
		}
		if err := run("--all"); err == nil {
			t.Errorf("%s accepted a flag as a name", verb)
		}
	}
	f.AddResponse("talosctl hypervisor start db"+target, "permission denied", errors.New("exit status 1"))
	wantError(t, c.Start("db"), "permission denied")
}

func TestCreateFromISO(t *testing.T) {
	c, f := host(t, config.TalosContextConfig{Link: "eth0", Attachment: "bridge"})
	if err := c.Create(types.CreateOpts{Name: "new", ISO: "debian.iso", Mem: "2G", Disk: "8Gi", CPU: 4, UEFI: true}); err != nil {
		t.Fatal(err)
	}
	docs := patches(f)
	if len(docs) != 1 {
		t.Fatalf("patches = %q", docs)
	}
	const want = `apiVersion: v1alpha1
kind: VirtualMachineConfig
name: new
powerState: stopped
cpu:
    count: 4
memory:
    size: 2048MiB
firmware:
    type: uefi
disks:
    - name: system
      pool: vms
      size: 8192MiB
      bootOrder: 1
      provision:
        blank: {}
    - name: install
      pool: vms
      type: cdrom
      bootOrder: 2
      provision:
        fromImage:
            library: images
            file: debian.iso
console:
    serial:
        enabled: true
    vnc:
        enabled: true
networking:
    interfaces:
        - name: net0
          link: eth0
          attachment: bridge
guest:
    agent:
        enabled: true
`
	if docs[0] != want {
		t.Errorf("document:\n%s\nwant:\n%s", docs[0], want)
	}
}

func TestCreateFromDiskImageUploadsItWithASeed(t *testing.T) {
	image := filepath.Join(t.TempDir(), "guest.qcow2")
	if err := os.WriteFile(image, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := fileDigest(image)
	if err != nil {
		t.Fatal(err)
	}
	c, f := host(t, config.TalosContextConfig{Link: "none"})
	upload := "talosctl hypervisor content-library upload images " + image + " --digest=sha256:" + digest + target
	f.AddResponse(upload, "", nil)
	opts := types.CreateOpts{Name: "new", QCOW: image, SSHPublicKey: "ssh-ed25519 AAAA", CloudInitExtra: "#cloud-config\npackages: [vim]"}
	if err := c.Create(opts); err != nil {
		t.Fatal(err)
	}
	docs := patches(f)
	if len(docs) != 1 {
		t.Fatalf("patches = %q", docs)
	}
	for _, part := range []string{"file: guest.qcow2", "size: 20480MiB", "type: bios", "#cloud-config", "ssh-ed25519 AAAA", "- vim", "local-hostname: new"} {
		if !strings.Contains(docs[0], part) {
			t.Errorf("document lacks %q:\n%s", part, docs[0])
		}
	}
	for _, part := range []string{"cdrom", "networking", "blank"} {
		if strings.Contains(docs[0], part) {
			t.Errorf("document has %q:\n%s", part, docs[0])
		}
	}

	// The same file again is reused; a different one under that name is not.
	rows := "NODE   SHA256   NAMES   SIZE\nn   sha256:" + digest + "   guest.qcow2   4 B\n"
	f.AddResponse("talosctl hypervisor content-library list images"+target, rows, nil)
	f.AddResponse(upload, "exists", errors.New("exit status 1"))
	opts.Name = "second"
	if err := c.Create(opts); err != nil {
		t.Errorf("an image already in the library: %v", err)
	}
	f.AddResponse("talosctl hypervisor content-library list images"+target, strings.Replace(rows, digest, "0000", 1), nil)
	wantError(t, c.Create(opts), "already has a different guest.qcow2")
}

// Every refusal must come before the host changes.
func TestCreateRefusals(t *testing.T) {
	link := config.TalosContextConfig{Link: "eth0"}
	for name, tc := range map[string]struct {
		options config.TalosContextConfig
		opts    types.CreateOpts
		prepare func(*shell.Fake)
		want    string
	}{
		"existing VM":    {options: link, opts: types.CreateOpts{Name: "db", ISO: "debian.iso"}, want: "already exists"},
		"flag as name":   {options: link, opts: types.CreateOpts{Name: "-x", ISO: "debian.iso"}, want: "not a VM name"},
		"no source":      {options: link, opts: types.CreateOpts{Name: "new"}, want: "exactly one"},
		"two sources":    {options: link, opts: types.CreateOpts{Name: "new", ISO: "a", QCOW: "b"}, want: "exactly one"},
		"url":            {options: link, opts: types.CreateOpts{Name: "new", ISO: "https://x/y.iso"}, want: "download the image first"},
		"import url":     {options: link, opts: types.CreateOpts{Name: "new", ImportURL: "https://x/y.img"}, want: "download the image first"},
		"container disk": {options: link, opts: types.CreateOpts{Name: "new", ContainerDisk: "quay.io/x"}, want: "no Talos equivalent"},
		"unknown image":  {options: link, opts: types.CreateOpts{Name: "new", ISO: "nope.iso"}, want: "neither a file here nor"},
		"bad size":       {options: link, opts: types.CreateOpts{Name: "new", ISO: "debian.iso", Mem: "lots"}, want: "not a size"},
		"bad seed":       {options: link, opts: types.CreateOpts{Name: "new", ISO: "debian.iso", CloudInitExtra: "- a"}, want: "not a YAML mapping"},
		"no link":        {opts: types.CreateOpts{Name: "new", ISO: "debian.iso"}, want: "talos.link"},
		"library only":   {options: link, opts: types.CreateOpts{Name: "new", ISO: LibraryPrefix + "/etc/hostname"}, want: "neither a file here nor"},
		"two pools": {options: link, opts: types.CreateOpts{Name: "new", ISO: "debian.iso"}, want: "more than one storage pool (fast, vms)",
			prepare: func(f *shell.Fake) {
				f.AddResponse("talosctl get storagepoolstatuses --output=json"+target,
					strings.Replace(ready, "%s", "vms", 1)+"\n"+strings.Replace(ready, "%s", "fast", 1), nil)
			}},
		"unreadable inventory": {options: link, opts: types.CreateOpts{Name: "new", ISO: "debian.iso"}, want: "unavailable",
			prepare: func(f *shell.Fake) {
				f.AddResponse("talosctl get virtualmachinespecs --output=json"+target, "unavailable", errors.New("exit status 1"))
			}},
		"old disks": {options: link, opts: types.CreateOpts{Name: "new", ISO: "debian.iso"}, want: "storage-pool delete vms new__system.qcow2",
			prepare: func(f *shell.Fake) {
				f.AddResponse("talosctl hypervisor storage-pool list vms"+target, "NODE   NAME   SIZE\nn   new__system.qcow2   1 GB\n", nil)
			}},
	} {
		t.Run(name, func(t *testing.T) {
			c, f := host(t, tc.options)
			if tc.prepare != nil {
				tc.prepare(f)
			}
			wantError(t, c.Create(tc.opts), tc.want)
			for _, call := range f.Calls() {
				if strings.Contains(command(call), "patch") || strings.Contains(command(call), "upload") {
					t.Errorf("the host was changed: %s", command(call))
				}
			}
		})
	}
}

func TestScale(t *testing.T) {
	c, f := host(t, config.TalosContextConfig{})
	if err := c.Scale("db", 4, "8Gi"); err != nil {
		t.Fatal(err)
	}
	const want = "apiVersion: v1alpha1\nkind: VirtualMachineConfig\nname: db\ncpu:\n    count: 4\nmemory:\n    size: 8192MiB\n"
	if docs := patches(f); len(docs) != 1 || docs[0] != want {
		t.Errorf("patches = %q", docs)
	}
	wantError(t, c.Scale("web", 4, ""), "stop it first")
	wantError(t, c.Scale("gone", 4, ""), "no VM")
	f.AddResponse("talosctl get virtualmachinestatuses --output=json"+target, strings.ReplaceAll(statusesJSON, `"running"`, `"stopped"`), nil)
	wantError(t, c.Scale("web", 4, ""), "topology")
	if docs := patches(f); len(docs) != 1 {
		t.Errorf("a refused scale changed the host: %q", docs)
	}
}

func TestDeleteKeepsAndNamesTheDisks(t *testing.T) {
	c, f := host(t, config.TalosContextConfig{})
	stop := "talosctl hypervisor stop web --graceful=false" + target
	f.AddResponse(stop, "", nil)
	notice, err := c.Delete("web")
	if err != nil {
		t.Fatal(err)
	}
	for _, volume := range []string{"web__system.qcow2", "web__install__0a84f2.img"} {
		if !strings.Contains(notice, "storage-pool delete vms "+volume) {
			t.Errorf("notice does not name %s:\n%s", volume, notice)
		}
	}
	if strings.Contains(notice, "website__") {
		t.Errorf("notice names another VM's disk:\n%s", notice)
	}
	var order []string
	for _, call := range f.Calls() {
		switch cmd := command(call); {
		case cmd == stop:
			order = append(order, "stop")
		case cmd == patchCmd:
			order = append(order, "patch")
			if call.Stdin != "apiVersion: v1alpha1\nkind: VirtualMachineConfig\nname: web\n$patch: delete\n" {
				t.Errorf("patch = %q", call.Stdin)
			}
		case strings.Contains(cmd, "storage-pool delete"):
			t.Errorf("a disk was deleted: %s", cmd)
		}
	}
	if strings.Join(order, ",") != "stop,patch" {
		t.Errorf("order = %v", order)
	}
}

func TestDeleteStopsAtTheFirstFailure(t *testing.T) {
	c, f := host(t, config.TalosContextConfig{})
	f.AddResponse("talosctl hypervisor stop web --graceful=false"+target, "denied", errors.New("exit status 1"))
	_, err := c.Delete("web")
	wantError(t, err, "denied")
	_, err = c.Delete("gone")
	wantError(t, err, "no VM")
	if docs := patches(f); len(docs) != 0 {
		t.Errorf("patches = %q", docs)
	}
}

func TestDeleteSucceedsWhenThePoolCannotBeListed(t *testing.T) {
	c, f := host(t, config.TalosContextConfig{})
	f.AddResponse("talosctl hypervisor stop db --graceful=false"+target, "", nil)
	f.AddResponse("talosctl hypervisor storage-pool list vms"+target, "gone away", errors.New("exit status 1"))
	notice, err := c.Delete("db")
	if err != nil || !strings.Contains(notice, "could not list pool vms") {
		t.Errorf("notice = %q, err = %v", notice, err)
	}
}

func TestMebibytes(t *testing.T) {
	for in, want := range map[string]string{"512M": "512MiB", "4G": "4096MiB", "8Gi": "8192MiB", "1TiB": "1048576MiB"} {
		if got, err := mebibytes(in); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0G", "4", "-1G", "1.5G", "9223372036854775807T", "4K"} {
		if got, err := mebibytes(in); err == nil {
			t.Errorf("%q accepted as %s", in, got)
		}
	}
}

func TestProbe(t *testing.T) {
	c, f := host(t, config.TalosContextConfig{Link: "eth0"})
	services := "talosctl get services --output=json" + target
	f.AddResponse(services, `{"metadata": {"id": "ext-virtqemud"}, "spec": {"running": true}}
{"metadata": {"id": "ext-virtstoraged"}, "spec": {"running": true}}`, nil)
	for _, finding := range c.Probe() {
		if !finding.OK {
			t.Errorf("%s: %s", finding.Name, finding.Detail)
		}
	}
	f.AddResponse(services, `{"metadata": {"id": "ext-virtqemud"}, "spec": {"running": true}}`, nil)
	f.AddResponse("talosctl get storagepoolstatuses --output=json"+target, "", nil)
	c.Options = config.TalosContextConfig{Library: "other"}
	found := map[string]Finding{}
	for _, finding := range c.Probe() {
		found[finding.Name] = finding
	}
	for name, want := range map[string]string{
		"Talos libvirtd extension": "ext-virtstoraged not running",
		"Talos storage pool":       "none declared",
		"Talos content library":    "other is not on this host",
		"Talos guest network":      "talos.link",
	} {
		if finding := found[name]; finding.OK || !strings.Contains(finding.Detail, want) {
			t.Errorf("%s = %+v, want a failure with %q", name, finding, want)
		}
	}
	f.AddResponse("talosctl get virtualmachinespecs --output=json"+target, "no route", errors.New("exit status 1"))
	if findings := c.Probe(); len(findings) != 1 || findings[0].OK {
		t.Errorf("an unreachable host gave %+v", findings)
	}
}

func TestStartVNC(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	tunnel, err := startVNC(exec.Command(sh, "-c",
		`echo "VNC listener ready at TCP 127.0.0.1:41234 (VM not yet attached). Connect a viewer; press Ctrl-C to stop." >&2; exec sleep 60`), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if tunnel.addr != "127.0.0.1:41234" {
		t.Errorf("addr = %q", tunnel.addr)
	}
	if err := tunnel.stop(); err != nil {
		t.Error(err)
	}
	if tunnel.cmd.ProcessState == nil {
		t.Error("talosctl outlives its viewer")
	}
	_, err = startVNC(exec.Command(sh, "-c", "echo 'rpc error: not running' >&2; exit 1"), 10*time.Second)
	wantError(t, err, "not running")
	_, err = startVNC(exec.Command(sh, "-c", "exec sleep 60"), 50*time.Millisecond)
	wantError(t, err, "in time")
}

func TestLogArgs(t *testing.T) {
	args, err := logArgs("web", 20)
	if got := strings.Join(args, " "); err != nil || got != "logs --kind=vm web --tail=20" {
		t.Errorf("args = %q, %v", got, err)
	}
}
