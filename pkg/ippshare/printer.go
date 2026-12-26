// Package ippshare gives one printer of this computer to the guest of a VM.
//
// The guest prints with IPP, which is HTTP, so the way of a shared folder
// (pkg/davshare) carries it, and the guest needs no driver.
//
// The guest is not trusted. A printer is often a queue of a print server that has
// more printers and the jobs of other people. So this is not a proxy that
// passes on what it gets: it knows the few operations that printing needs, makes
// each request again for the one printer, and lets the guest see and cancel only
// the jobs that it sent itself.
package ippshare

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/logging"
)

// Path is where the guest finds the printer.
const Path = "/ipp/print"

const (
	opGetDefault        = 0x4001
	opPrintJob          = 0x0002
	opValidateJob       = 0x0004
	opCreateJob         = 0x0005
	opSendDocument      = 0x0006
	opCancelJob         = 0x0008
	opGetJobAttributes  = 0x0009
	opGetJobs           = 0x000a
	opGetPrinterAttribs = 0x000b
	opCloseJob          = 0x003b

	statusBadRequest     = 0x0400
	statusNotFound       = 0x0406
	statusBadCompression = 0x040f
	statusBadDocument    = 0x0411
	statusUnsupported    = 0x0501
	statusNoPrinter      = 0x0502 // service-unavailable
	firstStatusOfError   = 0x0100

	// mostAsked and mostAnswered limit the attributes, not the document.
	mostAsked    = 256 << 10
	mostAnswered = 4 << 20

	// user is the name on all jobs. The guest cannot choose it, because a print
	// server may give rights to a name.
	user = "corral-guest"

	// jobTicket starts a line of a PDF or PostScript document from which CUPS
	// sets an attribute of the job, over the one of the request. It reads these
	// lines right after the first one, in pieces of 255 bytes at most, so the
	// first of them begins within ticketWithin bytes.
	jobTicket    = "%cupsJobTicket:"
	ticketWithin = 1024
)

// operations says for each operation of the guest whether it is about one job.
var operations = map[uint16]bool{
	opPrintJob: false, opValidateJob: false, opCreateJob: false, opGetJobs: false, opGetPrinterAttribs: false,
	opSendDocument: true, opCancelJob: true, opGetJobAttributes: true, opCloseJob: true,
}

// Printer is a printer that a guest can use.
type Printer struct {
	uri    string // as the printer knows itself
	url    string // where to send the requests
	client *http.Client

	// host and path are the address of the printer in the guest. An empty host
	// is a loopback address of the guest.
	host, path string
	// dir keeps the numbers of the guest's jobs for the next process, if not empty.
	dir string

	mu   sync.Mutex
	jobs map[uint32]bool // that the guest sent
}

// Open names the printer: ipp://host/path or ipps://host/path.
func Open(uri string) (*Printer, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return nil, err
	}
	target := *u
	switch u.Scheme {
	case "ipp":
		target.Scheme = "http"
	case "ipps":
		target.Scheme = "https"
	default:
		return nil, fmt.Errorf("printer %q: want ipp://host/path or ipps://host/path", uri)
	}
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("printer %q: want ipp://host/path or ipps://host/path", uri)
	}
	if u.Port() == "" {
		target.Host = net.JoinHostPort(u.Hostname(), "631")
	}
	return &Printer{
		uri: uri, url: target.String(), path: Path, jobs: map[uint32]bool{},
		client: &http.Client{
			Transport: &http.Transport{ResponseHeaderTimeout: 2 * time.Minute, ExpectContinueTimeout: 2 * time.Second},
			// Another address is not the printer that the person chose.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (p *Printer) mine(job uint32) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dir == "" {
		return p.jobs[job]
	}
	_, err := os.Stat(p.jobFile(job))
	return err == nil
}

func (p *Printer) jobFile(job uint32) string {
	return filepath.Join(p.dir, strconv.FormatUint(uint64(job), 10))
}

// learn keeps the number of a job that the guest made.
func (p *Printer) learn(job uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.jobs[job] = true
	if p.dir == "" {
		return
	}
	// Without the file the guest cannot ask about its job, which is the safe side.
	err := os.MkdirAll(p.dir, 0o700)
	if err == nil {
		err = os.WriteFile(p.jobFile(job), nil, 0o600)
	}
	if err != nil {
		slog.Warn("shared printer", "error", err)
	}
}

// at reports whether a request names the address of the printer in the guest.
func (p *Printer) at(host string) bool {
	if host == "" {
		return false
	}
	if p.host == "" {
		return loopback(host)
	}
	name := p.host
	if parsed, _, err := net.SplitHostPort(p.host); err == nil {
		name = parsed
	}
	return host == p.host || host == name
}

// ServeHTTP answers the guest.
func (p *Printer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.at(r.Host) {
		http.Error(w, "use the address of the printer", http.StatusForbidden)
		return
	}
	if at := path.Clean(r.URL.Path); at != p.path && path.Dir(at) != p.path {
		http.NotFound(w, r)
		return
	}
	// ParseMediaType gives the type in lower case, without its parameters.
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || kind != "application/ipp" || r.Header.Get("Content-Encoding") != "" {
		http.Error(w, "this is a printer, it speaks IPP only", http.StatusBadRequest)
		return
	}
	body := bufio.NewReader(r.Body)
	asked, err := readMessage(body, mostAsked)
	if err != nil {
		http.Error(w, "not an IPP request", http.StatusBadRequest)
		return
	}
	// The guest gets its own address of the printer back.
	guestURI := "ipp://" + r.Host + p.path
	answer := p.answer(r, asked, body, guestURI)
	answer.version, answer.id = asked.version, asked.id
	w.Header().Set("Content-Type", "application/ipp")
	if _, err := w.Write(answer.bytes()); err != nil {
		slog.Debug("answering the guest", "error", err)
	}
}

func (p *Printer) answer(r *http.Request, asked *message, document *bufio.Reader, guestURI string) *message {
	request, status := p.request(asked)
	if status == 0 && sendsDocument(request.code) {
		status = checkDocument(document)
	}
	if status != 0 {
		return failed(status)
	}
	answer, err := p.send(r, request, document)
	if err != nil {
		slog.Warn("shared printer", "error", err)
		return failed(statusNoPrinter)
	}
	p.clean(request.code, answer, guestURI)
	return answer
}

func sendsDocument(op uint16) bool { return op == opPrintJob || op == opSendDocument }

// checkDocument returns the status of a refusal for a document that can name
// the owner of its job, and reads nothing of it away. The declared format does
// not count, because CUPS can find the format itself. It unpacks a gzip file
// before it looks, whatever the request says about compression.
func checkDocument(document *bufio.Reader) uint16 {
	start, err := document.Peek(ticketWithin)
	switch {
	case err != nil && !errors.Is(err, io.EOF):
		return statusBadRequest
	case bytes.HasPrefix(start, []byte{0x1f, 0x8b}):
		return statusBadCompression
	case bytes.Contains(start, []byte(jobTicket)):
		return statusBadDocument
	}
	return 0
}

// compressed reports whether a request says that its document is compressed.
// The guest is told that the printer takes none, and a compressed document
// cannot be checked.
func compressed(m *message) bool {
	return slices.ContainsFunc(m.groups, func(g group) bool {
		return slices.ContainsFunc(g.attrs, func(a attribute) bool {
			return strings.EqualFold(a.name, "compression") &&
				slices.ContainsFunc(a.values, func(v value) bool { return string(v.data) != "none" })
		})
	})
}

func failed(status uint16) *message {
	return &message{code: status, groups: []group{{groupOperation, []attribute{
		text(tagCharset, "attributes-charset", "utf-8"), text(tagLanguage, "attributes-natural-language", "en"),
	}}}}
}

// notPassedOn are attributes of a request that name the printer, the job or the
// person, which this package does itself, that point to another place, or that
// make the printer leave jobs out before this package takes out the others. They
// are taken out of every group: CUPS takes the owner of a job from
// job-originating-user-name in the attributes of the job.
var notPassedOn = []string{
	"attributes-charset", "attributes-natural-language", "printer-uri", "job-uri", "job-id",
	"requesting-user-name", "requesting-user-uri", "job-originating-user-name", "job-originating-user-uri",
	"job-originating-host-name", "job-accounting-user-id",
	"document-uri", "limit", "my-jobs", "job-ids", "first-index",
}

// passedOn reports whether the printer gets an attribute of the guest. CUPS
// finds an attribute by its name without regard to case.
func passedOn(a attribute) bool {
	return !slices.ContainsFunc(notPassedOn, func(name string) bool { return strings.EqualFold(name, a.name) })
}

// request makes the request for the printer, or returns the status of a
// refusal.
func (p *Printer) request(asked *message) (*message, uint16) {
	aboutJob, known := operations[asked.code]
	if !known {
		return nil, statusUnsupported
	}
	if len(asked.groups) == 0 || asked.groups[0].tag != groupOperation {
		return nil, statusBadRequest
	}
	if compressed(asked) {
		return nil, statusBadCompression
	}
	from := &asked.groups[0]
	charset, language := from.find("attributes-charset"), from.find("attributes-natural-language")
	if charset == nil || language == nil {
		return nil, statusBadRequest
	}
	op := group{groupOperation, []attribute{*charset, *language, text(tagURI, "printer-uri", p.uri)}}
	if aboutJob {
		id, ok := jobOf(from)
		if !ok || !p.mine(id) {
			return nil, statusNotFound
		}
		op.attrs = append(op.attrs, integer("job-id", id))
	}
	op.attrs = append(op.attrs, text(tagName, "requesting-user-name", user))
	for _, a := range from.attrs {
		if !passedOn(a) {
			continue
		}
		if a.name == "requested-attributes" && asked.code == opGetJobs {
			a.values = append(slices.Clone(a.values), value{tagKeyword, []byte("job-id")})
		}
		op.attrs = append(op.attrs, a)
	}
	made := &message{version: asked.version, code: asked.code, id: asked.id, groups: []group{op}}
	for _, g := range asked.groups[1:] {
		// Not the subscriptions: they make the printer send messages to an address.
		if g.tag == groupJob || g.tag == groupDocument {
			g.attrs = slices.DeleteFunc(slices.Clone(g.attrs), func(a attribute) bool { return !passedOn(a) })
			made.groups = append(made.groups, g)
		}
	}
	return made, 0
}

// jobOf is the job that a request is about: a job-id, or the end of a job-uri.
func jobOf(g *group) (uint32, bool) {
	if id, ok := g.integer("job-id"); ok {
		return id, true
	}
	if a := g.find("job-uri"); a != nil && len(a.values) == 1 {
		n, err := strconv.ParseUint(path.Base(string(a.values[0].data)), 10, 31)
		return uint32(n), err == nil
	}
	return 0, false
}

func (p *Printer) send(r *http.Request, m *message, document io.Reader) (*message, error) {
	var body io.Reader = bytes.NewReader(m.bytes())
	if sendsDocument(m.code) {
		body = io.MultiReader(body, document)
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, p.url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/ipp")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer logging.Close(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("the printer answers " + resp.Status)
	}
	return readMessage(bufio.NewReader(resp.Body), mostAnswered)
}

// clean takes out of an answer what is not for the guest, and learns the jobs
// that it made.
func (p *Printer) clean(op uint16, m *message, guestURI string) {
	groups := m.groups[:0]
	for _, g := range m.groups {
		if g.tag == groupJob {
			id, ok := g.integer("job-id")
			if ok && m.code < firstStatusOfError && (op == opPrintJob || op == opCreateJob) {
				p.learn(id)
			}
			if !ok && op != opGetJobAttributes || ok && !p.mine(id) {
				continue
			}
		}
		g.attrs = cleanAttributes(g.attrs, guestURI)
		groups = append(groups, g)
	}
	m.groups = groups
}

// hidden names people and other printers.
var hidden = []string{"requesting-user-name-allowed", "requesting-user-name-denied", "member-names", "job-originating-user-name", "job-originating-user-uri", "job-originating-host-name", "job-accounting-user-id"}

func cleanAttributes(attrs []attribute, guestURI string) []attribute {
	var out []attribute
	for _, a := range attrs {
		switch {
		case slices.Contains(hidden, a.name):
			continue
		case a.name == "printer-device-id" && !namesModel(a):
			continue
		case a.name == "printer-uri-supported", a.name == "job-printer-uri":
			a = text(tagURI, a.name, guestURI)
		case a.name == "job-uri" && len(a.values) == 1:
			a = text(tagURI, a.name, guestURI+"/"+path.Base(string(a.values[0].data)))
		case a.name == "uri-security-supported", a.name == "uri-authentication-supported", a.name == "compression-supported":
			// The first two have one value for each address of the printer, which
			// has one here. A compressed document cannot be checked.
			a = text(tagKeyword, a.name, "none")
		case (a.name == "printer-uuid" || a.name == "job-uuid") && isUUID(a):
			// It identifies, and is no link.
		case a.name == "operations-supported":
			a.values = slices.DeleteFunc(a.values, func(v value) bool {
				if v.tag != tagEnum || len(v.data) != 4 {
					return true
				}
				n := binary.BigEndian.Uint32(v.data)
				_, ok := operations[uint16(n)]
				return n > 0xffff || !ok
			})
		case slices.ContainsFunc(a.values, func(v value) bool { return v.tag == tagURI }):
			continue // pages and pictures that the guest cannot reach
		}
		if len(a.values) > 0 {
			out = append(out, a)
		}
	}
	return out
}

// namesModel reports whether an IEEE 1284 device ID has both a manufacturer and
// a model, by which a guest picks a driver.
func namesModel(a attribute) bool {
	if len(a.values) != 1 {
		return false
	}
	var maker, model bool
	for _, field := range strings.Split(string(a.values[0].data), ";") {
		key, val, _ := strings.Cut(field, ":")
		if strings.TrimSpace(val) == "" {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(key)) {
		case "MFG", "MANUFACTURER":
			maker = true
		case "MDL", "MODEL":
			model = true
		}
	}
	return maker && model
}

func isUUID(a attribute) bool {
	return len(a.values) == 1 && bytes.HasPrefix(a.values[0].data, []byte("urn:uuid:"))
}

// loopback reports whether a request names this address. A web page in the
// guest can only get here under a name of its own (DNS rebinding).
func loopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}
