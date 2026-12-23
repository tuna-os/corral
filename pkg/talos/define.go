package talos

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/tuna-os/corral/pkg/types"
)

// The VirtualMachineConfig document, as far as Corral writes it.

type document struct {
	APIVersion string      `yaml:"apiVersion"`
	Kind       string      `yaml:"kind"`
	Name       string      `yaml:"name"`
	Patch      string      `yaml:"$patch,omitempty"`
	PowerState string      `yaml:"powerState,omitempty"`
	CPU        *cpu        `yaml:"cpu,omitempty"`
	Memory     *memory     `yaml:"memory,omitempty"`
	Firmware   *firmware   `yaml:"firmware,omitempty"`
	Disks      []disk      `yaml:"disks,omitempty"`
	Console    *console    `yaml:"console,omitempty"`
	Networking *networking `yaml:"networking,omitempty"`
	Guest      *guest      `yaml:"guest,omitempty"`
}

type cpu struct {
	Count int `yaml:"count"`
}
type memory struct {
	Size string `yaml:"size"`
}
type firmware struct {
	Type string `yaml:"type"`
}
type enabled struct {
	Enabled bool `yaml:"enabled"`
}
type console struct {
	Serial enabled `yaml:"serial"`
	VNC    enabled `yaml:"vnc"`
}
type disk struct {
	Name      string    `yaml:"name"`
	Pool      string    `yaml:"pool"`
	Size      string    `yaml:"size,omitempty"`
	Type      string    `yaml:"type,omitempty"`
	BootOrder int       `yaml:"bootOrder"`
	Provision provision `yaml:"provision"`
}
type provision struct {
	Blank     *struct{}  `yaml:"blank,omitempty"`
	FromImage *fromImage `yaml:"fromImage,omitempty"`
}
type fromImage struct {
	Library string `yaml:"library"`
	File    string `yaml:"file"`
}
type networking struct {
	Interfaces []nic `yaml:"interfaces"`
}
type nic struct {
	Name       string `yaml:"name"`
	Link       string `yaml:"link"`
	Attachment string `yaml:"attachment,omitempty"`
}
type guest struct {
	Agent     enabled    `yaml:"agent"`
	CloudInit *cloudInit `yaml:"cloudInit,omitempty"`
}
type cloudInit struct {
	Pool     string `yaml:"pool"`
	MetaData string `yaml:"metaData"`
	UserData string `yaml:"userData"`
}

func newDocument(name string) document {
	return document{APIVersion: "v1alpha1", Kind: "VirtualMachineConfig", Name: name}
}

// LibraryPrefix marks an image source as a file already in the content
// library, so that it is never looked up on this machine.
const LibraryPrefix = "library:"

// Create defines a VM from an installer ISO or a disk image. The guest is
// left off: its document says "stopped", and Start is a separate request.
//
// It refuses a name whose disks are still in the pool. Talos adopts a volume
// by name, so such a VM would silently boot an old guest's disk.
func (c Client) Create(opts types.CreateOpts) error {
	if err := validName(opts.Name); err != nil {
		return err
	}
	if opts.ContainerDisk != "" || opts.PVC != "" {
		return errors.New("talos: create needs an ISO or a raw or qcow2 disk image; a container disk or PVC has no Talos equivalent")
	}
	if opts.QCOW == "" {
		opts.QCOW = opts.ImportURL // the TUI's "import" field; a URL is refused below
	}
	source := opts.ISO
	if opts.QCOW != "" {
		source = opts.QCOW
	}
	if (opts.ISO == "") == (opts.QCOW == "") {
		return errors.New("talos: create needs exactly one of --iso and --qcow")
	}
	doc, err := c.define(opts)
	if err != nil {
		return err
	}

	// A patch merges into a document of the same name, so this check is what
	// stops create from rewriting an existing VM.
	specs, err := c.specs()
	if err != nil {
		return err
	}
	if _, exists := specs[opts.Name]; exists {
		return fmt.Errorf("talos: VM %q already exists on %s", opts.Name, c.Node)
	}
	pool, err := c.choose("storage pool", "storagepoolstatuses", c.Options.Pool, "pool")
	if err != nil {
		return err
	}
	leftovers, err := c.volumes(pool, opts.Name)
	if err != nil {
		return err
	}
	if len(leftovers) > 0 {
		return fmt.Errorf("talos: pool %s still holds %s from an earlier VM, and Talos would boot %q from it; "+
			"choose another name, or delete it first:\n%s",
			pool, strings.Join(leftovers, ", "), opts.Name, c.deleteCommands(pool, leftovers))
	}
	library, err := c.choose("content library", "contentlibrarystatuses", c.Options.Library, "library")
	if err != nil {
		return err
	}
	file, err := c.ensureImage(library, source)
	if err != nil {
		return err
	}

	image := provision{FromImage: &fromImage{Library: library, File: file}}
	system := &doc.Disks[0]
	system.Pool = pool
	if opts.QCOW != "" {
		system.Provision = image
	} else {
		system.Provision = provision{Blank: &struct{}{}}
		doc.Disks = append(doc.Disks, disk{Name: "install", Pool: pool, Type: "cdrom", BootOrder: 2, Provision: image})
	}
	if doc.Guest.CloudInit != nil {
		doc.Guest.CloudInit.Pool = pool
	}
	return c.patch(doc)
}

// define checks everything about a new VM that needs no host, so that a bad
// option fails before an image is uploaded.
func (c Client) define(opts types.CreateOpts) (document, error) {
	mem, err := mebibytes(orDefault(opts.Mem, "4G"))
	if err != nil {
		return document{}, err
	}
	diskSize, err := mebibytes(orDefault(opts.Disk, "20G"))
	if err != nil {
		return document{}, err
	}
	doc := newDocument(opts.Name)
	doc.PowerState = "stopped"
	doc.CPU = &cpu{Count: max(opts.CPU, 0)}
	if doc.CPU.Count == 0 {
		doc.CPU.Count = 2
	}
	doc.Memory = &memory{Size: mem}
	// BIOS is the default for the same reason as on the other backends: a
	// disk image that was installed under BIOS does not boot under UEFI.
	doc.Firmware = &firmware{Type: "bios"}
	if opts.UEFI {
		doc.Firmware.Type = "uefi"
	}
	doc.Disks = []disk{{Name: "system", Size: diskSize, BootOrder: 1}}
	doc.Console = &console{Serial: enabled{true}, VNC: enabled{true}}
	switch c.Options.Link {
	case "":
		return document{}, errors.New("talos: the context names no host link for the guest's network; " +
			"set talos.link in config.yaml (for example eth0), or \"none\" for a guest without a network")
	case "none":
	default:
		doc.Networking = &networking{Interfaces: []nic{{Name: "net0", Link: c.Options.Link, Attachment: c.Options.Attachment}}}
	}
	seed, err := newCloudInit(opts)
	if err != nil {
		return document{}, err
	}
	doc.Guest = &guest{Agent: enabled{true}, CloudInit: seed}
	return doc, nil
}

func newCloudInit(opts types.CreateOpts) (*cloudInit, error) {
	if opts.SSHPublicKey == "" && opts.CloudInitPassword == "" && opts.CloudInitExtra == "" {
		return nil, nil
	}
	data := map[string]any{}
	if opts.SSHPublicKey != "" {
		data["ssh_authorized_keys"] = []string{strings.TrimSpace(opts.SSHPublicKey)}
	}
	if opts.CloudInitPassword != "" {
		data["password"] = opts.CloudInitPassword
		data["chpasswd"] = map[string]any{"expire": false}
		data["ssh_pwauth"] = true
	}
	// The caller's own keys win over the ones above.
	if err := yaml.Unmarshal([]byte(opts.CloudInitExtra), &data); err != nil {
		return nil, fmt.Errorf("talos: cloud-init user-data is not a YAML mapping: %w", err)
	}
	user, err := yaml.Marshal(data)
	if err != nil {
		return nil, err
	}
	// cloud-init runs again only for an instance ID it has not seen.
	meta, err := yaml.Marshal(map[string]string{
		"instance-id":    fmt.Sprintf("%s-%d", opts.Name, time.Now().Unix()),
		"local-hostname": opts.Name,
	})
	if err != nil {
		return nil, err
	}
	return &cloudInit{MetaData: string(meta), UserData: "#cloud-config\n" + string(user)}, nil
}

// choose returns the configured name, or the host's only one.
func (c Client) choose(what, kind, configured, key string) (string, error) {
	if configured != "" {
		if !namePattern.MatchString(configured) {
			return "", fmt.Errorf("talos: %q is not a %s name", configured, what)
		}
		return configured, nil
	}
	found, err := get[struct{}](c, kind)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	switch len(names) {
	case 0:
		return "", fmt.Errorf("talos: %s has no %s; declare one in its machine configuration", c.Node, what)
	case 1:
		return names[0], nil
	}
	return "", fmt.Errorf("talos: %s has more than one %s (%s); set talos.%s in config.yaml", c.Node, what, strings.Join(names, ", "), key)
}

// columns splits one row of a talosctl table, whose cells are padded with at
// least three spaces and can hold single ones ("5.0 GB").
var columns = regexp.MustCompile(`\s{2,}`)

func (c Client) table(command ...string) ([][]string, error) {
	out, err := c.run(command...)
	if err != nil {
		return nil, err
	}
	var rows [][]string
	header := false
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "NODE ") {
			header = true
		} else if header && strings.TrimSpace(line) != "" {
			rows = append(rows, columns.Split(strings.TrimSpace(line), -1))
		}
	}
	if !header {
		return nil, fmt.Errorf("talosctl %s: no table in the output: %s", strings.Join(command, " "), strings.TrimSpace(string(out)))
	}
	return rows, nil
}

// volumes returns the pool's volumes that belong to a VM of this name. Talos
// names a volume VM__DISK.FORMAT, and no VM name holds an underscore.
func (c Client) volumes(pool, name string) ([]string, error) {
	rows, err := c.table("hypervisor", "storage-pool", "list", pool)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, row := range rows {
		if len(row) > 1 && strings.HasPrefix(row[1], name+"__") {
			found = append(found, row[1])
		}
	}
	return found, nil
}

func (c Client) deleteCommands(pool string, volumes []string) string {
	var lines []string
	for _, volume := range volumes {
		lines = append(lines, fmt.Sprintf("  talosctl --nodes %s hypervisor storage-pool delete %s %s", c.Node, pool, volume))
	}
	return strings.Join(lines, "\n")
}

// ensureImage returns the content library's name for source, and uploads the
// file first when it is on this machine.
func (c Client) ensureImage(library, source string) (string, error) {
	if strings.Contains(source, "://") {
		return "", fmt.Errorf("talos: %s is a URL; download the image first", source)
	}
	rows, err := c.table("hypervisor", "content-library", "list", library)
	if err != nil {
		return "", err
	}
	digests := map[string]string{} // library file name → SHA-256
	for _, row := range rows {
		if len(row) == 4 { // node, digest, names, size; an unnamed object has three
			for _, name := range strings.Split(row[2], ",") {
				digests[name] = strings.TrimPrefix(row[1], "sha256:")
			}
		}
	}
	name, inLibrary := strings.CutPrefix(source, LibraryPrefix)
	if !inLibrary {
		if info, err := os.Stat(source); err == nil && info.Mode().IsRegular() {
			return c.upload(library, source, digests)
		}
	}
	if _, ok := digests[name]; ok {
		return name, nil
	}
	return "", fmt.Errorf("talos: %q is neither a file here nor in content library %s", name, library)
}

func (c Client) upload(library, path string, digests map[string]string) (string, error) {
	path, err := filepath.Abs(path) // a leading "-" would read as a flag
	if err != nil {
		return "", err
	}
	digest, err := fileDigest(path)
	if err != nil {
		return "", err
	}
	name := filepath.Base(path)
	if existing, ok := digests[name]; ok {
		if existing == digest {
			return name, nil
		}
		// The library never overwrites a name, and other VMs may use it.
		return "", fmt.Errorf("talos: content library %s already has a different %s; rename the file", library, name)
	}
	_, err = c.run("hypervisor", "content-library", "upload", library, path, "--digest=sha256:"+digest)
	return name, err
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Scale changes CPU count and memory. Only a stopped VM is changed: Talos
// applies a new definition to a running guest by cutting its power.
func (c Client) Scale(name string, cores int, mem string) error {
	doc := newDocument(name)
	if cores > 0 {
		doc.CPU = &cpu{Count: cores}
	}
	if mem != "" {
		size, err := mebibytes(mem)
		if err != nil {
			return err
		}
		doc.Memory = &memory{Size: size}
	}
	if doc.CPU == nil && doc.Memory == nil {
		return nil
	}
	s, st, err := c.lookup(name)
	if err != nil {
		return err
	}
	if st.PowerState != "stopped" || st.Stage == "pending" {
		return fmt.Errorf("talos: %q is not stopped, and Talos applies a hardware change to a running guest by cutting its power; stop it first", name)
	}
	if t := s.CPU.Topology; doc.CPU != nil && t != nil && t.Sockets*t.Cores*t.Threads > 0 && t.Sockets*t.Cores*t.Threads != cores {
		return fmt.Errorf("talos: %q fixes its CPU topology at %d vCPUs; change cpu.topology in its VirtualMachineConfig", name, t.Sockets*t.Cores*t.Threads)
	}
	return c.patch(doc)
}

// Delete powers the VM off and removes its document. The disks stay in the
// storage pool, as Talos itself does it; the returned notice names them.
//
// The forced stop comes first because a power request outlives the document
// until the host reboots: without it, an earlier Start would boot the next VM
// that gets this name.
func (c Client) Delete(name string) (notice string, err error) {
	s, _, err := c.lookup(name)
	if err != nil {
		return "", err
	}
	if _, err := c.run("hypervisor", "stop", name, "--graceful=false"); err != nil {
		return "", err
	}
	doc := newDocument(name)
	doc.Patch = "delete"
	if err := c.patch(doc); err != nil {
		return "", err
	}
	pools := map[string]bool{}
	var kept []string
	for _, disk := range s.Disks {
		if disk.Pool == "" || pools[disk.Pool] {
			continue
		}
		pools[disk.Pool] = true
		volumes, err := c.volumes(disk.Pool, name)
		if err != nil {
			// The VM is gone; failing here would say it is not.
			kept = append(kept, fmt.Sprintf("  could not list pool %s (%v); when it is ready, run:\n  talosctl --nodes %s hypervisor storage-pool list %s", disk.Pool, err, c.Node, disk.Pool))
		} else if len(volumes) > 0 {
			kept = append(kept, c.deleteCommands(disk.Pool, volumes))
		}
	}
	if len(kept) == 0 {
		return "", nil
	}
	return fmt.Sprintf("The disks of %s stay in the storage pool. To delete them for good:\n%s", name, strings.Join(kept, "\n")), nil
}

func orDefault(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

var sizePattern = regexp.MustCompile(`(?i)^([0-9]+)(M|G|T)(i|iB)?$`)

// mebibytes turns Corral's 512M, 4G or 8Gi into the spelling Talos reads as
// binary units.
func mebibytes(value string) (string, error) {
	m := sizePattern.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return "", fmt.Errorf("talos: %q is not a size like 512M or 20G", value)
	}
	n, err := strconv.ParseUint(m[1], 10, 63)
	shift := map[string]int{"M": 0, "G": 10, "T": 20}[strings.ToUpper(m[2])]
	if err != nil || n == 0 || n > math.MaxInt64>>(20+shift) {
		return "", fmt.Errorf("talos: size %q is out of range", value)
	}
	return fmt.Sprintf("%dMiB", n<<shift), nil
}
