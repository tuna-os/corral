package web

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/davshare"
	"github.com/tuna-os/corral/pkg/ippshare"
	"github.com/tuna-os/corral/pkg/relay"
)

// The guest asks for the printer's attributes, through this server.
func TestPrinterRelay(t *testing.T) {
	old := printerDial
	t.Cleanup(func() { printerDial = old })
	guests := make(chan net.Conn, 1)
	printerDial = func(_ context.Context, kubeContext, ns, name string) (io.ReadWriteCloser, error) {
		if got := kubeContext + " " + ns + "/" + name; got != "prod vms/desk" {
			t.Errorf("the server connects to %q", got)
		}
		ours, theirs := net.Pipe()
		guests <- theirs
		return ours, nil
	}
	fx := NewTestFixture()
	defer fx.Close()
	const answer = "\x02\x00\x00\x00\x00\x00\x00\x01\x01\x47\x00\x12attributes-charset\x00\x05utf-8\x03"
	real := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, answer)
	}))
	defer real.Close()
	printer, err := ippshare.Open(strings.Replace(real.URL, "http", "ipp", 1) + "/printers/hall")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := relay.Dial(context.Background(), fx.Server.URL, "", "/api/printer/vms/desk?context=prod", "no")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	end := make(chan error, 1)
	go func() { end <- davshare.ServeHandler(ctx, conn, printer) }()

	guest := <-guests
	_ = guest.SetDeadline(time.Now().Add(10 * time.Second))
	body := "\x02\x00\x00\x0b\x00\x00\x00\x01\x01\x47\x00\x12attributes-charset\x00\x05utf-8\x48\x00\x1battributes-natural-language\x00\x02en\x03"
	ask := "POST /ipp/print HTTP/1.1\r\nHost: localhost:9843\r\nContent-Type: application/ipp\r\nTransfer-Encoding: chunked\r\n\r\n48\r\n" + body + "\r\n0\r\n\r\n"
	if len(body) != 0x48 {
		t.Fatalf("the request has %#x bytes", len(body))
	}
	head := binary.LittleEndian.AppendUint64(nil, 1)
	head = binary.LittleEndian.AppendUint16(head, uint16(len(ask)))
	if _, err := guest.Write(append(head, ask...)); err != nil {
		t.Fatal(err)
	}
	from := bufio.NewReader(guest)
	if _, err := from.Discard(10); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(from, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != 200 || string(got) != answer {
		t.Errorf("the guest gets %s %q, %v", resp.Status, got, err)
	}
	stop()
	if err := <-end; err != nil {
		t.Error(err)
	}
}
