package vdi

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Releases and stops as jobs (#953, #957). Each of them first writes a mark on the claim's Lease,
// with a compare-and-swap. The mark does three things:
//
//   - Another broker process leaves the desktop alone, and nobody renews the
//     Lease: Release deletes the version of it that it has read.
//   - The holder cannot claim or start the desktop that is about to go or stop.
//   - When the process dies, the mark stays, and the next broker takes the
//     work up once the time on the mark is over. The mark says which work it
//     was, so that a stop never becomes a release.
//
// A CT release swaps the Lease to CTReconcilerHolder, which does the same.

const annoRelease = "corral.dev/vdi-release"

// releaseJobLimit is how long a mark keeps other processes away. It is more than
// all the waits of a release: homeStopTimeout and two times cloneWaitTimeout.
const releaseJobLimit = 15 * time.Minute

// markPatience is how long writing a mark may take. A mark that took longer has
// lost too much of its time, so it is written again.
const markPatience = time.Minute

// ErrReleasing refuses a desktop whose release was asked for or runs, and
// ErrStopping one that the policy is stopping. ErrUpdating refuses one that
// another program updates.
var (
	ErrReleasing = errors.New("the desktop is being released, try again when that is done")
	ErrStopping  = errors.New("the desktop is being stopped, try again when that is done")
	ErrUpdating  = errors.New("the desktop is being updated, try again in some minutes")
)

var (
	errNotDue    = errors.New("nothing asks for this release any more")
	errClaimOver = errors.New("the claim changed concurrently; not released")
	errClaimGone = fmt.Errorf("%w: nobody has it", errClaimOver)
)

// ReleaseMark says on a Lease that a broker releases or stops the member.
type ReleaseMark struct {
	By    string    // the broker process
	Until time.Time // when another process may take the work up
	// Action is ActionRelease, ActionStop or ActionUpdate. Empty if the mark does not say it.
	Action string
}

// Asked reports that a release or a stop of the claim was asked for.
func (m ReleaseMark) Asked() bool { return m.By != "" }

// Busy is the error for a person who wants the desktop now.
func (m ReleaseMark) Busy() error {
	switch m.Action {
	case ActionStop:
		return ErrStopping
	case ActionUpdate:
		return ErrUpdating
	}
	return ErrReleasing
}

func (m ReleaseMark) String() string {
	if !m.Asked() {
		return ""
	}
	return strings.TrimSpace(m.Until.UTC().Format(time.RFC3339Nano) + " " + m.By + " " + m.Action)
}

// parseReleaseMark reads what String wrote. A mark that it cannot read has no
// time, so the work is taken up at once, and no action; see decide.
func parseReleaseMark(s string) ReleaseMark {
	until, by, ok := strings.Cut(s, " ")
	at, err := time.Parse(time.RFC3339Nano, until)
	if !ok || err != nil {
		return ReleaseMark{By: s}
	}
	by, action, _ := strings.Cut(by, " ")
	if action != ActionRelease && action != ActionStop && action != ActionUpdate {
		action = ""
	}
	return ReleaseMark{By: by, Until: at, Action: action}
}

// elsewhere reports a release or a stop that another process may still be running.
func (b *Broker) elsewhere(c MemberClaim) bool {
	return c.Release.Asked() && c.Release.By != b.id && b.now().Before(c.Release.Until)
}

// updating reports that another program updates the desktop. It runs then, and
// restarts without a warning, so its holder must not open it.
func (b *Broker) updating(c MemberClaim) bool {
	return c.Release.Action == ActionUpdate && b.elsewhere(c)
}

// markRelease writes the mark on the claim c and returns the claim as it is
// after that. The mark holds for limit from now. want sees the claim before each try and says the action. Without
// it, the action is ActionRelease.
func (b *Broker) markRelease(c MemberClaim, limit time.Duration, want func(MemberClaim) (action string, err error)) (MemberClaim, error) {
	for range 5 { // Reconcile and the update program write to the Lease too
		now, err := b.sameClaim(c)
		if err != nil {
			return c, err
		}
		if b.elsewhere(now) {
			return c, fmt.Errorf("%s: %w (by another Corral server)", c.Member.ID(), now.Release.Busy())
		}
		action := ActionRelease
		if want != nil {
			if action, err = want(now); err != nil {
				return c, err
			}
		}
		if c.Wipe != "" { // before anything is deleted, so that a retry knows it
			now.Golden, now.Wipe = c.Golden, c.Wipe
		}
		now.Session, _ = b.sessionMarks(now)
		now.RenewedAt = b.now().UTC()
		now.Release = ReleaseMark{By: b.id, Until: now.RenewedAt.Add(limit), Action: action}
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
			err = fmt.Errorf("%s: %w (by another Corral server)", c.Member.ID(), marked.Release.Busy())
		}
		if err == nil && limit > 0 && b.now().Sub(now.RenewedAt) > markPatience {
			// Others would take the work up before it can end. The decision stands.
			want = func(MemberClaim) (string, error) { return action, nil }
			continue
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

// unmarkRelease takes the mark of this process away after a stop, or after a
// release that failed: the holder keeps the desktop. The same write records the
// session, with the time of the stop.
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
		now.Session, _ = b.sessionMarks(now)
		if saved, err := b.cluster.UpdateClaim(now); err != nil || saved {
			return err
		}
	}
	return fmt.Errorf("the claim on %s keeps changing", c.Member.ID())
}

// release marks the claim c and releases its member. If that fails, the holder
// keeps the desktop. If the process dies here, the mark stays. It also stays if only
// the storage is slow: the old desktop is gone then, so the holder has nothing to keep,
// and the next pass goes on.
func (b *Broker) release(c MemberClaim) error {
	marked, err := b.markRelease(c, releaseJobLimit, nil)
	if err != nil {
		return err
	}
	return b.releaseMarked(marked)
}

func (b *Broker) releaseMarked(c MemberClaim) error {
	err := b.cluster.ReleaseMember(c)
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrCloneSlow) {
		// Without time on the mark, any broker goes on at once. If this write fails,
		// the time runs out by itself.
		err = fmt.Errorf("%w; Corral goes on with it by itself", err)
		if _, markErr := b.markRelease(c, 0, nil); markErr != nil {
			err = errors.Join(err, markErr)
		}
		return err
	}
	if markErr := b.unmarkRelease(c); markErr != nil {
		err = errors.Join(err, fmt.Errorf("the broker will try the release again: %w", markErr))
	}
	return err
}

// releaseNow releases c because a person asked for it, and returns when that is
// done. A release of the same claim that waits or runs already is the answer to
// this one too, and so is a claim that has gone in the meantime. A stop is not: the
// release comes after it.
func (b *Broker) releaseNow(c MemberClaim) error {
	for {
		j, mine := b.jobs.start(c.Member.ID(), c.SessionID(), func(turn func() error) error {
			// The mark has no time while the release waits for its turn. So the
			// next broker takes it up at once if this one stops before that.
			if _, err := b.markRelease(c, 0, nil); err != nil {
				return err
			}
			if err := turn(); err != nil {
				return fmt.Errorf("%w: the release starts when it is back", err)
			}
			return b.release(c)
		})
		err := j.wait()
		if stopped := (*stopEnded)(nil); errors.As(err, &stopped) {
			continue
		}
		if errors.Is(err, errClaimGone) && (mine || j.run == c.SessionID()) {
			return nil
		}
		if mine || j.run == c.SessionID() && !errors.Is(err, errNotDue) {
			return err
		}
	}
}

// due reports that c has to be released or stopped now.
func (b *Broker) due(c MemberClaim) bool { return c.Release.Asked() || b.overdue(c) != "" }

// overdue says why the policy ends the session of c now, or "" if it does not.
// It never does for a desktop that it has stopped.
func (b *Broker) overdue(c MemberClaim) string {
	marks, connected := b.sessionMarks(c)
	if at, reason := b.reclaimAt(c, marks, connected); reason != "" && !b.now().Before(at) {
		return reason
	}
	return ""
}

// cameBack counts a claim or a start of a persistent desktop as a new session if
// the policy is about to stop it. The stop then does not happen, or runs already,
// which is the error.
func (b *Broker) cameBack(c MemberClaim, state MemberState) error {
	if state.Phase == phaseUnknown || state.Ephemeral || b.overdue(c) == "" {
		return nil
	}
	b.noteStart(c)
	// stopMarked writes its mark and then looks for the start. So one of the
	// two sees the other.
	now, err := b.sameClaim(c)
	switch {
	case errors.Is(err, errClaimOver): // a release ended it just now
		return fmt.Errorf("%s: %w", c.Member.ID(), ErrReleasing)
	case err != nil:
		return err
	case now.Release.Asked():
		return fmt.Errorf("%s: %w", c.Member.ID(), now.Release.Busy())
	}
	return nil
}

// reclaim is what the broker found out about a claim whose session is over.
type reclaim struct {
	reason   string
	takenUp  bool // another job began it
	state    MemberState
	stateErr error
}

// decide says what happens to c, which is due. Only an ephemeral desktop goes
// back to its pool. A persistent one has the files of its person, so it stops and
// stays claimed. That is also the answer if the cluster does not say which of them
// it is.
//
// What another job began goes on as it was begun. A mark that does not say what
// that was is no reason to take a persistent desktop away.
func (b *Broker) decide(c MemberClaim) (r reclaim, action string, err error) {
	if !b.due(c) {
		return r, "", errNotDue
	}
	r.takenUp, action = c.Release.Asked(), c.Release.Action
	if action != ActionRelease {
		r.state, r.stateErr = b.cluster.MemberState(c)
	}
	if action == "" || action == ActionUpdate { // the program that updated it is gone
		action = ActionStop
		if c.Member.Kind == PoolKindCT || r.stateErr == nil && r.state.Ephemeral {
			action = ActionRelease
		}
	}
	switch {
	case !r.takenUp:
		r.reason = b.overdue(c)
	case action == ActionStop:
		r.reason = ReclaimUnfinishedStop
	default:
		r.reason = ReclaimUnfinished
	}
	if r.reason == "" { // the person came back just now
		return r, "", errNotDue
	}
	return r, action, nil
}

// startReclaim starts the stop or release of a claim that is due. Until its turn
// comes, the person may be back, so endSession looks again then.
func (b *Broker) startReclaim(c MemberClaim) (j *job, mine bool) {
	return b.jobs.start(c.Member.ID(), c.SessionID(), func(turn func() error) error {
		if err := turn(); err != nil {
			return err
		}
		return b.endSession(c)
	})
}

// endSession stops or releases the member of c, if c is still due.
func (b *Broker) endSession(c MemberClaim) error {
	var r reclaim
	marked, err := b.markRelease(c, releaseJobLimit, func(now MemberClaim) (action string, err error) {
		r, action, err = b.decide(now)
		return action, err
	})
	if err != nil {
		return err
	}
	if marked.Release.Action == ActionStop {
		return &stopEnded{b.stopMarked(marked, r)}
	}
	err = b.releaseMarked(marked)
	b.record(c.poolRef(), AuditEvent{Action: "reclaim", Actor: ReclaimActor, Target: c.Member.ID(), Holder: c.Holder, Reason: r.reason, Err: err})
	if err != nil {
		err = fmt.Errorf("reclaim %s (%s): %w", c.Member.ID(), r.reason, err)
	}
	return err
}

// stopEnded is the result of a job that stopped a desktop and left it to its
// person. err is nil if that worked.
type stopEnded struct{ err error }

func (s *stopEnded) Error() string {
	if s.err == nil {
		return "the desktop stopped"
	}
	return s.err.Error()
}

func (s *stopEnded) Unwrap() error { return s.err }

// stopMarked stops the member of c, which has the mark, and leaves it to its
// person with all disks. Then the mark goes, and the time of the stop comes in the
// same write. If the process dies before that, the next broker stops the desktop
// again, which changes nothing. If the stop fails, the next pass tries it again.
func (b *Broker) stopMarked(c MemberClaim, r reclaim) error {
	unmark := func() error {
		if err := b.unmarkRelease(c); err != nil {
			return fmt.Errorf("the broker will stop %s again: %w", c.Member.ID(), err)
		}
		return nil
	}
	if !r.takenUp && b.overdue(c) == "" { // the person came back before the mark
		if err := unmark(); err != nil {
			return err
		}
		return errNotDue
	}
	marks, _ := b.sessionMarks(c)
	known := !marks.StoppedAt.IsZero() || r.state.Stopped && !r.takenUp
	err := b.cluster.StopMember(c)
	if err != nil || !known {
		b.record(c.poolRef(), AuditEvent{Action: "stop", Actor: ReclaimActor, Target: c.Member.ID(), Holder: c.Holder, Reason: r.reason, Err: err})
	}
	if err = errors.Join(r.stateErr, err); err != nil {
		err = fmt.Errorf("stop %s (%s): %w", c.Member.ID(), r.reason, err)
	} else if !r.state.Ephemeral { // else the next pass releases it
		b.noteStop(c)
	}
	return errors.Join(err, unmark())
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
	if stopped := (*stopEnded)(nil); errors.As(err, &stopped) {
		err = stopped.err
	}
	for _, fine := range []error{errNotDue, errClaimOver, errJobsStopped, ErrReleasing, ErrStopping} {
		if errors.Is(err, fine) {
			return nil
		}
	}
	return err
}
