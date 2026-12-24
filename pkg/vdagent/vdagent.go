// Package vdagent speaks with the SPICE guest agent (spice-vdagent on Linux,
// the SPICE guest tools on Windows) without SPICE itself: the agent only needs
// a virtio serial port, and somebody at the other end of it.
//
// The guest is not trusted. It learns what a person pastes or sends, and
// nothing else, and nothing here acts on what the guest says by itself.
package vdagent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/tuna-os/corral/pkg/logging"
)

// Port is the name of the virtio serial port that the agent opens.
const Port = "com.redhat.spice.0"

// The messages of spice/vd_agent.h that Corral uses.
const (
	msgClipboard    = 4
	msgCapabilities = 6
	msgGrab         = 7
	msgRequest      = 8
	msgRelease      = 9
	msgFileStart    = 10
	msgFileStatus   = 11
	msgFileData     = 12
)

const (
	capClipboard      = 3
	capByDemand       = 5
	capSelection      = 6
	capLineEndCRLF    = 9
	capFilesDisabled  = 13
	capDetailedErrors = 14
)

const (
	protocol   = 1
	clientPort = 1
	maxChunk   = 2048
	headerSize = 20
	// MaxClipboard is the largest clipboard that goes either way.
	MaxClipboard = 32 << 20
	fileBlock    = 64 << 10
	// writeLimit is how long the guest may not read at all.
	writeLimit = 30 * time.Second
)

// Kind is the form of what is in a clipboard.
type Kind uint32

// The kinds that every agent with a clipboard knows.
const (
	Text Kind = 1
	PNG  Kind = 2
)

var (
	// ErrNoAgent means that no agent answers inside the guest.
	ErrNoAgent = errors.New("the guest agent does not answer: install spice-vdagent in the guest, and sign in there")
	// ErrEmpty means that nothing was copied in the guest.
	ErrEmpty = errors.New("nothing was copied in the guest")
	errGone  = errors.New("the connection to the guest agent ended")
)

// Agent is a connection to the agent of one guest.
type Agent struct {
	conn  net.Conn
	write sync.Mutex
	done  chan struct{}

	mu    sync.Mutex
	caps  []uint32
	ready chan struct{} // closed when caps are known
	// offered is what the guest says it has in its clipboard.
	offered []Kind
	// ours is what a person pasted, until the guest copies something.
	ours     []byte
	oursKind Kind
	answer   chan content
	files    map[uint32]chan status
	nextFile uint32
	// answering limits how much a guest can make us send at once.
	answering chan struct{}
}

type content struct {
	kind Kind
	data []byte
}

type status struct {
	result uint32
	detail []byte
}

// New speaks with the agent at the other end of conn until Close.
func New(conn net.Conn) *Agent {
	a := &Agent{conn: conn, done: make(chan struct{}), ready: make(chan struct{}), files: map[uint32]chan status{},
		answering: make(chan struct{}, 2)}
	go a.read()
	go func() {
		// The agent can start much later. The message waits in the port.
		if err := a.announce(true); err != nil {
			a.Close()
		}
	}()
	return a
}

// Close ends the connection.
func (a *Agent) Close() { logging.Close(a.conn) }

// Alive reports whether the connection still exists.
func (a *Agent) Alive() bool {
	select {
	case <-a.done:
		return false
	default:
		return true
	}
}

// Ready reports whether an agent has answered.
func (a *Agent) Ready() bool {
	select {
	case <-a.ready:
		return a.Alive()
	default:
		return false
	}
}

// Wait returns when an agent has answered, or says that none does.
func (a *Agent) Wait(ctx context.Context) error { return a.wait(ctx) }

func (a *Agent) wait(ctx context.Context) error {
	select {
	case <-a.ready:
		return nil
	case <-a.done:
		return errGone
	case <-ctx.Done():
		return ErrNoAgent
	}
}

func (a *Agent) has(capability uint32) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hasLocked(capability)
}

func (a *Agent) hasLocked(capability uint32) bool {
	i := int(capability / 32)
	return i < len(a.caps) && a.caps[i]&(1<<(capability%32)) != 0
}

// ── Out ─────────────────────────────────────────────────────────

func (a *Agent) announce(ask bool) error {
	var request uint32
	if ask {
		request = 1
	}
	return a.send(msgCapabilities, le32(request,
		1<<capClipboard|1<<capByDemand|1<<capSelection|1<<capDetailedErrors))
}

func (a *Agent) send(kind uint32, body []byte) error {
	message := make([]byte, 0, headerSize+len(body))
	message = binary.LittleEndian.AppendUint32(message, protocol)
	message = binary.LittleEndian.AppendUint32(message, kind)
	message = binary.LittleEndian.AppendUint64(message, 0)
	message = binary.LittleEndian.AppendUint32(message, uint32(len(body)))
	message = append(message, body...)

	a.write.Lock()
	defer a.write.Unlock()
	for len(message) > 0 {
		part := message[:min(len(message), maxChunk)]
		message = message[len(part):]
		if kind != msgCapabilities {
			if err := a.conn.SetWriteDeadline(time.Now().Add(writeLimit)); err != nil {
				return err
			}
		}
		if _, err := a.conn.Write(append(le32(clientPort, uint32(len(part))), part...)); err != nil {
			// Half a message was written, so nothing after it would be read right.
			a.Close()
			return fmt.Errorf("%w: %w", errGone, err)
		}
	}
	return nil
}

func le32(values ...uint32) []byte {
	var b []byte
	for _, v := range values {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return b
}

// selection starts the clipboard messages of agents that know more than one.
func (a *Agent) selection() []byte {
	if a.has(capSelection) {
		return make([]byte, 4)
	}
	return nil
}

// ── In ──────────────────────────────────────────────────────────

func (a *Agent) read() {
	defer close(a.done)
	defer a.Close()
	var head [8]byte
	// One message can come in many chunks, on each port by itself.
	parts := map[uint32][]byte{}
	for {
		if _, err := io.ReadFull(a.conn, head[:]); err != nil {
			return
		}
		port, size := binary.LittleEndian.Uint32(head[:]), binary.LittleEndian.Uint32(head[4:])
		if port == 0 || port > 2 || size > 1<<20 {
			return // Not an agent.
		}
		chunk := make([]byte, size)
		if _, err := io.ReadFull(a.conn, chunk); err != nil {
			return
		}
		message := append(parts[port], chunk...)
		for len(message) >= headerSize {
			length := binary.LittleEndian.Uint32(message[16:])
			if length > MaxClipboard+8 {
				return
			}
			end := headerSize + int(length)
			if len(message) < end {
				break
			}
			if port == clientPort {
				a.take(binary.LittleEndian.Uint32(message[4:]), message[headerSize:end])
			}
			message = message[end:]
		}
		if len(message) < len(parts[port])+len(chunk) {
			// Do not keep the memory of what was read.
			message = bytes.Clone(message)
		}
		parts[port] = message
	}
}

func (a *Agent) take(kind uint32, body []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch kind {
	case msgGrab, msgRelease, msgRequest, msgClipboard:
		if !a.hasLocked(capSelection) {
			break
		}
		if len(body) < 4 || body[0] != 0 {
			return // The selection of the mouse is not the clipboard.
		}
		body = body[4:]
	}
	switch kind {
	case msgCapabilities:
		words := numbers(body)
		if len(words) < 2 {
			return
		}
		first := a.caps == nil
		a.caps = words[1:]
		if first {
			close(a.ready)
		}
		if words[0] != 0 {
			a.reply(func() error { return a.announce(false) })
		}
	case msgGrab:
		a.offered = nil
		a.ours = nil
		for _, k := range numbers(body) {
			a.offered = append(a.offered, Kind(k))
		}
	case msgRelease:
		a.offered = nil
	case msgRequest:
		// Only what a person pasted, and only in the form that it has.
		if words := numbers(body); len(words) > 0 {
			kind, data := Kind(words[0]), a.ours
			if kind != a.oursKind || data == nil {
				kind, data = 0, nil
			}
			a.reply(func() error {
				return a.send(msgClipboard, append(append(a.selection(), le32(uint32(kind))...), data...))
			})
		}
	case msgClipboard:
		if len(body) >= 4 && a.answer != nil {
			a.answer <- content{Kind(binary.LittleEndian.Uint32(body)), bytes.Clone(body[4:])}
			a.answer = nil
		}
	case msgFileStatus:
		if len(body) < 8 {
			return
		}
		if c := a.files[binary.LittleEndian.Uint32(body)]; c != nil {
			select {
			case c <- status{binary.LittleEndian.Uint32(body[4:]), bytes.Clone(body[8:])}:
			default: // An agent says two or three things about a file, not more.
			}
		}
	}
}

// reply sends an answer to the guest without holding up what else it says. A
// guest that asks faster than it reads gets no answer. If sending fails, the
// connection is over, and whoever uses it next sees that.
func (a *Agent) reply(f func() error) {
	select {
	case a.answering <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-a.answering }()
		if err := f(); err != nil {
			a.Close()
		}
	}()
}

func numbers(b []byte) []uint32 {
	var all []uint32
	for ; len(b) >= 4; b = b[4:] {
		all = append(all, binary.LittleEndian.Uint32(b))
	}
	return all
}

// ── The clipboard ───────────────────────────────────────────────

// SetClipboard puts something into the guest's clipboard.
func (a *Agent) SetClipboard(ctx context.Context, kind Kind, data []byte) error {
	if len(data) > MaxClipboard {
		return fmt.Errorf("the clipboard holds more than %d MiB", MaxClipboard>>20)
	}
	if err := a.wait(ctx); err != nil {
		return err
	}
	if kind == Text && a.has(capLineEndCRLF) {
		data = []byte(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n", "\r\n"))
	}
	a.mu.Lock()
	a.ours, a.oursKind, a.offered = append([]byte{}, data...), kind, nil
	a.mu.Unlock()
	return a.send(msgGrab, append(a.selection(), le32(uint32(kind))...))
}

// Clipboard gets what was copied last in the guest: text, or else a picture.
// An office program offers a picture of the text too, and means the text.
func (a *Agent) Clipboard(ctx context.Context) (Kind, []byte, error) {
	if err := a.wait(ctx); err != nil {
		return 0, nil, err
	}
	a.mu.Lock()
	var kind Kind
	for _, k := range a.offered {
		if k == Text || k == PNG && kind == 0 {
			kind = k
		}
	}
	if kind == 0 {
		a.mu.Unlock()
		return 0, nil, ErrEmpty
	}
	if a.answer != nil {
		a.mu.Unlock()
		return 0, nil, errors.New("another request for the clipboard still waits")
	}
	answer := make(chan content, 1)
	a.answer = answer
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.answer == answer {
			a.answer = nil
		}
	}()
	if err := a.send(msgRequest, append(a.selection(), le32(uint32(kind))...)); err != nil {
		return 0, nil, err
	}
	select {
	case c := <-answer:
		if c.kind != kind {
			return 0, nil, ErrEmpty
		}
		if kind == Text {
			c.data = []byte(strings.ReplaceAll(strings.TrimRight(string(c.data), "\x00"), "\r\n", "\n"))
		}
		return kind, c.data, nil
	case <-a.done:
		return 0, nil, errGone
	case <-ctx.Done():
		return 0, nil, errors.New("the guest did not give its clipboard")
	}
}

// ── Files ───────────────────────────────────────────────────────

const (
	fileCanSend   = 0
	fileCancelled = 1
	fileSuccess   = 3
)

// SendFile puts a file into the guest, normally into its Downloads folder.
func (a *Agent) SendFile(ctx context.Context, name string, size int64, from io.Reader) error {
	first, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := a.wait(first); err != nil {
		return err
	}
	if a.has(capFilesDisabled) {
		return errors.New("the guest does not take files")
	}
	name, err := fileName(name)
	if err != nil {
		return err
	}
	news := make(chan status, 8)
	a.mu.Lock()
	a.nextFile++
	id := a.nextFile
	a.files[id] = news
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.files, id)
	}()
	about := fmt.Sprintf("[vdagent-file-xfer]\nname=%s\nsize=%d\n\x00", name, size)
	if err := a.send(msgFileStart, append(le32(id), about...)); err != nil {
		return err
	}
	if err := a.fileNews(ctx, news, fileCanSend); err != nil {
		return a.cancelFile(ctx, id, err)
	}
	block := make([]byte, fileBlock)
	for left := size; ; {
		n, err := io.ReadFull(from, block[:min(left, fileBlock)])
		if err != nil {
			return a.cancelFile(ctx, id, fmt.Errorf("reading the file: %w", err), true)
		}
		body := binary.LittleEndian.AppendUint64(le32(id), uint64(n))
		if err := a.send(msgFileData, append(body, block[:n]...)); err != nil {
			return err
		}
		if left -= int64(n); left == 0 {
			break
		}
		select {
		case s := <-news:
			return fileError(s)
		case <-ctx.Done():
			return a.cancelFile(ctx, id, ctx.Err())
		default:
		}
	}
	return a.fileNews(ctx, news, fileSuccess)
}

// cancelFile tells the guest to drop its half of the file. force is for a
// failure on this side while ctx still runs.
func (a *Agent) cancelFile(ctx context.Context, id uint32, why error, force ...bool) error {
	if ctx.Err() != nil || len(force) > 0 {
		return errors.Join(why, a.send(msgFileStatus, le32(id, fileCancelled)))
	}
	return why
}

func (a *Agent) fileNews(ctx context.Context, news chan status, want uint32) error {
	select {
	case s := <-news:
		if s.result == want {
			return nil
		}
		return fileError(s)
	case <-a.done:
		return errGone
	case <-ctx.Done():
		return ctx.Err()
	}
}

func fileError(s status) error {
	switch s.result {
	case fileCancelled:
		return errors.New("the guest cancelled the file")
	case 4:
		if len(s.detail) >= 8 {
			return fmt.Errorf("the guest has only %d MiB free", binary.LittleEndian.Uint64(s.detail)>>20)
		}
		return errors.New("the guest has not enough space")
	case 5:
		return errors.New("the guest's screen is locked: sign in there first")
	case 6:
		return errors.New("nobody is signed in to the guest's desktop")
	case 7:
		return errors.New("the guest does not take files")
	}
	return errors.New("the guest could not save the file")
}

// fileName is a plain name in the form of a GLib key file.
func fileName(name string) (string, error) {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name == "" || name == "." || name == ".." || len(name) > 255 || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("%q is not a name for a file", name)
	}
	if rest := strings.TrimLeft(name, " "); rest != name {
		name = strings.Repeat(`\s`, len(name)-len(rest)) + rest
	}
	return name, nil
}
