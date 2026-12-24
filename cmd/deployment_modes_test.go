package cmd

// Deployment-mode manifest tests: the files docs/deployment-modes.md points
// at must stay true. The quadlet unit, the Tailscale ingress manifest, and
// the generated systemd unit are all checked here so docs and reality cannot
// drift apart. None of these tests needs live infra (no VPN, no cluster).

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"gopkg.in/yaml.v3"
)

// quadletPath finds the quadlet generator binary for a dry-run conversion.
func quadletPath() string {
	if p, err := exec.LookPath("quadlet"); err == nil {
		return p
	}
	for _, p := range []string{
		"/usr/libexec/podman/quadlet",
		"/usr/lib/podman/quadlet",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// sectionKeys parses an ini-style unit file into group -> keys.
func sectionKeys(t *testing.T, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	out := map[string][]string{}
	group := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			group = line
			continue
		}
		if group == "" {
			continue
		}
		if i := strings.Index(line, "="); i > 0 {
			out[group] = append(out[group], strings.TrimSpace(line[:i]))
		}
	}
	return out
}

func TestQuadletUnitFile(t *testing.T) {
	path := filepath.Join("..", "containers", "corral-web.container")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read quadlet unit: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"Image=ghcr.io/tuna-os/corral:latest",
		"ContainerName=corral-web",
		"PublishPort=127.0.0.1:8006:8006",
		"WantedBy=default.target",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("quadlet unit missing %q", want)
		}
	}
	sections := sectionKeys(t, path)
	// Restart is a systemd [Service] key. Podman 4.x rejects it in
	// [Container] ("unsupported key"), so the dry-run below would fail.
	for _, k := range sections["[Container]"] {
		if k == "Restart" {
			t.Error("[Container] must not carry Restart= (unsupported key); put it in [Service]")
		}
	}
	found := false
	for _, k := range sections["[Service]"] {
		if k == "Restart" {
			found = true
		}
	}
	if !found {
		t.Error("[Service] must carry Restart=")
	}

	// Full conversion through the real generator when it exists.
	q := quadletPath()
	if q == "" {
		t.Skip("no quadlet binary; structural checks above still ran")
	}
	home := t.TempDir()
	unitDir := filepath.Join(home, ".config", "containers", "systemd")
	if err := os.MkdirAll(unitDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "corral-web.container"), raw, 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(q, "-dryrun", "-user")
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("quadlet -dryrun: %v\n%s", err, out)
	}
	// Newer generators resolve the user home via the password database
	// instead of $HOME, so they never see the staged file ("No files
	// parsed"). That is an environment limit, not a unit bug: the
	// structural checks above still ran.
	if strings.Contains(string(out), "No files parsed") {
		t.Skip("quadlet ignored the staged HOME; structural checks above still ran")
	}
	if strings.Contains(string(out), "unsupported key") {
		t.Errorf("quadlet reports unsupported keys:\n%s", out)
	}
	if !strings.Contains(string(out), "corral-web.service") {
		t.Errorf("quadlet did not generate corral-web.service:\n%s", out)
	}
}

// loadManifests splits a multi-doc YAML manifest into generic maps.
// Only the fields the VPN preflight cares about are asserted below.

func loadManifests(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var docs []map[string]any
	for _, part := range strings.Split(string(raw), "\n---") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(part), &doc); err != nil {
			t.Fatalf("parse manifest doc: %v", err)
		}
		if doc != nil {
			docs = append(docs, doc)
		}
	}
	return docs
}

func TestTailscaleIngressManifest(t *testing.T) {
	// Homelab/VPN mode trusts one fact: every byte reaches corral-web
	// through the Tailscale operator Ingress. A second ingress path would
	// break the identity-header trust (see docs/adr/0003-identity-source.md).
	docs := loadManifests(t, filepath.Join("..", "deploy", "corral-web.yaml"))
	ingresses := 0
	for _, doc := range docs {
		kind, _ := doc["kind"].(string)
		if kind != "Ingress" {
			continue
		}
		ingresses++
		spec, _ := doc["spec"].(map[string]any)
		if spec == nil {
			t.Fatal("Ingress has no spec")
		}
		class, _ := spec["ingressClassName"].(string)
		if class != "tailscale" {
			t.Errorf("ingressClassName = %q, want tailscale", class)
		}
	}
	if ingresses != 1 {
		t.Errorf("found %d Ingress docs, want exactly 1 (no second path)", ingresses)
	}

	// The Service is a second path unless a NetworkPolicy keeps it to the
	// Tailscale proxies.
	policies := 0
	for _, doc := range docs {
		if kind, _ := doc["kind"].(string); kind != "NetworkPolicy" {
			continue
		}
		spec, _ := doc["spec"].(map[string]any)
		sel, _ := spec["podSelector"].(map[string]any)
		labels, _ := sel["matchLabels"].(map[string]any)
		if labels["app"] != "corral-web" {
			continue
		}
		policies++
		types, _ := spec["policyTypes"].([]any)
		if len(types) != 1 || types[0] != "Ingress" {
			t.Errorf("NetworkPolicy policyTypes = %v, want [Ingress]", types)
		}
		rules, _ := spec["ingress"].([]any)
		if len(rules) != 2 {
			t.Errorf("NetworkPolicy has %d ingress rules, want 2 (the two proxies)", len(rules))
		}
	}
	if policies != 1 {
		t.Errorf("found %d NetworkPolicy docs for app=corral-web, want 1", policies)
	}

	// The probes supervisors rely on must stay wired.
	text, err := os.ReadFile(filepath.Join("..", "deploy", "corral-web.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"path: /healthz",
		"path: /readyz",
		"Do not add a second, non-Tailscale ingress path",
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("corral-web.yaml missing %q", want)
		}
	}
}

func TestTailscaleProxyManifest(t *testing.T) {
	// The operator-less path must stay a Tailscale-only path to the
	// corral-web Service: no Ingress of its own, one proxy pod at a time
	// (two pods sharing a node identity fight), and node state in a Secret
	// so the name survives restarts.
	path := filepath.Join("..", "deploy", "corral-web-tailscale-proxy.yaml")
	docs := loadManifests(t, path)
	kinds := map[string]int{}
	for _, doc := range docs {
		kind, _ := doc["kind"].(string)
		kinds[kind]++
	}
	if kinds["Ingress"] != 0 || kinds["Service"] != 0 {
		t.Errorf("proxy manifest adds an Ingress or Service: %v", kinds)
	}
	if kinds["Deployment"] != 1 {
		t.Errorf("found %d Deployments, want 1", kinds["Deployment"])
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"type: Recreate",
		"TS_KUBE_SECRET",
		"value: corral-web-tailscale-state",
		`"Proxy": "http://corral-web.corral.svc.cluster.local:80"`,
		`"443": {"HTTPS": true}`,
		"optional: true",
		// Interactive login needs longer than containerboot's 60s default.
		"name: TS_BOOT_TIMEOUT",
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("corral-web-tailscale-proxy.yaml missing %q", want)
		}
	}
}

func TestInClusterKubeconfigManifest(t *testing.T) {
	// kubectl ignores its in-cluster config once a client flag such as
	// --request-timeout (injected by pkg/shell on every read) is set, so
	// the pod must carry an explicit kubeconfig built from its token.
	for _, name := range []string{"corral-web.yaml", "corral-web-e2e.yaml"} {
		text, err := os.ReadFile(filepath.Join("..", "deploy", name))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"name: KUBECONFIG",
			"value: /etc/corral/kube/config",
			"mountPath: /etc/corral/kube",
			"name: corral-web-kubeconfig",
		} {
			if !strings.Contains(string(text), want) {
				t.Errorf("%s missing %q", name, want)
			}
		}
	}
	text, err := os.ReadFile(filepath.Join("..", "deploy", "corral-web.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), "tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token") {
		t.Error("corral-web-kubeconfig must use the service-account tokenFile")
	}
}

func TestGeneratedWebUnitVerifies(t *testing.T) {
	// Mode 4 (24/7 vs on-demand) documents `corral web service install`.
	// The unit it installs must at least parse under systemd.
	// systemd-analyze also checks that ExecStart points at a real file,
	// so the test pins the unit to an executable that exists here.
	execPath := "/usr/bin/corral"
	if _, err := os.Stat(execPath); err != nil {
		execPath, err = os.Executable()
		if err != nil {
			t.Fatal(err)
		}
	}
	unit := renderWebUnit(execPath+" web --addr 127.0.0.1:8006", false)
	path := filepath.Join(t.TempDir(), "corral-web.service")
	if err := os.WriteFile(path, []byte(unit), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("systemd-analyze"); err != nil {
		t.Skip("no systemd-analyze; structural checks in TestRenderWebUnit_* still ran")
	}
	if out, err := exec.Command("systemd-analyze", "verify", path).CombinedOutput(); err != nil {
		t.Errorf("systemd-analyze verify: %v\n%s", err, out)
	}
}

// TestContainerfileShipsAuthGateway pins the in-cluster OIDC setup's image:
// the web image carries corral-auth, built for the target platform with a Go
// toolchain that go.mod accepts, and `corral web` stays the entrypoint.
func TestContainerfileShipsAuthGateway(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		"FROM --platform=$BUILDPLATFORM docker.io/library/golang:",
		"GOARCH=${TARGETARCH}",
		"./cmd/corral-auth",
		"/usr/local/bin/corral-auth",
		`ENTRYPOINT ["/usr/local/bin/corral", "web", "--addr", "0.0.0.0:8006"]`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Containerfile missing %q", want)
		}
	}

	mod, err := os.ReadFile(filepath.Join("..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	need := regexp.MustCompile(`(?m)^go (\S+)$`).FindSubmatch(mod)
	got := regexp.MustCompile(`library/golang:([0-9.]+)`).FindStringSubmatch(text)
	if need == nil || got == nil {
		t.Fatalf("no Go version in go.mod (%q) or Containerfile (%q)", need, got)
	}
	// The official image sets GOTOOLCHAIN=local, so an older one cannot build.
	if semver.MustParse(got[1]).LessThan(semver.MustParse(string(need[1]))) {
		t.Errorf("Containerfile golang:%s is older than go.mod %s", got[1], need[1])
	}
}

func TestCorralAuthManifest(t *testing.T) {
	// The gateway overlay must leave one path to corral-web: through the
	// gateway. NetworkPolicies add up, so it has to replace the base policy
	// by name, and admit the gateway pods only.
	path := filepath.Join("..", "deploy", "corral-auth.yaml")
	docs := loadManifests(t, path)
	byKind := map[string][]map[string]any{}
	for _, doc := range docs {
		kind, _ := doc["kind"].(string)
		byKind[kind] = append(byKind[kind], doc)
	}
	for _, kind := range []string{"Deployment", "Service", "PersistentVolumeClaim", "NetworkPolicy"} {
		if len(byKind[kind]) != 1 {
			t.Fatalf("found %d %s docs, want 1", len(byKind[kind]), kind)
		}
	}
	if len(byKind["Secret"]) != 0 || len(byKind["Ingress"]) != 0 {
		t.Error("manifest must not carry a Secret or an Ingress")
	}

	policy := byKind["NetworkPolicy"][0]
	if name := policy["metadata"].(map[string]any)["name"]; name != "corral-web-only-from-proxy" {
		t.Errorf("NetworkPolicy name = %v, want the base policy's name so it is replaced", name)
	}
	spec, err := yaml.Marshal(policy["spec"])
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := yaml.Unmarshal(spec, &got); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte(`
podSelector: {matchLabels: {app: corral-web}}
policyTypes: [Ingress]
ingress:
  - from:
      - podSelector: {matchLabels: {app: corral-auth}}
    ports:
      - port: 8006
`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NetworkPolicy spec must admit only the gateway, got:\n%s", spec)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`command: ["/usr/local/bin/corral-auth"]`,
		"value: http://corral-web.corral.svc.cluster.local:80",
		"name: CORRAL_OIDC_CLIENT_SECRET",
		"name: CORRAL_AUTH_COOKIE_SECRET",
		"secretKeyRef:",
		"value: /var/lib/corral-auth/revoked.json",
		"mountPath: /var/lib/corral-auth",
		"claimName: corral-auth",
		"type: Recreate",
		"CORRAL_AUTH_REQUIRED=true",
		"CORRAL_ADMINS=",
	} {
		if !strings.Contains(string(raw), s) {
			t.Errorf("corral-auth.yaml missing %q", s)
		}
	}
}
