package web

import (
	"errors"
	"net"
	"testing"
	"time"
)

// ?monitor=2 is the second monitor of Corral's display, and never the first
// screen or a server in the guest.
func TestRDPBridge_SecondMonitor(t *testing.T) {
	f := newRuledFixture(t)
	f.display(true)
	guest := &fakeConsoleDialer{err: errors.New("the guest")}
	consoleDialer = guest
	oldSecond := secondMonitorDial
	t.Cleanup(func() { secondMonitorDial = oldSecond })
	var dialed []string
	secondMonitorDial = func(_, ns, name string) (net.Conn, error) {
		dialed = append(dialed, ns+"/"+name)
		return nil, errors.New("no second monitor")
	}
	displayDial = func(_, _, _ string) (net.Conn, error) {
		t.Error("dialed the first screen")
		return nil, errors.New("no")
	}
	for _, rules := range [][]string{nil, {"usb"}} {
		f.rules(rules...)
		ws := f.dialAs(t, "/api/rdp/vdi/desk-1?monitor=2", ruleCallers["holder"])
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		if n, err := ws.Read(make([]byte, 1)); err == nil {
			t.Errorf("read %d bytes", n)
		}
	}
	if len(dialed) != 2 || dialed[0] != "vdi/desk-1" || guest.gotName != "" {
		t.Errorf("second monitor %v, guest %q", dialed, guest.gotName)
	}
}
