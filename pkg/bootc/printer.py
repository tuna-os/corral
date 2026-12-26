# Adds the printer that the person's computer shares to CUPS, and removes it
# when it is gone. Written by corral bootc --session-disk.
#
# The printer is at port 9843 of the guest, where spice-webdavd or Corral's own
# program carries it over a port of the VM. A shared folder can be there instead,
# so only an IPP answer counts. This changes and removes a queue only while its
# device is that address. Its arguments are for tests: the port, the address, the
# seconds between checks and the seconds that a check can take.
import http.client
import os
import re
import signal
import struct
import subprocess
import sys
import time

PORT = "/dev/virtio-ports/org.spice-space.webdav.0"
QUEUE = "corral"
MISSES = 3  # Failed checks in a row before the printer is gone.
LATER = 12  # Intervals before a failed lpadmin is tried again.


def attribute(tag, name, value):
    return struct.pack(">BH", tag, len(name)) + name + struct.pack(">H", len(value)) + value


def answers(host, port, uri, timeout):
    """Reports whether a printer answers Get-Printer-Attributes with success."""
    request = (
        struct.pack(">BBHIB", 2, 0, 0x000B, 1, 0x01)
        + attribute(0x47, b"attributes-charset", b"utf-8")
        + attribute(0x48, b"attributes-natural-language", b"en")
        + attribute(0x45, b"printer-uri", uri.encode())
        + attribute(0x44, b"requested-attributes", b"printer-state")
        + b"\x03"
    )
    conn = http.client.HTTPConnection(host, port, timeout=timeout)
    try:
        conn.request("POST", "/ipp/print", request, {"Content-Type": "application/ipp"})
        answer = conn.getresponse()
        head = answer.read(8)
        if answer.status != 200 or answer.getheader("Content-Type") != "application/ipp" or len(head) != 8:
            return False
        _, _, status, number = struct.unpack(">BBHI", head)
        return status < 0x0100 and number == 1
    except (OSError, http.client.HTTPException):
        return False
    finally:
        conn.close()


def run(*command):
    try:
        done = subprocess.run(command, capture_output=True, text=True, errors="replace",
                              timeout=60, env=dict(os.environ, LC_ALL="C"))
    except (OSError, subprocess.TimeoutExpired) as error:
        return 1, "", str(error)
    return done.returncode, done.stdout, done.stderr


def owner(uri):
    """Whose the queue is: "ours", "other", "none", or None if CUPS does not say."""
    code, out, err = run("lpstat", "-v", QUEUE)
    if code == 0:
        device = re.search(r"(?mi)^device for %s: (.*)$" % QUEUE, out)
        if device:
            return "ours" if device[1].strip() == uri else "other"
    elif "Invalid destination" in err or "No destinations" in err:
        return "none"
    print("corral-printer: lpstat:", err.strip(), file=sys.stderr, flush=True)
    return None


def lpadmin(*arguments):
    code, _, err = run("lpadmin", *arguments)
    if code != 0:
        print("corral-printer: lpadmin:", err.strip(), file=sys.stderr, flush=True)
    return code == 0


def add(uri):
    """Adds the queue, or makes it again. Returns whose it was, and whether
    lpadmin added it, which is None if lpadmin did not run."""
    whose = owner(uri)
    if whose in (None, "other"):
        return whose, None
    done = lpadmin("-p", QUEUE, "-E", "-v", uri, "-m", "everywhere")
    # CUPS can keep the queue of an add that failed. One from before stays.
    if not done and whose == "none":
        remove(uri)
    return whose, done


def remove(uri):
    """Removes the queue if it is ours. Reports whether none of ours is left."""
    whose = owner(uri)
    if whose == "ours":
        return lpadmin("-x", QUEUE)
    return whose is not None


def main(port=PORT, address="127.0.0.1:9843", interval="5", timeout="3"):
    host, tcp = address.rsplit(":", 1)
    uri = "ipp://localhost:%s/ipp/print" % tcp
    interval, timeout = float(interval), float(timeout)
    stop = []
    signal.signal(signal.SIGTERM, lambda *_: stop.append(True))
    added = False  # in this run, so that a queue from before is made again
    left = True  # a queue of ours may be there
    misses, later = 0, 0.0
    while not stop and os.path.exists(port):
        there = answers(host, int(tcp), uri, timeout)
        misses = 0 if there else misses + 1
        if time.monotonic() >= later and not stop:
            if there and not added:
                whose, done = add(uri)
                added = bool(done)
                # A queue can be there, or come later, even if lpadmin failed.
                left = left or done is not None
                # A queue of somebody else stays; look again at the next check.
                if not added and whose != "other":
                    later = time.monotonic() + LATER * interval
            elif misses >= MISSES and left:
                if remove(uri):
                    added = left = False
                else:
                    later = time.monotonic() + LATER * interval
        end = time.monotonic() + interval
        while not stop and time.monotonic() < end:
            time.sleep(min(1, max(0, end - time.monotonic())))
    if left:
        remove(uri)


main(*sys.argv[1:])
