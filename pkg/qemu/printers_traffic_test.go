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
// or status and the names of the attributes of each IPP message, with the values
// that identify the printer. A message that comes again, as most answers do, is
// there once with the number of times. ipp-forward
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

	// Each message once: its first line, then the rest of it.
	type said struct {
		first, rest string
		times       int
	}
	var all []*said
	seen := map[string]*said{}
	var fresh []*said // of this connection
	messages := 0
	add := func(first, rest string) {
		messages++
		if m := seen[first+rest]; m != nil {
			m.times++
			return
		}
		m := &said{first, rest, 1}
		seen[first+rest] = m
		fresh = append(fresh, m)
	}
	message := func(first string, header http.Header, body io.Reader) {
		var rest strings.Builder
		var fields []string
		for name, values := range header {
			// The time differs in messages that are otherwise the same.
			if name != "Date" {
				fields = append(fields, name+": "+strings.Join(values, ", "))
			}
		}
		slices.Sort(fields)
		fmt.Fprintf(&rest, "  %s\n", strings.Join(fields, "; "))
		b, err := io.ReadAll(body)
		if len(b) > 0 {
			rest.WriteString("  " + ippSummary(b))
		}
		if err != nil {
			fmt.Fprintf(&rest, "  the body breaks off: %v\n", err)
		}
		add(first, rest.String())
	}
	for _, port := range ports {
		fresh, messages = nil, 0
		if s := asked[port]; s != nil {
			for in := bufio.NewReader(bytes.NewReader(s.data)); ; {
				r, err := http.ReadRequest(in)
				if err != nil {
					if err != io.EOF {
						add(fmt.Sprintf("not a request: %v", err), "")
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
						add(fmt.Sprintf("not an answer: %v", err), "")
					}
					break
				}
				message("< "+r.Proto+" "+r.Status, r.Header, r.Body)
			}
		}
		// A connection with nothing new is not named. One with nothing at all,
		// such as a test of the port, is.
		if len(fresh) > 0 || messages == 0 {
			all = append(all, &said{first: fmt.Sprintf("== connection from port %d", port), times: 1})
			all = append(all, fresh...)
		}
	}
	if len(ports) == 0 {
		return "the guest opened no connection to the printers\n"
	}
	var out strings.Builder
	for _, m := range all {
		out.WriteString(m.first)
		if m.times > 1 {
			fmt.Fprintf(&out, " (%d times)", m.times)
		}
		out.WriteString("\n" + m.rest)
	}
	return out.String()
}

// identifying are the attributes that identify a printer or select its driver.
// Their values are of the queue of the test, so they hold nothing private.
var identifying = []string{
	"printer-uri", "printer-uri-supported", "printer-name", "printer-info", "printer-uuid", "printer-device-id",
	"printer-make-and-model", "document-format-supported", "ipp-versions-supported", "mopria-certified",
}

// ippSummary describes an IPP message. The first line has its version, its
// operation or status, and the names of its attributes, with the values that a
// client asks for. A line follows for each attribute of identifying.
func ippSummary(b []byte) string {
	if len(b) < 8 {
		return fmt.Sprintf("%d bytes, not IPP", len(b))
	}
	var names, values []string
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
			if slices.Contains(identifying, name) {
				values = append(values, fmt.Sprintf("  = %s: %q", name, v))
			}
		} else if slices.Contains(identifying, name) && len(values) > 0 {
			values[len(values)-1] += fmt.Sprintf(", %q", v)
		}
		if name == "requested-attributes" {
			names = append(names, "="+string(v))
		}
	}
	first := fmt.Sprintf("IPP %d.%d code 0x%04x: %s", b[0], b[1], binary.BigEndian.Uint16(b[2:]), strings.Join(names, " "))
	return strings.Join(append([]string{first}, values...), "\n") + "\n"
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

// The values that identify a printer or select its driver are shown, and a
// message that comes again is counted and not shown again.
func TestPrintTrafficValues(t *testing.T) {
	attribute := func(tag byte, name, value string) string {
		b := binary.BigEndian.AppendUint16([]byte{tag}, uint16(len(name)))
		b = binary.BigEndian.AppendUint16(append(b, name...), uint16(len(value)))
		return string(append(b, value...))
	}
	ipp := "\x02\x00\x00\x00\x00\x00\x00\x01\x04"
	for _, name := range []string{
		"printer-uri-supported", "printer-name", "printer-info", "printer-uuid", "printer-device-id",
		"printer-make-and-model", "ipp-versions-supported", "mopria-certified",
	} {
		ipp += attribute(0x41, name, "of "+name)
	}
	ipp += attribute(0x49, "document-format-supported", "application/pdf") +
		attribute(0x49, "", "image/urf") + attribute(0x41, "printer-location", "a room") + "\x03"
	answer := func(second int) string {
		return fmt.Sprintf("HTTP/1.1 200 OK\r\nDate: Sat, 26 Dec 2026 10:00:%02d GMT\r\nContent-Length: %d\r\n\r\n%s", second, len(ipp), ipp)
	}
	var c captured
	c.segment(false, 49000, 1, 0x18, answer(1)+answer(2))
	c.segment(false, 49001, 1, 0x18, answer(3))
	got := printTraffic(c.Bytes())
	for _, want := range []string{
		"< HTTP/1.1 200 OK (3 times)\n",
		`  = printer-uri-supported: "of printer-uri-supported"` + "\n",
		`  = printer-name: "of printer-name"` + "\n",
		`  = printer-info: "of printer-info"` + "\n",
		`  = printer-uuid: "of printer-uuid"` + "\n",
		`  = printer-device-id: "of printer-device-id"` + "\n",
		`  = printer-make-and-model: "of printer-make-and-model"` + "\n",
		`  = ipp-versions-supported: "of ipp-versions-supported"` + "\n",
		`  = mopria-certified: "of mopria-certified"` + "\n",
		`  = document-format-supported: "application/pdf", "image/urf"` + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in:\n%s", want, got)
		}
	}
	// The second connection has nothing new, so it is not named.
	if strings.Count(got, "< HTTP") != 1 || strings.Contains(got, "49001") || strings.Contains(got, "a room") {
		t.Errorf("got:\n%s", got)
	}
}
