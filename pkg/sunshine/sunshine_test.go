package sunshine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/tlspin"
)

const password = "s3cret-admin-password"

// fake is a Sunshine server and a moonlight client that talk to each other:
// a pairing waits from the moment moonlight starts until Sunshine gets a PIN.
type fake struct {
	mu        sync.Mutex
	legacy    bool // no GET /api/pin and no pairing_id, as Sunshine 2026.516 and older
	refuse    bool
	others    int   // pairing requests of other clients that appear with ours
	exit      error // moonlight pair ends at once with this
	closes    bool  // moonlight pair ends at once with status 0, without a pairing
	hang      bool  // Sunshine never answers the PIN
	ended     chan struct{}
	waiting   string
	submitted []map[string]string
	paired    bool
	streamed  []string
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if user, pass, ok := r.BasicAuth(); !ok || user != "admin" || pass != password {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.URL.Path == "/api/pin" && r.Method == http.MethodGet && !f.legacy:
		list := []map[string]string{}
		if f.waiting != "" {
			list = append(list, map[string]string{"id": "ours"})
			for range f.others {
				list = append(list, map[string]string{"id": "other"})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"pairings": list})
	case r.URL.Path == "/api/pin" && r.Method == http.MethodPost:
		body := map[string]string{}
		if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.submitted = append(f.submitted, body)
		if f.hang {
			f.mu.Unlock()
			<-r.Context().Done()
			f.mu.Lock()
			return
		}
		ok := !f.refuse && f.waiting != "" && body["pin"] == f.waiting
		f.paired = f.paired || ok
		if f.legacy { // old releases send the status as a string
			_ = json.NewEncoder(w).Encode(map[string]string{"status": map[bool]string{true: "true", false: "false"}[ok]})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"status": ok})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fake) Paired(context.Context, string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paired
}

// Pair stays open until it is stopped, as the Moonlight window does.
func (f *fake) Pair(ctx context.Context, _, pin string) error {
	f.mu.Lock()
	f.waiting = pin
	exit, closes, ended := f.exit, f.closes, f.ended
	f.mu.Unlock()
	if ended != nil {
		defer close(ended)
	}
	if exit != nil || closes {
		return exit
	}
	<-ctx.Done()
	return ctx.Err()
}

func (f *fake) Stream(_ context.Context, host, app string) error {
	f.streamed = append(f.streamed, host+" "+app)
	return nil
}

func start(t *testing.T, f *fake) (Session, *bytes.Buffer) {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	sum := sha256.Sum256(srv.Certificate().Raw)
	pin, err := tlspin.Parse(hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	log := &bytes.Buffer{}
	return Session{
		API:       NewAPI(strings.TrimPrefix(srv.URL, "https://"), "admin", password, pin),
		Moonlight: f, Host: "vm.example", Log: log,
		Timeout: 500 * time.Millisecond, Interval: time.Millisecond,
	}, log
}

func TestRunPairsWithoutATypedPINAndStreams(t *testing.T) {
	for name, legacy := range map[string]bool{"current": false, "legacy": true} {
		t.Run(name, func(t *testing.T) {
			f := &fake{legacy: legacy}
			s, log := start(t, f)
			if err := s.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			last := f.submitted[len(f.submitted)-1]
			if len(f.waiting) != 4 || last["pin"] != f.waiting || last["name"] == "" {
				t.Errorf("moonlight got PIN %q, Sunshine got %v", f.waiting, last)
			}
			if want := map[bool]string{false: "ours", true: ""}[legacy]; last["pairing_id"] != want {
				t.Errorf("pairing_id = %q, want %q", last["pairing_id"], want)
			}
			if len(f.streamed) != 1 || f.streamed[0] != "vm.example Desktop" {
				t.Errorf("streamed = %q", f.streamed)
			}
			if strings.Contains(log.String(), password) {
				t.Error("the password is in the log")
			}
		})
	}
}

func TestRunDoesNotPairAPairedHostAgain(t *testing.T) {
	f := &fake{paired: true}
	s, _ := start(t, f)
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.waiting != "" || len(f.submitted) != 0 || len(f.streamed) != 1 {
		t.Errorf("waiting=%q submitted=%v streamed=%v", f.waiting, f.submitted, f.streamed)
	}
}

func TestRunErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		f    *fake
		edit func(*Session)
		want string
	}{
		"refused PIN":        {f: &fake{refuse: true}, want: "refused the PIN"},
		"refused PIN legacy": {f: &fake{refuse: true, legacy: true}, want: "did not accept the PIN (refused, or Moonlight's request never arrived)"},
		"no answer legacy":   {f: &fake{hang: true, legacy: true}, want: "no pairing after"},
		"two clients":        {f: &fake{others: 1}, want: "another client"},
		"moonlight ends":     {f: &fake{exit: errors.New("exit status 1")}, want: "exit status 1"},
		"wrong password": {f: &fake{}, want: "user name or password",
			edit: func(s *Session) { s.API.password = "wrong-" + password }},
		"wrong certificate": {f: &fake{}, want: tlspin.ErrMismatch.Error(),
			edit: func(s *Session) { s.API = NewAPI(s.API.address, "admin", password, tlspin.Pin{}) }},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := start(t, tc.f)
			s.Log = io.Discard
			if tc.edit != nil {
				tc.edit(&s)
			}
			err := s.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), password) {
				t.Error("the password is in the error")
			}
			if len(tc.f.streamed) != 0 {
				t.Error("streamed after a failed pairing")
			}
		})
	}
}

// afterAnswer runs do once the answer to the request with this method is read.
type afterAnswer struct {
	next   http.RoundTripper
	method string
	do     func()
}

func (a afterAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := a.next.RoundTrip(r)
	if err == nil && r.Method == a.method {
		res.Body = closeThen{res.Body, a.do}
	}
	return res, err
}

type closeThen struct {
	io.ReadCloser
	do func()
}

func (c closeThen) Close() error {
	err := c.ReadCloser.Close()
	c.do()
	return err
}

// Moonlight is killed when the person stops the command, so its end and the
// cancellation reach the pairing loop together. select picks one at random,
// hence the repetitions.
func TestRunReportsACancellationAndNotTheEndOfMoonlight(t *testing.T) {
	for range 40 {
		f := &fake{legacy: true, refuse: true, ended: make(chan struct{})}
		s, _ := start(t, f)
		ctx, cancel := context.WithCancel(context.Background())
		s.API.client.Transport = afterAnswer{s.API.client.Transport, http.MethodPost, func() {
			cancel()
			<-f.ended
			time.Sleep(time.Millisecond) // for the loop's channel to close
		}}
		err := s.Run(ctx)
		cancel()
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped before") {
			t.Fatalf("err = %v, want the cancellation", err)
		}
	}
}

// A refusal that Sunshine did send counts, even if the time runs out with it.
func TestRunKeepsARefusalThatArrivesWithTheCancellation(t *testing.T) {
	s, _ := start(t, &fake{refuse: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.API.client.Transport = afterAnswer{s.API.client.Transport, http.MethodPost, cancel}
	if err := s.Run(ctx); !errors.Is(err, errRefused) {
		t.Fatalf("err = %v, want %v", err, errRefused)
	}
}

func TestRunSaysHowMoonlightEnded(t *testing.T) {
	s, _ := start(t, &fake{closes: true})
	err := s.Run(context.Background())
	if err == nil || !strings.HasSuffix(err.Error(), "moonlight ended without a pairing") {
		t.Errorf("status 0: err = %v", err)
	}
	exit := errors.New("exit status 1")
	s, _ = start(t, &fake{exit: exit})
	if err := s.Run(context.Background()); !errors.Is(err, exit) {
		t.Errorf("err = %v, does not wrap %v", err, exit)
	}
}
