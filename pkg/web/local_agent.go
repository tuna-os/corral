package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/vdagent"
)

func registerLocalAgent(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/local/vms/{name}/clipboard", desktopOnly(handleGetClipboard))
	mux.HandleFunc("PUT /api/local/vms/{name}/clipboard", desktopOnly(handleSetClipboard))
	mux.HandleFunc("POST /api/local/vms/{name}/files", desktopOnly(handleSendFile))
}

// clipboard has a text or a picture.
type clipboard struct {
	Text string `json:"text,omitempty"`
	PNG  []byte `json:"png,omitempty"`
}

func agentErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, qemu.ErrInvalidVMName):
		errResp(w, http.StatusBadRequest, err)
	case errors.Is(err, vdagent.ErrNoAgent), errors.Is(err, vdagent.ErrEmpty):
		errResp(w, http.StatusConflict, err)
	default:
		errResp(w, http.StatusBadGateway, err)
	}
}

func handleGetClipboard(w http.ResponseWriter, r *http.Request) {
	agent, err := qemu.Agent(r.PathValue("name"))
	if err != nil {
		agentErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	kind, data, err := agent.Clipboard(ctx)
	if err != nil {
		agentErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if kind == vdagent.PNG {
		jsonResp(w, http.StatusOK, clipboard{PNG: data})
		return
	}
	jsonResp(w, http.StatusOK, clipboard{Text: string(data)})
}

func handleSetClipboard(w http.ResponseWriter, r *http.Request) {
	var c clipboard
	// A picture is a third longer in JSON.
	if err := json.NewDecoder(io.LimitReader(r.Body, vdagent.MaxClipboard*3/2)).Decode(&c); err != nil {
		errResp(w, http.StatusBadRequest, fmt.Errorf("reading the clipboard: %w", err))
		return
	}
	agent, err := qemu.Agent(r.PathValue("name"))
	if err != nil {
		agentErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	kind, data := vdagent.Text, []byte(c.Text)
	if len(c.PNG) > 0 {
		kind, data = vdagent.PNG, c.PNG
	}
	if err := agent.SetClipboard(ctx, kind, data); err != nil {
		agentErr(w, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleSendFile puts the body into the guest as a file. The agent saves it in
// the Downloads folder of who is signed in.
func handleSendFile(w http.ResponseWriter, r *http.Request) {
	name, file := r.PathValue("name"), r.URL.Query().Get("name")
	if r.ContentLength < 0 {
		errResp(w, http.StatusLengthRequired, errors.New("the guest must know the size of the file first"))
		return
	}
	agent, err := qemu.Agent(name)
	if err != nil {
		agentErr(w, err)
		return
	}
	done := taskBegin(requestUser(r), "send file", localNS+"/"+name)
	err = agent.SendFile(r.Context(), file, r.ContentLength, r.Body)
	done(err)
	if err != nil {
		agentErr(w, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}
