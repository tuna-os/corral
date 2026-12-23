package vmtest

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/bootc"
	"github.com/tuna-os/corral/pkg/image/build"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/testenv"
	"gopkg.in/yaml.v3"
)

// Dummy secrets. None of them is, or resembles, a real credential.
const (
	sentinelPassword = "sentinel-user-password"
	sentinelRoot     = "sentinel root password"
	sentinelRecipe   = "sentinel-recipe-credential"
	sentinelKeyBody  = "c2VudGluZWwta2V5LWJvZHk"
	sentinelToken    = "sentinel-token-value"
	sentinelRaw      = "sentinel-operational-only"
)

var sentinels = []string{sentinelPassword, sentinelRoot, sentinelRecipe, sentinelKeyBody, sentinelToken, sentinelRaw}

func testIdentity(char string) build.Identity {
	return build.Identity{ID: "sha256:" + strings.Repeat(char, 64), Digest: "sha256:" + strings.Repeat(char, 64)}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), 0o644)); err != nil {
		t.Fatal(err)
	}
}

func publishSpec(t *testing.T) *Spec {
	t.Helper()
	dir := t.TempDir()
	return &Spec{Name: "vt", Bootc: "quay.io/x/y:latest",
		Artifacts: filepath.Join(dir, "artifacts"), Publish: filepath.Join(dir, "publish")}
}

// publishHost is a run that passes and paints.
func publishHost(t *testing.T) *fakeHost {
	return &fakeHost{readyBy: readyBySSH, now: time.Unix(1_000_000, 0), imageSource: bootc.SourceRegistry,
		bootIDs:    []string{"11111111-1111-1111-1111-111111111111"},
		identities: map[string]build.Identity{"quay.io/x/y:latest": testIdentity("a"), "localhost/derived": testIdentity("b")},
		capture:    func(path string) (*qemu.Frame, error) { return writeFrame(t, path, true), nil }}
}

// completeProvenance makes every identity that does not come from the host
// present, so a test can take away exactly the one it is about.
func completeProvenance(t *testing.T) {
	t.Helper()
	t.Setenv("GITHUB_REPOSITORY", "example/images")
	t.Setenv("GITHUB_SHA", strings.Repeat("c", 40))
	t.Setenv("GITHUB_RUN_ID", "42")
	t.Setenv("GITHUB_RUN_ATTEMPT", "3")
	version, commit := HarnessVersion, HarnessCommit
	t.Cleanup(func() { HarnessVersion, HarnessCommit = version, commit })
	HarnessVersion, HarnessCommit = "v1.2.3", strings.Repeat("d", 40)
}

func readReceipt(t *testing.T, spec *Spec) Receipt {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(spec.Publish, ReceiptFile))
	if err != nil {
		t.Fatal(err)
	}
	var receipt Receipt
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func assertionOf(receipt Receipt, id string) Assertion {
	for _, a := range receipt.Assertions {
		if a.ID == id {
			return a
		}
	}
	return Assertion{}
}

func publishedNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestPublish_UntouchedImage(t *testing.T) {
	completeProvenance(t)
	spec := publishSpec(t)
	spec.Screenshots.RequirePaint = true
	result, err := publishHost(t).runner().Run(spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt := readReceipt(t, spec)
	if receipt.Schema != ReceiptSchema || receipt.Verdict.Status != "passed" || receipt.Verdict.ExitCode != ExitOK {
		t.Errorf("schema/verdict = %q/%+v", receipt.Schema, receipt.Verdict)
	}
	if receipt.Run.ID != result.RunID || receipt.Run.CIRun != "42" || receipt.Run.CIAttempt != "3" || receipt.Run.BootID == "" {
		t.Errorf("run = %+v", receipt.Run)
	}
	if !receipt.Image.Shipped.Qualified || receipt.Image.Tested != testIdentity("a") {
		t.Errorf("image = %+v", receipt.Image)
	}
	if len(receipt.Missing) != 0 {
		t.Errorf("missing = %v, want nothing", receipt.Missing)
	}
	if got := assertionOf(receipt, "screen-painted"); got.Status != AssertionPassed || !got.Required {
		t.Errorf("paint = %+v", got)
	}
	if receipt.Capture.SHA256 == "" || receipt.Capture.CapturedAt.IsZero() || receipt.Capture.BootID != receipt.Run.BootID {
		t.Errorf("capture = %+v", receipt.Capture)
	}
	if want := (Cleanup{VM: CleanupRemoved, SSHIdentity: CleanupRemoved, LayerContext: CleanupRemoved}); receipt.Cleanup != want {
		t.Errorf("cleanup = %+v", receipt.Cleanup)
	}
	for _, file := range receipt.Files {
		data, err := os.ReadFile(filepath.Join(spec.Publish, file.Name))
		if err != nil || sha256Of(data) != file.SHA256 {
			t.Errorf("%s does not match its receipt entry: %v", file.Name, err)
		}
	}
}

// A derived image must be called one, and missing identity must be called
// missing. Neither may stand for the image that shipped.
func TestPublish_ShippedImageClaim(t *testing.T) {
	for _, tc := range []struct {
		name        string
		alter       func(*Spec, *fakeHost)
		wantMissing string
		wantReason  string
	}{
		{"derived", func(s *Spec, h *fakeHost) {
			s.Packages, h.derived, h.layerImage = []string{"tree"}, true, "localhost/derived"
			h.hook = &HookResult{Ran: true}
		}, "", "derived image"},
		{"no identity", func(_ *Spec, h *fakeHost) { h.identities = nil }, "image.original.digest", "identity is missing"},
		{"built locally", func(s *Spec, h *fakeHost) {
			s.Bootc = "localhost/mine"
			h.identities[s.Bootc], h.imageSource = testIdentity("c"), bootc.SourceLocal
		}, "", "local storage"},
		// The reference and the identity both look published. The pull failed.
		{"a stored copy used when the pull failed", func(_ *Spec, h *fakeHost) { h.imageSource = bootc.SourceLocal },
			"", "local storage"},
		{"unknown source", func(_ *Spec, h *fakeHost) { h.imageSource = "" }, "image.testedSource", "not known where"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			completeProvenance(t)
			spec, host := publishSpec(t), publishHost(t)
			tc.alter(spec, host)
			if _, err := host.runner().Run(spec, nil); err != nil {
				t.Fatal(err)
			}
			image := readReceipt(t, spec).Image
			if image.Shipped.Qualified || !strings.Contains(image.Shipped.Reason, tc.wantReason) {
				t.Errorf("claim = %+v, want unqualified: %s", image.Shipped, tc.wantReason)
			}
			if tc.wantMissing != "" && !slices.Contains(readReceipt(t, spec).Missing, tc.wantMissing) {
				t.Errorf("missing = %v, want %s", readReceipt(t, spec).Missing, tc.wantMissing)
			}
			if tc.name == "derived" {
				if !image.Derived || image.Original != testIdentity("a") || image.Tested != testIdentity("b") ||
					!slices.Contains(image.Modifications, "layer: packages tree") {
					t.Errorf("image = %+v", image)
				}
			}
		})
	}
}

// Any one missing identity disqualifies the claim. It does not fail the run.
func TestPublish_MissingProvenanceDisqualifies(t *testing.T) {
	for _, tc := range []struct {
		missing string
		remove  func(*testing.T, *fakeHost)
	}{
		{"harness.version", func(*testing.T, *fakeHost) { HarnessVersion = "" }},
		{"harness.commit", func(*testing.T, *fakeHost) { HarnessCommit = "unknown" }},
		{"source.repository", func(t *testing.T, _ *fakeHost) { t.Setenv("GITHUB_REPOSITORY", "") }},
		{"source.commit", func(t *testing.T, _ *fakeHost) { t.Setenv("GITHUB_SHA", "") }},
		{"run.ciRun", func(t *testing.T, _ *fakeHost) { t.Setenv("GITHUB_RUN_ID", "") }},
		{"run.ciAttempt", func(t *testing.T, _ *fakeHost) { t.Setenv("GITHUB_RUN_ATTEMPT", "") }},
		{"run.bootId", func(_ *testing.T, h *fakeHost) { h.bootIDs = nil }},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			completeProvenance(t)
			spec, host := publishSpec(t), publishHost(t)
			tc.remove(t, host)
			result, err := host.runner().Run(spec, nil)
			if err != nil || result.ExitCode != ExitOK {
				t.Fatalf("exit %d, err %v; a missing identity must not change the verdict", result.ExitCode, err)
			}
			receipt := readReceipt(t, spec)
			if !slices.Equal(receipt.Missing, []string{tc.missing}) {
				t.Errorf("missing = %v, want only %s", receipt.Missing, tc.missing)
			}
			if claim := receipt.Image.Shipped; claim.Qualified || !strings.Contains(claim.Reason, tc.missing) {
				t.Errorf("claim = %+v, want unqualified because of %s", claim, tc.missing)
			}
		})
	}
}

// The whole boundary at once: secrets in every place a run has for them, on a
// run that fails, so the diagnostics have to survive too.
func TestPublish_FailureKeepsDiagnosticsAndNoSecrets(t *testing.T) {
	spec, host := publishSpec(t), publishHost(t)
	spec.Name = "vt-" + sentinelToken
	spec.RootPassword = sentinelRoot
	spec.Users = []User{{Name: "tester", Password: sentinelPassword}}
	spec.Files = []File{{Path: "/etc/token", Content: "[x]\n" + sentinelRecipe + "\n"}}
	spec.Kargs = []string{"example.key=" + sentinelRaw}
	spec.Checks = []string{"login --password " + sentinelToken}
	host.derived, host.layerImage, host.hook = true, "localhost/derived", &HookResult{Ran: true}
	host.checks = []CheckResult{{Command: spec.Checks[0], Error: "exit status 1", Output: "the greeter is down\n" + sentinelRecipe}}
	host.diagnose = func(artifacts string) {
		mustWrite(t, filepath.Join(artifacts, "diagnostics", "failed-units.txt"), "gdm.service failed\n")
		mustWrite(t, filepath.Join(artifacts, "diagnostics", "journal-warnings.txt"), strings.Join([]string{
			"kernel: a useful warning",
			"root is " + sentinelRoot,
			`api_token: "` + sentinelToken + ` with spaces"`,
			"pull https://bot:" + sentinelToken + "@registry.example/x",
			"curl -u bot:" + sentinelToken,
			"-----BEGIN OPENSSH PRIVATE KEY-----", sentinelKeyBody,
		}, "\n"))
		mustWrite(t, filepath.Join(artifacts, "ssh", "id_ed25519"), sentinelRaw)
		mustWrite(t, filepath.Join(artifacts, "disk.raw"), sentinelRaw)
		mustWrite(t, filepath.Join(artifacts, "frames", "f000001.png"), sentinelRaw)
		mustWrite(t, filepath.Join(artifacts, "diagnostics", "recipe.yaml"), sentinelRaw)
	}

	result, err := host.runner().Run(spec, nil)
	if err == nil || result.ExitCode != ExitCheck {
		t.Fatalf("exit %d, err %v; the first failure must stay the verdict", result.ExitCode, err)
	}
	want := []string{"failed-units.txt", "journal-warnings.txt", ReceiptFile}
	if got := publishedNames(t, spec.Publish); !slices.Equal(got, want) {
		t.Fatalf("published %v, want %v", got, want)
	}
	var all strings.Builder
	for _, name := range want {
		data, err := os.ReadFile(filepath.Join(spec.Publish, name))
		if err != nil {
			t.Fatal(err)
		}
		all.Write(data)
	}
	for _, secret := range sentinels {
		if strings.Contains(all.String(), secret) {
			t.Errorf("published evidence contains %q", secret)
		}
	}
	for _, useful := range []string{"a useful warning", "gdm.service failed", "the greeter is down"} {
		if !strings.Contains(all.String(), useful) {
			t.Errorf("published evidence lost %q", useful)
		}
	}
	receipt := readReceipt(t, spec)
	if receipt.Verdict.ExitCode != ExitCheck || assertionOf(receipt, "check[0]").Status != AssertionFailed {
		t.Errorf("receipt = %+v", receipt)
	}
	if receipt.Run.VM == "" {
		t.Error("the receipt lost the VM name")
	}
	if _, err := os.Stat(filepath.Join(spec.Artifacts, "ssh", "id_ed25519")); err != nil {
		t.Errorf("publishing must not touch operational files: %v", err)
	}
}

// Free text reaches the receipt from many places, and any of it can hold a
// credential that the spec does not name as one. Each case puts one in a single
// place, where only its shape can give it away.
func TestPublish_ReceiptTextIsRedacted(t *testing.T) {
	// The shape of a GitHub token, assembled here so that no scanner takes the
	// source for a leak.
	token := "ghp_" + strings.Repeat("x", 36)
	derived := func(h *fakeHost, image string) {
		h.derived, h.layerImage, h.hook = true, image, &HookResult{Ran: true}
	}
	for _, tc := range []struct {
		field string
		plant func(*testing.T, *Spec, *fakeHost)
		got   func(Receipt) string
	}{
		{"run.vm", func(_ *testing.T, s *Spec, _ *fakeHost) { s.Name = "vt-" + token },
			func(r Receipt) string { return r.Run.VM }},
		{"run.ciRun", func(t *testing.T, _ *Spec, _ *fakeHost) { t.Setenv("GITHUB_RUN_ID", token) },
			func(r Receipt) string { return r.Run.CIRun }},
		{"run.ciAttempt", func(t *testing.T, _ *Spec, _ *fakeHost) { t.Setenv("GITHUB_RUN_ATTEMPT", token) },
			func(r Receipt) string { return r.Run.CIAttempt }},
		{"source.repository", func(t *testing.T, _ *Spec, _ *fakeHost) { t.Setenv("GITHUB_REPOSITORY", token) },
			func(r Receipt) string { return r.Source.Repository }},
		{"source.commit", func(t *testing.T, _ *Spec, _ *fakeHost) { t.Setenv("GITHUB_SHA", token) },
			func(r Receipt) string { return r.Source.Commit }},
		{"image.requested", func(_ *testing.T, s *Spec, _ *fakeHost) { s.Bootc = "quay.io/" + token + "/y" },
			func(r Receipt) string { return r.Image.Requested }},
		{"image.testedReference", func(_ *testing.T, _ *Spec, h *fakeHost) { derived(h, "localhost/"+token) },
			func(r Receipt) string { return r.Image.TestedReference }},
		{"image.modifications", func(_ *testing.T, s *Spec, h *fakeHost) {
			s.Packages = []string{token}
			derived(h, "localhost/derived")
		}, func(r Receipt) string { return strings.Join(r.Image.Modifications, "\n") }},
		{"verdict.failure", func(_ *testing.T, _ *Spec, h *fakeHost) { h.readyErr = errors.New("sent " + token) },
			func(r Receipt) string { return r.Verdict.Failure }},
		{"assertions", func(_ *testing.T, s *Spec, h *fakeHost) {
			s.Checks = []string{"true"}
			h.checks = []CheckResult{{Command: "true", Error: "exit status 1", Output: "sent " + token}}
		}, func(r Receipt) string { return assertionOf(r, "check[0]").Detail }},
		{"assertions, for the evidence itself", func(t *testing.T, s *Spec, h *fakeHost) {
			h.diagnose = func(string) { mustWrite(t, filepath.Join(s.Publish, token), "x") }
		}, func(r Receipt) string { return assertionOf(r, "evidence-published").Detail }},
		{"capture.detail", func(_ *testing.T, _ *Spec, h *fakeHost) {
			h.capture = func(string) (*qemu.Frame, error) { return nil, errors.New("sent " + token) }
		}, func(r Receipt) string { return r.Capture.Detail }},
		{"warnings", func(_ *testing.T, _ *Spec, h *fakeHost) { h.deleteErr = errors.New("sent " + token) },
			func(r Receipt) string { return strings.Join(r.Warnings, "\n") }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			completeProvenance(t)
			spec, host := publishSpec(t), publishHost(t)
			tc.plant(t, spec, host)
			// Some cases fail the run. The receipt is published either way.
			_, _ = host.runner().Run(spec, nil)
			if got := tc.got(readReceipt(t, spec)); !strings.Contains(got, logging.Redacted) {
				t.Errorf("%s = %q, want the token replaced by %q", tc.field, got, logging.Redacted)
			}
			assertAbsent(t, spec.Publish, token)
		})
	}
}

// Nothing can tell whether a screen shows somebody entering a secret, so no
// screen is published, however good a capture it is. The receipt still has its
// hash, and the frame stays in the artifact directory.
func TestPublish_NoScreenIsPublished(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
		painted     bool
		alter       func(*Spec, *fakeHost)
		want        int
	}{
		{"required paint", "ready.png", true, func(s *Spec, _ *fakeHost) { s.Screenshots.RequirePaint = true }, ExitOK},
		{"optional paint", "ready.png", true, func(*Spec, *fakeHost) {}, ExitOK},
		{"a blank screen", "ready.png", false, func(*Spec, *fakeHost) {}, ExitOK},
		{"a guest that stopped at a passphrase prompt", "failure.png", true,
			func(_ *Spec, h *fakeHost) { h.readyErr = errors.New("timed out") }, ExitNotReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, host := publishSpec(t), publishHost(t)
			host.capture = func(path string) (*qemu.Frame, error) { return writeFrame(t, path, tc.painted), nil }
			tc.alter(spec, host)
			result, _ := host.runner().Run(spec, nil)
			if result.ExitCode != tc.want {
				t.Fatalf("exit %d, want %d", result.ExitCode, tc.want)
			}
			if got := publishedNames(t, spec.Publish); !slices.Equal(got, []string{ReceiptFile}) {
				t.Errorf("published %v, want only the receipt", got)
			}
			path := filepath.Join(spec.Publish, ReceiptFile)
			if want := []Upload{{Path: path, SHA256: hashOf(t, path)}}; !slices.Equal(result.Uploads, want) {
				t.Errorf("uploads = %v, want %v", result.Uploads, want)
			}
			data, err := os.ReadFile(filepath.Join(spec.Artifacts, tc.frame))
			if err != nil {
				t.Fatal(err)
			}
			if c := readReceipt(t, spec).Capture; c == nil || c.File != tc.frame || c.SHA256 != sha256Of(data) {
				t.Errorf("capture = %+v, want the hash of %s", c, tc.frame)
			}
		})
	}
}

// A run that failed before it had an image still says so, and claims nothing.
func TestPublish_EarlyFailure(t *testing.T) {
	spec, host := publishSpec(t), publishHost(t)
	spec.Screenshots.RequirePaint = true
	spec.Checks = []string{"true"}
	host.preflightErr = errors.New("no qemu")
	if result, _ := host.runner().Run(spec, nil); result.ExitCode != ExitHost {
		t.Fatalf("exit %d", result.ExitCode)
	}
	receipt := readReceipt(t, spec)
	for _, id := range []string{"boot-ready", "check[0]", "screen-painted"} {
		if got := assertionOf(receipt, id); got.Status != AssertionNotRun || !got.Required {
			t.Errorf("%s = %+v, want a required assertion that did not run", id, got)
		}
	}
	if receipt.Image.Shipped.Qualified || receipt.Verdict.Failure != "no qemu" {
		t.Errorf("receipt = %+v", receipt)
	}
}

// Evidence that cannot be published turns a passing run into a failing one.
func TestPublish_ExportFailureFailsAPassingRun(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	mustWrite(t, outside, sentinelRaw)
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, spec *Spec, artifacts string)
	}{
		{"a symlinked log", func(t *testing.T, _ *Spec, artifacts string) {
			if err := os.Symlink(outside, filepath.Join(artifacts, "serial.log")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a symlinked directory", func(t *testing.T, _ *Spec, artifacts string) {
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "failed-units.txt"), sentinelRaw)
			if err := os.Symlink(dir, filepath.Join(artifacts, "diagnostics")); err != nil {
				t.Fatal(err)
			}
		}},
		{"an unexpected file", func(t *testing.T, spec *Spec, _ string) {
			mustWrite(t, filepath.Join(spec.Publish, "id_ed25519"), sentinelRaw)
		}},
		{"an unexpected directory", func(t *testing.T, spec *Spec, _ string) {
			mustWrite(t, filepath.Join(spec.Publish, "ssh", "id_ed25519"), sentinelRaw)
		}},
		{"a planted log", func(t *testing.T, spec *Spec, _ string) {
			mustWrite(t, filepath.Join(spec.Publish, "serial.log"), sentinelRaw)
		}},
		{"a replaced publication directory", func(t *testing.T, spec *Spec, _ string) {
			if err := os.Rename(spec.Publish, spec.Publish+".old"); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(spec.Publish, "id_ed25519"), sentinelRaw)
		}},
		{"a planted receipt", func(t *testing.T, spec *Spec, _ string) {
			if err := os.Symlink(outside, filepath.Join(spec.Publish, ReceiptFile)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, host := publishSpec(t), publishHost(t)
			host.diagnose = func(artifacts string) { tc.plant(t, spec, artifacts) }
			result, err := host.runner().Run(spec, nil)
			if err == nil || result.ExitCode != ExitEvidence || result.Status != "failed" || result.Published != "" {
				t.Fatalf("exit %d, status %q, err %v", result.ExitCode, result.Status, err)
			}
			if data, err := os.ReadFile(outside); err != nil || string(data) != sentinelRaw {
				t.Errorf("a file outside the directory was written: %q, %v", data, err)
			}
			assertAbsent(t, spec.Publish, sentinelRaw)
			if tc.name == "a replaced publication directory" {
				return // The receipt is in the directory that was taken away.
			}
			receipt := readReceipt(t, spec)
			if receipt.Verdict.ExitCode != ExitEvidence || assertionOf(receipt, "evidence-published").Status != AssertionFailed {
				t.Errorf("the receipt hides the failure: %+v", receipt)
			}
		})
	}
}

// assertAbsent fails when an upload of dir would carry the sentinel. It follows
// symlinks, as actions/upload-artifact does. No directory is nothing to upload.
func assertAbsent(t *testing.T, dir, sentinel string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.IsDir() {
			assertAbsent(t, path, sentinel)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), sentinel) {
			t.Errorf("%s would be uploaded with the sentinel in it", path)
		}
	}
}

// A refusal does not stop a workflow from uploading the directory anyway, so
// what corral refused must be out of it, and must not be lost.
func TestPublish_RefusalLeavesNothingToUpload(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, s *Spec)
	}{
		{"a file", func(t *testing.T, s *Spec) { mustWrite(t, filepath.Join(s.Publish, "id_ed25519"), sentinelRaw) }},
		{"a nested directory", func(t *testing.T, s *Spec) {
			mustWrite(t, filepath.Join(s.Publish, "a", "b", "id_ed25519"), sentinelRaw)
		}},
		{"a directory with an allowlisted name", func(t *testing.T, s *Spec) {
			mustWrite(t, filepath.Join(s.Publish, "serial.log", "id_ed25519"), sentinelRaw)
		}},
		{"a publication path that is a file", func(t *testing.T, s *Spec) { mustWrite(t, s.Publish, sentinelRaw) }},
		{"a publication path that is a symlink", func(t *testing.T, s *Spec) {
			mustWrite(t, filepath.Join(filepath.Dir(s.Publish), "elsewhere", "id_ed25519"), sentinelRaw)
			if err := os.Symlink("elsewhere", s.Publish); err != nil {
				t.Fatal(err)
			}
		}},
		{"a directory inside the artifact directory", func(t *testing.T, s *Spec) {
			s.Publish = filepath.Join(s.Artifacts, "publish")
			mustWrite(t, filepath.Join(s.Publish, "id_ed25519"), sentinelRaw)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, host := publishSpec(t), publishHost(t)
			tc.plant(t, spec)
			result, err := host.runner().Run(spec, nil)
			if err == nil || result.ExitCode != ExitSpec || len(host.calls) != 0 {
				t.Fatalf("exit %d, err %v, calls %v; want a refusal before any work", result.ExitCode, err, host.calls)
			}
			if info, err := os.Stat(spec.Publish); err == nil && !info.IsDir() {
				t.Errorf("%s is still there to upload", spec.Publish)
			} else {
				assertAbsent(t, spec.Publish, sentinelRaw)
			}
			found := false
			walkErr := filepath.WalkDir(filepath.Dir(spec.Artifacts), func(path string, d os.DirEntry, err error) error {
				if err != nil || !d.Type().IsRegular() {
					return err
				}
				data, err := os.ReadFile(path)
				found = found || string(data) == sentinelRaw
				return err
			})
			if walkErr != nil || !found {
				t.Errorf("the refused content was destroyed, not moved (walk: %v)", walkErr)
			}
		})
	}
}

// A rename cannot cross filesystems, so there is a second place to move to, and
// an error that says so when neither works.
func TestSetAside_Fallback(t *testing.T) {
	root := t.TempDir()
	dir, missing := filepath.Join(root, "publish"), filepath.Join(root, "missing")
	mustWrite(t, filepath.Join(dir, "disk.raw"), sentinelRaw)
	if err := setAside(dir, []string{"disk.raw"}, missing); err == nil || !strings.Contains(err.Error(), "do not upload") {
		t.Errorf("err = %v, want a warning not to upload", err)
	}
	if err := setAside(dir, []string{"disk.raw"}, missing, root); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, dir, sentinelRaw)
	if moved, err := filepath.Glob(filepath.Join(root, "unpublished-*", "disk.raw")); err != nil || len(moved) != 1 {
		t.Errorf("moved = %v, %v", moved, err)
	}
}

// workflowStep is the part of a workflow step these tests run or read.
type workflowStep struct {
	Name string            `yaml:"name"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
}

// bootSteps returns the steps of the boot job in vmtest.yml, by name.
func bootSteps(t *testing.T) map[string]workflowStep {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "vmtest.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs struct {
			Boot struct {
				Steps []workflowStep `yaml:"steps"`
			} `yaml:"boot"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	steps := map[string]workflowStep{}
	for _, step := range workflow.Jobs.Boot.Steps {
		steps[step.Name] = step
	}
	return steps
}

// uploadSet runs the workflow's own selection step in workspace and returns
// what its upload step would then take, as paths relative to workspace, and
// what its summary step would print.
func uploadSet(t *testing.T, workspace string) (files []string, summary string) {
	t.Helper()
	steps := bootSteps(t)
	run := func(name string) {
		step := exec.Command("bash", "-e", "-c", steps[name].Run)
		step.Dir = workspace
		step.Env = append(os.Environ(), "GITHUB_STEP_SUMMARY="+filepath.Join(workspace, "summary.md"))
		if out, err := step.CombinedOutput(); err != nil {
			t.Fatalf("the workflow step %q: %v\n%s", name, err, out)
		}
	}
	run("Select the evidence")
	run("Summarise")
	for _, pattern := range strings.Fields(steps["Upload the evidence"].With["path"]) {
		matches, err := filepath.Glob(filepath.Join(workspace, pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range matches {
			// An upload takes everything below a directory that it matches.
			err := filepath.WalkDir(match, func(path string, entry os.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				rel, err := filepath.Rel(workspace, path)
				files = append(files, rel)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	slices.Sort(files)
	data, err := os.ReadFile(filepath.Join(workspace, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	return files, string(data)
}

// workflowSpec is a spec with the directories that vmtest.yml gives the gate.
func workflowSpec(t *testing.T) (spec *Spec, workspace string) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		testenv.Skip(t, "jq", err.Error())
	}
	spec, workspace = publishSpec(t), t.TempDir()
	spec.Artifacts = filepath.Join(workspace, "vmtest-out")
	spec.Publish = filepath.Join(workspace, "vmtest-evidence", "gate")
	return spec, workspace
}

// The upload runs whatever corral said, and it matches names. Content that
// corral could not move away can have one of those names, so the workflow must
// take only what corral wrote.
func TestPublish_WorkflowUploadsOnlyWhatCorralWrote(t *testing.T) {
	const uploaded = "vmtest-upload/gate/"
	// Where a test leaves a sentinel under every name the upload matches.
	plantAll := func(t *testing.T, dir string) {
		for _, text := range publishedText {
			mustWrite(t, filepath.Join(dir, text.name), sentinelRaw)
		}
		mustWrite(t, filepath.Join(dir, ReceiptFile), sentinelRaw)
	}
	for _, tc := range []struct {
		name string
		// before plants ahead of the run, during while the guest is up.
		before, during func(t *testing.T, s *Spec)
		want           []string
	}{
		{name: "a clean run", want: []string{uploaded + ReceiptFile}},
		{name: "a planted log that cannot be moved",
			during: func(t *testing.T, s *Spec) { mustWrite(t, filepath.Join(s.Publish, "serial.log"), sentinelRaw) },
			want:   []string{uploaded + ReceiptFile}},
		{name: "a planted receipt that cannot be moved",
			during: func(t *testing.T, s *Spec) { mustWrite(t, filepath.Join(s.Publish, ReceiptFile), sentinelRaw) },
			want:   nil},
		{name: "a replaced directory that cannot be moved",
			during: func(t *testing.T, s *Spec) {
				if err := os.Rename(s.Publish, s.Publish+".old"); err != nil {
					t.Fatal(err)
				}
				plantAll(t, s.Publish)
			}},
		{name: "a refused directory with an allowlisted name that cannot be moved",
			before: func(t *testing.T, s *Spec) {
				mustWrite(t, filepath.Join(s.Publish, "serial.log", "id_ed25519"), sentinelRaw)
			}},
		{name: "a symlinked publication path that cannot be moved",
			before: func(t *testing.T, s *Spec) {
				outside := t.TempDir()
				plantAll(t, outside)
				if err := errors.Join(os.MkdirAll(filepath.Dir(s.Publish), 0o755), os.Symlink(outside, s.Publish)); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a publication directory around the artifacts",
			before: func(t *testing.T, s *Spec) {
				plantAll(t, s.Publish)
				s.Artifacts = filepath.Join(s.Publish, "out")
			}},
		{name: "an invalid spec",
			before: func(t *testing.T, s *Spec) {
				plantAll(t, s.Publish)
				s.Bootc = ""
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, workspace := workflowSpec(t)
			host := publishHost(t)
			rename = func(string, string) error { return errors.New("sentinel: device or resource busy") }
			t.Cleanup(func() { rename = os.Rename })
			if tc.before != nil {
				tc.before(t, spec)
			}
			host.diagnose = func(string) {
				if tc.during != nil {
					tc.during(t, spec)
				}
			}
			_, err := host.runner().Run(spec, nil)
			if planted := tc.before != nil || tc.during != nil; planted != (err != nil) {
				t.Fatalf("err = %v", err)
			}
			files, summary := uploadSet(t, workspace)
			if !slices.Equal(files, tc.want) {
				t.Errorf("the workflow uploads %v, want %v", files, tc.want)
			}
			assertAbsent(t, filepath.Join(workspace, "vmtest-upload"), sentinelRaw)
			if strings.Contains(summary, sentinelRaw) {
				t.Errorf("the job summary holds the sentinel:\n%s", summary)
			}
		})
	}
}

// Corral may be killed before it can refuse or export anything, or never start.
// An earlier run's result must not speak for that run.
func TestPublish_WorkflowUploadsNothingFromAnUnfinishedRun(t *testing.T) {
	spec, workspace := workflowSpec(t)
	mustWrite(t, filepath.Join(spec.Publish, "serial.log"), sentinelRaw)
	if files, summary := uploadSet(t, workspace); len(files) != 0 || strings.Contains(summary, sentinelRaw) {
		t.Errorf("with no run, the workflow uploads %v and prints %s", files, summary)
	}

	host := publishHost(t)
	if _, err := host.runner().Run(spec, nil); err != nil {
		t.Fatal(err)
	}
	host.diagnose = func(string) {
		// What the workflow would find if the second run stopped here.
		mustWrite(t, filepath.Join(spec.Publish, "serial.log"), sentinelRaw)
		if files, _ := uploadSet(t, workspace); len(files) != 0 {
			t.Errorf("during the second run, the workflow uploads %v", files)
		}
	}
	if _, err := host.runner().Run(spec, nil); err == nil {
		t.Error("a planted log did not fail the run")
	}
}

// The upload names each file as well, and the names are corral's own list.
func TestPublish_WorkflowUploadsOnlyTheAllowlist(t *testing.T) {
	want := []string{"vmtest-upload/*/" + ReceiptFile}
	for _, text := range publishedText {
		want = append(want, "vmtest-upload/*/"+text.name)
	}
	got := strings.Fields(bootSteps(t)["Upload the evidence"].With["path"])
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the workflow uploads %v, want %v", got, want)
	}
}

// A directory corral cannot vouch for is refused before anything is built.
func TestPublish_RefusesUnsafeDirectories(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(t *testing.T, spec *Spec)
	}{
		{"the artifact directory", func(_ *testing.T, s *Spec) { s.Publish = s.Artifacts }},
		{"inside the artifact directory", func(_ *testing.T, s *Spec) { s.Publish = filepath.Join(s.Artifacts, "publish") }},
		{"around the artifact directory", func(_ *testing.T, s *Spec) { s.Publish = filepath.Dir(s.Artifacts) }},
		{"a symlink", func(t *testing.T, s *Spec) {
			if err := os.Symlink(t.TempDir(), s.Publish); err != nil {
				t.Fatal(err)
			}
		}},
		{"a directory with other files", func(t *testing.T, s *Spec) { mustWrite(t, filepath.Join(s.Publish, "disk.raw"), "x") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, host := publishSpec(t), publishHost(t)
			tc.alter(t, spec)
			result, err := host.runner().Run(spec, nil)
			if err == nil || result.ExitCode != ExitSpec || len(host.calls) != 0 {
				t.Errorf("exit %d, err %v, calls %v; want a refusal before any work", result.ExitCode, err, host.calls)
			}
		})
	}
}

// Both directories may be reused. Nothing an earlier run left may be published
// as this run's.
func TestPublish_ReusedDirectoriesCarryNothingOver(t *testing.T) {
	spec, host := publishSpec(t), publishHost(t)
	mustWrite(t, filepath.Join(spec.Artifacts, "serial.log"), "an earlier boot")
	mustWrite(t, filepath.Join(spec.Artifacts, "diagnostics", "failed-units.txt"), "an earlier boot")
	mustWrite(t, filepath.Join(spec.Publish, "serial.log"), "an earlier boot")
	mustWrite(t, filepath.Join(spec.Publish, ReceiptFile), "an earlier boot")
	if _, err := host.runner().Run(spec, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := publishedNames(t, spec.Publish), []string{ReceiptFile}; !slices.Equal(got, want) {
		t.Errorf("published %v, want %v", got, want)
	}
}

func TestPublish_TextIsBoundedAfterRedaction(t *testing.T) {
	spec, host := publishSpec(t), publishHost(t)
	host.diagnose = func(artifacts string) {
		mustWrite(t, filepath.Join(artifacts, "serial.log"),
			strings.Repeat("a line of the boot log\n", maxTextBytes/10)+"the last words\n")
	}
	if _, err := host.runner().Run(spec, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(spec.Publish, "serial.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxTextBytes || !strings.HasSuffix(string(data), "the last words\n") || !strings.HasPrefix(string(data), "a line") {
		t.Errorf("published %d bytes, want whole lines from the end within %d", len(data), maxTextBytes)
	}
	if files := readReceipt(t, spec).Files; !files[0].Truncated {
		t.Errorf("files = %+v, want the truncation recorded", files)
	}
}

// What a spec file holds is secret however short it is, on a line of its own
// or as the value of a key.
func TestRedactor_ShortAndAssignedValues(t *testing.T) {
	redact := newRedactor(&Spec{
		Files: []File{{Path: "/etc/x", Content: "abc123\n[Unit]\nenabled=true\npin: 'q7w8'\npassword:\n" +
			"{\"a\": \"zx81\", \"b\": \"long-enough-value\"}\n-----BEGIN OPENSSH PRIVATE KEY-----\n}\n"}},
		Kargs:     []string{"rd.luks.passphrase=karg77", "quiet"},
		ExtraRun:  []string{"API_TOKEN=run88 fetch"},
		Provision: []Provision{{Script: "export DB_PASSWORD='hook 99'\nMODE=fast"}},
		Checks:    []string{"login --token=chk55"},
	})
	for _, tc := range []struct{ in, gone string }{
		{"the code is abc123", "abc123"},
		{"abc123 abc123\nabc123", "abc123"},
		{"pin was q7w8.", "q7w8"},
		{"got zx81, then long-enough-value", "zx81"},
		{"got zx81, then long-enough-value", "long-enough-value"},
		{"cmdline karg77", "karg77"},
		{"sent run88", "run88"},
		{"sent hook 99", "hook 99"},
		{"sent chk55", "chk55"},
		// Known text must not hide the shape of somebody else's secret.
		{"password: other-secret", "other-secret"},
		{"-----BEGIN OPENSSH PRIVATE KEY-----\n" + sentinelKeyBody, sentinelKeyBody},
	} {
		if got := redact.text(tc.in); strings.Contains(got, tc.gone) {
			t.Errorf("text(%q) = %q, which still holds %q", tc.in, got, tc.gone)
		}
	}
	for _, kept := range []string{"xabc1234 is another word", "it is true } and quiet", "running in fast mode"} {
		if got := redact.text(kept); got != kept {
			t.Errorf("text(%q) = %q, want it unchanged", kept, got)
		}
	}
}

func TestPublish_ShortFileSecretIsRedacted(t *testing.T) {
	spec, host := publishSpec(t), publishHost(t)
	spec.Files = []File{{Path: "/etc/pin", Content: "abc123\n"}}
	host.derived, host.layerImage, host.hook = true, "localhost/derived", &HookResult{Ran: true}
	host.diagnose = func(artifacts string) {
		mustWrite(t, filepath.Join(artifacts, "serial.log"), "booting\nabc123\n")
	}
	if _, err := host.runner().Run(spec, nil); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, spec.Publish, "abc123")
}

func TestGuestBootID_RejectsAnythingButAnID(t *testing.T) {
	for id, want := range map[string]bool{
		"0f3f6a0e-6c0e-4a53-9f0e-2d8a2f8d0c11": true,
		"":                                     false, "Permission denied": false, "0f3f6a0e-6c0e-4a53-9f0e-2d8a2f8d0c11\nx": false,
	} {
		if bootIDPattern.MatchString(id) != want {
			t.Errorf("%q: match = %v, want %v", id, !want, want)
		}
	}
}

// docSteps returns the steps of the workflow that docs/ci-boot-gate.md tells
// other repositories to copy, by name.
func docSteps(t *testing.T) map[string]workflowStep {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "ci-boot-gate.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(data), "### GitHub Actions\n")
	_, block, _ := strings.Cut(section, "```yaml\n")
	block, _, found := strings.Cut(block, "```")
	if !found {
		t.Fatal("docs/ci-boot-gate.md has no example workflow")
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(block), &workflow); err != nil {
		t.Fatal(err)
	}
	steps := map[string]workflowStep{}
	for _, step := range workflow.Jobs["boot-gate"].Steps {
		steps[step.Name] = step
	}
	return steps
}

// Corral's part ends before the workflow copies the files, and either can be
// changed in between. What was never redacted must not be uploaded, whether it
// is there by a link, by new content or by a new directory. The step fails, and
// still selects the files that are intact.
func TestPublish_WorkflowRefusesWhatChangedAfterTheExport(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	mustWrite(t, outside, sentinelRaw)
	link := func(t *testing.T, target, path string) {
		t.Helper()
		if err := errors.Join(os.RemoveAll(path), os.Symlink(target, path)); err != nil {
			t.Fatal(err)
		}
	}
	const log, receipt = "serial.log", ReceiptFile
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, publish string)
		want   []string
	}{
		{"nothing changed", func(*testing.T, string) {}, []string{receipt, log}},
		{"a log replaced by a symlink", func(t *testing.T, dir string) { link(t, outside, filepath.Join(dir, log)) }, []string{receipt}},
		{"a log replaced by a symlink to the same bytes", func(t *testing.T, dir string) {
			moved := filepath.Join(filepath.Dir(dir), "moved")
			if err := os.Rename(filepath.Join(dir, log), moved); err != nil {
				t.Fatal(err)
			}
			link(t, moved, filepath.Join(dir, log))
		}, []string{receipt}},
		{"a log with other content", func(t *testing.T, dir string) { mustWrite(t, filepath.Join(dir, log), sentinelRaw) }, []string{receipt}},
		{"a receipt with other content", func(t *testing.T, dir string) { mustWrite(t, filepath.Join(dir, receipt), sentinelRaw) }, []string{log}},
		{"a log replaced by a directory", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, log)); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(dir, log, "id_ed25519"), sentinelRaw)
		}, []string{receipt}},
		{"a log that is gone", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, log)); err != nil {
				t.Fatal(err)
			}
		}, []string{receipt}},
		{"a replaced publication directory", func(t *testing.T, dir string) {
			other := t.TempDir()
			mustWrite(t, filepath.Join(other, log), sentinelRaw)
			mustWrite(t, filepath.Join(other, receipt), sentinelRaw)
			link(t, other, dir)
		}, nil},
	} {
		for _, workflow := range []struct {
			name, artifacts, upload string
			steps                   map[string]workflowStep
		}{
			{"vmtest.yml", "vmtest-out", "vmtest-upload/gate", bootSteps(t)},
			{"ci-boot-gate.md", "corral-vmtest-out", "boot-upload", docSteps(t)},
		} {
			t.Run(tc.name+"/"+workflow.name, func(t *testing.T) {
				spec, workspace := workflowSpec(t)
				spec.Artifacts = filepath.Join(workspace, workflow.artifacts)
				host := publishHost(t)
				host.diagnose = func(artifacts string) { mustWrite(t, filepath.Join(artifacts, log), "a boot log\n") }
				if _, err := host.runner().Run(spec, nil); err != nil {
					t.Fatal(err)
				}
				tc.change(t, spec.Publish)

				// The example reads root's files with sudo. These are ours.
				bin := t.TempDir()
				if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				step := exec.Command("bash", "-e", "-c", workflow.steps["Select the evidence"].Run)
				step.Dir = workspace
				step.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				out, err := step.CombinedOutput()

				if intact := len(tc.want) == 2; intact != (err == nil) {
					t.Errorf("the step ended with %v:\n%s", err, out)
				}
				upload := filepath.Join(workspace, workflow.upload)
				var got []string
				if _, err := os.Stat(upload); err == nil {
					got = publishedNames(t, upload)
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("selected %v, want %v\n%s", got, tc.want, out)
				}
				for _, name := range got {
					if info, err := os.Lstat(filepath.Join(upload, name)); err != nil || !info.Mode().IsRegular() {
						t.Errorf("%s is not a regular file (%v)", name, err)
					}
				}
				assertAbsent(t, upload, sentinelRaw)
			})
		}
	}
}
