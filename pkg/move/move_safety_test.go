package move

// What a move must never do: replace an instance, copy a disk that is still
// being written, or delete data it did not copy.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/snapshot"
	"github.com/tuna-os/corral/pkg/types"
)

func TestPreflightRefusesADestinationNameThatIsTaken(t *testing.T) {
	s := newStub(t)
	s.existing["qemu/web-1"] = types.VM{Name: "web-1", Backend: "qemu"}
	mustRefuse(t, Preflight(sourceVM(), to("qemu")), "already has an instance named web-1")

	renamed := to("qemu")
	renamed.Name = "web-2"
	if p := Preflight(sourceVM(), renamed); !p.OK() {
		t.Fatalf("a free name must be accepted: %s", refusalText(p))
	}
}

func TestPreflightRefusesWhenTheDestinationCannotBeListed(t *testing.T) {
	s := newStub(t)
	s.findErr = errors.New("connection refused")
	mustRefuse(t, Preflight(sourceVM(), to("qemu")), "could not check whether")
}

func TestPreflightNamesTheDisksThatStayBehind(t *testing.T) {
	s := newStub(t)
	s.disks = []string{"vda", "vdb"}
	p := Preflight(sourceVM(), to("qemu"))
	if !p.OK() {
		t.Fatalf("the source is kept, so this move is allowed: %s", refusalText(p))
	}
	if !strings.Contains(strings.Join(p.Dropped, "\n"), "vda, vdb") {
		t.Fatalf("the disks are not named: %v", p.Dropped)
	}

	deleting := to("qemu")
	deleting.DeleteSource = true
	mustRefuse(t, Preflight(sourceVM(), deleting), "would lose the others")
}

func TestPreflightDoesNotDeleteASourceWhoseDisksAreUnknown(t *testing.T) {
	s := newStub(t)
	s.disksErr = errors.New("no answer")
	if p := Preflight(sourceVM(), to("qemu")); !p.OK() || !strings.Contains(warningText(p), "could not list the source's disks") {
		t.Fatalf("ok=%v warnings=%v", p.OK(), p.Warnings)
	}
	deleting := to("qemu")
	deleting.DeleteSource = true
	mustRefuse(t, Preflight(sourceVM(), deleting), "could not list the disks")
}

// movePlan is an accepted plan for a running source that is to be deleted.
func movePlan(t *testing.T) Plan {
	t.Helper()
	src := sourceVM()
	src.VM.Running = true
	target := to("qemu")
	target.DeleteSource = true
	plan := Preflight(src, target)
	if !plan.OK() {
		t.Fatalf("refused: %s", refusalText(plan))
	}
	return plan
}

func TestExecuteKeepsTheSource(t *testing.T) {
	for _, tc := range []struct {
		name     string
		arrange  func(*stub)
		want     string
		ingested int
	}{
		{"the name was taken after the preflight", func(s *stub) {
			s.existing["qemu/web-1"] = types.VM{Name: "web-1"}
		}, "never replaces one", 0},
		{"the guest does not shut down", func(s *stub) { s.neverStops = true }, "did not shut down", 0},
		{"the copy was taken from a running guest", func(s *stub) { s.consistency = snapshot.Crash }, "was running while", 0},
		{"the destination does not list the new instance", func(s *stub) { s.lostIngest = true }, "does not list web-1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStub(t)
			plan := movePlan(t)
			tc.arrange(s)
			_, err := Execute(context.Background(), plan, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(s.ingested) != tc.ingested || len(s.deleted) != 0 {
				t.Fatalf("ingested %v, deleted %v", s.ingested, s.deleted)
			}
		})
	}
}

func TestExecuteStopsWaitingWhenCancelled(t *testing.T) {
	s := newStub(t)
	plan := movePlan(t)
	s.neverStops = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Execute(ctx, plan, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestPreflightRefusesAPathAsAName(t *testing.T) {
	newStub(t)
	dst := to("qemu")
	dst.Name = "../../escape"
	mustRefuse(t, Preflight(sourceVM(), dst), "is not a name")
}
