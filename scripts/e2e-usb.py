#!/usr/bin/env python3
"""USB devices from one computer to a VM, end to end, without any hardware.

    CGO_ENABLED=0 go build -o corral . && scripts/e2e-usb.py ./corral

Two VMs run. "person" plays the computer of a person: QEMU gives it a USB stick
and a keyboard, so it has real files in /dev/bus/usb and the real USB drivers
of Linux. "guest" plays the KubeVirt VM: it has KubeVirt's kind of USB port, a
usb-redir device on a socket. Between them is `corral web`, with two small
programs in place of kubectl and virtctl, because there is no cluster.

Needs Debian or Ubuntu with qemu-system-x86, kmod, cpio and zstd. It downloads
a kernel and busybox with apt-get, and installs nothing. KVM is used if it is
there; it takes about a minute without.
"""

import base64
import glob
import hashlib
import json
import os
import re
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time

MODULES = "xhci-pci usb-storage usbhid hid-generic evdev"
STICK, KEYBOARD = "46f4:0001", "0627:0001"
PORT = 18006

KUBECTL = """#!/bin/sh
case "$*" in
*"get vms"*) echo '{"items":[{"metadata":{"name":"desk","namespace":"vms"},"status":{"ready":true,"printableStatus":"Running"}}]}' ;;
*) echo '{"items":[]}' ;;
esac
"""

VIRTCTL = """#!/usr/bin/env python3
import shutil, socket, sys, threading
assert "usbredir desk -n vms --no-launch" in " ".join(sys.argv), sys.argv
vm = socket.socket(socket.AF_UNIX)
vm.connect(SOCKET)
listener = socket.create_server(("127.0.0.1", 0))
print("User can connect usbredir client at: 127.0.0.1:%d" % listener.getsockname()[1], file=sys.stderr, flush=True)
client, _ = listener.accept()
def copy(a, b):
    try:
        while data := a.recv(65536):
            b.sendall(data)
    except OSError:
        pass
    for s in (a, b):
        try:
            s.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass
threading.Thread(target=copy, args=(client, vm), daemon=True).start()
copy(vm, client)
"""

INIT = """#!/bin/sh
export PATH=/bin HOME=/root
mount -t proc proc /proc; mount -t sysfs sys /sys; mount -t devtmpfs dev /dev
exec >/dev/ttyS0 2>&1 </dev/ttyS0
for m in %s; do modprobe $m; done
ifconfig lo 127.0.0.1 up
ifconfig eth0 10.0.2.15 netmask 255.255.255.0 up
echo "=== ready"
sh -i
""" % MODULES


def sh(*args, **kwargs):
    return subprocess.run(args, check=True, stdout=subprocess.PIPE, text=True, **kwargs).stdout


def fetch(work):
    """Downloads a kernel, its modules and busybox. Returns kernel and root."""
    debs, root = os.path.join(work, "debs"), os.path.join(work, "root")
    os.mkdir(debs)
    names = sh("apt-cache", "search", "--names-only", r"^linux-image-[0-9.-]+-(generic|amd64)$").split("\n")
    versions = sorted((n.split()[0].removeprefix("linux-image-") for n in names if n),
                      key=lambda v: [int(n) for n in re.findall(r"\d+", v)])
    version = versions[-1]
    known = sh("apt-cache", "pkgnames", "linux-modules").split()
    extra = [p for p in (f"linux-modules-{version}", f"linux-modules-extra-{version}") if p in known]
    sh("apt-get", "download", f"linux-image-{version}", "busybox-static", *extra, cwd=debs)
    tree = os.path.join(work, "tree")
    for deb in glob.glob(os.path.join(debs, "*.deb")):
        sh("dpkg-deb", "-x", deb, tree)
    # Newer packages have /usr/lib/modules.
    if not os.path.isdir(f"{tree}/lib/modules"):
        shutil.move(f"{tree}/usr/lib/modules", f"{tree}/lib/modules")
    sh("depmod", "-b", tree, version)

    for d in ("bin", "proc", "sys", "dev", "tmp", "root", "etc"):
        os.makedirs(os.path.join(root, d))
    busybox = next(p for p in (f"{tree}/bin/busybox", f"{tree}/usr/bin/busybox") if os.path.exists(p))
    shutil.copy(busybox, f"{root}/bin/busybox")
    for applet in sh(busybox, "--list").split():
        if applet != "busybox":
            os.symlink("busybox", f"{root}/bin/{applet}")
    for module in MODULES.split():
        shown = subprocess.run(["modprobe", "-d", tree, "-S", version, "--show-depends", module],
                               stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True).stdout
        for line in shown.splitlines():
            if not line.startswith("insmod"):
                continue  # It is part of the kernel.
            source = line.split()[1]
            target = root + re.sub(r"\.(zst|xz)$", "", source.removeprefix(tree))
            os.makedirs(os.path.dirname(target), exist_ok=True)
            tool = {".zst": "zstd", ".xz": "xz"}.get(os.path.splitext(source)[1])
            with open(target, "wb") as out:
                subprocess.run([tool, "-dc", source] if tool else ["cat", source], check=True, stdout=out)
    for index in ("order", "builtin", "builtin.modinfo"):
        shutil.copy(f"{tree}/lib/modules/{version}/modules.{index}", f"{root}/lib/modules/{version}/")
    sh("depmod", "-b", root, version)
    with open(f"{root}/init", "w") as f:
        f.write(INIT)
    os.chmod(f"{root}/init", 0o755)
    return f"{tree}/boot/vmlinuz-{version}", root


def pack(root, target):
    subprocess.run(f"find . | cpio -o -H newc --quiet | gzip -1 >{target}", shell=True, check=True, cwd=root)


class VM:
    def __init__(self, name, kernel, initrd, args):
        self.name, self.text, self.count = name, "", 0
        accel = ["-accel", "kvm", "-cpu", "host"] if os.access("/dev/kvm", os.W_OK) else []
        self.process = subprocess.Popen(
            ["qemu-system-x86_64", *accel, "-machine", "pc,i8042=off", "-display", "none",
             "-m", "1024",  # Linux gives half of it to the files, and corral is large.
             "-no-reboot", "-serial", "stdio", "-kernel", kernel, "-initrd", initrd,
             "-append", "console=ttyS0 loglevel=4 panic=1", *args],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        threading.Thread(target=self.read, daemon=True).start()

    def read(self):
        while data := os.read(self.process.stdout.fileno(), 65536):
            self.text += data.decode("latin1").replace("\r", "")

    def wait(self, pattern, seconds, start=0):
        end = time.time() + seconds
        while time.time() < end:
            if match := re.search(pattern, self.text[start:], re.S):
                return match
            if self.process.poll() is not None:
                raise SystemExit(f"{self.name}: QEMU ended with {self.process.returncode} after\n{self.text[-4000:]}")
            time.sleep(0.05)
        raise SystemExit(f"{self.name}: no {pattern!r} after\n{self.text[-4000:]}")

    def run(self, command, seconds=60, quiet=False):
        """Runs a command and returns what it prints."""
        self.count += 1
        start = len(self.text)
        # The marks are not in the echo of the command.
        self.process.stdin.write(f"echo A''A{self.count}; {command}; echo Z''Z{self.count}\n".encode())
        self.process.stdin.flush()
        found = self.wait(rf"AA{self.count}\n(.*?)ZZ{self.count}\n", seconds, start)[1]
        if not quiet:
            print(f"--- {self.name}: {command}\n{found}", flush=True)
        return found

    def until(self, command, pattern, seconds=30):
        """Repeats a command until its output has the pattern."""
        end = time.time() + seconds
        while not re.search(pattern, found := self.run(command, quiet=True)):
            if time.time() > end:
                raise SystemExit(f"{self.name}: {command} never shows {pattern!r}, but\n{found}")
            time.sleep(1)
        print(f"--- {self.name}: {command}\n{found}", flush=True)
        return found


def monitor(path, command, **arguments):
    with socket.socket(socket.AF_UNIX) as s:
        s.connect(path)
        lines = s.makefile("rw")
        lines.readline()
        for request in ({"execute": "qmp_capabilities"}, {"execute": command, "arguments": arguments}):
            lines.write(json.dumps(request) + "\n")
            lines.flush()
            while "event" in (answer := json.loads(lines.readline())):
                pass
            assert "return" in answer, answer


def check(what, ok):
    if not ok:
        raise SystemExit(f"FAILED: {what}")
    print(f"ok: {what}", flush=True)


def scenario(person, guest, disk, qmp):
    person.wait("=== ready", 240)
    guest.wait("=== ready", 240)
    person.until("corral usb list", f"{STICK}(.|\n)*{KEYBOARD}|{KEYBOARD}(.|\n)*{STICK}")
    person.until("ls /dev/sda", "^/dev/sda\n")
    person.run(f"corral peer add lab http://10.0.2.2:{PORT} --token secret")

    # A stick, with the command.
    person.run(f"(corral usb attach lab/desk {STICK} >/tmp/log 2>&1 &)")
    guest.until("ls /dev/sda", "^/dev/sda\n")
    check("the person's computer does not have the stick", "/dev/sda\n" not in person.run("ls /dev/sd* 2>/dev/null"))
    check("the guest reads what is on the stick", hashlib.md5(disk).hexdigest() in guest.run("md5sum /dev/sda", 200))
    guest.run("echo written in the guest >/dev/sda; sync")
    person.run("killall -INT corral")
    person.until("cat /dev/sda | head -c 20", "written in the guest")
    check("the stick is back, with what the guest wrote", True)
    guest.until("ls /dev/sd* 2>&1", "No such file")

    # A keyboard, the way of the GNOME app: through its own server.
    person.run("(sleep 1000 | CORRAL_DESKTOP=1 corral web --addr 127.0.0.1:8006 >/tmp/web 2>&1 &)")
    person.until("wget -qO /dev/null http://127.0.0.1:8006/healthz && echo up", "^up")
    share = {"server": f"http://10.0.2.2:{PORT}", "token": "secret", "namespace": "vms", "name": "desk",
             "context": "prod", "device": {"vendor": 0x0627, "product": 0x0001, "name": "Keyboard"}}
    url = "http://127.0.0.1:8006/api/local/usb/remote"
    check("the app's server shares the keyboard",
          '"active":true' in person.run(f"wget -qO- --post-data '{json.dumps(share)}' {url}"))
    guest.until("grep -c 'USB Keyboard' /proc/bus/input/devices", "1")
    guest.until("ls -d /sys/bus/usb/devices/*/*/input/input*/event*", "event[0-9]+\n")
    guest.run("for e in /sys/bus/usb/devices/*/*/input/input*/event*; do (cat /dev/input/${e##*/} >/tmp/keys &); done")
    guest.until("ps", "cat /dev/input/event")
    for key in "usb":
        monitor(qmp, "send-key", keys=[{"type": "qcode", "data": key}])
        time.sleep(0.5)
    events = base64.b64decode(guest.until("base64 /tmp/keys", "[A-Za-z0-9+/]{70}"))
    # An event is a time of 16 bytes, a type, a code and a value. Type 1 is a
    # key, with the value 1 when it goes down.
    keys = [code for kind, code, value in struct.iter_unpack("<16xHHi", events) if (kind, value) == (1, 1)]
    print("keys that went down:", keys, "(u is 22, s is 31, b is 48)")
    check("the guest sees the keys", keys == [22, 31, 48])
    monitor(qmp, "device_del", id="keyboard")
    person.until(f"wget -qO- {url}", '"active":false,"error":"the USB device was unplugged"')
    guest.until("grep -c 'USB Keyboard' /proc/bus/input/devices", "0")
    check("a device that is pulled out leaves the guest", True)


def main():
    corral = os.path.abspath(sys.argv[1])
    processes = []
    with tempfile.TemporaryDirectory(prefix="corral-usb-") as work:
        kernel, root = fetch(work)
        pack(root, f"{work}/guest.gz")
        shutil.copy(corral, f"{root}/bin/corral")
        pack(root, f"{work}/person.gz")
        disk = os.urandom(1 << 20) * 16
        with open(f"{work}/stick.img", "wb") as f:
            f.write(disk)
        usb, qmp, fakes = f"{work}/usb.sock", f"{work}/qmp.sock", f"{work}/fakes"
        os.mkdir(fakes)
        for name, text in (("kubectl", KUBECTL), ("virtctl", VIRTCTL.replace("SOCKET)", repr(usb) + ")"))):
            with open(f"{fakes}/{name}", "w") as f:
                f.write(text)
            os.chmod(f"{fakes}/{name}", 0o755)
        env = dict(os.environ, HOME=f"{work}/home", PATH=f"{fakes}:{os.environ['PATH']}",
                   CORRAL_USB="1", CORRAL_AUTH_REQUIRED="1", CORRAL_PEER_TOKEN="secret")
        env.pop("XDG_CONFIG_HOME", None)
        os.mkdir(env["HOME"])
        sh(corral, "context", "add", "prod", "--backend", "kubevirt", "--context", "prod", env=env)
        try:
            processes.append(subprocess.Popen(
                [corral, "web", "--addr", f"127.0.0.1:{PORT}", "--allowed-host", f"10.0.2.2:{PORT}"], env=env))
            guest = VM("guest", kernel, f"{work}/guest.gz",
                       ["-nic", "none", "-device", "qemu-xhci", "-chardev", f"socket,id=usb,path={usb},server=on,wait=off",
                        "-device", "usb-redir,chardev=usb"])
            processes.append(guest.process)
            person = VM("person", kernel, f"{work}/person.gz",
                        ["-nic", "user,model=virtio-net-pci", "-device", "qemu-xhci",
                         "-qmp", f"unix:{qmp},server=on,wait=off",
                         "-drive", f"if=none,id=stick,file={work}/stick.img,format=raw",
                         "-device", "usb-storage,drive=stick,serial=S1", "-device", "usb-kbd,id=keyboard"])
            processes.append(person.process)
            scenario(person, guest, disk, qmp)
        finally:
            for p in processes:
                p.kill()
                p.wait()


if __name__ == "__main__":
    main()
