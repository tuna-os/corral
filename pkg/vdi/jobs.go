package vdi

import (
	"errors"
	"sync"
)

// Work on a desktop can take minutes: a VM stops, storage copies a disk. The
// broker does it in jobs beside its loop (#953). A job belongs to one desktop,
// and a desktop has one job at a time. A clone of a new member is a job too,
// under the ID that the member will have.

// DefaultMaxJobs is how many jobs one broker runs at the same time. More would
// let many desktops that end together load the storage with their clones.
const DefaultMaxJobs = 4

// errJobsStopped ends a job that still waited when the broker stopped.
var errJobsStopped = errors.New("this Corral server is stopping")

type jobState int

const (
	jobNone    jobState = iota
	jobWaiting          // it has not touched its desktop yet
	jobRunning
)

// job is the work on one desktop. run says which work it is.
type job struct {
	run   string
	state jobState
	done  chan struct{}
	err   error
}

func (j *job) wait() error {
	<-j.done
	return j.err
}

// jobRunner runs jobs, a limited number at a time and one for each desktop.
type jobRunner struct {
	slots    chan struct{}
	stopping chan struct{}
	all      sync.WaitGroup

	mu      sync.Mutex
	stopped bool
	jobs    map[string]*job
}

func newJobRunner(limit int) *jobRunner {
	if limit <= 0 {
		limit = DefaultMaxJobs
	}
	return &jobRunner{slots: make(chan struct{}, limit), stopping: make(chan struct{}), jobs: map[string]*job{}}
}

// state says what the job of a desktop does.
func (r *jobRunner) state(desktop string) jobState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j := r.jobs[desktop]; j != nil {
		return j.state
	}
	return jobNone
}

// start runs work as the job of a desktop. If the desktop has a job already,
// that one is returned and mine is false. work calls turn once, before it
// touches the desktop, and stops when turn fails: turn waits until fewer jobs
// than the limit run.
func (r *jobRunner) start(desktop, run string, work func(turn func() error) error) (j *job, mine bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j := r.jobs[desktop]; j != nil {
		return j, false
	}
	j = &job{run: run, state: jobWaiting, done: make(chan struct{})}
	if r.stopped {
		j.err = errJobsStopped
		close(j.done)
		return j, true
	}
	r.jobs[desktop] = j
	r.all.Go(func() {
		err := work(func() error { return r.turn(j) })
		r.mu.Lock()
		defer r.mu.Unlock()
		if j.state == jobRunning {
			<-r.slots
		}
		delete(r.jobs, desktop)
		j.err = err
		close(j.done)
	})
	return j, true
}

func (r *jobRunner) turn(j *job) error {
	select {
	case r.slots <- struct{}{}:
	case <-r.stopping:
		return errJobsStopped
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped { // both were possible
		<-r.slots
		return errJobsStopped
	}
	j.state = jobRunning
	return nil
}

// stop ends the jobs that still wait, refuses new ones, and returns when the
// running ones are done. Nothing can break off a clone or a stop half way.
func (r *jobRunner) stop() {
	r.mu.Lock()
	if !r.stopped {
		r.stopped = true
		close(r.stopping)
	}
	r.mu.Unlock()
	r.all.Wait()
}
