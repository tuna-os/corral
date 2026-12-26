# Adds the printer that the person's computer shares to CUPS, and removes it
# when it is gone. Written by corral bootc --session-disk.
#
# The printer is at port 9843 of the guest, where spice-webdavd or Corral's own
# program carries it over a port of the VM. A shared folder can be there instead,
# so only an IPP answer counts. This changes and removes a queue only while its
# device is that address. Its arguments are for tests: the port, the address, the
# seconds between checks, the seconds that a check can take and the seconds for
# which a job keeps the queue of a printer that does not answer.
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
LOCAL_ADDRESS = "10.0.2.100:631"
LOCAL_URI = "ipp://10.0.2.100:631/ipp/print"
MISSES = 3  # Failed checks in a row before the printer is gone.
LATER = 12  # Intervals before a failed lpadmin is tried again.
# The attributes that tell one printer from another.
IDENTITY = (b"printer-uuid", b"printer-make-and-model")


def attribute(tag, name, value):
    return struct.pack(">BH", tag, len(name)) + name + struct.pack(">H", len(value)) + value


def identity(attributes):
    """The values of IDENTITY in the attributes of an answer."""
    found, name, at = [], b"", 0
    while at < len(attributes) and attributes[at] != 0x03:
        if attributes[at] < 0x10:  # the start of a group
            at += 1
            continue
        end = at + 3 + int.from_bytes(attributes[at + 1:at + 3], "big")
        name = attributes[at + 3:end] or name  # no name: one more value
        at = end + 2 + int.from_bytes(attributes[end:end + 2], "big")
        if name in IDENTITY:
            found.append((name, attributes[end + 2:at]))
    return sorted(found)


def answers(host, port, uri, timeout):
    """The identity of the printer that answers Get-Printer-Attributes with
    success, or None if no printer does."""
    request = (
        struct.pack(">BBHIB", 2, 0, 0x000B, 1, 0x01)
        + attribute(0x47, b"attributes-charset", b"utf-8")
        + attribute(0x48, b"attributes-natural-language", b"en")
        + attribute(0x45, b"printer-uri", uri.encode())
        + attribute(0x44, b"requested-attributes", IDENTITY[0])
        + attribute(0x44, b"", IDENTITY[1])
        + b"\x03"
    )
    conn = http.client.HTTPConnection(host, port, timeout=timeout)
    try:
        conn.request("POST", "/ipp/print", request, {"Content-Type": "application/ipp"})
        answer = conn.getresponse()
        body = answer.read(4 << 20)
        if answer.status != 200 or answer.getheader("Content-Type") != "application/ipp" or len(body) < 8:
            return None
        _, _, status, number = struct.unpack(">BBHI", body[:8])
        return identity(body[8:]) if status < 0x0100 and number == 1 else None
    except (OSError, http.client.HTTPException):
        return None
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
    # lpstat says the same for no such queue as when it cannot reach the
    # scheduler. So ask again, after the scheduler has said that it runs.
    absent = ("Invalid destination", "No destinations")
    if code != 0 and any(words in err for words in absent):
        if run("lpstat", "-r")[1].strip() == "scheduler is running":
            code, out, err = run("lpstat", "-v", QUEUE)
            if code != 0 and any(words in err for words in absent):
                return "none"
    if code == 0:
        device = re.search(r"(?mi)^device for %s: (.*)$" % QUEUE, out)
        if device:
            return "ours" if device[1].strip() == uri else "other"
    print("corral-printer: lpstat:", err.strip(), file=sys.stderr, flush=True)
    return None


def lpadmin(*arguments):
    code, _, err = run("lpadmin", *arguments)
    if code != 0:
        print("corral-printer: lpadmin:", err.strip(), file=sys.stderr, flush=True)
    return code == 0


def printing(uri):
    """Reports whether our queue has a job that is not done, or may have one.
    CUPS cancels the jobs of a queue that is removed."""
    whose = owner(uri)
    if whose != "ours":
        return whose is None
    code, out, err = run("lpstat", "-o", QUEUE)
    if code != 0:
        print("corral-printer: lpstat:", err.strip(), file=sys.stderr, flush=True)
    return code != 0 or out.strip() != ""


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


def main(port=PORT, address="127.0.0.1:9843", interval="5", timeout="3", hold="3600", uri=None):
    host, tcp = address.rsplit(":", 1)
    uri = uri or "ipp://localhost:%s/ipp/print" % tcp
    interval, timeout, hold = float(interval), float(timeout), float(hold)
    stop = []
    signal.signal(signal.SIGTERM, lambda *_: stop.append(True))
    added = False  # in this run, so that a queue from before is made again
    left = True  # a queue of ours may be there
    misses, later = 0, 0.0
    made = None  # the identity of the printer for which the queue was added
    seen = time.monotonic()  # when a printer last answered
    while not stop and (port is None or os.path.exists(port)):
        there = answers(host, int(tcp), uri, timeout)
        if there is None:
            misses += 1
        else:
            misses, seen = 0, time.monotonic()
        if time.monotonic() >= later and not stop:
            # The driver of a queue is for one printer, so another one needs
            # the queue made again.
            if there is not None and (not added or there != made):
                whose, done = add(uri)
                added, made = bool(done), there
                # A queue can be there, or come later, even if lpadmin failed.
                left = left or done is not None
                # A queue of somebody else stays; look again at the next check.
                if not added and whose != "other":
                    later = time.monotonic() + LATER * interval
            # A check can also fail while a job prints: the job fills the port,
            # or the printer is busy. So a job keeps the queue, but not for
            # ever, because it can stay when the computer has gone.
            elif misses >= MISSES and left and not (time.monotonic() - seen < hold and printing(uri)):
                if remove(uri):
                    added = left = False
                else:
                    later = time.monotonic() + LATER * interval
        end = time.monotonic() + interval
        while not stop and time.monotonic() < end:
            time.sleep(min(1, max(0, end - time.monotonic())))
    if left:
        remove(uri)


if sys.argv[1:2] == ["--local"]:
    local_args = sys.argv[2:]
    if len(local_args) >= 2:
        address, uri, *timing = local_args
    else:
        address, uri, timing = LOCAL_ADDRESS, LOCAL_URI, local_args
    timing += ["5", "3", "3600"][len(timing):]
    main(None, address, *timing, uri=uri)
else:
    main(*sys.argv[1:])
