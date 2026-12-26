"""Tests of the parts of e2e-usb.py that need no VM."""
import importlib.util
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
import zlib

SPEC = importlib.util.spec_from_file_location("e2e_usb", Path(__file__).with_name("e2e-usb.py"))
usb = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(usb)
SPEC = importlib.util.spec_from_file_location("e2e_usb_portal", Path(__file__).with_name("e2e-usb-portal.py"))
portal = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(portal)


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

    def test_the_person_vm_can_resolve_localhost(self):
        # virtctl usbredir listens on localhost, and the VM has no DNS.
        def sh(*args, **kwargs):
            return {"search": "linux-image-1.0-1-generic - Linux", "pkgnames": ""}.get(args[1], "")

        with tempfile.TemporaryDirectory() as work:
            # What the packages would unpack to.
            for name in ("bin/busybox", *(f"lib/modules/1.0-1-generic/modules.{i}"
                                          for i in ("order", "builtin", "builtin.modinfo"))):
                path = Path(work, "tree", name)
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("")
            Path(work, "root/lib/modules/1.0-1-generic").mkdir(parents=True)
            with mock.patch.object(usb, "sh", sh), mock.patch.object(usb.subprocess, "run") as run:
                run.return_value.stdout = ""  # The modules are part of the kernel.
                _, root = usb.fetch(work)
            self.assertEqual(Path(root, "etc/hosts").read_text(), "127.0.0.1 localhost\n")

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

    def test_a_failure_report_says_what_the_person_vm_sees(self):
        with tempfile.TemporaryDirectory() as work:
            # No attach has run yet, and the listing fails on stderr.
            for name, text in (("corral", "echo No VMs found"), ("kubectl", "echo x509 >&2; exit 1")):
                program = Path(work, name)
                program.write_text(f"#!/bin/sh\n{text}\n")
                program.chmod(0o755)

            class Person:
                def run(self, command, seconds=60, quiet=False):
                    command = command.replace("/tmp/log", f"{work}/log")
                    env = dict(os.environ, PATH=f"{work}:{os.environ['PATH']}")
                    return subprocess.run(command, shell=True, env=env, stdout=subprocess.PIPE, text=True).stdout

            found = usb.report(Person())
            self.assertIn("No VMs found", found)
            self.assertIn("x509", found)
            self.assertNotIn("No such file", found)
            Path(work, "log").write_text("the stick is busy")
            self.assertIn("the stick is busy", usb.report(Person()))

    def test_a_program_that_cannot_start_in_the_person_vm_is_named(self):
        class Person:
            def wait(self, pattern, seconds, start=0):
                pass

            def run(self, command, seconds=60, quiet=False):
                return "panic: can't load libcrypto.so\nexit=2\n"

            def until(self, command, pattern, seconds=30):
                raise AssertionError(f"the test went on to {command}")

        with self.assertRaises(SystemExit) as failure:
            usb.cluster_scenario(Person(), b"")
        self.assertIn("kubectl starts", str(failure.exception))
        self.assertIn("libcrypto", str(failure.exception))

    def test_the_workflow_runs_no_download_before_it_checks_it(self):
        text = Path(__file__).parents[1].joinpath(".github/workflows/kubevirt-usb.yml").read_text()
        committed = set(re.findall(r"^ +(\w+_SHA256): [0-9a-f]{64}$", text, re.M))
        lines = [line.strip() for line in text.splitlines() if not line.strip().startswith("#")]
        downloads = [i for i, line in enumerate(lines) if re.search(r"\b(curl|wget)\b", line)]
        self.assertTrue(downloads)
        for i in downloads:
            # To a file, and the next line checks that file against a hash from here.
            found = re.fullmatch(r'curl -fsSLo (\S+) "[^"]+"', lines[i])
            self.assertTrue(found, lines[i])
            check = re.fullmatch(r'echo "\$(\w+)  (\S+)" \| sha256sum --check', lines[i + 1])
            self.assertTrue(check, f"{lines[i]} is followed by {lines[i + 1]}")
            self.assertIn(check[1], committed)
            self.assertEqual(check[2], found[1])
        for line in lines:
            # kubectl would read a URL or $from by itself, with no check.
            self.assertNotRegex(line, r"kubectl (create|apply) .*-f [\"']?(\$|https?:)")

    def test_the_flatpak_workflow_tests_a_change_to_the_portal_test(self):
        text = Path(__file__).parents[1].joinpath(".github/workflows/flatpak.yml").read_text()
        for name in ("e2e-usb.py", "e2e-usb-portal.py", "test_e2e_usb.py"):
            self.assertIn(f"      - scripts/{name}\n", text)
        job = text.split("\n  usb-portal:\n")[1].split("\n  attach:\n")[0]
        self.assertIn("run: python3 -m unittest discover -s scripts -p test_e2e_usb.py\n", job)

    def test_the_cloud_image_needs_its_published_sum(self):
        sums = f"{'a' * 64} *{portal.IMAGE}.manifest\n{'b' * 64} *{portal.IMAGE}\n"
        self.assertEqual(portal.published_sum(sums, portal.IMAGE), "b" * 64)
        with self.assertRaises(SystemExit):
            portal.published_sum(sums, "another.img")

    def test_an_old_flatpak_or_portal_is_refused(self):
        portal.at_least("Flatpak", "Flatpak 1.16.1", 1, 16)
        portal.at_least("xdg-desktop-portal", "1.21.0+ds-1ubuntu1", 1, 20)
        for found in ("Flatpak 1.14.10", "no version"):
            with self.assertRaises(SystemExit):
                portal.at_least("Flatpak", found, 1, 16)


if __name__ == "__main__":
    unittest.main()
