package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// releaseRepo is a git repository with one release, for next-release.sh.
type releaseRepo struct {
	t   *testing.T
	dir string
}

func newReleaseRepo(t *testing.T, tag string) releaseRepo {
	t.Helper()
	r := releaseRepo{t, t.TempDir()}
	r.git("init", "-q")
	r.commit("feat: start", "main.go")
	r.git("tag", "-a", tag, "-m", tag)
	r.git("tag", "plugins-abc")
	return r
}

func (r releaseRepo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = r.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r releaseRepo) commit(message, file string) {
	r.t.Helper()
	path := filepath.Join(r.dir, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(message), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", "-A")
	r.git("commit", "-q", "-m", message)
}

func (r releaseRepo) next(age time.Duration) string {
	r.t.Helper()
	script, err := filepath.Abs("../.github/scripts/next-release.sh")
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command("bash", script)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "NOW="+strconv.FormatInt(time.Now().Add(age).Unix(), 10))
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("next-release.sh: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestNextRelease_VersionFollowsTheCommits(t *testing.T) {
	const month = 30 * 24 * time.Hour
	for _, tc := range []struct {
		name, last string
		age        time.Duration
		commits    [][2]string // message, file
		want       string
	}{
		{"nothing new", "v0.9.0", month, nil, ""},
		{"fix", "v0.9.0", month, [][2]string{{"fix(web): a", "pkg/a.go"}}, "v0.9.1"},
		{"feat wins over fix", "v0.9.9", month, [][2]string{{"feat: a", "pkg/a.go"}, {"fix: b", "pkg/b.go"}}, "v0.10.0"},
		{"breaking before 1.0", "v0.9.1", month, [][2]string{{"fix!: a", "cmd/a.go"}}, "v0.10.0"},
		{"breaking after 1.0", "v1.2.3", month, [][2]string{{"feat: a\n\nBREAKING CHANGE: b", "cmd/a.go"}}, "v2.0.0"},
		{"emoji", "v0.9.0", month, [][2]string{{"🐛 fix: a", "pkg/a.go"}}, "v0.9.1"},
		{"chore", "v0.9.0", month, [][2]string{{"chore: a", "pkg/a.go"}}, ""},
		{"not in the binary", "v0.9.0", month, [][2]string{
			{"feat(desktop): a", "desktop/a.rs"}, {"fix(docs): b", "docs/b.md"},
			{"fix(plugin): c", "cmd/corral-x/main.go"}, {"fix: d", "pkg/d_test.go"}}, ""},
		{"too soon", "v0.9.0", time.Hour, [][2]string{{"feat: a", "pkg/a.go"}}, ""},
		{"security does not wait", "v0.9.0", time.Hour, [][2]string{{"fix(security): a", "pkg/a.go"}}, "v0.9.1"},
		{"written notes choose the version", "v0.9.0", time.Hour, [][2]string{
			{"feat: a", "pkg/a.go"}, {"docs: b", "docs/releases/v0.9.1.md"}, {"docs: c", "docs/releases/v0.8.0.md"}}, "v0.9.1"},
		{"notes of the last release", "v0.9.0", month, [][2]string{{"docs: a", "docs/releases/v0.9.0.md"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReleaseRepo(t, tc.last)
			for _, c := range tc.commits {
				r.commit(c[0], c[1])
			}
			if got := r.next(tc.age); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWaitForChecks_OnlyAGreenCommitPasses(t *testing.T) {
	const good = "test\tcompleted\tsuccess\nlint\tcompleted\tsuccess\nauto-release\tin_progress\tnone\n"
	for _, tc := range []struct {
		name, runs string
		ok         bool
	}{
		{"green", good + "e2e\tcompleted\tskipped\n", true},
		{"desktop is not released", good + "desktop\tcompleted\tfailure\n", true},
		{"a failure", good + "e2e\tcompleted\tfailure\n", false},
		{"cancelled", good + "e2e\tcompleted\tcancelled\n", false},
		{"still running", good + "e2e\tin_progress\tnone\n", false},
		{"test was skipped", "test\tcompleted\tskipped\nlint\tcompleted\tsuccess\n", false},
		{"no checks", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf '%s' \"$RUNS\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "../.github/scripts/wait-for-checks.sh", "abc")
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"),
				"RUNS="+tc.runs, "GH_REPO=o/r", "SELF=auto-release", "TRIES=2", "PAUSE=0")
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok {
				t.Errorf("err = %v, want ok = %v\n%s", err, tc.ok, out)
			}
		})
	}
}
