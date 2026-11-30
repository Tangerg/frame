"""Download a published SDK archive and consume the coordinated public Go tag."""
from __future__ import annotations

import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from urllib.request import Request, urlopen


def download(url: str, limit: int) -> bytes:
    request = Request(url, headers={"User-Agent": "frame-release-consumer"})
    with urlopen(request, timeout=60) as response:
        data = response.read(limit + 1)
    if len(data) > limit:
        raise ValueError(f"release response exceeds {limit} bytes: {url}")
    return data


def release_asset(release: dict, name: str) -> str:
    urls = [asset["browser_download_url"] for asset in release["assets"] if asset["name"] == name]
    if len(urls) != 1:
        raise ValueError(f"expected exactly one published asset named {name}")
    return urls[0]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tag", required=True, help="published tag matching this checkout's SDK manifest")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    sdk = json.loads((root / "sdk/package.json").read_text())
    if args.tag != "v" + sdk["version"] or not re.fullmatch(r"v0\.\d+\.\d+", args.tag):
        parser.error("release tag must match the checked-out SDK manifest")
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=root, text=True).strip()
    tagged = subprocess.check_output(["git", "rev-parse", "refs/tags/" + args.tag + "^{commit}"], cwd=root, text=True).strip()
    if head != tagged:
        parser.error("published consumption must run from the exact release tag")
    module = re.search(r"^module github.com/([^\s]+)$", (root / "go.mod").read_text(), re.M)
    if module is None:
        raise ValueError("expected the published GitHub Go module")
    repository = module.group(1)
    release = json.loads(download(f"https://api.github.com/repos/{repository}/releases/tags/{args.tag}", 1 << 20))
    if release.get("draft") or release.get("tag_name") != args.tag:
        raise ValueError("expected the exact published release")
    archive_name = f"frame-sdk-{sdk['version']}.tgz"
    checksums = download(release_asset(release, "SHA256SUMS"), 1 << 20).decode("utf-8")
    digests = [match.group(1) for line in checksums.splitlines()
               if (match := re.fullmatch(r"([0-9a-f]{64}) [ *]" + re.escape(archive_name), line))]
    if len(digests) != 1:
        raise ValueError("expected exactly one SDK checksum in the published checksum file")
    data = download(release_asset(release, archive_name), 64 << 20)
    if hashlib.sha256(data).hexdigest() != digests[0]:
        raise ValueError("downloaded SDK checksum differs from the published artifact")
    # Install these exact downloaded bytes; do not repack the working tree.
    with tempfile.TemporaryDirectory(prefix="frame-published-consumer-") as directory:
        archive = Path(directory) / archive_name
        archive.write_bytes(data)
        subprocess.run(["npm", "run", "check:pack", "--", "--artifact", str(archive)], cwd=root, check=True)
    subprocess.run([sys.executable, "scripts/go-consumer.py", "--public", "--version", args.tag], cwd=root, check=True)
    print(f"Verified downloaded {archive_name} and public Go module {args.tag}.")


if __name__ == "__main__":
    main()
