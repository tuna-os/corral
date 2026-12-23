package vmtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The publication boundary.
//
// The artifact directory is operational: raw logs, host paths, whatever the
// guest printed. Uploading it whole means every file anybody later adds to it
// is published too. So nothing is published by being there — a file leaves
// this machine only if it is named below, and only after redaction.
//
// Boot frames and the timelapse are not on the list. Text can be redacted and
// pixels cannot, and nothing here can tell which of two hundred frames shows
// somebody typing a passphrase.

// publishedText maps each text file that may be published to its source in the
// artifact directory.
var publishedText = []struct{ name, source string }{
	{"serial.log", "serial.log"},
	{"failed-units.txt", "diagnostics/failed-units.txt"},
	{"bootc-status.json", "diagnostics/bootc-status.json"},
	{"journal-warnings.txt", "diagnostics/journal-warnings.txt"},
}

// publishedFrames are the frames that may be published.
var publishedFrames = []string{labelReady + ".png", labelFailure + ".png"}

// Bounds on what is published.
const (
	maxTextBytes    = 1 << 20
	maxFrameBytes   = 32 << 20
	maxReceiptBytes = 4 << 20
)

func publishable(name string) bool {
	if name == ReceiptFile {
		return true
	}
	for _, text := range publishedText {
		if name == text.name {
			return true
		}
	}
	for _, frame := range publishedFrames {
		if name == frame {
			return true
		}
	}
	return false
}

// clearEvidence removes the publishable evidence an earlier run left in the
// artifact directory, so a step this run never reaches cannot pass off the
// last run's log as its own. The earlier result goes first: it names files to
// upload, and a run that is killed never replaces it.
func clearEvidence(artifacts string) error {
	root, err := os.OpenRoot(artifacts)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	stale := append([]string{ResultFile}, publishedFrames...)
	for _, text := range publishedText {
		stale = append(stale, filepath.FromSlash(text.source))
	}
	for _, name := range stale {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("clearing evidence of an earlier run: %w", err)
		}
	}
	return nil
}

// publication is an open publication directory. It holds the directory itself,
// not its path, so replacing the path mid-run redirects nothing.
type publication struct {
	dir  string
	root *os.Root
	// artifacts is where content that is not evidence is moved to.
	artifacts string
}

func (p *publication) close() { _ = p.root.Close() }

// openPublication creates the directory, or empties one an earlier run
// published to. It refuses a directory that holds anything else, and moves that
// out first: a caller may upload the directory whatever corral says about it,
// and corral cannot vouch for files it did not write.
func openPublication(dir, artifacts string) (*publication, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return nil, errors.Join(fmt.Errorf("the publication path %s is not a directory", dir),
			setAside(filepath.Dir(dir), []string{filepath.Base(dir)}, artifacts, filepath.Dir(dir)))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("creating the publication directory: %w", err)
	}
	around, inside, err := overlap(dir, artifacts)
	if err != nil {
		return nil, err
	}
	overlapErr := fmt.Errorf("the publication directory %s and the artifact directory %s must not contain each other", dir, artifacts)
	if around {
		// Everything in it may be the caller's working files. Leave them.
		return nil, fmt.Errorf("%w: do not upload %s", overlapErr, dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	p := &publication{dir: dir, root: root, artifacts: artifacts}
	names, err := p.names()
	// The old evidence goes even when the directory is then refused: a caller
	// that uploads it regardless must not find an earlier run's receipt.
	for _, name := range names {
		if publishable(name) {
			err = errors.Join(err, root.Remove(name))
		}
	}
	err = errors.Join(err, p.sweep(nil))
	if inside {
		err = errors.Join(overlapErr, err)
	}
	if err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

// overlap reports whether dir is or contains other, and whether it is inside
// other.
func overlap(dir, other string) (around, inside bool, err error) {
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return false, false, err
	}
	if other, err = filepath.EvalSymlinks(other); err != nil {
		return false, false, err
	}
	contains := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && filepath.IsLocal(rel)
	}
	return contains(dir, other), contains(other, dir), nil
}

// inPlace reports whether the path still names the directory corral opened.
func (p *publication) inPlace() (bool, error) {
	held, err := p.root.Stat(".")
	if err != nil {
		return false, err
	}
	at, err := os.Lstat(p.dir)
	if err != nil {
		return false, err
	}
	return os.SameFile(held, at), nil
}

// uploads returns the paths of the files corral wrote. When the path names
// some other directory, those files are not at it, and there are none.
func (p *publication) uploads(files []ReceiptItem) []string {
	if inPlace, err := p.inPlace(); err != nil || !inPlace {
		return nil
	}
	var paths []string
	for _, file := range files {
		paths = append(paths, filepath.Join(p.dir, file.Name))
	}
	return paths
}

// sweep moves everything that is not one of the published files out of the
// directory. Finding anything is an error, moved or not.
func (p *publication) sweep(published []ReceiptItem) error {
	parent, base := filepath.Split(p.dir)
	switch inPlace, err := p.inPlace(); {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("the publication directory %s was removed during the run", p.dir)
	case err != nil:
		return err
	case !inPlace:
		return errors.Join(fmt.Errorf("the publication directory %s was replaced during the run", p.dir),
			setAside(parent, []string{base}, p.artifacts, parent))
	}
	names, err := p.names()
	if err != nil {
		return err
	}
	unexpected := slices.DeleteFunc(names, func(name string) bool {
		return slices.ContainsFunc(published, func(item ReceiptItem) bool { return item.Name == name })
	})
	if len(unexpected) == 0 {
		return nil
	}
	return errors.Join(fmt.Errorf("the publication directory %s held %q, which corral did not publish", p.dir, unexpected),
		setAside(p.dir, unexpected, p.artifacts, parent))
}

// rename is a variable so that a test can make a move fail.
var rename = os.Rename

// setAside moves the named entries of dir into a new private directory under
// the first of parents that can take them; a rename cannot cross filesystems.
// It moves and never deletes, because the files may be the only copy of
// something the caller named by mistake.
func setAside(dir string, names []string, parents ...string) error {
	var problems []error
	for _, parent := range parents {
		to, err := os.MkdirTemp(parent, "unpublished-")
		if err != nil {
			problems = append(problems, err)
			continue
		}
		var left []string
		for _, name := range names {
			if err := rename(filepath.Join(dir, name), filepath.Join(to, name)); err != nil {
				problems = append(problems, err)
				left = append(left, name)
			}
		}
		if len(left) == 0 {
			return nil
		}
		if len(left) == len(names) {
			problems = append(problems, os.Remove(to))
		}
		names = left
	}
	return fmt.Errorf("%q could not be moved out of %s, so do not upload it: %w", names, dir, errors.Join(problems...))
}

func (p *publication) names() ([]string, error) {
	entries, err := fs.ReadDir(p.root.FS(), ".")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names, nil
}

// export publishes the evidence and then the receipt. One file that cannot be
// published does not stop the others — a failed run's evidence is the reason
// to have any — but it is an error, and the receipt says the run failed.
func (p *publication) export(spec *Spec, result *Result, artifacts string) error {
	redact := newRedactor(spec)
	var files []ReceiptItem
	var problems []error
	// The directory was empty when the run began. Whatever is in it now is not
	// corral's, whatever its name.
	if err := p.sweep(nil); err != nil {
		problems = append(problems, err)
	}
	add := func(name string, data []byte, truncated bool) {
		if err := p.write(name, data); err != nil {
			problems = append(problems, err)
			return
		}
		files = append(files, ReceiptItem{Name: name, SHA256: sha256Of(data), Bytes: len(data), Truncated: truncated})
	}

	source, err := os.OpenRoot(artifacts)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	for _, text := range publishedText {
		data, err := readRegular(source, filepath.FromSlash(text.source), 0)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			problems = append(problems, err)
			continue
		}
		clean, truncated := lastBytes(redact.text(string(data)), maxTextBytes)
		add(text.name, []byte(clean), truncated)
	}
	// A capture with a hash was read back and decoded, blank or not. Anything
	// else is not known to be an image.
	if c := result.Capture; c != nil && c.SHA256 != "" {
		data, err := readRegular(source, c.File, maxFrameBytes)
		switch {
		case err != nil:
			problems = append(problems, err)
		case sha256Of(data) != c.SHA256:
			problems = append(problems, fmt.Errorf("%s changed after it was captured", c.File))
		default:
			add(c.File, data, false)
		}
	}

	if err := p.sweep(files); err != nil {
		problems = append(problems, err)
	}

	exportErr := errors.Join(problems...)
	evidence := Assertion{ID: "evidence-published", Required: true, Status: AssertionPassed}
	// The receipt describes the verdict the caller is about to reach.
	final := *result
	if exportErr != nil {
		evidence.Status, evidence.Detail = AssertionFailed, redact.clip(exportErr.Error(), maxDetail)
		if final.ExitCode == ExitOK {
			exportErr = final.fail(ExitEvidence, exportErr)
		}
	}
	receipt := newReceipt(spec, &final, redact, files)
	receipt.Assertions = append(receipt.Assertions, evidence)
	receiptErr := p.writeReceipt(receipt)
	if receiptErr == nil {
		files = append(files, ReceiptItem{Name: ReceiptFile})
	}
	result.Uploads = p.uploads(files)
	return errors.Join(exportErr, receiptErr)
}

func (p *publication) writeReceipt(receipt *Receipt) error {
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > maxReceiptBytes {
		return fmt.Errorf("the receipt is %d bytes, over the limit of %d", len(data), maxReceiptBytes)
	}
	return p.write(ReceiptFile, append(data, '\n'))
}

// write creates one file. O_EXCL makes a file or symlink that something else
// put there an error instead of a destination.
func (p *publication) write(name string, data []byte) error {
	if !publishable(name) {
		return fmt.Errorf("%q is not a file corral publishes", name)
	}
	f, err := p.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("publishing %s: %w", name, err)
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		// Half a file is not evidence.
		return fmt.Errorf("publishing %s: %w", name, errors.Join(err, p.root.Remove(name)))
	}
	return nil
}

// readRegular reads a file inside root, refusing symlinks and special files at
// every level. A limit of 0 means none.
func readRegular(root *os.Root, name string, limit int64) ([]byte, error) {
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		if info, err := root.Lstat(dir); err != nil {
			return nil, err
		} else if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory, so %s is not published", dir, name)
		}
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file, so it is not published", name)
	}
	if limit > 0 && info.Size() > limit {
		return nil, fmt.Errorf("%s is %d bytes, over the limit of %d", name, info.Size(), limit)
	}
	return root.ReadFile(name)
}

// lastBytes keeps the end of s, from a line boundary where there is one. The
// end is where a boot that failed says why.
func lastBytes(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	s = s[len(s)-limit:]
	if _, rest, found := strings.Cut(s, "\n"); found {
		s = rest
	}
	return s, true
}
