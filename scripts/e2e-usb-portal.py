#!/usr/bin/env python3
"""A USB device from the GNOME app's Flatpak, through the desktop's USB portal.

    CGO_ENABLED=0 go build -o corral . && scripts/e2e-usb-portal.py ./corral corral-x86_64.flatpak

The server side is that of e2e-usb.py: the VM "guest" and `corral web`, with no
cluster. The person's computer is a VM of Ubuntu's cloud image with a USB
stick that QEMU makes. In it run the real Flatpak, with the engine that the app
starts, and the real xdg-desktop-portal. Nobody can click there, so a small
backend of this test answers in place of the desktop's permission dialog.

Needs what e2e-usb.py needs, KVM, qemu-img, genisoimage, ssh and curl. It
downloads the cloud image, and the VM downloads packages and the runtime.
"""

import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import shlex
import socket
import subprocess
import sys
import tempfile
import time
import traceback

SPEC = importlib.util.spec_from_file_location("e2e_usb", Path(__file__).with_name("e2e-usb.py"))
usb = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(usb)

IMAGES = "https://cloud-images.ubuntu.com/releases/resolute/release"
IMAGE = "ubuntu-26.04-server-cloudimg-amd64.img"
APP = "io.github.tuna_os.Corral"
ENGINE = "http://127.0.0.1:8006"

# Stands in for the permission dialog. The method is that of
# data/org.freedesktop.impl.portal.Usb.xml of xdg-desktop-portal. It reads its
# answer, "allow" or "deny", from a file for each request.
BACKEND = '''
import json, os
import dbus, dbus.mainloop.glib, dbus.service
from gi.repository import GLib

IFACE = "org.freedesktop.impl.portal.Usb"
HOME = os.environ["HOME"]


class Usb(dbus.service.Object):
    @dbus.service.method(IFACE, in_signature="ossa(sa{sv}a{sv})a{sv}", out_signature="ua{sv}")
    def AcquireDevices(self, handle, parent_window, app_id, devices, options):
        with open(HOME + "/answer") as f:
            answer = f.read().strip()
        with open(HOME + "/requests", "a") as f:
            f.write(json.dumps({"app_id": str(app_id), "answer": answer, "devices": len(devices)}) + "\\n")
        print("asked by", app_id, "for", len(devices), "device(s):", answer, flush=True)
        if answer != "allow":
            return 1, dbus.Dictionary({}, signature="sv")  # The person said no.
        allowed = [dbus.Struct((device, access), signature="sa{sv}") for device, _, access in devices]
        return 0, dbus.Dictionary({"devices": dbus.Array(allowed, signature="(sa{sv})")}, signature="sv")

    @dbus.service.method(dbus.PROPERTIES_IFACE, in_signature="s", out_signature="a{sv}")
    def GetAll(self, interface):
        return {"version": dbus.UInt32(1)}

    @dbus.service.method(dbus.PROPERTIES_IFACE, in_signature="ss", out_signature="v")
    def Get(self, interface, name):
        return dbus.UInt32(1)


dbus.mainloop.glib.DBusGMainLoop(set_as_default=True)
bus = dbus.SessionBus()
usb = Usb(bus, "/org/freedesktop/portal/desktop")
name = dbus.service.BusName("org.freedesktop.impl.portal.desktop.test", bus)
GLib.MainLoop().run()
'''

PORTAL_FILE = """[portal]
DBusName=org.freedesktop.impl.portal.desktop.test
Interfaces=org.freedesktop.impl.portal.Usb;
"""

PORTALS_CONF = """[preferred]
default=none
org.freedesktop.impl.portal.Usb=test
"""

# The person's session: the backend, the real portal and the app's engine,
# which starts as in desktop/gnome/src/engine.rs and ends when its stdin does.
SESSION = f"""
python3 "$HOME/backend.py" >"$HOME/backend.log" 2>&1 &
gdbus wait --session --timeout 30 org.freedesktop.impl.portal.desktop.test || exit 1
/usr/libexec/xdg-desktop-portal --verbose >"$HOME/portal.log" 2>&1 &
gdbus wait --session --timeout 60 org.freedesktop.portal.Desktop || exit 1
sleep 3600 | flatpak run --command=corral --env=CORRAL_DESKTOP=1 {APP} web --addr 127.0.0.1:8006 >"$HOME/engine.log" 2>&1
"""


def published_sum(sums, name):
    """The SHA-256 of a file in a SHA256SUMS file."""
    found = re.search(rf"^([0-9a-f]{{64}}) [ *]{re.escape(name)}$", sums, re.M)
    if not found:
        raise SystemExit(f"FAILED: SHA256SUMS does not have {name}:\n{sums}")
    return found[1]


def at_least(what, found, major, minor):
    """Fails unless the version in found is major.minor or later."""
    version = re.search(r"(\d+)\.(\d+)", found)
    usb.check(f"{what} is {major}.{minor} or later", version is not None
              and (int(version[1]), int(version[2])) >= (major, minor), found)


def download(work):
    """Ubuntu's cloud image, checked against Ubuntu's published sum."""
    image = f"{work}/{IMAGE}"
    sums = usb.sh("curl", "-fsSL", "--retry", "3", "--max-time", "60", f"{IMAGES}/SHA256SUMS", timeout=300)
    usb.sh("curl", "-fsSL", "--retry", "3", "--max-time", "600", "-o", image, f"{IMAGES}/{IMAGE}", timeout=900)
    with open(image, "rb") as f:
        found = hashlib.file_digest(f, "sha256").hexdigest()
    usb.check("the cloud image has its published SHA-256", found == published_sum(sums, IMAGE), found)
    return image


class Computer:
    """The person's computer: Ubuntu in QEMU, reached with ssh."""

    def __init__(self, work, image):
        key = f"{work}/key"
        usb.sh("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key, timeout=60)
        user = {"users": [{"name": "tester", "shell": "/bin/bash", "sudo": "ALL=(ALL) NOPASSWD:ALL",
                           "ssh_authorized_keys": [Path(f"{key}.pub").read_text().strip()]}]}
        Path(work, "user-data").write_text("#cloud-config\n" + json.dumps(user))  # JSON is YAML.
        Path(work, "meta-data").write_text("instance-id: person\nlocal-hostname: person\n")
        usb.sh("genisoimage", "-quiet", "-output", f"{work}/seed.iso", "-volid", "cidata", "-joliet", "-rock",
               f"{work}/user-data", f"{work}/meta-data", timeout=60)
        usb.sh("qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", image, f"{work}/disk.qcow2", "20G",
               timeout=60)
        with socket.create_server(("127.0.0.1", 0)) as s:
            port = s.getsockname()[1]
        options = ["-i", key, "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                   "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=5", "-o", "ServerAliveInterval=15"]
        self.ssh = ["ssh", *options, "-p", str(port), "tester@127.0.0.1"]
        self.scp = ["scp", *options, "-P", str(port)]
        self.console = f"{work}/console.log"
        self.process = subprocess.Popen(
            ["qemu-system-x86_64", "-accel", "kvm", "-cpu", "host", "-smp", "4", "-m", "4096", "-display", "none",
             "-serial", f"file:{self.console}",
             "-drive", f"file={work}/disk.qcow2,if=virtio",
             "-drive", f"file={work}/seed.iso,if=virtio,format=raw,readonly=on",
             "-nic", f"user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:{port}-:22",
             "-device", "qemu-xhci", "-drive", f"if=none,id=stick,file={work}/stick.img,format=raw",
             "-device", "usb-storage,drive=stick,serial=S1"])

    def try_run(self, command, seconds=60):
        """Runs a shell command in the VM. Returns its exit status and output."""
        try:
            done = subprocess.run([*self.ssh, command], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                  stderr=subprocess.STDOUT, text=True, errors="replace", timeout=seconds)
        except subprocess.TimeoutExpired as late:
            return None, f"no end after {seconds} seconds:\n{late.stdout}"
        return done.returncode, done.stdout

    def run(self, command, seconds=60):
        status, found = self.try_run(command, seconds)
        print(f"--- person: {command}\n{found}", flush=True)
        if status != 0:
            raise SystemExit(f"FAILED: {command!r} ended with {status}:\n{found[-3000:]}")
        return found

    def until(self, command, seconds):
        end = time.time() + seconds
        while (answer := self.try_run(command, 20))[0] != 0:
            if self.process.poll() is not None or time.time() > end:
                console = Path(self.console).read_text(errors="replace") if os.path.exists(self.console) else ""
                raise SystemExit(f"FAILED: {command!r} never works:\n{answer[1]}\n{console[-3000:]}")
            time.sleep(3)

    def copy(self, source, target):
        usb.sh(*self.scp, source, f"tester@127.0.0.1:{target}", timeout=300)

    def request(self, method, path, body=None):
        """Asks the app's engine. Returns the HTTP status and the answer."""
        command = f"curl -sS --max-time 180 -X {method} -w '\\n%{{http_code}}' {ENGINE}{path}"
        if body is not None:
            command += f" --data {shlex.quote(json.dumps(body))}"
        answer, _, status = self.run(command, 200).rstrip().rpartition("\n")
        return int(status), answer


def prepare(person, work, bundle):
    """Installs Flatpak, the portal, the app and the test's backend."""
    person.until("true", 600)
    # Status 2 is "done, with warnings".
    person.run("cloud-init status --wait; test $? != 1", 600)
    apt = "sudo DEBIAN_FRONTEND=noninteractive apt-get -q -o DPkg::Lock::Timeout=300"
    person.run(f"{apt} update && {apt} install -y --no-install-recommends flatpak xdg-desktop-portal "
               "dbus-daemon dbus-user-session libglib2.0-bin python3-dbus python3-gi", 900)
    at_least("Flatpak", person.run("flatpak --version"), 1, 16)
    at_least("xdg-desktop-portal", person.run("dpkg-query -W -f '${Version}' xdg-desktop-portal"), 1, 20)

    rule = 'SUBSYSTEM=="usb", ATTR{idVendor}=="46f4", ATTR{idProduct}=="0001", OWNER="tester"'
    person.run(f"echo {shlex.quote(rule)} | sudo tee /etc/udev/rules.d/70-stick.rules && "
               "sudo udevadm control --reload && sudo udevadm trigger --subsystem-match=usb && "
               "sudo udevadm settle --timeout=30 && sudo loginctl enable-linger tester")

    person.run("mkdir -p .local/share/xdg-desktop-portal/portals .config/xdg-desktop-portal")
    for name, text, target in (("backend.py", BACKEND, "backend.py"), ("session.sh", SESSION, "session.sh"),
                               ("test.portal", PORTAL_FILE, ".local/share/xdg-desktop-portal/portals/test.portal"),
                               ("portals.conf", PORTALS_CONF, ".config/xdg-desktop-portal/portals.conf")):
        Path(work, name).write_text(text)
        person.copy(f"{work}/{name}", target)
    person.copy(bundle, "corral.flatpak")
    person.run("flatpak remote-add --user --if-not-exists flathub https://dl.flathub.org/repo/flathub.flatpakrepo", 120)
    person.run("flatpak install --user --noninteractive ./corral.flatpak", 900)
    person.run(f"flatpak info --user {APP}")


def scenario(person, guest, disk):
    guest.wait("=== ready", 240)
    person.run("echo deny >answer; setsid dbus-run-session sh session.sh >session.log 2>&1 </dev/null &")
    person.until(f"curl -fsS --max-time 5 {ENGINE}/healthz", 120)

    share = {"server": f"http://10.0.2.2:{usb.PORT}", "token": "secret", "namespace": "vms", "name": "desk",
             "context": "prod", "device": {"vendor": 0x46f4, "product": 0x0001, "name": "Stick"}}
    url = "/api/local/usb/remote"
    status, answer = person.request("POST", url, share)
    usb.check("a person who says no stops the share",
              status != 200 and "you did not allow the USB device" in answer, f"{status} {answer}")
    time.sleep(5)  # A disk that did arrive would show by now.
    found = guest.run("ls /dev/sd* 2>&1")
    usb.check("the guest gets no disk", "No such file" in found, found)

    person.run("echo allow >answer")
    status, answer = person.request("POST", url, share)
    usb.check("a person who says yes shares the stick",
              status == 200 and '"active":true' in answer, f"{status} {answer}")
    requests = [json.loads(line) for line in person.run("cat requests").splitlines()]
    usb.check("the desktop was asked in the name of the app",
              {"app_id": APP, "answer": "allow", "devices": 1} in requests, requests)
    shared = json.loads(answer)["id"]
    guest.until("ls /dev/sda", "^/dev/sda\n")
    found = guest.run("md5sum /dev/sda", 200)
    usb.check("the guest reads what is on the stick", hashlib.md5(disk).hexdigest() in found, found)
    found = guest.run("echo written in the guest >/dev/sda && sync && echo written", 120)
    usb.check("the guest writes to the stick", "written\n" in found, found)

    status, answer = person.request("DELETE", f"{url}/{shared}")
    usb.check("the app takes the stick back", status == 200, f"{status} {answer}")
    guest.until("ls /dev/sd* 2>&1", "No such file")
    usb.check("the guest loses the stick", True)


def stop(person, guest):
    """Ends both VMs as their own systems do, so that all data is written."""
    person.try_run("sudo systemctl poweroff", 30)
    guest.process.stdin.write(b"sync; poweroff -f\n")
    guest.process.stdin.flush()
    for name, process in (("person", person.process), ("guest", guest.process)):
        try:
            process.wait(120)
        except subprocess.TimeoutExpired:
            raise SystemExit(f"FAILED: the VM {name!r} does not stop") from None


def report(person):
    """What the person's computer logged, for a failure at any step."""
    found = []
    for command in ("cat engine.log", "cat portal.log", "cat backend.log", "cat session.log",
                    f"flatpak info --user {APP}"):
        status, text = person.try_run(command, 30)
        print(f"--- person: {command} (status {status})\n{text}", flush=True)
        found.append(f"$ {command}\n{text[-600:]}")
    return "\n".join(found)


def run(corral, bundle):
    if not os.access("/dev/kvm", os.W_OK):
        raise SystemExit("FAILED: this test needs /dev/kvm")
    with tempfile.TemporaryDirectory(prefix="corral-usb-portal-") as work:
        kernel, root = usb.fetch(work)
        disk = usb.stick(work)
        image = download(work)
        with usb.server_side(corral, work, kernel, root) as guest:
            person = Computer(work, image)
            try:
                prepare(person, work, bundle)
                scenario(person, guest, disk)
                stop(person, guest)
            except (Exception, SystemExit) as error:
                raise SystemExit(f"{error}\n{report(person)}") from error
            finally:
                person.process.kill()
                person.process.wait()
        with open(f"{work}/stick.img", "rb") as f:
            found = f.read(20)
        usb.check("the stick has what the guest wrote", found == b"written in the guest", found)


def main():
    corral, bundle = (os.path.abspath(a) for a in sys.argv[1:])
    try:
        run(corral, bundle)
    except (Exception, SystemExit) as error:
        if os.environ.get("GITHUB_ACTIONS"):
            text = str(error) if isinstance(error, SystemExit) else traceback.format_exc()
            print(usb.annotation(text), flush=True)
        raise


if __name__ == "__main__":
    main()
