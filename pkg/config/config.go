package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

// Config holds corral configuration.
type Config struct {
	Default   DefaultConfig   `yaml:"default"`
	Tailscale TailscaleConfig `yaml:"tailscale"`
	Firmware  FirmwareConfig  `yaml:"firmware"`
	Web       WebConfig       `yaml:"web"`
	CT        CTConfig        `yaml:"ct"`
	Incus     IncusConfig     `yaml:"incus"`
	Kubevirt  KubevirtConfig  `yaml:"kubevirt"`
	Peers     []PeerConfig    `yaml:"peers,omitempty"`
	Libvirt   LibvirtConfig   `yaml:"libvirt"`
	Contexts  []ContextConfig `yaml:"contexts,omitempty"`
	Folders   []FolderConfig  `yaml:"folders,omitempty"`
	Plugins   PluginsConfig   `yaml:"plugins,omitempty"`
}

// PluginsConfig is the operator's standing consent for plugins.
type PluginsConfig struct {
	// AutoInstall lets Corral fetch a missing first-party plugin when a
	// command needs it, without asking. It never covers other marketplaces.
	AutoInstall bool `yaml:"autoInstall,omitempty"`
}

// PluginAutoInstall reports that consent. CORRAL_PLUGIN_AUTO_INSTALL overrides
// the config file; a value that is not a boolean counts as no consent.
func PluginAutoInstall() bool {
	if v := os.Getenv("CORRAL_PLUGIN_AUTO_INSTALL"); v != "" {
		on, _ := strconv.ParseBool(v)
		return on
	}
	cfg, err := Load("")
	return err == nil && cfg.Plugins.AutoInstall
}

func SetPluginAutoInstall(on bool) error {
	return mutate(func(cfg *Config) (*Config, error) {
		cfg.Plugins.AutoInstall = on
		return cfg, nil
	})
}

// FolderConfig is one stored folder (ADR-0008): a path and the instance
// selectors it holds. Members are the string form of types.InstanceRef rather
// than the struct, so this package stays free of domain types and pkg/folder —
// which owns the tree semantics — can import config without a cycle.
type FolderConfig struct {
	Path    string   `yaml:"path" json:"path"`
	Members []string `yaml:"members,omitempty" json:"members,omitempty"`
}

type DefaultConfig struct {
	Backend string `yaml:"backend"`
	Context string `yaml:"context,omitempty"`
}

// ContextConfig is one inventory target. All enabled contexts are aggregated
// simultaneously; the default only selects the destination for unqualified
// creates and commands.
type ContextConfig struct {
	Name    string `yaml:"name" json:"name"`
	Backend string `yaml:"backend" json:"backend"`
	Context string `yaml:"context,omitempty" json:"context,omitempty"`
	Enabled *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Proxmox carries what a PVE endpoint needs beyond its host, and is only
	// read when Backend is "proxmox". The token is a secret: prefer the
	// CORRAL_PROXMOX_TOKEN environment variable, which overrides this field, so
	// a config file that lands in a dotfiles repo does not carry cluster
	// credentials with it.
	Proxmox *ProxmoxContextConfig `yaml:"proxmox,omitempty" json:"proxmox,omitempty"`
	// Vsphere carries what a vCenter endpoint needs beyond its host, and is
	// only read when Backend is "vsphere". The password is a secret and is
	// never stored here: it comes from CORRAL_VSPHERE_PASSWORD[_<CTX>] in the
	// environment, so a config file that lands in a dotfiles repo does not
	// carry estate credentials with it.
	Vsphere *VsphereContextConfig `yaml:"vsphere,omitempty" json:"vsphere,omitempty"`
	// Xen carries what a XenServer/XCP-ng pool endpoint needs beyond its
	// host, and is only read when Backend is "xen". The password is a
	// secret and is never stored here: it comes from
	// CORRAL_XEN_PASSWORD[_<CTX>] in the environment, so a config file
	// that lands in a dotfiles repo does not carry pool credentials with it.
	Xen *XenContextConfig `yaml:"xen,omitempty" json:"xen,omitempty"`
	// Nutanix carries what a Prism Central endpoint needs beyond its VIP,
	// and is only read when Backend is "nutanix". The secret is never
	// stored here: it comes from CORRAL_NUTANIX_PASSWORD[_<CTX>] in the
	// environment, so a config file that lands in a dotfiles repo does not
	// carry cluster credentials with it.
	Nutanix *NutanixContextConfig `yaml:"nutanix,omitempty" json:"nutanix,omitempty"`
	// Talos carries what a Talos Hypervisor host needs beyond its node
	// address, and is only read when Backend is "talos". It holds no
	// secret: the client certificate stays in the talosconfig file, which
	// talosctl reads itself.
	Talos *TalosContextConfig `yaml:"talos,omitempty" json:"talos,omitempty"`
}

// TalosContextConfig is one Talos Hypervisor host's settings (ADR-0014).
type TalosContextConfig struct {
	// Talosconfig is the client configuration file; empty means talosctl's
	// own search order (TALOSCONFIG, then ~/.talos/config).
	Talosconfig string `yaml:"talosconfig,omitempty" json:"talosconfig,omitempty"`
	// TalosContext is the context inside that file; empty means its current
	// context.
	TalosContext string `yaml:"talosContext,omitempty" json:"talosContext,omitempty"`
	// Pool is the StoragePoolConfig that new disks go to. Optional when the
	// host has exactly one.
	Pool string `yaml:"pool,omitempty" json:"pool,omitempty"`
	// Library is the ContentLibraryConfig that images come from. Optional
	// when the host has exactly one.
	Library string `yaml:"library,omitempty" json:"library,omitempty"`
	// Link is the host network link a new guest attaches to, such as "eth0",
	// or "none" for a guest without a network. Corral never guesses it.
	Link string `yaml:"link,omitempty" json:"link,omitempty"`
	// Attachment is how the guest attaches to Link: "macvtap" (Talos's
	// default) or "bridge".
	Attachment string `yaml:"attachment,omitempty" json:"attachment,omitempty"`
}

// ProxmoxContextConfig is one PVE cluster's access details (ADR-0009).
type ProxmoxContextConfig struct {
	// Token is a PVE API token, "USER@REALM!TOKENID=UUID".
	Token string `yaml:"token,omitempty" json:"-"`
	// Fingerprint pins the server's own (leaf) certificate, not a CA, as a
	// SHA-256 hex digest; the host must be https. Self-signed certs
	// are the norm on PVE, and pinning trusts one specifically rather than
	// trusting anything presented.
	Fingerprint string `yaml:"fingerprint,omitempty" json:"fingerprint,omitempty"`
	// Insecure skips verification entirely — explicit, per-context, never a
	// default.
	Insecure bool `yaml:"insecure,omitempty" json:"insecure,omitempty"`
	// Node is the default node for operations that need one before the
	// inventory has resolved (creates, mostly).
	Node string `yaml:"node,omitempty" json:"node,omitempty"`
}

// VsphereContextConfig is one vCenter estate's access details (RFC-0003).
type VsphereContextConfig struct {
	// Username is the vSphere user, e.g. "administrator@vsphere.local".
	Username string `yaml:"username,omitempty" json:"username,omitempty"`
	// Fingerprint pins the server's own (leaf) certificate, not a CA, as a
	// SHA-256 hex digest; the host must be https. Self-signed
	// certs are common on vCenter, and pinning trusts one specifically
	// rather than trusting anything presented.
	Fingerprint string `yaml:"fingerprint,omitempty" json:"fingerprint,omitempty"`
	// Insecure skips verification entirely — explicit, per-context, never a
	// default.
	Insecure bool `yaml:"insecure,omitempty" json:"insecure,omitempty"`
}

// XenContextConfig is one XenServer/XCP-ng pool's access details (RFC-0003).
type XenContextConfig struct {
	// Username is the XenAPI user, usually "root".
	Username string `yaml:"username,omitempty" json:"username,omitempty"`
	// Fingerprint pins the server's own (leaf) certificate, not a CA, as a
	// SHA-256 hex digest; the host must be https. Self-signed
	// certs are the norm on XenServer, and pinning trusts one specifically
	// rather than trusting anything presented.
	Fingerprint string `yaml:"fingerprint,omitempty" json:"fingerprint,omitempty"`
	// Insecure skips verification entirely — explicit, per-context, never a
	// default.
	Insecure bool `yaml:"insecure,omitempty" json:"insecure,omitempty"`
}

// NutanixContextConfig is one Prism Central endpoint's access details (RFC-0003).
type NutanixContextConfig struct {
	// Username is the Prism Central user, usually "admin".
	Username string `yaml:"username,omitempty" json:"username,omitempty"`
	// Fingerprint pins the server's own (leaf) certificate, not a CA, as a
	// SHA-256 hex digest; the host must be https. Self-signed
	// certs are the norm on Prism Central, and pinning trusts one
	// specifically rather than trusting anything presented.
	Fingerprint string `yaml:"fingerprint,omitempty" json:"fingerprint,omitempty"`
	// Insecure skips verification entirely — explicit, per-context, never a
	// default.
	Insecure bool `yaml:"insecure,omitempty" json:"insecure,omitempty"`
	// APIVersion selects the v4 version string (default "v4.0").
	// Availability varies by PC build, so this stays configurable.
	APIVersion string `yaml:"apiVersion,omitempty" json:"apiVersion,omitempty"`
}

func (c ContextConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

func Contexts() []ContextConfig {
	cfg, err := Load("")
	if err != nil {
		return []ContextConfig{{Name: "local", Backend: "qemu"}}
	}
	out := []ContextConfig{{Name: "local", Backend: "qemu"}}
	seen := map[string]bool{"qemu\x00": true}
	for _, c := range cfg.Contexts {
		if !c.IsEnabled() || c.Name == "" || c.Backend == "" {
			continue
		}
		key := c.Backend + "\x00" + c.Context
		if !seen[key] {
			out, seen[key] = append(out, c), true
		}
	}
	// Legacy single-context settings remain visible until explicitly migrated,
	// but an empty config must not invent three remote targets. Selecting a
	// backend is also an explicit opt-in and preserves the old workflow.
	var legacy []ContextConfig
	// The active kubeconfig context has always been Corral's cluster target and
	// remains discoverable without explicit migration — but only when there is
	// a kubeconfig to act on. A qemu-only or Incus-only host must not be handed
	// a kubevirt target it can never reach, because every consumer of this list
	// (fleet.List, doctor, the web dashboard) then reports a permanent failure
	// for a backend the user never asked for. Incus/libvirt have no equivalent
	// ubiquitous client default, so those require opt-in below.
	if cfg.Kubevirt.Context != "" || cfg.Default.Backend == "kubevirt" ||
		os.Getenv("CORRAL_KUBE_CONTEXT") != "" || forceKubevirt.Load() || KubeconfigPresent() {
		legacy = append(legacy, ContextConfig{Name: "kubevirt", Backend: "kubevirt", Context: KubeContext()})
	}
	if cfg.Incus.Remote != "" || cfg.Default.Backend == "incus" || os.Getenv("CORRAL_INCUS_REMOTE") != "" {
		legacy = append(legacy, ContextConfig{Name: "incus", Backend: "incus", Context: IncusRemote()})
	}
	if cfg.Libvirt.URI != "" || cfg.Default.Backend == "libvirt" {
		legacy = append(legacy, ContextConfig{Name: "libvirt", Backend: "libvirt", Context: LibvirtURI()})
	}
	for _, c := range legacy {
		key := c.Backend + "\x00" + c.Context
		if !seen[key] {
			out, seen[key] = append(out, c), true
		}
	}
	return out
}

func FindContext(name string) (ContextConfig, bool) {
	for _, c := range Contexts() {
		if c.Name == name {
			return c, true
		}
	}
	return ContextConfig{}, false
}

// HasBackend reports whether any configured context uses the given backend.
// Callers use this to decide whether a backend's features are worth surfacing
// at all — e.g. the web dashboard only nags about connecting a KubeVirt
// cluster when kubevirt is actually a configured target, not for a host that
// only ever runs local QEMU/Incus/libvirt VMs.
func HasBackend(backend string) bool {
	for _, c := range Contexts() {
		if c.Backend == backend {
			return true
		}
	}
	return false
}

func AddContext(c ContextConfig) error {
	if c.Name == "" || c.Backend == "" {
		return fmt.Errorf("context name and backend are required")
	}
	if c.Backend == "qemu" && c.Context != "" {
		return fmt.Errorf("qemu is local and does not take a context")
	}
	switch c.Backend {
	// virtualbox is local-only: Context is just a label, and there is no
	// secret block — remote management via vboxwebsrv is out of scope.
	// vsphere is remote-only: Context is the vCenter host, and the secret
	// (password) lives in the environment, never in this block.
	// xen is remote-only: Context is the pool master host, and the secret
	// (password) lives in the environment, never in this block.
	// proxmox is remote-only: Context is the PVE host, and the secret (API
	// token) lives in the environment, never in this block.
	// nutanix is remote-only: Context is the Prism Central VIP, and the
	// secret (password or API key) lives in the environment, never here.
	// talos is remote-only: Context is the node address of one hypervisor
	// host, and the client certificate lives in the talosconfig file.
	case "qemu", "kubevirt", "incus", "libvirt", "proxmox", "virtualbox", "vsphere", "xen", "nutanix", "talos":
	default:
		return fmt.Errorf("unsupported backend %q", c.Backend)
	}
	return mutate(func(cfg *Config) (*Config, error) {
		for i := range cfg.Contexts {
			if cfg.Contexts[i].Name == c.Name {
				cfg.Contexts[i] = c
				return cfg, nil
			}
		}
		cfg.Contexts = append(cfg.Contexts, c)
		return cfg, nil
	})
}

func RemoveContext(name string) error {
	if name == "local" {
		return fmt.Errorf("the local qemu context cannot be removed")
	}
	return mutate(func(cfg *Config) (*Config, error) {
		out := cfg.Contexts[:0]
		for _, c := range cfg.Contexts {
			if c.Name != name {
				out = append(out, c)
			}
		}
		cfg.Contexts = out
		if cfg.Default.Context == name {
			cfg.Default.Context = ""
		}
		return cfg, nil
	})
}

// Folders returns the stored folder tree, empty when none is configured.
func Folders() []FolderConfig {
	cfg, err := Load(DefaultPath())
	if err != nil {
		return nil
	}
	return cfg.Folders
}

// SetFolders replaces the stored folder tree. The whole document is written at
// once because a folder move rewrites many paths, and a per-folder API would
// leave the tree half-moved if a write failed midway.
func SetFolders(folders []FolderConfig) error {
	return mutate(func(cfg *Config) (*Config, error) {
		cfg.Folders = folders
		return cfg, nil
	})
}

func SetDefaultContext(name string) error {
	c, ok := FindContext(name)
	if !ok {
		return fmt.Errorf("unknown context %q", name)
	}
	return mutate(func(cfg *Config) (*Config, error) {
		cfg.Default.Backend, cfg.Default.Context = c.Backend, c.Name
		return cfg, nil
	})
}

func DefaultContext() ContextConfig {
	if cfg, err := Load(""); err == nil && cfg.Default.Context != "" {
		if c, ok := FindContext(cfg.Default.Context); ok {
			return c
		}
	}
	b := DefaultBackend()
	for _, c := range Contexts() {
		if c.Backend == b {
			return c
		}
	}
	return ContextConfig{Name: "local", Backend: "qemu"}
}

// DefaultBackend returns the backend used by unqualified create commands.
// Explicit command flags always take precedence.
func DefaultBackend() string {
	if v := os.Getenv("CORRAL_DEFAULT_BACKEND"); v != "" {
		return v
	}
	if cfg, err := Load(""); err == nil && cfg.Default.Backend != "" {
		return cfg.Default.Backend
	}
	return "qemu"
}

func SetDefaultBackend(backend string) error {
	switch backend {
	case "qemu", "kubevirt", "incus", "libvirt", "virtualbox", "vsphere", "xen", "nutanix", "talos":
	default:
		return fmt.Errorf("unsupported backend %q (want qemu, kubevirt, incus, libvirt, virtualbox, vsphere, xen, nutanix, or talos)", backend)
	}
	return mutate(func(cfg *Config) (*Config, error) {
		cfg.Default.Backend = backend
		return cfg, nil
	})
}

// IncusConfig holds the default Incus remote. It is intentionally separate
// from the Incus CLI's active remote: Corral never calls `incus remote switch`.
type IncusConfig struct {
	Remote string `yaml:"remote"`
}
type KubevirtConfig struct {
	Context string `yaml:"context"`
}
type LibvirtConfig struct {
	URI string `yaml:"uri"`
}

// LibvirtURI returns Corral's default libvirt connection URI.
// Precedence is CORRAL_LIBVIRT_URI, the URI of the libvirt context selected
// with `corral context use`, config.yaml's libvirt.uri, then qemu:///system.
func LibvirtURI() string {
	if v := os.Getenv("CORRAL_LIBVIRT_URI"); v != "" {
		return v
	}
	cfg, err := Load("")
	if err != nil {
		return "qemu:///system"
	}
	if target, ok := defaultTarget(cfg, "libvirt"); ok {
		return target
	}
	if cfg.Libvirt.URI != "" {
		return cfg.Libvirt.URI
	}
	return "qemu:///system"
}

// defaultTarget returns the backend-specific target (Incus remote, libvirt
// URI, kubeconfig context) of the context `corral context use` selected, when
// that context belongs to backend. It reads cfg.Contexts directly rather than
// FindContext: Contexts() synthesizes legacy entries by calling the accessors
// that call this, and going through it would recurse.
func defaultTarget(cfg *Config, backend string) (string, bool) {
	if cfg.Default.Context == "" {
		return "", false
	}
	for _, c := range cfg.Contexts {
		if c.Name == cfg.Default.Context && c.Backend == backend && c.IsEnabled() && c.Context != "" {
			return c.Context, true
		}
	}
	return "", false
}

func SetLibvirtURI(uri string) error {
	return mutate(func(cfg *Config) (*Config, error) {
		cfg.Libvirt.URI = uri
		return cfg, nil
	})
}

type PeerConfig struct {
	Name  string `yaml:"name" json:"name"`
	URL   string `yaml:"url" json:"url"`
	Token string `yaml:"token,omitempty" json:"-"`
}

func Peers() []PeerConfig {
	cfg, err := Load("")
	if err != nil {
		return nil
	}
	return cfg.Peers
}
func SetPeer(name, rawURL string) error {
	return SetPeerWithToken(name, rawURL, "")
}
func SetPeerWithToken(name, rawURL, token string) error {
	if name == "" || rawURL == "" {
		return fmt.Errorf("peer name and URL are required")
	}
	return mutate(func(cfg *Config) (*Config, error) {
		found := false
		for i := range cfg.Peers {
			if cfg.Peers[i].Name == name {
				cfg.Peers[i].URL = strings.TrimRight(rawURL, "/")
				if token != "" {
					cfg.Peers[i].Token = token
				}
				found = true
			}
		}
		if !found {
			cfg.Peers = append(cfg.Peers, PeerConfig{Name: name, URL: strings.TrimRight(rawURL, "/"), Token: token})
		}
		return cfg, nil
	})
}
func RemovePeer(name string) error {
	return mutate(func(cfg *Config) (*Config, error) {
		out := cfg.Peers[:0]
		for _, p := range cfg.Peers {
			if p.Name != name {
				out = append(out, p)
			}
		}
		cfg.Peers = out
		return cfg, nil
	})
}

// forceKubevirt makes Contexts offer the kubevirt target unconditionally.
var forceKubevirt atomic.Bool

// SetForceKubevirtContext declares that this process can reach a KubeVirt
// cluster whatever the filesystem says. Demo mode is the caller: it replaces
// every command runner with an in-memory cluster, so kubeconfig presence tells
// us nothing about reachability, and without this the demo fleet would be empty
// on a machine that has never run kubectl. Takes a value rather than latching,
// so tests that enable demo mode can put the process back as they found it.
func SetForceKubevirtContext(on bool) { forceKubevirt.Store(on) }

// KubeconfigPresent reports whether a kubeconfig this host can actually read
// exists — KUBECONFIG naming at least one readable file, or ~/.kube/config.
// It is the "does this machine talk to a cluster at all" test; it says nothing
// about whether that cluster is up or has KubeVirt installed.
func KubeconfigPresent() bool {
	if v := os.Getenv("KUBECONFIG"); v != "" {
		for _, p := range filepath.SplitList(v) {
			if p == "" {
				continue
			}
			if _, err := os.Stat(p); err == nil {
				return true
			}
		}
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(home, ".kube", "config"))
	return err == nil
}

// KubeContext returns Corral's default kubeconfig context ("" means the
// kubeconfig's current context). Precedence is CORRAL_KUBE_CONTEXT, the
// context of the kubevirt context selected with `corral context use`, then
// config.yaml's kubevirt.context.
func KubeContext() string {
	if v := os.Getenv("CORRAL_KUBE_CONTEXT"); v != "" {
		return v
	}
	if cfg, err := Load(""); err == nil {
		if target, ok := defaultTarget(cfg, "kubevirt"); ok {
			return target
		}
		return cfg.Kubevirt.Context
	}
	return ""
}
func SetKubeContext(context string) error {
	return mutate(func(cfg *Config) (*Config, error) {
		cfg.Kubevirt.Context = context
		return cfg, nil
	})
}

// CTConfig holds Container defaults.
type CTConfig struct {
	Backend string `yaml:"backend"` // "kubevirt", "incus", or "qemu" — auto-detected on first use
}

// WebConfig holds web UI theme and branding overrides.
type WebConfig struct {
	Accent        string `yaml:"accent"`
	Accent2       string `yaml:"accent_2"`
	BrandTitle    string `yaml:"brand_title"`
	BrandEmoji    string `yaml:"brand_emoji"`
	BrandSubtitle string `yaml:"brand_subtitle"`
	CustomCSS     string `yaml:"custom_css"`
}

// FirmwareConfig holds firmware boot defaults.
type FirmwareConfig struct {
	Default string `yaml:"default"` // "uefi" (default) or "bios"
}

// TailscaleConfig holds Tailscale-specific settings.
type TailscaleConfig struct {
	AuthKey string `yaml:"auth_key"`
	// Expose makes every new VM a tailnet device automatically: corral
	// deploys the proxy Service (tailscale operator annotations) for
	// SSH/VNC/RDP on create — no agent needed inside the guest.
	Expose bool `yaml:"expose"`
	// Tags applied to exposed VM devices, e.g. "tag:corral-vm".
	Tags string `yaml:"tags"`
}

// ConfigDir returns the directory containing config.yaml.
// If XDG_CONFIG_HOME is set, it returns $XDG_CONFIG_HOME/corral.
// Otherwise it defaults to ~/.config/corral. It returns "" when the home
// directory is unknown; LocateConfigDir reports why.
func ConfigDir() string {
	dir, _ := LocateConfigDir()
	return dir
}

// LocateConfigDir is ConfigDir with the failure reported. There is no
// fallback when XDG_CONFIG_HOME is unset and the home directory is unknown:
// the only other place is the shared temp directory, where another local
// user can create the directory first and choose the configuration Corral
// reads.
func LocateConfigDir() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "corral"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate the config directory: %w; set XDG_CONFIG_HOME to name one", err)
	}
	return filepath.Join(home, ".config", "corral"), nil
}

// DefaultPath returns the default config file path, or "" when ConfigDir
// does.
func DefaultPath() string {
	dir := ConfigDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "config.yaml")
}

// Load reads the config file from path. Returns empty config if file doesn't
// exist. An empty path, or a path equal to DefaultPath(), is served from an
// in-process byte cache (store.go) that is revalidated with a stat on every
// call, so it only skips the read and parse when the file is unchanged; the
// returned *Config is always a fresh, independent value, never shared with
// another caller. Any other explicit path is always read straight from disk.
func Load(path string) (*Config, error) {
	if path == "" || path == DefaultPath() {
		return store.loadDefault()
	}
	return loadFromDisk(path)
}

// loadFromDisk always reads path fresh, bypassing the cache.
func loadFromDisk(path string) (*Config, error) {
	data, _, err := readFileTolerant(path)
	if err != nil {
		return nil, err
	}
	return unmarshalConfig(data)
}

// AuthKey returns the Tailscale auth key from config or the TS_AUTHKEY env var.
func AuthKey() string {
	// Check env var first
	if key := os.Getenv("TS_AUTHKEY"); key != "" {
		return key
	}
	// Fall back to config file
	cfg, err := Load("")
	if err == nil && cfg.Tailscale.AuthKey != "" {
		return cfg.Tailscale.AuthKey
	}
	return ""
}

// TailnetExpose reports whether new VMs should be exposed on the tailnet by
// default (CORRAL_TAILNET_EXPOSE=true/1 or tailscale.expose in config.yaml).
func TailnetExpose() bool {
	if v := os.Getenv("CORRAL_TAILNET_EXPOSE"); v != "" {
		return v == "1" || v == "true" || v == "yes"
	}
	cfg, err := Load("")
	return err == nil && cfg.Tailscale.Expose
}

// TailnetTags returns the device tags for exposed VMs
// (CORRAL_TAILNET_TAGS or tailscale.tags in config.yaml).
func TailnetTags() string {
	if v := os.Getenv("CORRAL_TAILNET_TAGS"); v != "" {
		return v
	}
	if cfg, err := Load(""); err == nil {
		return cfg.Tailscale.Tags
	}
	return ""
}

// DefaultFirmware returns the firmware boot default ("uefi" by default, or CORRAL_FIRMWARE_DEFAULT / firmware.default).
func DefaultFirmware() string {
	if v := os.Getenv("CORRAL_FIRMWARE_DEFAULT"); v != "" {
		return v
	}
	if cfg, err := Load(""); err == nil && cfg.Firmware.Default != "" {
		return cfg.Firmware.Default
	}
	return "uefi"
}

// CTBackend returns the default CT backend: config file → auto-detect → save.
// Probes: kubevirt (kubectl + cluster) → incus → qemu. Persists the result
// so subsequent corral ct create calls default to the same backend.
func CTBackend() string {
	// Env override.
	if v := os.Getenv("CORRAL_CT_BACKEND"); v != "" {
		return v
	}
	// Config file.
	cfg, err := Load("")
	if err == nil && cfg.CT.Backend != "" {
		return cfg.CT.Backend
	}
	// Auto-detect.
	backend := detectCTBackend()
	// Persist for next time. Best-effort: a failed detect (err != nil above)
	// already returned before reaching here, so this only guards a failed
	// mutate save, which just means the next call re-detects.
	_ = mutate(func(cfg *Config) (*Config, error) {
		cfg.CT.Backend = backend
		return cfg, nil
	})
	return backend
}

// IncusRemote returns Corral's default Incus remote.
// Precedence is CORRAL_INCUS_REMOTE, the remote of the Incus context selected
// with `corral context use`, config.yaml's incus.remote, then "local".
func IncusRemote() string {
	if v := os.Getenv("CORRAL_INCUS_REMOTE"); v != "" {
		return v
	}
	cfg, err := Load("")
	if err != nil {
		return "local"
	}
	if target, ok := defaultTarget(cfg, "incus"); ok {
		return target
	}
	if cfg.Incus.Remote != "" {
		return cfg.Incus.Remote
	}
	return "local"
}

// SetIncusRemote persists Corral's default without changing Incus CLI state.
func SetIncusRemote(remote string) error {
	return mutate(func(cfg *Config) (*Config, error) {
		cfg.Incus.Remote = remote
		return cfg, nil
	})
}

// Save writes config.yaml with private permissions and updates the
// in-process cache (store.go) to match the bytes just written.
//
// Save takes the store's locks for the duration of the write. Prefer mutate
// (store.go) over a bare Load("")+Save pair in a new helper: mutate holds
// the locks across the whole load-modify-save span, which is what actually
// prevents two concurrent writers from losing one of their changes; calling
// Save alone only makes the write itself atomic on disk.
func Save(cfg *Config) error {
	return withLock(func() error { return store.saveLocked(cfg) })
}

func detectCTBackend() string {
	// kubevirt: kubectl is configured and can reach a cluster.
	if _, err := exec.LookPath("kubectl"); err == nil {
		// Quick check: can we list nodes?
		cmd := exec.Command("kubectl", "get", "nodes", "--request-timeout=2s")
		if cmd.Run() == nil {
			return "kubevirt"
		}
	}
	// incus: daemon socket is active.
	if _, err := os.Stat("/var/lib/incus/unix.socket"); err == nil {
		return "incus"
	}
	if _, err := exec.LookPath("incus"); err == nil {
		cmd := exec.Command("incus", "info")
		if cmd.Run() == nil {
			return "incus"
		}
	}
	// Fallback: local QEMU (always returns something).
	return "qemu"
}
