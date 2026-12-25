package web

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCreateSecureBootRefusedOnCluster(t *testing.T) {
	w := httptest.NewRecorder()
	handleCreateVM(w, httptest.NewRequest(http.MethodPost, "/api/vms",
		strings.NewReader(`{"name":"sb","target":"cluster","secureBoot":true}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Secure Boot") {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
}

// A create that cannot work is refused before the download of gigabytes.
func TestCreateLocalVM_RefusesSecureBootBeforeItDownloads(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CORRAL_OVMF_SECBOOT_CODE", filepath.Join(t.TempDir(), "missing.fd"))
	t.Setenv("CORRAL_OVMF_SECBOOT_VARS", filepath.Join(t.TempDir(), "missing.fd"))
	var downloads atomic.Int32
	images := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer images.Close()

	w := httptest.NewRecorder()
	createLocalVM(w, createRequest{Name: "sbvm", ISO: images.URL + "/a.iso", UEFI: true, SecureBoot: true})
	localCreates.Wait()
	if w.Code != http.StatusBadRequest {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	if n := downloads.Load(); n != 0 {
		t.Errorf("%d downloads", n)
	}
}
