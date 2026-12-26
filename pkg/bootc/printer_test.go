package bootc

import (
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/ippshare"
)

// printerProgram runs the guest's program with a port that is there.
func printerProgram(t *testing.T, address string, env ...string) (port string, stop, exits func()) {
	t.Helper()
	return printerProgramHolding(t, "3600", address, env...)
}

// printerProgramHolding is printerProgram with the seconds for which a job keeps
// the queue of a printer that does not answer.
func printerProgramHolding(t *testing.T, hold, address string, env ...string) (port string, stop, exits func()) {
	return printerProgramWithArgs(t, []string{address, "0.05", "0.5", hold}, env...)
}

func printerProgramWithArgs(t *testing.T, args []string, env ...string) (port string, stop, exits func()) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	tmp := t.TempDir()
	script := filepath.Join(tmp, "printer.py")
	port = filepath.Join(tmp, "port")
	for name, data := range map[string]string{script: printerScript, port: ""} {
		if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The interval and the timeout of a check, in seconds.
	command := []string{"-I", script}
	if args[0] != "--local" {
		command = append(command, port)
	}
	cmd := exec.Command(python, append(command, args...)...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var stopped bool
	wait := func() {
		if stopped {
			return
		}
		stopped = true
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the program: %v", err)
			}
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			t.Error("the program does not stop")
		}
	}
	// stop ends the service, and exits waits for a program that ends by itself.
	stop = func() {
		if !stopped {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		wait()
	}
	t.Cleanup(stop)
	return port, stop, wait
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	end := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// What the computer's end of the port does.
const (
	noComputer int32 = iota
	printer
	folder
	hangs
	printerGone
)

// printerGuest has a fake printer on the port and a fake CUPS.
type printerGuest struct {
	t       *testing.T
	address string
	mode    atomic.Int32
	checks  atomic.Int32
	// fail is the number of checks that get no answer, before mode counts again.
	fail atomic.Int32
	// uuid and model are the printer-uuid and the printer-make-and-model.
	uuid, model atomic.Value
	dir         string
	env         []string
}

// A job is unfinished while there is a file "jobs". CUPS does not list the jobs
// while there is a file "mute". While there is a file "down", the scheduler does
// not run. The next lpstat -v says what is in a file "glitch", and fails.
const fakeLpstat = `#!/bin/sh
if [ "$1" = -r ]; then
  [ -f "$FAKE_CUPS/down" ] && echo 'scheduler is not running' || echo 'scheduler is running'
  exit 0
fi
if [ "$1" = -v ] && [ -f "$FAKE_CUPS/glitch" ]; then
  cat "$FAKE_CUPS/glitch" >&2
  rm "$FAKE_CUPS/glitch"
  exit 1
fi
# lpstat says the same when it cannot reach the scheduler as for no such queue.
if [ -f "$FAKE_CUPS/down" ]; then
  echo 'lpstat: Invalid destination name in list "corral".' >&2
  exit 1
elif [ "$1" = -o ] && [ -f "$FAKE_CUPS/queue" ]; then
  [ ! -f "$FAKE_CUPS/mute" ] || { echo 'lpstat: Bad file descriptor' >&2; exit 1; }
  [ ! -f "$FAKE_CUPS/jobs" ] || echo 'corral-1 root 1024 Sat 26 Dec 2026'
elif [ -f "$FAKE_CUPS/queue" ]; then
  echo "device for corral: $(cat "$FAKE_CUPS/queue")"
else
  echo 'lpstat: Invalid destination name in list "corral".' >&2
  exit 1
fi
`

const fakeLpadmin = `#!/bin/sh
echo "$*" >>"$FAKE_CUPS/calls"
[ ! -f "$FAKE_CUPS/down" ] || { echo 'lpadmin: Bad file descriptor' >&2; exit 1; }
case $1 in
  -p)
    [ ! -f "$FAKE_CUPS/broken" ] || exit 1
    echo "$5" >"$FAKE_CUPS/queue"
    # CUPS makes the queue before it asks the printer for its driver.
    [ ! -f "$FAKE_CUPS/half" ] || exit 1 ;;
  -x) rm "$FAKE_CUPS/queue" ;;
esac
`

func newPrinterGuest(t *testing.T) *printerGuest {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the program is for a Linux guest")
	}
	g := &printerGuest{t: t, dir: t.TempDir()}
	for name, script := range map[string]string{"lpstat": fakeLpstat, "lpadmin": fakeLpadmin} {
		if err := os.WriteFile(filepath.Join(g.dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	g.env = []string{"PATH=" + g.dir + ":" + os.Getenv("PATH"), "FAKE_CUPS=" + g.dir}
	release := make(chan struct{})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g.address = listener.Addr().String()
	server := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.checks.Add(1)
		body, _ := io.ReadAll(r.Body)
		mode := g.mode.Load()
		if g.fail.Add(-1) >= 0 {
			mode = noComputer
		}
		switch mode {
		case noComputer:
			panic(http.ErrAbortHandler)
		case folder:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		case hangs:
			<-release
			return
		}
		// Get-Printer-Attributes of IPP.
		if r.URL.Path != "/ipp/print" || r.Header.Get("Content-Type") != "application/ipp" ||
			len(body) < 9 || binary.BigEndian.Uint16(body[2:]) != 0x000b {
			t.Errorf("the check is %s %q", r.URL.Path, body)
		}
		answer := []byte{2, 0, 0, 0, 0, 0, 0, 0}
		if mode == printerGone {
			answer[2], answer[3] = 0x05, 0x02
		}
		copy(answer[4:8], body[4:8])
		answer = append(answer, 0x04) // the attributes of the printer
		for _, a := range []struct {
			tag   byte
			name  string
			value *atomic.Value
		}{{0x45, "printer-uuid", &g.uuid}, {0x41, "printer-make-and-model", &g.model}} {
			if v, _ := a.value.Load().(string); v != "" {
				answer = binary.BigEndian.AppendUint16(append(answer, a.tag), uint16(len(a.name)))
				answer = binary.BigEndian.AppendUint16(append(answer, a.name...), uint16(len(v)))
				answer = append(answer, v...)
			}
		}
		answer = append(answer, 3)
		w.Header().Set("Content-Type", "application/ipp")
		_, _ = w.Write(answer)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { close(release); _ = server.Close() })
	return g
}

func (g *printerGuest) file(name string) string {
	data, err := os.ReadFile(filepath.Join(g.dir, name))
	if err != nil && !os.IsNotExist(err) {
		g.t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func (g *printerGuest) write(name, data string) {
	if err := os.WriteFile(filepath.Join(g.dir, name), []byte(data), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *printerGuest) uri() string {
	_, port, _ := net.SplitHostPort(g.address)
	return "ipp://localhost:" + port + "/ipp/print"
}

// more waits for this many further checks.
func (g *printerGuest) more(n int32) {
	want := g.checks.Load() + n
	eventually(g.t, "more checks", func() bool { return g.checks.Load() >= want })
}

func (g *printerGuest) added() string { return "-p corral -E -v " + g.uri() + " -m everywhere" }
func (g *printerGuest) has() bool     { return g.file("queue") == g.uri() }
func (g *printerGuest) none() bool    { return g.file("queue") == "" }
func (g *printerGuest) calls() []string {
	return strings.FieldsFunc(g.file("calls"), func(r rune) bool { return r == '\n' })
}

func TestPrinterScript_AddsKeepsAndDropsThePrinter(t *testing.T) {
	g := newPrinterGuest(t)
	g.mode.Store(printer)
	printerProgram(t, g.address, g.env...)
	eventually(t, "the queue is added", g.has)
	g.more(10)
	if got := g.calls(); len(got) != 1 || got[0] != g.added() {
		t.Fatalf("lpadmin ran as %q", got)
	}
	g.mode.Store(noComputer)
	eventually(t, "the queue is removed", g.none)
	g.more(10)
	if got := g.calls(); len(got) != 2 || got[1] != "-x corral" {
		t.Fatalf("lpadmin ran as %q", got)
	}
	g.mode.Store(printer)
	eventually(t, "the queue is added again", g.has)
}

func TestPrinterScript_LocalModeAddsAndDropsThePrinter(t *testing.T) {
	g := newPrinterGuest(t)
	localURI := "ipp://10.0.2.100:631/ipp/print"
	g.mode.Store(printer)
	printerProgramWithArgs(t, []string{"--local", g.address, localURI, "0.05", "0.5", "3600"}, g.env...)
	eventually(t, "the local queue is added", func() bool { return g.file("queue") == localURI })
	g.more(5)
	if got := g.calls(); len(got) != 1 || got[0] != "-p corral -E -v "+localURI+" -m everywhere" {
		t.Fatalf("lpadmin ran as %q", got)
	}
	g.mode.Store(noComputer)
	eventually(t, "the local queue is removed", g.none)
	if got := g.calls(); len(got) != 2 || got[1] != "-x corral" {
		t.Fatalf("lpadmin ran as %q", got)
	}
}

func TestPrinterScript_LocalModeDoesNothingWithoutAComputerPrinter(t *testing.T) {
	g := newPrinterGuest(t)
	g.mode.Store(noComputer)
	printerProgramWithArgs(t, []string{"--local", g.address, "ipp://10.0.2.100:631/ipp/print", "0.05", "0.5", "3600"}, g.env...)
	g.more(5)
	if got := g.calls(); len(got) != 0 || !g.none() {
		t.Errorf("lpadmin ran as %q with no printer", got)
	}
}

func TestPrinterScript_OnlyAPrinterCounts(t *testing.T) {
	for name, mode := range map[string]int32{"a folder": folder, "a hang": hangs, "a refusal": printerGone, "no computer": noComputer} {
		t.Run(name, func(t *testing.T) {
			g := newPrinterGuest(t)
			g.mode.Store(mode)
			printerProgram(t, g.address, g.env...)
			g.more(5)
			if got := g.calls(); len(got) != 0 {
				t.Errorf("lpadmin ran as %q", got)
			}
			// A queue from before a restart goes.
			g = newPrinterGuest(t)
			g.mode.Store(mode)
			g.write("queue", g.uri())
			printerProgram(t, g.address, g.env...)
			eventually(t, "the old queue is removed", g.none)
		})
	}
}

func TestPrinterScript_LeavesTheQueueOfSomebodyElse(t *testing.T) {
	g := newPrinterGuest(t)
	g.write("queue", "socket://192.0.2.1")
	g.mode.Store(printer)
	_, stop, _ := printerProgram(t, g.address, g.env...)
	g.more(8)
	g.mode.Store(noComputer)
	g.more(8)
	stop()
	if got := g.calls(); len(got) != 0 || g.file("queue") != "socket://192.0.2.1" {
		t.Errorf("lpadmin ran as %q", got)
	}
}

func TestPrinterScript_TriesAFailedLpadminLater(t *testing.T) {
	g := newPrinterGuest(t)
	g.write("broken", "")
	g.mode.Store(printer)
	printerProgram(t, g.address, g.env...)
	eventually(t, "lpadmin runs", func() bool { return len(g.calls()) > 0 })
	g.more(5)
	if got := g.calls(); len(got) != 1 {
		t.Fatalf("lpadmin ran as %q", got)
	}
	if err := os.Remove(filepath.Join(g.dir, "broken")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the queue is added", g.has)
}

// noPrinterYet starts the program in a guest that shares nothing, and waits until
// it has seen that no queue of its own is there.
func noPrinterYet(t *testing.T) (g *printerGuest, stop func()) {
	t.Helper()
	g = newPrinterGuest(t)
	_, stop, _ = printerProgram(t, g.address, g.env...)
	g.more(6)
	return g, stop
}

func TestPrinterScript_DropsTheHalfMadeQueueOfAFailedAdd(t *testing.T) {
	g, _ := noPrinterYet(t)
	g.write("half", "")
	g.mode.Store(printer)
	// While the printer is still there.
	eventually(t, "the queue is removed", func() bool { return len(g.calls()) >= 2 && g.none() })
	if got := g.calls(); got[0] != g.added() || got[1] != "-x corral" {
		t.Fatalf("lpadmin ran as %q", got)
	}
}

// lpadmin that took too long is killed, and cupsd can finish the queue later.
func TestPrinterScript_DropsAQueueThatComesAfterAFailedAdd(t *testing.T) {
	for _, what := range []string{"the printer goes", "the service stops"} {
		t.Run(what, func(t *testing.T) {
			g, stop := noPrinterYet(t)
			g.write("broken", "")
			g.mode.Store(printer)
			eventually(t, "lpadmin runs", func() bool { return len(g.calls()) > 0 })
			// The program looks for a queue right after the failure. The one
			// that comes later is to come after that look.
			g.more(2)
			g.write("queue", g.uri())
			if what == "the service stops" {
				stop()
			} else {
				g.mode.Store(noComputer)
				eventually(t, "the queue is removed", g.none)
			}
			if !g.none() {
				t.Error("the queue is still there")
			}
		})
	}
}

func TestPrinterScript_DropsTheQueueWhenItOrThePortGoes(t *testing.T) {
	for _, what := range []string{"the service stops", "the port goes"} {
		t.Run(what, func(t *testing.T) {
			g := newPrinterGuest(t)
			g.mode.Store(printer)
			port, stop, exits := printerProgram(t, g.address, g.env...)
			eventually(t, "the queue is added", g.has)
			if what == "the port goes" {
				if err := os.Remove(port); err != nil {
					t.Fatal(err)
				}
				exits()
			} else {
				stop()
			}
			if !g.none() {
				t.Error("the queue is still there")
			}
		})
	}
}

// A check can fail while the printer prints: the job fills the port that the
// check shares, or the printer takes no second request. CUPS cancels the jobs of
// a queue that is removed.
func TestPrinterScript_KeepsTheQueueWhileAJobPrints(t *testing.T) {
	for name, tc := range map[string]struct {
		mode int32
		mute bool
	}{
		"a check takes too long":  {mode: hangs},
		"the printer is busy":     {mode: printerGone},
		"the port closes":         {mode: noComputer},
		"CUPS does not list jobs": {mode: hangs, mute: true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newPrinterGuest(t)
			g.mode.Store(printer)
			printerProgram(t, g.address, g.env...)
			eventually(t, "the queue is added", g.has)
			g.write("jobs", "")
			if tc.mute {
				g.write("mute", "")
			}
			g.mode.Store(tc.mode)
			g.more(8)
			if got := g.calls(); len(got) != 1 || !g.has() {
				t.Fatalf("lpadmin ran as %q", got)
			}
			// The job ends, with the printer still away.
			for _, file := range []string{"jobs", "mute"} {
				if err := os.Remove(filepath.Join(g.dir, file)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			eventually(t, "the queue is removed", g.none)
		})
	}
}

// CUPS can be down when the printer goes, and lpstat then answers as if there
// were no queue.
func TestPrinterScript_DropsTheQueueAfterCUPSWasDown(t *testing.T) {
	for _, what := range []string{"added by this run", "from before a restart"} {
		t.Run(what, func(t *testing.T) {
			g := newPrinterGuest(t)
			if what == "added by this run" {
				g.mode.Store(printer)
			} else {
				g.write("down", "")
				g.write("queue", g.uri())
			}
			printerProgram(t, g.address, g.env...)
			eventually(t, "the queue is there", g.has)
			g.more(2)
			g.write("down", "")
			g.mode.Store(noComputer)
			g.more(8)
			if err := os.Remove(filepath.Join(g.dir, "down")); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the queue is removed", g.none)
		})
	}
}

// An lpstat that fails once does not say that the queue has no job.
func TestPrinterScript_KeepsTheQueueOfAJobWhenLpstatFailsOnce(t *testing.T) {
	for name, message := range map[string]string{
		"an error":                  "lpstat: Bad file descriptor",
		"CUPS starts again just so": `lpstat: Invalid destination name in list "corral".`,
	} {
		t.Run(name, func(t *testing.T) {
			g := newPrinterGuest(t)
			g.mode.Store(printer)
			printerProgram(t, g.address, g.env...)
			eventually(t, "the queue is added", g.has)
			g.more(2)
			g.write("jobs", "")
			g.write("glitch", message)
			g.mode.Store(noComputer)
			g.more(10)
			if got := g.file("glitch"); got != "" {
				t.Fatal("lpstat -v did not run")
			}
			if got := g.calls(); len(got) != 1 || !g.has() {
				t.Fatalf("lpadmin ran as %q", got)
			}
		})
	}
}

// A job can stay for ever when the computer has gone.
func TestPrinterScript_DropsTheQueueOfAJobThatDoesNotEnd(t *testing.T) {
	g := newPrinterGuest(t)
	g.mode.Store(printer)
	printerProgramHolding(t, "2", g.address, g.env...)
	eventually(t, "the queue is added", g.has)
	g.write("jobs", "")
	// The time counts from the last answer, not from the start of the program.
	time.Sleep(2500 * time.Millisecond)
	g.more(2)
	gone := time.Now()
	g.mode.Store(noComputer)
	eventually(t, "the queue is removed", g.none)
	if held := time.Since(gone); held < 1500*time.Millisecond {
		t.Errorf("the job kept the queue for %v only", held)
	}
}

// The driver of the queue is made for one printer.
func TestPrinterScript_MakesTheQueueAgainForAnotherPrinter(t *testing.T) {
	for name, tc := range map[string]struct {
		uuid, model, newUUID, newModel string
		again                          bool
	}{
		"another uuid":           {"urn:uuid:1", "Laser", "urn:uuid:2", "Laser", true},
		"another model, no uuid": {"", "Laser", "", "Inkjet", true},
		"the same printer, back": {"urn:uuid:1", "Laser", "urn:uuid:1", "Laser", false},
	} {
		t.Run(name, func(t *testing.T) {
			g := newPrinterGuest(t)
			g.uuid.Store(tc.uuid)
			g.model.Store(tc.model)
			g.mode.Store(printer)
			printerProgram(t, g.address, g.env...)
			eventually(t, "the queue is added", g.has)
			g.more(3)
			// Fewer failed checks than make the printer gone.
			g.uuid.Store(tc.newUUID)
			g.model.Store(tc.newModel)
			g.fail.Store(2)
			g.more(10)
			want := []string{g.added()}
			if tc.again {
				want = append(want, g.added())
			}
			if got := g.calls(); !slices.Equal(got, want) {
				t.Errorf("lpadmin ran as %q, want %q", got, want)
			}
		})
	}
}

// The guest reaches pkg/ippshare, not the printer itself, so what identifies the
// printer has to come through it.
func TestPrinterScript_SeesAnotherPrinterThroughTheShare(t *testing.T) {
	g := newPrinterGuest(t) // its printer is the one of the computer here
	g.uuid.Store("urn:uuid:1")
	g.mode.Store(printer)
	shared, err := ippshare.Open("ipp://" + g.address + "/ipp/print")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: shared, ReadHeaderTimeout: time.Minute}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	printerProgram(t, listener.Addr().String(), g.env...)
	eventually(t, "the queue is added", func() bool { return len(g.calls()) == 1 })
	g.uuid.Store("urn:uuid:2")
	eventually(t, "the queue is made again", func() bool { return len(g.calls()) == 2 })
	if got := g.calls(); got[1] != got[0] {
		t.Errorf("lpadmin ran as %q", got)
	}
}

// With a real CUPS: ippeveprinter stands in for the printer of the person, and
// pkg/ippshare is what the guest reaches on the port. It needs root, for
// lpadmin, and changes the queue "corral" of this computer.
func TestPrinterScript_WithCUPS(t *testing.T) {
	if os.Getenv("CORRAL_CUPS_PRINTER") == "" {
		t.Skip("set CORRAL_CUPS_PRINTER=1 to print on the CUPS of this computer")
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, tcp, _ := net.SplitHostPort(free.Addr().String())
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	spool := t.TempDir()
	standIn := exec.Command("ippeveprinter", "-r", "off", "-n", "localhost", "-p", tcp, "-d", spool, "-k", "stand-in")
	standIn.Stderr = os.Stderr
	if err := standIn.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = standIn.Process.Kill(); _ = standIn.Wait() })
	eventually(t, "the stand-in listens", func() bool {
		conn, err := net.Dial("tcp", "localhost:"+tcp)
		if err != nil {
			return false
		}
		return conn.Close() == nil
	})
	shared, err := ippshare.Open("ipp://localhost:" + tcp + "/ipp/print")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:9843")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: shared, ReadHeaderTimeout: time.Minute}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	queue := func() string {
		out, _ := exec.Command("lpstat", "-v", "corral").CombinedOutput()
		return string(out)
	}
	_, stop, _ := printerProgram(t, "127.0.0.1:9843")
	t.Cleanup(stop)
	eventually(t, "the queue appears", func() bool { return strings.Contains(queue(), "ipp://localhost:9843/ipp/print") })
	// lpadmin makes the queue first and gives it the driver after that. A job
	// from before then goes to the printer unconverted, and is lost.
	eventually(t, "the queue has its driver", func() bool {
		info, err := os.Stat("/etc/cups/ppd/corral.ppd")
		return err == nil && info.Size() > 0
	})

	page := filepath.Join(t.TempDir(), "letter.txt")
	if err := os.WriteFile(page, []byte("a letter from the guest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("lp", "-d", "corral", page).CombinedOutput(); err != nil {
		t.Fatalf("lp: %v: %s", err, out)
	}
	eventually(t, "a page reaches the stand-in", func() bool {
		files, err := os.ReadDir(spool)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if info, err := f.Info(); err == nil && info.Size() > 0 {
				return true
			}
		}
		return false
	})
	eventually(t, "the job is done", func() bool {
		out, err := exec.Command("lpstat", "-o", "corral").Output()
		return err == nil && len(out) == 0
	})
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the queue goes away", func() bool {
		scheduler, _ := exec.Command("lpstat", "-r").Output()
		return strings.Contains(string(scheduler), "scheduler is running") &&
			strings.Contains(queue(), "Invalid destination")
	})
}
