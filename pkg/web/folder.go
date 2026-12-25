package web

import (
	"context"
	"errors"
	"io"
	"net/http"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/relay"
	"github.com/tuna-os/corral/pkg/vdi"
)

// A folder of a person's own computer, for a KubeVirt VM with the integrated
// display. The folder is never on this server: the client is the file server
// (package davshare), and this server only joins it to the VM's port.
//
// Three things must agree: the caller may open the VM's console, somebody
// allowed a folder for the VM, and no rule of its desktop pool turns it off.

func registerFolder(mux *http.ServeMux) {
	mux.Handle("GET /api/folder/{ns}/{name}", requireConsole(vdiConsoleGate(ruleGate(vdi.RuleFolders, consoleWebSocket(folderBridge)))))
	mux.Handle("GET /api/printer/{ns}/{name}", requireConsole(vdiConsoleGate(ruleGate(vdi.RulePrinters, consoleWebSocket(printerBridge)))))
}

// folderDial connects to the VM. Tests change it.
var folderDial = func(ctx context.Context, kubeContext, ns, name string) (io.ReadWriteCloser, error) {
	conn, err := kubevirt.InContext(kubeContext).DialFolder(ctx, ns, name)
	if err != nil {
		return nil, err // Not a nil pointer inside of an interface.
	}
	return conn, nil
}

// printerDial is folderDial for a printer (package ippshare). It has the same
// port and a permission of its own.
var printerDial = func(ctx context.Context, kubeContext, ns, name string) (io.ReadWriteCloser, error) {
	conn, err := kubevirt.InContext(kubeContext).DialPrinter(ctx, ns, name)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

func printerBridge(ws *websocket.Conn) {
	r := ws.Request()
	done := taskBegin(requestUser(r), "share printer", r.PathValue("ns")+"/"+r.PathValue("name"))
	done(relayPort(ws, "printer", func() (io.ReadWriteCloser, error) {
		return printerDial(r.Context(), requestKubeContext(r), r.PathValue("ns"), r.PathValue("name"))
	}))
	logging.Close(ws)
}

func folderBridge(ws *websocket.Conn) {
	r := ws.Request()
	done := taskBegin(requestUser(r), "share folder", r.PathValue("ns")+"/"+r.PathValue("name"))
	done(relayPort(ws, "folder", func() (io.ReadWriteCloser, error) {
		return folderDial(r.Context(), requestKubeContext(r), r.PathValue("ns"), r.PathValue("name"))
	}))
	logging.Close(ws)
}

// relayPort joins a client to a port of a VM on this server or on a peer. The
// client first gets one line that says whether that worked.
func relayPort(ws *websocket.Conn, kind string, dial func() (io.ReadWriteCloser, error)) error {
	ws.PayloadType = websocket.BinaryFrame
	if conn, isPeer := dialPeerConsole(ws, kind); isPeer {
		if conn == nil {
			err := errors.New("the server that has this VM refused the connection")
			return errors.Join(err, relay.WriteStatus(ws, err))
		}
		// The peer sends the line itself.
		copyWebsocket(ws, conn)
		return conn.Close()
	}
	err := onlyKubeVirt(ws.Request().PathValue("ns"))
	var conn io.ReadWriteCloser
	if demoMode {
		err = errors.New("the demo has no real VMs")
	}
	if err == nil {
		conn, err = dial()
	}
	if status := relay.WriteStatus(ws, err); err == nil && status != nil {
		return errors.Join(status, conn.Close())
	}
	if err != nil {
		return err
	}
	copyWebsocket(ws, conn)
	return conn.Close()
}
