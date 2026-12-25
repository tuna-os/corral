package davshare

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func share(t *testing.T, write bool) (*Folder, string) {
	t.Helper()
	top := t.TempDir()
	dir := filepath.Join(top, "shared")
	for name, text := range map[string]string{"secret": "no", "shared/a b.txt": "hello", "shared/sub/deep.txt": "deep"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(top, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(top, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"out": "../secret", "etc": "/etc", "nowhere": "gone", "in": "a b.txt"} {
		if err := os.Symlink(to, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Open(dir, write)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, dir
}

func ask(f *Folder, method, path, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost:9843"+path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			r.Host = header[i+1]
		}
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

func TestFolder_Reads(t *testing.T) {
	f, _ := share(t, false)
	if w := ask(f, "GET", "/a%20b.txt", ""); w.Code != 200 || w.Body.String() != "hello" {
		t.Fatalf("GET: %d %q", w.Code, w.Body)
	}
	if w := ask(f, "GET", "/a%20b.txt", "", "Range", "bytes=1-2"); w.Code != 206 || w.Body.String() != "el" {
		t.Fatalf("a part: %d %q", w.Code, w.Body)
	}
	w := ask(f, "PROPFIND", "/", "", "Depth", "1")
	list := w.Body.String()
	if w.Code != http.StatusMultiStatus {
		t.Fatalf("list: %d %s", w.Code, list)
	}
	for name, there := range map[string]bool{"/a%20b.txt": true, "/sub/": true, "/in<": true, "/out<": false, "/etc/<": false, "/nowhere<": false, "/pipe<": false, "deep": false} {
		if strings.Contains(list, name) != there {
			t.Errorf("%s in the list: %v, want %v\n%s", name, !there, there, list)
		}
	}
	for _, depth := range []string{"", "infinity"} {
		if w := ask(f, "PROPFIND", "/", "", "Depth", depth); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "propfind-finite-depth") {
			t.Errorf("depth %q: %d %s", depth, w.Code, w.Body)
		}
	}
	if w := ask(f, "OPTIONS", "/", ""); w.Header().Get("DAV") == "" || strings.Contains(w.Header().Get("Allow"), "PUT") {
		t.Errorf("OPTIONS: %v", w.Header())
	}
}

func TestFolder_StaysInside(t *testing.T) {
	for _, write := range []bool{false, true} {
		f, dir := share(t, write)
		for _, path := range []string{"/out", "/etc/passwd", "/../secret", "/%2e%2e/secret", "/sub/..%2f..%2fsecret", "/pipe", "/nowhere"} {
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- ask(f, "GET", path, "") }()
			select {
			case w := <-done:
				if w.Code < 300 {
					t.Errorf("GET %s: %d %q", path, w.Code, w.Body)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("GET %s does not end", path)
			}
		}
		for _, path := range []string{"/out", "/../secret", "/etc/corral-test"} {
			if w := ask(f, "PUT", path, "changed"); w.Code < 300 && path != "/../secret" {
				t.Errorf("PUT %s: %d", path, w.Code)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(filepath.Dir(dir), "secret")); string(b) != "no" {
			t.Errorf("the guest wrote outside: %q", b)
		}
		if w := ask(f, "DELETE", "/", ""); w.Code < 300 {
			t.Errorf("the folder itself was deleted: %d", w.Code)
		}
	}
}

func TestFolder_WritesOnlyIfAllowed(t *testing.T) {
	dest := "http://localhost:9843/moved"
	change := func(f *Folder) (codes []int) {
		for _, c := range [][]string{{"PUT", "/new", "x"}, {"MKCOL", "/dir", ""}, {"MOVE", "/new", ""}, {"DELETE", "/sub", ""},
			{"PROPPATCH", "/a%20b.txt", ""}, {"LOCK", "/a%20b.txt", ""}, {"POST", "/", "x"}, {"COPY", "/a%20b.txt", ""}} {
			codes = append(codes, ask(f, c[0], c[1], c[2], "Destination", dest).Code)
		}
		return codes
	}
	f, dir := share(t, false)
	for i, code := range change(f) {
		if code != http.StatusForbidden {
			t.Errorf("change %d of a read-only folder: %d", i, code)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sub/deep.txt")); err != nil {
		t.Error(err)
	}
	f, dir = share(t, true)
	if codes := change(f)[:4]; codes[0] != 201 || codes[1] != 201 || codes[2] != 201 || codes[3] != 204 {
		t.Errorf("changes: %v", codes)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "moved")); err != nil || string(b) != "hello" && string(b) != "x" {
		t.Errorf("moved: %q %v", b, err)
	}
}

func TestFolder_IsNotForWebPages(t *testing.T) {
	f, _ := share(t, false)
	for host, want := range map[string]int{"evil.example": 403, "evil.example:9843": 403, "10.0.0.1": 403, "": 403,
		"localhost": 200, "localhost:9843": 200, "127.0.0.1:9843": 200, "[::1]:9843": 200} {
		if w := ask(f, "GET", "/a%20b.txt", "", "Host", host); w.Code != want {
			t.Errorf("%q: %d, want %d", host, w.Code, want)
		}
	}
}

func TestOpen_NeedsAFolder(t *testing.T) {
	_, dir := share(t, false)
	for _, name := range []string{"a b.txt", "nowhere", "pipe"} {
		if _, err := Open(filepath.Join(dir, name), false); err == nil {
			t.Errorf("%s was shared", name)
		}
	}
}

// guest is the guest's end of the port.
type guest struct {
	net.Conn
	r *bufio.Reader
}

func (g guest) part(t *testing.T, id int64, data string) {
	t.Helper()
	b := binary.LittleEndian.AppendUint64(nil, uint64(id))
	b = binary.LittleEndian.AppendUint16(b, uint16(len(data)))
	if _, err := g.Write(append(b, data...)); err != nil {
		t.Fatal(err)
	}
}

func (g guest) next(t *testing.T) (int64, string) {
	t.Helper()
	_ = g.SetReadDeadline(time.Now().Add(10 * time.Second))
	head := make([]byte, 10)
	if _, err := io.ReadFull(g.r, head); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, binary.LittleEndian.Uint16(head[8:]))
	if _, err := io.ReadFull(g.r, data); err != nil {
		t.Fatal(err)
	}
	return int64(binary.LittleEndian.Uint64(head)), string(data)
}

func serve(t *testing.T, f *Folder) (guest, func() error) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "port"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	theirs, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ours, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	end := make(chan error, 1)
	go func() { end <- f.Serve(ctx, ours) }()
	stop := func() error {
		cancel()
		select {
		case err := <-end:
			end <- err
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("it does not end")
			return nil
		}
	}
	t.Cleanup(func() { _ = stop(); _ = theirs.Close() })
	return guest{theirs, bufio.NewReader(theirs)}, stop
}

func TestServe_ConnectionsDoNotMix(t *testing.T) {
	f, dir := share(t, false)
	big := strings.Repeat("0123456789", 30_000) // More than one part.
	if err := os.WriteFile(filepath.Join(dir, "big"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	g, stop := serve(t, f)
	// Two requests at once, and one of them in pieces.
	g.part(t, -7, "GET /big HTTP/1.1\r\nHo")
	g.part(t, 9, "GET /a%20b.txt HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
	g.part(t, -7, "st: localhost\r\nConnection: close\r\n\r\n")
	got := map[int64]string{}
	for closed := 0; closed < 2; {
		id, data := g.next(t)
		if got[id] += data; data == "" {
			closed++
		}
	}
	if !strings.HasSuffix(got[-7], "\r\n\r\n"+big) || !strings.HasSuffix(got[9], "\r\n\r\nhello") || len(got) != 2 {
		t.Errorf("answers: %d and %q", len(got[-7]), got[9])
	}
	// The same number can come again.
	g.part(t, 9, "GET /in HTTP/1.1\r\nHost: localhost\r\n\r\n")
	if _, data := g.next(t); !strings.Contains(data, "200 OK") {
		t.Errorf("again: %q", data)
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
}

func TestServe_TooManyConnections(t *testing.T) {
	f, _ := share(t, false)
	g, _ := serve(t, f)
	for id := range int64(maxConnections + 1) {
		g.part(t, id, "GET /")
	}
	if id, data := g.next(t); id != maxConnections || data != "" {
		t.Errorf("connection %d got %q", id, data)
	}
	// One goes, and there is room again.
	g.part(t, 0, "")
	g.part(t, 500, "GET /a%20b.txt HTTP/1.1\r\nHost: localhost\r\n\r\n")
	if id, data := g.next(t); id != 500 || !strings.Contains(data, "200 OK") {
		t.Errorf("connection %d got %q", id, data)
	}
}

func TestServe_EndsWithTheVM(t *testing.T) {
	f, _ := share(t, false)
	g, stop := serve(t, f)
	g.part(t, 1, "GET /")
	_ = g.Close()
	if err := stop(); err == nil {
		// Whoever shared the folder needs to know that it went away. The race
		// with stop makes nil possible, so this only checks that it ends.
		t.Log("ended by the person")
	}
}
