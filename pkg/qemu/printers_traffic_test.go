package qemu

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// printTraffic says what a guest and the printers said to each other, from a
// capture of QEMU's filter-dump: the HTTP lines and headers, and the operation
// or status and the names of the attributes of each IPP message. ipp-forward
// keeps no log, so nothing else shows this.
func printTraffic(capture []byte) string {
	if len(capture) < 24 {
		return "no capture\n"
	}
	order := binary.ByteOrder(binary.LittleEndian)
	if binary.BigEndian.Uint32(capture) == 0xa1b2c3d4 {
		order = binary.BigEndian
	}
	type stream struct {
		next uint32
		data []byte
	}
	// A connection is known by the port of the guest.
	var ports []uint16
	asked, answered := map[uint16]*stream{}, map[uint16]*stream{}
	for rest := capture[24:]; len(rest) >= 16; {
		n := int(order.Uint32(rest[8:]))
		if n > len(rest)-16 {
			break
		}
		frame := rest[16 : 16+n]
		rest = rest[16+n:]
		// Ethernet with IPv4 and TCP.
		if len(frame) < 34 || binary.BigEndian.Uint16(frame[12:]) != 0x0800 || frame[23] != 6 {
			continue
		}
		ip := frame[14:]
		head, total := int(ip[0]&15)*4, int(binary.BigEndian.Uint16(ip[2:]))
		if total > len(ip) || total < head+20 {
			continue
		}
		tcp := ip[head:total]
		from, to := binary.BigEndian.Uint16(tcp), binary.BigEndian.Uint16(tcp[2:])
		streams, port := asked, from
		switch {
		case to == 631 && bytes.Equal(ip[16:20], []byte{10, 0, 2, 100}):
		case from == 631 && bytes.Equal(ip[12:16], []byte{10, 0, 2, 100}):
			streams, port = answered, to
		default:
			continue
		}
		offset := int(tcp[12]>>4) * 4
		if offset > len(tcp) {
			continue
		}
		seq, data, syn := binary.BigEndian.Uint32(tcp[4:]), tcp[offset:], tcp[13]&2 != 0
		s := streams[port]
		if s == nil {
			if !slices.Contains(ports, port) {
				ports = append(ports, port)
			}
			s = &stream{next: seq}
			streams[port] = s
		}
		if syn {
			s.next = seq + 1
			continue
		}
		// Not again what was sent again.
		if old := int32(s.next - seq); old > 0 {
			data = data[min(int(old), len(data)):]
		}
		if len(data) > 0 {
			s.data = append(s.data, data...)
			s.next = seq + uint32(len(tcp)-offset)
		}
	}

	var out strings.Builder
	message := func(first string, header http.Header, body io.Reader) {
		fmt.Fprintln(&out, first)
		var fields []string
		for name, values := range header {
			fields = append(fields, name+": "+strings.Join(values, ", "))
		}
		slices.Sort(fields)
		fmt.Fprintf(&out, "  %s\n", strings.Join(fields, "; "))
		b, err := io.ReadAll(body)
		if len(b) > 0 {
			fmt.Fprintf(&out, "  %s\n", ippSummary(b))
		}
		if err != nil {
			fmt.Fprintf(&out, "  the body breaks off: %v\n", err)
		}
	}
	for _, port := range ports {
		fmt.Fprintf(&out, "== connection from port %d\n", port)
		if s := asked[port]; s != nil {
			for in := bufio.NewReader(bytes.NewReader(s.data)); ; {
				r, err := http.ReadRequest(in)
				if err != nil {
					if err != io.EOF {
						fmt.Fprintf(&out, "not a request: %v\n", err)
					}
					break
				}
				// ReadRequest takes Host out of the headers.
				r.Header.Set("Host", r.Host)
				if len(r.TransferEncoding) > 0 {
					r.Header.Set("Transfer-Encoding", strings.Join(r.TransferEncoding, ", "))
				}
				message("> "+r.Method+" "+r.RequestURI+" "+r.Proto, r.Header, r.Body)
			}
		}
		if s := answered[port]; s != nil {
			for in := bufio.NewReader(bytes.NewReader(s.data)); ; {
				r, err := http.ReadResponse(in, nil)
				if err != nil {
					if err != io.ErrUnexpectedEOF {
						fmt.Fprintf(&out, "not an answer: %v\n", err)
					}
					break
				}
				message("< "+r.Proto+" "+r.Status, r.Header, r.Body)
			}
		}
	}
	if len(ports) == 0 {
		return "the guest opened no connection to the printers\n"
	}
	return out.String()
}

// ippSummary is one line about an IPP message: its version, its operation or
// status, and the names of its attributes, with the values that a client asks for.
func ippSummary(b []byte) string {
	if len(b) < 8 {
		return fmt.Sprintf("%d bytes, not IPP", len(b))
	}
	var names []string
	name := ""
	field := func(at int) ([]byte, int) {
		if at+2 > len(b) {
			return nil, len(b)
		}
		end := at + 2 + int(binary.BigEndian.Uint16(b[at:]))
		if end > len(b) {
			return nil, len(b)
		}
		return b[at+2 : end], end
	}
	for i := 8; i < len(b) && b[i] != 3; {
		tag := b[i]
		i++
		if tag <= 0x0f {
			names = append(names, fmt.Sprintf("[group %d]", tag))
			continue
		}
		var n, v []byte
		n, i = field(i)
		v, i = field(i)
		if len(n) > 0 {
			name = string(n)
			names = append(names, name)
		}
		if name == "requested-attributes" {
			names = append(names, "="+string(v))
		}
	}
	return fmt.Sprintf("IPP %d.%d code 0x%04x: %s", b[0], b[1], binary.BigEndian.Uint16(b[2:]), strings.Join(names, " "))
}

// captured is a capture with one TCP segment for each call of segment.
type captured struct{ bytes.Buffer }

func (c *captured) segment(fromGuest bool, port uint16, seq uint32, flags byte, data string) {
	if c.Len() == 0 {
		c.Write(binary.LittleEndian.AppendUint32(nil, 0xa1b2c3d4))
		c.Write(make([]byte, 20))
	}
	guest, printer := []byte{10, 0, 2, 15}, []byte{10, 0, 2, 100}
	src, dst, from, to := guest, printer, port, uint16(631)
	if !fromGuest {
		src, dst, from, to = printer, guest, 631, port
	}
	frame := append(make([]byte, 12), 0x08, 0x00, 0x45, 0)
	frame = binary.BigEndian.AppendUint16(frame, uint16(40+len(data)))
	frame = append(frame, 0, 0, 0, 0, 64, 6, 0, 0)
	frame = append(append(frame, src...), dst...)
	frame = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(frame, from), to)
	frame = binary.BigEndian.AppendUint32(frame, seq)
	frame = append(frame, 0, 0, 0, 0, 0x50, flags, 0, 0, 0, 0, 0, 0)
	frame = append(frame, data...)
	// Ethernet pads a short frame.
	frame = append(frame, make([]byte, max(0, 60-len(frame)))...)
	record := make([]byte, 16)
	binary.LittleEndian.PutUint32(record[8:], uint32(len(frame)))
	c.Write(record)
	c.Write(frame)
}

func TestPrintTraffic(t *testing.T) {
	if got := printTraffic(nil); got != "no capture\n" {
		t.Errorf("of nothing: %q", got)
	}
	ipp := "\x02\x00\x00\x0b\x00\x00\x00\x01\x01\x44\x00\x14requested-attributes\x00\x03all\x44\x00\x00\x00\x0cprinter-uuid\x03"
	request := fmt.Sprintf("POST /printers/hall HTTP/1.1\r\nHost: 10.0.2.100:631\r\nContent-Type: application/ipp\r\nContent-Length: %d\r\n\r\n%s", len(ipp), ipp)
	answer := "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n"
	var c captured
	c.segment(true, 49000, 100, 2, "")
	c.segment(false, 49000, 900, 0x12, "")
	c.segment(true, 49000, 101, 0x18, request[:30])
	c.segment(true, 49000, 101, 0x18, request[:30]) // sent again
	c.segment(true, 49000, 131, 0x18, request[30:])
	c.segment(false, 49000, 901, 0x18, answer)
	c.segment(true, 49001, 5, 2, "") // a test of the port only
	got := printTraffic(c.Bytes())
	for _, want := range []string{
		"> POST /printers/hall HTTP/1.1\n",
		"Content-Type: application/ipp; Host: 10.0.2.100:631\n",
		"IPP 2.0 code 0x000b: [group 1] requested-attributes =all =printer-uuid\n",
		"< HTTP/1.1 400 Bad Request\n",
		"== connection from port 49001\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in:\n%s", want, got)
		}
	}
	if strings.Count(got, "> POST") != 1 || strings.Contains(got, "not a") {
		t.Errorf("got:\n%s", got)
	}
}
