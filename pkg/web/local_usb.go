package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/relay"
	"github.com/tuna-os/corral/pkg/usbredir"
)

// USB devices of this computer for VMs on another Corral server. The desktop
// app asks its own server for this, because that is where the device is. See
// usb.go for the other end.

type remoteTarget struct {
	// Server is the address of the other Corral server.
	Server    string `json:"server"`
	Token     string `json:"token,omitempty"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Context   string `json:"context,omitempty"`
}

func (t remoteTarget) path() string {
	return relay.Path("usb", t.Namespace, t.Name, t.Context)
}

// usbShare is a device that a VM elsewhere has, or had until Error.
type usbShare struct {
	ID int `json:"id"`
	remoteTarget
	Device qemu.USBID `json:"device"`
	// Active is false once it ended. Error says why, if nobody asked for it.
	Active bool   `json:"active"`
	Error  string `json:"error,omitempty"`

	stop  context.CancelFunc
	ended chan struct{}
}

type usbShares struct {
	mu   sync.Mutex
	last int
	all  map[int]*usbShare
}

var remoteUSB = usbShares{all: map[int]*usbShare{}}

const usbRefused = "USB devices are off there, or you may not open this VM's console"

// openUSBDevice and dialUSBServer are seams for tests.
var openUSBDevice = func(id qemu.USBID) (usbredir.Device, func(), error) {
	file, release, err := qemu.OpenUSB(id)
	if err != nil {
		return nil, nil, err
	}
	dev, err := usbredir.Open(file)
	if err != nil {
		logging.Close(file)
		release()
		return nil, nil, err
	}
	return dev, release, nil
}

var dialUSBServer = func(ctx context.Context, t remoteTarget) (io.ReadWriteCloser, error) {
	return relay.Dial(ctx, t.Server, t.Token, t.path(), usbRefused)
}

// share gives a device to a VM, and returns when the VM has it.
func (u *usbShares) share(t remoteTarget, id qemu.USBID) (usbShare, error) {
	ctx, stop := context.WithCancel(context.Background())
	s := &usbShare{remoteTarget: t, Device: id, Active: true, stop: stop, ended: make(chan struct{})}
	s.Token = "" // Nobody needs to read it again.
	u.mu.Lock()
	for _, other := range u.all {
		if other.Device.String() != id.String() {
			continue
		}
		if other.Active {
			u.mu.Unlock()
			stop()
			return usbShare{}, fmt.Errorf("the VM %q has this device", other.Name)
		}
		delete(u.all, other.ID)
	}
	u.last++
	s.ID = u.last
	u.all[s.ID] = s
	u.mu.Unlock()

	session, release, err := startUSB(ctx, t, id)
	if err != nil {
		stop()
		close(s.ended)
		u.forget(s.ID)
		return usbShare{}, err
	}
	go func() {
		err := session.Wait()
		stop()
		release()
		u.mu.Lock()
		s.Active = false
		if err != nil {
			s.Error = err.Error()
		}
		u.mu.Unlock()
		close(s.ended)
	}()
	u.mu.Lock()
	defer u.mu.Unlock()
	return *s, nil
}

func startUSB(ctx context.Context, t remoteTarget, id qemu.USBID) (*usbredir.Session, func(), error) {
	// The server first: a person should not answer the desktop's question
	// about the device for nothing.
	conn, err := dialUSBServer(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	dev, release, err := openUSBDevice(id)
	if err != nil {
		return nil, nil, errors.Join(err, conn.Close())
	}
	session, err := usbredir.Start(ctx, conn, dev)
	if err != nil {
		release()
		return nil, nil, err
	}
	return session, release, nil
}

func (u *usbShares) forget(id int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.all, id)
}

func (u *usbShares) list() []usbShare {
	u.mu.Lock()
	defer u.mu.Unlock()
	all := []usbShare{}
	for _, s := range u.all {
		all = append(all, *s)
	}
	slices.SortFunc(all, func(a, b usbShare) int { return cmp.Compare(a.ID, b.ID) })
	return all
}

// take gives a device back to this computer.
func (u *usbShares) take(id int) error {
	u.mu.Lock()
	s := u.all[id]
	u.mu.Unlock()
	if s == nil {
		return os.ErrNotExist
	}
	s.stop()
	<-s.ended
	u.forget(id)
	return nil
}

// end gives all devices back. Without it, they would have no driver on this
// computer until somebody plugs them in again.
func (u *usbShares) end() {
	for _, s := range u.list() {
		if err := u.take(s.ID); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("giving a USB device back", "error", err)
		}
	}
}

func registerRemoteUSB(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/local/usb/remote", desktopOnly(handleListRemoteUSB))
	mux.HandleFunc("POST /api/local/usb/remote", desktopOnly(handleShareUSB))
	mux.HandleFunc("DELETE /api/local/usb/remote/{id}", desktopOnly(handleTakeUSB))
}

func handleListRemoteUSB(w http.ResponseWriter, _ *http.Request) {
	jsonResp(w, http.StatusOK, remoteUSB.list())
}

func handleShareUSB(w http.ResponseWriter, r *http.Request) {
	var b struct {
		remoteTarget
		Device qemu.USBID `json:"device"`
	}
	if err := decodeSmall(r, &b); err != nil {
		hardwareErr(w, err)
		return
	}
	if b.Name == "" || b.Namespace == "" || !strings.HasPrefix(b.Server, "http") {
		errResp(w, http.StatusBadRequest, errors.New("name a server and a VM on it"))
		return
	}
	done := taskBegin(requestUser(r), "share USB", b.Namespace+"/"+b.Name)
	s, err := remoteUSB.share(b.remoteTarget, b.Device)
	done(err)
	if err != nil {
		errResp(w, http.StatusBadGateway, err)
		return
	}
	jsonResp(w, http.StatusOK, s)
}

func handleTakeUSB(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		errResp(w, http.StatusBadRequest, errors.New("a shared USB device has a number"))
		return
	}
	if err := remoteUSB.take(id); err != nil {
		errResp(w, http.StatusNotFound, errors.New("nobody has this USB device"))
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}
