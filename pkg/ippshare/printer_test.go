package ippshare

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
)

// queue is a printer that already has job 7 of somebody else. It answers what
// it is told to and keeps what it was asked.
type queue struct {
	mu     sync.Mutex
	asked  []*message
	paper  string
	answer func(m *message) *message
}

func (q *queue) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	in := bufio.NewReader(r.Body)
	m, err := readMessage(in, 1<<20)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	paper, _ := io.ReadAll(in)
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asked = append(q.asked, m)
	q.paper += string(paper)
	_, _ = w.Write(q.answer(m).bytes())
}

func ok(groups ...group) *message { return &message{version: [2]byte{2, 0}, groups: groups} }

func job(id uint32) group {
	return group{groupJob, []attribute{
		integer("job-id", id), text(tagURI, "job-uri", "ipp://office/jobs/8"),
		text(tagName, "job-name", "letter"), text(tagName, "job-originating-user-name", "carol"),
	}}
}

func operation(code uint16, attrs ...attribute) *message {
	first := []attribute{text(tagCharset, "attributes-charset", "utf-8"), text(tagLanguage, "attributes-natural-language", "en"), text(tagURI, "printer-uri", "ipp://localhost:9843/ipp/print")}
	return &message{version: [2]byte{2, 0}, code: code, id: 5, groups: []group{{groupOperation, append(first, attrs...)}}}
}

type guest struct {
	t       *testing.T
	printer *Printer
}

func newGuest(t *testing.T, q *queue) guest {
	t.Helper()
	server := httptest.NewServer(q)
	t.Cleanup(server.Close)
	p, err := Open(strings.Replace(server.URL, "http:", "ipp:", 1) + "/printers/hall")
	if err != nil {
		t.Fatal(err)
	}
	return guest{t, p}
}

func (g guest) ask(m *message, document string) *message {
	g.t.Helper()
	r := httptest.NewRequest("POST", "http://localhost:9843/ipp/print", io.MultiReader(bytes.NewReader(m.bytes()), strings.NewReader(document)))
	r.Header.Set("Content-Type", "application/ipp")
	w := httptest.NewRecorder()
	g.printer.ServeHTTP(w, r)
	if w.Code != 200 {
		g.t.Fatalf("HTTP %d: %s", w.Code, w.Body)
	}
	got, err := readMessage(bufio.NewReader(w.Body), 1<<20)
	if err != nil || got.id != m.id {
		g.t.Fatalf("answer %+v, %v", got, err)
	}
	return got
}

func TestPrint(t *testing.T) {
	q := &queue{answer: func(*message) *message { return ok(job(8)) }}
	g := newGuest(t, q)
	m := operation(opPrintJob,
		text(tagName, "requesting-user-name", "root"), text(tagURI, "document-uri", "file:///etc/shadow"),
		text(tagURI, "printer-uri", "ipp://office/printers/boss"), text(tagName, "job-name", "letter"))
	m.groups = append(m.groups, group{groupJob, []attribute{integer("copies", 2)}},
		group{0x06, []attribute{text(tagURI, "notify-recipient-uri", "mailto:a@example.com")}})
	got := g.ask(m, "%PDF")

	sent := q.asked[0]
	all := string(sent.bytes())
	for _, bad := range []string{"root", "shadow", "boss", "9843", "mailto"} {
		if strings.Contains(all, bad) {
			t.Errorf("the printer was sent %q", bad)
		}
	}
	if uri := sent.groups[0].find("printer-uri"); uri == nil || string(uri.values[0].data) != g.printer.uri {
		t.Errorf("printer-uri = %+v", uri)
	}
	if len(sent.groups) != 2 || sent.groups[1].find("copies") == nil || q.paper != "%PDF" {
		t.Errorf("groups %+v, document %q", sent.groups, q.paper)
	}
	back := string(got.bytes())
	if strings.Contains(back, "office") || strings.Contains(back, "carol") || !strings.Contains(back, "ipp://localhost:9843/ipp/print/8") {
		t.Errorf("the guest gets %q", back)
	}
}

// The CUPS of a guest names the person in the job too, and a print server takes
// that name for the owner of the job. It reads the names without regard to
// case, in every group.
func TestGuestCannotNameTheOwner(t *testing.T) {
	q := &queue{answer: func(*message) *message { return ok(job(8)) }}
	g := newGuest(t, q)
	g.ask(operation(opCreateJob), "")
	for _, op := range []uint16{opPrintJob, opValidateJob, opCreateJob, opSendDocument} {
		claimed := []attribute{
			text(tagName, "job-originating-user-name", "mallory"), text(tagName, "Job-Originating-User-Name", "mallory"),
			text(tagName, "job-originating-host-name", "mallory"), text(tagName, "requesting-user-name", "mallory"),
			text(tagName, "Requesting-User-Name", "mallory"), text(tagURI, "requesting-user-uri", "mailto:mallory@example.com"),
			text(tagURI, "job-originating-user-uri", "mailto:mallory@example.com"), text(tagName, "job-accounting-user-id", "mallory"),
		}
		m := operation(op, append([]attribute{integer("job-id", 8)}, claimed...)...)
		m.groups = append(m.groups,
			group{groupJob, append([]attribute{integer("copies", 2)}, claimed...)},
			group{groupDocument, append([]attribute{text(tagName, "document-name", "letter")}, claimed...)})
		g.ask(m, "")
		sent := q.asked[len(q.asked)-1]
		if strings.Contains(string(sent.bytes()), "mallory") {
			t.Errorf("operation %#x: the printer was told a name of the guest: %+v", op, sent.groups)
		}
		if len(sent.groups) != 3 || sent.groups[1].find("copies") == nil || sent.groups[2].find("document-name") == nil {
			t.Errorf("operation %#x: the rest of the job is lost: %+v", op, sent.groups)
		}
	}
}

// The CUPS of a print server takes job attributes from lines in a PDF or
// PostScript document, also from one that it unpacks first, so no such document
// may reach it. It goes by what the document holds, not by its declared format.
func TestRefusesDocumentWithAJobTicket(t *testing.T) {
	const ticket = "%cupsJobTicket: requesting-user-name=mallory\n"
	packed := func(s string) string {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		_, _ = z.Write([]byte(s))
		_ = z.Close()
		return b.String()
	}
	compression := func(how string) attribute { return text(tagKeyword, "compression", how) }
	octets := text(0x49, "document-format", "application/octet-stream")
	for _, tc := range []struct {
		what     string
		attrs    []attribute
		job      []attribute
		document string
		status   uint16
	}{
		{what: "a PDF", document: "%PDF-1.4\n" + ticket, status: statusBadDocument},
		{what: "PostScript", document: "%!PS-Adobe-3.0\r\n" + ticket, status: statusBadDocument},
		{what: "no declared PDF", attrs: []attribute{octets}, document: "%PDF-1.4\r" + ticket, status: statusBadDocument},
		{what: "a long first line", document: "%PDF-" + strings.Repeat("x", 250) + ticket, status: statusBadDocument},
		{what: "gzip", attrs: []attribute{compression("gzip")}, document: packed("%PDF-1.4\n" + ticket), status: statusBadCompression},
		{what: "gzip that is not declared", document: packed("%PDF-1.4\n" + ticket), status: statusBadCompression},
		{what: "a compression in the job", job: []attribute{text(tagKeyword, "Compression", "gzip")}, document: "x", status: statusBadCompression},
		{what: "a second compression", attrs: []attribute{{"compression", []value{{tagKeyword, []byte("none")}, {tagKeyword, []byte("deflate")}}}}, document: "x", status: statusBadCompression},
	} {
		for _, op := range []uint16{opPrintJob, opSendDocument} {
			q := &queue{answer: func(*message) *message { return ok(job(8)) }}
			g := newGuest(t, q)
			g.printer.learn(8)
			m := operation(op, append([]attribute{integer("job-id", 8)}, tc.attrs...)...)
			m.groups = append(m.groups, group{groupJob, tc.job})
			if got := g.ask(m, tc.document); got.code != tc.status {
				t.Errorf("%s, operation %#x: status %#x, want %#x", tc.what, op, got.code, tc.status)
			}
			if len(q.asked) != 0 {
				t.Errorf("%s, operation %#x: the printer got %q", tc.what, op, q.paper)
			}
		}
	}
}

// A document with no ticket reaches the printer whole.
func TestPassesTheWholeDocument(t *testing.T) {
	q := &queue{answer: func(*message) *message { return ok(job(8)) }}
	g := newGuest(t, q)
	document := "%PDF-1.4\n" + strings.Repeat("a page\n", 2000)
	if got := g.ask(operation(opPrintJob, text(tagKeyword, "compression", "none")), document); got.code != 0 || q.paper != document {
		t.Errorf("status %#x, %d of %d bytes", got.code, len(q.paper), len(document))
	}
}

// A document that breaks off before it was checked is not printed.
func TestRefusesABrokenDocument(t *testing.T) {
	q := &queue{answer: func(*message) *message { return ok(job(8)) }}
	p := newGuest(t, q).printer
	r := httptest.NewRequest("POST", "http://localhost:9843/ipp/print", io.MultiReader(
		bytes.NewReader(operation(opPrintJob).bytes()), strings.NewReader("%PDF-"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	r.Header.Set("Content-Type", "application/ipp")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	got, err := readMessage(bufio.NewReader(w.Body), 1<<20)
	if err != nil || got.code != statusBadRequest || len(q.asked) != 0 {
		t.Errorf("answer %+v, %v, %d requests reached the printer", got, err, len(q.asked))
	}
}

// CUPS ends a name at a NUL byte, and it reads on after an end tag in a
// collection. A request that it reads in another way than this package does
// would go past the filter, so it is refused.
func TestRefusesWhatCUPSReadsOtherwise(t *testing.T) {
	q := &queue{answer: func(*message) *message { return ok(job(8)) }}
	p := newGuest(t, q).printer
	start := value{tagBeginCollection, nil}
	end := value{tagEndCollection, nil}
	member := value{tagMemberName, []byte("x")}
	for what, attrs := range map[string][]attribute{
		"a NUL in a name":                   {text(tagName, "job-originating-user-name\x00x", "mallory")},
		"an end tag in a collection":        {{"media-col", []value{start}}},
		"a named attribute in a collection": {{"media-col", []value{start}}, {"job-id", []value{end}}},
		"the end of no collection":          {{"media-col", []value{end}}},
		"a member of no collection":         {{"copies", []value{member, {tagName, []byte("mallory")}}}},
		"an extension tag":                  {{"copies", []value{{tagExtension, nil}}}},
	} {
		m := operation(opPrintJob)
		m.groups = append(m.groups, group{groupJob, attrs})
		for where, body := range map[string][]byte{
			"at the end":           m.bytes(),
			"before another group": (&message{code: m.code, groups: append(m.groups, group{groupDocument, nil})}).bytes(),
		} {
			r := httptest.NewRequest("POST", "http://localhost:9843/ipp/print", bytes.NewReader(body))
			r.Header.Set("Content-Type", "application/ipp")
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s, %s: HTTP %d", what, where, w.Code)
			}
		}
	}
	if len(q.asked) != 0 {
		t.Errorf("%d requests reached the printer", len(q.asked))
	}
}

// The jobs of other people are not there for the guest.
func TestOnlyItsOwnJobs(t *testing.T) {
	q := &queue{answer: func(m *message) *message {
		if m.code == opGetJobs {
			return ok(group{groupOperation, nil}, job(7), job(8), group{groupJob, []attribute{text(tagName, "job-name", "no number")}})
		}
		return ok(job(8))
	}}
	g := newGuest(t, q)
	aboutJobs := []uint16{opSendDocument, opCancelJob, opGetJobAttributes, opCloseJob}
	for _, op := range aboutJobs {
		for _, about := range []attribute{integer("job-id", 7), text(tagURI, "job-uri", "ipp://localhost:9843/ipp/print/7"), text(tagName, "nothing", "x")} {
			if got := g.ask(operation(op, about), ""); got.code != statusNotFound {
				t.Errorf("operation %#x with %s: status %#x", op, about.name, got.code)
			}
		}
	}
	if len(q.asked) != 0 {
		t.Fatalf("%d requests reached the printer", len(q.asked))
	}

	g.ask(operation(opCreateJob), "")
	for _, op := range aboutJobs {
		// The job-id counts, and the printer never sees the other one.
		got := g.ask(operation(op, integer("job-id", 8), text(tagURI, "job-uri", "ipp://office/jobs/7")), "")
		sent := q.asked[len(q.asked)-1]
		if id, _ := sent.groups[0].integer("job-id"); got.code != 0 || id != 8 || sent.groups[0].find("job-uri") != nil {
			t.Errorf("operation %#x on its own job: status %#x, sent %+v", op, got.code, sent.groups[0])
		}
	}

	got := g.ask(operation(opGetJobs, integer("limit", 1), text(tagKeyword, "requested-attributes", "job-name")), "")
	if len(got.groups) != 2 {
		t.Errorf("the guest sees %d groups", len(got.groups))
	} else if id, _ := got.groups[1].integer("job-id"); id != 8 {
		t.Errorf("the guest sees job %d", id)
	}
	sent := q.asked[len(q.asked)-1].groups[0]
	if sent.find("limit") != nil || len(sent.find("requested-attributes").values) != 2 {
		t.Errorf("sent %+v", sent)
	}
}

// A job that the printer refused is not a job of the guest.
func TestRefusedJobIsNotOurs(t *testing.T) {
	g := newGuest(t, &queue{answer: func(*message) *message { m := ok(job(7)); m.code = 0x0507; return m }})
	g.ask(operation(opPrintJob), "x")
	if g.printer.mine(7) {
		t.Error("the guest got job 7")
	}
}

func TestOtherOperationsAreRefused(t *testing.T) {
	q := &queue{answer: func(*message) *message { return ok() }}
	g := newGuest(t, q)
	// Print-URI, Send-URI, Pause-Printer, Purge-Jobs, Create-Printer-Subscriptions,
	// and of CUPS: get and set printers, delete, get a document.
	for _, op := range []uint16{0x0003, 0x0007, 0x0010, 0x0012, 0x0016, 0x4001, 0x4002, 0x4003, 0x4004, 0x4027} {
		if got := g.ask(operation(op), ""); got.code != statusUnsupported {
			t.Errorf("operation %#x: status %#x", op, got.code)
		}
	}
	if len(q.asked) != 0 {
		t.Errorf("%d requests reached the printer", len(q.asked))
	}
}

func TestPrinterAttributes(t *testing.T) {
	enum := func(n byte) value { return value{tagEnum, []byte{0, 0, 0, n}} }
	collection := attribute{"media-col-default", []value{{tagBeginCollection, nil}, {tagMemberName, []byte("x-dimension")}, {tagInteger, []byte{0, 0, 1, 2}}, {tagEndCollection, nil}}}
	g := newGuest(t, &queue{answer: func(*message) *message {
		return ok(group{groupPrinter, []attribute{
			{"printer-uri-supported", []value{{tagURI, []byte("ipp://office/a")}, {tagURI, []byte("ipps://office/a")}}},
			{"uri-security-supported", []value{{tagKeyword, []byte("none")}, {tagKeyword, []byte("tls")}}},
			text(tagURI, "printer-more-info", "http://office/admin"),
			text(tagName, "requesting-user-name-allowed", "carol"),
			{"operations-supported", []value{enum(opPrintJob), enum(0x12), enum(opGetJobs)}},
			{"compression-supported", []value{{tagKeyword, []byte("none")}, {tagKeyword, []byte("gzip")}}},
			collection, text(tagName, "printer-info", "Hall"),
		}})
	}})
	got := g.ask(operation(opGetPrinterAttribs), "").groups[0]
	if s := string((&message{groups: []group{got}}).bytes()); strings.Contains(s, "office") || strings.Contains(s, "carol") || !strings.Contains(s, "Hall") {
		t.Errorf("the guest gets %q", s)
	}
	for name, want := range map[string]int{"printer-uri-supported": 1, "uri-security-supported": 1, "operations-supported": 2, "compression-supported": 1, "media-col-default": 4} {
		if a := got.find(name); a == nil || len(a.values) != want {
			t.Errorf("%s = %+v, want %d values", name, a, want)
		}
	}
}

func TestOnlyIPPForThisComputer(t *testing.T) {
	q := &queue{answer: func(*message) *message { return ok() }}
	p := newGuest(t, q).printer
	good := string(operation(opGetJobs).bytes())
	for _, tc := range []struct{ what, method, url, kind, body string }{
		{"a name that points here", "POST", "http://evil.example:9843/ipp/print", "application/ipp", good},
		{"another queue", "POST", "http://localhost:9843/printers/boss", "application/ipp", good},
		{"a way out of the path", "POST", "http://localhost:9843/ipp/print/../../admin", "application/ipp", good},
		{"a page", "GET", "http://localhost:9843/ipp/print", "", ""},
		{"a form", "POST", "http://localhost:9843/ipp/print", "text/plain", good},
		{"a cut message", "POST", "http://localhost:9843/ipp/print", "application/ipp", good[:30]},
		{"no group", "POST", "http://localhost:9843/ipp/print", "application/ipp", "\x02\x00\x00\x0b\x00\x00\x00\x01\x47\x00\x01a\x00\x00\x03"},
		{"too many attributes", "POST", "http://localhost:9843/ipp/print", "application/ipp", good[:len(good)-1] + strings.Repeat("\x41\x00\x01a\x00\x00", mostAsked/6) + "\x03"},
	} {
		r := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.kind)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code < 400 {
			t.Errorf("%s: HTTP %d", tc.what, w.Code)
		}
	}
	if len(q.asked) != 0 {
		t.Errorf("%d requests reached the printer", len(q.asked))
	}
}

func TestPrinterThatIsAway(t *testing.T) {
	p, err := Open("ipp://127.0.0.1:1/x")
	if err != nil {
		t.Fatal(err)
	}
	if got := (guest{t, p}).ask(operation(opGetJobs), ""); got.code != statusNoPrinter {
		t.Errorf("status %#x", got.code)
	}
	moved := httptest.NewServer(http.RedirectHandler("http://127.0.0.1:1/other", http.StatusTemporaryRedirect))
	defer moved.Close()
	if p, err = Open(strings.Replace(moved.URL, "http", "ipp", 1)); err != nil {
		t.Fatal(err)
	}
	if got := (guest{t, p}).ask(operation(opGetJobs), ""); got.code != statusNoPrinter {
		t.Errorf("moved printer: status %#x", got.code)
	}
}

func TestOpen(t *testing.T) {
	for _, bad := range []string{"", "hall", "http://office/x", "file:///dev/lp0", "ipp:///x", "ipp://me:secret@office/x", "ipp://office/x?y=1"} {
		if _, err := Open(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	p, err := Open("ipps://office/ipp/print")
	if err != nil || p.url != "https://office:631/ipp/print" {
		t.Errorf("%+v, %v", p, err)
	}
}

func FuzzReadMessage(f *testing.F) {
	f.Add(operation(opPrintJob, integer("job-id", 1)).bytes())
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := readMessage(bufio.NewReader(bytes.NewReader(b)), mostAsked)
		if err != nil {
			return
		}
		if again := m.bytes(); !bytes.HasPrefix(b, again) {
			t.Errorf("%q became %q", b, again)
		}
	})
}

// A UUID identifies a printer or a job, and is no link to one, although its
// type is uri. IPP Everywhere requires printer-uuid and job-uuid.
func TestPassesUUIDs(t *testing.T) {
	const printer, ofJob = "urn:uuid:11111111-2222-3333-4444-555555555555", "urn:uuid:66666666-7777-8888-9999-000000000000"
	g := newGuest(t, &queue{answer: func(m *message) *message {
		if m.code == opGetPrinterAttribs {
			return ok(group{groupPrinter, []attribute{
				text(tagURI, "printer-uuid", printer), text(tagURI, "printer-more-info", "urn:uuid:not-a-uuid-attribute"),
			}})
		}
		j := job(8)
		j.attrs = append(j.attrs, text(tagURI, "job-uuid", ofJob))
		return ok(j)
	}})
	got := g.ask(operation(opGetPrinterAttribs), "").groups[0]
	if a := got.find("printer-uuid"); a == nil || string(a.values[0].data) != printer || got.find("printer-more-info") != nil {
		t.Errorf("the guest gets %+v", got)
	}
	made := g.ask(operation(opPrintJob), "x").groups[0]
	if a := made.find("job-uuid"); a == nil || string(a.values[0].data) != ofJob {
		t.Errorf("the guest gets %+v", made)
	}
}

// An address under the name of a UUID is still an address.
func TestDropsALinkThatIsCalledUUID(t *testing.T) {
	g := newGuest(t, &queue{answer: func(*message) *message {
		return ok(group{groupPrinter, []attribute{text(tagURI, "printer-uuid", "ipp://office/a"), text(tagName, "printer-info", "Hall")}})
	}})
	if got := g.ask(operation(opGetPrinterAttribs), "").groups[0]; got.find("printer-uuid") != nil {
		t.Errorf("the guest gets %+v", got)
	}
}

// A parameter does not change the type of a request.
func TestTypeWithAParameter(t *testing.T) {
	p := newGuest(t, &queue{answer: func(*message) *message { return ok() }}).printer
	for kind, want := range map[string]int{
		"application/ipp; charset=utf-8": http.StatusOK,
		"Application/IPP":                http.StatusOK,
		"application/ipp-other":          http.StatusBadRequest,
		"text/plain; a=application/ipp":  http.StatusBadRequest,
	} {
		r := httptest.NewRequest("POST", "http://localhost:9843/ipp/print", bytes.NewReader(operation(opGetJobs).bytes()))
		r.Header.Set("Content-Type", kind)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: HTTP %d", kind, w.Code)
		}
	}
}

// A device ID picks a driver by its manufacturer and model. One without both is
// left out: CUPS gives a queue with a generic driver only "CMD:PS;".
func TestDropsAnIncompleteDeviceID(t *testing.T) {
	for id, passes := range map[string]bool{
		"MFG:Office;MDL:Laser 1;CMD:PS;":     true,
		"MANUFACTURER:Office;MODEL:Laser 1;": true,
		"mfg: Office; mdl: Laser 1":          true,
		"CMD:PS;":                            false,
		"MFG:Office;CMD:PS;":                 false,
		"MDL:Laser 1;CMD:PS;":                false,
		"MFG:;MDL:Laser 1;":                  false,
		"DES:MFG:Office MDL:Laser 1;CMD:PS;": false,
	} {
		g := newGuest(t, &queue{answer: func(*message) *message {
			return ok(group{groupPrinter, []attribute{text(0x41, "printer-device-id", id), text(tagName, "printer-info", "Hall")}})
		}})
		got := g.ask(operation(opGetPrinterAttribs), "").groups[0]
		if a := got.find("printer-device-id"); (a != nil) != passes || a != nil && string(a.values[0].data) != id {
			t.Errorf("%q: the guest gets %+v", id, got)
		}
	}
}
