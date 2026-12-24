package vdagent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// guest is the other end: an agent that does what a test says.
type guest struct {
	t    *testing.T
	conn net.Conn
}

func pair(t *testing.T, caps uint32) (*Agent, guest) {
	t.Helper()
	here, there := net.Pipe()
	a := New(here)
	g := guest{t, there}
	t.Cleanup(func() { a.Close(); _ = there.Close() })
	if err := there.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	kind, body := g.next()
	if kind != msgCapabilities || numbers(body)[0] != 1 {
		t.Fatalf("the first message is %d %x", kind, body)
	}
	if caps != 0 {
		g.send(msgCapabilities, le32(0, caps))
		if err := a.wait(soon(t)); err != nil {
			t.Fatal(err)
		}
	}
	return a, g
}

func soon(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func (g guest) next() (uint32, []byte) {
	g.t.Helper()
	var all []byte
	for len(all) < headerSize || len(all) < headerSize+int(binary.LittleEndian.Uint32(all[16:])) {
		var head [8]byte
		if _, err := io.ReadFull(g.conn, head[:]); err != nil {
			g.t.Fatal(err)
		}
		part := make([]byte, binary.LittleEndian.Uint32(head[4:]))
		if len(part) > maxChunk {
			g.t.Fatalf("a chunk of %d bytes", len(part))
		}
		if _, err := io.ReadFull(g.conn, part); err != nil {
			g.t.Fatal(err)
		}
		all = append(all, part...)
	}
	return binary.LittleEndian.Uint32(all[4:]), all[headerSize:]
}

func (g guest) send(kind uint32, body []byte) {
	g.t.Helper()
	m := append(le32(protocol, kind, 0, 0, uint32(len(body))), body...)
	for len(m) > 0 {
		part := m[:min(len(m), maxChunk)]
		m = m[len(part):]
		if _, err := g.conn.Write(append(le32(clientPort, uint32(len(part))), part...)); err != nil {
			g.t.Fatal(err)
		}
	}
}

const linux = 1<<capClipboard | 1<<capByDemand | 1<<capSelection

func TestSetClipboard_TheGuestAsksForIt(t *testing.T) {
	a, g := pair(t, linux)
	big := bytes.Repeat([]byte("Grüße\n"), 5000)
	done := make(chan error, 1)
	go func() { done <- a.SetClipboard(soon(t), Text, big) }()
	kind, body := g.next()
	if kind != msgGrab || !bytes.Equal(body, le32(0, uint32(Text))) {
		t.Fatalf("%d %x", kind, body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	g.send(msgRequest, le32(0, uint32(Text)))
	if kind, body = g.next(); kind != msgClipboard || !bytes.Equal(body[8:], big) {
		t.Fatalf("%d, %d bytes", kind, len(body))
	}
	// Not in another form, and not after the guest copied something itself.
	g.send(msgRequest, le32(0, uint32(PNG)))
	if _, body = g.next(); !bytes.Equal(body, le32(0, 0)) {
		t.Errorf("a picture of a text: %x", body)
	}
	g.send(msgGrab, le32(0, uint32(Text)))
	g.send(msgRequest, le32(0, uint32(Text)))
	if _, body = g.next(); !bytes.Equal(body, le32(0, 0)) {
		t.Errorf("the guest still gets %d bytes", len(body))
	}
}

func TestSetClipboard_LineEndsOfWindows(t *testing.T) {
	a, g := pair(t, 1<<capClipboard|1<<capLineEndCRLF)
	go func() { _ = a.SetClipboard(soon(t), Text, []byte("a\nb\r\nc")) }()
	if _, body := g.next(); !bytes.Equal(body, le32(uint32(Text))) {
		t.Fatalf("an agent with one clipboard gets %x", body)
	}
	g.send(msgRequest, le32(uint32(Text)))
	if _, body := g.next(); string(body[4:]) != "a\r\nb\r\nc" {
		t.Errorf("%q", body)
	}
}

func TestClipboard(t *testing.T) {
	a, g := pair(t, linux)
	if _, _, err := a.Clipboard(soon(t)); !errors.Is(err, ErrEmpty) {
		t.Errorf("err = %v", err)
	}
	for _, c := range []struct {
		offers []uint32
		want   Kind
		data   string
	}{
		{[]uint32{0, uint32(PNG), uint32(Text)}, Text, strings.Repeat("x", 9000)},
		{[]uint32{0, 3, uint32(PNG)}, PNG, "\x89PNG"},
	} {
		g.send(msgGrab, le32(c.offers...))
		// The mouse selection is not the clipboard.
		g.send(msgGrab, le32(1, uint32(Text)))
		go func() {
			if kind, body := g.next(); kind != msgRequest || !bytes.Equal(body, le32(0, uint32(c.want))) {
				t.Errorf("%d %x", kind, body)
			}
			g.send(msgClipboard, append(le32(0, uint32(c.want)), c.data...))
		}()
		kind, data, err := eventually(t, a)
		if err != nil || kind != c.want || string(data) != c.data {
			t.Errorf("kind %d, %d bytes, %v", kind, len(data), err)
		}
	}
	g.send(msgRelease, le32(0))
	g.send(msgCapabilities, le32(0, linux))
	time.Sleep(20 * time.Millisecond)
	if _, _, err := a.Clipboard(soon(t)); !errors.Is(err, ErrEmpty) {
		t.Errorf("after a release: %v", err)
	}
}

// eventually asks until the guest's last message has arrived.
func eventually(t *testing.T, a *Agent) (Kind, []byte, error) {
	for range 100 {
		kind, data, err := a.Clipboard(soon(t))
		if !errors.Is(err, ErrEmpty) {
			return kind, data, err
		}
		time.Sleep(5 * time.Millisecond)
	}
	return 0, nil, ErrEmpty
}

func TestSendFile(t *testing.T) {
	a, g := pair(t, linux)
	data := bytes.Repeat([]byte("0123456789"), 20000)
	for _, size := range []int{len(data), 0} {
		done := make(chan error, 1)
		go func() {
			done <- a.SendFile(soon(t), "/home/me/ Größe.txt", int64(size), bytes.NewReader(data[:size]))
		}()
		kind, body := g.next()
		id := body[:4]
		if kind != msgFileStart || !strings.Contains(string(body[4:]), "name=\\sGröße.txt\n") {
			t.Fatalf("%d %q", kind, body)
		}
		g.send(msgFileStatus, append(bytes.Clone(id), le32(fileCanSend)...))
		var got []byte
		for {
			kind, body := g.next()
			if kind != msgFileData || binary.LittleEndian.Uint64(body[4:]) != uint64(len(body)-12) {
				t.Fatalf("%d, %d bytes", kind, len(body))
			}
			if got = append(got, body[12:]...); len(got) >= size {
				break
			}
		}
		g.send(msgFileStatus, append(bytes.Clone(id), le32(fileSuccess)...))
		if err := <-done; err != nil || !bytes.Equal(got, data[:size]) {
			t.Errorf("%v, %d bytes", err, len(got))
		}
	}
}

func TestSendFile_TheGuestSaysNo(t *testing.T) {
	a, g := pair(t, linux)
	done := make(chan error, 1)
	send := func(from io.Reader) {
		go func() { done <- a.SendFile(soon(t), "a", 10, from) }()
	}
	send(strings.NewReader("0123456789"))
	_, body := g.next()
	g.send(msgFileStatus, append(append(bytes.Clone(body[:4]), le32(4)...), le32(5<<20, 0)...))
	if err := <-done; err == nil || !strings.Contains(err.Error(), "only 5 MiB") {
		t.Errorf("err = %v", err)
	}
	// A file that is shorter than it was: the guest must not keep half of it.
	send(strings.NewReader("012"))
	_, body = g.next()
	g.send(msgFileStatus, append(bytes.Clone(body[:4]), le32(fileCanSend)...))
	if kind, body := g.next(); kind != msgFileStatus || binary.LittleEndian.Uint32(body[4:]) != fileCancelled {
		t.Errorf("%d %x", kind, body)
	}
	if err := <-done; !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v", err)
	}
	for _, bad := range []string{"", "..", "a\nsize=1", "x/"} {
		if err := a.SendFile(soon(t), bad, 0, strings.NewReader("")); err == nil {
			t.Errorf("%q is a name", bad)
		}
	}
}

func TestNoAgentAnswers(t *testing.T) {
	a, g := pair(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := a.SetClipboard(ctx, Text, nil); !errors.Is(err, ErrNoAgent) || a.Ready() {
		t.Errorf("err = %v", err)
	}
	_ = g.conn.Close()
	if err := a.SetClipboard(soon(t), Text, nil); !errors.Is(err, errGone) || a.Alive() {
		t.Errorf("err = %v", err)
	}
}

// A guest can send what it wants. It must not use up the memory.
func TestAGuestThatLies(t *testing.T) {
	for name, message := range map[string][]byte{
		"a huge chunk":   le32(clientPort, 1<<30),
		"a huge message": le32(clientPort, headerSize, protocol, msgClipboard, 0, 0, 1<<31),
		"another port":   le32(9, 0),
	} {
		a, g := pair(t, linux)
		if _, err := g.conn.Write(message); err != nil {
			t.Fatal(err)
		}
		select {
		case <-a.done:
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the connection goes on", name)
		}
	}
}

func FuzzTake(f *testing.F) {
	f.Add(uint32(msgCapabilities), []byte{1, 0, 0, 0, 255, 0, 0, 0})
	f.Add(uint32(msgFileStatus), le32(1, 4, 5))
	f.Add(uint32(msgClipboard), []byte{0, 0, 0})
	f.Fuzz(func(_ *testing.T, kind uint32, body []byte) {
		here, there := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, there) }()
		a := New(here)
		a.take(msgCapabilities, le32(0, linux))
		a.take(kind, body)
		a.Close()
		_ = there.Close()
	})
}
