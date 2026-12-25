// corral-sunshine is the game-stream Corral plugin (#923), experimental: it
// pairs Moonlight with a Sunshine server in a VM and starts the stream, with no
// PIN to type. Invoked as `corral sunshine`.
//
// The guest setup and the PIN exchange are in pkg/sunshine.
package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/guestssh"
	"github.com/tuna-os/corral/pkg/kubevirt"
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

// vm names one KubeVirt VM.
type vm struct{ context, namespace, name string }

// resolve fills in the kubeconfig context. contextName is a Corral context.
func (v *vm) resolve(ctx context.Context, contextName string) error {
	if contextName == "" {
		v.context = config.KubeContext()
	} else {
		found, ok := config.FindContext(contextName)
		if !ok || found.Backend != "kubevirt" {
			return fmt.Errorf("%q is not a KubeVirt context (see corral context ls)", contextName)
		}
		v.context = found.Context
	}
	if v.context == "" {
		out, err := exec.CommandContext(ctx, "kubectl", "config", "current-context").Output()
		if err != nil {
			return fmt.Errorf("finding the Kubernetes context: %w", err)
		}
		v.context = strings.TrimSpace(string(out))
	}
	return nil
}

// settingsPath is the file of the saved settings of one VM.
func (v vm) settingsPath() (string, error) {
	dir, err := config.LocateConfigDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(v.context + "\x00" + v.namespace + "\x00" + v.name))
	return filepath.Join(dir, "sunshine", hex.EncodeToString(sum[:16])+".json"), nil
}

// sshGuest runs scripts in a VM over SSH, with a pinned host key.
type sshGuest struct{ args []string }

func newSSHGuest(v vm, user, identity string) (sshGuest, error) {
	for _, tool := range []string{"ssh", "virtctl"} {
		if _, err := exec.LookPath(tool); err != nil {
			return sshGuest{}, fmt.Errorf("%s not found: %w", tool, err)
		}
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return sshGuest{}, err
	}
	args, err := guestssh.Options(guestssh.Target{
		Context: v.context, Namespace: v.namespace, Name: v.name,
		User: user, Identity: identity, CacheDir: filepath.Join(cache, "corral", "guest-ssh"),
	})
	return sshGuest{append(args, "-o", "LogLevel=ERROR", guestssh.Host)}, err
}

// Run gives the script to sh, whatever the user's login shell is. A cancelled
// ctx stops ssh; a script that already runs in the guest may still finish.
func (g sshGuest) Run(ctx context.Context, script, stdin string) ([]byte, error) {
	command := "sh -c '" + strings.ReplaceAll(script, "'", `'"'"'`) + "'"
	cmd := exec.CommandContext(ctx, "ssh", append(slices.Clone(g.args), command)...)
	cmd.Stdin = strings.NewReader(stdin)
	// SIGTERM lets ssh stop its ProxyCommand. WaitDelay ends the wait for a
	// child that still holds the output.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// settings are the CORRAL_SUNSHINE_* variables, and for those that are unset
// what `setup` saved for the VM, if one is named.
func settings(ctx context.Context, v vm, contextName string) (sunshine.Settings, error) {
	s := sunshine.Settings{
		User:        os.Getenv("CORRAL_SUNSHINE_USER"),
		Password:    os.Getenv(passwordEnv),
		Fingerprint: os.Getenv("CORRAL_SUNSHINE_FINGERPRINT"),
	}
	if v.name == "" || (s.User != "" && s.Password != "" && s.Fingerprint != "") {
		return s, nil
	}
	if err := v.resolve(ctx, contextName); err != nil {
		return s, err
	}
	path, err := v.settingsPath()
	if err != nil {
		return s, err
	}
	saved, err := sunshine.Load(path)
	if err != nil {
		return s, fmt.Errorf("reading %s: %w", path, err)
	}
	s.User = cmp.Or(s.User, saved.User)
	s.Password = cmp.Or(s.Password, saved.Password)
	s.Fingerprint = cmp.Or(s.Fingerprint, saved.Fingerprint)
	return s, nil
}

func stream(ctx context.Context, host, path string, s sunshine.Settings, log io.Writer) error {
	user, password, fingerprint := s.User, s.Password, s.Fingerprint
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

func newStreamCmd() *cobra.Command {
	var path, contextName string
	var target vm
	cmd := &cobra.Command{
		Use:   "stream <host>",
		Short: "Pair Moonlight with Sunshine on a host and stream its desktop (experimental)",
		Long: `Experimental. Sunshine must run on the host (see "setup").

The command reads Sunshine's admin account from CORRAL_SUNSHINE_USER and
CORRAL_SUNSHINE_PASSWORD, and the SHA-256 fingerprint of its certificate from
CORRAL_SUNSHINE_FINGERPRINT. With --vm, it takes those that are unset from what
"setup" saved for that VM.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := settings(cmd.Context(), target, contextName)
			if err != nil {
				return err
			}
			return stream(cmd.Context(), args[0], path, s, cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&path, "moonlight", "", "Moonlight program (default: moonlight or moonlight-qt from PATH)")
	cmd.Flags().StringVar(&target.name, "vm", "", "Use the settings that setup saved for this VM")
	cmd.Flags().StringVarP(&target.namespace, "namespace", "n", kubevirt.DefaultNamespace, "Namespace of the VM")
	cmd.Flags().StringVar(&contextName, "context", "", "Corral context of the VM (default: the selected context)")
	return cmd
}

func newSetupCmd() *cobra.Command {
	var user, identity, contextName string
	var target vm
	var reset bool
	cmd := &cobra.Command{
		Use:   "setup <vm>",
		Short: "Install Sunshine in a Fedora VM and save what stream needs (experimental)",
		Long: `Experimental. Over SSH, installs Sunshine from the lizardbyte/stable COPR in a
package-based Fedora KubeVirt VM, enables its user service, creates an admin
account if there is none, and saves the account and the certificate's
fingerprint on this computer. The SSH user is the user of the guest's desktop,
with key authentication, and with sudo without a password to install.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target.name = args[0]
			if err := target.resolve(cmd.Context(), contextName); err != nil {
				return err
			}
			path, err := target.settingsPath()
			if err != nil {
				return err
			}
			guest, err := newSSHGuest(target, cmp.Or(user, os.Getenv("USER"), "fedora"), identity)
			if err != nil {
				return err
			}
			if err := (sunshine.Setup{Guest: guest, Path: path, Reset: reset, Log: cmd.ErrOrStderr()}).Run(cmd.Context()); err != nil {
				return err
			}
			next := "corral sunshine stream <address of the VM> --vm " + target.name + " --namespace " + target.namespace
			if contextName != "" {
				next += " --context " + contextName
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Sunshine is set up. Next:\n  %s\n", next)
			return err
		},
	}
	cmd.Flags().StringVarP(&user, "user", "u", "", "SSH username (default: $USER)")
	cmd.Flags().StringVarP(&identity, "identity", "i", "", "Private SSH key (otherwise use only the existing SSH agent)")
	cmd.Flags().StringVarP(&target.namespace, "namespace", "n", kubevirt.DefaultNamespace, "Namespace of the VM")
	cmd.Flags().StringVar(&contextName, "context", "", "Corral context of the VM (default: the selected context)")
	cmd.Flags().BoolVar(&reset, "reset-account", false, "Replace Sunshine's admin account if one exists")
	return cmd
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{Use: "corral-sunshine", Short: "Game streams with Sunshine and Moonlight (experimental)", SilenceUsage: true}
	root.AddCommand(newSetupCmd(), newStreamCmd())
	return root
}

func main() {
	if sdk.HandleMetadata(sdk.Metadata{
		Name:              "sunshine",
		Version:           "0.1.0",
		Description:       "Experimental: set up Sunshine in a VM, pair Moonlight with it and start the game stream",
		Capabilities:      []string{"cli-command"},
		Permissions:       []string{"install and configure Sunshine in a VM over SSH", "sign in to Sunshine's web API", "run Moonlight"},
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
