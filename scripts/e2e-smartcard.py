#!/usr/bin/env python3
"""A sign-in and a signature with QEMU's card reader, under network delay.

    scripts/e2e-smartcard.py [delay-ms ...]

The test of way D in docs/rfc/0008-smart-cards.md. A Linux guest in plain QEMU
has `usb-ccid` with `ccid-card-passthru`. The card is software in this script: a
PIV card with one RSA 2048 key, on the far end of the reader's socket, with the
delay added to each direction. Per delay the guest boots, starts `pcscd`, and
with `pkcs11-tool` logs in with the PIN and signs. This script verifies the
signature. Nothing of Corral takes part.

Needs Fedora with dnf and tar (`podman run fedora:44` will do). It downloads
QEMU, openssl, a kernel and the guest's programs with `dnf download` into
$E2E_SMARTCARD_DIR (default: a new temporary directory), and installs nothing.
KVM is used if it is there.
"""

import base64
import glob
import os
import queue
import re
import shutil
import socket
import stat
import struct
import subprocess
import sys
import tempfile
import threading
import time

DELAYS = [0, 20, 35, 50, 100, 200, 500]
PIN = b"123456"
MESSAGE = b"corral smart card test\n"
# T=0 only, the protocol of QEMU's reader, and no historical bytes.
ATR = bytes.fromhex("3b00")
# vscard_common.h of libcacard.
VSC_INIT, VSC_ATR, VSC_APDU = 1, 5, 7

INIT = """#!/bin/sh
export PATH=/usr/bin
mount -t proc proc /proc
mount -t sysfs sys /sys
mount -t devtmpfs dev /dev
mkdir -p /run/pcscd
cd /tmp
pcscd -f -d --disable-polkit >pcscd.log 2>&1 &
now() { cut -d' ' -f1 /proc/uptime; }
p11() { timeout 300 pkcs11-tool --module /usr/lib64/pkcs11/opensc-pkcs11.so "$@"; }
for i in $(seq 120); do p11 -L 2>/dev/null | grep -q 'token label' && break; sleep 1; done
printf '%s\\n' 'MESSAGE' >message
start=$(now)
p11 --login --pin PIN --sign -m SHA256-RSA-PKCS --id 01 -i message -o signature >sign.log 2>&1
code=$?
echo "RESULT $code $start $(now)"
echo "SIGNATURE $(base64 -w0 signature 2>/dev/null)"
cat sign.log
grep -iE 'timeout|failed|error' pcscd.log | tail -n 20
echo DONE
poweroff -f
"""


def tlv(tag, value):
    n = len(value)
    length = bytes([n]) if n < 128 else bytes([0x81, n]) if n < 256 else b"\x82" + n.to_bytes(2, "big")
    return tag.to_bytes((tag.bit_length() + 7) // 8, "big") + length + value


class Card:
    """As much of a PIV card (NIST SP 800-73) as OpenSC needs to sign."""

    def __init__(self, certificate, n, d):
        self.n, self.d = n, d
        self.objects = {
            # The CHUID, with a GUID, and the certificate of key 9A.
            bytes.fromhex("5fc102"): tlv(0x30, bytes(25)) + tlv(0x34, b"corral-test-card")
            + tlv(0x35, b"20991231") + tlv(0x3E, b"") + tlv(0xFE, b""),
            bytes.fromhex("5fc105"): tlv(0x70, certificate) + tlv(0x71, b"\0") + tlv(0xFE, b""),
        }
        self.verified = False
        self.chain = self.rest = b""
        self.log = []

    def apdu(self, command):
        self.log.append(command[:4].hex())
        cla, ins, p1, p2 = command[:4]
        data = command[5:5 + command[4]] if len(command) > 5 else b""
        if cla & 0x10:  # command chaining
            self.chain += data
            return b"\x90\x00"
        data, self.chain = self.chain + data, b""
        if ins == 0xC0:  # GET RESPONSE
            return self.answer(self.rest)
        if ins == 0xA4:  # SELECT: only the PIV application is here
            if not data.startswith(bytes.fromhex("a000000308")):
                return b"\x6a\x82"
            return self.answer(tlv(0x61, tlv(0x4F, bytes.fromhex("000010000100")) + tlv(0x79, tlv(0x4F, data[:5]))))
        if ins == 0xCB:  # GET DATA
            value = self.objects.get(data[2:])
            return b"\x6a\x82" if value is None else self.answer(tlv(0x53, value))
        if ins == 0x20 and p2 == 0x80:  # VERIFY
            if data:
                self.verified = data == PIN.ljust(8, b"\xff")
            return b"\x90\x00" if self.verified else b"\x63\xc2"
        if ins == 0x87 and p2 == 0x9A:  # GENERAL AUTHENTICATE
            if not self.verified:
                return b"\x69\x82"
            block = data[-((self.n.bit_length() + 7) // 8):]
            signature = pow(int.from_bytes(block, "big"), self.d, self.n).to_bytes(len(block), "big")
            return self.answer(tlv(0x7C, tlv(0x82, signature)))
        return b"\x6d\x00"

    def answer(self, data):
        now, self.rest = data[:256], data[256:]
        return now + (bytes([0x61, min(len(self.rest), 256) & 0xFF]) if self.rest else b"\x90\x00")


def delayed(a, b, seconds):
    """Copy between two sockets, each way late by `seconds`, in order."""

    def read(source, pending):
        try:
            while data := source.recv(65536):
                pending.put((time.monotonic() + seconds, data))
        except OSError:
            pass
        pending.put((0, None))

    def write(sink, pending):
        while True:
            due, data = pending.get()
            if data is None:
                return
            time.sleep(max(0, due - time.monotonic()))
            try:
                sink.sendall(data)
            except OSError:
                return

    for source, sink in ((a, b), (b, a)):
        pending = queue.Queue()
        threading.Thread(target=read, args=(source, pending), daemon=True).start()
        threading.Thread(target=write, args=(sink, pending), daemon=True).start()


def serve_card(sock, card):
    """The card's end of ccid-card-passthru."""
    stream = sock.makefile("rb")

    def send(kind, payload):
        sock.sendall(struct.pack(">III", kind, 0, len(payload)) + payload)

    send(VSC_INIT, b"VSCD" + struct.pack(">II", 2, 0))
    while len(header := stream.read(12)) == 12:
        kind, _, length = struct.unpack(">III", header)
        payload = stream.read(length)
        if kind == VSC_INIT:
            send(VSC_ATR, ATR)
        elif kind == VSC_APDU:
            send(VSC_APDU, card.apdu(payload))


def run(*command, **kwargs):
    return subprocess.run(command, check=True, **kwargs)


def program(root, name):
    """The command line of a program of an unpacked root, with its libraries."""
    libraries = f"{root}/usr/lib64:{root}/usr/lib64/pulseaudio"
    return [root + "/usr/lib64/ld-linux-x86-64.so.2", "--library-path", libraries, f"{root}/usr/bin/{name}"]


def fetch(work, name, packages, resolve=True):
    """Download packages and unpack them into work/name, as a root directory."""
    root, rpms = os.path.join(work, name), os.path.join(work, name + ".rpms")
    if os.path.exists(root):
        return root
    deps = ["--resolve", "--alldeps", "--setopt=install_weak_deps=False"] if resolve else []
    run("dnf", "download", "-q", *deps, "--arch=x86_64", "--arch=noarch", "--destdir=" + rpms, *packages)
    os.makedirs(root + ".part/usr", exist_ok=True)
    for directory in ("bin", "lib", "lib64"):
        os.makedirs(f"{root}.part/usr/{directory}", exist_ok=True)
        os.symlink("usr/" + directory, f"{root}.part/{directory}")
    os.symlink("bin", root + ".part/usr/sbin")
    for rpm in sorted(glob.glob(rpms + "/*.rpm")):
        archive = subprocess.Popen(["rpm2archive", "--nocompression", rpm], stdout=subprocess.PIPE)
        run("tar", "-x", "--keep-directory-symlink", "-C", root + ".part", stdin=archive.stdout)
        run("chmod", "-R", "u+w", root + ".part")  # some packages have read-only directories
        if archive.wait():
            raise RuntimeError("rpm2archive failed for " + rpm)
    os.rename(root + ".part", root)
    return root


def cpio(root, path):
    """Write root as a newc archive: an initramfs."""
    with open(path, "wb") as out:
        def entry(name, mode, data=b""):
            fields = [0, mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(name) + 1, 0]
            head = b"070701" + b"".join(b"%08x" % f for f in fields) + name.encode() + b"\0"
            out.write(head + bytes(-len(head) % 4) + data + bytes(-len(data) % 4))

        for directory, dirs, files in os.walk(root):
            for name in sorted(dirs + files):
                full = os.path.join(directory, name)
                relative = os.path.relpath(full, root)
                if relative.startswith(("usr/share/doc", "usr/share/man", "usr/share/locale", "usr/lib/locale")):
                    continue
                mode = os.lstat(full).st_mode
                if stat.S_ISLNK(mode):
                    entry(relative, mode, os.readlink(full).encode())
                elif stat.S_ISREG(mode):
                    os.chmod(full, mode | stat.S_IRUSR)
                    with open(full, "rb") as f:
                        entry(relative, mode, f.read())
                else:
                    entry(relative, mode)
        entry("TRAILER!!!", 0)


def prepare(work):
    host = fetch(work, "host", ["qemu-system-x86-core", "qemu-device-usb-smartcard", "openssl"])
    kernel = fetch(work, "kernel", ["kernel-core"], resolve=False)
    guest = fetch(work, "guest", ["busybox", "bash", "coreutils", "grep", "pcsc-lite", "pcsc-lite-ccid", "opensc"])
    for applet in ("mount", "poweroff"):
        if not os.path.lexists(f"{guest}/usr/bin/{applet}"):
            os.symlink("busybox", f"{guest}/usr/bin/{applet}")
    for directory in ("proc", "sys", "dev", "tmp", "run", "etc"):
        os.makedirs(os.path.join(guest, directory), exist_ok=True)
    with open(guest + "/init", "w") as f:
        f.write(INIT.replace("MESSAGE", MESSAGE.decode().strip()).replace("PIN", PIN.decode()))
    os.chmod(guest + "/init", 0o755)
    cpio(guest, work + "/initramfs")

    def openssl(*args):
        environment = {**os.environ, "OPENSSL_CONF": "/dev/null", "OPENSSL_MODULES": host + "/usr/lib64/ossl-modules"}
        return run(*program(host, "openssl"), *args, env=environment, capture_output=True, text=True).stdout

    openssl("genrsa", "-out", work + "/key.pem", "2048")
    with open(work + "/openssl.cnf", "w") as f:
        f.write("[req]\ndistinguished_name = name\n[name]\n")
    openssl("req", "-x509", "-config", work + "/openssl.cnf", "-key", work + "/key.pem", "-days", "30",
            "-subj", "/CN=corral test", "-outform", "DER", "-out", work + "/cert.der")
    openssl("pkey", "-in", work + "/key.pem", "-pubout", "-out", work + "/public.pem")
    text = openssl("rsa", "-in", work + "/key.pem", "-noout", "-text")

    def number(label):
        return int(re.sub(r"[\s:]", "", re.search(label + r":\n((?:\s+.*\n)+)", text).group(1)), 16)

    with open(work + "/cert.der", "rb") as f:
        return host, glob.glob(kernel + "/usr/lib/modules/*/vmlinuz")[0], (f.read(), number("modulus"), number("privateExponent"))


def boot(work, host, kernel, card, delay_ms):
    """Boot the guest once and return its console."""
    reader = work + "/card.sock"
    if os.path.exists(reader):
        os.unlink(reader)
    command = [
        *program(host, "qemu-system-x86_64"),
        "-L", host + "/usr/share/qemu", "-L", host + "/usr/share/seabios", "-L", host + "/usr/share/seavgabios",
        "-machine", "q35,accel=kvm:tcg", "-cpu", "max", "-m", "2048", "-nographic", "-nodefaults", "-serial", "stdio",
        "-kernel", kernel, "-initrd", work + "/initramfs", "-append", "console=ttyS0 quiet panic=-1", "-no-reboot",
        "-chardev", f"socket,id=card,path={reader},server=on,wait=off",
        "-device", "qemu-xhci", "-device", "usb-ccid", "-device", "ccid-card-passthru,chardev=card",
    ]
    with open(work + "/console", "w+b") as console:
        qemu = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=console, stderr=subprocess.STDOUT,
                                env={**os.environ, "QEMU_MODULE_DIR": host + "/usr/lib64/qemu"})
        try:
            while not os.path.exists(reader):
                if qemu.poll() is not None:
                    break
                time.sleep(0.05)
            if qemu.poll() is None:
                near, far = socket.socket(socket.AF_UNIX), socket.socketpair()
                near.connect(reader)
                delayed(near, far[0], delay_ms / 1000)
                threading.Thread(target=serve_card, args=(far[1], card), daemon=True).start()
            qemu.wait(timeout=600)
        except subprocess.TimeoutExpired:
            pass
        finally:
            qemu.kill()
            qemu.wait()
        console.seek(0)
        return console.read().decode(errors="replace").replace("\r", "")


def main(argv):
    delays = [int(a) for a in argv] or DELAYS
    work = os.environ.get("E2E_SMARTCARD_DIR") or tempfile.mkdtemp(prefix="e2e-smartcard-")
    os.makedirs(work, exist_ok=True)
    host, kernel, key = prepare(work)
    print("kvm" if os.access("/dev/kvm", os.W_OK) else "tcg", os.path.basename(os.path.dirname(kernel)))
    for package in ("host.rpms/qemu-system-x86-core", "guest.rpms/pcsc-lite-ccid", "guest.rpms/opensc"):
        print(*(os.path.basename(p) for p in glob.glob(f"{work}/{package}-[0-9]*.rpm")))
    print("| Delay each way | Sign-in and signature | `pkcs11-tool` in the guest | APDUs in the boot |\n|---|---|---|---|")
    failed = 0
    for delay in delays:
        card = Card(*key)
        console = boot(work, host, kernel, card, delay)
        result = re.search(r"RESULT (\d+) (\S+) (\S+)$", console, re.M)
        signature = re.search(r"^SIGNATURE (\S+)$", console, re.M)
        good, seconds = False, "-"
        if result and signature:
            seconds = f"{float(result[3]) - float(result[2]):.1f} s"
            with open(work + "/signature", "wb") as f:
                f.write(base64.b64decode(signature[1]))
            good = result[1] == "0" and subprocess.run(
                [*program(host, "openssl"), "dgst", "-sha256", "-verify", work + "/public.pem", "-signature", work + "/signature"],
                input=MESSAGE, capture_output=True).returncode == 0
        print(f"| {delay} ms | {'verified' if good else 'FAILED'} | {seconds} | {len(card.log)} |", flush=True)
        if not good:
            failed += 1
            shutil.copy(work + "/console", f"{work}/console-{delay}ms")
            print(console[-4000:], file=sys.stderr)
    print("files in", work, file=sys.stderr)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
