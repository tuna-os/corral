package qemu

import (
	"strings"
	"testing"
)

func TestQEMUArgsSerialSocketKeepsTheLog(t *testing.T) {
	args := strings.Join(qemuArgs(generateUnitOpts{
		Name: "vm", Mem: "1G", SerialLog: "/v/serial.log", SerialSocket: "/v/serial.sock",
	}), " ")
	want := "-chardev socket,id=serial0,path=/v/serial.sock,server=on,wait=off,logfile=/v/serial.log,logappend=on -serial chardev:serial0"
	if !strings.Contains(args, want) {
		t.Errorf("args = %s\nwant %s", args, want)
	}
}

func TestQEMUArgsSerialIsOnlyALogByDefault(t *testing.T) {
	args := strings.Join(qemuArgs(generateUnitOpts{Name: "vm", Mem: "1G", SerialLog: "/v/serial.log"}), " ")
	if !strings.Contains(args, "-chardev file,id=serial0,path=/v/serial.log,append=on") {
		t.Errorf("args = %s", args)
	}
}
