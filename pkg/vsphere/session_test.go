package vsphere

import (
	"context"
	"testing"

	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/simulator"
)

// The dashboard's client outlives its vCenter session.
func TestConnectLogsInAgainAfterTheSessionEnds(t *testing.T) {
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(model.Remove)
	server := model.Service.NewServer()
	t.Cleanup(server.Close)
	previous := sessionCheck
	sessionCheck = 0
	t.Cleanup(func() { sessionCheck = previous })

	password, _ := server.URL.User.Password()
	client, err := New(Config{Host: "http://" + server.URL.Host, Username: server.URL.User.Username(), Password: password})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.List(); err != nil {
		t.Fatalf("first list: %v", err)
	}
	if err := session.NewManager(client.vim).Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	vms, err := client.List()
	if err != nil || len(vms) == 0 {
		t.Errorf("list after the session ended = %d VMs, %v", len(vms), err)
	}
}
