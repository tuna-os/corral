import json
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).parents[1]


class RunnerImageHold(unittest.TestCase):
    def test_the_vdi_desktop_job_stays_on_ubuntu_24_04(self):
        ci = ROOT.joinpath(".github/workflows/ci.yml").read_text()
        # The hold goes when the job no longer needs it.
        self.assertRegex(ci, r"(?m)^  vdi-desktop:\n(?:    .*\n)*?    runs-on: ubuntu-24\.04$")
        rules = json.loads(ROOT.joinpath("renovate.json").read_text())["packageRules"]
        holds = [r for r in rules if r.get("matchDatasources") == ["github-runners"]]
        self.assertEqual(len(holds), 1)
        hold = holds[0]
        self.assertEqual(hold["matchPackageNames"], ["ubuntu"])
        # Only what is on 24.04 in ci.yml: other jobs follow new runner images.
        self.assertEqual(hold["matchFileNames"], [".github/workflows/ci.yml"])
        self.assertEqual(hold["matchCurrentValue"], "24.04")
        allowed = re.compile(hold["allowedVersions"].strip("/"))
        self.assertTrue(allowed.search("24.04"))
        self.assertFalse(allowed.search("26.04"))
        self.assertIn("bootc install", hold["description"])

class GuestImageHold(unittest.TestCase):
    def test_the_desktop_test_image_stays_on_ubuntu_24_04(self):
        path = "display/e2e/desktop/Containerfile"
        # The hold goes when the image no longer needs it.
        containerfile = ROOT.joinpath(path).read_text()
        self.assertIn("FROM docker.io/library/ubuntu:24.04@", containerfile)
        self.assertIn("linux-modules-extra", containerfile)
        rules = json.loads(ROOT.joinpath("renovate.json").read_text())["packageRules"]
        holds = [r for r in rules if r.get("matchFileNames") == [path]]
        self.assertEqual(len(holds), 1)
        hold = holds[0]
        self.assertEqual(hold["matchPackageNames"], ["docker.io/library/ubuntu"])
        allowed = re.compile(hold["allowedVersions"].strip("/"))
        self.assertTrue(allowed.search("24.04"))
        self.assertFalse(allowed.search("26.04"))
        self.assertIn("linux-modules-extra", hold["description"])
        # Digest updates of 24.04 still come through.
        self.assertNotIn("enabled", hold)
        self.assertNotIn("matchUpdateTypes", hold)


if __name__ == "__main__":
    unittest.main()
