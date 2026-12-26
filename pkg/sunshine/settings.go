package sunshine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tuna-os/corral/pkg/config"
)

// Settings is what `stream` needs to sign in to one VM's Sunshine.
type Settings struct {
	User        string `json:"user,omitempty"`
	Password    string `json:"password,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`

	// What an unfinished Setup leaves for the next run.
	Unconfirmed bool `json:"unconfirmed,omitempty"` // the guest may have another password
	Restart     bool `json:"restart,omitempty"`     // the running Sunshine has the old account
}

// SettingsPath is the file of the saved settings of one KubeVirt VM, named by
// its kubeconfig context, namespace and name.
func SettingsPath(kubeContext, namespace, name string) (string, error) {
	dir, err := config.LocateConfigDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(kubeContext + "\x00" + namespace + "\x00" + name))
	return filepath.Join(dir, "sunshine", hex.EncodeToString(sum[:16])+".json"), nil
}

// KubeContext is kubeContext, or kubectl's current context if it is empty, so
// that settings are never saved under an empty context.
func KubeContext(ctx context.Context, kubeContext string) (string, error) {
	if kubeContext != "" {
		return kubeContext, nil
	}
	out, err := exec.CommandContext(ctx, "kubectl", "config", "current-context").Output()
	if err != nil {
		return "", fmt.Errorf("finding the Kubernetes context: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Load reads the settings at path. A file that does not exist gives none.
func Load(path string) (Settings, error) {
	var s Settings
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

// save replaces the file at path with one that only its owner can read.
func (s Settings) save(path string) (err error) {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".settings-*") // mode 0600
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
