"""Tests of the parts of e2e-usb.py that need no VM."""
import importlib.util
from pathlib import Path
import sys
import tempfile
import unittest
import zlib

SPEC = importlib.util.spec_from_file_location("e2e_usb", Path(__file__).with_name("e2e-usb.py"))
usb = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(usb)


class Tests(unittest.TestCase):
    def test_a_boot_file_gets_a_checksum_that_kubevirt_can_store(self):
        with tempfile.TemporaryDirectory() as work:
            path = Path(work, "initrd.gz")
            for content in (b"\x01", b"\x03"):  # Their checksums do not fit, and fit.
                path.write_bytes(content)
                usb.fit_int32(path)
                padded = path.read_bytes()
                self.assertLess(zlib.crc32(padded), 1 << 31)
                self.assertEqual(padded, content.ljust(len(padded), b"\0"))
                if zlib.crc32(content) < 1 << 31:
                    self.assertEqual(padded, content)

    def test_an_annotation_is_one_line(self):
        self.assertEqual(usb.annotation("50%\r\nfailed"), "::error title=e2e-usb::50%25%0D%0Afailed")

    def test_a_long_annotation_keeps_its_start_and_its_end(self):
        found = usb.annotation("the start " + "x" * 100000 + " the end")
        self.assertIn("the start", found)
        self.assertIn("the end", found)
        self.assertLess(len(found), 5000)

    def test_a_failed_command_says_why(self):
        with self.assertRaises(SystemExit) as failure:
            usb.sh(sys.executable, "-c", "import sys; sys.exit('no such cluster')")
        self.assertIn("no such cluster", str(failure.exception))

    def test_a_failed_check_says_what_it_found(self):
        with self.assertRaises(SystemExit) as failure:
            usb.check("corral restart works", False, "exit=1")
        self.assertIn("exit=1", str(failure.exception))


if __name__ == "__main__":
    unittest.main()
