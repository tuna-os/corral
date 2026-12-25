package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// An image is gigabytes, so the refusal of 3D graphics comes before the
// download.
func TestCreateLocalVM_Refuses3DBeforeItDownloads(t *testing.T) {
	gpuWithoutDBus(t)
	var downloads atomic.Int32
	images := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer images.Close()

	w := httptest.NewRecorder()
	createLocalVM(w, createRequest{Name: "gpuvm", ISO: images.URL + "/a.iso"})
	localCreates.Wait()
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "D-Bus") {
		t.Errorf("got %d %s, want the missing D-Bus display", w.Code, w.Body)
	}
	if n := downloads.Load(); n != 0 {
		t.Errorf("%d downloads", n)
	}
}

// gpuWithoutDBus asks for 3D graphics on a computer whose QEMU has no D-Bus
// display, and whose tools do nothing.
func gpuWithoutDBus(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	for _, name := range []string{"qemu-system-x86_64", "qemu-system-aarch64", "qemu-img"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CORRAL_QEMU_GPU", "1")
}
