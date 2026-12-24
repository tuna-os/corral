package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/qemu"
)

func cached(t *testing.T, url string) (path, content string) {
	t.Helper()
	path, err := downloadToCache(url)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, string(data)
}

func TestDownloadToCache_KeepsImagesOfDifferentURLsApart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = io.WriteString(w, r.URL.String())
	}))
	defer srv.Close()
	// An image an older Corral cached under its bare name, from some URL.
	stale := filepath.Join(qemu.VMHome(), "cache", "disk.qcow2")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("unknown"), 0o600); err != nil {
		t.Fatal(err)
	}

	images := []string{"/fedora/disk.qcow2", "/debian/disk.qcow2", "/debian/disk.qcow2?v=2"}
	for range 2 { // the second round comes from the cache
		for _, image := range images {
			path, content := cached(t, srv.URL+image)
			if content != image {
				t.Errorf("%s gave the image of %s", image, content)
			}
			if !strings.HasSuffix(path, "-disk.qcow2") {
				t.Errorf("%s is cached as %s, want the file name and extension kept", image, path)
			}
		}
	}
	if hits != len(images) {
		t.Errorf("%d downloads, want one per URL", hits)
	}
}

func TestCacheName(t *testing.T) {
	for _, bad := range []string{"https://x/images/..", "https://x/images/%2e%2e", "https://x/", "https://x", "https://x/%zz"} {
		if name, err := cacheName(bad); err == nil {
			t.Errorf("cacheName(%q) = %q, want an error", bad, name)
		}
	}
	for _, odd := range []string{"https://x/a%2F..%2Fb,snapshot=on.iso", "https://x/" + strings.Repeat("a", 400) + ".iso"} {
		name, err := cacheName(odd)
		if err != nil || len(name) > 200 || strings.ContainsAny(name, "/,= ") || !strings.HasSuffix(name, ".iso") {
			t.Errorf("cacheName(%q) = %q, %v", odd, name, err)
		}
	}
}

// A server that stops sending must not leave a VM in "creating" for ever, and
// one that is only slow must not be cut off.
func TestDownloadToCache_GivesUpOnAStalledServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := downloadIdleLimit
	downloadIdleLimit = 300 * time.Millisecond
	t.Cleanup(func() { downloadIdleLimit = old })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/no-answer.iso" {
			<-release
			return
		}
		for range 5 {
			_, _ = io.WriteString(w, "x")
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
		if r.URL.Path == "/half.iso" {
			<-release
		}
	}))
	defer srv.Close()
	defer close(release)

	for _, stalls := range []string{"/no-answer.iso", "/half.iso"} {
		done := make(chan error, 1)
		go func() { _, err := downloadToCache(srv.URL + stalls); done <- err }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "sent nothing") {
				t.Errorf("%s: %v, want a stall", stalls, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the download never gave up", stalls)
		}
	}
	if _, content := cached(t, srv.URL+"/slow.iso"); content != "xxxxx" {
		t.Errorf("a slow download gave %q", content)
	}
}
