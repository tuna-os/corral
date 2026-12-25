// Package sunshine pairs Moonlight with a Sunshine server without a person
// typing the PIN, and then starts the game stream (#923). Experimental.
//
// Corral makes the PIN, gives it to `moonlight pair`, and sends the same PIN to
// Sunshine's web API while that pairing waits.
package sunshine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/tlspin"
)

// clientName is how Sunshine lists the paired client.
const clientName = "Corral"

var errRefused = errors.New("sunshine refused the PIN")

// errNotAccepted is for old servers, whose "false" does not say why.
var errNotAccepted = errors.New("sunshine did not accept the PIN (refused, or Moonlight's request never arrived)")

// errNoList means the server is too old to list the pairings that wait.
var errNoList = errors.New("no list of pairing requests")

// API is the admin API of one Sunshine server.
type API struct {
	address, user, password string
	client                  *http.Client
}

// NewAPI talks to the server at address (host:port) and accepts only the
// certificate that pin names: Sunshine's certificate is self-signed.
func NewAPI(address, user, password string, pin tlspin.Pin) API {
	return API{address: address, user: user, password: password, client: &http.Client{
		Transport: &http.Transport{TLSClientConfig: pin.ClientConfig()},
		// Sunshine redirects to its setup page when it has no admin account.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (a API) call(ctx context.Context, method string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "https://"+a.address+"/api/pin", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(a.user, a.password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("sunshine at %s: %w", a.address, err)
	}
	defer func() { _ = res.Body.Close() }()
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return errors.New("sunshine refused the user name or password")
	case res.StatusCode == http.StatusNotFound && method == http.MethodGet:
		return errNoList
	case res.StatusCode/100 == 3:
		return errors.New("sunshine has no admin account yet: create one in its web page first")
	case res.StatusCode != http.StatusOK:
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return fmt.Errorf("sunshine answered %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
}

// pending lists the IDs of the pairing requests that wait for a PIN.
func (a API) pending(ctx context.Context) ([]string, error) {
	var out struct {
		Pairings []struct {
			ID string `json:"id"`
		} `json:"pairings"`
	}
	if err := a.call(ctx, http.MethodGet, nil, &out); err != nil {
		return nil, err
	}
	var ids []string
	for _, p := range out.Pairings {
		ids = append(ids, p.ID)
	}
	return ids, nil
}

// submit sends the PIN and reports whether Sunshine accepted it. An empty
// pairingID is for servers that know only one pairing at a time.
func (a API) submit(ctx context.Context, pin, pairingID string) (bool, error) {
	body := map[string]string{"pin": pin, "name": clientName}
	if pairingID != "" {
		body["pairing_id"] = pairingID
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return false, err
	}
	var out struct {
		Status any `json:"status"` // a bool, or a string in old releases
	}
	if err := a.call(ctx, http.MethodPost, raw, &out); err != nil {
		return false, err
	}
	return out.Status == true || out.Status == "true", nil
}

// Moonlight is the client program.
type Moonlight interface {
	// Paired reports whether this computer is paired with the host.
	Paired(ctx context.Context, host string) bool
	// Pair runs the pairing until it ends or ctx is cancelled.
	Pair(ctx context.Context, host, pin string) error
	// Stream shows the app of the host until the person leaves it.
	Stream(ctx context.Context, host, app string) error
}

// Session is one game stream from a Sunshine server.
type Session struct {
	API       API
	Moonlight Moonlight
	Host      string
	Log       io.Writer
	// Timeout limits the pairing; Interval is the pause between two checks.
	Timeout, Interval time.Duration
}

// Run pairs if this computer is not paired yet, and streams the desktop.
func (s Session) Run(ctx context.Context) error {
	if !s.Moonlight.Paired(ctx, s.Host) {
		if _, err := fmt.Fprintf(s.Log, "Pairing with %s; you do not need to type the PIN.\n", s.Host); err != nil {
			return err
		}
		if err := s.pair(ctx); err != nil {
			return fmt.Errorf("pairing with %s: %w", s.Host, err)
		}
	}
	return s.Moonlight.Stream(ctx, s.Host, "Desktop")
}

func (s Session) pair(ctx context.Context) error {
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		return err
	}
	pin := fmt.Sprintf("%04d", n)

	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	// Ask before moonlight starts: it shows a wrong password or certificate at
	// once, and tells our request apart from those that wait already. It cannot
	// tell ours from another client's that arrives first (see docs/sunshine.md).
	before, err := s.API.pending(ctx)
	legacy := errors.Is(err, errNoList)
	if err != nil && !legacy {
		return err
	}

	// Moonlight's window stays open after the pairing, so it is stopped here.
	pairCtx, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	var endErr error
	go func() {
		defer close(ended)
		endErr = s.Moonlight.Pair(pairCtx, s.Host, pin)
	}()
	defer func() { stop(); <-ended }()

	tick := time.NewTicker(s.Interval)
	defer tick.Stop()
	accepted, notAccepted := false, false
	// gaveUp says why ctx ended before the pairing did.
	gaveUp := func() error {
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			return fmt.Errorf("stopped before the pairing ended: %w", ctx.Err())
		case notAccepted && !accepted:
			return fmt.Errorf("%w after %s: %w", errNotAccepted, s.Timeout, ctx.Err())
		}
		return fmt.Errorf("no pairing after %s: %w", s.Timeout, ctx.Err())
	}
	for {
		select {
		case <-ended:
			if s.Moonlight.Paired(ctx, s.Host) {
				return nil
			}
			// The end of ctx kills moonlight, and select may see that first.
			if ctx.Err() != nil {
				return gaveUp()
			}
			if endErr != nil {
				return fmt.Errorf("moonlight ended without a pairing: %w", endErr)
			}
			return errors.New("moonlight ended without a pairing")
		case <-ctx.Done():
			return gaveUp()
		case <-tick.C:
		}
		switch {
		case accepted:
			if s.Moonlight.Paired(ctx, s.Host) {
				return nil
			}
		case legacy:
			// "false" also means that moonlight's request has not arrived yet.
			accepted, err = s.API.submit(ctx, pin, "")
			if err == nil {
				notAccepted = !accepted
			}
		default:
			accepted, err = s.submitToNew(ctx, pin, before)
		}
		// Other errors after the end of ctx come from the request it cut off.
		if err != nil && (errors.Is(err, errRefused) || ctx.Err() == nil) {
			return err
		}
	}
}

// submitToNew sends the PIN to the one request that appeared after before. It
// reports false with no error while there is none yet.
func (s Session) submitToNew(ctx context.Context, pin string, before []string) (bool, error) {
	ids, err := s.API.pending(ctx)
	if err != nil {
		return false, err
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(before, id) })
	switch len(ids) {
	case 0:
		return false, nil
	case 1:
		ok, err := s.API.submit(ctx, pin, ids[0])
		if err == nil && !ok {
			err = errRefused
		}
		return ok, err
	}
	return false, errors.New("another client is pairing with this server at the same time: try again")
}
