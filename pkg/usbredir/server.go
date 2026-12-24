package usbredir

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

// A Corral server relays a VM's USB port over a websocket. It sends one line
// of JSON first, which says whether it reached the VM, because a websocket
// cannot say why it closes in a way that every client sees.

type statusLine struct {
	Error string `json:"error,omitempty"`
}

// WriteStatus tells the client whether the server reached the VM. A nil err
// means that the USB protocol follows.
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
			return fmt.Errorf("the server closed the USB connection: %w", err)
		}
		if one[0] == '\n' {
			break
		}
		if line.Len() == maxStatusLine {
			return errors.New("the server's USB answer is too long")
		}
		line.WriteByte(one[0])
	}
	var s statusLine
	if err := json.Unmarshal(line.Bytes(), &s); err != nil {
		return errors.New("the server does not know USB devices")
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

// DialServer connects to the USB port of a VM on a Corral server. path is the
// VM's own address there: /api/usb/{namespace}/{name}, with its query.
func DialServer(ctx context.Context, base, token, path string) (net.Conn, error) {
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
		return nil, errors.New("the server refused: USB devices are off there, or you may not open this VM's console")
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
