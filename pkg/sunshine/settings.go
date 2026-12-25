package sunshine

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
