#!/usr/bin/env python3
"""Boot one desktop in QEMU, talk to the probe in it, and keep a picture.

    vm.py --disk BASE.qcow2 --out DIR --name STEP [--session ISO] [--home RAW] COMMAND...

The disk stays as it is: the VM gets a fresh copy on top of it. Each COMMAND goes
to scripts/e2e-desktop/probe.sh in the guest. Its answers go to DIR/STEP.txt, the
screen to DIR/STEP.png, and the serial console to DIR/STEP.serial.log. Then the
guest shuts down by itself, so that the home disk is complete.

The systemd credentials over SMBIOS and the screen dump over QMP are from
Bootables (https://github.com/tuna-os/bootables, scripts/vmshot.py and
.github/actions/boot-image, Apache-2.0).
"""
import argparse
import base64
import json
import os
import shutil
import socket
import subprocess
import sys
import time
from pathlib import Path

OVMF = Path("/usr/share/OVMF")
UNIT = """[Unit]
Description=Corral desktop test
[Service]
ExecStart=/bin/sh /run/credentials/@system/corral.probe
"""


def connect(path: Path, seconds: float, qemu: subprocess.Popen) -> socket.socket:
    end = time.monotonic() + seconds
    while True:
        sock = socket.socket(socket.AF_UNIX)
        try:
            sock.connect(str(path))
            return sock
        except OSError:
            sock.close()
            if qemu.poll() is not None:
                raise RuntimeError(f"QEMU stopped with status {qemu.returncode}") from None
            if time.monotonic() > end:
                raise
            time.sleep(0.2)


class Monitor:
    """QEMU's control socket."""

    def __init__(self, sock: socket.socket):
        sock.settimeout(60)
        self.f = sock.makefile("rw")
        self.f.readline()  # the greeting
        self.call("qmp_capabilities")

    def call(self, command: str, **arguments):
        self.f.write(json.dumps({"execute": command, "arguments": arguments}) + "\n")
        self.f.flush()
        while True:
            line = self.f.readline()
            if not line:
                raise RuntimeError("QEMU closed its control socket")
            answer = json.loads(line)
            if "error" in answer:
                raise RuntimeError(f"{command}: {answer['error'].get('desc')}")
            if "return" in answer:
                return answer["return"]


class Probe:
    """The program in the guest."""

    def __init__(self, sock: socket.socket):
        self.sock, self.rest = sock, b""

    def ask(self, command: str, seconds: float) -> str:
        self.sock.sendall(command.encode() + b"\n")
        return self.until("CORRAL-END", seconds, f"to {command!r}")

    def until(self, mark: str, seconds: float, what: str) -> str:
        end, lines = time.monotonic() + seconds, []
        while True:
            while b"\n" in self.rest:
                line, self.rest = self.rest.split(b"\n", 1)
                text = line.decode(errors="replace").rstrip("\r")
                if text == mark:
                    return "\n".join(lines)
                lines.append(text)
            left = end - time.monotonic()
            if left <= 0:
                raise TimeoutError(f"no answer {what} in {seconds:.0f} seconds")
            self.sock.settimeout(left)
            try:
                data = self.sock.recv(65536)
            except TimeoutError:
                continue
            if not data:
                raise RuntimeError("QEMU closed the port of the guest")
            self.rest += data


def credentials(work: Path) -> list[str]:
    """The probe and the unit that starts it. Units as credentials need systemd 256."""
    options = []
    for i, (name, value) in enumerate({
        "corral.probe": Path(__file__).with_name("probe.sh").read_text(),
        "systemd.extra-unit.corral-probe.service": UNIT,
        "systemd.unit-dropin.multi-user.target": "[Unit]\nWants=corral-probe.service\n",
    }.items()):
        f = work / f"credential-{i}"
        f.write_text(f"io.systemd.credential.binary:{name}={base64.b64encode(value.encode()).decode()}")
        options += ["-smbios", f"type=11,path={f}"]
    return options


def command_line(args, work: Path) -> list[str]:
    def disk(name: str, path: str, form: str, readonly: bool = False) -> list[str]:
        drive = f"file={path},format={form},if=none,id={name}" + (",readonly=on" if readonly else "")
        device = f"virtio-blk-pci,drive={name}" + ("" if name == "root" else f",serial=corral-{name}")
        return ["-drive", drive, "-device", device + (",bootindex=1" if name == "root" else "")]

    accel = ["-accel", "kvm", "-cpu", "host"] if args.accel == "kvm" else ["-accel", "tcg", "-cpu", "max"]
    firmware = [
        "-drive", f"if=pflash,format=raw,readonly=on,file={OVMF}/OVMF_CODE_4M.fd",
        "-drive", f"if=pflash,format=raw,file={work}/vars.fd",
    ]
    return [
        "qemu-system-x86_64", "-machine", "q35", *accel, "-smp", "4", "-m", args.memory,
        *firmware, *credentials(work), *disk("root", f"{work}/disk.qcow2", "qcow2"),
        # As KubeVirt does it: virtio disks that the guest finds by their serial.
        *(disk("home", args.home, "raw") if args.home else []),
        *(disk("session", args.session, "raw", readonly=True) if args.session else []),
        "-device", "virtio-vga,xres=1280,yres=800", "-display", "none", "-nic", "user,model=virtio-net-pci",
        "-device", "virtio-serial-pci", "-chardev", f"socket,id=probe,path={work}/probe.sock,server=on,wait=off",
        "-device", "virtserialport,chardev=probe,name=org.corral.probe",
        "-qmp", f"unix:{work}/qmp.sock,server=on,wait=off", "-serial", f"file:{args.out}/{args.name}.serial.log",
    ]


def run(args, work: Path) -> None:
    subprocess.run(["qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", str(Path(args.disk).resolve()),
                    str(work / "disk.qcow2")], check=True)
    shutil.copy(OVMF / "OVMF_VARS_4M.fd", work / "vars.fd")
    out = Path(args.out)
    qemu = subprocess.Popen(command_line(args, work))
    try:
        monitor = Monitor(connect(work / "qmp.sock", 30, qemu))
        probe = Probe(connect(work / "probe.sock", 30, qemu))
        answers = []
        try:
            # What we send before the guest has opened its port is lost.
            probe.until("CORRAL-READY", args.timeout, "from the guest after its start")
            for command in args.commands:
                print(f"{args.name}: {command}", flush=True)
                answers.append(probe.ask(command, args.timeout))
            answers.append(f"# journal\n{probe.ask('journal', 120)}")
        finally:
            (out / f"{args.name}.txt").write_text("\n".join(answers) + "\n")
            # Also when something went wrong: then it says the most.
            monitor.call("screendump", filename=str((out / f"{args.name}.png").resolve()), format="png")
        probe.ask("off", 60)
        qemu.wait(timeout=args.timeout)
    finally:
        if qemu.poll() is None:
            qemu.kill()
            qemu.wait()


def main() -> int:
    p = argparse.ArgumentParser()
    p.add_argument("--disk", required=True)
    p.add_argument("--out", required=True)
    p.add_argument("--name", required=True)
    p.add_argument("--session")
    p.add_argument("--home")
    p.add_argument("--work", required=True, help="a folder for the files of this VM; it must not exist")
    p.add_argument("--accel", choices=["kvm", "tcg"], default="kvm")
    p.add_argument("--memory", default="6144")
    p.add_argument("--timeout", type=float, default=600)
    p.add_argument("commands", nargs="+")
    args = p.parse_args()
    work = Path(args.work).resolve()
    os.makedirs(args.out, exist_ok=True)
    work.mkdir()
    try:
        run(args, work)
    except (OSError, RuntimeError, subprocess.SubprocessError) as e:  # TimeoutError is an OSError
        print(f"{args.name}: {e}", file=sys.stderr)
        return 1
    finally:
        shutil.rmtree(work)
    return 0


if __name__ == "__main__":
    sys.exit(main())
