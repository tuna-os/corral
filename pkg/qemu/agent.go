package qemu

import (
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/vdagent"
)

// agentSocket is this computer's end of the guest agent's port.
const agentSocket = "vda.sock"

func agentArgs(dir string) []string {
	socket := strings.ReplaceAll(filepath.Join(dir, agentSocket), ",", ",,")
	return []string{"-device", "virtio-serial-pci,id=agent0",
		"-chardev", "socket,id=vdagent0,path=" + socket + ",server=on,wait=off",
		"-device", "virtserialport,bus=agent0.0,chardev=vdagent0,name=" + vdagent.Port}
}

var (
	agentsMu sync.Mutex
	agents   = map[string]*vdagent.Agent{}
)

// Agent is the connection to a running VM's guest agent. There is one for each
// VM, because QEMU takes one at a time. It must exist before the guest copies
// something: the agent says so once, and only to who listens.
func Agent(name string) (*vdagent.Agent, error) {
	if err := CheckVMName(name); err != nil {
		return nil, err
	}
	agentsMu.Lock()
	defer agentsMu.Unlock()
	if a := agents[name]; a != nil && a.Alive() {
		return a, nil
	}
	delete(agents, name)
	conn, err := net.DialTimeout("unix", filepath.Join(VMHome(), name, agentSocket), time.Second)
	if err != nil {
		// Off, without the clipboard setting, or started by an older version.
		return nil, vdagent.ErrNoAgent
	}
	a := vdagent.New(conn)
	agents[name] = a
	return a, nil
}
