package ippshare

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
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

// Queues gives one guest each named CUPS queue at ipp://address/printers/<queue>
// and the default queue at ipp://address/ipp/print. Each is a Printer: the
// guest can print and see its own jobs, and cannot manage the server. server
// is ipp://host:port, reached over the unix socket if that file is there. The
// numbers of the guest's jobs are kept in jobs, a folder.
func Queues(server, socket, address, jobs string) http.Handler {
	type key struct{ name, path string }
	var mu sync.Mutex
	queues := map[key]*Printer{}
	defaultPrinter, defaultErr := Open(strings.TrimSuffix(server, "/") + "/")
	if defaultErr == nil {
		useSocket(defaultPrinter, socket)
	}
	open := func(name, path string) (*Printer, error) {
		cacheKey := key{name, path}
		mu.Lock()
		defer mu.Unlock()
		if p := queues[cacheKey]; p != nil {
			return p, nil
		}
		p, err := Open(server + "/printers/" + url.PathEscape(name))
		if err != nil {
			return nil, err
		}
		p.host, p.path, p.dir = address, path, filepath.Join(jobs, name)
		useSocket(p, socket)
		queues[cacheKey] = p
		return p, nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := path.Clean(r.URL.Path)
		if at == Path || path.Dir(at) == Path {
			if !(&Printer{host: address}).at(r.Host) {
				http.Error(w, "use the address of the printer", http.StatusForbidden)
				return
			}
			name, err := defaultQueue(r, defaultPrinter, defaultErr)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			p, err := open(name, Path)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			p.ServeHTTP(w, r)
			return
		}
		rest, found := strings.CutPrefix(r.URL.Path, "/printers/")
		name, _, _ := strings.Cut(rest, "/")
		if !found || !queueName.MatchString(name) || name == "." || name == ".." {
			http.NotFound(w, r)
			return
		}
		p, err := open(name, "/printers/"+name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		p.ServeHTTP(w, r)
	})
}

func useSocket(p *Printer, socket string) {
	if socket == "" {
		return
	}
	if _, err := os.Stat(socket); err != nil {
		return
	}
	p.client.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}
}

// defaultQueue resolves CUPS' default destination for each guest connection.
func defaultQueue(r *http.Request, p *Printer, err error) (string, error) {
	if err != nil {
		return "", err
	}
	request := &message{version: [2]byte{2, 0}, code: opGetDefault, id: 1, groups: []group{{
		groupOperation, []attribute{text(tagCharset, "attributes-charset", "utf-8"), text(tagLanguage, "attributes-natural-language", "en")},
	}}}
	body, err := http.NewRequestWithContext(r.Context(), http.MethodPost, p.url, bytes.NewReader(request.bytes()))
	if err != nil {
		return "", err
	}
	body.Header.Set("Content-Type", "application/ipp")
	response, err := p.client.Do(body)
	if err != nil {
		return "", err
	}
	defer logging.Close(response.Body)
	if response.StatusCode != http.StatusOK {
		return "", errors.New("CUPS-Get-Default: " + response.Status)
	}
	answer, err := readMessage(bufio.NewReader(response.Body), mostAnswered)
	if err != nil {
		return "", err
	}
	if answer.code >= firstStatusOfError {
		return "", errors.New("CUPS has no default destination")
	}
	for _, g := range answer.groups {
		if g.tag != groupPrinter {
			continue
		}
		if a := g.find("printer-name"); a != nil && len(a.values) == 1 {
			name := string(a.values[0].data)
			if queueName.MatchString(name) && name != "." && name != ".." {
				return name, nil
			}
		}
	}
	return "", errors.New("CUPS-Get-Default returned no printer name")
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
