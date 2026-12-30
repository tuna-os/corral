"""The software card and the delay of e2e-smartcard.py, without QEMU."""

import importlib.util
import pathlib
import socket
import time
import unittest

spec = importlib.util.spec_from_file_location("sc", pathlib.Path(__file__).with_name("e2e-smartcard.py"))
sc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sc)


class CardTest(unittest.TestCase):
    def test_sign_with_chaining_after_the_pin(self):
        # n is larger than any block, d=1: the "signature" is the block itself.
        card = sc.Card(b"cert", n=1 << 2047 | 1, d=1)
        block = bytes([0, 1]) + bytes(range(254))
        data = sc.tlv(0x7C, sc.tlv(0x82, b"") + sc.tlv(0x81, block))
        first = bytes([0x10, 0x87, 0x07, 0x9A, 255]) + data[:255]
        last = bytes([0x00, 0x87, 0x07, 0x9A, len(data) - 255]) + data[255:]
        self.assertEqual(card.apdu(first), b"\x90\x00")
        self.assertEqual(card.apdu(last), b"\x69\x82", "no PIN yet")
        self.assertEqual(card.apdu(b"\x00\x20\x00\x80\x08" + b"000000\xff\xff"), b"\x63\xc2")
        self.assertEqual(card.apdu(b"\x00\x20\x00\x80\x08" + b"123456\xff\xff"), b"\x90\x00")
        card.apdu(first)
        answer = card.apdu(last)
        self.assertEqual(answer[-2], 0x61, "more to read")
        answer = answer[:-2] + card.apdu(b"\x00\xc0\x00\x00\x00")
        self.assertEqual(answer, sc.tlv(0x7C, sc.tlv(0x82, block)) + b"\x90\x00")


class DelayTest(unittest.TestCase):
    def test_each_way_is_late_by_the_delay(self):
        a, b = socket.socketpair()
        c, d = socket.socketpair()
        sc.delayed(b, c, 0.1)
        for source, sink in ((a, d), (d, a)):
            start = time.monotonic()
            source.sendall(b"x")
            self.assertEqual(sink.recv(1), b"x")
            self.assertGreaterEqual(time.monotonic() - start, 0.1)
        for s in (a, b, c, d):
            s.close()


if __name__ == "__main__":
    unittest.main()
