// Package davshare gives a folder of this computer to the guest of a VM.
//
// The guest runs spice-webdavd, which there is for Linux and Windows. It listens
// on the guest's own loopback address, and sends what comes in through a port of
// the VM. This
// package is the other end: it takes the connections apart (mux.go) and
// answers them as a WebDAV server. The guest needs no other part of Corral.
//
// The guest is not trusted. It sees nothing outside of the folder, it cannot
// follow a link out of it, and it cannot write unless the person allowed it.
package davshare

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/net/webdav"
)

// Folder is a folder that a guest can open.
type Folder struct {
	root  *os.Root
	dav   webdav.Handler
	write bool
}

// Open opens a folder for a guest. With write, the guest may change it.
func Open(dir string, write bool) (*Folder, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &fs.PathError{Op: "share", Path: dir, Err: errors.New("not a folder")}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	f := &Folder{root: root, write: write}
	f.dav = webdav.Handler{FileSystem: files{root, write}, LockSystem: webdav.NewMemLS()}
	return f, nil
}

// Close ends the access to the folder.
func (f *Folder) Close() error { return f.root.Close() }

// reads is what a guest may do with a folder that it may not change.
var reads = map[string]bool{"OPTIONS": true, "GET": true, "HEAD": true, "PROPFIND": true}

func (f *Folder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A web page in the guest's browser can point its own name at the guest's
	// loopback address. It cannot change the name in the request.
	if !loopback(r.Host) {
		http.Error(w, "this folder is for this computer only", http.StatusForbidden)
		return
	}
	switch {
	case !f.write && r.Method == http.MethodOptions:
		w.Header().Set("Allow", "OPTIONS, GET, HEAD, PROPFIND")
		w.Header().Set("DAV", "1")
		w.Header().Set("MS-Author-Via", "DAV")
		return
	case !f.write && !reads[r.Method]:
		http.Error(w, "this folder is read-only", http.StatusForbidden)
		return
	case r.Method == "PROPFIND":
		// Everything below a folder can be very much. RFC 4918 lets a server
		// refuse this, and a client then asks folder by folder.
		if d := r.Header.Get("Depth"); d != "0" && d != "1" {
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			if _, err := io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><D:error xmlns:D="DAV:"><D:propfind-finite-depth/></D:error>`); err != nil {
				slog.Debug("answering the guest", "error", err)
			}
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	}
	f.dav.ServeHTTP(w, r)
}

func loopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// files is a folder as package webdav wants it. os.Root keeps every path
// inside, also when something in the folder is a link to elsewhere.
type files struct {
	root  *os.Root
	write bool
}

// inside is name as a path below the folder.
func inside(name string) string {
	if p := strings.TrimPrefix(path.Clean("/"+name), "/"); p != "" {
		return filepath.FromSlash(p)
	}
	return "."
}

func (f files) may(op, name string) error {
	if !f.write || inside(name) == "." {
		return &fs.PathError{Op: op, Path: name, Err: fs.ErrPermission}
	}
	return nil
}

func (f files) Mkdir(_ context.Context, name string, perm os.FileMode) error {
	if err := f.may("mkdir", name); err != nil {
		return err
	}
	return f.root.Mkdir(inside(name), perm.Perm())
}

func (f files) RemoveAll(_ context.Context, name string) error {
	if err := f.may("remove", name); err != nil {
		return err
	}
	return f.root.RemoveAll(inside(name))
}

func (f files) Rename(_ context.Context, from, to string) error {
	if err := errors.Join(f.may("rename", from), f.may("rename", to)); err != nil {
		return fs.ErrPermission
	}
	return f.root.Rename(inside(from), inside(to))
}

func (f files) Stat(_ context.Context, name string) (os.FileInfo, error) {
	i, err := f.root.Stat(inside(name))
	if err != nil {
		return nil, err
	}
	if !plain(i) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	return info{i, path.Base(path.Clean("/" + name))}, nil
}

func (f files) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		if err := f.may("open", name); err != nil {
			return nil, err
		}
	}
	// To open a pipe is to wait for its other end, for ever.
	if i, err := f.root.Stat(inside(name)); err == nil && !plain(i) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	file, err := f.root.OpenFile(inside(name), flag, perm.Perm())
	if err != nil {
		return nil, err
	}
	return opened{file, f, ctx, name}, nil
}

// plain is a file or a folder: not a device, a pipe or a socket.
func plain(i os.FileInfo) bool { return i.IsDir() || i.Mode().IsRegular() }

type opened struct {
	*os.File
	in   files
	ctx  context.Context
	name string
}

// Readdir leaves out what the guest cannot open. One such entry would
// otherwise end the whole list.
func (o opened) Readdir(count int) ([]os.FileInfo, error) {
	all, err := o.File.Readdir(count)
	kept := all[:0]
	for _, i := range all {
		if i.Mode()&fs.ModeSymlink != 0 {
			to, err := o.in.Stat(o.ctx, path.Join(o.name, i.Name()))
			if err != nil {
				continue
			}
			i = to
		}
		if plain(i) {
			kept = append(kept, info{i, i.Name()})
		}
	}
	return kept, err
}

func (o opened) Stat() (os.FileInfo, error) {
	i, err := o.File.Stat()
	if err != nil {
		return nil, err
	}
	return info{i, path.Base(path.Clean("/" + o.name))}, nil
}

// info has the type of a file by its name. The other way is to open each file
// of a folder and read from it.
type info struct {
	os.FileInfo
	name string
}

func (i info) Name() string { return i.name }

func (i info) ContentType(context.Context) (string, error) {
	if t := mime.TypeByExtension(path.Ext(i.name)); t != "" {
		return t, nil
	}
	return "application/octet-stream", nil
}
