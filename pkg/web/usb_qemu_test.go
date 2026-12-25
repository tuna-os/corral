package web

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/relay"
	"github.com/tuna-os/corral/pkg/testenv"
	"github.com/tuna-os/corral/pkg/usbredir"
)

// stick is a USB memory stick made of software: a mass storage device with
// the bulk-only transport and the few SCSI commands that a BIOS sends.
type stick struct {
	disk []byte
	work chan *usbredir.Transfer

	mu     sync.Mutex
	hold   []*usbredir.Transfer // reads that came before there was data
	out    []byte               // what the next reads from the stick get
	write  int                  // where on the disk the data that comes next goes
	expect int                  // how much of it
	status []byte               // the answer after that data
	gone   chan struct{}
}

const sector = 512

func newStick(disk []byte) *stick {
	s := &stick{disk: disk, work: make(chan *usbredir.Transfer, 256), gone: make(chan struct{})}
	go func() {
		for t := range s.work {
			s.run(t)
		}
	}()
	return s
}

func (s *stick) Descriptors() []byte { return slices.Concat(s.device(), s.config()) }
func (s *stick) device() []byte {
	return []byte{18, 1, 0, 2, 0, 0, 0, 64, 0x81, 0x07, 0x83, 0x55, 0, 1, 0, 1, 0, 1}
}
func (s *stick) config() []byte {
	return []byte{9, 2, 32, 0, 1, 1, 0, 0x80, 50, 9, 4, 0, 0, 2, 8, 6, 0x50, 0,
		7, 5, 0x81, 2, 0, 2, 0, 7, 5, 0x02, 2, 0, 2, 0}
}
func (s *stick) Speed() uint8                    { return 2 }
func (s *stick) Configuration() (uint8, error)   { return 1, nil }
func (s *stick) SetConfiguration(uint8) error    { return nil }
func (s *stick) SetInterface(uint8, uint8) error { return nil }
func (s *stick) ClearHalt(uint8) error           { return nil }
func (s *stick) Gone() <-chan struct{}           { return s.gone }
func (s *stick) Close() error                    { return nil }
func (s *stick) Submit(t *usbredir.Transfer) error {
	s.work <- t
	return nil
}

func (s *stick) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out, s.expect, s.status = nil, 0, nil
	return nil
}

func (s *stick) Cancel(t *usbredir.Transfer) {
	s.mu.Lock()
	i := slices.Index(s.hold, t)
	if i >= 0 {
		s.hold = slices.Delete(s.hold, i, i+1)
	}
	s.mu.Unlock()
	if i >= 0 {
		end(t, usbredir.StatusCancelled, 0)
	}
}

func end(t *usbredir.Transfer, status usbredir.Status, actual int) {
	t.Status, t.Actual = status, actual
	t.Done(t)
}

func (s *stick) run(t *usbredir.Transfer) {
	switch t.Endpoint {
	case 0:
		s.control(t)
	case 0x02:
		s.mu.Lock()
		if s.expect > 0 {
			n := copy(s.disk[s.write:], t.Buffer)
			s.write, s.expect = s.write+n, s.expect-n
			if s.expect <= 0 {
				s.out = append(s.out, s.status...)
			}
		} else {
			s.command(t.Buffer)
		}
		s.mu.Unlock()
		end(t, usbredir.StatusSuccess, len(t.Buffer))
	default:
		s.mu.Lock()
		s.hold = append(s.hold, t)
		s.mu.Unlock()
	}
	for {
		s.mu.Lock()
		if len(s.hold) == 0 || len(s.out) == 0 {
			s.mu.Unlock()
			return
		}
		read := s.hold[0]
		s.hold = s.hold[1:]
		// The status is a packet of its own, after the data.
		from := s.out
		if len(from) > 13 {
			from = from[:len(from)-13]
		}
		n := copy(read.Buffer, from)
		s.out = s.out[n:]
		s.mu.Unlock()
		end(read, usbredir.StatusSuccess, n)
	}
}

func (s *stick) control(t *usbredir.Transfer) {
	setup, data := t.Buffer[:8], t.Buffer[8:]
	var answer []byte
	switch {
	case setup[0] == 0x80 && setup[1] == 6 && setup[3] == 1:
		answer = s.device()
	case setup[0] == 0x80 && setup[1] == 6 && setup[3] == 2:
		answer = s.config()
	case setup[0] == 0x80 && setup[1] == 6 && setup[3] == 3 && setup[2] == 0:
		answer = []byte{4, 3, 9, 4}
	case setup[0] == 0x80 && setup[1] == 6 && setup[3] == 3:
		answer = []byte{6, 3, 'C', 0, '1', 0}
	case setup[0] == 0xa1 && setup[1] == 0xfe: // the highest unit
		answer = []byte{0}
	case setup[0]&0x80 == 0:
	default:
		end(t, usbredir.StatusStall, 0)
		return
	}
	end(t, usbredir.StatusSuccess, copy(data, answer))
}

// command does one SCSI command. The answer is data, and 13 bytes of status.
func (s *stick) command(cbw []byte) {
	if len(cbw) != 31 || string(cbw[:4]) != "USBC" {
		return
	}
	status := append([]byte("USBS"), cbw[4:8]...)
	status = append(status, 0, 0, 0, 0, 0)
	scsi := cbw[15:]
	at, size := int(binary.BigEndian.Uint32(scsi[2:]))*sector, int(binary.BigEndian.Uint16(scsi[7:]))*sector
	var data []byte
	switch scsi[0] {
	case 0x00: // test unit ready
	case 0x03: // request sense
		data = append([]byte{0x70, 0, 0, 0, 0, 0, 0, 10}, make([]byte, 10)...)
	case 0x12: // inquiry
		data = append([]byte{0, 0x80, 4, 2, 31, 0, 0, 0}, "Corral  Software stick  1.0 "...)
	case 0x25: // read capacity
		data = binary.BigEndian.AppendUint32(nil, uint32(len(s.disk)/sector-1))
		data = binary.BigEndian.AppendUint32(data, sector)
	case 0x28: // read
		data = s.disk[at : at+size]
	case 0x2a: // write
		s.write, s.expect, s.status = at, size, status
		return
	default:
		status[12] = 1
	}
	if want := int(binary.LittleEndian.Uint32(cbw[8:])); len(data) > want {
		data = data[:want]
	}
	s.out = slices.Concat(data, status)
}

const stickSays = "this came from the USB stick"

// bootSector is a program that writes itself to the second sector of its
// disk, and then says stickSays on the serial port.
func bootSector() []byte {
	code := []byte{
		0x31, 0xc0, 0x8e, 0xd8, 0x8e, 0xc0, // ax, ds, es = 0
		0xb8, 0x01, 0x03, 0xbb, 0x00, 0x7c, // write 1 sector from 7c00
		0xb9, 0x02, 0x00, 0xb6, 0x00, 0xcd, 0x13, // to sector 2 of the boot disk
		0xbe, 0x24, 0x7c, 0xba, 0xf8, 0x03, // si = the text, dx = the serial port
		0xac, 0x84, 0xc0, 0x74, 0x03, 0xee, 0xeb, 0xf8, // write it until a zero
		0xf4, 0xeb, 0xfd, // halt
	}
	b := make([]byte, sector)
	copy(b, append(code, stickSays...))
	b[510], b[511] = 0x55, 0xaa
	return b
}

// A real QEMU starts from a USB stick that is at the other end of the relay.
// Its BIOS has a real USB driver, so this is the protocol, the relay, reading
// and writing in one.
func TestUSBRelay_QEMUStartsFromTheStick(t *testing.T) {
	bin, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		testenv.Skip(t, "qemu", "not installed")
	}
	socket := filepath.Join(t.TempDir(), "usb.sock")
	cmd := exec.Command(bin, "-nodefaults", "-machine", "pc", "-m", "64", "-display", "none", "-serial", "stdio",
		"-boot", "reboot-timeout=200", // Try again until the stick is there.
		"-chardev", "socket,id=usb,server=on,wait=off,path="+socket,
		"-device", "qemu-xhci", "-device", "usb-redir,chardev=usb")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer func() { stop(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	t.Setenv("CORRAL_USB", "1")
	old := usbDial
	t.Cleanup(func() { usbDial = old })
	usbDial = func(_, _, _ string) (io.ReadWriteCloser, error) {
		for {
			conn, err := net.Dial("unix", socket)
			if err == nil || ctx.Err() != nil {
				return conn, err
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	fx := NewTestFixture()
	defer fx.Close()
	conn, err := relay.Dial(ctx, fx.Server.URL, "", usbPath, "")
	if err != nil {
		t.Fatalf("%v; QEMU says %s", err, stderr.String())
	}
	disk := make([]byte, 1<<20)
	copy(disk, bootSector())
	attached, takeBack := context.WithCancel(ctx)
	defer takeBack()
	session, err := usbredir.Start(attached, conn, newStick(disk))
	if err != nil {
		t.Fatalf("%v; QEMU says %s", err, stderr.String())
	}
	said := make([]byte, len(stickSays))
	if _, err := io.ReadFull(out, said); err != nil || string(said) != stickSays {
		t.Fatalf("the guest says %q, %v; QEMU says %s", said, err, stderr.String())
	}
	takeBack()
	if err := session.Wait(); err != nil {
		t.Error(err)
	}
	if !bytes.Equal(disk[sector:2*sector], bootSector()) {
		t.Error("the guest did not write to the stick")
	}
}
