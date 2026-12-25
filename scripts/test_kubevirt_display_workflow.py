import re
import unittest
from pathlib import Path


class MigrationJob(unittest.TestCase):
    def test_it_runs_no_download_before_it_checks_it(self):
        text = Path(__file__).parents[1].joinpath(".github/workflows/kubevirt-display.yml").read_text()
        job = re.search(r"^  migration:\n((?:    .*\n|\n)+)", text, re.M)[1]
        committed = set(re.findall(r"^ +(\w+_SHA256): [0-9a-f]{64}$", job, re.M))
        lines = [line.strip() for line in job.splitlines() if not line.strip().startswith("#")]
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


if __name__ == "__main__":
    unittest.main()
