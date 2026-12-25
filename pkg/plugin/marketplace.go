package plugin

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	semver "github.com/Masterminds/semver/v3"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/plugin/sdk"
)

const (
	DefaultMarketplaceURL = "https://github.com/tuna-os/corral/releases/download/plugins/marketplace-index.json"
	MarketplaceAPIV2      = "corral.marketplace/v2"
	PluginAPIV1           = "corral.plugin/v1"
	maxArtifactBytes      = 512 << 20
	maxIndexBytes         = 8 << 20
)

// CurrentVersion is set by the root command at startup. Development builds
// leave it unknown, in which case compatibility syntax is validated but the
// range cannot be enforced.
var CurrentVersion = "unknown"

type Build struct {
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	Signature string `json:"signature,omitempty"`
}

type Publisher struct {
	Name      string `json:"name"`
	URL       string `json:"url,omitempty"`
	PublicKey string `json:"publicKey,omitempty"`
}

type Entry struct {
	Name              string           `json:"name"`
	Description       string           `json:"description"`
	Version           string           `json:"version"`
	Homepage          string           `json:"homepage,omitempty"`
	License           string           `json:"license,omitempty"`
	PluginAPI         string           `json:"pluginApi,omitempty"`
	Corral            string           `json:"corral,omitempty"`
	Publisher         Publisher        `json:"publisher,omitempty"`
	Capabilities      []string         `json:"capabilities,omitempty"`
	Permissions       []string         `json:"permissions,omitempty"`
	SupportedBackends []string         `json:"supportedBackends,omitempty"`
	Platforms         map[string]Build `json:"platforms"`
	Source            string           `json:"source,omitempty"`
	// UI is what the plugin says it adds to the web UI, so the operator can
	// see it before installing. At run time corral reads the declaration from
	// the installed binary's own metadata instead (RFC-0002).
	UI            *sdk.UI `json:"ui,omitempty"`
	SourceURL     string  `json:"-"`
	SchemaVersion string  `json:"-"`
	// Unverified marks an entry that came from a source the operator
	// explicitly opted out of integrity checks for. It is never set from
	// index JSON — only fetchSource sets it, and only for a source carrying
	// AllowUnverified. Zero value means "verify everything", so an Entry
	// built anywhere else is checked.
	Unverified bool `json:"-"`
	// Signer is the identity the artifact must be keylessly signed by, with
	// an SBOM attested by the same identity. Like Unverified it is never read
	// from index JSON: only fetchSource sets it, from the source's trust
	// anchor (Source.TrustAnchor).
	Signer *Signer `json:"-"`
}

type Index struct {
	SchemaVersion string    `json:"schemaVersion,omitempty"`
	Name          string    `json:"name,omitempty"`
	Publisher     Publisher `json:"publisher,omitempty"`
	Plugins       []Entry   `json:"plugins"`
	// Unread names the enabled sources that FetchAll could not read. It is
	// never read from index JSON.
	Unread []string `json:"-"`
	// unreadWhy is the reason for each of them, by name.
	unreadWhy map[string]error
}

type Source struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
	// AllowUnverified lets this source serve a pre-v2 index — one with no
	// publisher, license or artifact digests. It is an operator decision
	// recorded per source (`corral marketplace add --allow-unverified`),
	// never something the index publisher can assert about itself.
	AllowUnverified bool `json:"allowUnverified,omitempty"`
	// Signer pins the Sigstore identity this source's artifacts must be
	// signed by (`corral marketplace add --signer-identity --signer-issuer`).
	Signer *Signer `json:"signer,omitempty"`
}

// TrustAnchor returns the signer a source's artifacts must carry: the
// operator's pin, else the compiled-in first-party identity for the built-in
// marketplace URL, else nil (SHA-256 from the index only).
func (s Source) TrustAnchor() *Signer {
	if s.Signer != nil {
		signer := *s.Signer
		return &signer
	}
	if s.URL == DefaultMarketplaceURL {
		signer := FirstPartySigner
		return &signer
	}
	return nil
}

type InstalledState struct {
	Name              string    `json:"name"`
	Version           string    `json:"version"`
	Source            string    `json:"source"`
	SourceURL         string    `json:"sourceUrl"`
	SHA256            string    `json:"sha256"`
	InstalledAt       time.Time `json:"installedAt"`
	Pinned            bool      `json:"pinned"`
	PluginAPI         string    `json:"pluginApi,omitempty"`
	Capabilities      []string  `json:"capabilities,omitempty"`
	Permissions       []string  `json:"permissions,omitempty"`
	SupportedBackends []string  `json:"supportedBackends,omitempty"`
	Publisher         Publisher `json:"publisher,omitempty"`
	// Signer and SBOMSHA256 record what was verified at install time; the
	// SBOM itself is kept at sbomPath(name).
	Signer     *Signer `json:"signer,omitempty"`
	SBOMSHA256 string  `json:"sbomSha256,omitempty"`
	// SignedAt is when the signer signed the installed build. An update from
	// the same signer is never older (checkSignedBuild).
	SignedAt time.Time `json:"signedAt,omitzero"`
}

var validName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
var installMu sync.Mutex

func configDir() string {
	return config.ConfigDir()
}
func sourcesPath() string          { return under(configDir(), "marketplaces.json") }
func stateDir() string             { return under(Dir(), ".installed") }
func statePath(name string) string { return under(stateDir(), name+".json") }
func sbomPath(name string) string  { return under(stateDir(), name+".spdx.json") }

// under joins elem onto dir. An unknown dir ("") stays unknown: joining onto
// it would make a path relative to the working directory, and every file
// operation on "" fails.
func under(dir, elem string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, elem)
}

func Sources() []Source {
	if raw := strings.TrimSpace(os.Getenv("CORRAL_MARKETPLACE_URLS")); raw != "" {
		var out []Source
		for i, u := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
			if u = strings.TrimSpace(u); u != "" {
				out = append(out, Source{Name: fmt.Sprintf("env-%d", i+1), URL: u, Enabled: true})
			}
		}
		return out
	}
	if legacy := os.Getenv("CORRAL_MARKETPLACE_URL"); legacy != "" {
		return []Source{{Name: "environment", URL: legacy, Enabled: true}}
	}
	out := []Source{{Name: "corral", URL: DefaultMarketplaceURL, Enabled: true}}
	data, err := os.ReadFile(sourcesPath())
	if err != nil {
		return out
	}
	var custom []Source
	if json.Unmarshal(data, &custom) != nil {
		return out
	}
	return append(out, custom...)
}

func saveSources(sources []Source) error {
	dir, err := config.LocateConfigDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(sources, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(sourcesPath(), data, 0600)
}
func AddSource(source Source) error {
	if !validName.MatchString(source.Name) {
		return fmt.Errorf("invalid marketplace name %q", source.Name)
	}
	// "corral" names the built-in source. A custom source under that name
	// could pass its plugins off as built-in ("corral/<plugin>"), and
	// RemoveSource and SetSourceEnabled refuse the name, so it could never
	// be removed again.
	if source.Name == "corral" {
		return fmt.Errorf("marketplace name %q is reserved for the built-in marketplace", source.Name)
	}
	if err := validateSourceURL(source.URL); err != nil {
		return err
	}
	if source.Signer != nil && !source.Signer.Valid() {
		return fmt.Errorf("a signer needs both an identity and an issuer")
	}
	source.Enabled = true
	var custom []Source
	for _, s := range Sources() {
		if s.Name == "corral" && s.URL == DefaultMarketplaceURL {
			continue
		}
		if s.Name == source.Name {
			return fmt.Errorf("marketplace %q already exists", source.Name)
		}
		custom = append(custom, s)
	}
	custom = append(custom, source)
	return saveSources(custom)
}
func RemoveSource(name string) error {
	if name == "corral" {
		return fmt.Errorf("the built-in corral marketplace cannot be removed")
	}
	var out []Source
	found := false
	for _, s := range Sources() {
		if s.Name == "corral" && s.URL == DefaultMarketplaceURL {
			continue
		}
		if s.Name == name {
			found = true
			continue
		}
		out = append(out, s)
	}
	if !found {
		return fmt.Errorf("marketplace %q not found", name)
	}
	return saveSources(out)
}

func SetSourceEnabled(name string, enabled bool) error {
	if name == "corral" {
		return fmt.Errorf("the built-in corral marketplace is always enabled")
	}
	var out []Source
	found := false
	for _, s := range Sources() {
		if s.Name == "corral" && s.URL == DefaultMarketplaceURL {
			continue
		}
		if s.Name == name {
			s.Enabled, found = enabled, true
		}
		out = append(out, s)
	}
	if !found {
		return fmt.Errorf("marketplace %q not found", name)
	}
	return saveSources(out)
}

func marketplaceURL() string {
	s := Sources()
	if len(s) == 0 {
		return DefaultMarketplaceURL
	}
	return s[0].URL
}
func FetchIndex() (*Index, error) {
	return fetchSource(Source{Name: "marketplace", URL: marketplaceURL(), Enabled: true})
}

func ValidateIndexFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 8<<20))
	dec.DisallowUnknownFields()
	var idx Index
	if err := dec.Decode(&idx); err != nil {
		return err
	}
	if idx.SchemaVersion != MarketplaceAPIV2 {
		return fmt.Errorf("schemaVersion must be %q", MarketplaceAPIV2)
	}
	if idx.Name == "" || idx.Publisher.Name == "" {
		return fmt.Errorf("marketplace name and publisher are required")
	}
	seen := map[string]bool{}
	for i := range idx.Plugins {
		idx.Plugins[i].SchemaVersion = idx.SchemaVersion
		if seen[idx.Plugins[i].Name] {
			return fmt.Errorf("duplicate plugin %q", idx.Plugins[i].Name)
		}
		seen[idx.Plugins[i].Name] = true
		if err := idx.Plugins[i].Validate(); err != nil {
			return err
		}
	}
	return nil
}
func FetchAll() (*Index, []error) {
	merged := &Index{SchemaVersion: MarketplaceAPIV2, Name: "merged", unreadWhy: map[string]error{}}
	names := map[string]string{}
	var errs []error
	for _, source := range Sources() {
		if !source.Enabled {
			continue
		}
		idx, err := fetchSource(source)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", source.Name, err))
			merged.Unread = append(merged.Unread, source.Name)
			merged.unreadWhy[source.Name] = err
			continue
		}
		for _, e := range idx.Plugins {
			key := e.Name
			if previous := names[key]; previous != "" {
				errs = append(errs, fmt.Errorf("plugin %q is published by both %s and %s; use source/name to select one", key, previous, source.Name))
			}
			names[key] = source.Name
			merged.Plugins = append(merged.Plugins, e)
		}
	}
	sort.Slice(merged.Plugins, func(i, j int) bool { return merged.Plugins[i].Name < merged.Plugins[j].Name })
	return merged, errs
}

// fetchIndexBytes downloads a marketplace index.
func fetchIndexBytes(client *http.Client, url string) ([]byte, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("fetching marketplace: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("marketplace returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxIndexBytes+1))
	if err != nil {
		return nil, fmt.Errorf("fetching marketplace: %w", err)
	}
	if len(data) > maxIndexBytes {
		return nil, fmt.Errorf("marketplace index exceeds %d MiB", maxIndexBytes>>20)
	}
	return data, nil
}

func fetchSource(source Source) (*Index, error) {
	if err := validateSourceURL(source.URL); err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	data, err := fetchIndexBytes(client, source.URL)
	if err != nil {
		return nil, err
	}
	if data, err = verifiedIndex(client, source, data); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var idx Index
	if err := dec.Decode(&idx); err != nil {
		return nil, fmt.Errorf("parsing marketplace: %w", err)
	}
	// A fetched index must declare v2 — the schema that requires a publisher,
	// a license and a SHA-256 per artifact. Defaulting a silent index to "v1"
	// let the party being verified pick its own security tier: deleting one
	// line bought an install with no integrity check at all. Downgrading is
	// now the operator's explicit, per-source decision instead.
	if idx.SchemaVersion != MarketplaceAPIV2 {
		if !source.AllowUnverified {
			got := idx.SchemaVersion
			if got == "" {
				got = "none"
			}
			return nil, fmt.Errorf("marketplace %q declares schemaVersion %s, not %q: its artifacts carry no checksums — re-add the source with --allow-unverified to accept that", source.Name, got, MarketplaceAPIV2)
		}
		fmt.Fprintf(os.Stderr, "warning: marketplace %q is not %s — its plugins install with no publisher, license or checksum verification\n", source.Name, MarketplaceAPIV2)
	}
	for i := range idx.Plugins {
		idx.Plugins[i].Source = source.Name
		idx.Plugins[i].SourceURL = source.URL
		idx.Plugins[i].SchemaVersion = idx.SchemaVersion
		idx.Plugins[i].Unverified = idx.SchemaVersion != MarketplaceAPIV2
		idx.Plugins[i].Signer = source.TrustAnchor()
		if err := idx.Plugins[i].Validate(); err != nil {
			return nil, fmt.Errorf("plugin %d: %w", i, err)
		}
	}
	return &idx, nil
}

func (idx *Index) Find(name string) *Entry {
	source, pluginName, qualified := strings.Cut(name, "/")
	var match *Entry
	for i := range idx.Plugins {
		e := &idx.Plugins[i]
		if qualified {
			if e.Source == source && e.Name == pluginName {
				return e
			}
		} else if e.Name == name {
			if match != nil {
				return nil
			}
			match = e
		}
	}
	return match
}

// ErrPluginNotFound reports that no source that was read publishes the name.
var ErrPluginNotFound = errors.New("no such plugin in the marketplace")

// Resolve returns the entry to install or update for name, or the reason
// there is none. Find resolves a bare name when exactly one source that was
// read publishes it. That is not enough to install from: the rule that a name
// from two sources resolves to neither needs every source. While a source is
// unread, a second source that publishes the same name would be the only
// match, and its build would install under the name the operator asked the
// first source for. So Resolve refuses a bare name until every enabled source
// is read. A source/name selects one source and does not need the others.
func (idx *Index) Resolve(name string) (*Entry, error) {
	if source, _, qualified := strings.Cut(name, "/"); qualified {
		if e := idx.Find(name); e != nil {
			return e, nil
		}
		// A source that is refused, for example for its signature, may well
		// publish the plugin.
		if why := idx.unreadWhy[source]; why != nil {
			return nil, fmt.Errorf("marketplace %s could not be read: %w", source, why)
		}
		return nil, fmt.Errorf("%w: %q", ErrPluginNotFound, name)
	}
	if len(idx.Unread) > 0 {
		return nil, fmt.Errorf("marketplace %s could not be read, so %q cannot be matched to one source; select the source as source/%s or try again", strings.Join(idx.Unread, ", "), name, name)
	}
	var sources []string
	for i := range idx.Plugins {
		if idx.Plugins[i].Name == name {
			sources = append(sources, idx.Plugins[i].Source)
		}
	}
	switch len(sources) {
	case 0:
		return nil, fmt.Errorf("%w: %q", ErrPluginNotFound, name)
	case 1:
		return idx.Find(name), nil
	}
	return nil, fmt.Errorf("plugin %q is published by %s; select one as source/%s", name, strings.Join(sources, " and "), name)
}

func platformKey() string { return runtime.GOOS + "/" + runtime.GOARCH }

func (e *Entry) Validate() error {
	if !validName.MatchString(e.Name) {
		return fmt.Errorf("invalid name %q", e.Name)
	}
	if e.Version != "" {
		if _, err := semver.NewVersion(e.Version); err != nil {
			return fmt.Errorf("invalid version %q", e.Version)
		}
	} else if !e.Unverified {
		return fmt.Errorf("%s has no version", e.Name)
	}
	if e.PluginAPI != "" && e.PluginAPI != PluginAPIV1 {
		return fmt.Errorf("unsupported plugin API %q", e.PluginAPI)
	}
	if e.Corral != "" {
		if _, err := semver.NewConstraint(e.Corral); err != nil {
			return fmt.Errorf("invalid corral constraint %q", e.Corral)
		}
	}
	if len(e.Platforms) == 0 {
		return fmt.Errorf("%s has no platform artifacts", e.Name)
	}
	if err := e.UI.Validate(); err != nil {
		return fmt.Errorf("%s: %w", e.Name, err)
	}
	if !e.Unverified {
		if e.Publisher.Name == "" {
			return fmt.Errorf("%s has no publisher", e.Name)
		}
		if e.License == "" {
			return fmt.Errorf("%s has no license", e.Name)
		}
		if len(e.SupportedBackends) == 0 {
			return fmt.Errorf("%s has no supportedBackends declaration", e.Name)
		}
		seenBackends := map[string]bool{}
		for _, backend := range e.SupportedBackends {
			if seenBackends[backend] {
				return fmt.Errorf("%s repeats backend declaration %q", e.Name, backend)
			}
			seenBackends[backend] = true
			switch backend {
			case "qemu", "kubevirt", "incus", "libvirt", "all":
			default:
				return fmt.Errorf("%s has unsupported backend declaration %q", e.Name, backend)
			}
		}
		if seenBackends["all"] && len(seenBackends) != 1 {
			return fmt.Errorf("%s cannot combine backend declaration all with specific backends", e.Name)
		}
		for platform, b := range e.Platforms {
			if len(b.SHA256) != 64 {
				return fmt.Errorf("%s artifact %s requires sha256", e.Name, platform)
			}
			if b.Signature != "" {
				if err := verifyBuildSignature(e.Publisher.PublicKey, b.SHA256, b.Signature); err != nil {
					return fmt.Errorf("%s artifact %s: %w", e.Name, platform, err)
				}
			}
		}
	}
	return nil
}

func verifyBuildSignature(publicKey, digest, signature string) error {
	if publicKey == "" {
		return fmt.Errorf("signature has no publisher public key")
	}
	key, err := base64.RawStdEncoding.DecodeString(publicKey)
	if err != nil {
		key, err = base64.StdEncoding.DecodeString(publicKey)
	}
	if err != nil || len(key) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid Ed25519 public key")
	}
	sig, err := base64.RawStdEncoding.DecodeString(signature)
	if err != nil {
		sig, err = base64.StdEncoding.DecodeString(signature)
	}
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("invalid Ed25519 signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(key), []byte(strings.ToLower(digest)), sig) {
		return fmt.Errorf("invalid artifact signature")
	}
	return nil
}

func (e *Entry) Compatible() error {
	if e.Corral == "" || CurrentVersion == "" || CurrentVersion == "unknown" || strings.HasPrefix(CurrentVersion, "git-") {
		return nil
	}
	v, err := semver.NewVersion(strings.TrimPrefix(CurrentVersion, "v"))
	if err != nil {
		return nil
	}
	// A 0.0.0 version is an untagged dev/rolling build — a Go pseudo-version
	// (v0.0.0-<time>-<commit>) or a plain `go build` with no -X cmd.version. It
	// carries no real ordering, so don't gate plugins out of it, the same way
	// unknown/git- builds are exempt above. Real releases are never 0.0.0.
	if v.Major() == 0 && v.Minor() == 0 && v.Patch() == 0 {
		return nil
	}
	// A build of a commit after a release (v0.9.2-0.<time>-<commit>) counts as
	// the version it leads to. A constraint without a prerelease would refuse it.
	v = semver.New(v.Major(), v.Minor(), v.Patch(), "", "")
	c, _ := semver.NewConstraint(e.Corral)
	if !c.Check(v) {
		return fmt.Errorf("%s %s requires corral %s (running %s)", e.Name, e.Version, e.Corral, CurrentVersion)
	}
	return nil
}

// Supersedes reports whether e is an update for the installed plugin that
// state records: a higher version, or the same version with a different
// build. An index can publish a new build without a new version. The
// first-party index does so on every commit to main, so a fix reaches an
// installed plugin as a new digest under the version it already has.
func (e *Entry) Supersedes(state InstalledState) bool {
	installed, _ := semver.NewVersion(state.Version)
	offered, _ := semver.NewVersion(e.Version)
	if installed == nil || offered == nil || offered.GreaterThan(installed) {
		return true
	}
	if !offered.Equal(installed) {
		return false
	}
	b, ok := e.Platforms[platformKey()]
	return ok && len(b.SHA256) == 64 && state.SHA256 != "" && !strings.EqualFold(b.SHA256, state.SHA256)
}

// artifactName is the file name a plugin's build is published under for this
// platform, which is the name its SBOM attestation gives it.
func artifactName(plugin string) string {
	return "corral-" + plugin + "-" + runtime.GOOS + "-" + runtime.GOARCH
}

// checkSignedBuild compares the entry with what the signer attested about the
// build: the artifact name, and the signing time relative to the installed one.
func (e *Entry) checkSignedBuild(build signedBuild) error {
	if want := artifactName(e.Name); build.Subject != want {
		return fmt.Errorf("SBOM attestation names the artifact %q, want %q: the signer published this build as another plugin or platform", build.Subject, want)
	}
	state, err := ReadState(e.Name)
	if err != nil || state.Signer == nil || *state.Signer != *e.Signer {
		return nil
	}
	if build.SignedAt.Before(state.SignedAt) {
		return fmt.Errorf("this build was signed at %s, before the installed one (%s): an update does not go back to an older build; to install it anyway, remove the plugin first",
			build.SignedAt.UTC().Format(time.RFC3339), state.SignedAt.UTC().Format(time.RFC3339))
	}
	return nil
}

func (e *Entry) Install() error { return e.InstallPinned(false) }
func (e *Entry) InstallPinned(pin bool) error {
	installMu.Lock()
	defer installMu.Unlock()
	if err := e.Validate(); err != nil {
		return err
	}
	if err := e.Compatible(); err != nil {
		return err
	}
	b, ok := e.Platforms[platformKey()]
	if !ok {
		return fmt.Errorf("%s has no build for %s", e.Name, platformKey())
	}
	if err := validateArtifactURL(b.URL); err != nil {
		return err
	}
	if !e.Unverified && len(b.SHA256) != 64 {
		return fmt.Errorf("%s has no SHA-256 digest for %s: refusing to install an unverifiable artifact", e.Name, platformKey())
	}
	dir, err := LocateDir()
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(b.URL)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", e.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("downloading %s: %s", e.Name, resp.Status)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".corral-"+e.Name+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(resp.Body, maxArtifactBytes+1))
	if copyErr != nil {
		tmp.Close()
		return copyErr
	}
	if n > maxArtifactBytes {
		tmp.Close()
		return fmt.Errorf("%s artifact exceeds %d MiB", e.Name, maxArtifactBytes>>20)
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	if b.SHA256 != "" && !strings.EqualFold(sum, b.SHA256) {
		tmp.Close()
		return fmt.Errorf("checksum mismatch for %s (got %s)", e.Name, sum)
	}
	var build signedBuild
	if e.Signer != nil {
		// Verify the digest of the bytes on disk, not the index's claim:
		// they are equal here unless the index declared none.
		build, err = verifySigstore(client, b.URL, sum, *e.Signer)
		if err == nil {
			err = e.checkSignedBuild(build)
		}
		if err != nil {
			_ = tmp.Close()
			return fmt.Errorf("refusing %s: %w", e.Name, err)
		}
	}
	sbom := build.SBOM
	if err := tmp.Chmod(0755); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	dst := filepath.Join(dir, "corral-"+e.Name)
	backup := dst + ".rollback"
	_ = os.Remove(backup)
	if _, err := os.Stat(dst); err == nil {
		if err := os.Rename(dst, backup); err != nil {
			return fmt.Errorf("preparing rollback: %w", err)
		}
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Rename(backup, dst)
		return fmt.Errorf("installing %s: %w", e.Name, err)
	}
	state := InstalledState{Name: e.Name, Version: e.Version, Source: e.Source, SourceURL: e.SourceURL, SHA256: sum, InstalledAt: time.Now().UTC(), Pinned: pin, PluginAPI: e.PluginAPI, Capabilities: e.Capabilities, Permissions: e.Permissions, SupportedBackends: e.SupportedBackends, Publisher: e.Publisher, Signer: e.Signer, SignedAt: build.SignedAt}
	if sbom != nil {
		sbomSum := sha256.Sum256(sbom)
		state.SBOMSHA256 = hex.EncodeToString(sbomSum[:])
	}
	if err := writeInstallRecord(state, sbom); err != nil {
		_ = os.Remove(dst)
		_ = os.Rename(backup, dst)
		return fmt.Errorf("recording installed state (rolled back plugin): %w", err)
	}
	_ = os.Remove(backup)
	return nil
}

func ReadState(name string) (InstalledState, error) {
	data, err := os.ReadFile(statePath(name))
	if err != nil {
		return InstalledState{}, err
	}
	var state InstalledState
	err = json.Unmarshal(data, &state)
	return state, err
}
func writeState(state InstalledState) error {
	if err := os.MkdirAll(stateDir(), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(statePath(state.Name), data, 0600)
}

// writeInstallRecord writes the state of a fresh install and its SBOM, or
// removes the SBOM of an earlier install when this one has none, so the SBOM
// on disk always belongs to the installed binary.
func writeInstallRecord(state InstalledState, sbom []byte) error {
	if err := os.MkdirAll(stateDir(), 0700); err != nil {
		return err
	}
	if sbom == nil {
		if err := os.Remove(sbomPath(state.Name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if err := atomicWrite(sbomPath(state.Name), sbom, 0600); err != nil {
		return err
	}
	if err := writeState(state); err != nil {
		_ = os.Remove(sbomPath(state.Name))
		return err
	}
	return nil
}
func SetPinned(name string, pinned bool) error {
	state, err := ReadState(name)
	if err != nil {
		return fmt.Errorf("%s has no installed-state manifest", name)
	}
	state.Pinned = pinned
	return writeState(state)
}
func Remove(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("invalid plugin name")
	}
	dir, err := LocateDir()
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, "corral-"+name)
	if _, err := os.Stat(dst); err != nil {
		return fmt.Errorf("%s is not installed", name)
	}
	if err := os.Remove(dst); err != nil {
		return err
	}
	_ = os.Remove(statePath(name))
	_ = os.Remove(sbomPath(name))
	return nil
}

func validateSourceURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid marketplace URL %q", raw)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")) {
		return fmt.Errorf("marketplace URL must use HTTPS")
	}
	return nil
}
func validateArtifactURL(raw string) error {
	if err := validateSourceURL(raw); err != nil {
		return fmt.Errorf("artifact: %w", err)
	}
	return nil
}
func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
