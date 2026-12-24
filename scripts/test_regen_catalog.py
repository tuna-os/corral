"""Offline regression tests for the public catalog refresh."""
import datetime
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
import urllib.error
import urllib.request
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location("regen_catalog", Path(__file__).with_name("regen-catalog.py"))
catalog = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(catalog)


class Response:
    def __init__(self, stdout="", returncode=0, stderr=""):
        self.stdout, self.returncode, self.stderr = stdout, returncode, stderr


def listing(owner="ublue-os", ident="bluefin", image=None, tag="stable", **changes):
    image = image or f"ghcr.io/{owner}/{ident}"
    entry = {
        "id": ident, "owner": owner, "name": "Bluefin", "variant": "Developer", "summary": "A GNOME desktop.",
        "image": image, "tag": tag, "ref": f"{image}:{tag}", "source": f"{owner}/{ident}",
        "signature": {"key": f"https://raw.githubusercontent.com/{owner}/{ident}/main/cosign.pub"},
        "desktop": "gnome", "desktopName": "GNOME", "base": "Fedora 44", "architectures": ["amd64"],
        "hardware": [], "family": {"id": "universal-blue", "name": "Universal Blue"},
        "hidden": False, "stale": False,
        "check": {"ok": True, "digest": "sha256:" + "a" * 64, "architecturesFound": ["amd64", "arm64"]},
        "escapeHatch": {"signer": {"keySha256": "b" * 64}},
    }
    entry.update(changes)
    return {key: value for key, value in entry.items() if value is not None}


class CatalogRefreshTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.output = Path(self.tmp.name) / "catalog.go"
        self.original = ('package catalog\n\n'
                         'var generatedBootcImages = []BootcImage{\n'
                         '\t{Name: "bluefin", Description: "old", Image: "ghcr.io/ublue-os/bluefin:latest", Source: "source", Logo: "gnome"},\n'
                         '\t{Name: "retained", Description: "old", Image: "ghcr.io/tuna-os/retained:old", Source: "source", Logo: "linux"},\n'
                         '\t{Name: "tuna-bonito", Description: "old", Image: "ghcr.io/tuna-os/bonito:xfce-nvidia-linux-arm64", Source: "source", Logo: "linux"},\n'
                         '}\n\nvar generatedBootcOldNames = []BootcOldName{\n'
                         '\t{Name: "ancient", Image: "ghcr.io/tuna-os/ancient:v1", Note: "gone"},\n'
                         '}\n\nvar generatedISOs = []Image{\n'
                         '\t{Name: "existing-iso", Description: "old", ISO: "https://example.com/old.iso", Source: "source", Logo: "linux", Variant: "desktop"},\n'
                         '}\n')
        self.output.write_text(self.original)
        self.date = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0)
        self.commands = []
        self.cosign = Response()
        for p in (patch.object(catalog, "OUT", str(self.output)),
                  patch.object(catalog.shutil, "which", return_value="/usr/bin/cosign"),
                  patch.object(catalog, "sh", side_effect=self.command),
                  patch.object(catalog, "ISO_CANDIDATES", [("new-iso", "https://example.com/new.iso", "new", "source", "linux")])):
            p.start()
            self.addCleanup(p.stop)

    def command(self, *args):
        self.commands.append(args)
        if args[0] == "cosign":
            return self.cosign
        return Response("HTTP/2 200\r\nContent-Type: application/vnd.efi.iso\r\nLast-Modified: " +
                        self.date.strftime("%a, %d %b %Y %H:%M:%S GMT") + "\r\n\r\n")

    def document(self, *entries, **changes):
        return json.dumps({"schemaVersion": 1, "generatedAt": self.date.isoformat(), "entries": list(entries), **changes}).encode()

    def refresh(self, *entries, args=("--images-only",), **changes):
        body = self.document(*entries, **changes)
        with patch.object(catalog, "fetch", side_effect=lambda url: body if url == catalog.CATALOG_URL else b"bundle"):
            catalog.main(args)
        return self.output.read_text()

    def assert_refused(self, *entries, message="", **changes):
        with self.assertRaisesRegex(catalog.RefreshError, message):
            self.refresh(*entries, **changes)
        self.assertEqual(self.output.read_text(), self.original)

    # The signature

    def test_good_signature_is_checked_against_the_exact_identity(self):
        self.refresh(listing())
        [command] = [c for c in self.commands if c[0] == "cosign"]
        self.assertEqual(command[1], "verify-blob")
        self.assertEqual(command[command.index("--certificate-identity") + 1],
                         "https://github.com/tuna-os/bootables/.github/workflows/publish.yml@refs/heads/main")
        self.assertEqual(command[command.index("--certificate-oidc-issuer") + 1],
                         "https://token.actions.githubusercontent.com")
        self.assertFalse([a for a in command if "regexp" in a or "insecure" in a])

    def test_bad_signature_refuses_everything(self):
        self.cosign = Response(returncode=1, stderr="invalid signature")
        self.assert_refused(listing(), message="invalid signature")

    def test_missing_cosign_refuses_everything(self):
        with patch.object(catalog.shutil, "which", return_value=None):
            self.assert_refused(listing(), message="cosign is not installed")

    def test_failed_download_refuses_everything(self):
        with patch.object(catalog.OPENER, "open", side_effect=urllib.error.URLError("no route")):
            with self.assertRaisesRegex(catalog.RefreshError, "could not download"):
                catalog.main([])
        self.assertEqual(self.output.read_text(), self.original)

    def test_local_file_needs_its_flag(self):
        path = Path(self.tmp.name) / "catalog.json"
        path.write_bytes(self.document(listing()))
        with patch.object(catalog, "fetch", side_effect=AssertionError("must not download")):
            catalog.main(["--images-only", "--unverified-catalog", str(path)])
        self.assertIn("ghcr.io/ublue-os/bluefin:stable", self.output.read_text())
        self.assertEqual(self.commands, [])

    def test_old_future_or_replayed_catalog_is_refused(self):
        for days in (-15, 1):
            self.assert_refused(listing(), message="not recent",
                                generatedAt=(self.date + datetime.timedelta(days=days)).isoformat())
        self.refresh(listing())
        with self.assertRaisesRegex(catalog.RefreshError, "older than the one used"):
            self.refresh(listing(), generatedAt=(self.date - datetime.timedelta(days=1)).isoformat())

    # The listings

    def test_fields_that_help_to_choose(self):
        text = self.refresh(listing(experimental=True, hardware=["nvidia", "arm"]))
        for want in ('Name: "bluefin"', 'Description: "Bluefin (Developer) \u2014 A GNOME desktop."',
                     'Image: "ghcr.io/ublue-os/bluefin:stable"', 'Source: "github.com/ublue-os/bluefin"',
                     'Publisher: "Universal Blue"', 'Desktop: "GNOME"', 'Base: "Fedora 44"',
                     'Architectures: []string{"amd64", "arm64"}', "Experimental: true", 'MadeFor: "NVIDIA GPUs"',
                     'Page: "https://bootables.org/image.html?id=bluefin"', 'KeySHA256: "' + "b" * 64 + '"',
                     "// checked: sha256:" + "a" * 64):
            self.assertIn(want, text)
        self.assertNotIn("Stale", text)

    def test_keyless_signer(self):
        identity = r"^https://github\.com/tuna-os/ohio/\.github/workflows/[^@]+@refs/heads/main$"
        text = self.refresh(listing(signature={"keyless": {"issuer": catalog.CATALOG_ISSUER, "identityRegexp": identity}}))
        self.assertIn(f"Signer: BootcSigner{{Issuer: {json.dumps(catalog.CATALOG_ISSUER)}, Identity: {json.dumps(identity)}}}", text)

    def test_missing_optional_fields(self):
        text = self.refresh(listing(variant=None, summary=None, family=None, desktop=None, desktopName=None, base=None,
                                    hardware=None, stale=None, escapeHatch=None))
        self.assertIn('Description: "Bluefin", ', text)
        self.assertIn('Publisher: "ublue-os"', text)
        self.assertNotIn("Desktop:", text)

    def test_missing_required_fields_refuse_everything(self):
        for key in ("id", "owner", "name", "image", "tag", "ref", "source", "signature"):
            with self.subTest(key):
                entry = listing()
                del entry[key]
                self.assert_refused(listing(ident="other"), entry, message="invalid|no name")

    def test_failed_hidden_and_other_architectures_are_left_out(self):
        def check(**changes):
            return {"ok": True, "digest": "sha256:" + "a" * 64, "architecturesFound": ["amd64"], **changes}
        text = self.refresh(listing(), listing(ident="hidden", hidden=True), listing(ident="unknown", hidden=None),
                            listing(ident="failed", check=check(ok=False)), listing(ident="unchecked", check=None),
                            listing(ident="riscv", check=check(architecturesFound=["riscv64"])))
        self.assertEqual(text.count("// checked:"), 1)
        for name in ("hidden", "unknown", "failed", "unchecked", "riscv"):
            self.assertIn(f"// left out: ublue-os/{name}: ", text)

    def test_text_cannot_leave_its_string(self):
        text = self.refresh(listing(
            name='"}, {Name: "evil', summary="a\nvar x = 1 // \u202e\u200b\ufeff\x00 `\\ " + "z" * 5000,
            base='\\', family={"name": "\u2028\u2029"}, desktopName="G\tN"))
        rows = [line for line in text.splitlines() if "ublue-os/bluefin" in line]
        self.assertEqual(len(rows), 1)
        self.assertTrue(catalog.BOOTC_ROW.fullmatch(rows[0]))
        self.assertIn(r'Description: "\"}, {Name: \"evil (Developer)', rows[0])
        self.assertIn(r'Base: "\\"', rows[0])
        self.assertIn('Desktop: "G N"', rows[0])
        self.assertLess(len(rows[0]), 1000)
        for bad in "\x00\u202e\u200b\ufeff\u2028\u2029":
            self.assertNotIn(bad, text)
        images, _, _, _ = catalog.existing_catalog()
        self.assertEqual(list(images), ["bluefin"])

    def test_hostile_references_refuse_everything(self):
        for image in ("--privileged", "-v/:/host", "ghcr.io/a b/c", "ghcr.io/x\n--privileged", "ghcr.io/x/../y",
                      "ghcr.io/x/y\n", "localhost/x", "x", "127.0.0.1/x", "http://ghcr.io/x/y", "ghcr.io/X/y",
                      "ghcr.io/x/y;id", "ghcr.io/x/$(id)", "ghcr.io/" + "x" * 300, 7, ["ghcr.io/x/y"]):
            with self.subTest(image):
                self.assert_refused(listing(), listing(ident="evil", image=image), message="evil")
        for tag in ("-rm", "a b", "stable\n", "", "x" * 129, "a@sha256:b"):
            with self.subTest(tag):
                self.assert_refused(listing(), listing(ident="evil", tag=tag), message="evil")
        self.assert_refused(listing(ref="ghcr.io/other/image:stable"), message="invalid ref")

    def test_hostile_names_and_signers_refuse_everything(self):
        for change in ({"ident": "../x"}, {"ident": "-x"}, {"ident": "bluefin\n"}, {"owner": "Ublue-OS"}, {"owner": "a/b"},
                       {"source": "../.."}, {"signature": {"key": "http://raw.githubusercontent.com/a/b/main/cosign.pub"}},
                       {"signature": {"key": "https://evil.example/cosign.pub"}},
                       {"signature": {"keyless": {"identityRegexp": ".*"}}},
                       {"signature": {"keyless": {"issuer": "https://evil.example", "identityRegexp": r"^https://github\.com/x$"}}},
                       {"signature": {"key": "x", "keyless": {}}}, {"signature": "x"},
                       {"escapeHatch": {"signer": {"keySha256": "short"}}},
                       {"check": {"ok": True, "architecturesFound": ["amd64"], "digest": "sha256:0"}}):
            with self.subTest(change):
                self.assert_refused(listing(image="ghcr.io/x/y", **{"ident": "good", **change}))

    def test_wrong_documents_refuse_everything(self):
        self.assert_refused(message="offers no image")
        self.assert_refused("not an object")
        self.assert_refused(listing(), schemaVersion=2, message="unknown format")
        self.assert_refused(listing(), entries={}, message="unknown format")
        self.assert_refused(listing(), generatedAt="yesterday", message="timestamp")
        for body in (b"<html>", b"[]", b"\xff", b"[" * 100000):
            with self.assertRaises(catalog.RefreshError):
                catalog.parse_catalog(body)

    # The names

    def test_names_are_made_of_owner_and_id(self):
        text = self.refresh(listing(), listing("projectbluefin", "dakota"), listing("wayblueorg", "sway"),
                            listing("tuna-os", "bonito-gnome", image="ghcr.io/tuna-os/bonito", tag="gnome"),
                            listing("tuna-os", "bonito-kde", image="ghcr.io/tuna-os/bonito", tag="kde"))
        images, _, _, _ = catalog.existing_catalog()
        self.assertEqual(images, {
            "bluefin": "ghcr.io/ublue-os/bluefin:stable", "projectbluefin-dakota": "ghcr.io/projectbluefin/dakota:stable",
            "wayblueorg-sway": "ghcr.io/wayblueorg/sway:stable", "tuna-bonito-gnome": "ghcr.io/tuna-os/bonito:gnome",
            "tuna-bonito-kde": "ghcr.io/tuna-os/bonito:kde"})
        self.assertIn('{Name: "tuna-bonito", Image: "ghcr.io/tuna-os/bonito:gnome", Note: "now called tuna-bonito-gnome"}', text)

    def test_a_name_never_disappears(self):
        text = self.refresh(listing())
        self.assertIn('{Name: "retained", Image: "ghcr.io/tuna-os/retained:old", Note: "not in the bootables.org catalog"}', text)
        self.assertIn('{Name: "ancient", Image: "ghcr.io/tuna-os/ancient:v1", ', text)
        text = self.refresh(listing(hidden=True), listing(ident="aurora"))
        self.assertIn('{Name: "bluefin", Image: "ghcr.io/ublue-os/bluefin:stable", Note: "listed on bootables.org, but hidden"}', text)
        text = self.refresh(listing())
        self.assertEqual(text.count('Name: "bluefin"'), 1)
        self.assertIn('{Name: "aurora", Image: "ghcr.io/ublue-os/aurora:stable", ', text)

    def test_two_listings_cannot_have_one_name(self):
        self.assert_refused(listing(), listing(), message="already in use")
        # also when the rightful one is not offered at the moment
        self.assert_refused(listing(ident="bazzite-deck", hidden=True), listing("bazzite", "deck"), message="already in use")

    def test_a_name_cannot_go_to_another_publisher(self):
        self.assert_refused(listing(), listing("tuna", "bonito"), message="tuna-bonito was ghcr.io/tuna-os/bonito")

    def test_what_suits_a_vm_comes_first(self):
        text = self.refresh(listing(ident="aa", hardware=["handheld"]), listing(ident="bb", experimental=True), listing(ident="cc"),
                            listing(ident="dd", check={"ok": True, "digest": "sha256:" + "a" * 64, "architecturesFound": ["arm64"]}))
        self.assertEqual(list(catalog.existing_catalog()[0]), ["cc", "bb", "aa", "dd"], text)

    # The file and the ISOs

    def test_refresh_round_trips_and_adds_isos(self):
        first = self.refresh(listing(), args=())
        self.assertIn('"existing-iso"', first)
        self.assertIn('"new-iso"', first)
        self.assertEqual(self.refresh(listing(), args=()), first)

    def test_iso_error_after_successful_images_never_replaces_catalog(self):
        def command(*args):
            return Response(returncode=0 if args[0] == "cosign" else 22)
        with patch.object(catalog, "sh", side_effect=command):
            self.assert_refused(listing(), args=(), message="ISO request failed")

    def test_cross_host_redirect_drops_authorization(self):
        request = urllib.request.Request("https://ghcr.io/v2/example", headers={"Authorization": "Bearer secret"})
        redirect = catalog.SafeRedirect().redirect_request(request, None, 302, "Found", {}, "https://example.com/object")
        self.assertIsNone(redirect.get_header("Authorization"))
        with self.assertRaises(catalog.RefreshError):
            catalog.SafeRedirect().redirect_request(request, None, 302, "Found", {}, "http://ghcr.io/object")

    def test_non_success_or_missing_last_modified_is_an_error(self):
        for headers in ("HTTP/2 404\r\nLast-Modified: Thu, 01 Jan 2026 00:00:00 GMT\r\n\r\n",
                        "HTTP/2 200\r\nContent-Type: text/html\r\n\r\n",
                        "HTTP/2 200\r\nContent-Type: application/vnd.efi.iso\r\n\r\n"):
            with patch.object(catalog, "sh", return_value=Response(headers)):
                with self.assertRaises(catalog.RefreshError):
                    catalog.iso_last_modified("https://example.com/image.iso")

    def test_redirect_uses_final_headers(self):
        headers = ("HTTP/2 302\r\nLast-Modified: Thu, 01 Jan 2026 00:00:00 GMT\r\n\r\n"
                   "HTTP/2 200\r\nContent-Type: application/vnd.efi.iso\r\nLast-Modified: Fri, 02 Jan 2026 00:00:00 GMT\r\n\r\n")
        with patch.object(catalog, "sh", return_value=Response(headers)):
            self.assertEqual(catalog.iso_last_modified("https://example.com/image.iso").day, 2)

    def test_all_failed_isos_are_named(self):
        with patch.object(catalog, "iso_last_modified", side_effect=lambda url: (_ for _ in ()).throw(catalog.RefreshError(url))):
            with self.assertRaises(catalog.RefreshError) as refused:
                catalog.fetch_isos({})
        for candidate in catalog.ISO_CANDIDATES:
            self.assertIn(candidate[1], str(refused.exception))

    def test_stale_isos_preserve_existing(self):
        old = {"old": ("old", "description", "https://example.com/old.iso", "source", "logo", "")}
        with patch.object(catalog, "iso_last_modified", return_value=self.date - datetime.timedelta(days=90)):
            self.assertEqual(catalog.fetch_isos(old), old)

    def test_unparseable_existing_catalog_is_not_overwritten(self):
        self.original = self.original.replace('Image: "ghcr.io', 'Image: "x" + "ghcr.io', 1)
        self.output.write_text(self.original)
        self.assert_refused(listing(), message="cannot safely parse")


class CommittedCatalogTests(unittest.TestCase):
    """The checked-in candidate list and generated catalog, unpatched."""

    def test_aurora_isos_use_upstream_names(self):
        # Aurora dropped "-webui" from its ISO names; the old URLs return 404
        # and abort the weekly refresh.
        urls = {name: url for name, url, *_ in catalog.ISO_CANDIDATES if name.startswith("aurora")}
        self.assertEqual(urls, {
            "aurora-iso": "https://dl.getaurora.dev/aurora-stable-x86_64.iso",
            "aurora-nvidia-open-iso": "https://dl.getaurora.dev/aurora-nvidia-open-stable-x86_64.iso"})

    def test_generated_isos_match_candidates(self):
        # A candidate whose URL differs from its generated row fails the
        # refresh with an ISO name collision, so the two must change together.
        _, _, isos, _ = catalog.existing_catalog()
        for name, url, *_ in catalog.ISO_CANDIDATES:
            if name in isos:
                self.assertEqual(isos[name][2], url, name)


class TrackedFilesTests(unittest.TestCase):
    """What the repository tracks beside these scripts."""

    def test_no_compiled_python_is_tracked(self):
        # Python loads a compiled file from __pycache__ in place of the source
        # beside it, without reading the source when the file says so (PEP 552,
        # unchecked hash). A review sees such a file only as a binary change.
        root = Path(__file__).resolve().parent.parent
        try:
            listed = subprocess.run(
                ["git", "-C", str(root), "ls-files", "-z", "--", "*.pyc", "*.pyo", "*.pyd"],
                capture_output=True, text=True, check=True).stdout
        except (OSError, subprocess.CalledProcessError):
            self.skipTest("not a git checkout")
        self.assertEqual([name for name in listed.split("\0") if name], [])


if __name__ == "__main__":
    unittest.main()
