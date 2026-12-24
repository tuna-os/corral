// Package libvirt manages local or remote libvirt domains through virsh.
package libvirt

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

var runner shell.Runner = shell.Real{}

func SetRunner(r shell.Runner) { runner = r }

type Client struct {
	URI string
	ctx context.Context // request context for command logs; nil outside a request
}

func NewClient(uri string) Client {
	if uri == "" {
		uri = config.LibvirtURI()
	}
	return Client{URI: uri}
}

// WithContext returns c with its commands bound to ctx, so their log records
// carry the request ID that ctx carries.
func (c Client) WithContext(ctx context.Context) Client {
	c.ctx = ctx
	return c
}

func (c Client) runner() shell.Runner {
	if c.ctx == nil {
		return runner
	}
	return shell.Bind(c.ctx, runner)
}

func (c Client) run(args ...string) ([]byte, error) {
	return c.runner().Run("virsh", append([]string{"-c", c.URI}, args...)...)
}

// DumpXML returns a domain's definition, which is where libvirt records the
// facts no listing carries — firmware above all.
func (c Client) DumpXML(name string) ([]byte, error) { return c.run("dumpxml", name) }

func (c Client) List() ([]types.VM, error) {
	out, err := c.run("list", "--all", "--name")
	if err != nil {
		return nil, fmt.Errorf("libvirt list: %w", err)
	}
	var vms []types.VM
	for _, line := range strings.Split(string(out), "\n") {
		// One name per line. A domain name may hold spaces: "Windows 11" is one
		// domain, not two.
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		state, _ := c.run("domstate", name)
		info, _ := c.run("dominfo", name)
		running := strings.Contains(strings.ToLower(string(state)), "running")
		vm := types.VM{Name: name, Backend: "libvirt", Namespace: "libvirt", Context: c.URI, Node: c.URI, Status: strings.TrimSpace(string(state)), Running: running, Ready: running}
		for _, line := range strings.Split(string(info), "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			switch strings.TrimSpace(k) {
			case "CPU(s)":
				vm.CPU, _ = strconv.Atoi(v)
			case "Max memory":
				vm.Mem = v
			}
		}
		vm.SetIdentity()
		vms = append(vms, vm)
	}
	return vms, nil
}
func (c Client) Exists(name string) bool { _, err := c.run("dominfo", name); return err == nil }
func (c Client) Start(name string) error { _, err := c.run("start", name); return err }

// Restart is `virsh reboot`: an ACPI reboot request to the guest, which is
// libvirt's own mechanism and preserves the guest's shutdown ordering. It needs
// the guest to be listening for ACPI — a guest that ignores it stays up, which
// is the honest outcome and not something to paper over with a destroy.
func (c Client) Restart(name string) error { _, err := c.run("reboot", name); return err }

// Pause and Resume are virsh suspend/resume: the domain's vCPUs stop, its
// memory stays allocated, and resume continues from that exact point. Distinct
// from destroy/start, which is a reboot.
func (c Client) Pause(name string) error  { _, err := c.run("suspend", name); return err }
func (c Client) Resume(name string) error { _, err := c.run("resume", name); return err }
func (c Client) Stop(name string) error   { _, err := c.run("shutdown", name); return err }

// Delete removes the domain and its disks. It names the disks to remove:
// `--remove-all-storage` also takes the ISO in the domain's CD drive, which
// other domains can be using. The disks are read first, so a domain that
// cannot be read is not powered off.
func (c Client) Delete(name string) error {
	disks, err := c.Disks(name)
	if err != nil {
		return err
	}
	_, _ = c.run("destroy", name)
	args := []string{"undefine", name, "--nvram"}
	if len(disks) > 0 {
		args = append(args, "--storage", strings.Join(disks, ","))
	}
	if out, err := c.run(args...); err != nil {
		return fmt.Errorf("virsh undefine: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Disks returns the target names (vda, sdb) of the domain's disks, in the
// order libvirt lists them. CD and floppy drives are not disks.
func (c Client) Disks(name string) ([]string, error) {
	out, err := c.run("domblklist", name, "--details")
	if err != nil {
		return nil, fmt.Errorf("virsh domblklist: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var disks []string
	for _, line := range strings.Split(string(out), "\n") {
		// Type Device Target Source; the source may hold spaces.
		if fields := strings.Fields(line); len(fields) >= 4 && fields[1] == "disk" {
			disks = append(disks, fields[2])
		}
	}
	return disks, nil
}
func (c Client) Info(name string) ([]byte, error) { return c.run("dominfo", name) }
func (c Client) SSH(name, command string) error {
	return fmt.Errorf("libvirt domain %q has no discovered SSH address; configure guest networking and use ssh directly", name)
}
func (c Client) Viewer(name string) error {
	cmd := exec.Command("virt-viewer", "--connect", c.URI, name)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// DialVNC opens the domain's advertised VNC display. For qemu+ssh libvirt
// URIs, loopback display addresses live on the hypervisor, so the connection
// is carried through ssh -W instead of assuming this host can reach it.
func (c Client) DialVNC(name string) (io.ReadWriteCloser, error) {
	out, err := c.run("domdisplay", name, "--type", "vnc")
	if err != nil {
		return nil, fmt.Errorf("libvirt display: %w", err)
	}
	display, err := url.Parse(strings.TrimSpace(string(out)))
	if err != nil || display.Scheme != "vnc" || display.Host == "" {
		return nil, fmt.Errorf("domain %q does not advertise a VNC display", name)
	}
	host, port := display.Hostname(), display.Port()
	if port == "" {
		port = "5900"
	}
	addr := net.JoinHostPort(host, port)
	libvirtURI, _ := url.Parse(c.URI)
	if strings.Contains(libvirtURI.Scheme, "+ssh") && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return dialDisplay(libvirtURI, addr)
	}
	return dialDisplay(nil, addr)
}

// dialDisplay opens the byte stream to a VNC display: directly, or through
// ssh -W when the display lives on a remote hypervisor. A variable so tests
// can assert DialVNC's address computation without sockets or an sshd.
var dialDisplay = func(ssh *url.URL, addr string) (io.ReadWriteCloser, error) {
	if ssh != nil {
		return dialSSHStream(ssh.User, ssh.Hostname(), addr)
	}
	return net.Dial("tcp", addr)
}

type commandStream struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser
	cmd    *exec.Cmd
}

func (s *commandStream) Read(p []byte) (int, error)  { return s.stdout.Read(p) }
func (s *commandStream) Write(p []byte) (int, error) { return s.stdin.Write(p) }
func (s *commandStream) Close() error {
	_ = s.stdin.Close()
	_ = s.stdout.Close()
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	return s.cmd.Wait()
}
func dialSSHStream(user *url.Userinfo, host, destination string) (io.ReadWriteCloser, error) {
	if host == "" {
		return nil, fmt.Errorf("libvirt SSH URI has no host")
	}
	target := host
	if user != nil && user.Username() != "" {
		target = user.Username() + "@" + host
	}
	cmd := exec.Command("ssh", "-T", "-W", destination, target)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		stdin.Close()
		stdout.Close()
		return nil, err
	}
	return &commandStream{stdin: stdin, stdout: stdout, cmd: cmd}, nil
}
func (c Client) Create(opts types.CreateOpts) error {
	cpu := opts.CPU
	if cpu < 1 {
		cpu = 2
	}
	args := []string{"--connect", c.URI, "--name", opts.Name, "--vcpus", strconv.Itoa(cpu), "--memory", memoryMiB(opts.Mem), "--noautoconsole"}
	if opts.QCOW != "" {
		// virt-install splits the --disk value on commas and unquotes it, so a
		// path with these characters would become other disk options.
		if strings.ContainsAny(opts.QCOW, ",\"'\\") {
			return fmt.Errorf("disk image path %q has a comma, a quote or a backslash; rename the file", opts.QCOW)
		}
		format, err := c.imageFormat(opts.QCOW)
		if err != nil {
			return err
		}
		// driver.type and not format: for an existing image virt-install
		// ignores format when libvirt detected another one.
		args = append(args, "--import", "--disk", "path="+opts.QCOW+",driver.type="+format)
	} else if opts.ISO != "" {
		disk := strings.TrimSuffix(opts.Disk, "G")
		if disk == "" {
			disk = "20"
		}
		if _, err := strconv.ParseUint(disk, 10, 32); err != nil {
			return fmt.Errorf("disk size %q is not a whole number of GiB, for example 20G", opts.Disk)
		}
		args = append(args, "--cdrom", opts.ISO, "--disk", "size="+disk)
	} else {
		return fmt.Errorf("libvirt create needs --iso or --qcow")
	}
	// Routed through the package runner (not os/exec directly) so tests can
	// assert the virt-install argv with shell.Fake; Real.Run is
	// exec.Command(...).CombinedOutput(), so production behavior is unchanged.
	out, err := c.runner().Run("virt-install", args...)
	if err != nil {
		return fmt.Errorf("virt-install: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// imageFormat returns the format of the disk image at path, which the domain
// then uses instead of a guess. It refuses an image that names another file (a
// backing file or an external data file), because the guest would read that
// file of the hypervisor.
//
// qemu-img reads the image when it is on this host and readable. Otherwise the
// libvirt daemon answers, for an image in one of its storage pools: that is the
// case for a remote hypervisor and for files only the daemon can read.
func (c Client) imageFormat(path string) (string, error) {
	if c.localDaemon() {
		img := "qemu-img"
		if bin, err := c.runner().LookPath(img); err == nil {
			img = bin
		}
		if out, err := c.runner().Run(img, "info", "--output=json", path); err == nil {
			return qemu.RefuseLinkedImage(path, out)
		}
	}
	out, err := c.run("vol-dumpxml", "--vol", path)
	if err != nil {
		return "", fmt.Errorf("cannot inspect disk image %s: qemu-img cannot read it here and it is in no storage pool of %s; "+
			"make a pool for its directory (virsh pool-create-as NAME dir --target DIR) and try again: %s",
			path, c.URI, strings.TrimSpace(string(out)))
	}
	return volumeFormat(path, out)
}

// localDaemon reports whether the connection is to a daemon on this host, so
// that a path here and a path there are the same file.
func (c Client) localDaemon() bool {
	return c.URI == "" || strings.HasPrefix(c.URI, "qemu:///")
}

// volumeFormat reads the format of a volume from `virsh vol-dumpxml`, with the
// same rules as qemu.RefuseLinkedImage.
func volumeFormat(path string, doc []byte) (string, error) {
	var vol struct {
		Target struct {
			Format struct {
				Type string `xml:"type,attr"`
			} `xml:"format"`
			DataFile *struct{} `xml:"features>data_file"`
		} `xml:"target"`
		BackingStore *struct {
			Path string `xml:"path"`
		} `xml:"backingStore"`
		DataStore *struct{} `xml:"dataStore"`
	}
	if err := xml.Unmarshal(doc, &vol); err != nil {
		return "", fmt.Errorf("reading the volume of %s: %w", path, err)
	}
	if vol.BackingStore != nil && vol.BackingStore.Path != "" {
		return "", fmt.Errorf("disk image %s has a backing file; flatten it first", path)
	}
	if vol.DataStore != nil || vol.Target.DataFile != nil {
		return "", fmt.Errorf("disk image %s has an external data file; flatten it first", path)
	}
	switch vol.Target.Format.Type {
	case "qcow2", "raw":
		return vol.Target.Format.Type, nil
	}
	return "", fmt.Errorf("disk image %s is %q; convert it to qcow2 or raw first", path, vol.Target.Format.Type)
}

func memoryMiB(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "4096"
	}
	if strings.HasSuffix(s, "G") {
		n, _ := strconv.Atoi(strings.TrimSuffix(s, "G"))
		return strconv.Itoa(n * 1024)
	}
	return strings.TrimSuffix(s, "M")
}

// Metrics reports a domain's live CPU and memory usage from virsh domstats.
//
// cpu.time is cumulative nanoseconds, so CPU is sampled twice a known interval
// apart and reported as a rate — a single reading would be lifetime CPU time
// presented as though it were current usage.
//
// Memory is balloon.rss, the host-side resident size of the QEMU process,
// which is what the host is actually spending. balloon.current is what the
// guest was *given* and stays flat at its configured size, so it looks like a
// working metric while telling you nothing.
func (c Client) Metrics(name string) (map[string]string, error) {
	res := map[string]string{"cpu": "", "mem": ""}

	first, err := c.domStats(name)
	if err != nil {
		return res, err
	}
	if rss, ok := first["balloon.rss"]; ok && rss > 0 {
		res["mem"] = humanBytes(rss * 1024) // domstats reports KiB
	}
	cpuFirst, ok := first["cpu.time"]
	if !ok {
		return res, nil
	}

	time.Sleep(cpuSampleInterval)
	second, err := c.domStats(name)
	if err != nil {
		return res, nil // memory already read; a failed second sample is not fatal
	}
	cpuSecond, ok := second["cpu.time"]
	if !ok || cpuSecond < cpuFirst {
		return res, nil
	}
	percent := float64(cpuSecond-cpuFirst) / float64(cpuSampleInterval.Nanoseconds()) * 100
	res["cpu"] = fmt.Sprintf("%.0f%%", percent)
	return res, nil
}

// cpuSampleInterval is the gap between the two cpu.time readings. Long enough
// to be stable against scheduler jitter, short enough that a polling fleet view
// does not feel it.
var cpuSampleInterval = 200 * time.Millisecond

// domStats parses `virsh domstats --raw` output: "  name=value" lines under a
// "Domain: 'x'" header. Only the numeric fields are kept, which is all the
// caller wants.
func (c Client) domStats(name string) (map[string]int64, error) {
	out, err := c.run("domstats", name, "--cpu-total", "--balloon", "--raw")
	if err != nil {
		return nil, fmt.Errorf("virsh domstats %s: %w", name, err)
	}
	stats := map[string]int64{}
	for _, line := range strings.Split(string(out), "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil {
			stats[strings.TrimSpace(key)] = n
		}
	}
	return stats, nil
}

func humanBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1fGi", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0fMi", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%dKi", b/1024)
}
