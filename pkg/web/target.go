package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/tuna-os/corral/pkg/config"
)

// targetRoutes are the /api routes whose next two path segments name a
// guest: {ns}/{name}. Their handlers hand both segments, and for libvirt and
// Incus the ?context= value, to backend command lines. The /console/ HTML
// page runs no command and validates its own segments; the console
// WebSocket it opens is covered here.
var targetRoutes = []string{"vms", "vnc", "tty", "rdp", "files", "usb", "folder"}

// targetGate refuses a request whose values would choose more than the
// object the route names. Two rules:
//
//   - No path value of an /api route may start with "-". Handlers hand these
//     values (a namespace, a guest, a container, a DataVolume, a snapshot) to
//     virsh, incus, kubectl, virtctl and VBoxManage as positional arguments,
//     where a leading dash is read as an option: "--all" in place of a name
//     would make one delete act on every object of the namespace. The rule
//     reads the path, not the route table, so a new route is covered when it
//     is added.
//   - For the libvirt, Incus and Talos namespaces, ?context= is a connection
//     URI, remote or node address, not a name. It must be one the operator configured: the
//     server's default, or the context of a configured context of that
//     backend. Anything else would let the caller point the server at a
//     hypervisor of their choosing (a qemu+ssh:// URI starts ssh to it).
//
// It runs on every method, because GET routes reach these backends too.
func targetGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		segments := routeSegments(r)
		if segments[0] != "api" {
			next.ServeHTTP(w, r)
			return
		}
		for _, value := range segments[1:] {
			if strings.HasPrefix(value, "-") {
				errResp(w, http.StatusBadRequest, fmt.Errorf("a path value must not start with '-'"))
				return
			}
		}
		backend := ""
		switch ns, _ := targetNamespace(segments); ns {
		case "libvirt", "incus", "talos":
			backend = ns
		default:
			next.ServeHTTP(w, r)
			return
		}
		if len(segments) > 3 && !guestNamePattern.MatchString(segments[3]) {
			errResp(w, http.StatusBadRequest, fmt.Errorf("invalid %s guest name", backend))
			return
		}
		values := r.URL.Query()["context"]
		if len(values) > 1 {
			errResp(w, http.StatusBadRequest, fmt.Errorf("give at most one context"))
			return
		}
		if len(values) == 1 && !allowedBackendContext(backend, values[0]) {
			errResp(w, http.StatusBadRequest, fmt.Errorf("context %q is not a configured %s context", values[0], backend))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// routeSegments returns the segments of the request path as the route table
// reads them: split at "/" first, then unescaped one by one. The router
// matches a fixed segment in its unescaped form, so "/api/%76ms/libvirt/x" is
// the /api/vms/ route. A rule that compared the escaped path with "/api/vms/"
// would let that request pass.
func routeSegments(r *http.Request) []string {
	segments := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	for i, segment := range segments {
		if value, err := url.PathUnescape(segment); err == nil {
			segments[i] = value
		}
	}
	return segments
}

// targetNamespace returns the {ns} segment of a guest route.
func targetNamespace(segments []string) (ns string, ok bool) {
	if len(segments) < 4 || segments[0] != "api" || !slices.Contains(targetRoutes, segments[1]) {
		return "", false
	}
	return segments[2], true
}

// guestNamePattern is what a libvirt domain or Incus instance name may look
// like. The name reaches backend command lines and Incus API paths, so a
// value with "/", "?" or "&" must not pass.
var guestNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// errOptionValue answers a body or query value that optionValue refuses.
var errOptionValue = errors.New("a name or a namespace must not start with '-'")

// optionValue reports whether one of values starts with "-". targetGate
// reads the path only, so a handler asks this about each body or query
// value that names an object or a namespace: those values reach the same
// command lines as path values do.
func optionValue(values ...string) bool {
	for _, value := range values {
		if strings.HasPrefix(value, "-") {
			return true
		}
	}
	return false
}

// allowedBackendContext reports whether value is a libvirt URI or Incus
// remote the operator configured for backend. The empty value means the
// server's default.
func allowedBackendContext(backend, value string) bool {
	if value == "" {
		return true
	}
	switch backend {
	case "libvirt":
		if value == config.LibvirtURI() {
			return true
		}
	case "incus":
		if value == config.IncusRemote() {
			return true
		}
	case "talos": // no default of its own: only configured hosts
	default:
		return false
	}
	for _, c := range config.Contexts() {
		if c.Backend == backend && c.Context != "" && c.Context == value {
			return true
		}
	}
	return false
}
