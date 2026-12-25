package bootc

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/davshare"
)

// computer is the computer's end of the port of a guest that runs the program.
type computer struct {
	t      *testing.T
	port   *net.UnixListener
	url    string
	folder *davshare.Folder
	client *http.Client
}

func newComputer(t *testing.T, dir string) *computer {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the program is for a Linux guest")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	tmp := t.TempDir()
	script, sock := filepath.Join(tmp, "shared-folder.py"), filepath.Join(tmp, "port")
	if err := os.WriteFile(script, []byte(sharedFolderScript), 0o600); err != nil {
		t.Fatal(err)
	}
	port, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = port.Close() })
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, script, sock, address)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	folder, err := davshare.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = folder.Close() })
	return &computer{t: t, port: port, url: "http://" + address, folder: folder,
		client: &http.Client{Timeout: 20 * time.Second}}
}

// connect waits for the guest to open the port and serves the folder there,
// until the function that it returns is called.
func (c *computer) connect() (disconnect func()) {
	c.t.Helper()
	if err := c.port.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		c.t.Fatal(err)
	}
	conn, err := c.port.Accept()
	if err != nil {
		c.t.Fatalf("the guest does not open the port: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- davshare.ServeHandler(ctx, conn, c.folder) }()
	var once sync.Once
	disconnect = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				c.t.Errorf("serving: %v", err)
			}
		})
	}
	c.t.Cleanup(disconnect)
	return disconnect
}

func (c *computer) do(method, path string, body []byte) (int, []byte, error) {
	r, err := http.NewRequest(method, c.url+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	res, err := c.client.Do(r)
	if err != nil {
		return 0, nil, err
	}
	data, err := io.ReadAll(res.Body)
	if closing := res.Body.Close(); err == nil {
		err = closing
	}
	return res.StatusCode, data, err
}

// get waits until the program listens.
func (c *computer) get(path string) []byte {
	c.t.Helper()
	end := time.Now().Add(10 * time.Second)
	for {
		status, data, err := c.do("GET", path, nil)
		if err == nil && status == http.StatusOK {
			return data
		}
		if time.Now().After(end) {
			c.t.Fatalf("GET %s: %d %v", path, status, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func big(seed byte, size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = seed + byte(i%251)
	}
	return data
}

func TestSharedFolderScript_CarriesRequests(t *testing.T) {
	dir := t.TempDir()
	want := big(1, 3<<20)
	if err := os.WriteFile(filepath.Join(dir, "big"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	c := newComputer(t, dir)
	disconnect := c.connect()
	c.get("/big")

	// Clients that go away or do not read must not disturb the others.
	for _, read := range []int{0, 100} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(c.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, "GET /big HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(conn, make([]byte, read)); err != nil {
			t.Fatal(err)
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}

	var all sync.WaitGroup
	for i := range 8 {
		all.Go(func() {
			name, body := fmt.Sprintf("/file%d", i), big(byte(i), 200<<10)
			if status, _, err := c.do("PUT", name, body); err != nil || status != http.StatusCreated {
				t.Errorf("PUT %s: %d %v", name, status, err)
				return
			}
			for path, want := range map[string][]byte{name: body, "/big": want} {
				if status, data, err := c.do("GET", path, nil); err != nil || status != http.StatusOK || !bytes.Equal(data, want) {
					t.Errorf("GET %s: %d, %d bytes, %v", path, status, len(data), err)
				}
			}
		})
	}
	all.Wait()

	// The computer's side closes, and comes again.
	disconnect()
	c.client.CloseIdleConnections()
	if status, _, err := c.do("GET", "/big", nil); err == nil {
		t.Errorf("without the computer, GET says %d", status)
	}
	c.connect()
	c.client.CloseIdleConnections()
	if got := c.get("/big"); !bytes.Equal(got, want) {
		t.Errorf("after a reconnect: %d bytes", len(got))
	}
}
