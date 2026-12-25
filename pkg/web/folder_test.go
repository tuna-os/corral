package web

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/davshare"
	"github.com/tuna-os/corral/pkg/relay"
)

const folderPath = "/api/folder/vms/desk?context=prod"

// fakeFolderPort stands for the VM: a connection whose other end the test has.
func fakeFolderPort(t *testing.T, fail error) <-chan net.Conn {
	t.Helper()
	old := folderDial
	t.Cleanup(func() { folderDial = old })
	guests := make(chan net.Conn, 1)
	folderDial = func(_ context.Context, kubeContext, ns, name string) (io.ReadWriteCloser, error) {
		if fail != nil {
			return nil, fail
		}
		if got := kubeContext + " " + ns + "/" + name; got != "prod vms/desk" {
			t.Errorf("the server connects to %q", got)
		}
		ours, theirs := net.Pipe()
		guests <- theirs
		return ours, nil
	}
	return guests
}

func TestFolderRelay(t *testing.T) {
	guests := fakeFolderPort(t, nil)
	fx := NewTestFixture()
	defer fx.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("from my computer"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder, err := davshare.Open(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = folder.Close() }()
	conn, err := relay.Dial(context.Background(), fx.Server.URL, "", folderPath, "no")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	end := make(chan error, 1)
	go func() { end <- folder.Serve(ctx, conn) }()

	guest := <-guests
	_ = guest.SetDeadline(time.Now().Add(10 * time.Second))
	ask := "GET /note.txt HTTP/1.1\r\nHost: localhost\r\n\r\n"
	head := binary.LittleEndian.AppendUint64(nil, 1)
	head = binary.LittleEndian.AppendUint16(head, uint16(len(ask)))
	if _, err := guest.Write(append(head, ask...)); err != nil {
		t.Fatal(err)
	}
	from := bufio.NewReader(guest)
	if _, err := from.Discard(10); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(from, nil)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "from my computer" {
		t.Errorf("the guest reads %q, %v", body, err)
	}
	// The folder is gone when the person ends it.
	stop()
	if err := <-end; err != nil {
		t.Error(err)
	}
	if _, err := io.Copy(io.Discard, guest); err != nil {
		t.Errorf("the port stays open: %v", err)
	}
}

func TestFolderRelay_WhoMay(t *testing.T) {
	t.Setenv("CORRAL_AUTH_REQUIRED", "1")
	t.Setenv("CORRAL_ADMINS", "alice")
	fakeFolderPort(t, errors.New("this VM takes no shared folder"))
	fx := NewTestFixture()
	defer fx.Close()
	for login, want := range map[string]int{"": http.StatusUnauthorized, "bob": http.StatusForbidden, "alice": http.StatusBadRequest} {
		req, err := http.NewRequest("GET", fx.Server.URL+folderPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		if login != "" {
			req.Header.Set("Tailscale-User-Login", login)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		// An admin gets as far as the websocket, which this request is not.
		if resp.StatusCode != want {
			t.Errorf("%q: %d, want %d", login, resp.StatusCode, want)
		}
	}
}

func TestFolderRelay_SaysWhyItFailed(t *testing.T) {
	fakeFolderPort(t, errors.New("this VM takes no shared folder"))
	fx := NewTestFixture()
	defer fx.Close()
	for path, want := range map[string]string{folderPath: "takes no shared folder", "/api/folder/libvirt/desk": "KubeVirt"} {
		if _, err := relay.Dial(context.Background(), fx.Server.URL, "", path, "no"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", path, err)
		}
	}
}
