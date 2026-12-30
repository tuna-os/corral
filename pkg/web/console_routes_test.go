package web

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

// consoleRoutes are all routes that reach into a guest: its screen, its
// terminal, its files and its devices. For a desktop of a VDI pool, each one must
// ask the broker first (vdiConsoleGate). The paths are for the tests below, which
// send them without what the handler needs: 400 then means that the gate let the
// request through.
var consoleRoutes = map[string][]string{
	"GET /api/vnc/{ns}/{name}":     {"/api/vnc/vdi/"},
	"GET /api/tty/{ns}/{name}":     {"/api/tty/vdi/"},
	"GET /api/rdp/{ns}/{name}":     {"/api/rdp/vdi/", "/api/rdp/vdi/%s?rdcleanpath=1"},
	"GET /api/usb/{ns}/{name}":     {"/api/usb/vdi/"},
	"GET /api/folder/{ns}/{name}":  {"/api/folder/vdi/"},
	"POST /api/files/{ns}/{name}":  {"/api/files/vdi/"},
	"GET /api/printer/{ns}/{name}": {"/api/printer/vdi/"},
}

// notConsoles are the other routes that name something in their path. Before you
// add one here, be sure that it gives nobody the screen, the input, the files or
// the devices of a guest.
var notConsoles = map[string][]string{
	"the broker decides in the handler (pkg/vdi/access_broker_test.go)": {
		"POST /api/vdi/pools/{kind}/{ns}/{pool}/claim",
		"GET /api/vdi/pools/{kind}/{ns}/{pool}/settings",
		"PUT /api/vdi/pools/{kind}/{ns}/{pool}/settings",
		"GET /api/vdi/pools/{kind}/{ns}/{pool}/size",
		"PUT /api/vdi/pools/{kind}/{ns}/{pool}/size",
		"GET /api/vdi/pools/{kind}/{ns}/{pool}/image",
		"POST /api/vdi/pools/{kind}/{ns}/{pool}/image",
		"GET /api/vdi/desktops/{kind}/{ns}/{member}",
		"POST /api/vdi/desktops/{kind}/{ns}/{member}/start",
		"POST /api/vdi/desktops/{kind}/{ns}/{member}/update",
		"POST /api/vdi/desktops/{kind}/{ns}/{member}/release",
		"GET /api/vdi/desktops/{kind}/{ns}/{member}/connect",
		"GET /api/vdi/desktops/{kind}/{ns}/{member}/idle",
		"POST /api/vdi/desktops/{kind}/{ns}/{member}/idle",
	},
	"only a page, which then opens /api/vnc": {"GET /console/{ns}/{name}"},
	"a disk, for admins only (requireAdmin)": {"GET /api/vms/{ns}/{name}/export"},
	"facts about a guest, for everybody who may read": {
		"GET /api/vms/{ns}/{name}",
		"GET /api/vms/{ns}/{name}/events",
		"GET /api/vms/{ns}/{name}/gpus",
		"GET /api/vms/{ns}/{name}/guestinfo", // without names, where the desktop signs its person in
		"GET /api/vms/{ns}/{name}/metrics",
		"GET /api/vms/{ns}/{name}/metrics/history",
		"GET /api/vms/{ns}/{name}/powerschedule",
		"GET /api/vms/{ns}/{name}/rdp",
		"GET /api/vms/{ns}/{name}/rules",
		"GET /api/vms/{ns}/{name}/snapschedule",
		"GET /api/vms/{ns}/{name}/snapshots",
		"GET /api/vms/{ns}/{name}/usb",
	},
	"a change, for admins only (adminGate)": {
		"DELETE /api/cts/{ns}/{name}",
		"DELETE /api/datavolumes/{ns}/{name}",
		"DELETE /api/vms/{ns}/{name}",
		"DELETE /api/vms/{ns}/{name}/gpus/{gpu}",
		"DELETE /api/vms/{ns}/{name}/powerschedule",
		"DELETE /api/vms/{ns}/{name}/snapschedule",
		"DELETE /api/vms/{ns}/{name}/snapshots/{snap}",
		"DELETE /api/vms/{ns}/{name}/volumes/{vol}",
		"POST /api/cts/{ns}/{name}/{action}",
		"POST /api/vms/{ns}/{name}/bootc/rebuild",
		"POST /api/vms/{ns}/{name}/clone",
		"POST /api/vms/{ns}/{name}/expand",
		"POST /api/vms/{ns}/{name}/gpus",
		"POST /api/vms/{ns}/{name}/migrate",
		"POST /api/vms/{ns}/{name}/nics",
		"POST /api/vms/{ns}/{name}/options",
		"POST /api/vms/{ns}/{name}/powerschedule",
		"POST /api/vms/{ns}/{name}/scale",
		"POST /api/vms/{ns}/{name}/snapschedule",
		"POST /api/vms/{ns}/{name}/snapshots",
		"POST /api/vms/{ns}/{name}/snapshots/{snap}/restore",
		"POST /api/vms/{ns}/{name}/tags",
		"POST /api/vms/{ns}/{name}/template",
		"POST /api/vms/{ns}/{name}/volumes",
		"POST /api/vms/{ns}/{name}/{action}",
		"PUT /api/cts/{ns}/{name}/scale",
		"PUT /api/vms/{ns}/{name}/usb",
	},
	"a VM of the desktop app on the person's own computer (desktopOnly)": {
		"DELETE /api/local/folders/remote/{id}",
		"DELETE /api/local/usb/remote/{id}",
		"DELETE /api/local/vms/{name}/usb/{id}",
		"GET /api/local/vms/{name}/clipboard",
		"GET /api/local/vms/{name}/display",
		"GET /api/local/vms/{name}/hardware",
		"GET /api/local/vms/{name}/logs",
		"GET /api/local/vms/{name}/screenshot",
		"GET /api/local/vms/{name}/stats",
		"POST /api/local/vms/{name}/clone",
		"POST /api/local/vms/{name}/disk",
		"POST /api/local/vms/{name}/files",
		"POST /api/local/vms/{name}/power/{action}",
		"POST /api/local/vms/{name}/rename",
		"POST /api/local/vms/{name}/usb",
		"PUT /api/local/vms/{name}/clipboard",
		"PUT /api/local/vms/{name}/hardware",
	},
	"not about a guest": {
		"DELETE /api/plugins/{name}",
		"DELETE /api/sources/{name}",
		"GET /api/nodes/{name}/metrics/history",
		"GET /api/plugins/{plugin}/ui/{id}",
		"GET /api/tasks/{id}",
		"POST /api/hostpower/{plugin}/{action}",
		"POST /api/plugins/{name}/install",
	},
}

// registeredRoutes reads the pattern of each route from the source, because a
// ServeMux does not list them.
func registeredRoutes(t *testing.T) (patterns []string) {
	t.Helper()
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc" {
				return true
			}
			text, ok := call.Args[0].(*ast.BasicLit)
			if !ok || text.Kind != token.STRING {
				t.Errorf("%s: write the pattern of a route as a text, so that this test can read it", fset.Position(call.Pos()))
				return true
			}
			pattern, err := strconv.Unquote(text.Value)
			if err != nil {
				t.Fatal(err)
			}
			patterns = append(patterns, pattern)
			ast.Inspect(call.Args[1], func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && (id.Name == "consoleWebSocket" || id.Name == "websocket") && consoleRoutes[pattern] == nil {
					t.Errorf("%s: %q opens a WebSocket and is not in consoleRoutes", fset.Position(call.Pos()), pattern)
				}
				return true
			})
			return true
		})
	}
	return patterns
}

// A new route that names something must be on one of the two lists, so nobody can
// forget that a console needs the gate.
func TestConsoleRoutes_AllAreKnown(t *testing.T) {
	known := map[string]bool{}
	for pattern := range consoleRoutes {
		known[pattern] = false
	}
	for _, patterns := range notConsoles {
		for _, pattern := range patterns {
			if _, twice := known[pattern]; twice {
				t.Errorf("%s is on the lists twice", pattern)
			}
			known[pattern] = false
		}
	}
	routes := registeredRoutes(t)
	if len(routes) < 80 {
		t.Fatalf("found only %d routes", len(routes))
	}
	for _, pattern := range routes {
		if _, ok := known[pattern]; ok {
			known[pattern] = true
		} else if strings.Contains(pattern, "{") {
			t.Errorf("%q is a new route. If it reaches into a guest, wrap it in requireConsole(vdiConsoleGate(...)) and add it to consoleRoutes. If not, add it to notConsoles.", pattern)
		}
	}
	for pattern, found := range known {
		if !found {
			t.Errorf("%q is on a list and not a route", pattern)
		}
	}
}

// ask sends a request to each console route of member and wants this answer.
func (f *vdiFixture) wantConsoles(t *testing.T, what, login, member string, peer bool, want int) {
	t.Helper()
	header := http.Header{}
	if peer {
		header.Set("Authorization", "Bearer peer-secret")
	}
	for pattern, paths := range consoleRoutes {
		method, _, _ := strings.Cut(pattern, " ")
		for _, path := range paths {
			if strings.Contains(path, "%s") {
				path = strings.Replace(path, "%s", member, 1)
			} else {
				path += member
			}
			if got := f.do(t, method, path, login, header, nil); got != want {
				t.Errorf("%s: %s %s = HTTP %d, want %d", what, method, path, got, want)
			}
		}
	}
}

func TestConsoleRoutes_AskThePool(t *testing.T) {
	const alice, bob, root = "alice@example.com", "bob@example.com", "root@example.com"
	const through = http.StatusBadRequest // the handler wants more than the test sends
	t.Setenv("CORRAL_USB", "1")
	t.Setenv("CORRAL_PEER_TOKEN", "peer-secret")
	f := newVDIFixture(t)
	lab := vdi.PoolRef{Kind: vdi.PoolKindCT, Namespace: "vdi", Name: "lab"}
	f.cluster.AddPool(lab, vdi.PoolModeEphemeral, 1)
	f.claim(t, alice)
	if code := f.do(t, "POST", "/api/vdi/pools/ct/vdi/lab/claim", alice, nil, nil); code != 200 {
		t.Fatalf("claim of a CT: HTTP %d", code)
	}

	for _, tc := range []struct {
		pool   vdi.PoolRef
		member string
	}{{deskPool, "desk-1"}, {lab, "lab-1"}} {
		m := tc.member
		f.wantConsoles(t, "no rule, the holder", alice, m, false, through)
		f.wantConsoles(t, "no rule, somebody else", bob, m, false, 403)
		f.wantConsoles(t, "no rule, another server", "", m, true, through)

		f.cluster.SetAccess(tc.pool, vdi.PoolAccess{Allow: []string{alice}})
		f.wantConsoles(t, "the holder is on the list", alice, m, false, through)
		f.wantConsoles(t, "an admin", root, m, false, through)
		f.wantConsoles(t, "somebody else", bob, m, false, 403)
		f.wantConsoles(t, "another server", "", m, true, 403)

		f.cluster.SetAccess(tc.pool, vdi.PoolAccess{Allow: []string{bob}})
		f.wantConsoles(t, "the holder left the list", alice, m, false, 403)
		f.wantConsoles(t, "on the list, without the desktop", bob, m, false, 403)
		f.wantConsoles(t, "an admin, the holder left", root, m, false, through)

		f.cluster.FailAccess(tc.pool, vdi.ErrPoolSettings)
		f.wantConsoles(t, "unreadable settings, the holder", alice, m, false, 403)
		f.wantConsoles(t, "unreadable settings, an admin", root, m, false, through)
		f.wantConsoles(t, "unreadable settings, another server", "", m, true, 403)
	}

	t.Setenv("CORRAL_ADMINS", "")
	var err error
	if vdiBroker, err = newVDIBroker(); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"desk-1", "desk-2", "lab-1"} { // nobody has desk-2
		f.wantConsoles(t, "a server without admins", alice, m, false, http.StatusConflict)
	}
	f.wantConsoles(t, "a server without admins, a VM of no pool", alice, "some-vm", false, through)
	f.cluster.SetAccess(deskPool, vdi.PoolAccess{})
	f.wantConsoles(t, "a server without admins, no rule", alice, "desk-1", false, through)
}

// A claim says who has a desktop in the cluster of the broker. The dashboard puts
// the name of that cluster in the address when Corral has it configured, and
// another name must not open a desktop of the same name somewhere else.
func TestConsoleRoutes_ClusterInTheAddress(t *testing.T) {
	const alice, bob = "alice@example.com", "bob@example.com"
	for _, tc := range []struct{ what, configured, current string }{
		{"a configured cluster", "ours", "elsewhere"},
		{"the current one of kubectl", "", "ours"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Setenv("CORRAL_USB", "1")
			t.Setenv("CORRAL_KUBE_CONTEXT", tc.configured)
			f := newVDIFixture(t)
			f.Runner.AddResponse("kubectl config current-context", tc.current+"\n", nil)
			// This cluster has no rules either: see newVDIFixture.
			f.Runner.AddPrefixResponse("kubectl --context=ours get vm --ignore-not-found", "", nil)
			f.Runner.AddPrefixResponse("kubectl --context=ours get configmap corral-vdi-pool-", "", nil)
			f.Runner.AddPrefixResponse("kubectl --context=ours get lease -n vdi", `{"items":[]}`, nil)
			f.Runner.AddPrefixResponse("kubectl --context=ours get vm -n vdi -o json -l corral.dev/vdi-pool=", `{"items":[]}`, nil)
			f.Runner.AddPrefixResponse("kubectl --context=ours get pods -n vdi", "", nil)
			f.claim(t, alice)
			for pattern, paths := range consoleRoutes {
				method, _, _ := strings.Cut(pattern, " ")
				path := strings.Replace(paths[0], "%s", "", 1) + "desk-1"
				for _, ask := range []struct {
					login, query string
					want         int
				}{
					{alice, "", http.StatusBadRequest}, // the handler wants more than the test sends
					{alice, "?context=ours", http.StatusBadRequest},
					{alice, "?context=elsewhere", http.StatusForbidden},
					{bob, "?context=ours", http.StatusForbidden},
					{"", "?context=ours", http.StatusForbidden},
				} {
					if got := f.do(t, method, path+ask.query, ask.login, nil, nil); got != ask.want {
						t.Errorf("%q: %s %s%s = HTTP %d, want %d", ask.login, method, path, ask.query, got, ask.want)
					}
				}
			}
		})
	}
}

// The desktop app of a person has its own VMs only.
func TestConsoleRoutes_LocalOnesAreOff(t *testing.T) {
	f := newVDIFixture(t)
	f.claim(t, "alice@example.com")
	for what, patterns := range notConsoles {
		if !strings.Contains(what, "desktopOnly") {
			continue
		}
		for _, pattern := range slices.Sorted(slices.Values(patterns)) {
			method, path, _ := strings.Cut(pattern, " ")
			path = strings.NewReplacer("{name}", "desk-1", "{id}", "1", "{action}", "stop").Replace(path)
			if code := f.do(t, method, path, "root@example.com", nil, nil); code < 400 {
				t.Errorf("%s = HTTP %d in corral web", pattern, code)
			}
		}
	}
}
