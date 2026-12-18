package qemu

import (
	"bufio"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// qmpResponse covers the three message shapes QEMU's QMP monitor sends:
// the initial greeting, a command reply (return/error), and async events.
// Only one of Return/Error/Event is populated per message.
type qmpResponse struct {
	Return json.RawMessage `json:"return"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error"`
	Event string `json:"event"`
}

// qmpDial connects to a VM's QMP unix socket and completes the
// qmp_capabilities handshake QEMU requires before accepting any other
// command.
func qmpDial(sockPath string) (net.Conn, *bufio.Reader, error) {
	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to QMP socket %s: %w (is the VM running?)", sockPath, err)
	}
	// Bound the greeting and command reads too, not only the connect. A
	// stale or foreign local listener must not hang cancellation forever.
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	reader := bufio.NewReader(conn)

	// Greeting arrives unprompted on connect.
	if _, err := readQMPMessage(reader); err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("reading QMP greeting: %w", err)
	}

	if _, err := qmpExecute(conn, reader, "qmp_capabilities", nil); err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("qmp_capabilities: %w", err)
	}
	return conn, reader, nil
}

// readQMPMessage reads one newline-delimited JSON message, skipping async
// events, and returns the first return/error reply it sees.
func readQMPMessage(reader *bufio.Reader) (*qmpResponse, error) {
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		var resp qmpResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			continue
		}
		if resp.Event != "" {
			continue
		}
		return &resp, nil
	}
}

func qmpExecute(conn net.Conn, reader *bufio.Reader, command string, args map[string]any) (json.RawMessage, error) {
	// A sequence such as typing shares one connection for many seconds.
	// Bound each exchange, not the lifetime of that connection.
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return nil, err
	}
	req := map[string]any{"execute": command}
	if args != nil {
		req["arguments"] = args
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	resp, err := readQMPMessage(reader)
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("%s: %s", resp.Error.Class, resp.Error.Desc)
	}
	return resp.Return, nil
}

// Screenshot captures the running VM's current framebuffer via its QMP
// monitor socket and writes a PNG to outPath (default:
// "<name>-screenshot.png" in the current directory). The VM must have been
// created with this corral version (older units lack the -qmp socket) and
// must be running.
//
// Capture is the same thing with a verdict on what the frame shows — use that
// one when nobody is going to look at the file.
func Screenshot(name, outPath string) error {
	_, err := Capture(name, outPath)
	return err
}

// decodePPM reads a binary PPM (P6), the format QEMU's screendump command
// produces, without pulling in an external image codec dependency.
func decodePPM(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return decodePPMReader(f)
}

// A screendump is a QEMU-written file, but a truncated or hand-edited one is
// untrusted input: its header must not be able to drive a huge allocation.
// 16384 per side covers any real guest framebuffer, and 16M pixels (64 MB of
// RGBA) keeps a header-only file from exhausting memory before the first row
// read reports EOF.
const (
	maxPPMDimension = 16384
	maxPPMPixels    = 16 << 20
)

// validatePPMSize rejects dimensions that cannot describe a real screendump,
// before decodePPMReader uses them to size a row buffer or an image.
func validatePPMSize(width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("invalid PPM dimensions %dx%d (must be positive)", width, height)
	}
	if width > maxPPMDimension || height > maxPPMDimension {
		return fmt.Errorf("invalid PPM dimensions %dx%d (each dimension must be <= %d)", width, height, maxPPMDimension)
	}
	// Divide rather than multiply: even MaxInt * MaxInt must not overflow.
	if width > maxPPMPixels/height {
		return fmt.Errorf("invalid PPM dimensions %dx%d (at most %d pixels)", width, height, maxPPMPixels)
	}
	return nil
}

func decodePPMReader(f io.Reader) (image.Image, error) {
	r := bufio.NewReader(f)

	magic, err := readPPMToken(r)
	if err != nil {
		return nil, err
	}
	if magic != "P6" {
		return nil, fmt.Errorf("unsupported PPM format %q (expected P6)", magic)
	}
	width, err := readPPMInt(r)
	if err != nil {
		return nil, fmt.Errorf("reading width: %w", err)
	}
	height, err := readPPMInt(r)
	if err != nil {
		return nil, fmt.Errorf("reading height: %w", err)
	}
	maxVal, err := readPPMInt(r)
	if err != nil {
		return nil, fmt.Errorf("reading maxval: %w", err)
	}
	if maxVal != 255 {
		return nil, fmt.Errorf("unsupported PPM maxval %d (expected 255)", maxVal)
	}
	if err := validatePPMSize(width, height); err != nil {
		return nil, err
	}

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	row := make([]byte, width*3)
	for y := range height {
		if _, err := io.ReadFull(r, row); err != nil {
			return nil, fmt.Errorf("reading pixel row %d: %w", y, err)
		}
		for x := range width {
			img.SetRGBA(x, y, color.RGBA{
				R: row[x*3],
				G: row[x*3+1],
				B: row[x*3+2],
				A: 255,
			})
		}
	}
	return img, nil
}

// readPPMToken reads one whitespace-delimited header token, skipping '#'
// comments — both are part of the PPM header grammar (netpbm(5)).
func readPPMToken(r *bufio.Reader) (string, error) {
	var buf []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		switch {
		case b == '#':
			for {
				c, err := r.ReadByte()
				if err != nil || c == '\n' {
					break
				}
			}
		case b == ' ' || b == '\t' || b == '\n' || b == '\r':
			if len(buf) > 0 {
				return string(buf), nil
			}
		default:
			buf = append(buf, b)
		}
	}
}

func readPPMInt(r *bufio.Reader) (int, error) {
	tok, err := readPPMToken(r)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(tok)
	if err != nil {
		return 0, fmt.Errorf("parsing PPM header integer %q: %w", tok, err)
	}
	return n, nil
}

// Pause and Resume stop and restart the guest's vCPUs through QMP.
//
// This is a real suspend-to-memory, not a stop: the guest's RAM stays
// allocated, its clock stops, and `cont` resumes it exactly where it was. A
// stop-then-start would be a reboot wearing the wrong name, which is the
// distinction pkg/backend's Suspender family exists to keep honest.
//
// The QMP socket only exists on VMs created by a corral new enough to add
// `-qmp` to the unit, so the error says how to get one rather than just
// reporting a missing file.
func Pause(name string) error { return qmpSimple(name, "stop", "pause") }

// Resume restarts a paused guest's vCPUs.
func Resume(name string) error { return qmpSimple(name, "cont", "resume") }

func qmpSimple(name, command, verb string) error {
	sockPath := filepath.Join(VMHome(), name, "qmp.sock")
	if _, err := os.Stat(sockPath); err != nil {
		return fmt.Errorf("no QMP socket for %q, so it cannot be %sd — is it running? "+
			"if it was created with an older corral, recreate it (corral create --force ...) "+
			"to pick up QMP support", name, verb)
	}
	conn, reader, err := qmpDial(sockPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := qmpExecute(conn, reader, command, nil); err != nil {
		return fmt.Errorf("qmp %s: %w", command, err)
	}
	return nil
}

// ── console input ─────────────────────────────────────────────────
//
// A guest with no SSH is not out of reach: QEMU's send-key injects scancodes
// at the emulated keyboard, which is the only way into a LUKS passphrase
// prompt, a greeter, or a login shell on a production image that ships sshd
// off. TunaOS's iso-e2e.sh drives its published-media tests this way.

// SendKeys types text at the guest's console, one key at a time.
//
// Only the characters a US keyboard produces without a modifier beyond shift
// are typed; anything else is reported rather than silently dropped, because a
// passphrase that is quietly missing a character fails in a way that looks
// like the guest's fault.
func SendKeys(name, text string) error {
	combos, err := TextKeys(text)
	if err != nil {
		return err
	}
	return sendKeyCombos(name, combos)
}

// TextKeys returns the QEMU key combination that types each character of
// text on a US keyboard, shift included, or an error naming the first
// character with no mapping. Every console-input path types through it, so
// a character refused at one backend is refused at all of them.
func TextKeys(text string) ([][]string, error) {
	combos := make([][]string, 0, len(text))
	for _, r := range text {
		keys, ok := qcodesFor(r)
		if !ok {
			return nil, fmt.Errorf("cannot type %q at the console: no US-keyboard mapping", r)
		}
		combos = append(combos, keys)
	}
	return combos, nil
}

// SendKey presses one combination of named QEMU key codes together, e.g.
// SendKey("vm", "ret") or SendKey("vm", "ctrl", "alt", "f2").
func SendKey(name string, keys ...string) error {
	if len(keys) == 0 {
		return fmt.Errorf("no keys given")
	}
	return sendKeyCombos(name, [][]string{keys})
}

// sendKeyCombos opens one monitor connection for the whole sequence: a
// connection per character turns typing a passphrase into a hundred handshakes.
func sendKeyCombos(name string, combos [][]string) error {
	sockPath := filepath.Join(VMHome(), name, "qmp.sock")
	if _, err := os.Stat(sockPath); err != nil {
		return fmt.Errorf("no QMP socket for %q — is it running? if it was created with an older corral, recreate it (corral create --force ...) to pick up QMP support", name)
	}
	conn, reader, err := qmpDial(sockPath)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	for _, combo := range combos {
		keys := make([]map[string]any, 0, len(combo))
		for _, key := range combo {
			keys = append(keys, map[string]any{"type": "qcode", "data": key})
		}
		if _, err := qmpExecute(conn, reader, "send-key", map[string]any{"keys": keys}); err != nil {
			return fmt.Errorf("send-key %v: %w", combo, err)
		}
		// The guest's keyboard driver drops keys sent faster than it polls.
		time.Sleep(30 * time.Millisecond)
	}
	return nil
}

// shiftedQcodes maps the characters that need shift to the unshifted key.
var shiftedQcodes = map[rune]string{
	'!': "1", '@': "2", '#': "3", '$': "4", '%': "5", '^': "6", '&': "7",
	'*': "8", '(': "9", ')': "0", '_': "minus", '+': "equal", '{': "bracket_left",
	'}': "bracket_right", '|': "backslash", ':': "semicolon", '"': "apostrophe",
	'<': "comma", '>': "dot", '?': "slash", '~': "grave_accent",
}

// plainQcodes maps the punctuation that needs no modifier.
var plainQcodes = map[rune]string{
	' ': "spc", '-': "minus", '=': "equal", '[': "bracket_left", ']': "bracket_right",
	'\\': "backslash", ';': "semicolon", '\'': "apostrophe", ',': "comma",
	'.': "dot", '/': "slash", '`': "grave_accent", '\n': "ret", '\t': "tab",
}

// qcodesFor returns the QEMU key codes that produce r, shift included.
func qcodesFor(r rune) ([]string, bool) {
	switch {
	case r >= 'a' && r <= 'z':
		return []string{string(r)}, true
	case r >= 'A' && r <= 'Z':
		return []string{"shift", strings.ToLower(string(r))}, true
	case r >= '0' && r <= '9':
		return []string{string(r)}, true
	}
	if key, ok := plainQcodes[r]; ok {
		return []string{key}, true
	}
	if key, ok := shiftedQcodes[r]; ok {
		return []string{"shift", key}, true
	}
	return nil, false
}

// QMPExec sends a raw QMP command with optional JSON args and returns the raw
// return value as JSON. Used for diagnostics like query-status, query-block.
func QMPExec(name, command string, args []string) ([]byte, error) {
	sockPath := filepath.Join(VMHome(), name, "qmp.sock")
	if _, err := os.Stat(sockPath); err != nil {
		return nil, fmt.Errorf("no QMP socket for %q — is it running? if it was created with an older corral, recreate it (corral create --force ...) to pick up QMP support", name)
	}
	conn, reader, err := qmpDial(sockPath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var argMap map[string]any
	if len(args) > 0 {
		// Try parse first arg as JSON object, else ignore.
		var parsed map[string]any
		if json.Unmarshal([]byte(args[0]), &parsed) == nil {
			argMap = parsed
		}
	}
	raw, err := qmpExecute(conn, reader, command, argMap)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return []byte("null\n"), nil
	}
	out, _ := json.MarshalIndent(json.RawMessage(raw), "", "  ")
	out = append(out, '\n')
	return out, nil
}
