package web

import (
	"errors"
	"net/http"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/vdagent"
)

// handleGuestFile puts the body into the guest of a KubeVirt VM with the
// integrated display. Two things must agree: the caller may open the VM's
// console, and somebody allowed files for the VM.
// POST /api/files/{ns}/{name}?name=<file>
func handleGuestFile(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if _, _, ok := parsePeerNamespace(ns); ok {
		errResp(w, http.StatusBadRequest, errors.New("open the VM's own Corral to send it a file"))
		return
	}
	file := r.URL.Query().Get("name")
	if file == "" {
		errResp(w, http.StatusBadRequest, errors.New("the file needs a name"))
		return
	}
	if r.ContentLength < 0 {
		errResp(w, http.StatusLengthRequired, errors.New("the guest must know the size of the file first"))
		return
	}
	done := taskBegin(requestUser(r), "send file", ns+"/"+name)
	err := kubevirt.InContext(rURLContext(r)).SendFile(r.Context(), ns, name, file, r.ContentLength, r.Body)
	done(err)
	if err != nil {
		errResp(w, guestFileStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

func guestFileStatus(err error) int {
	switch {
	case errors.Is(err, kubevirt.ErrFileTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, kubevirt.ErrFilesOff):
		return http.StatusForbidden
	case errors.Is(err, kubevirt.ErrNoDisplay), errors.Is(err, vdagent.ErrNoAgent):
		return http.StatusConflict
	}
	return http.StatusBadGateway
}
