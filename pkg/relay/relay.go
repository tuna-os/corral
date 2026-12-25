// Package relay is the way from this computer to a port of a VM through a Corral
// server: a USB port, or the port for a shared folder.
package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/logging"
)

// The server relays the port over a websocket. It sends one line of JSON first,
// which says whether it reached the VM, because a websocket cannot say why it
// closes in a way that every client sees.

const maxStatusLine = 4 << 10

type statusLine struct {
	Error string `json:"error,omitempty"`
}

// WriteStatus tells the client whether the server reached the VM. A nil err
// means that the port follows.
func WriteStatus(w io.Writer, err error) error {
	var s statusLine
	if err != nil {
		s.Error = err.Error()
	}
	line, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = w.Write(append(line, '\n'))
	return err
}

func readStatus(r io.Reader) error {
	var line bytes.Buffer
	for one := make([]byte, 1); ; {
		if _, err := io.ReadFull(r, one); err != nil {
			return fmt.Errorf("the server closed the connection: %w", err)
		}
		if one[0] == '\n' {
			break
		}
		if line.Len() == maxStatusLine {
			return errors.New("the server's answer is too long")
		}
		line.WriteByte(one[0])
	}
	var s statusLine
	if err := json.Unmarshal(line.Bytes(), &s); err != nil {
		return errors.New("the server does not know this port")
	}
	if s.Error != "" {
		return errors.New(s.Error)
	}
	return nil
}

const (
	serverHandshake = 15 * time.Second
	serverAnswer    = time.Minute // the server connects to the VM first
)

// Path is the address of a VM's port on a server. kind is usb, folder or printer.
func Path(kind, namespace, name, kubeContext string) string {
	path := "/api/" + kind + "/" + url.PathEscape(namespace) + "/" + url.PathEscape(name)
	if kubeContext != "" {
		path += "?context=" + url.QueryEscape(kubeContext)
	}
	return path
}

// Dial connects to the port of a VM on a Corral server. See Path. refused is
// what a server that says no can mean.
func Dial(ctx context.Context, base, token, path, refused string) (net.Conn, error) {
	u, err := url.Parse(strings.TrimSuffix(base, "/") + path)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return nil, fmt.Errorf("%q is not the address of a Corral server", base)
	}
	cfg, err := websocket.NewConfig(u.String(), base)
	if err != nil {
		return nil, err
	}
	if token != "" {
		cfg.Header.Set("Authorization", "Bearer "+token)
	}
	dialing, cancel := context.WithTimeout(ctx, serverHandshake)
	defer cancel()
	ws, err := cfg.DialContext(dialing)
	if errors.Is(err, websocket.ErrBadStatus) {
		return nil, errors.New("the server refused: " + refused)
	}
	if err != nil {
		return nil, err
	}
	ws.PayloadType = websocket.BinaryFrame
	stop := context.AfterFunc(ctx, func() { logging.Close(ws) })
	defer stop()
	if err := ws.SetReadDeadline(time.Now().Add(serverAnswer)); err != nil {
		return nil, errors.Join(err, ws.Close())
	}
	if err := readStatus(ws); err != nil {
		return nil, errors.Join(err, ws.Close())
	}
	if err := ws.SetReadDeadline(time.Time{}); err != nil {
		return nil, errors.Join(err, ws.Close())
	}
	return ws, nil
}
