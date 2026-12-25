// corral-sunshine is the game-stream Corral plugin (#923), experimental: it
// pairs Moonlight with a Sunshine server in a VM and starts the stream, with no
// PIN to type. Invoked as `corral sunshine`.
//
// Sunshine must already run in the guest. The PIN exchange is in pkg/sunshine.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/plugin/sdk"
	"github.com/tuna-os/corral/pkg/sunshine"
	"github.com/tuna-os/corral/pkg/tlspin"
)

const passwordEnv = "CORRAL_SUNSHINE_PASSWORD"

// moonlight runs the Moonlight program at path.
type moonlight struct{ path string }

func (m moonlight) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, m.path, args...)
	// Moonlight has no use for Sunshine's admin password.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, passwordEnv+"=") })
	return cmd
}

// run shows Moonlight's own messages on stderr.
func (m moonlight) run(ctx context.Context, args ...string) error {
	cmd := m.command(ctx, args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

// Paired relies on `moonlight list`, which fails for a host that is not paired.
func (m moonlight) Paired(ctx context.Context, host string) bool {
	return m.command(ctx, "list", host).Run() == nil
}

func (m moonlight) Pair(ctx context.Context, host, pin string) error {
	return m.run(ctx, "pair", host, "--pin", pin)
}

func (m moonlight) Stream(ctx context.Context, host, app string) error {
	return m.run(ctx, "stream", host, app)
}

func findMoonlight(name string) (moonlight, error) {
	names := []string{"moonlight", "moonlight-qt"}
	if name != "" {
		names = []string{name}
	}
	for _, n := range names {
		if path, err := exec.LookPath(n); err == nil {
			return moonlight{path}, nil
		}
	}
	return moonlight{}, fmt.Errorf("%s not found: install Moonlight (https://moonlight-stream.org), or give its path with --moonlight", strings.Join(names, " and "))
}

// apiAddress is where Sunshine's admin API is for a host that moonlight takes:
// its port is one above the streaming port, 47989 unless the host names one.
func apiAddress(host string) (string, error) {
	if host == "" || strings.HasPrefix(host, "-") {
		return "", fmt.Errorf("%q is not a host name or address", host)
	}
	name, port := strings.Trim(host, "[]"), 47989
	if h, p, err := net.SplitHostPort(host); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil {
			return "", fmt.Errorf("%q has no numeric port", host)
		}
		name, port = h, n
	}
	return net.JoinHostPort(name, strconv.Itoa(port+1)), nil
}

func stream(ctx context.Context, host, path string, log io.Writer) error {
	user, password := os.Getenv("CORRAL_SUNSHINE_USER"), os.Getenv(passwordEnv)
	fingerprint := os.Getenv("CORRAL_SUNSHINE_FINGERPRINT")
	if user == "" || password == "" {
		return errors.New("set CORRAL_SUNSHINE_USER and " + passwordEnv + " to Sunshine's admin account")
	}
	if fingerprint == "" {
		return errors.New("set CORRAL_SUNSHINE_FINGERPRINT to the SHA-256 fingerprint of Sunshine's certificate (see docs/sunshine.md)")
	}
	pin, err := tlspin.Parse(fingerprint)
	if err != nil {
		return err
	}
	address, err := apiAddress(host)
	if err != nil {
		return err
	}
	client, err := findMoonlight(path)
	if err != nil {
		return err
	}
	return sunshine.Session{
		API:       sunshine.NewAPI(address, user, password, pin),
		Moonlight: client, Host: host, Log: log,
		Timeout: 90 * time.Second, Interval: time.Second,
	}.Run(ctx)
}

func newRootCmd() *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "stream <host>",
		Short: "Pair Moonlight with Sunshine on a host and stream its desktop (experimental)",
		Long: `Experimental. Sunshine must already run on the host.

The command reads Sunshine's admin account from CORRAL_SUNSHINE_USER and
CORRAL_SUNSHINE_PASSWORD, and the SHA-256 fingerprint of its certificate from
CORRAL_SUNSHINE_FINGERPRINT.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return stream(cmd.Context(), args[0], path, cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&path, "moonlight", "", "Moonlight program (default: moonlight or moonlight-qt from PATH)")
	root := &cobra.Command{Use: "corral-sunshine", Short: "Game streams with Sunshine and Moonlight (experimental)", SilenceUsage: true}
	root.AddCommand(cmd)
	return root
}

func main() {
	if sdk.HandleMetadata(sdk.Metadata{
		Name:              "sunshine",
		Version:           "0.1.0",
		Description:       "Experimental: pair Moonlight with Sunshine in a VM and start the game stream",
		Capabilities:      []string{"cli-command"},
		Permissions:       []string{"sign in to Sunshine's web API", "run Moonlight"},
		SupportedBackends: []string{"all"},
	}) {
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := newRootCmd().ExecuteContext(ctx); err != nil {
		os.Exit(1)
	}
}
