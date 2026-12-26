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

    scripts/e2e-usb.py --cluster ./corral

With --cluster the VM is a real KubeVirt VM, and "person" runs the real corral,
kubectl and virtctl against it. This needs a kind cluster with KubeVirt as the
current kubectl context, and kubectl, virtctl, kind and docker. kubectl and
virtctl go into "person", so take the static ones of their releases: one that
loads OpenSSL does not start there. The cluster's API server
must listen on 127.0.0.1, which kind does. See .github/workflows/kubevirt-usb.yml.
"""

import base64
import contextlib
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
import traceback
import urllib.parse
import zlib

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


# The KubeVirt VM of --cluster. It has no disk, so /dev/sda is the USB device. It
# says on its serial console what it sees, which the test reads in the pod's log.
CLUSTER_GUEST = """#!/bin/sh
export PATH=/bin
mount -t proc proc /proc; mount -t sysfs sys /sys; mount -t devtmpfs dev /dev
exec >/dev/ttyS0 2>&1
for m in %s; do modprobe $m; done
echo "=== ready"
until [ -b /dev/sda ]; do sleep 1; done
echo "=== disk $(md5sum /dev/sda)"
echo written in the guest >/dev/sda && sync && echo "=== written"
while [ -b /dev/sda ]; do sleep 1; done
echo "=== gone"
while true; do sleep 1000; done
""" % MODULES

GUEST_IMAGE = "localhost/corral-usb-guest:test"
NAMESPACE = "vms"

MANIFEST = f"""
apiVersion: v1
kind: Namespace
metadata:
  name: {NAMESPACE}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: desk
  namespace: {NAMESPACE}
spec:
  runStrategy: Always
  template:
    metadata:
      labels:
        vm.kubevirt.io/name: desk
    spec:
      terminationGracePeriodSeconds: 0
      domain:
        devices:
          autoattachPodInterface: false
          logSerialConsole: true
        firmware:
          kernelBoot:
            kernelArgs: console=ttyS0 loglevel=4 panic=1
            container:
              image: {GUEST_IMAGE}
              imagePullPolicy: Never
              kernelPath: /boot/vmlinuz
              initrdPath: /boot/initrd.gz
        memory:
          guest: 512Mi
"""


def sh(*args, **kwargs):
    done = subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, **kwargs)
    if done.returncode:
        raise SystemExit(f"FAILED: {' '.join(args)} ended with {done.returncode}:\n{done.stdout}{done.stderr}")
    return done.stdout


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
    # virtctl usbredir listens on localhost, which no DNS server here knows.
    with open(f"{root}/etc/hosts", "w") as f:
        f.write("127.0.0.1 localhost\n")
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
    def __init__(self, name, kernel, initrd, args, memory=1024):
        self.name, self.text, self.count = name, "", 0
        accel = ["-accel", "kvm", "-cpu", "host"] if os.access("/dev/kvm", os.W_OK) else []
        self.process = subprocess.Popen(
            ["qemu-system-x86_64", *accel, "-machine", "pc,i8042=off", "-display", "none",
             "-m", str(memory),  # Linux gives half of it to the files, and corral is large.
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


def check(what, ok, found=""):
    if not ok:
        raise SystemExit(f"FAILED: {what}\n{found}")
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
    found = person.run("ls /dev/sd* 2>/dev/null")
    check("the person's computer does not have the stick", "/dev/sda\n" not in found, found)
    found = guest.run("md5sum /dev/sda", 200)
    check("the guest reads what is on the stick", hashlib.md5(disk).hexdigest() in found, found)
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
    found = person.run(f"wget -qO- --post-data '{json.dumps(share)}' {url}")
    check("the app's server shares the keyboard", '"active":true' in found, found)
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
    check("the guest sees the keys", keys == [22, 31, 48], keys)
    monitor(qmp, "device_del", id="keyboard")
    person.until(f"wget -qO- {url}", '"active":false,"error":"the USB device was unplugged"')
    guest.until("grep -c 'USB Keyboard' /proc/bus/input/devices", "0")
    check("a device that is pulled out leaves the guest", True)


def person_vm(work, kernel, initrd, qmp, memory=1024):
    """The computer of a person, with a USB stick and a keyboard."""
    return VM("person", kernel, initrd,
              ["-nic", "user,model=virtio-net-pci", "-device", "qemu-xhci",
               "-qmp", f"unix:{qmp},server=on,wait=off",
               "-drive", f"if=none,id=stick,file={work}/stick.img,format=raw",
               "-device", "usb-storage,drive=stick,serial=S1", "-device", "usb-kbd,id=keyboard"], memory)


def stick(work):
    disk = os.urandom(1 << 20) * 16
    with open(f"{work}/stick.img", "wb") as f:
        f.write(disk)
    return disk


def install(binary, root):
    """Copies a program of this computer into root, with its libraries."""
    path = shutil.which(binary)
    if not path:
        raise SystemExit(f"{binary} is not in PATH")
    shutil.copy(path, f"{root}/bin/{os.path.basename(binary)}")
    # A static program has none, and ldd fails for it.
    libraries = subprocess.run(["ldd", path], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True).stdout
    for library in re.findall(r"(/\S+) \(0x", libraries):
        os.makedirs(os.path.dirname(root + library), exist_ok=True)
        shutil.copy(library, root + library)


def kubeconfig(target):
    """Writes the current context for a QEMU VM, which reaches this computer at 10.0.2.2."""
    config = json.loads(sh("kubectl", "config", "view", "--minify", "--raw", "--flatten", "-o", "json"))
    cluster = config["clusters"][0]["cluster"]
    cluster["server"] = f"https://10.0.2.2:{urllib.parse.urlsplit(cluster['server']).port}"
    cluster["tls-server-name"] = "localhost"  # The certificate of kind has this name.
    with open(target, "w") as f:
        json.dump(config, f)  # JSON is YAML.


def guest_says(pattern, seconds):
    """Waits for the KubeVirt guest to print the pattern on its console."""
    end = time.time() + seconds
    while True:
        log = subprocess.run(["kubectl", "logs", "-n", NAMESPACE, "-l", "vm.kubevirt.io/name=desk",
                              "-c", "guest-console-log", "--tail=-1"],
                             stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True).stdout
        if match := re.search(pattern, log):
            print(f"--- guest: {match[0]}", flush=True)
            return match
        if time.time() > end:
            raise SystemExit(f"FAILED: the guest never says {pattern!r}, but\n{log[-4000:]}")
        time.sleep(2)


def cluster_scenario(person, disk):
    person.wait("=== ready", 240)
    # A program that cannot start in the VM would only show as a VM that is not there.
    for program in ("kubectl", "virtctl"):
        found = person.run(f"{program} version --client 2>&1; echo exit=$?", 180)
        check(f"{program} starts in the person's computer", "exit=0\n" in found, found)
    person.until("corral usb list", STICK)
    person.until("ls /dev/sda", "^/dev/sda\n")

    person.until("corral usb on desk", "USB ports of desk are on", 180)
    person.until("corral usb status desk", "gets its USB ports when it starts again", 120)
    check("the VM has the setting, and waits for a restart", True)
    found = person.run("corral restart desk; echo exit=$?", 180)
    check("corral restart works", "exit=0\n" in found, found)
    person.until("corral usb status desk", "desk can take USB devices now", 600)
    check("the VM has USB ports after the restart", True)
    guest_says("=== ready", 600)

    person.run(f"(corral usb attach desk {STICK} >/tmp/log 2>&1 &)")
    md5 = guest_says(r"=== disk ([0-9a-f]{32})", 600)[1]
    check("the guest reads what is on the stick", md5 == hashlib.md5(disk).hexdigest(), md5)
    found = person.run("ls /dev/sd* 2>/dev/null")
    check("the person's computer does not have the stick", "/dev/sda\n" not in found, found)
    guest_says("=== written", 120)
    person.run("killall -INT corral")
    person.until("cat /dev/sda | head -c 20", "written in the guest", 60)
    check("the stick is back, with what the guest wrote", True)
    guest_says("=== gone", 120)
    check("the guest does not have the stick anymore", True)


def fit_int32(path):
    """Adds zeros to a file until its CRC-32 is below 2^31.

    KubeVirt v1.8.2 stores that checksum of a kernel and an initrd as a uint32,
    and its CRD allows an int32. With a larger one, virt-handler cannot write the
    status of the VMI, which then never shows the phase Running, and virt-api
    gives no USB port to such a VM. Linux and QEMU ignore the zeros.
    """
    with open(path, "rb") as f:
        checksum = zlib.crc32(f.read())
    with open(path, "ab") as f:
        while checksum >= 1 << 31:
            f.write(b"\0")
            checksum = zlib.crc32(b"\0", checksum)


def annotation(text):
    """The line that makes GitHub show text on the check, which anyone may read."""
    if len(text) > 4000:
        text = f"{text[:1000]}\n...\n{text[-3000:]}"
    text = text.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")
    return f"::error title=e2e-usb::{text}"


def vmi_state():
    """The phase and the conditions of the KubeVirt VM, or why there are none."""
    done = subprocess.run(["kubectl", "get", "vmi", "desk", "-n", NAMESPACE, "-o",
                           "jsonpath={.status.phase} {.status.conditions}"],
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    return f"VMI: {done.stdout}"


def report(person):
    """What the person VM sees, for a failure at any step."""
    found = []
    # corral attach writes the log, so an earlier step has none.
    for command in ("[ ! -f /tmp/log ] || cat /tmp/log", "corral list", "kubectl get vms -n vms"):
        try:
            found.append(f"$ {command}\n{person.run(f'{command} 2>&1', quiet=True)}")
        except (OSError, SystemExit):
            found.append(f"$ {command}\n(the person VM does not answer)")
    return "\n".join(found)


def cluster(corral):
    with tempfile.TemporaryDirectory(prefix="corral-usb-") as work:
        kernel, root = fetch(work)

        image = f"{work}/image"
        os.mkdir(image)
        with open(f"{root}/init", "w") as f:
            f.write(CLUSTER_GUEST)
        pack(root, f"{image}/initrd.gz")
        shutil.copyfile(kernel, f"{image}/vmlinuz")  # Not its mode: QEMU in the pod reads it.
        for name in ("vmlinuz", "initrd.gz"):
            fit_int32(f"{image}/{name}")
        with open(f"{image}/Dockerfile", "w") as f:
            f.write("FROM scratch\nCOPY vmlinuz initrd.gz /boot/\n")
        sh("docker", "build", "-t", GUEST_IMAGE, image)
        sh("kind", "load", "docker-image", GUEST_IMAGE)
        sh("kubectl", "apply", "-f", "-", input=MANIFEST)
        sh("kubectl", "wait", "vmi/desk", "-n", NAMESPACE, "--for=create", "--timeout=2m")
        sh("kubectl", "wait", "vmi/desk", "-n", NAMESPACE, "--for=condition=Ready", "--timeout=10m")
        # Ready comes from the pod. `corral usb` and virt-api need the phase.
        sh("kubectl", "wait", "vmi/desk", "-n", NAMESPACE, "--for=jsonpath={.status.phase}=Running", "--timeout=2m")

        with open(f"{root}/init", "w") as f:
            f.write(INIT.replace("sh -i\n", "export KUBECONFIG=/etc/kubeconfig CORRAL_DEFAULT_BACKEND=kubevirt\nsh -i\n"))
        for binary in (corral, "kubectl", "virtctl"):
            install(binary, root)
        kubeconfig(f"{root}/etc/kubeconfig")
        pack(root, f"{work}/person.gz")
        disk = stick(work)
        # The three programs are some hundred MB.
        person = person_vm(work, kernel, f"{work}/person.gz", f"{work}/qmp.sock", memory=2048)
        try:
            cluster_scenario(person, disk)
        except SystemExit as error:
            raise SystemExit(f"{error}\n{report(person)}") from error
        finally:
            person.process.kill()
            person.process.wait()


def main():
    args = sys.argv[1:]
    in_cluster = "--cluster" in args
    corral = os.path.abspath(next(a for a in args if a != "--cluster"))
    try:
        cluster(corral) if in_cluster else no_cluster(corral)
    except (Exception, SystemExit) as error:
        # The log of a job needs more rights to read than its annotations.
        if os.environ.get("GITHUB_ACTIONS"):
            text = str(error) if isinstance(error, SystemExit) else traceback.format_exc()
            if in_cluster:
                text = f"{vmi_state()}\n{text}"
            print(annotation(text), flush=True)
        raise


@contextlib.contextmanager
def server_side(corral, work, kernel, root):
    """The VM "guest", and `corral web` in front of it. There is no cluster.

    Yields the guest. root must not have the person's programs yet.
    """
    pack(root, f"{work}/guest.gz")
    usb, fakes = f"{work}/usb.sock", f"{work}/fakes"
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
    processes = []
    try:
        processes.append(subprocess.Popen(
            [corral, "web", "--addr", f"127.0.0.1:{PORT}", "--allowed-host", f"10.0.2.2:{PORT}"], env=env))
        guest = VM("guest", kernel, f"{work}/guest.gz",
                   ["-nic", "none", "-device", "qemu-xhci", "-chardev", f"socket,id=usb,path={usb},server=on,wait=off",
                    "-device", "usb-redir,chardev=usb"])
        processes.append(guest.process)
        yield guest
    finally:
        for p in processes:
            p.kill()
            p.wait()


def no_cluster(corral):
    with tempfile.TemporaryDirectory(prefix="corral-usb-") as work:
        kernel, root = fetch(work)
        disk = stick(work)
        qmp = f"{work}/qmp.sock"
        with server_side(corral, work, kernel, root) as guest:
            shutil.copy(corral, f"{root}/bin/corral")
            pack(root, f"{work}/person.gz")
            person = person_vm(work, kernel, f"{work}/person.gz", qmp)
            try:
                scenario(person, guest, disk, qmp)
            finally:
                person.process.kill()
                person.process.wait()


if __name__ == "__main__":
    main()
