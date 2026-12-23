package build

import (
	"errors"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

func TestInspect(t *testing.T) {
	id, digest := strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, out string
		err       error
		want      Identity
		wantErr   bool
	}{
		{name: "complete", out: id + " " + digest + "\n", want: Identity{ID: "sha256:" + id, Digest: digest}},
		{name: "no digest is not a complete identity", out: id + " <none>\n", want: Identity{ID: "sha256:" + id}, wantErr: true},
		{name: "empty output", wantErr: true},
		{name: "podman fails", err: errors.New("no such image"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			SetRunner(inspectRunner{out: tc.out, err: tc.err})
			t.Cleanup(func() { SetRunner(shell.Real{}) })
			got, err := Inspect("quay.io/x/y:latest", false)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Errorf("Inspect = %+v, %v; want %+v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

type inspectRunner struct {
	shell.Runner
	out string
	err error
}

func (r inspectRunner) Run(string, ...string) ([]byte, error) { return []byte(r.out), r.err }
