package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/shell"
)

// simKube is a small Kubernetes with KubeVirt behind the command runner. It
// keeps VMs, VMIs, PVCs and Leases, honors resourceVersion, lets VMs take time
// to stop and clones take time to appear, and can fail or "crash" the caller at
// any command. After each command it checks that no home disk is on two running
// VMs, that none got lost, and that no VM runs with the session disk of a person
// who does not hold it.
type simKube struct {
	t   *testing.T
	mu  sync.Mutex
	rng *rand.Rand

	rv      int
	objects map[string]simObject // kind/name
	vmis    map[string]*simVMI
	clones  []*simClone
	done    []*simClone       // made their VM
	homes   map[string]string // home disks that must exist: name → uid
	log     []string

	// failBefore, failAfter and crash are chances for each command: it does
	// nothing and fails, it works and its answer gets lost, or its caller dies.
	failBefore, failAfter, crash float64
	// inject is called with the number of each command, for a fault at one step.
	inject func(n int, cmd string) simFault
	calls  int

	// onDelete is called before a VM is deleted.
	onDelete func(name string)
	devices  simObject // the devices of each new VM, beside its disks

	// also is a check of a test, after each command.
	also func(after string)
	// down makes all commands fail, as for a broker that died.
	down bool
	// cloneFault is the chance of a clone to fail.
	cloneFault float64

	noGC bool // Kubernetes deletes no Secret of a claim that is gone

	enter chan chan struct{}
	locks map[string]bool
	agent func(vm string) string // AgentConnected
}

type simFault int

const (
	simOK simFault = iota
	simFailBefore
	simFailAfter
	simCrash
)

type simCrashed struct{}

type simObject = map[string]any

type simVMI struct {
	volumes  any
	marks    simObject // annotations of the VM's template at the start
	session  string    // UID of the claim that its session disk is from
	stopping int       // commands until it is gone; 0 while it runs
	stuck    bool
}

type simClone struct {
	from, to string
	delay    int
	failed   bool
	created  time.Time
}

const simNS = "vdi"

func newSim(t *testing.T, seed int64) *simKube {
	t.Helper()
	s := &simKube{t: t, rng: rand.New(rand.NewSource(seed)), objects: map[string]simObject{}, vmis: map[string]*simVMI{}, homes: map[string]string{}, locks: map[string]bool{}}
	SetRunner(s)
	poll, deletePoll := clonePollInterval, kubevirt.DeletePollInterval
	clonePollInterval, kubevirt.DeletePollInterval = 0, 0
	lock := lockMember
	lockMember = s.lock
	t.Cleanup(func() {
		SetRunner(shell.Real{})
		clonePollInterval, kubevirt.DeletePollInterval, lockMember = poll, deletePoll, lock
	})
	return s
}

// patience sets how long Corral waits for a VM to stop or a clone to appear. A
// wait can last for ever when another process starts the VM again.
func patience(t *testing.T, d time.Duration) (restore func()) {
	t.Helper()
	stop, clone, pool := homeStopTimeout, cloneWaitTimeout, poolCloneTimeout
	homeStopTimeout, cloneWaitTimeout, poolCloneTimeout = d, d, d
	return func() { homeStopTimeout, cloneWaitTimeout, poolCloneTimeout = stop, clone, pool }
}

func (s *simKube) lock(ns, member string) (func(), error) {
	key := ns + "/" + member
	for range 200 {
		s.turn()
		s.mu.Lock()
		if !s.locks[key] {
			s.locks[key] = true
			s.mu.Unlock()
			return func() { s.mu.Lock(); delete(s.locks, key); s.mu.Unlock() }, nil
		}
		s.tick()
		s.mu.Unlock()
	}
	return nil, errMemberBusy
}

// addVM adds a VM with a root disk. A VM with a pool is a member.
func (s *simKube) addVM(name string, labels, annotations map[string]string) {
	devices := simObject{"disks": []any{simObject{"name": "rootdisk", "bootOrder": 1, "disk": simObject{"bus": "virtio"}}}}
	maps.Copy(devices, s.devices)
	s.put("vm", simObject{
		"metadata": simObject{"name": name, "namespace": simNS, "labels": anyMap(labels), "annotations": anyMap(annotations)},
		"spec": simObject{"template": simObject{"spec": simObject{
			"domain":  simObject{"devices": devices},
			"volumes": []any{simObject{"name": "rootdisk", "persistentVolumeClaim": simObject{"claimName": name + "-disk"}}},
		}}},
	})
}

func (s *simKube) addPool(pool string, size int, ephemeral bool, home string) {
	s.addVM("golden", nil, nil)
	for i := 1; i <= size; i++ {
		labels, annotations := map[string]string{labelPool: pool}, map[string]string{}
		if ephemeral {
			labels[labelMode], annotations[annoGolden], annotations[annoMadeFrom] = PoolModeEphemeral, "golden", "golden"
		}
		if home != "" {
			annotations[annoHome] = home
		}
		s.addVM(memberName(pool, i), labels, annotations)
	}
}

func anyMap(m map[string]string) simObject {
	out := simObject{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func meta(o simObject) simObject { return o["metadata"].(simObject) }

func sub(o simObject, key string) simObject {
	m, _ := o[key].(simObject)
	if m == nil {
		m = simObject{}
		o[key] = m
	}
	return m
}

func (s *simKube) put(kind string, o simObject) {
	s.rv++
	meta(o)["resourceVersion"] = strconv.Itoa(s.rv)
	if meta(o)["uid"] == nil {
		meta(o)["uid"] = "uid-" + strconv.Itoa(s.rv)
	}
	s.objects[kind+"/"+meta(o)["name"].(string)] = o
}

func templateSpec(vm simObject) simObject {
	return vm["spec"].(simObject)["template"].(simObject)["spec"].(simObject)
}

// templateMarks is a copy of the annotations that KubeVirt gives to the pod.
func templateMarks(vm simObject) simObject {
	return maps.Clone(sub(sub(vm["spec"].(simObject)["template"].(simObject), "metadata"), "annotations"))
}

// homeOf is the home disk in the definition of a VM and in its VMI.
func (s *simKube) homeOf(vm string) (defined, runs string) {
	claim := func(volumes any) string {
		list, _ := volumes.([]any)
		for _, v := range list {
			if v := v.(simObject); v["name"] == homeVolume {
				return v["persistentVolumeClaim"].(simObject)["claimName"].(string)
			}
		}
		return ""
	}
	if o := s.objects["vm/"+vm]; o != nil {
		defined = claim(templateSpec(o)["volumes"])
	}
	if vmi := s.vmis[vm]; vmi != nil {
		runs = claim(vmi.volumes)
	}
	return defined, runs
}

func (s *simKube) holder(member string) string {
	l := s.objects["lease/"+leaseName(member)]
	if l == nil {
		return ""
	}
	return l["spec"].(simObject)["holderIdentity"].(string)
}

// sessionOf is the Secret that a list of volumes names.
func sessionOf(volumes any) string {
	list, _ := volumes.([]any)
	for _, v := range list {
		if v := v.(simObject); v["name"] == sessionVolume {
			return v["secret"].(simObject)["secretName"].(string)
		}
	}
	return ""
}

// secretOwner is the UID of the claim that a Secret belongs to.
func (s *simKube) secretOwner(name string) string {
	o := s.objects["secret/"+name]
	if o == nil {
		return ""
	}
	return meta(o)["ownerReferences"].([]any)[0].(simObject)["uid"].(string)
}

// claimUIDs are the UIDs of the Leases that exist.
func (s *simKube) claimUIDs() map[string]bool {
	uids := map[string]bool{}
	for key, o := range s.objects {
		if strings.HasPrefix(key, "lease/") {
			uids[meta(o)["uid"].(string)] = true
		}
	}
	return uids
}

// check looks at the promises.
func (s *simKube) check(after string) {
	if s.also != nil {
		s.also(after)
	}
	for name, vmi := range s.vmis {
		if vmi.session == "" {
			continue
		}
		if l := s.objects["lease/"+leaseName(name)]; l == nil || meta(l)["uid"] != vmi.session {
			s.t.Fatalf("%s runs with the session of a person who does not hold it, after %q\n%s", name, after, strings.Join(s.log, "\n"))
		}
	}
	users := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(s.vmis)) {
		_, home := s.homeOf(name)
		if home == "" {
			continue
		}
		if other := users[home]; other != "" {
			s.t.Fatalf("home disk %s is on %s and %s after %q\n%s", home, other, name, after, strings.Join(s.log, "\n"))
		}
		users[home] = name
	}
	for name, uid := range s.homes {
		if o := s.objects["pvc/"+name]; o == nil || meta(o)["uid"] != uid {
			s.t.Fatalf("home disk %s got lost after %q\n%s", name, after, strings.Join(s.log, "\n"))
		}
	}
}

// tick lets time pass: VMs stop, deleted VMs go, clones appear.
func (s *simKube) tick() {
	for _, name := range slices.Sorted(maps.Keys(s.vmis)) {
		if v := s.vmis[name]; v.stopping > 1 {
			v.stopping--
		} else if v.stopping == 1 && !v.stuck {
			delete(s.vmis, name)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(s.objects)) {
		if name, ok := strings.CutPrefix(key, "vm/"); ok && meta(s.objects[key])["deletionTimestamp"] != nil && s.vmis[name] == nil {
			delete(s.objects, key)
		}
	}
	// A VMI waits for its Secret. Kubernetes takes its time to delete one
	// whose owner is gone.
	for name, v := range s.vmis {
		if v.session == "" && v.stopping == 0 {
			s.vmis[name].session = s.secretOwner(sessionOf(v.volumes))
		}
	}
	claims := s.claimUIDs()
	for _, key := range slices.Sorted(maps.Keys(s.objects)) {
		if name, ok := strings.CutPrefix(key, "secret/"); ok && !s.noGC && !claims[s.secretOwner(name)] && s.rng.Intn(20) == 0 {
			delete(s.objects, key)
		}
	}
	var waiting []*simClone
	for _, c := range s.clones {
		if c.failed {
			waiting = append(waiting, c)
			continue
		}
		if c.delay--; c.delay <= 0 && s.rng.Float64() < s.cloneFault {
			c.failed = true
		}
		from := s.objects["vm/"+c.from]
		if c.delay > 0 || c.failed || s.objects["vm/"+c.to] != nil || from == nil {
			waiting = append(waiting, c)
			continue
		}
		s.addVM(c.to, nil, nil)
		if marks := templateMarks(from); marks != nil {
			sub(s.objects["vm/"+c.to]["spec"].(simObject)["template"].(simObject), "metadata")["annotations"] = marks
		}
		s.objects["vm/"+c.to]["madeFrom"] = c.from
		s.done = append(s.done, c)
	}
	s.clones = waiting
}

// turn waits until the scheduler of runAll lets this caller go on.
func (s *simKube) turn() {
	if s.enter != nil {
		ch := make(chan struct{})
		s.enter <- ch
		<-ch
	}
}

// runAll runs the operations at the same time. At each command, one of them is
// chosen to go on, so a seed gives the same order each time.
func (s *simKube) runAll(ops ...func()) {
	s.enter = make(chan chan struct{})
	done := make(chan struct{})
	var waiting []chan struct{}
	settle := func(live int) int {
		select {
		case ch := <-s.enter:
			waiting = append(waiting, ch)
		case <-done:
			live--
		}
		return live
	}
	live := 0
	for _, op := range ops {
		live++
		go func() {
			defer func() {
				if r := recover(); r != nil && r != (simCrashed{}) {
					panic(r)
				}
				done <- struct{}{}
			}()
			op()
		}()
		live = settle(live)
	}
	for live > 0 {
		i := s.rng.Intn(len(waiting))
		ch := waiting[i]
		waiting = slices.Delete(waiting, i, i+1)
		close(ch)
		live = settle(live)
	}
	s.enter = nil
}

func (s *simKube) LookPath(name string) (string, error) { return "/fake/bin/" + name, nil }

func (s *simKube) Run(name string, args ...string) ([]byte, error) {
	return s.RunStdin("", name, args...)
}

func (s *simKube) RunStdin(stdin, name string, args ...string) ([]byte, error) {
	s.turn()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	cmd := name[strings.LastIndex(name, "/")+1:] + " " + strings.Join(args, " ")
	fault := simOK
	if s.inject != nil {
		fault = s.inject(s.calls, cmd)
	}
	switch r := s.rng.Float64(); {
	case r < s.failBefore:
		fault = simFailBefore
	case r < s.failBefore+s.failAfter:
		fault = simFailAfter
	case r < s.failBefore+s.failAfter+s.crash:
		fault = simCrash
	}
	s.tick()
	if s.down {
		return nil, errors.New("connection refused")
	}
	if fault == simFailBefore {
		s.log = append(s.log, "FAILED "+cmd)
		return nil, errors.New("the API server timed out")
	}
	out, err := s.do(stdin, cmd, args)
	if stdin != "" {
		cmd += " <<" + stdin
	}
	s.log = append(s.log, fmt.Sprintf("%s %v", cmd, err))
	if len(s.log) > 1200 {
		s.log = s.log[1:]
	}
	s.check(cmd)
	switch {
	case fault == simCrash:
		s.log = append(s.log, "CRASH")
		panic(simCrashed{})
	case fault == simFailAfter:
		return nil, errors.New("the answer of the API server got lost")
	case err != nil:
		return []byte(err.Error()), errors.New("exit status 1")
	}
	return out, nil
}

func (s *simKube) do(stdin, cmd string, args []string) ([]byte, error) {
	var names []string
	flags := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case slices.Contains([]string{"-n", "-o", "-l", "-p", "-f", "--type"}, a):
			flags[a] = args[i+1]
			i++
		case a == "--raw":
			flags[a] = args[i+1]
			i++
		case a == "-A" || strings.HasPrefix(a, "--"):
			flags[a] = "true"
		default:
			names = append(names, a)
		}
	}
	verb, names := names[0], names[1:]
	if strings.HasPrefix(cmd, "virtctl ") {
		return nil, s.power(verb, names[0])
	}
	switch verb {
	case "get":
		return s.get(names, flags)
	case "label", "annotate":
		return nil, s.mark(map[string]string{"label": "labels", "annotate": "annotations"}[verb], names[1], names[2:])
	case "patch":
		return nil, s.patch(names[0]+"/"+names[1], flags["-p"])
	case "create", "replace", "apply":
		return nil, s.write(verb, stdin)
	case "delete":
		return s.remove(stdin, names, flags)
	}
	return nil, fmt.Errorf("simKube does not know %q", cmd)
}

func (s *simKube) power(verb, name string) error {
	vm := s.objects["vm/"+name]
	switch {
	case vm == nil || meta(vm)["deletionTimestamp"] != nil:
		return fmt.Errorf("virtualmachine %q not found", name)
	case verb == "start" && s.vmis[name] != nil:
		return fmt.Errorf("VM is already running")
	case verb == "start":
		volumes := templateSpec(vm)["volumes"]
		s.vmis[name] = &simVMI{volumes: volumes, marks: templateMarks(vm), session: s.secretOwner(sessionOf(volumes))}
	case s.vmis[name] == nil:
		return fmt.Errorf("VM is not running")
	case s.vmis[name].stopping == 0:
		s.vmis[name].stopping = 1 + s.rng.Intn(6)
	}
	return nil
}

func (s *simKube) status(o simObject, name string) simObject {
	phase := "Stopped"
	if vmi := s.vmis[name]; vmi != nil && vmi.stopping > 0 {
		phase = "Stopping"
	} else if vmi != nil {
		phase = "Running"
	}
	out := simObject{"kind": "VirtualMachine", "status": simObject{"printableStatus": phase}}
	maps.Copy(out, o)
	return out
}

func (s *simKube) list(kind, selector string) []any {
	items := []any{}
	for _, key := range slices.Sorted(maps.Keys(s.objects)) {
		name, ok := strings.CutPrefix(key, kind+"/")
		if !ok {
			continue
		}
		o := s.objects[key]
		match := true
		for _, want := range strings.Split(selector, ",") {
			k, v, exact := strings.Cut(want, "=")
			have, exists := sub(meta(o), "labels")[k]
			match = match && (want == "" || exists && (!exact || have == v))
		}
		if match && kind == "vm" {
			o = s.status(o, name)
		}
		if match {
			items = append(items, o)
		}
	}
	return items
}

func (s *simKube) get(names []string, flags map[string]string) ([]byte, error) {
	kind := names[0]
	if strings.Contains(kind, "/") { // WaitRemoved
		var left []string
		for _, n := range names {
			if s.objects["vm/"+n[strings.LastIndex(n, "/")+1:]] != nil {
				left = append(left, n)
			}
		}
		return []byte(strings.Join(left, "\n")), nil
	}
	if kind == "vmclone" && flags["-o"] == "json" {
		items := []any{}
		for i, c := range slices.Concat(s.clones, s.done) {
			phase := map[bool]string{true: "Failed", false: "SnapshotInProgress"}[c.failed]
			if i >= len(s.clones) {
				phase = "Succeeded"
			}
			if flags["-l"] == kubevirt.VMLabel+"="+c.to {
				items = append(items, simObject{
					"metadata": simObject{"creationTimestamp": c.created},
					"spec":     simObject{"source": simObject{"name": c.from}},
					"status":   simObject{"phase": phase},
				})
			}
		}
		return json.Marshal(simObject{"items": items})
	}
	if kind == "vmclone" {
		out := ""
		for _, c := range s.clones {
			if flags["-l"] == kubevirt.VMLabel+"="+c.to {
				out = "virtualmachineclone.clone.kubevirt.io/clone-" + c.to
				if flags["-o"] != "name" {
					out = map[bool]string{true: "Failed"}[c.failed]
				}
			}
		}
		return []byte(out), nil
	}
	if kind == "datavolume" || kind == "sc" {
		return nil, nil
	}
	if len(names) == 1 {
		items := []any{}
		for _, k := range strings.Split(kind, ",") {
			if k != "vmi" {
				items = append(items, s.list(k, flags["-l"])...)
				continue
			}
			for _, name := range slices.Sorted(maps.Keys(s.vmis)) {
				items = append(items, simObject{"kind": "VirtualMachineInstance", "metadata": simObject{"name": name}, "spec": simObject{"volumes": s.vmis[name].volumes, "domain": simObject{"devices": s.devices}}, "status": simObject{"nodeName": "node-1"}})
			}
		}
		switch out := flags["-o"]; {
		case out == "json":
			return json.Marshal(simObject{"items": items})
		case out == "name":
			var lines []string
			for _, o := range items {
				lines = append(lines, "virtualmachine.kubevirt.io/"+meta(o.(simObject))["name"].(string))
			}
			return []byte(strings.Join(lines, "\n")), nil
		}
		return nil, nil // the labelled disks of PurgeVM: there are none
	}
	name := names[1]
	var o simObject
	if strings.Contains(flags["-o"], "AgentConnected") {
		if s.vmis[name] == nil {
			return nil, nil
		}
		return []byte("Running/" + s.agent(name)), nil
	}
	if kind == "vmi" {
		if vmi := s.vmis[name]; vmi != nil {
			o = simObject{"metadata": simObject{"name": name, "annotations": vmi.marks}, "spec": simObject{"volumes": vmi.volumes}}
		}
	} else if o = s.objects[kind+"/"+name]; o != nil && kind == "vm" {
		o = s.status(o, name)
	}
	if o == nil {
		if flags["--ignore-not-found"] != "" {
			return nil, nil
		}
		return nil, fmt.Errorf("Error from server (NotFound): %s %q not found", kind, name)
	}
	if flags["-o"] == "name" {
		return []byte(kind + "/" + name), nil
	}
	return json.Marshal(o)
}

func (s *simKube) mark(field, name string, marks []string) error {
	o := s.objects["vm/"+name]
	if o == nil {
		return fmt.Errorf("vm %q not found", name)
	}
	for _, m := range marks {
		if k, v, ok := strings.Cut(m, "="); ok {
			sub(meta(o), field)[k] = v
		} else {
			delete(sub(meta(o), field), strings.TrimSuffix(m, "-"))
		}
	}
	s.put("vm", o)
	return nil
}

func merge(into, patch simObject) {
	for k, v := range patch {
		if p, ok := v.(simObject); ok {
			merge(sub(into, k), p)
		} else if v == nil && strings.HasPrefix(k, "corral.dev/") {
			delete(into, k)
		} else {
			into[k] = v
		}
	}
}

func (s *simKube) patch(key, body string) error {
	o := s.objects[key]
	if o == nil {
		return fmt.Errorf("%s not found", key)
	}
	var p simObject
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		return err
	}
	if rv := sub(p, "metadata")["resourceVersion"]; rv != nil && rv != meta(o)["resourceVersion"] {
		return errors.New("Error from server (Conflict): the object has been modified")
	}
	merge(o, p)
	s.put(strings.Split(key, "/")[0], o)
	return nil
}

func (s *simKube) write(verb, stdin string) error {
	var o simObject
	if err := json.Unmarshal([]byte(stdin), &o); err != nil {
		return err
	}
	kind := map[any]string{"Lease": "lease", "PersistentVolumeClaim": "pvc", "VirtualMachineClone": "clone", "Secret": "secret", "ConfigMap": "configmap"}[o["kind"]]
	if kind == "clone" {
		spec := o["spec"].(simObject)
		s.clones = append(s.clones, &simClone{from: spec["source"].(simObject)["name"].(string), to: spec["target"].(simObject)["name"].(string), delay: 1 + s.rng.Intn(4), created: time.Now()})
		return nil
	}
	key := kind + "/" + meta(o)["name"].(string)
	have := s.objects[key]
	switch {
	case verb == "create" && have != nil:
		return errors.New("Error from server (AlreadyExists)")
	case verb == "replace" && have == nil:
		return errors.New("Error from server (NotFound): not found")
	case verb == "replace" && meta(o)["resourceVersion"] != meta(have)["resourceVersion"]:
		return errors.New("Error from server (Conflict)")
	}
	if have != nil {
		meta(o)["uid"] = meta(have)["uid"]
	}
	s.put(kind, o)
	if kind == "pvc" {
		s.homes[meta(o)["name"].(string)] = meta(o)["uid"].(string)
	}
	return nil
}

func (s *simKube) remove(stdin string, names []string, flags map[string]string) ([]byte, error) {
	if raw := flags["--raw"]; raw != "" {
		var body struct {
			Preconditions map[string]string `json:"preconditions"`
		}
		if err := json.Unmarshal([]byte(stdin), &body); err != nil {
			return nil, err
		}
		kind := "lease"
		if strings.Contains(raw, "/persistentvolumeclaims/") {
			kind = "pvc"
		}
		name := raw[strings.LastIndex(raw, "/")+1:]
		o := s.objects[kind+"/"+name]
		if o == nil {
			return nil, errors.New("Error from server (NotFound): not found")
		}
		for k, v := range body.Preconditions {
			if meta(o)[k] != v {
				return nil, errors.New("Error from server (Conflict)")
			}
		}
		delete(s.objects, kind+"/"+name)
		if kind == "pvc" { // only DeleteHome comes here
			for vm := range s.vmis {
				if _, home := s.homeOf(vm); home == name {
					s.t.Fatalf("home disk %s was deleted under %s", name, vm)
				}
			}
			delete(s.homes, name)
		}
		return nil, nil
	}
	if strings.HasPrefix(names[0], "virtualmachineclones.") {
		old := func(c *simClone) bool { return flags["-l"] == kubevirt.VMLabel+"="+c.to }
		s.clones, s.done = slices.DeleteFunc(s.clones, old), slices.DeleteFunc(s.done, old)
		return nil, nil
	}
	var gone []string
	for _, name := range names[1:] {
		key := names[0] + "/" + name
		o := s.objects[key]
		if o == nil {
			continue
		}
		switch names[0] {
		case "vm":
			if s.onDelete != nil {
				s.onDelete(name)
			}
			gone = append(gone, "virtualmachine.kubevirt.io/"+name)
			if vmi := s.vmis[name]; vmi != nil {
				meta(o)["deletionTimestamp"] = "now"
				vmi.stopping = max(vmi.stopping, 1+s.rng.Intn(6))
			} else {
				delete(s.objects, key)
			}
		case "pvc", "secret", "configmap":
			delete(s.objects, key)
		}
	}
	sort.Strings(gone)
	return []byte(strings.Join(gone, "\n")), nil
}
