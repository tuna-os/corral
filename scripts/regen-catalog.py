#!/usr/bin/env python3
"""Refresh the generated catalog: bootc images from bootables.org, installer ISOs.

The bootc images come from https://bootables.org/v1/catalog.json, a public
catalog that checks each listing's image and signature. This script downloads
that file with its Sigstore bundle and verifies it with cosign against the
identity of the workflow that publishes it. Without cosign, or when the
signature, the date or any listing is not right, nothing is written.

The text of the catalog comes from the public, so every value is checked or
cleaned before it goes into Go source. A name that was in the last generated
catalog never disappears: when its listing goes away or fails its check, the
name moves to generatedBootcOldNames and still resolves to its image.

Run with `python3 scripts/regen-catalog.py`. Requires Python, curl and cosign.
"""
import argparse
import datetime
import email.utils
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unicodedata
import urllib.error
import urllib.parse
import urllib.request

FRESH_DAYS = 60
OUT = "pkg/catalog/catalog_generated.go"

BOOTABLES = "https://bootables.org"
CATALOG_URL = BOOTABLES + "/v1/catalog.json"
BUNDLE_URL = CATALOG_URL + ".sigstore.json"
# The signer that the bootables README names, exact and never a pattern.
CATALOG_ISSUER = "https://token.actions.githubusercontent.com"
CATALOG_IDENTITY = "https://github.com/tuna-os/bootables/.github/workflows/publish.yml@refs/heads/main"
MAX_DOWNLOAD = 16 * 1024 * 1024
# bootables.org publishes every night. An older file is a stuck or replayed one.
MAX_CATALOG_DAYS = 14

# Corral's own names for the listings of these owners came before this catalog.
# Every other listing is named OWNER-ID.
OWNER_PREFIX = {"ublue-os": "", "projectbluefin": "projectbluefin-", "tuna-os": "tuna-"}

# Names of older versions whose listing now has another name. They stood for a
# repository with many desktops, and now mean its GNOME image.
MOVED = {
    "tuna-albacore": "tuna-albacore-gnome",
    "tuna-bonito": "tuna-bonito-gnome",
    "tuna-grouper": "tuna-grouper-gnome",
    "tuna-skipjack": "tuna-skipjack-gnome",
    "tuna-yellowfin": "tuna-yellowfin-gnome",
}

ARCHITECTURES = ("amd64", "arm64")
# Hardware that a VM does not have. "arm" and "server" are not of that kind.
SPECIAL_HARDWARE = (("handheld", "handhelds"), ("nvidia", "NVIDIA GPUs"), ("apple", "Apple hardware"))
# simple-icons slugs; anything else gets the plain Linux logo.
LOGOS = {"gnome": "gnome", "kde": "kde", "xfce": "xfce", "sway": "sway", "hyprland": "hyprland",
         "niri": "niri", "gamescope": "steam"}

# Candidate installer ISOs (name, URL, description, source, logo).
ISO_CANDIDATES = [
    ("bluefin-iso", "https://download.projectbluefin.io/bluefin-stable-x86_64.iso", "Bluefin — GNOME bootc desktop (installer ISO)", "projectbluefin.io", "gnome"),
    ("aurora-iso", "https://dl.getaurora.dev/aurora-stable-x86_64.iso", "Aurora — KDE Plasma bootc desktop (installer ISO)", "getaurora.dev", "kde"),
    ("aurora-nvidia-open-iso", "https://dl.getaurora.dev/aurora-nvidia-open-stable-x86_64.iso", "Aurora — KDE, NVIDIA open driver (installer ISO)", "getaurora.dev", "kde"),
    ("bazzite-iso", "https://download.bazzite.gg/bazzite-stable-amd64.iso", "Bazzite — gaming desktop (installer ISO)", "bazzite.gg", "steam"),
    ("bazzite-deck-iso", "https://download.bazzite.gg/bazzite-deck-stable-amd64.iso", "Bazzite Deck — handheld (installer ISO)", "bazzite.gg", "steam"),
]

CUTOFF = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=FRESH_DAYS)
STRING = r'"(?:[^"\\]|\\.)*"'
BOOTC_ROW = re.compile(r'\s*\{Name: (' + STRING + r'), Description: ' + STRING + r', Image: (' + STRING + r'), .*\},')
OLD_NAME_ROW = re.compile(r'\s*\{Name: (' + STRING + r'), Image: (' + STRING + r'), Note: (' + STRING + r')\},')
ISO_ROW = re.compile(r'\s*\{Name: (' + STRING + r'), Description: (' + STRING + r'), ISO: (' + STRING + r'), Source: (' + STRING + r'), Logo: (' + STRING + r'), Variant: "desktop"\},')

DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
# A full reference: registry with a domain name, repository, tag. It starts
# with a letter or digit and holds no space, so it is never read as an option.
IMAGE = re.compile(r"(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}(?::[0-9]{1,5})?"
                   r"(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)+")
TAG = re.compile(r"[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}")
OWNER = re.compile(r"[a-z0-9](?:[a-z0-9-]{0,37}[a-z0-9])?")
LISTING_ID = re.compile(r"[a-z0-9][a-z0-9-]{1,62}")
SOURCE = re.compile(r"[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}")
KEY_URL = re.compile(r"https://raw\.githubusercontent\.com/[A-Za-z0-9._/-]{1,300}\.pub")
IDENTITY = re.compile(r"\^https://github\\\.com/[\x21-\x7e]{1,300}\$")


class RefreshError(Exception):
    pass


def sh(*args):
    try:
        return subprocess.run(args, capture_output=True, text=True, timeout=90)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise RefreshError(f"{args[0]} could not complete") from exc


def parse_dt(value):
    try:
        result = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
        if result.tzinfo is None:
            raise ValueError("missing timezone")
        return result
    except (AttributeError, TypeError, ValueError) as exc:
        raise RefreshError("invalid upstream timestamp") from exc


class SafeRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        old, new = urllib.parse.urlsplit(req.full_url), urllib.parse.urlsplit(newurl)
        if new.scheme != "https":
            raise RefreshError("server redirected to a non-HTTPS URL")
        redirected = super().redirect_request(req, fp, code, msg, headers, newurl)
        if redirected and old.netloc != new.netloc:
            redirected.remove_header("Authorization")
        return redirected


OPENER = urllib.request.build_opener(SafeRedirect())


def fetch(url):
    # The server answers 403 to Python's default User-Agent, so say who asks.
    request = urllib.request.Request(url, headers={"User-Agent": "corral-catalog-refresh"})
    try:
        with OPENER.open(request, timeout=60) as response:
            body = response.read(MAX_DOWNLOAD + 1)
    except (OSError, ValueError) as exc:
        raise RefreshError(f"could not download {url}: {exc}") from exc
    if len(body) > MAX_DOWNLOAD:
        raise RefreshError(f"{url} is too large")
    return body


def verify(catalog, bundle):
    """Check the bytes of the catalog against its Sigstore bundle, or raise."""
    if not shutil.which("cosign"):
        raise RefreshError("cosign is not installed, and the bootables.org catalog is not used unverified")
    with tempfile.TemporaryDirectory() as directory:
        paths = [os.path.join(directory, name) for name in ("catalog.json", "catalog.json.sigstore.json")]
        for path, body in zip(paths, (catalog, bundle)):
            with open(path, "wb") as target:
                target.write(body)
        result = sh("cosign", "verify-blob", "--bundle", paths[1],
                    "--certificate-oidc-issuer", CATALOG_ISSUER,
                    "--certificate-identity", CATALOG_IDENTITY, paths[0])
    if result.returncode:
        raise RefreshError("the signature of the bootables.org catalog is not valid: " + result.stderr.strip()[-500:])


def parse_catalog(body, published_after=""):
    try:
        data = json.loads(body)
    except (ValueError, RecursionError) as exc:
        raise RefreshError("the bootables.org catalog is not JSON") from exc
    if not isinstance(data, dict) or data.get("schemaVersion") != 1 or not isinstance(data.get("entries"), list):
        raise RefreshError("the bootables.org catalog has an unknown format")
    published = parse_dt(data.get("generatedAt"))
    now = datetime.datetime.now(datetime.timezone.utc)
    if not now - datetime.timedelta(days=MAX_CATALOG_DAYS) <= published <= now + datetime.timedelta(hours=1):
        raise RefreshError(f"the bootables.org catalog is of {published.isoformat()}, which is not recent")
    if published_after and published < parse_dt(published_after):
        raise RefreshError("the bootables.org catalog is older than the one used last time")
    return data["entries"], published.isoformat()


def clean(value, limit):
    """Untrusted text as one line without control or invisible characters."""
    if not isinstance(value, str):
        return ""
    kept = "".join(" " if unicodedata.category(c)[0] in "CZ" else c for c in value[:20 * limit])
    kept = " ".join(kept.split())
    return kept if len(kept) <= limit else kept[:limit - 1].rstrip() + "\u2026"


def field(entry, key, pattern):
    value = entry.get(key)
    if not isinstance(value, str) or not pattern.fullmatch(value):
        raise ValueError(f"invalid {key}")
    return value


def signer(entry):
    signature = entry.get("signature")
    if not isinstance(signature, dict) or len({"key", "keyless"} & signature.keys()) != 1:
        raise ValueError("invalid signature")
    if "keyless" in signature:
        keyless = signature["keyless"]
        if not isinstance(keyless, dict) or keyless.get("issuer", CATALOG_ISSUER) != CATALOG_ISSUER:
            raise ValueError("invalid signature issuer")
        return {"Issuer": CATALOG_ISSUER, "Identity": field(keyless, "identityRegexp", IDENTITY)}
    result = {"Key": field(signature, "key", KEY_URL)}
    helper = entry.get("escapeHatch")
    helper = helper.get("signer") if isinstance(helper, dict) else None
    digest = helper.get("keySha256") if isinstance(helper, dict) else None
    if digest is not None:
        if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
            raise ValueError("invalid key digest")
        result["KeySHA256"] = digest
    return result


def corral_name(owner, listing):
    return OWNER_PREFIX.get(owner, owner + "-") + listing


def bootc_row(entry):
    """One listing as the fields of a catalog.BootcImage, or ValueError."""
    owner, listing = field(entry, "owner", OWNER), field(entry, "id", LISTING_ID)
    image, tag = field(entry, "image", IMAGE), field(entry, "tag", TAG)
    ref = f"{image}:{tag}"
    if entry.get("ref") != ref or len(ref) > 255:
        raise ValueError("invalid ref")
    check = entry["check"]
    title, variant = clean(entry.get("name"), 40), clean(entry.get("variant"), 40)
    if not title:
        raise ValueError("no name")
    if variant:
        title += f" ({variant})"
    summary = clean(entry.get("summary"), 140)
    family = entry.get("family")
    family = clean(family.get("name"), 40) if isinstance(family, dict) else ""
    desktop = entry.get("desktop") if isinstance(entry.get("desktop"), str) else ""
    hardware = entry.get("hardware") if isinstance(entry.get("hardware"), list) else []
    row = {
        "Name": corral_name(owner, listing),
        "Description": f"{title} \u2014 {summary}" if summary else title,
        "Image": ref,
        "Source": "github.com/" + field(entry, "source", SOURCE),
        "Publisher": family or owner,
        "Logo": LOGOS.get(desktop, "linux"),
        "Desktop": "" if desktop in ("", "none") else clean(entry.get("desktopName"), 40) or clean(desktop, 40),
        "Base": clean(entry.get("base"), 60),
        "Architectures": [a for a in ARCHITECTURES if a in check["architecturesFound"]],
        "Experimental": entry.get("experimental") is True,
        "Stale": entry.get("stale") is True,
        "MadeFor": " and ".join(text for key, text in SPECIAL_HARDWARE if key in hardware),
        "Page": f"{BOOTABLES}/image.html?id={listing}",
        "Signer": signer(entry),
    }
    digest = check.get("digest")
    if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
        raise ValueError("invalid digest")
    return row, digest


def skip_reason(entry):
    """Why a listing is not offered, or "" to take it."""
    check = entry.get("check")
    if entry.get("hidden") is not False:
        return "hidden"
    if not isinstance(check, dict) or check.get("ok") is not True:
        return "did not pass its latest check"
    found = check.get("architecturesFound")
    if not isinstance(found, list) or not any(a in found for a in ARCHITECTURES):
        return "no amd64 or arm64 build"
    return ""


def order(row):
    """What suits a VM first: ready images, then experimental, then the rest."""
    unsuited = bool(row["MadeFor"]) or "amd64" not in row["Architectures"]
    return (2 if unsuited or row["Stale"] else 1 if row["Experimental"] else 0, row["Name"])


def take_entries(entries):
    """The rows to offer with their digests, and the listings left out with why."""
    rows, skipped, names = {}, {}, set()
    for number, entry in enumerate(entries):
        where = f"listing {number}"
        try:
            if not isinstance(entry, dict):
                raise ValueError("not an object")
            where += " " + ascii(f"{entry.get('owner')}/{entry.get('id')}"[:120])
            owner, listing = field(entry, "owner", OWNER), field(entry, "id", LISTING_ID)
            name = corral_name(owner, listing)
            if name in names:
                raise ValueError(f"the name {name} is already in use")
            names.add(name)
            reason = skip_reason(entry)
            if reason:
                skipped[owner, listing] = reason
            else:
                rows[name] = bootc_row(entry)
        except ValueError as exc:
            raise RefreshError(f"bootables.org {where}: {exc}") from exc
    if not rows:
        raise RefreshError("the bootables.org catalog offers no image")
    return rows, skipped


def publisher(ref):
    """The registry and account of an image, such as ghcr.io/ublue-os."""
    return "/".join(ref.split("/")[:2])


def check_owners(rows, previous):
    """Refuse a listing that takes a name which so far meant another publisher's image."""
    for name, (row, _) in rows.items():
        if name in previous and publisher(previous[name]) != publisher(row["Image"]):
            raise RefreshError(f"{name} was {previous[name]} and would now be {row['Image']}. If that is right, "
                               f"remove the old row from {OUT} and run this again")


def old_names(rows, skipped, previous, previous_old):
    """Names that earlier catalogs had and this one does not list: {name: (image, note)}."""
    result = {}
    failed = {corral_name(*listing): reason for listing, reason in skipped.items()}
    for name, image in {**previous, **previous_old}.items():
        if name in rows:
            continue
        target = MOVED.get(name)
        if target in rows:
            result[name] = (rows[target][0]["Image"], f"now called {target}")
        elif name in failed:
            result[name] = (image, f"listed on bootables.org, but {failed[name]}")
        else:
            result[name] = (image, "not in the bootables.org catalog")
    return result


def section(text, name, kind):
    found = re.findall(r"^var " + name + r" = \[\]" + kind + r"\{\n(.*?)^\}", text, re.S | re.M)
    if len(found) != 1:
        raise ValueError(f"missing section {name}")
    return found[0].splitlines()


def existing_catalog():
    """The last generated file: {name: image}, {old name: image}, ISO rows, catalog date."""
    try:
        with open(OUT, encoding="utf-8") as source:
            text = source.read()
        images, old, isos, upstream = {}, {}, {}, ""
        for name, kind, pattern, into in (("generatedBootcImages", "BootcImage", BOOTC_ROW, images),
                                          ("generatedBootcOldNames", "BootcOldName", OLD_NAME_ROW, old)):
            for line in section(text, name, kind):
                if re.fullmatch(r"\s*// .*", line):
                    continue
                match = pattern.fullmatch(line)
                if not match:
                    raise ValueError("unrecognized catalog row")
                row = [json.loads(value) for value in match.groups()]
                if row[0] in images or row[0] in old:
                    raise ValueError("duplicate catalog name")
                into[row[0]] = row[1]
        for line in section(text, "generatedISOs", "Image"):
            comment = re.fullmatch(r"\s*// upstream: (\S+)", line)
            if comment:
                if upstream:
                    raise ValueError("duplicate upstream annotation")
                upstream = comment.group(1)
                parse_dt(upstream)
                continue
            match = ISO_ROW.fullmatch(line)
            if not match:
                raise ValueError("unrecognized catalog row")
            row = tuple(json.loads(value) for value in match.groups()) + (upstream,)
            upstream = ""
            if row[0] in isos:
                raise ValueError("duplicate catalog name")
            isos[row[0]] = row
        if upstream:
            raise ValueError("orphaned upstream annotation")
        published = re.search(r"^// bootables\.org catalog of (\S+)$", text, re.M)
        return images, old, isos, published.group(1) if published else ""
    except (OSError, ValueError, TypeError) as exc:
        raise RefreshError("cannot safely parse existing generated catalog") from exc


def iso_last_modified(url):
    result = sh("curl", "--silent", "--show-error", "--fail", "--location", "--proto", "=https", "--proto-redir", "=https", "--max-time", "30", "--head", url)
    if result.returncode:
        raise RefreshError(f"ISO request failed: {url}: {result.stderr.strip()[-200:]}")
    # Only the final response's headers count after redirects.
    blocks = re.split(r'\r?\n\r?\n', result.stdout.strip())
    lines = blocks[-1].splitlines()
    if not lines or not re.match(r'^HTTP/\S+ 200(?:\s|$)', lines[0]):
        raise RefreshError(f"unexpected ISO response: {url}")
    content_types = [line.split(':', 1)[1].strip().lower().split(';', 1)[0] for line in lines[1:] if line.lower().startswith('content-type:')]
    if len(content_types) != 1 or content_types[0] not in {"application/vnd.efi.iso", "application/octet-stream", "application/x-iso9660-image"}:
        raise RefreshError(f"unexpected ISO content type: {url}")
    values = [line.split(':', 1)[1].strip() for line in lines[1:] if line.lower().startswith('last-modified:')]
    try:
        if len(values) != 1:
            raise ValueError("missing or duplicate Last-Modified")
        modified = email.utils.parsedate_to_datetime(values[0])
        if modified is None or modified.tzinfo is None:
            raise ValueError("invalid Last-Modified")
        return modified
    except (ValueError, TypeError, OverflowError) as exc:
        raise RefreshError(f"invalid ISO Last-Modified: {url}") from exc


def fetch_isos(existing):
    rows, failed = dict(existing), []
    for name, url, desc, src, logo in ISO_CANDIDATES:
        try:
            modified = iso_last_modified(url)
        except RefreshError as exc:
            failed.append(str(exc))
            continue
        if modified >= CUTOFF:
            if name in rows and rows[name][2] != url:
                raise RefreshError(f"ISO catalog name collision: {name}")
            rows[name] = (name, desc, url, src, logo, modified.isoformat())
    if failed:  # all of them, so that one run shows what to fix
        raise RefreshError("; ".join(failed))
    return rows


def go_value(value):
    if value is True:
        return "true"
    if isinstance(value, list):
        return "[]string{" + ", ".join(go_value(item) for item in value) + "}"
    if isinstance(value, dict):
        return "BootcSigner{" + go_fields(value) + "}"
    # Values hold no control characters, and JSON's escapes of the two that
    # remain (quote and backslash) are Go's too.
    return json.dumps(value, ensure_ascii=False)


def go_fields(row):
    # Name, Description and Image are always there: existing_catalog reads them.
    return ", ".join(f"{key}: {go_value(value)}" for key, value in row.items() if value)


def render(rows, skipped, old, isos, published):
    lines = ["// Code generated by scripts/regen-catalog.py; DO NOT EDIT.",
             "// Bootc images are the listings of bootables.org that passed their check.",
             "// Regenerate with `python3 scripts/regen-catalog.py`.", "", "package catalog", "",
             f"// bootables.org catalog of {published}",
             "var generatedBootcImages = []BootcImage{"]
    for row, digest in sorted(rows.values(), key=lambda item: order(item[0])):
        lines.append(f"\t// checked: {digest}")
        lines.append(f"\t{{{go_fields(row)}}},")
    for (owner, listing), reason in sorted(skipped.items()):
        lines.append(f"\t// left out: {owner}/{listing}: {reason}")
    lines.extend(["}", "", "var generatedBootcOldNames = []BootcOldName{"])
    for name, (image, note) in sorted(old.items()):
        lines.append(f"\t{{Name: {go_value(name)}, Image: {go_value(image)}, Note: {go_value(note)}}},")
    lines.extend(["}", "", "var generatedISOs = []Image{"])
    for n, d, url, src, logo, updated in sorted(isos.values()):
        if updated:
            lines.append(f"\t// upstream: {updated}")
        lines.append(f"\t{{Name: {go_value(n)}, Description: {go_value(d)}, ISO: {go_value(url)}, "
                     f"Source: {go_value(src)}, Logo: {go_value(logo)}, Variant: \"desktop\"}},")
    lines.extend(["}", ""])
    return "\n".join(lines)


def write(text):
    """Replace the file atomically, only after every source and row has succeeded."""
    tmp = None
    try:
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=os.path.dirname(OUT) or ".", delete=False) as target:
            tmp = target.name
            target.write(text)
        os.chmod(tmp, 0o644)
        os.replace(tmp, OUT)
    finally:
        if tmp and os.path.exists(tmp):
            os.unlink(tmp)


def main(argv=()):
    parser = argparse.ArgumentParser(description="Refresh " + OUT)
    parser.add_argument("--images-only", action="store_true", help="leave the installer ISOs as they are")
    parser.add_argument("--unverified-catalog", metavar="FILE",
                        help="for local tests only: read the bootables.org catalog from FILE and check no signature")
    args = parser.parse_args(argv)
    previous, previous_old, isos, last_published = existing_catalog()
    if args.unverified_catalog:
        print("WARNING: the bootc catalog comes from a local file and its signature is NOT checked; "
              "do not commit the result", file=sys.stderr)
        try:
            with open(args.unverified_catalog, "rb") as source:
                body = source.read()
        except OSError as exc:
            raise RefreshError(f"cannot read {args.unverified_catalog}") from exc
    else:
        print("downloading and verifying " + CATALOG_URL, file=sys.stderr)
        body = fetch(CATALOG_URL)
        verify(body, fetch(BUNDLE_URL))
    entries, published = parse_catalog(body, last_published)
    rows, skipped = take_entries(entries)
    check_owners(rows, {**previous, **previous_old})
    old = old_names(rows, skipped, previous, previous_old)
    for (owner, listing), reason in sorted(skipped.items()):
        print(f"  left out {owner}/{listing}: {reason}", file=sys.stderr)
    for name in sorted(set(old) - set(previous_old)):
        print(f"  no longer listed: {name}; it still resolves to {old[name][0]}", file=sys.stderr)
    if not args.images_only:
        print("checking installer ISO sources", file=sys.stderr)
        isos = fetch_isos(isos)
    write(render(rows, skipped, old, isos, published))
    print(f"wrote {OUT}: {len(rows)} images, {len(old)} old names, {len(isos)} ISOs", file=sys.stderr)


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except RefreshError as exc:
        print(f"catalog refresh failed: {exc}", file=sys.stderr)
        sys.exit(1)
