package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/tuna-os/corral/pkg/davshare"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/relay"
)

// Folders of this computer for VMs on another Corral server. The desktop app
// asks its own server for this, as with USB devices: see local_usb.go. The
// other end is folder.go.

// folderShare is a folder that a VM elsewhere can open, or could until Error.
type folderShare struct {
	ID int `json:"id"`
	remoteTarget
	Folder string `json:"folder"`
	Write  bool   `json:"write"`
	// Active is false once it ended. Error says why, if nobody asked for it.
	Active bool   `json:"active"`
	Error  string `json:"error,omitempty"`

	stop  context.CancelFunc
	ended chan struct{}
}

type folderShares struct {
	mu   sync.Mutex
	last int
	all  map[int]*folderShare
}

var remoteFolders = folderShares{all: map[int]*folderShare{}}

// share gives a VM a folder, and returns when the VM has it.
func (f *folderShares) share(t remoteTarget, dir string, write bool) (folderShare, error) {
	folder, err := davshare.Open(dir, write)
	if err != nil {
		return folderShare{}, err
	}
	ctx, stop := context.WithCancel(context.Background())
	conn, err := relay.Dial(ctx, t.Server, t.Token, relay.Path("folder", t.Namespace, t.Name, t.Context),
		"it is too old for shared folders, or you may not open this VM's console")
	if err != nil {
		stop()
		logging.Close(folder)
		return folderShare{}, err
	}
	t.Token = "" // Nobody needs to read it again.
	s := &folderShare{remoteTarget: t, Folder: dir, Write: write, Active: true, stop: stop, ended: make(chan struct{})}
	f.mu.Lock()
	defer f.mu.Unlock()
	// What ended before for this VM is no news any more.
	for id, other := range f.all {
		if other.remoteTarget == t && !other.Active {
			delete(f.all, id)
		}
	}
	f.last++
	s.ID = f.last
	f.all[s.ID] = s
	go func() {
		err := folder.Serve(ctx, conn)
		stop()
		logging.Close(folder)
		f.mu.Lock()
		s.Active = false
		if err != nil {
			s.Error = "the VM closed the connection"
		}
		f.mu.Unlock()
		close(s.ended)
	}()
	return *s, nil
}

func (f *folderShares) list() []folderShare {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := []folderShare{}
	for _, s := range f.all {
		all = append(all, *s)
	}
	slices.SortFunc(all, func(a, b folderShare) int { return cmp.Compare(a.ID, b.ID) })
	return all
}

// take ends a share. ok is false if there is none with this number.
func (f *folderShares) take(id int) (ok bool) {
	f.mu.Lock()
	s := f.all[id]
	delete(f.all, id)
	f.mu.Unlock()
	if s == nil {
		return false
	}
	s.stop()
	<-s.ended
	return true
}

func registerRemoteFolders(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/local/folders/remote", desktopOnly(handleListRemoteFolders))
	mux.HandleFunc("POST /api/local/folders/remote", desktopOnly(handleShareFolder))
	mux.HandleFunc("DELETE /api/local/folders/remote/{id}", desktopOnly(handleTakeFolder))
}

func handleListRemoteFolders(w http.ResponseWriter, _ *http.Request) {
	jsonResp(w, http.StatusOK, remoteFolders.list())
}

func handleShareFolder(w http.ResponseWriter, r *http.Request) {
	var b struct {
		remoteTarget
		Folder string `json:"folder"`
		Write  bool   `json:"write"`
	}
	if err := decodeSmall(r, &b); err != nil {
		hardwareErr(w, err)
		return
	}
	if b.Name == "" || b.Namespace == "" || b.Folder == "" || !strings.HasPrefix(b.Server, "http") {
		errResp(w, http.StatusBadRequest, errors.New("name a folder, a server and a VM on it"))
		return
	}
	done := taskBegin(requestUser(r), "share folder", b.Namespace+"/"+b.Name)
	s, err := remoteFolders.share(b.remoteTarget, b.Folder, b.Write)
	done(err)
	if err != nil {
		errResp(w, http.StatusBadGateway, err)
		return
	}
	jsonResp(w, http.StatusOK, s)
}

func handleTakeFolder(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		errResp(w, http.StatusBadRequest, errors.New("a shared folder has a number"))
		return
	}
	if !remoteFolders.take(id) {
		errResp(w, http.StatusNotFound, errors.New("this folder is not shared"))
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}
