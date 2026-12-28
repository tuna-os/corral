package sunshine

// TestLive runs the guest scripts and `corral-sunshine stream` against a real
// Sunshine and a real Moonlight (.github/workflows/sunshine-live.yml). It is
// skipped unless CORRAL_SUNSHINE_LIVE names the corral-sunshine program. It
// needs:
//
//   - sunshine on PATH, with the Sunshine package installed, and no settings
//     of it in $XDG_CONFIG_HOME (use a throwaway HOME);
//   - DISPLAY, a virtual X display;
//   - CORRAL_SUNSHINE_LIVE_MOONLIGHT, the Moonlight program;
//   - CORRAL_SUNSHINE_LIVE_LOGS, a folder for the logs.
//
// CORRAL_SUNSHINE_LIVE_ENCODER is optional: Sunshine's encoder, "software" by
// default. With another one (vaapi) the test also fails when Sunshine's
// log does not show that encoder picked (.github/workflows/sunshine-gpu.yml).
//
// There is no systemd: the test starts Sunshine where setup starts the service.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// liveGuest runs the scripts of Setup on this computer.
type liveGuest struct {
	t       *testing.T
	log     string // Sunshine's output, which keeps every start
	from    int    // where the output of the latest start begins in log
	encoder string // Sunshine's encoder setting
	scripts []string
	stop    func()
}

func (g *liveGuest) Run(ctx context.Context, script, stdin string) ([]byte, error) {
	g.scripts = append(g.scripts, script)
	switch script {
	case installScript:
		g.t.Fatal("the probe did not see the installed Sunshine package")
	case startScript, restartScript:
		g.start()
		script = "set -e\n" + configDir + `cert="$conf/credentials/cacert.pem"
i=0
while [ ! -s "$cert" ]; do i=$((i+1)); [ "$i" -le 60 ]; sleep 1; done
` + fingerprintScript
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Stdin = strings.NewReader(stdin)
	return cmd.CombinedOutput()
}

// start (re)starts Sunshine with its encoder and waits for its web API.
func (g *liveGuest) start() {
	g.t.Helper()
	if g.stop != nil {
		g.stop()
	}
	out, err := os.OpenFile(g.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		g.t.Fatal(err)
	}
	// The log keeps the earlier starts: later checks look only at this one.
	g.from = len(read(g.t, g.log))
	const ready = "Configuration UI available"
	// The tray icon needs a desktop, which there is none of.
	cmd := exec.Command("sunshine", "encoder="+g.encoder, "system_tray=disabled")
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		g.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	g.stop = func() {
		g.stop = nil
		_ = cmd.Process.Kill()
		<-done
		_ = out.Close()
	}
	waitFor(g.t, "Sunshine's web API", func() bool {
		select {
		case err := <-done:
			done <- err
			g.t.Fatalf("Sunshine stopped: %v", err)
		default:
		}
		return strings.Contains(g.current(), ready)
	})
}

// current is the output of the latest start of Sunshine, the one that serves
// the stream.
func (g *liveGuest) current() string {
	g.t.Helper()
	return read(g.t, g.log)[g.from:]
}

// encoderProblem says why Sunshine's log does not show that it picked encoder,
// or returns "" when it does. log is the output of one start: an earlier start
// that picked it must not hide a later one that did not. Sunshine
// (src/video.cpp, probe) logs "Found H.264 encoder: <codec> [<encoder>]", as
// "h264_vaapi [vaapi]", once, for the encoder it chose. When the encoder of the
// setting does not work it first logs "Couldn't find any working encoder
// matching [<encoder>]" and then chooses another one, so a fallback shows as
// that error or as a line for another encoder. Both fail the check. If no line
// names an encoder at all, the message has the end of the log, in case the
// wording differs in the Sunshine version under test.
func encoderProblem(log, encoder string) string {
	if encoder == "software" {
		return ""
	}
	var found []string
	var picked string
	lines := strings.Split(log, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "Couldn't find any working encoder matching ["+encoder+"]") {
			return "Sunshine could not use the " + encoder + " encoder: " + line
		}
		if _, rest, ok := strings.Cut(line, "Found H.264 encoder: "); ok {
			found = append(found, line)
			picked = ""
			if i := strings.LastIndex(rest, "["); i >= 0 {
				picked = strings.TrimSuffix(rest[i+1:], "]")
			}
		}
	}
	if picked == encoder {
		return ""
	}
	if len(found) > 0 {
		return "Sunshine did not pick the " + encoder + " encoder: " + strings.Join(found, "; ")
	}
	tail := lines
	if len(tail) > 60 {
		tail = tail[len(tail)-60:]
	}
	return "no line shows that Sunshine picked the " + encoder + " encoder. End of its log:\n" +
		strings.Join(tail, "\n")
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(90 * time.Second); !ok(); time.Sleep(500 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s after 90s", what)
		}
	}
}

func TestLive(t *testing.T) {
	program := os.Getenv("CORRAL_SUNSHINE_LIVE")
	if program == "" {
		t.Skip("CORRAL_SUNSHINE_LIVE is not set")
	}
	moonlight, logs := os.Getenv("CORRAL_SUNSHINE_LIVE_MOONLIGHT"), os.Getenv("CORRAL_SUNSHINE_LIVE_LOGS")
	if moonlight == "" || logs == "" {
		t.Fatal("set CORRAL_SUNSHINE_LIVE_MOONLIGHT and CORRAL_SUNSHINE_LIVE_LOGS")
	}
	if os.Getenv("XDG_CONFIG_HOME") == "" {
		t.Fatal("set XDG_CONFIG_HOME to a throwaway folder")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	encoder := os.Getenv("CORRAL_SUNSHINE_LIVE_ENCODER")
	if encoder == "" {
		encoder = "software"
	}
	guest := &liveGuest{t: t, log: filepath.Join(logs, "sunshine.log"), encoder: encoder}
	t.Cleanup(func() {
		if guest.stop != nil {
			guest.stop()
		}
	})
	path := filepath.Join(t.TempDir(), "settings.json")
	setup := func(reset bool) Settings {
		t.Helper()
		var log bytes.Buffer
		err := Setup{Guest: guest, Path: path, Reset: reset, Log: &log}.Run(ctx)
		t.Logf("setup: %s", log.String())
		if err != nil {
			t.Fatalf("setup: %v", err)
		}
		s, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if s.User != adminUser || s.Password == "" || s.Fingerprint == "" || s.Unconfirmed || s.Restart {
			t.Fatal("setup did not save the account and the fingerprint")
		}
		return s
	}
	first := setup(false)
	// A second account: the salt of the first one must not pass for it, and
	// the restarted Sunshine must take the new password.
	saved := setup(true)
	if saved.Password == first.Password {
		t.Fatal("--reset-account kept the password")
	}

	// Sunshine exits 0 when it cannot save an account; the salt tells.
	conf := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "sunshine")
	state := filepath.Join(conf, "sunshine_state.json")
	before := read(t, state)
	chmod := func(file, dir os.FileMode) {
		t.Helper()
		if err := os.Chmod(state, file); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(conf, dir); err != nil {
			t.Fatal(err)
		}
	}
	chmod(0o400, 0o500)
	out, err := guest.Run(ctx, accountScript, "another-password\n")
	chmod(0o600, 0o700)
	if err == nil || !strings.Contains(string(out), "Sunshine did not save the account") {
		t.Fatalf("an account that cannot be saved: %v: %s", err, out)
	}
	if read(t, state) != before {
		t.Fatal("the read-only state file changed")
	}

	if exec.CommandContext(ctx, moonlight, "list", "127.0.0.1").Run() == nil {
		t.Fatal("moonlight is paired before the test paired it")
	}

	// stream pairs, and then shows the desktop until the person leaves it.
	clientLog, err := os.Create(filepath.Join(logs, "moonlight.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = clientLog.Close() }()
	stream := exec.CommandContext(ctx, program, "stream", "--moonlight", moonlight, "127.0.0.1")
	stream.Env = append(os.Environ(), "CORRAL_SUNSHINE_USER="+saved.User,
		"CORRAL_SUNSHINE_PASSWORD="+saved.Password, "CORRAL_SUNSHINE_FINGERPRINT="+saved.Fingerprint)
	stream.Stdout, stream.Stderr = clientLog, clientLog // no stdin: nobody types a PIN
	stream.WaitDelay = 5 * time.Second
	if err := stream.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- stream.Wait() }()
	defer func() {
		// As Ctrl-C does: corral-sunshine then stops Moonlight.
		_ = stream.Process.Signal(os.Interrupt)
		<-ended
	}()
	waitFor(t, "stream session in Sunshine's log", func() bool {
		select {
		case err := <-ended:
			ended <- err
			t.Fatalf("stream ended: %v", err)
		default:
		}
		sunshineLog := guest.current()
		return strings.Contains(sunshineLog, "New streaming session started") &&
			strings.Contains(sunshineLog, "CLIENT CONNECTED")
	})
	if !strings.Contains(read(t, clientLog.Name()), "you do not need to type the PIN") {
		t.Fatal("stream did not pair")
	}
	if problem := encoderProblem(guest.current(), encoder); problem != "" {
		t.Fatal(problem)
	}
	apps, err := exec.CommandContext(ctx, moonlight, "list", "127.0.0.1").CombinedOutput()
	if err != nil || !strings.Contains(string(apps), "Desktop") {
		t.Fatalf("moonlight list after the pairing: %v: %s", err, apps)
	}
}
