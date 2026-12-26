package demo

import (
	"testing"
	"time"
)

// The updates of the demo desktops end by themselves.
func TestDesktopUpdatesEnd(t *testing.T) {
	d := newDemoCluster()
	d.addDesktopPools("you@example.com", "ben@example.com")
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	d.desks.now = func() time.Time { return now }
	d.advance()

	mine := d.desks.leases["corral-vdi-office-1"]
	mine.Annotations[nowMark] = mine.Annotations[readyMark] // the yes
	d.advance()
	now = now.Add(restartTime)
	d.advance()
	if mine.Annotations[readyMark] != "" || mine.Annotations[nowMark] != "" {
		t.Errorf("the update after a yes did not end: %v", mine.Annotations)
	}

	now = now.Add(awayTime)
	d.advance()
	other := d.desks.leases["corral-vdi-office-2"]
	if other.Annotations[releaseMark] != "" || other.Annotations[stoppedMark] == "" {
		t.Errorf("the update of the desktop that nobody uses did not end: %v", other.Annotations)
	}
	if v := d.find("office-2", poolNS); v.Status != "Stopped" {
		t.Errorf("office-2 is %s", v.Status)
	}
	if d.desks.leases["corral-vdi-lab-3"] != nil {
		t.Error("the free desktop is still reserved")
	}
}
