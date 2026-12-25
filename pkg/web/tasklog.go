package web

import (
	"fmt"
	"net/http"
	"sync"
	"time"
)

// The task log is corral's answer to Proxmox's bottom task panel: every
// mutating operation the server performs is recorded with status and
// duration, newest first, queryable at GET /api/tasklog. In-memory ring —
// it documents this server's activity, not durable cluster history (the
// per-VM Events tab covers cluster-side events).

// TaskEntry is one row in the task log.
type TaskEntry struct {
	ID       int64  `json:"id"`
	Action   string `json:"action"` // "create", "start", "snapshot", …
	Target   string `json:"target"` // "corral-ns/myvm", "datavolume ns/iso", …
	Status   string `json:"status"` // "running", "ok", "error"
	Error    string `json:"error,omitempty"`
	User     string `json:"user,omitempty"`     // caller's tailnet login; empty in single-user mode
	Started  string `json:"started"`            // RFC3339
	Duration string `json:"duration,omitempty"` // set when finished

	private bool // only User and the admins may see it
}

const taskLogMax = 200

type taskLog struct {
	mu      sync.Mutex
	entries []*TaskEntry // newest last; served newest first
	nextID  int64
	started map[int64]time.Time
}

var activity = &taskLog{started: map[int64]time.Time{}}

// resetActivity empties the ring. The task log is process-global by design —
// it documents this server's activity — which makes it shared state between
// tests: one test's failed move is visible to the next test that reads
// /api/tasklog. Test fixtures call this so each starts from an empty log.
func resetActivity() {
	activity.mu.Lock()
	defer activity.mu.Unlock()
	activity.entries = nil
	activity.nextID = 0
	activity.started = map[int64]time.Time{}
}

// begin records a running task and returns a finish func to call with the
// outcome. Usage: done := taskBegin(requestUser(r), "start", ns+"/"+name); …; done(err)
func taskBegin(user, action, target string) func(error) {
	return beginTask(user, action, target, false)
}

// privateTaskBegin is taskBegin for a task that only the user and the admins may
// see.
func privateTaskBegin(user, action, target string) func(error) {
	return beginTask(user, action, target, true)
}

func beginTask(user, action, target string, private bool) func(error) {
	activity.mu.Lock()
	defer activity.mu.Unlock()
	activity.nextID++
	id := activity.nextID
	e := &TaskEntry{
		ID: id, Action: action, Target: target, User: user,
		Status: "running", Started: time.Now().Format(time.RFC3339),
		private: private,
	}
	activity.entries = append(activity.entries, e)
	activity.started[id] = time.Now()
	if len(activity.entries) > taskLogMax {
		drop := activity.entries[0]
		delete(activity.started, drop.ID)
		activity.entries = activity.entries[1:]
	}
	return func(err error) {
		activity.mu.Lock()
		defer activity.mu.Unlock()
		if t, ok := activity.started[id]; ok {
			e.Duration = time.Since(t).Round(10 * time.Millisecond).String()
			delete(activity.started, id)
		}
		if err != nil {
			e.Status = "error"
			e.Error = err.Error()
		} else {
			e.Status = "ok"
		}
	}
}

// requestUser is the login a task is recorded against.
func requestUser(r *http.Request) string {
	login, _ := caller(r)
	return login
}

// GET /api/tasklog — recent server-side tasks, newest first.
func handleTaskLog(w http.ResponseWriter, r *http.Request) {
	admin, user := isAdmin(r), requestUser(r)
	activity.mu.Lock()
	out := make([]TaskEntry, 0, len(activity.entries))
	for i := len(activity.entries) - 1; i >= 0; i-- {
		if e := activity.entries[i]; !e.private || admin || user != "" && user == e.User {
			out = append(out, *e)
		}
	}
	activity.mu.Unlock()
	jsonResp(w, http.StatusOK, out)
}

// GET /api/tasks/{id} — the status and log tail of one async task.
func handleTaskStatus(w http.ResponseWriter, r *http.Request) {
	task, ok := tasks.get(r.PathValue("id"))
	if !ok {
		errResp(w, http.StatusNotFound, fmt.Errorf("no such task"))
		return
	}
	jsonResp(w, http.StatusOK, task.snapshot())
}
