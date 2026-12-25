package vdi

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Releases as jobs (#953). A release first writes a mark on the claim's Lease,
// with a compare-and-swap. The mark does three things:
//
//   - Another broker process leaves the desktop alone, and nobody renews the
//     Lease: Release deletes the version of it that it has read.
//   - The holder cannot claim or start the desktop that is about to go.
//   - When the process dies, the mark stays, and the next broker takes the
//     release up once the time on the mark is over.
//
// A CT release swaps the Lease to CTReconcilerHolder, which does the same.

const annoRelease = "corral.dev/vdi-release"

// releaseJobLimit is how long a mark keeps other processes away. It is more than
// all the waits of a release: homeStopTimeout and two times cloneWaitTimeout.
const releaseJobLimit = 15 * time.Minute

// ErrReleasing refuses a desktop whose release was asked for or runs.
var ErrReleasing = errors.New("the desktop is being released, try again when that is done")

var (
	errNotDue    = errors.New("nothing asks for this release any more")
	errClaimOver = errors.New("the claim changed concurrently; not released")
	errClaimGone = fmt.Errorf("%w: nobody has it", errClaimOver)
)

// ReleaseMark says on a Lease that a broker releases the member.
type ReleaseMark struct {
	By    string    // the broker process
	Until time.Time // when another process may take the release up
}

// Asked reports that a release of the claim was asked for.
func (m ReleaseMark) Asked() bool { return m.By != "" }

func (m ReleaseMark) String() string {
	if !m.Asked() {
		return ""
	}
	return m.Until.UTC().Format(time.RFC3339Nano) + " " + m.By
}

// parseReleaseMark reads what String wrote. A mark that it cannot read has no
// time, so the release is taken up at once.
func parseReleaseMark(s string) ReleaseMark {
	until, by, ok := strings.Cut(s, " ")
	if at, err := time.Parse(time.RFC3339Nano, until); ok && err == nil {
		return ReleaseMark{By: by, Until: at}
	}
	return ReleaseMark{By: s}
}

// elsewhere reports a release that another process may still be running.
func (b *Broker) elsewhere(c MemberClaim) bool {
	return c.Release.Asked() && c.Release.By != b.id && b.now().Before(c.Release.Until)
}

// markRelease writes the mark on the claim c and returns the claim as it is
// after that. want, if not nil, sees the claim before each try.
func (b *Broker) markRelease(c MemberClaim, until time.Time, want func(MemberClaim) error) (MemberClaim, error) {
	for range 5 { // Reconcile and the update program write to the Lease too
		now, err := b.sameClaim(c)
		if err != nil {
			return c, err
		}
		if b.elsewhere(now) {
			return c, fmt.Errorf("%s: %w (by another Corral server)", c.Member.ID(), ErrReleasing)
		}
		if want != nil {
			if err := want(now); err != nil {
				return c, err
			}
		}
		now.Session, _ = b.sessionMarks(now)
		now.Release, now.RenewedAt = ReleaseMark{By: b.id, Until: until.UTC()}, b.now().UTC()
		if now.Duration <= 0 {
			now.Duration = claimDuration
		}
		saved, err := b.cluster.UpdateClaim(now)
		if err != nil {
			return c, fmt.Errorf("mark the claim on %s: %w", c.Member.ID(), err)
		}
		if !saved {
			continue
		}
		marked, err := b.sameClaim(c)
		if err == nil && marked.Release.By != b.id {
			err = fmt.Errorf("%s: %w (by another Corral server)", c.Member.ID(), ErrReleasing)
		}
		return marked, err
	}
	return c, fmt.Errorf("the claim on %s keeps changing, try again", c.Member.ID())
}

// sameClaim reads the claim c again. It fails when that claim is over.
func (b *Broker) sameClaim(c MemberClaim) (MemberClaim, error) {
	now, found, err := b.cluster.GetClaim(c.Member)
	switch {
	case err != nil:
		return c, fmt.Errorf("read claim of %s: %w", c.Member.ID(), err)
	case !found:
		return c, fmt.Errorf("%s: %w", c.Member.ID(), errClaimGone)
	case now.SessionID() != c.SessionID():
		return c, fmt.Errorf("%s: %w", c.Member.ID(), errClaimOver)
	}
	return now, nil
}

// unmarkRelease takes the mark of this process away after a release that
// failed: the holder keeps the desktop.
func (b *Broker) unmarkRelease(c MemberClaim) error {
	for range 5 {
		now, err := b.sameClaim(c)
		if errors.Is(err, errClaimOver) {
			return nil
		}
		if err != nil {
			return err
		}
		if now.Release.By != b.id {
			return nil
		}
		now.Release = ReleaseMark{}
		if saved, err := b.cluster.UpdateClaim(now); err != nil || saved {
			return err
		}
	}
	return fmt.Errorf("the claim on %s keeps changing", c.Member.ID())
}

// release marks the claim c and releases its member. If that fails, the holder
// keeps the desktop. If the process dies here, the mark stays.
func (b *Broker) release(c MemberClaim, want func(MemberClaim) error) (began bool, err error) {
	marked, err := b.markRelease(c, b.now().Add(releaseJobLimit), want)
	if err != nil {
		return false, err
	}
	if err := b.cluster.ReleaseMember(marked); err != nil {
		if markErr := b.unmarkRelease(c); markErr != nil {
			err = errors.Join(err, fmt.Errorf("the broker will try the release again: %w", markErr))
		}
		return true, err
	}
	return true, nil
}

// releaseNow releases c because a person asked for it, and returns when that is
// done. A release of the same claim that waits or runs already is the answer to
// this one too, and so is a claim that has gone in the meantime.
func (b *Broker) releaseNow(c MemberClaim) error {
	for {
		j, mine := b.jobs.start(c.Member.ID(), c.SessionID(), func(turn func() error) error {
			// The mark has no time while the release waits for its turn. So the
			// next broker takes it up at once if this one stops before that.
			if _, err := b.markRelease(c, b.now(), nil); err != nil {
				return err
			}
			if err := turn(); err != nil {
				return fmt.Errorf("%w: the release starts when it is back", err)
			}
			_, err := b.release(c, nil)
			return err
		})
		err := j.wait()
		if errors.Is(err, errClaimGone) && (mine || j.run == c.SessionID()) {
			return nil
		}
		if mine || j.run == c.SessionID() && !errors.Is(err, errNotDue) {
			return err
		}
	}
}

// due says why c has to be released now, or "" if it does not have to.
func (b *Broker) due(c MemberClaim) string {
	if c.Release.Asked() {
		return ReclaimUnfinished
	}
	marks, connected := b.sessionMarks(c)
	if at, reason := b.reclaimAt(c, marks, connected); reason != "" && !b.now().Before(at) {
		return reason
	}
	return ""
}

// startReclaim starts the release of a claim that is due. Until its turn comes,
// the person may be back, so it looks again then.
func (b *Broker) startReclaim(c MemberClaim) (j *job, mine bool) {
	return b.jobs.start(c.Member.ID(), c.SessionID(), func(turn func() error) error {
		if err := turn(); err != nil {
			return err
		}
		reason := ""
		began, err := b.release(c, func(now MemberClaim) error {
			if reason = b.due(now); reason == "" {
				return errNotDue
			}
			return nil
		})
		if began {
			b.record(c.poolRef(), AuditEvent{Action: "reclaim", Actor: ReclaimActor, Target: c.Member.ID(), Holder: c.Holder, Reason: reason, Err: err})
			if err != nil {
				err = fmt.Errorf("reclaim %s (%s): %w", c.Member.ID(), reason, err)
			}
		}
		return err
	})
}

// startUnfinished takes up a CT release that stopped after it took the claim
// from the person. ReleaseCTMember takes the Lease with a compare-and-swap, so
// one process gets it.
func (b *Broker) startUnfinished(c MemberClaim) (j *job, mine bool) {
	return b.jobs.start(c.Member.ID(), c.SessionID(), func(turn func() error) error {
		if err := turn(); err != nil {
			return err
		}
		now, err := b.sameClaim(c)
		if err != nil {
			return err
		}
		err = b.cluster.ReleaseMember(now)
		b.record(c.poolRef(), AuditEvent{Action: "reclaim", Actor: ReclaimActor, Target: c.Member.ID(), Reason: ReclaimUnfinished, Err: err})
		if err != nil {
			err = fmt.Errorf("reclaim %s (%s): %w", c.Member.ID(), ReclaimUnfinished, err)
		}
		return err
	})
}

// reclaimError is the error of a reclaim that somebody should hear about.
func reclaimError(err error) error {
	for _, fine := range []error{errNotDue, errClaimOver, errJobsStopped, ErrReleasing} {
		if errors.Is(err, fine) {
			return nil
		}
	}
	return err
}
