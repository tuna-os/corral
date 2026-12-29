package vdi

import (
	"errors"
	"strings"
	"testing"
)

// KubeVirt says that a clone is in progress for ever when a step of it has failed.
func TestNewestCloneFailure(t *testing.T) {
	const old = `{"metadata":{"creationTimestamp":"2026-12-29T10:00:00Z"},"status":{"phase":"Failed"}}`
	clone := func(status string) string {
		return `{"metadata":{"creationTimestamp":"2026-12-29T11:00:00Z"},"status":{` + status + `}}`
	}
	snapshotting := clone(`"phase":"SnapshotInProgress","snapshotName":"snap"`)
	restoring := clone(`"phase":"RestoreInProgress","snapshotName":"snap","restoreName":"rest"`)
	const failure = `{"type":"Failure","status":"True","reason":"snapshot deadline exceeded"}`
	for _, c := range []struct {
		name, clones, step, want string
		err                      error
	}{
		{name: "no clone yet"},
		{name: "the clone failed", clones: clone(`"phase":"Failed"`), want: "kubectl describe vmclone"},
		{name: "an older one failed", clones: clone(`"phase":"SnapshotInProgress"`) + "," + old},
		{name: "the snapshot runs", clones: snapshotting, step: `{"status":{"phase":"InProgress","error":{"message":"the driver was away"}}}`},
		{name: "the snapshot failed", clones: snapshotting, step: `{"status":{"phase":"Failed","error":{"message":"rpc error: DeadlineExceeded"},"conditions":[` + failure + `]}}`, want: "rpc error: DeadlineExceeded"},
		{name: "the snapshot failed, by its condition", clones: snapshotting, step: `{"status":{"conditions":[` + failure + `]}}`, want: "snapshot deadline exceeded"},
		{name: "nobody may read the snapshot", clones: snapshotting, err: errors.New("forbidden")},
		{name: "not JSON", clones: snapshotting, step: "?"},
		{name: "the restore tries again", clones: restoring, step: `{"status":{"conditions":[{"type":"Progressing","status":"False","reason":"no space"}]}}`},
		{name: "the restore failed", clones: restoring, step: `{"status":{"conditions":[{"type":"Failure","status":"True","reason":"no space"}]}}`, want: "no space (vmrestore rest"},
		{name: "it is done, and its snapshot is gone", clones: clone(`"phase":"Succeeded","snapshotName":"snap"`), step: `{"status":{"phase":"Failed"}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := withFake(t)
			fake.AddPrefixResponse("kubectl get vmclone ", `{"items":[`+c.clones+`]}`, nil)
			step := "kubectl get vmsnapshot snap "
			if strings.Contains(c.clones, "restoreName") {
				step = "kubectl get vmrestore rest "
			}
			fake.AddPrefixResponse(step, c.step, c.err)
			got := newestCloneFailure("desks", "gnome-1")
			if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}
