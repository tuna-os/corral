package ippshare

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const atGuest = "10.0.2.100:631"

// askQueue sends one request over a connection of its own, as QEMU gives each
// connection of the guest to a process of its own.
func askQueue(t *testing.T, server, jobs, host, path string, m *message, document string) (int, *message) {
	return askQueueAt(t, server, jobs, atGuest, host, path, m, document)
}

func askQueueAt(t *testing.T, server, jobs, address, host, path string, m *message, document string) (int, *message) {
	t.Helper()
	guest, host2 := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- ServeStream(host2, host2, Queues(server, "", address, jobs)) }()
	body := append(m.bytes(), document...)
	r, err := http.NewRequest("POST", "http://"+host+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/ipp")
	go func() { _ = r.Write(guest) }()
	resp, err := http.ReadResponse(bufio.NewReader(guest), r)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	_ = guest.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	got, err := readMessage(bufio.NewReader(bytes.NewReader(raw)), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, got
}

func TestQueues(t *testing.T) {
	q := &queue{answer: func(m *message) *message {
		switch m.code {
		case opGetPrinterAttribs:
			return ok(group{groupPrinter, []attribute{text(tagURI, "printer-uri-supported", "ipp://office/printers/hall")}})
		case opGetJobs:
			return ok(job(7), job(8))
		}
		return ok(job(8))
	}}
	var paths []string
	cups := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		q.ServeHTTP(w, r)
	}))
	defer cups.Close()
	server, jobs := strings.Replace(cups.URL, "http:", "ipp:", 1), t.TempDir()
	ask := func(path string, m *message, document string) *message {
		t.Helper()
		code, got := askQueue(t, server, jobs, atGuest, path, m, document)
		if got == nil {
			t.Fatalf("HTTP %d", code)
		}
		return got
	}

	// A query and a print job pass, with the addresses of each side.
	about := ask("/printers/hall", operation(opGetPrinterAttribs), "")
	if !strings.Contains(string(about.bytes()), "ipp://10.0.2.100:631/printers/hall") || strings.Contains(string(about.bytes()), "office") {
		t.Errorf("the guest gets %q", about.bytes())
	}
	printed := ask("/printers/hall", operation(opPrintJob), "%PDF")
	if printed.code != 0 || q.paper != "%PDF" || !strings.Contains(string(printed.bytes()), "ipp://10.0.2.100:631/printers/hall/8") {
		t.Errorf("status %#x, document %q, answer %q", printed.code, q.paper, printed.bytes())
	}
	sent := q.asked[1].groups[0].find("printer-uri")
	if sent == nil || string(sent.values[0].data) != server+"/printers/hall" || paths[1] != "/printers/hall" {
		t.Errorf("CUPS was sent %+v at %q", sent, paths)
	}

	// The next connection knows the job of the guest, and no other one.
	if got := ask("/printers/hall", operation(opGetJobs), ""); len(got.groups) != 1 {
		t.Errorf("jobs %+v", got.groups)
	}
	if got := ask("/printers/hall/8", operation(opCancelJob, integer("job-id", 8)), ""); got.code != 0 {
		t.Errorf("own job: status %#x", got.code)
	}
	if got := ask("/printers/hall", operation(opCancelJob, integer("job-id", 7)), ""); got.code != statusNotFound {
		t.Errorf("job of somebody else: status %#x", got.code)
	}
	// A job of one queue is not a job of another one.
	if got := ask("/printers/boss", operation(opCancelJob, integer("job-id", 8)), ""); got.code != statusNotFound {
		t.Errorf("job of another queue: status %#x", got.code)
	}

	// Administration of CUPS: get printers, add or change one, delete one.
	before := len(q.asked)
	for _, op := range []uint16{0x4002, 0x4003, 0x4004, 0x0010} {
		if got := ask("/printers/hall", operation(op), ""); got.code != statusUnsupported {
			t.Errorf("operation %#x: status %#x", op, got.code)
		}
	}
	for _, c := range []struct{ host, path string }{
		{atGuest, "/admin/"}, {atGuest, "/printers/"}, {atGuest, "/printers/.."}, {atGuest, "/printers/hall%3Fx"},
		{atGuest, "/classes/all"}, {"evil.example:631", "/printers/hall"},
	} {
		if code, _ := askQueue(t, server, jobs, c.host, c.path, operation(opGetPrinterAttribs), ""); code == http.StatusOK {
			t.Errorf("%s%s was answered", c.host, c.path)
		}
	}
	if len(q.asked) != before {
		t.Errorf("%d refused requests reached CUPS", len(q.asked)-before)
	}
}

func TestQueuesDefault(t *testing.T) {
	q := &queue{answer: func(m *message) *message {
		if m.code == opPrintJob {
			return ok(job(8))
		}
		return ok(group{groupPrinter, []attribute{text(tagURI, "printer-uri-supported", "ipp://localhost/printers/office")}})
	}}
	defaultName := "office"
	var defaults int
	cups := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			q.ServeHTTP(w, r)
			return
		}
		defaults++
		request, err := readMessage(bufio.NewReader(r.Body), 1<<20)
		if err != nil {
			t.Errorf("CUPS-Get-Default: %v", err)
			return
		}
		if request.code != 0x4001 {
			t.Errorf("operation = %#x, want CUPS-Get-Default", request.code)
		}
		answer := failed(statusNotFound)
		if defaultName != "" {
			answer = ok(group{groupPrinter, []attribute{text(tagName, "printer-name", defaultName)}})
		}
		_, _ = w.Write(answer.bytes())
	}))
	defer cups.Close()
	server, jobs := strings.Replace(cups.URL, "http:", "ipp:", 1), t.TempDir()

	got := askQueueForTest(t, server, jobs, "/ipp/print", operation(opGetPrinterAttribs))
	if got == nil {
		t.Fatal("default printer did not answer")
	}
	if !strings.Contains(string(got.bytes()), "ipp://10.0.2.100:631/ipp/print") ||
		strings.Contains(string(got.bytes()), "localhost") {
		t.Errorf("the guest gets %q", got.bytes())
	}
	_, printed := askQueue(t, server, jobs, atGuest, "/ipp/print", operation(opPrintJob), "paper")
	if printed == nil || printed.code != 0 || !strings.Contains(string(printed.bytes()), "ipp://10.0.2.100:631/ipp/print/8") || q.paper != "paper" {
		t.Errorf("default print: answer %v, paper %q", printed, q.paper)
	}
	for _, tc := range []struct {
		path  string
		op    uint16
		attrs []attribute
	}{
		{"/ipp/print/8", opGetJobAttributes, []attribute{text(tagURI, "job-uri", "ipp://10.0.2.100:631/ipp/print/8")}},
		{"/ipp/print/8", opCancelJob, []attribute{integer("job-id", 8)}},
	} {
		if got := askQueueForTest(t, server, jobs, tc.path, operation(tc.op, tc.attrs...)); got.code != 0 {
			t.Errorf("operation %#x on default job: status %#x", tc.op, got.code)
		}
	}
	if len(q.asked) != 4 || defaults != 4 {
		t.Fatalf("CUPS got %d printer requests and %d default requests", len(q.asked), defaults)
	}
	for _, request := range q.asked {
		requested := request.groups[0].find("printer-uri")
		if requested == nil || string(requested.values[0].data) != server+"/printers/office" {
			t.Errorf("the default destination request is %+v", requested)
		}
	}

	defaultName = ""
	code, _ := askQueue(t, server, jobs, atGuest, "/ipp/print", operation(opGetPrinterAttribs), "")
	if code != http.StatusNotFound {
		t.Errorf("without a default: HTTP %d", code)
	}
	for _, invalid := range []string{".", ".."} {
		defaultName = invalid
		code, _ = askQueue(t, server, jobs, atGuest, "/ipp/print", operation(opGetPrinterAttribs), "")
		if code != http.StatusNotFound {
			t.Errorf("default %q: HTTP %d", invalid, code)
		}
	}
	if len(q.asked) != 4 || defaults != 7 {
		t.Errorf("invalid default reached printer; got %d printer requests and %d default requests", len(q.asked), defaults)
	}
}

func TestQueuesDefaultHostValidation(t *testing.T) {
	q := &queue{answer: func(*message) *message {
		return ok(group{groupPrinter, []attribute{text(tagURI, "printer-uri-supported", "ipp://localhost/printers/office")}})
	}}
	var defaults int
	cups := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			defaults++
			_, _ = w.Write(ok(group{groupPrinter, []attribute{text(tagName, "printer-name", "office")}}).bytes())
			return
		}
		q.ServeHTTP(w, r)
	}))
	defer cups.Close()
	server := strings.Replace(cups.URL, "http:", "ipp:", 1)
	handler := Queues(server, "", "localhost", t.TempDir())
	request := httptest.NewRequest(http.MethodPost, "http://localhost/ipp/print", bytes.NewReader(operation(opGetPrinterAttribs).bytes()))
	request.Host = ""
	request.Header.Set("Content-Type", "application/ipp")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || defaults != 0 || len(q.asked) != 0 {
		t.Errorf("empty Host: HTTP %d, %d default lookups, %d printer requests", response.Code, defaults, len(q.asked))
	}
}

func TestQueuesDefaultLoopbackHost(t *testing.T) {
	q := &queue{answer: func(*message) *message {
		return ok(group{groupPrinter, []attribute{text(tagURI, "printer-uri-supported", "ipp://localhost/printers/office")}})
	}}
	cups := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			_, _ = w.Write(ok(group{groupPrinter, []attribute{text(tagName, "printer-name", "office")}}).bytes())
			return
		}
		q.ServeHTTP(w, r)
	}))
	defer cups.Close()
	server := strings.Replace(cups.URL, "http:", "ipp:", 1)
	code, _ := askQueueAt(t, server, t.TempDir(), "", "localhost:9843", "/ipp/print", operation(opGetPrinterAttribs), "")
	if code != http.StatusOK || len(q.asked) != 1 {
		t.Errorf("loopback default printer: HTTP %d, %d printer requests", code, len(q.asked))
	}
}

func askQueueForTest(t *testing.T, server, jobs, path string, m *message) *message {
	t.Helper()
	code, got := askQueue(t, server, jobs, atGuest, path, m, "")
	if code != http.StatusOK {
		t.Fatalf("HTTP %d", code)
	}
	return got
}
