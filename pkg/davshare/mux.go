package davshare

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/logging"
)

// Port is the name of the guest's port, which spice-webdavd looks for.
const Port = "org.spice-space.webdav.0"

// maxConnections is how many connections a guest can have at once. What is
// above it is closed at once.
const maxConnections = 128

// maxPart is the longest part of a connection that goes in one piece.
const maxPart = 1<<16 - 1

// Serve gives the guest at the other end of port the folder. See ServeHandler.
func (f *Folder) Serve(ctx context.Context, port io.ReadWriteCloser) error {
	return ServeHandler(ctx, port, f)
}

// ServeHandler answers the HTTP requests of the guest at the other end of port,
// until ctx ends or the port closes. It closes port.
//
// Everything on the port is in parts: the number of the connection in 8 bytes,
// the length in 2, both little-endian, and that many bytes. A part without
// bytes closes the connection. The guest picks the numbers.
func ServeHandler(ctx context.Context, port io.ReadWriteCloser, h http.Handler) error {
	m := &mux{port: port, open: map[int64]*stream{}, fresh: make(chan net.Conn), done: make(chan struct{})}
	server := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       5 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := server.Serve(m); err != nil {
			slog.Debug("the folder's server ended", "error", err) // With the mux, which has the reason.
		}
	}()
	stop := context.AfterFunc(ctx, func() { logging.Close(port) })
	err := m.read()
	stop()
	close(m.done)
	err = errors.Join(err, ignoreClosed(port.Close()))
	m.closeAll()
	logging.Close(server)
	<-served
	if ctx.Err() != nil {
		return nil // The person ended it.
	}
	return err
}

func ignoreClosed(err error) error {
	if errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
		return nil
	}
	return err
}

type mux struct {
	port  io.ReadWriteCloser
	fresh chan net.Conn
	done  chan struct{}

	writing sync.Mutex
	mu      sync.Mutex
	open    map[int64]*stream
}

// read hands out what the guest sends. A connection that nobody reads holds up
// the others, which is the only way to slow the guest down.
func (m *mux) read() error {
	var head [10]byte
	part := make([]byte, maxPart)
	for {
		if _, err := io.ReadFull(m.port, head[:]); err != nil {
			return err
		}
		id := int64(binary.LittleEndian.Uint64(head[:8]))
		data := part[:binary.LittleEndian.Uint16(head[8:])]
		if _, err := io.ReadFull(m.port, data); err != nil {
			return err
		}
		m.mu.Lock()
		s, full := m.open[id], len(m.open) >= maxConnections
		m.mu.Unlock()
		switch {
		case len(data) == 0:
			if s != nil {
				s.forget()
			}
			continue
		case s == nil && full:
			if err := m.write(id, nil); err != nil {
				return err
			}
			continue
		case s == nil:
			ours, theirs := net.Pipe()
			s = &stream{Conn: theirs, feed: ours, id: id, mux: m}
			m.mu.Lock()
			m.open[id] = s
			m.mu.Unlock()
			select {
			case m.fresh <- s:
			case <-time.After(10 * time.Second):
				return errors.New("the folder does not take connections")
			}
		}
		if _, err := s.feed.Write(data); err != nil {
			slog.Debug("the guest wrote on a connection that is closed", "error", err)
		}
	}
}

func (m *mux) write(id int64, data []byte) error {
	part := make([]byte, 10, 10+len(data))
	binary.LittleEndian.PutUint64(part, uint64(id))
	binary.LittleEndian.PutUint16(part[8:], uint16(len(data)))
	m.writing.Lock()
	defer m.writing.Unlock()
	_, err := m.port.Write(append(part, data...))
	return err
}

func (m *mux) closeAll() {
	m.mu.Lock()
	all := make([]*stream, 0, len(m.open))
	for _, s := range m.open {
		all = append(all, s)
	}
	m.mu.Unlock()
	for _, s := range all {
		s.forget()
	}
}

// Accept, Close and Addr make a net.Listener of it.
func (m *mux) Accept() (net.Conn, error) {
	select {
	case c := <-m.fresh:
		return c, nil
	case <-m.done:
		return nil, net.ErrClosed
	}
}

func (m *mux) Close() error   { return nil }
func (m *mux) Addr() net.Addr { return &net.UnixAddr{Name: Port, Net: "unix"} }

// stream is one connection of the guest. Its Conn is the end that the server
// reads, and feed is where the mux puts what the guest sent.
type stream struct {
	net.Conn
	feed net.Conn
	id   int64
	mux  *mux
	once sync.Once
}

func (s *stream) Write(b []byte) (n int, err error) {
	for len(b) > 0 {
		part := b[:min(len(b), maxPart)]
		if s.gone() {
			return n, net.ErrClosed
		}
		if err := s.mux.write(s.id, part); err != nil {
			return n, err
		}
		n, b = n+len(part), b[len(part):]
	}
	return n, nil
}

func (s *stream) gone() bool {
	s.mux.mu.Lock()
	defer s.mux.mu.Unlock()
	return s.mux.open[s.id] != s
}

// forget ends the connection without a word to the guest.
func (s *stream) forget() (first bool) {
	s.once.Do(func() {
		first = true
		s.mux.mu.Lock()
		delete(s.mux.open, s.id)
		s.mux.mu.Unlock()
		logging.Close(s.feed, s.Conn)
	})
	return first
}

// Close ends the connection from this side.
func (s *stream) Close() error {
	if s.forget() {
		return s.mux.write(s.id, nil)
	}
	return nil
}
