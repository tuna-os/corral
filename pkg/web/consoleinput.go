package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/consoleinput"
	"github.com/tuna-os/corral/pkg/vdi"
)

// The relay of a VDI desktop's console finds out when a person last used it
// (#957). trackConsole gives the request a consoleUse, and the bridge that
// relays the console puts a meter for its protocol into it.
//
// The desktop apps use raw RDP, which the client and the other end encrypt between
// them. If that end is Corral's own display, the broker can ask it (#958).
//
// For these consoles there is neither, so their desktop always counts as used:
//   - Raw RDP to a server in the guest.
//   - Raw RDP to a display of an older version, or one that does not answer.
//   - A console that a Corral peer relays. Its person looks at the dashboard of
//     the peer, where nobody could tell them that the desktop stops.
//   - A console of another cluster than the broker's.

type consoleUseKey struct{}

// consoleUse is what a console tells the broker about its use.
type consoleUse struct {
	mu    sync.Mutex
	meter *consoleinput.Meter
	ask   vdi.AskInput
}

// Ask is vdi.Console.Ask.
func (u *consoleUse) Ask() vdi.AskInput {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.ask
}

// LastInput is vdi.Console.LastInput.
func (u *consoleUse) LastInput() (time.Time, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.meter == nil {
		return time.Time{}, false
	}
	return u.meter.LastInput()
}

// openDesktopConsole tells the broker about a console, and returns the function
// to call when it has closed.
func openDesktopConsole(b *vdi.Broker, ws *websocket.Conn) (closed func()) {
	r := ws.Request()
	use := &consoleUse{}
	if slices.Contains(b.Namespaces(), r.PathValue("ns")) && canMeasure(r) {
		*r = *r.WithContext(context.WithValue(r.Context(), consoleUseKey{}, use))
	}
	return b.OpenConsole(r.PathValue("ns"), r.PathValue("name"), vdi.Console{
		LastInput: use.LastInput,
		Ask:       use.Ask,
		Close:     func() { go closeIdleConsole(ws) },
	})
}

// closeIdleConsole ends the relay of a console. If the browser does not read any
// more, the relay waits in a write, and closing would wait for that write. The
// deadline ends both.
func closeIdleConsole(ws *websocket.Conn) {
	err := ws.SetDeadline(time.Now().Add(5 * time.Second))
	if err = errors.Join(err, ws.Close()); err != nil {
		slog.InfoContext(ws.Request().Context(), "close the console of an idle desktop", "error", err)
	}
}

func canMeasure(r *http.Request) bool {
	return r.Header.Get("Corral-Service-Identity") == "" && brokersCluster(r)
}

// askDisplay lets the broker ask the other end of a console when it was last
// used, if that end can say it: Corral's integrated display.
func askDisplay(ws *websocket.Conn, conn net.Conn) {
	use, ok := ws.Request().Context().Value(consoleUseKey{}).(*consoleUse)
	display, can := conn.(interface {
		SinceInput(context.Context) (time.Duration, error)
	})
	if !ok || !can {
		return
	}
	use.mu.Lock()
	defer use.mu.Unlock()
	use.ask = display.SinceInput
}

// measured returns what the client in ws sends. If that is the console of a VDI
// desktop, a meter reads along.
func measured(ws *websocket.Conn, meter func(now func() time.Time) *consoleinput.Meter) io.Reader {
	use, ok := ws.Request().Context().Value(consoleUseKey{}).(*consoleUse)
	if !ok {
		return ws
	}
	m := meter(vdiNow)
	use.mu.Lock()
	use.meter = m
	use.mu.Unlock()
	return io.TeeReader(ws, m)
}
