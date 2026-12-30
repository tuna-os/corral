package demo

// Desktop pools for the demo, so that the Desktops page of the dashboard has
// something to show: pools, claims, and updates that wait.
//
// The real broker (pkg/vdi) runs against this fake cluster. It keeps a claim in
// a Lease, so the demo keeps Leases. Nothing here updates anything: the parts
// that a program such as bootc-vdi does are simulated by timers, see advance.

import (
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/vdi"
)

const (
	poolLabel     = "corral.dev/vdi-pool"
	memberLabel   = "corral.dev/vdi-member"
	reservedLabel = "corral.dev/vdi-reserved"
	assignedMark  = "corral.dev/vdi-assigned-to"
	readyMark     = "corral.dev/vdi-update-ready"
	nowMark       = "corral.dev/vdi-update-now"
	releaseMark   = "corral.dev/vdi-release"
	stoppedMark   = "corral.dev/vdi-stopped-at"

	poolNS = "corral-vms"

	// officeTemplate is what the desktops of the pool "office" are clones of. An
	// admin who takes one back gets a new clone.
	officeTemplate = "office-golden"

	// labTemplate is the same for the ephemeral pool "lab". There is a newer one, too.
	labTemplate = "lab-golden"

	// trySuffix ends the name of the VM that tries a template.
	trySuffix = "-try"

	// restartTime is how long a desktop takes to update after a yes, and
	// awayTime how long the updates that run without anybody take.
	restartTime = 15 * time.Second
	awayTime    = 90 * time.Second
)

type demoLease struct {
	Labels, Annotations map[string]string
	Holder              string
	Acquired, Renewed   string
	Seconds             int
	Version             int
}

type demoDesks struct {
	leases map[string]*demoLease
	config map[string]*demoConfig // the settings of the pools, by name
	since  time.Time              // of the first question about desktops
	yes    map[string]time.Time
	now    func() time.Time
}

// EnableDesktopPools adds two pools of desktops to the demo cluster that Enable
// returned as r. The viewer holds one of them, with an update that waits, and
// another person's desktop updates while nobody uses it. The caller turns the
// VDI broker on.
func EnableDesktopPools(r shell.Runner, viewer, other string) {
	d, ok := r.(*demoCluster)
	if !ok {
		return
	}
	d.addDesktopPools(viewer, other)
	vdi.SetRunner(d)
}

func (d *demoCluster) addDesktopPools(viewer, other string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.desks != nil {
		return
	}
	d.desks = &demoDesks{leases: map[string]*demoLease{}, config: map[string]*demoConfig{"corral-vdi-pool-office": {
		Labels: map[string]string{poolLabel: "office"}, Version: 1,
		Data: map[string]string{"spec": `{"version":1,"source":{"from":"` + officeTemplate + `","mode":"persistent"}}`},
	}}, yes: map[string]time.Time{}, now: time.Now}
	add := func(name, pool, status, holder string) {
		v := &demoVM{Name: name, NS: poolNS, Status: status, CPU: 2, Mem: "4Gi", Pool: pool, Bootc: true,
			Labels: map[string]string{poolLabel: pool}, Annotations: map[string]string{}}
		if status == "Running" {
			v.Node, v.IP, v.Load = "corral-"+strconv.Itoa(1+len(d.vms)%3), "10.42.9."+strconv.Itoa(10+len(d.vms)), 180
		}
		if holder != "" {
			v.Annotations[assignedMark] = holder
		}
		d.vms = append(d.vms, v)
	}
	d.vms = append(d.vms, &demoVM{Name: officeTemplate, NS: poolNS, Status: "Stopped", CPU: 2, Mem: "4Gi", Bootc: true})
	add("office-1", "office", "Running", viewer)
	add("office-2", "office", "Running", other)
	add("office-3", "office", "Stopped", "")
	for _, name := range []string{labTemplate, labTemplate + "-2"} {
		d.vms = append(d.vms, &demoVM{Name: name, NS: poolNS, Status: "Stopped", CPU: 2, Mem: "4Gi", Bootc: true})
	}
	for i, status := range []string{"Stopped", "Stopped", "Running"} {
		add("lab-"+strconv.Itoa(i+1), "lab", status, "")
		v := d.vms[len(d.vms)-1]
		v.Labels["corral.dev/vdi-mode"], v.Annotations["corral.dev/vdi-golden"] = vdi.PoolModeEphemeral, labTemplate
	}

	stamp := d.desks.stamp()
	claim := func(member, pool, holder string, marks map[string]string) {
		d.desks.leases["corral-vdi-"+member] = &demoLease{
			Labels: map[string]string{poolLabel: pool, memberLabel: member}, Annotations: marks,
			Holder: holder, Acquired: stamp, Renewed: stamp, Seconds: 3600, Version: 1,
		}
	}
	claim("office-1", "office", viewer, map[string]string{readyMark: "v2"})
	claim("office-2", "office", other, map[string]string{})
	// A free desktop that the update program holds for a while.
	d.desks.leases["corral-vdi-lab-3"] = &demoLease{
		Labels: map[string]string{poolLabel: "lab", reservedLabel: "lab-3"}, Annotations: map[string]string{},
		Holder: "bootc-vdi", Acquired: stamp, Renewed: stamp, Seconds: 3600, Version: 1,
	}
}

func (k *demoDesks) stamp() string { return k.now().UTC().Format("2006-01-02T15:04:05.000000Z07:00") }

// advance does what time does: the updates that run come to their end.
func (d *demoCluster) advance() {
	k := d.desks
	now := k.now()
	if k.since.IsZero() {
		k.since = now
		if l := k.leases["corral-vdi-office-2"]; l != nil {
			l.Annotations[releaseMark] = now.Add(awayTime).UTC().Format(time.RFC3339Nano) + " bootc-vdi update"
		}
	}
	for name, l := range k.leases {
		if l.Labels[reservedLabel] == "" { // Corral looks whether it was the last to write its own
			l.Renewed = k.stamp()
		}
		accepted := l.Annotations[readyMark] != "" && l.Annotations[nowMark] == l.Annotations[readyMark]
		switch {
		case !accepted:
			delete(k.yes, name)
		case k.yes[name].IsZero():
			k.yes[name] = now
		case now.Sub(k.yes[name]) >= restartTime:
			delete(l.Annotations, readyMark)
			delete(l.Annotations, nowMark)
			delete(k.yes, name)
			l.Version++
		}
	}
	if now.Sub(k.since) < awayTime {
		return
	}
	if l := k.leases["corral-vdi-office-2"]; l != nil && strings.HasSuffix(l.Annotations[releaseMark], " bootc-vdi update") {
		delete(l.Annotations, releaseMark)
		l.Annotations[stoppedMark] = now.UTC().Format(time.RFC3339Nano)
		l.Version++
		if v := d.find("office-2", poolNS); v != nil {
			v.Status = "Stopped"
		}
	}
	if l := k.leases["corral-vdi-lab-3"]; l != nil && l.Labels[reservedLabel] != "" {
		delete(k.leases, "corral-vdi-lab-3")
		if v := d.find("lab-3", poolNS); v != nil {
			v.Status = "Stopped"
		}
	}
}

func (l *demoLease) object(name string) map[string]any {
	return map[string]any{
		"apiVersion": "coordination.k8s.io/v1", "kind": "Lease",
		"metadata": map[string]any{"name": name, "namespace": poolNS, "resourceVersion": strconv.Itoa(l.Version), "labels": l.Labels, "annotations": l.Annotations},
		"spec":     map[string]any{"holderIdentity": l.Holder, "acquireTime": l.Acquired, "renewTime": l.Renewed, "leaseDurationSeconds": l.Seconds},
	}
}

func (k *demoDesks) sortedNames(label string) []string {
	var names []string
	for name, l := range k.leases {
		if l.Labels[label] != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// desktopCommand answers the kubectl commands of the VDI broker. handled is
// false for every other command.
func (d *demoCluster) desktopCommand(stdin string, args []string) (out []byte, handled bool, err error) {
	if d.desks == nil || len(args) < 2 {
		return nil, false, nil
	}
	verb, kind := args[0], args[1]
	selector := flagValue(args, "-l")
	switch {
	case verb == "get" && kind == "vm" && strings.HasPrefix(selector, poolLabel):
		d.advance()
		return d.poolVMsJSON(selector), true, nil
	case verb == "get" && kind == "vm" && len(args) > 2 && strings.Contains(strings.Join(args, " "), "--ignore-not-found") && d.find(args[2], flagValue(args, "-n")) == nil:
		return []byte{}, true, nil
	case verb == "get" && kind == "vm" && flagValue(args, "-o") == "name":
		var b strings.Builder
		for _, v := range d.vms {
			if v.NS == flagValue(args, "-n") {
				b.WriteString("virtualmachine.kubevirt.io/" + v.Name + "\n")
			}
		}
		return []byte(b.String()), true, nil
	case verb == "get" && kind == "vmi" && len(args) > 2 && strings.Contains(flagValue(args, "-o"), "AgentConnected"):
		if v := d.find(args[2], flagValue(args, "-n")); v != nil && v.Status == "Running" {
			return []byte("Running/True"), true, nil
		}
		return []byte{}, true, nil
	case verb == "get" && kind == "lease" && (strings.HasPrefix(selector, memberLabel) || strings.HasPrefix(selector, poolLabel)):
		d.advance()
		items := []any{}
		_, pool, _ := strings.Cut(selector, poolLabel+"=")
		for _, name := range d.desks.sortedNames(memberLabel) {
			if pool != "" && d.desks.leases[name].Labels[poolLabel] != pool {
				continue
			}
			items = append(items, d.desks.leases[name].object(name))
		}
		b, err := json.Marshal(map[string]any{"items": items})
		return b, true, err
	case verb == "get" && kind == "lease" && strings.HasPrefix(selector, reservedLabel):
		d.advance()
		var b strings.Builder
		for _, name := range d.desks.sortedNames(reservedLabel) {
			b.WriteString(d.desks.leases[name].Labels[reservedLabel] + "\n")
		}
		return []byte(b.String()), true, nil
	case verb == "get" && kind == "lease" && len(args) > 2:
		d.advance()
		l := d.desks.leases[args[2]]
		if l == nil {
			if strings.Contains(strings.Join(args, " "), "--ignore-not-found") {
				return []byte{}, true, nil
			}
			msg := `Error from server (NotFound): leases.coordination.k8s.io "` + args[2] + `" not found`
			return []byte(msg), true, errors.New(msg)
		}
		b, err := json.Marshal(l.object(args[2]))
		return b, true, err
	case verb == "apply" && strings.Contains(stdin, `"VirtualMachineClone"`):
		return d.cloneDesktop(stdin)
	case kind == "configmap" && (verb == "get" || verb == "patch") && len(args) > 2,
		verb == "create" && kind == "-f" && strings.Contains(stdin, `"ConfigMap"`):
		return d.desks.configCommand(verb, selector, stdin, args)
	case (verb == "create" || verb == "replace") && kind == "-f" && strings.Contains(stdin, `"Lease"`):
		return d.writeLease(verb, stdin)
	case verb == "delete" && kind == "--raw" && len(args) > 2 && strings.Contains(args[2], "/leases/"):
		delete(d.desks.leases, args[2][strings.LastIndex(args[2], "/")+1:])
		return []byte{}, true, nil
	case (verb == "label" || verb == "annotate") && kind == "vm" && len(args) > 2:
		v := d.find(args[2], flagValue(args, "-n"))
		if v == nil || v.Pool == "" && !strings.HasSuffix(v.Name, trySuffix) {
			return nil, false, nil
		}
		marks := v.Labels
		if verb == "annotate" {
			marks = v.Annotations
		}
		for _, a := range args[3:] {
			if key, value, ok := strings.Cut(a, "="); ok && strings.HasPrefix(key, "corral.dev/") {
				marks[key] = value
			} else if key, ok := strings.CutSuffix(a, "-"); ok && strings.HasPrefix(key, "corral.dev/") {
				delete(marks, key)
			}
		}
		return []byte{}, true, nil
	}
	return nil, false, nil
}

// cloneDesktop makes a desktop again, at once.
func (d *demoCluster) cloneDesktop(manifest string) ([]byte, bool, error) {
	var clone struct {
		Spec struct {
			Source, Target struct{ Name string }
		}
	}
	if err := json.Unmarshal([]byte(manifest), &clone); err != nil {
		return nil, true, err
	}
	name, from := clone.Spec.Target.Name, d.find(clone.Spec.Source.Name, poolNS)
	pool, _, ok := strings.Cut(name, "-")
	if from == nil || !ok || d.find(name, poolNS) != nil {
		return nil, false, nil
	}
	if strings.HasSuffix(name, trySuffix) { // the VM that tries a template is in no pool
		pool = ""
	}
	d.vms = append(d.vms, &demoVM{Name: name, NS: poolNS, Status: "Stopped", CPU: from.CPU, Mem: from.Mem, Bootc: from.Bootc, Pool: pool,
		Labels: map[string]string{}, Annotations: map[string]string{}})
	return []byte{}, true, nil
}

// poolVMsJSON lists the desktops of every pool, or of the pool that selector
// names.
func (d *demoCluster) poolVMsJSON(selector string) []byte {
	_, pool, _ := strings.Cut(selector, "=")
	items := []any{}
	for _, v := range d.vms {
		if v.Pool != "" && (pool == "" || v.Pool == pool) {
			items = append(items, d.vmItem(v))
		}
	}
	b, _ := json.Marshal(map[string]any{"items": items})
	return b
}

func (d *demoCluster) writeLease(verb, stdin string) ([]byte, bool, error) {
	var in struct {
		Metadata struct {
			Name            string            `json:"name"`
			ResourceVersion string            `json:"resourceVersion"`
			Labels          map[string]string `json:"labels"`
			Annotations     map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			HolderIdentity       string `json:"holderIdentity"`
			AcquireTime          string `json:"acquireTime"`
			RenewTime            string `json:"renewTime"`
			LeaseDurationSeconds int    `json:"leaseDurationSeconds"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(stdin), &in); err != nil {
		return nil, true, err
	}
	old := d.desks.leases[in.Metadata.Name]
	fail := func(msg string) ([]byte, bool, error) { return []byte(msg), true, errors.New(msg) }
	switch {
	case verb == "create" && old != nil:
		return fail("Error from server (AlreadyExists): the lease exists")
	case verb == "replace" && old == nil:
		return fail("Error from server (NotFound): the lease does not exist")
	case verb == "replace" && in.Metadata.ResourceVersion != strconv.Itoa(old.Version):
		return fail("Error from server (Conflict): the lease has changed")
	}
	l := &demoLease{
		Labels: in.Metadata.Labels, Annotations: in.Metadata.Annotations, Holder: in.Spec.HolderIdentity,
		Acquired: in.Spec.AcquireTime, Renewed: in.Spec.RenewTime, Seconds: in.Spec.LeaseDurationSeconds, Version: 1,
	}
	if l.Annotations == nil {
		l.Annotations = map[string]string{}
	}
	if old != nil {
		l.Version = old.Version + 1
	}
	d.desks.leases[in.Metadata.Name] = l
	return []byte{}, true, nil
}
