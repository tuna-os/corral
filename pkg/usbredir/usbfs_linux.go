package usbredir

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The device files of Linux, /dev/bus/usb: include/uapi/linux/usbdevice_fs.h.

// urb is struct usbdevfs_urb. The parts of an isochronous transfer follow it.
type urb struct {
	kind         uint8
	endpoint     uint8
	status       int32
	flags        uint32
	buffer       uintptr
	bufferLength int32
	actualLength int32
	startFrame   int32
	packets      int32
	errorCount   int32
	signal       uint32
	context      uintptr
}

type isoPacket struct{ length, actual, status uint32 }

type controlRequest struct {
	requestType, request uint8
	value, index, length uint16
	timeout              uint32 // milliseconds
	data                 uintptr
}

type disconnectClaim struct {
	number, flags uint32
	driver        [256]byte
}

type interfaceIoctl struct {
	number, code int32
	data         uintptr
}

type interfaceSetting struct{ number, alt uint32 }

const (
	dirNone  = 0
	dirWrite = 1
	dirRead  = 2

	urbKindIso       = 0
	urbKindInterrupt = 1
	urbKindControl   = 2
	urbKindBulk      = 3
	urbIsoASAP       = 2

	exceptDriver = 2 // of disconnectClaim: not if this driver has it
	usbfsDriver  = "usbfs"
)

func request(direction, number, size uintptr) uintptr {
	return direction<<30 | size<<16 | 'U'<<8 | number
}

var (
	ioControl          = request(dirRead|dirWrite, 0, unsafe.Sizeof(controlRequest{}))
	ioSetInterface     = request(dirRead, 4, unsafe.Sizeof(interfaceSetting{}))
	ioSetConfiguration = request(dirRead, 5, 4)
	ioSubmit           = request(dirRead, 10, unsafe.Sizeof(urb{}))
	ioDiscard          = request(dirNone, 11, 0)
	ioReapNoWait       = request(dirWrite, 13, unsafe.Sizeof(uintptr(0)))
	ioRelease          = request(dirRead, 16, 4)
	ioInterface        = request(dirRead|dirWrite, 18, unsafe.Sizeof(interfaceIoctl{}))
	ioReset            = request(dirNone, 20, 0)
	ioClearHalt        = request(dirRead, 21, 4)
	ioConnect          = request(dirNone, 23, 0)
	ioDisconnectClaim  = request(dirRead, 27, unsafe.Sizeof(disconnectClaim{}))
	ioSpeed            = request(dirNone, 31, 0)
)

func ioctl(fd int, code uintptr, arg unsafe.Pointer) (int, error) {
	for {
		n, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), code, uintptr(arg))
		if errno == 0 {
			return int(n), nil
		}
		if errno != unix.EINTR {
			return 0, errno
		}
	}
}

type pending struct {
	t    *Transfer
	raw  []uint64 // the urb
	pins runtime.Pinner
}

func (p *pending) urb() *urb { return (*urb)(unsafe.Pointer(&p.raw[0])) }

func (p *pending) iso() []isoPacket {
	if len(p.t.Packets) == 0 {
		return nil
	}
	first := unsafe.Add(unsafe.Pointer(&p.raw[0]), unsafe.Sizeof(urb{}))
	return unsafe.Slice((*isoPacket)(first), len(p.t.Packets))
}

type usbfs struct {
	file        *os.File
	fd          int
	wake        [2]int // a pipe that ends the reaper
	descriptors []byte
	desc        description
	claimed     []uint8

	mu     sync.Mutex
	urbs   map[uintptr]*pending
	byWork map[*Transfer]*pending

	gone     chan struct{}
	finished chan struct{}
}

// Open takes over the device that file has open for reading and writing. It
// takes the device from the drivers of this computer. Close gives it back,
// and closes file. If Open fails, file stays open.
func Open(file *os.File) (Device, error) {
	fd := int(file.Fd())
	d := &usbfs{file: file, fd: fd, urbs: map[uintptr]*pending{}, byWork: map[*Transfer]*pending{},
		gone: make(chan struct{}), finished: make(chan struct{})}
	buf := make([]byte, 64<<10)
	n, err := unix.Pread(fd, buf, 0)
	if err != nil {
		return nil, fmt.Errorf("reading the USB device: %w", err)
	}
	d.descriptors = buf[:n]
	if d.desc, err = parseDescriptors(d.descriptors); err != nil {
		return nil, err
	}
	config, err := d.Configuration()
	if err != nil {
		return nil, fmt.Errorf("asking the USB device for its configuration: %w", err)
	}
	if d.desc.class == classHub {
		return nil, errors.New("a USB hub cannot go to a VM")
	}
	if err := unix.Pipe2(d.wake[:], unix.O_CLOEXEC); err != nil {
		return nil, err
	}
	if err := d.claim(config); err != nil {
		numbers := d.claimed
		d.release()
		d.giveBack(numbers)
		return nil, errors.Join(err, unix.Close(d.wake[0]), unix.Close(d.wake[1]))
	}
	go d.reap()
	return d, nil
}

func (d *usbfs) Descriptors() []byte   { return d.descriptors }
func (d *usbfs) Gone() <-chan struct{} { return d.gone }

func (d *usbfs) Speed() uint8 {
	const unknown = 255
	n, err := ioctl(d.fd, ioSpeed, nil)
	if err != nil {
		return unknown
	}
	switch n { // enum usb_device_speed → the protocol's
	case 1, 2, 3:
		return uint8(n - 1)
	case 5, 6:
		return 3
	}
	return unknown
}

func (d *usbfs) Configuration() (uint8, error) {
	var config [1]byte
	var pins runtime.Pinner
	defer pins.Unpin()
	pins.Pin(&config)
	r := controlRequest{requestType: 0x80, request: 8, length: 1, timeout: 1000, data: uintptr(unsafe.Pointer(&config[0]))}
	_, err := ioctl(d.fd, ioControl, unsafe.Pointer(&r))
	return config[0], err
}

func (d *usbfs) SetConfiguration(config uint8) error {
	d.release()
	want := uint32(config)
	_, err := ioctl(d.fd, ioSetConfiguration, unsafe.Pointer(&want))
	if err != nil {
		if config, err2 := d.Configuration(); err2 == nil {
			return errors.Join(err, d.claim(config))
		}
		return err
	}
	return d.claim(config)
}

func (d *usbfs) SetInterface(number, alt uint8) error {
	want := interfaceSetting{uint32(number), uint32(alt)}
	_, err := ioctl(d.fd, ioSetInterface, unsafe.Pointer(&want))
	return err
}

func (d *usbfs) ClearHalt(endpoint uint8) error {
	want := uint32(endpoint)
	_, err := ioctl(d.fd, ioClearHalt, unsafe.Pointer(&want))
	return err
}

// Reset resets the device. The kernel gives the interfaces to its own drivers
// if nobody has them then, so they are taken again.
func (d *usbfs) Reset() error {
	config, err := d.Configuration()
	if err != nil {
		return err
	}
	d.release()
	_, err = ioctl(d.fd, ioReset, nil)
	return errors.Join(err, d.claim(config))
}

// claim takes the interfaces from the kernel's drivers, but not from another
// program that uses the device this way.
func (d *usbfs) claim(config uint8) error {
	for _, number := range d.desc.interfaces(config) {
		c := disconnectClaim{number: uint32(number), flags: exceptDriver}
		copy(c.driver[:], usbfsDriver)
		_, err := ioctl(d.fd, ioDisconnectClaim, unsafe.Pointer(&c))
		if errors.Is(err, unix.EBUSY) {
			return errors.New("another program uses the USB device")
		}
		if err != nil {
			return fmt.Errorf("taking interface %d of the USB device: %w", number, err)
		}
		d.claimed = append(d.claimed, number)
	}
	return nil
}

func (d *usbfs) release() {
	for _, number := range d.claimed {
		n := uint32(number)
		if _, err := ioctl(d.fd, ioRelease, unsafe.Pointer(&n)); err != nil {
			slog.Debug("releasing a USB interface", "interface", number, "error", err)
		}
	}
	d.claimed = nil
}

// giveBack lets the drivers of this computer have the interfaces again.
func (d *usbfs) giveBack(numbers []uint8) {
	for _, number := range numbers {
		c := interfaceIoctl{number: int32(number), code: int32(ioConnect)}
		if _, err := ioctl(d.fd, ioInterface, unsafe.Pointer(&c)); err != nil {
			slog.Debug("giving a USB interface back", "interface", number, "error", err)
		}
	}
}

func (d *usbfs) Submit(t *Transfer) error {
	const wordSize = 8
	size := unsafe.Sizeof(urb{}) + uintptr(len(t.Packets))*unsafe.Sizeof(isoPacket{})
	p := &pending{t: t, raw: make([]uint64, (size+wordSize-1)/wordSize)}
	u := p.urb()
	u.endpoint, u.bufferLength = t.Endpoint, int32(len(t.Buffer))
	switch t.Kind {
	case typeControl:
		u.kind = urbKindControl
	case typeBulk:
		u.kind = urbKindBulk
	case typeInterrupt:
		u.kind = urbKindInterrupt
	case typeIso:
		u.kind, u.flags, u.packets = urbKindIso, urbIsoASAP, int32(len(t.Packets))
		iso := p.iso()
		for i := range iso {
			iso[i].length = uint32(t.Packets[i].Length)
		}
	}
	p.pins.Pin(&p.raw[0])
	if len(t.Buffer) > 0 {
		p.pins.Pin(&t.Buffer[0])
		u.buffer = uintptr(unsafe.Pointer(&t.Buffer[0]))
	}
	key := uintptr(unsafe.Pointer(u))
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := ioctl(d.fd, ioSubmit, unsafe.Pointer(u)); err != nil {
		p.pins.Unpin()
		return err
	}
	d.urbs[key], d.byWork[t] = p, p
	return nil
}

func (d *usbfs) Cancel(t *Transfer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p := d.byWork[t]; p != nil {
		// It fails if the transfer has just ended, which is as good.
		if _, err := ioctl(d.fd, ioDiscard, unsafe.Pointer(p.urb())); err != nil {
			slog.Debug("cancelling a USB transfer", "error", err)
		}
	}
}

// reap waits for transfers that ended, until Close or until the device goes.
func (d *usbfs) reap() {
	defer close(d.finished)
	for {
		fds := []unix.PollFd{{Fd: int32(d.fd), Events: unix.POLLOUT}, {Fd: int32(d.wake[0]), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, -1); err != nil && !errors.Is(err, unix.EINTR) {
			slog.Warn("waiting for the USB device", "error", err)
			close(d.gone)
			return
		}
		if fds[1].Revents != 0 {
			return
		}
		for d.reapOne() {
		}
		if fds[0].Revents&(unix.POLLHUP|unix.POLLERR) != 0 {
			close(d.gone)
			return
		}
	}
}

func (d *usbfs) reapOne() bool {
	var key uintptr
	if _, err := ioctl(d.fd, ioReapNoWait, unsafe.Pointer(&key)); err != nil {
		return false
	}
	d.mu.Lock()
	p := d.urbs[key]
	delete(d.urbs, key)
	if p != nil {
		delete(d.byWork, p.t)
	}
	d.mu.Unlock()
	if p == nil {
		return true
	}
	p.pins.Unpin()
	u, t := p.urb(), p.t
	t.Status, t.Actual = statusOf(u.status), int(u.actualLength)
	for i, iso := range p.iso() {
		t.Packets[i].Status, t.Packets[i].Actual = statusOf(int32(iso.status)), int(iso.actual)
	}
	t.Done(t)
	return true
}

func statusOf(code int32) Status {
	switch unix.Errno(-code) {
	case 0:
		return StatusSuccess
	case unix.ENOENT, unix.ECONNRESET:
		return StatusCancelled
	case unix.EPIPE:
		return StatusStall
	case unix.ETIMEDOUT:
		return StatusTimeout
	case unix.EOVERFLOW:
		return StatusBabble
	}
	return StatusIOError
}

func (d *usbfs) Close() error {
	if _, err := unix.Write(d.wake[1], []byte{0}); err != nil {
		return err
	}
	<-d.finished
	select {
	case <-d.gone: // There is nothing to give back.
	default:
		// The guest left the device in a state that this computer's drivers
		// do not expect.
		numbers := d.claimed
		d.release()
		if _, err := ioctl(d.fd, ioReset, nil); err != nil {
			slog.Debug("resetting the USB device", "error", err)
		}
		d.giveBack(numbers)
	}
	return errors.Join(unix.Close(d.wake[0]), unix.Close(d.wake[1]), d.file.Close())
}
