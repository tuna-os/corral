package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/vdi"
)

// The VDI self-service broker API (#227, ADR-0013). It is off unless
// CORRAL_VDI_BROKER is set. Every route resolves the caller through
// vdiRoute, and the broker authorizes each desktop operation against the
// desktop's claim holder. That is why adminGate lets non-admin POSTs under
// /api/vdi/ through (selfServiceMutation): a route added here must
// authorize itself.

// vdiCluster is the broker's cluster seam; tests install vditest.Cluster.
var vdiCluster = vdi.KubeCluster()

// vdiBroker is the broker routes serves; nil when the broker is off.
var vdiBroker *vdi.Broker

// vdiReclaimInterval is how often the broker applies its reclaim policy.
const vdiReclaimInterval = 30 * time.Second

// vdiNow is the clock of the broker and of what it knows about consoles.
var vdiNow = time.Now

// vdiIdleTimes returns the idle time of each pool in a namespace that has one
// (#957). Nil: no pool has one.
var vdiIdleTimes vdi.IdleTimes = vdi.PoolIdleTimes

// vdiPoolGrace returns the grace time of a pool that has its own (#1058). Nil:
// no pool has one.
var vdiPoolGrace = vdi.PoolGrace

// newVDIBroker builds the broker from the environment:
//
//	CORRAL_VDI_BROKER            1/true/yes turns the broker on
//	CORRAL_VDI_NAMESPACES        namespaces whose pools it serves (default: corral's default namespace)
//	CORRAL_VDI_DISCONNECT_GRACE  end a session this long after the last console closes (default: 8h for an ephemeral desktop, never for a persistent one; 0 disables; a pool can have its own)
//	CORRAL_VDI_MAX_SESSION       end a session this old, connected or not (default 0: no ceiling)
func newVDIBroker() (*vdi.Broker, error) {
	if !envEnabled("CORRAL_VDI_BROKER") {
		return nil, nil
	}
	namespaces := strings.FieldsFunc(os.Getenv("CORRAL_VDI_NAMESPACES"), func(r rune) bool { return r == ',' || r == ' ' })
	if len(namespaces) == 0 {
		namespaces = []string{kubevirt.DefaultNamespace}
	}
	const graceKey = "CORRAL_VDI_DISCONNECT_GRACE"
	grace, err := envDuration(graceKey, vdi.DefaultDisconnectGrace)
	if err != nil {
		return nil, err
	}
	maxSession, err := envDuration("CORRAL_VDI_MAX_SESSION", 0)
	if err != nil {
		return nil, err
	}
	return vdi.NewBroker(vdiCluster, vdi.BrokerConfig{
		Namespaces: namespaces, Audit: auditVDI, DisconnectGrace: grace, MaxSession: maxSession,
		EveryoneAdmin: len(adminLogins()) == 0, IdleTimes: vdiIdleTimes, PoolGrace: vdiPoolGrace, Now: vdiNow,
		PersistentRuns: strings.TrimSpace(os.Getenv(graceKey)) == "",
	}), nil
}

// envDuration parses a Go duration ("15m", "8h", "0") from key, or returns
// def when key is unset.
func envDuration(key string, def time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s=%q: want a non-negative duration such as 15m or 8h", key, raw)
	}
	return d, nil
}

// startVDIReclaim runs the broker's reclaim policy until ctx ends.
func startVDIReclaim(ctx context.Context) {
	if b := vdiBroker; b != nil {
		go b.Run(ctx, vdiReclaimInterval, func(err error) {
			fmt.Fprintln(os.Stderr, "vdi reclaim:", err)
		})
	}
}

// vdiConsoleGate keeps the console of a claimed desktop to its holder and
// to admins (#229), and to the holder only while the pool lets them in (#960).
// Every route that reaches into a desktop has it: console_routes_test.go lists
// them, and fails for a route that is not on its list. A desktop that signs its person in without a password has
// more rules, see authorizeAccounts. Consoles of other VMs and CTs pass
// unchanged.
func vdiConsoleGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ns, name := r.PathValue("ns"), r.PathValue("name")
		signsIn, err := signsPersonIn(r, ns, name)
		if err == nil && signsIn {
			err = authorizeAccounts(r, ns, name)
		} else if b := vdiBroker; err == nil && b != nil {
			err = b.AuthorizeConsole(vdiActor(r), ns, name)
		}
		if err != nil {
			errResp(w, vdiStatus(err), err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func vdiActor(r *http.Request) vdi.Actor {
	login, _ := caller(r)
	return vdi.Actor{
		Identity: login, Admin: isAdmin(r), Email: gatewayEmail(r, login), Groups: callerGroups(r),
		Service: r.Header.Get("Corral-Service-Identity") != "",
	}
}

// signsPersonIn reports whether a VM signs its person in without a password.
// It asks the cluster of the request, so it does not depend on the broker.
// Other backends have no such desktops, and a peer has its own gate.
func signsPersonIn(r *http.Request, ns, name string) (bool, error) {
	switch ns {
	case localNS, "libvirt", "incus", "talos":
		return false, nil
	}
	if strings.HasPrefix(ns, "peer-") {
		return false, nil
	}
	mark, err := kubeClient(r, ns).VMAnnotation(name, vdi.AnnotationAccounts)
	return mark != "", err
}

// authorizeAccounts decides whether the caller may see a desktop that signs
// its person in: the holder and the admins, and only on a server that knows who
// they are. A peer is refused, because it may let everybody in.
func authorizeAccounts(r *http.Request, ns, name string) error {
	switch b := vdiBroker; {
	case r.Header.Get("Corral-Service-Identity") != "":
		return fmt.Errorf("%w: a desktop that signs its person in is not for another Corral server", vdi.ErrForbidden)
	case !authEnforced():
		return vdi.ErrAccountsNeedAdmins
	case b == nil || !brokersCluster(r):
		return vdi.ErrAccountsNeedBroker
	default:
		return b.AuthorizeAccounts(vdiActor(r), ns, name)
	}
}

// brokersCluster reports whether the request is for the cluster of the broker,
// whose claims say nothing about another one.
func brokersCluster(r *http.Request) bool {
	want, have := requestKubeContext(r), config.KubeContext()
	if want == have {
		return true
	}
	if want != "" && have != "" {
		return false
	}
	out, err := defaultRunner.Run("kubectl", "config", "current-context")
	return err == nil && strings.TrimSpace(string(out)) == want+have
}

// trackConsole reports a console session on a VDI desktop to the broker,
// for disconnect reclaim (#228). Consoles of other VMs are ignored.
func trackConsole(h websocket.Handler) websocket.Handler {
	return func(ws *websocket.Conn) {
		if b := vdiBroker; b != nil {
			defer openDesktopConsole(b, ws)()
		}
		h(ws)
	}
}

func envEnabled(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// auditVDI records broker decisions in the task log.
func auditVDI(e vdi.AuditEvent) {
	target := e.Target
	if e.Holder != "" {
		target += " (held by " + e.Holder + ")"
	}
	action := "vdi " + e.Action
	if e.Reason != "" {
		action += " (" + e.Reason + ")"
	}
	begin := taskBegin
	if e.Restricted {
		begin = privateTaskBegin
	}
	begin(e.Actor, action, target)(e.Err)
}

func registerVDIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/vdi/pools", vdiRoute(handleVDIPools))
	mux.HandleFunc("POST /api/vdi/pools/{kind}/{ns}/{pool}/claim", vdiRoute(handleVDIClaim))
	mux.HandleFunc("GET /api/vdi/pools/{kind}/{ns}/{pool}/settings", vdiRoute(handleVDIPoolForm))
	mux.HandleFunc("PUT /api/vdi/pools/{kind}/{ns}/{pool}/settings", vdiRoute(handleVDIPoolEdit))
	mux.HandleFunc("GET /api/vdi/pools/{kind}/{ns}/{pool}/size", vdiRoute(handleVDIPoolSize))
	mux.HandleFunc("PUT /api/vdi/pools/{kind}/{ns}/{pool}/size", vdiRoute(handleVDIPoolResize))
	mux.HandleFunc("GET /api/vdi/pools/{kind}/{ns}/{pool}/image", vdiRoute(handleVDIPoolImage))
	mux.HandleFunc("POST /api/vdi/pools/{kind}/{ns}/{pool}/image", vdiRoute(handleVDIPoolNewImage))
	mux.HandleFunc("GET /api/vdi/desktops", vdiRoute(handleVDIDesktops))
	mux.HandleFunc("GET /api/vdi/desktops/{kind}/{ns}/{member}", vdiRoute(handleVDIDesktop))
	mux.HandleFunc("POST /api/vdi/desktops/{kind}/{ns}/{member}/start", vdiRoute(handleVDIStart))
	mux.HandleFunc("POST /api/vdi/desktops/{kind}/{ns}/{member}/update", vdiRoute(handleVDIUpdate))
	mux.HandleFunc("POST /api/vdi/desktops/{kind}/{ns}/{member}/release", vdiRoute(handleVDIRelease))
	mux.HandleFunc("GET /api/vdi/desktops/{kind}/{ns}/{member}/connect", vdiRoute(handleVDIConnect))
	mux.HandleFunc("GET /api/vdi/desktops/{kind}/{ns}/{member}/idle", handleVDIIdle)
	mux.HandleFunc("POST /api/vdi/desktops/{kind}/{ns}/{member}/idle", vdiRoute(handleVDIActive))
}

type vdiHandler func(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor)

// vdiRoute resolves the caller of a VDI route. Only an end-user identity
// from the trusted identity headers may use the broker: an anonymous
// caller cannot hold a desktop, and a Corral peer's service identity is
// not a user.
func vdiRoute(h vdiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b := vdiBroker
		if b == nil {
			errResp(w, http.StatusNotFound, fmt.Errorf("the VDI broker is off (set CORRAL_VDI_BROKER=1)"))
			return
		}
		if r.Header.Get("Corral-Service-Identity") != "" {
			errResp(w, http.StatusForbidden, fmt.Errorf("a service identity cannot use VDI self-service"))
			return
		}
		a := vdiActor(r)
		if a.Identity == "" {
			errResp(w, http.StatusUnauthorized, vdi.ErrUnauthenticated)
			return
		}
		h(w, r, b, a)
	}
}

func vdiStatus(err error) int {
	switch {
	case errors.Is(err, vdi.ErrPoolEdit):
		return http.StatusBadRequest
	case errors.Is(err, vdi.ErrPoolChanged):
		return http.StatusPreconditionFailed
	case errors.Is(err, vdi.ErrUnauthenticated):
		return http.StatusUnauthorized
	case errors.Is(err, vdi.ErrForbidden), errors.Is(err, vdi.ErrNoAccess), errors.Is(err, vdi.ErrNotAdmin), errors.Is(err, vdi.ErrKeepsFiles):
		return http.StatusForbidden
	case errors.Is(err, vdi.ErrNotFound), errors.Is(err, vdi.ErrPoolNotFound):
		return http.StatusNotFound
	case errors.Is(err, vdi.ErrPoolExhausted), errors.Is(err, vdi.ErrPersistentCTPool), errors.Is(err, vdi.ErrPersistentPool), errors.Is(err, vdi.ErrImageRuns),
		errors.Is(err, vdi.ErrNotRunning), errors.Is(err, vdi.ErrClaimExpired), errors.Is(err, vdi.ErrUnreachable),
		errors.Is(err, vdi.ErrNoUpdate), errors.Is(err, vdi.ErrNeedsWipe), errors.Is(err, vdi.ErrNoTemplate), errors.Is(err, vdi.ErrReleasing), errors.Is(err, vdi.ErrStopping), errors.Is(err, vdi.ErrUpdating), errors.Is(err, vdi.ErrHomeBusy), errors.Is(err, vdi.ErrAccountsNeedAdmins),
		errors.Is(err, vdi.ErrAccountsNeedBroker), errors.Is(err, vdi.ErrAccessNeedsAdmins),
		errors.Is(err, vdi.ErrAccountsPersistent):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func memberRef(r *http.Request) vdi.MemberRef {
	return vdi.MemberRef{Kind: vdi.PoolKind(r.PathValue("kind")), Namespace: r.PathValue("ns"), Name: r.PathValue("member")}
}

func poolRef(r *http.Request) vdi.PoolRef {
	return vdi.PoolRef{Kind: vdi.PoolKind(r.PathValue("kind")), Namespace: r.PathValue("ns"), Name: r.PathValue("pool")}
}

// GET /api/vdi/pools/{kind}/{ns}/{pool}/settings — the settings of a VM pool,
// for admins only: they say who may use it.
func handleVDIPoolForm(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	form, err := b.PoolForm(a, poolRef(r))
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, form)
}

// PUT /api/vdi/pools/{kind}/{ns}/{pool}/settings — change them. The body is what
// GET answered, with the changes. 412 when somebody else changed them meanwhile.
func handleVDIPoolEdit(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	var form vdi.PoolEdit
	if !readForm(w, r, &form) {
		return
	}
	done, err := b.EditPool(a, poolRef(r), form)
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, done)
}

// readForm reads a form into to, or answers that it cannot.
func readForm(w http.ResponseWriter, r *http.Request, to any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields() // a setting that nobody keeps must not look saved
	if err := d.Decode(to); err != nil {
		errResp(w, http.StatusBadRequest, fmt.Errorf("%w: %w", vdi.ErrPoolEdit, err))
		return false
	}
	return true
}

// GET /api/vdi/pools/{kind}/{ns}/{pool}/size — whether a VM pool follows the
// demand, and between which numbers. For admins.
func handleVDIPoolSize(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	form, err := b.PoolSize(a, poolRef(r))
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, form)
}

// PUT /api/vdi/pools/{kind}/{ns}/{pool}/size — change that. The broker makes and
// deletes the desktops after the answer.
func handleVDIPoolResize(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	var form vdi.PoolSize
	if !readForm(w, r, &form) {
		return
	}
	done, err := b.SizePool(a, poolRef(r), form)
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, done)
}

// GET /api/vdi/pools — the pools that the caller may use, with free counts.
func handleVDIPools(w http.ResponseWriter, _ *http.Request, b *vdi.Broker, a vdi.Actor) {
	pools, err := b.Pools(a)
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	if pools == nil {
		pools = []vdi.PoolStatus{}
	}
	for i := range pools {
		pools[i] = pools[i].ForActor(a)
	}
	jsonResp(w, http.StatusOK, pools)
}

// POST /api/vdi/pools/{kind}/{ns}/{pool}/claim — claim a desktop for the
// caller. A retry returns the desktop the caller already holds. A desktop
// that failed to start is still returned, with startError set. When the pool
// makes a desktop for them, the answer is 409 with making: they claim again after
// retryAfter seconds. It is an error so that a client that does not know it shows
// the text and does not take it for a desktop.
func handleVDIClaim(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	d, err := b.Claim(a, poolRef(r))
	if making := new(vdi.MakingError); errors.As(err, &making) {
		seconds := int(vdi.MakingRetry / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		jsonResp(w, http.StatusConflict, map[string]any{"error": making.Error(), "making": true, "retryAfter": seconds, "failing": making.NextTry != nil})
		return
	}
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, d)
}

// GET /api/vdi/desktops[?all=1] — the caller's desktops; all=1 lists every
// user's (admin only).
func handleVDIDesktops(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	ds, err := b.Desktops(a, r.URL.Query().Get("all") == "1")
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, ds)
}

// GET /api/vdi/desktops/{kind}/{ns}/{member} — inspect one desktop.
func handleVDIDesktop(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	d, err := b.Desktop(a, memberRef(r))
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, d)
}

// POST /api/vdi/desktops/{kind}/{ns}/{member}/start — start a desktop,
// e.g. after a failed start at claim time.
func handleVDIStart(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	d, err := b.Start(a, memberRef(r))
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, d)
}

// POST /api/vdi/desktops/{kind}/{ns}/{member}/update — the owner agrees that
// the update that waits may restart the desktop now.
func handleVDIUpdate(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	d, err := b.Update(a, memberRef(r))
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, d)
}

// POST /api/vdi/desktops/{kind}/{ns}/{member}/release — end the claim.
// Authorization is synchronous; the release itself runs as a task (an
// ephemeral member is recreated, which takes minutes). 202 {"task": id}.
// A persistent desktop has the files of its person. Only an admin can release it,
// and must say ?files=delete: the desktop is then made again, too.
func handleVDIRelease(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	ref := memberRef(r)
	begin := b.BeginRelease
	if r.URL.Query().Get("files") == "delete" {
		begin = b.BeginWipe
	}
	release, err := begin(a, ref)
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	id := fmt.Sprintf("vdi-release-%s-%s-%d", ref.Namespace, ref.Name, time.Now().UnixNano())
	task := tasks.start(r.Context(), id)
	go func() { task.finish(release()) }()
	jsonResp(w, http.StatusAccepted, map[string]string{"task": id, "desktop": ref.ID()})
}

// vdiRDPProbe asks the guest for RDP the way GET /api/vms/{ns}/{name}/rdp
// does: TCP 3389 on its address, from this server.
func vdiRDPProbe(c vdi.MemberClaim) (string, error) {
	info, ok := vmiIndex(defaultRunner)[c.Member.Namespace+"/"+c.Member.Name]
	if !ok || info.IP == "" {
		return "", fmt.Errorf("the VM has no guest address yet")
	}
	addr := net.JoinHostPort(info.IP, "3389")
	conn, err := rdpDial(addr)
	if err != nil {
		return "", fmt.Errorf("TCP 3389 did not answer at %s", addr)
	}
	_ = conn.Close()
	return addr, nil
}

// GET /api/vdi/desktops/{kind}/{ns}/{member}/connect — the console to open
// for a desktop (holder or admin): the chosen protocol and its route, the
// fallbacks in order, and why other protocols were skipped. 409 tells the
// caller what to do first: start the desktop, or claim it again.
func handleVDIConnect(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	t, err := b.Connect(a, memberRef(r), ruledRDPProbe(r))
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	jsonResp(w, http.StatusOK, t)
}

// GET /api/vdi/desktops/{kind}/{ns}/{member}/idle — when the consoles of the
// desktop close because nobody uses it. A page asks this about every console that
// it opens, so a guest that is no desktop of this broker is no error: the answer
// is then {"desktop": false}.
func handleVDIIdle(w http.ResponseWriter, r *http.Request) {
	if vdiBroker == nil || vdiActor(r).Identity == "" || !canMeasure(r) {
		jsonResp(w, http.StatusOK, vdi.IdleStatus{})
		return
	}
	vdiRoute(answerIdle((*vdi.Broker).Idle))(w, r)
}

// POST says that somebody is at the page, which cancels the notice.
func handleVDIActive(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	answerIdle((*vdi.Broker).Active)(w, r, b, a)
}

func answerIdle(ask func(*vdi.Broker, vdi.Actor, vdi.MemberRef) (vdi.IdleStatus, error)) vdiHandler {
	return func(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
		s, err := ask(b, a, memberRef(r))
		if err != nil {
			errResp(w, vdiStatus(err), err)
			return
		}
		jsonResp(w, http.StatusOK, s)
	}
}
