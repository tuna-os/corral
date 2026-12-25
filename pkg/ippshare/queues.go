package ippshare

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/logging"
)

// queueName is a queue of CUPS that cannot change the meaning of an address or
// of a file name.
var queueName = regexp.MustCompile(`^[^/\\?#%\s\x00-\x1f\x7f]{1,127}$`)

// Queues is the print queues of a CUPS server for one guest, which reaches them
// at ipp://address/printers/<queue>. Each queue is a Printer: the guest can
// print and see its own jobs, and cannot manage the server. server is
// ipp://host:port, reached over the unix socket if that file is there. The
// numbers of the guest's jobs are kept in jobs, a folder.
func Queues(server, socket, address, jobs string) http.Handler {
	var mu sync.Mutex
	queues := map[string]*Printer{}
	open := func(name string) (*Printer, error) {
		mu.Lock()
		defer mu.Unlock()
		if p := queues[name]; p != nil {
			return p, nil
		}
		p, err := Open(server + "/printers/" + url.PathEscape(name))
		if err != nil {
			return nil, err
		}
		p.host, p.path, p.dir = address, "/printers/"+name, filepath.Join(jobs, name)
		if _, err := os.Stat(socket); err == nil {
			p.client.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			}
		}
		queues[name] = p
		return p, nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, found := strings.CutPrefix(r.URL.Path, "/printers/")
		name, _, _ := strings.Cut(rest, "/")
		if !found || !queueName.MatchString(name) || name == "." || name == ".." {
			http.NotFound(w, r)
			return
		}
		p, err := open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		p.ServeHTTP(w, r)
	})
}

// ServeStream answers the HTTP of one connection that comes in on in and goes
// out on out, such as the standard streams of a process, until it closes.
func ServeStream(in io.Reader, out io.Writer, h http.Handler) error {
	// A pipe in between has the deadlines that net/http needs.
	ours, theirs := net.Pipe()
	go func() {
		defer logging.Close(theirs)
		if _, err := io.Copy(theirs, in); err != nil {
			slog.Debug("reading from the guest", "error", err)
		}
	}()
	sent := make(chan error, 1)
	go func() {
		_, err := io.Copy(out, theirs)
		sent <- err
	}()
	l := &oneConn{conn: make(chan net.Conn, 1), closed: make(chan struct{})}
	l.conn <- ours
	server := &http.Server{
		Handler: h, ReadHeaderTimeout: time.Minute,
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				logging.Close(l)
			}
		},
	}
	// It returns when the one connection closes.
	if err := server.Serve(l); !errors.Is(err, net.ErrClosed) {
		return err
	}
	// The guest closing first closes our pipe, which is how this ends.
	if err := <-sent; !errors.Is(err, io.ErrClosedPipe) {
		return err
	}
	return nil
}

// oneConn is a listener for one connection.
type oneConn struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *oneConn) Accept() (net.Conn, error) {
	select {
	case c := <-l.conn:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *oneConn) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *oneConn) Addr() net.Addr { return &net.UnixAddr{Name: "stream", Net: "unix"} }
