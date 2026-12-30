package vdi

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"sync"
	"time"
)

// A new image for a pool, from the command line and from the dashboard: build a
// template or take one, try it, and then make the free desktops again from it.

// TemplateBuild says how to make a template VM from a bootc image. It never runs, so
// each clone makes its own identity.
type TemplateBuild struct {
	Name, Namespace, Image string
	Size                   VMSize
	Home                   bool // the pool has home disks
	Accounts               bool // its desktops sign their person in
}

// NewImage is what a pool should have. Image or From is set, and not both.
type NewImage struct {
	Image string // Build makes a template from it
	From  string // a template that exists
	Size  VMSize // what is empty stays as it is in the pool
	// Try is how long a VM from the template has to come up before anybody gets it.
	// Zero: nobody tries it.
	Try   time.Duration
	Build func(TemplateBuild) error
	// Say hears what begins now, and with which template.
	Say func(step, template string)
}

// The steps of a new image.
const (
	StepBuild = "building"
	StepTry   = "trying"
	StepGive  = "giving"
)

// ErrImageRuns is returned while a pool gets another image.
var ErrImageRuns = errors.New("the pool is getting a new image already")

// ErrTemplateUsed refuses the desktop of a person as a template.
var ErrTemplateUsed = errors.New("a desktop cannot be a template, because each new desktop would get the files that are on it")

func GoldenName(pool string) string { return pool + "-golden" }

// NextGoldenName is a free name for a new template of pool: the build must not
// touch the one in use.
func NextGoldenName(pool, current string, taken map[string]bool) string {
	name := GoldenName(pool)
	for i := 2; taken[name] || name == current; i++ {
		name = fmt.Sprintf("%s-%d", GoldenName(pool), i)
	}
	return name
}

// or fills what is empty from the template in use, and then from the defaults.
func (s VMSize) or(old VMSize) VMSize {
	return VMSize{
		CPU: cmp.Or(s.CPU, max(old.CPU, 0), 2), Mem: cmp.Or(s.Mem, old.Mem, "4G"), Disk: cmp.Or(s.Disk, old.Disk, "80Gi"),
		StorageClass: cmp.Or(s.StorageClass, old.StorageClass), SSHKey: cmp.Or(s.SSHKey, old.SSHKey),
	}
}

// ImageDone says what a new image did.
type ImageDone struct {
	Old, New string // the templates
	PoolUpdate
}

// GiveImage gives an ephemeral pool a new image. When the build or the try fails, no
// desktop changed. When a later step fails, the same with From set to New goes on.
func GiveImage(namespace, pool string, n NewImage) (ImageDone, error) {
	template, err := TemplateOf(namespace, pool)
	if err != nil {
		return ImageDone{}, err
	}
	done := ImageDone{Old: template.Golden, New: n.From}
	if !template.Ephemeral { // before a build that takes minutes
		return done, fmt.Errorf("pool %q: %w", pool, ErrPersistentPool)
	}
	if n.Image != "" {
		taken, err := VMNames(namespace)
		if err != nil {
			return done, err
		}
		size, err := SizeOf(namespace, template.Golden)
		if err != nil {
			return done, err
		}
		done.New = NextGoldenName(pool, template.Golden, taken)
		n.say(StepBuild, done.New)
		err = n.Build(TemplateBuild{Name: done.New, Namespace: namespace, Image: n.Image, Size: n.Size.or(size), Home: template.Home, Accounts: template.Accounts})
		if err != nil {
			return done, fmt.Errorf("%w (pool %q did not change)", err, pool)
		}
	} else if err := checkTemplate(namespace, n.From); err != nil {
		return done, err
	}
	// One that goes on after it stopped has tried the template already.
	if n.Try > 0 && done.New != template.Golden {
		n.say(StepTry, done.New)
		if err := TryTemplate(namespace, pool, done.New, n.Try); err != nil {
			return done, fmt.Errorf("%w (pool %q did not change, and the template %s stays)", err, pool, done.New)
		}
	}
	n.say(StepGive, done.New)
	done.PoolUpdate, err = UpdatePool(namespace, pool, done.New)
	if err != nil {
		err = fmt.Errorf("%w\nto go on: corral vdi pool update %s --from %s", err, pool, done.New)
	}
	return done, err
}

func (n NewImage) say(step, template string) {
	if n.Say != nil {
		n.Say(step, template)
	}
}

// checkTemplate refuses a desktop of a pool as a template: each clone would have the
// files of its person.
func checkTemplate(namespace, name string) error {
	vm, found, err := getVM(namespace, name)
	switch {
	case err != nil:
		return err
	case !found:
		return fmt.Errorf("template VM %q not found in ns/%s", name, namespace)
	case vm.Metadata.Labels[labelPool] != "":
		return fmt.Errorf("%w: %s is one of the pool %q", ErrTemplateUsed, name, vm.Metadata.Labels[labelPool])
	}
	return nil
}

// ImageForm is the form of the dashboard for a new image.
type ImageForm struct {
	Image string `json:"image"`
	From  string `json:"from"`
	Try   bool   `json:"try"`
}

// ImageNow is what the form shows of a pool.
type ImageNow struct {
	Template string `json:"template"`
	Image    string `json:"image,omitempty"` // of the template, if it is from a bootc image
	// CanBuild says that this server can make a template from an image.
	CanBuild bool `json:"canBuild"`
}

// tryFor is how long the dashboard tries a template.
const tryFor = 10 * time.Minute

func (f ImageForm) check() error {
	switch image, from := strings.TrimSpace(f.Image), strings.TrimSpace(f.From); {
	case image == "" && from == "":
		return fmt.Errorf("%w: say which image or which template", ErrPoolEdit)
	case image != "" && from != "":
		return fmt.Errorf("%w: an image or a template, and not both", ErrPoolEdit)
	case strings.HasPrefix(image+from, "-") || strings.ContainsFunc(image+from, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return fmt.Errorf("%w: that is no name of an image or of a VM", ErrPoolEdit)
	}
	return nil
}

// ImageRun is the new image that a pool gets now, or the last one that failed. This
// server remembers it until it stops.
type ImageRun struct {
	Step     string `json:"step"`
	Template string `json:"template,omitempty"`
	// Error is set when it stopped.
	Error string `json:"error,omitempty"`
}

// PoolImager is a Cluster whose VM pools can get a new image.
type PoolImager interface {
	ImageNow(pool PoolRef) (ImageNow, error)
	GiveImage(pool PoolRef, n NewImage) (ImageDone, error)
}

func (kubeBrokerCluster) GiveImage(pool PoolRef, n NewImage) (ImageDone, error) {
	return GiveImage(pool.Namespace, pool.Name, n)
}

func (kubeBrokerCluster) ImageNow(pool PoolRef) (ImageNow, error) {
	template, err := TemplateOf(pool.Namespace, pool.Name)
	if err != nil {
		return ImageNow{}, err
	}
	if !template.Ephemeral {
		return ImageNow{}, ErrPersistentPool
	}
	vm, _, err := getVM(pool.Namespace, template.Golden) // it can be gone
	return ImageNow{Template: template.Golden, Image: vm.Metadata.Annotations["corral.bootc/image"]}, err
}

func (b *Broker) poolImager(a Actor, pool PoolRef) (PoolImager, error) {
	if err := b.mayEdit(a, pool); err != nil {
		return nil, err
	}
	imager, ok := b.cluster.(PoolImager)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrPoolNotFound, pool.ID())
	}
	return imager, nil
}

// ImageNow returns to an admin what an ephemeral pool is made from.
func (b *Broker) ImageNow(a Actor, pool PoolRef) (ImageNow, error) {
	imager, err := b.poolImager(a, pool)
	if err != nil {
		return ImageNow{}, err
	}
	return imager.ImageNow(pool)
}

// BeginImage checks what an admin wants, and returns the work, which takes minutes.
// The caller must run it. build makes a template, or is nil where nobody can.
func (b *Broker) BeginImage(a Actor, pool PoolRef, f ImageForm, build func(TemplateBuild) error) (func(log io.Writer) error, error) {
	imager, err := b.poolImager(a, pool)
	if err != nil {
		return nil, err
	}
	if err := f.check(); err != nil {
		return nil, err
	}
	n := NewImage{Image: strings.TrimSpace(f.Image), From: strings.TrimSpace(f.From), Build: build}
	if n.Image != "" && build == nil {
		return nil, fmt.Errorf("%w: this server cannot build images, so name a template", ErrPoolEdit)
	}
	if f.Try {
		n.Try = tryFor
	}
	if _, err := imager.ImageNow(pool); err != nil { // it is there, and ephemeral
		return nil, err
	}
	if !b.images.begin(pool, n) {
		return nil, ErrImageRuns
	}
	return func(log io.Writer) error {
		var logErr error
		n.Say = func(step, template string) {
			b.images.set(pool, ImageRun{Step: step, Template: template})
			if _, err := fmt.Fprintf(log, "%s: %s\n", step, template); err != nil {
				logErr = err
			}
		}
		done, err := imager.GiveImage(pool, n)
		err = errors.Join(err, logErr)
		b.images.end(pool, err)
		b.audit(AuditEvent{Action: "pool-image", Actor: a.Identity, Target: pool.ID() + " " + done.New, Err: err, Restricted: true})
		return err
	}, nil
}

// imageRuns has the pools that get a new image, and those whose last one failed.
type imageRuns struct {
	mu   sync.Mutex
	runs map[PoolRef]ImageRun
}

// begin, set and end keep what the dashboard shows of a new image.
func (i *imageRuns) begin(pool PoolRef, n NewImage) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if run, ok := i.runs[pool]; ok && run.Error == "" {
		return false
	}
	if i.runs == nil {
		i.runs = map[PoolRef]ImageRun{}
	}
	first := StepGive
	if n.Image != "" {
		first = StepBuild
	}
	i.runs[pool] = ImageRun{Step: first}
	return true
}

func (i *imageRuns) set(pool PoolRef, run ImageRun) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.runs[pool] = run
}

func (i *imageRuns) end(pool PoolRef, err error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if err == nil {
		delete(i.runs, pool)
		return
	}
	run := i.runs[pool]
	run.Error = err.Error()
	i.runs[pool] = run
}

func (i *imageRuns) all() map[PoolRef]ImageRun {
	i.mu.Lock()
	defer i.mu.Unlock()
	return maps.Clone(i.runs)
}
