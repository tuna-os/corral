# The guest's end of a shared folder and a printer, for a desktop without
# spice-webdavd. Written by corral bootc --session-disk.
#
# It listens on the guest's loopback address and carries each connection over a
# port of the VM, as pkg/davshare/mux.go reads it: the number of the connection
# in 8 bytes, the length in 2, both little-endian, and that many bytes. A part
# without bytes closes the connection. Its arguments are for tests: the port (a
# device or a Unix socket) and the address.
import os
import select
import socket
import stat
import struct
import sys
import time

PORT = "/dev/virtio-ports/org.spice-space.webdav.0"
HEAD = struct.Struct("<QH")
PART = 65535
FULL = 1 << 20  # What may wait for one side before the other has to.
STUCK = 30  # Seconds that a client may take nothing while its data waits.
MOST = 128  # Connections at once, as the computer takes them.
number = 0


class Client:
    def __init__(self, conn):
        conn.setblocking(False)
        self.conn, self.out, self.closing = conn, bytearray(), False
        self.moved = time.monotonic()


def open_port(path):
    if stat.S_ISSOCK(os.stat(path).st_mode):
        sock = socket.socket(socket.AF_UNIX)
        try:
            sock.connect(path)
        except OSError:
            sock.close()
            raise
        fd = sock.detach()
        os.set_blocking(fd, False)
        return fd
    # A write that waits would go to whoever comes next, without its start.
    return os.open(path, os.O_RDWR | os.O_NONBLOCK)


def serve(port, listener, clients):
    """Carries connections until the computer's end of the port is gone."""
    global number
    got, send = bytearray(), bytearray()

    def part(key, data):
        send.extend(HEAD.pack(key, len(data)))
        send.extend(data)

    def drop(key, tell):
        clients.pop(key).conn.close()
        if tell:
            part(key, b"")

    while True:
        # A client that does not read holds up the port, but not for ever.
        held = any(len(c.out) > FULL for c in clients.values())
        poll, keys = select.poll(), {}
        poll.register(port, (0 if held else select.POLLIN) | (select.POLLOUT if send else 0))
        poll.register(listener, select.POLLIN)
        for key, c in clients.items():
            events = select.POLLOUT if c.out else 0
            if not c.closing and len(send) <= FULL:
                events |= select.POLLIN
            if events:
                poll.register(c.conn, events)
                keys[c.conn.fileno()] = key
        ready = dict(poll.poll(1000))

        events = ready.pop(port, 0)
        if events & (select.POLLHUP | select.POLLERR | select.POLLNVAL):
            return
        if events & select.POLLIN:
            data = os.read(port, PART)
            if not data:
                return
            got.extend(data)
            while len(got) >= HEAD.size:
                key, size = HEAD.unpack_from(got)
                if len(got) < HEAD.size + size:
                    break
                data = got[HEAD.size:HEAD.size + size]
                del got[:HEAD.size + size]
                c = clients.get(key)
                if c is None or c.closing:
                    continue  # What was on its way when the client left.
                if not c.out:
                    c.moved = time.monotonic()
                c.out.extend(data)
                c.closing = size == 0
        if events & select.POLLOUT:
            try:
                del send[:os.write(port, send)]
            except BlockingIOError:
                pass

        new = ready.pop(listener.fileno(), 0)
        for fd, events in ready.items():
            key = keys[fd]
            c = clients[key]
            try:
                if events & select.POLLOUT and c.out:
                    del c.out[:c.conn.send(c.out)]
                    c.moved = time.monotonic()
                if events & (select.POLLIN | select.POLLHUP | select.POLLERR):
                    if not c.closing and len(send) <= FULL:
                        data = c.conn.recv(PART)
                        if data:
                            part(key, data)
                        else:
                            drop(key, True)
                    elif events & (select.POLLHUP | select.POLLERR):
                        drop(key, not c.closing)
            except BlockingIOError:
                pass
            except OSError:
                drop(key, not c.closing)
        now = time.monotonic()
        for key, c in list(clients.items()):
            if c.closing and not c.out:
                drop(key, False)
            elif c.out and now - c.moved > STUCK:
                drop(key, not c.closing)

        if new:
            conn = listener.accept()[0]
            if len(clients) >= MOST:
                conn.close()
            else:
                number += 1
                clients[number] = Client(conn)


def refuse(listener, seconds):
    """Waits, and closes what connects: there is no computer to answer."""
    end = time.monotonic() + seconds
    poll = select.poll()
    poll.register(listener, select.POLLIN)
    while time.monotonic() < end:
        if poll.poll(max(0, end - time.monotonic()) * 1000):
            listener.accept()[0].close()


def main(path=PORT, address="127.0.0.1:9843"):
    host, tcp = address.rsplit(":", 1)
    listener = socket.socket()
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    listener.bind((host, int(tcp)))
    listener.listen(MOST)
    while True:
        clients = {}
        try:
            port = open_port(path)
            try:
                serve(port, listener, clients)
            finally:
                os.close(port)
        except OSError as error:
            print("corral-shared-folder:", error, file=sys.stderr, flush=True)
        finally:
            for c in clients.values():
                c.conn.close()
        refuse(listener, 1)


main(*sys.argv[1:])
