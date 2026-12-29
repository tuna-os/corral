package vdi

import (
	"fmt"
	"strings"
	"time"
)

// Admins may open the desktop of every person (RFC-0006). The person can see it: a
// visit is in the audit log, and the desktop says who opened it last, and when.
//
// A page asks for a console again and again, so within visitAgain the same admin
// counts once.

const (
	annoVisit  = "corral.dev/vdi-visit"
	visitAgain = 10 * time.Minute
)

// VisitMark says which admin opened the desktop of somebody else last.
type VisitMark struct {
	By string
	At time.Time
}

func (m VisitMark) String() string {
	if m.By == "" {
		return ""
	}
	return m.At.UTC().Format(time.RFC3339) + " " + m.By
}

func parseVisitMark(s string) VisitMark {
	at, by, _ := strings.Cut(s, " ")
	t, err := time.Parse(time.RFC3339, at)
	if err != nil || by == "" {
		return VisitMark{}
	}
	return VisitMark{By: by, At: t}
}

// noteVisit records that the admin a opens the desktop of c. If that cannot be
// written, the console does not open: the person would not hear of it.
func (b *Broker) noteVisit(a Actor, c MemberClaim) error {
	who := a.Identity
	if who == "" {
		who = "an admin"
	}
	for range 5 { // Reconcile and the update program write to the Lease too
		now, err := b.sameClaim(c)
		if err != nil {
			return err
		}
		if now.Release.Asked() { // it goes on with the claim as it is
			return nil
		}
		if now.Visit.By == who && b.now().Sub(now.Visit.At) < visitAgain {
			return nil
		}
		now.Visit = VisitMark{By: who, At: b.now().UTC()}
		saved, err := b.cluster.UpdateClaim(now)
		if err != nil {
			return fmt.Errorf("record the visit of an admin on %s: %w", c.Member.ID(), err)
		}
		if saved {
			b.record(c.poolRef(), AuditEvent{Action: "visit", Actor: who, Target: c.Member.ID(), Holder: c.Holder})
			return nil
		}
	}
	return fmt.Errorf("the claim on %s keeps changing, try again", c.Member.ID())
}

// lastUsed is when the last console of the desktop closed, or when it opened if it is
// open. It is nil if none was open since the claim.
func lastUsed(c MemberClaim, marks SessionMarks) *time.Time {
	at := latest(marks.DisconnectedAt, latest(marks.ConnectedAt, c.Session.DisconnectedAt))
	if at.IsZero() || at.Before(c.AcquiredAt) {
		return nil
	}
	return &at
}
