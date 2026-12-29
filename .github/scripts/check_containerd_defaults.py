#!/usr/bin/env python3
"""Require a checked-in review of upstream defaults for Linux containerd pin changes."""

from __future__ import annotations

import argparse
import difflib
import hashlib
import json
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request
import uuid
from pathlib import Path

COMPONENTS = "parts/common/components.json"
REVIEW = ".github/containerd-defaults-review.md"
VERSION = re.compile(
    r"v?(\d+\.\d+\.\d+)(?:-(?:\d+(?:\.(?:azl|cm)\d+)?|ubuntu\d+\.\d+u\d+))?"
)
MAX_DOWNLOAD_BYTES = 256 * 1024 * 1024
# Official Ubuntu 22.04 AMD64 image supplies glibc for the non-static 1.6 releases.
LEGACY_BASE = (
    "docker.io/library/ubuntu@sha256:"
    "9040fa528ca1bf83869d9572c53fa2047335e980ac5606774b369d3363d97591"
)


def git_file(base: str, path: str) -> str:
    return subprocess.run(
        ["git", "show", f"{base}:{path}"],
        check=True, capture_output=True, text=True,
    ).stdout


def linux_pins(document: dict) -> dict[str, tuple[str, ...]]:
    packages = [item for item in document["Packages"] if item["name"] == "containerd"]
    if len(packages) != 1:
        raise ValueError("Expected exactly one containerd package in components.json")
    pins = {}
    for distro, releases in packages[0]["downloadURIs"].items():
        if distro == "windows":
            continue
        for release, config in releases.items():
            for field in ("latestVersion", "previousLatestVersion"):
                versions = set()
                for entry in config["versionsV2"]:
                    version = entry.get(field)
                    if version is None or version == "<SKIP>":
                        continue
                    upstream_version(version)
                    versions.add(version)
                if versions:
                    pins[f"{distro}/{release}/{field}"] = tuple(sorted(versions))
    return pins


def upstream_version(pin: str) -> str:
    match = VERSION.fullmatch(pin)
    if match is None:
        raise ValueError(f"Unsupported containerd pin {pin!r}; cannot determine upstream release")
    return match.group(1)


def pin_changes(before: dict, after: dict) -> dict[tuple, list[str]]:
    old, new = linux_pins(before), linux_pins(after)
    changes = {}
    for variant in sorted(old.keys() | new.keys()):
        pair = (old.get(variant, ()), new.get(variant, ()))
        if pair[0] != pair[1]:
            changes.setdefault(pair, []).append(variant)
    return changes


def download(url: str, destination: Path) -> None:
    with urllib.request.urlopen(url, timeout=60) as response, destination.open("wb") as target:
        size = 0
        while chunk := response.read(1024 * 1024):
            size += len(chunk)
            if size > MAX_DOWNLOAD_BYTES:
                raise ValueError(f"Download exceeds {MAX_DOWNLOAD_BYTES} bytes: {url}")
            target.write(chunk)


def capture_default(version: str, engine: str, directory: Path) -> str:
    """Run only the checksum-verified binary, without daemon or host access."""
    directory.mkdir()
    legacy = version.startswith("1.6.")
    prefix = "containerd" if legacy else "containerd-static"
    filename = f"{prefix}-{version}-linux-amd64.tar.gz"
    url = f"https://github.com/containerd/containerd/releases/download/v{version}/{filename}"
    archive = directory / filename
    checksum = directory / f"{filename}.sha256sum"
    download(url, archive)
    download(f"{url}.sha256sum", checksum)
    records = [line.split() for line in checksum.read_text(encoding="utf-8").splitlines()]
    expected = [row[0] for row in records if len(row) == 2 and row[1].lstrip("*") == filename]
    hasher = hashlib.sha256()
    with archive.open("rb") as source:
        while chunk := source.read(1024 * 1024):
            hasher.update(chunk)
    if expected != [hasher.hexdigest()]:
        raise ValueError(f"SHA256 verification failed for {filename}")
    binary = directory / "containerd"
    with tarfile.open(archive, "r:gz") as source:
        member = source.getmember("bin/containerd")
        if not member.isfile() or member.size > MAX_DOWNLOAD_BYTES:
            raise ValueError(f"Expected a regular containerd binary in {filename}")
        with source.extractfile(member) as content, binary.open("wb") as target:
            shutil.copyfileobj(content, target)
    binary.chmod(0o755)
    archive.unlink()
    checksum.unlink()
    (directory / "Dockerfile").write_text(
        f'FROM {LEGACY_BASE if legacy else "scratch"}\n'
        'COPY containerd /containerd\nUSER 65534:65534\nENTRYPOINT ["/containerd"]\n',
        encoding="utf-8",
    )
    image = f"containerd-defaults-review:{uuid.uuid4().hex}"
    subprocess.run(
        [engine, "build", "--quiet", "--network=none", "--platform=linux/amd64",
         "--tag", image, str(directory)],
        check=True, timeout=120,
    )
    try:
        container = image.replace(":", "-")
        try:
            output = subprocess.run(
                [engine, "run", "--rm", "--name", container, "--pull=never",
                 "--network=none", "--read-only", "--cap-drop=ALL",
                 "--security-opt=no-new-privileges", "--pids-limit=32", "--memory=256m",
                 "--platform=linux/amd64", image, "config", "default"],
                check=True, capture_output=True, text=True, timeout=60,
            ).stdout
        except subprocess.TimeoutExpired:
            subprocess.run(
                [engine, "container", "rm", "--force", container], check=True, timeout=60,
            )
            raise
        if not re.search(r"(?m)^version\s*=\s*[1-9][0-9]*\s*$", output):
            raise ValueError(f"containerd {version} did not emit a config version")
        return output
    finally:
        subprocess.run([engine, "image", "rm", image], check=True, timeout=60)


def review_report(base: str, changes: dict, defaults: dict[str, str]) -> str:
    lines = [
        "# Linux containerd generated-default review", "",
        f"Compared against PR merge base: `{base}`.", "",
        "Source: checksum-verified upstream Linux AMD64 releases, "
        "running `containerd config default`.", "",
        "Review every delta against the AKS templates and conditionals. "
        "This is upstream evidence, not the merged AKS config or a package-patched binary.", "",
    ]
    for (before, after), variants in changes.items():
        lines += [
            "## " + ", ".join(variants), "",
            "Before: " + (", ".join(f"`{pin}`" for pin in before) or "(not pinned)") + ".",
            "After: " + (", ".join(f"`{pin}`" for pin in after) or "(not pinned)") + ".", "",
        ]

        def combined(pins):
            return "".join(defaults[version] for version in sorted({upstream_version(pin) for pin in pins}))

        diff = "".join(difflib.unified_diff(
            combined(before).splitlines(keepends=True),
            combined(after).splitlines(keepends=True),
            fromfile="before/containerd-default.toml",
            tofile="after/containerd-default.toml",
        ))
        if diff:
            lines += ["```diff", diff.rstrip("\n"), "```", ""]
        else:
            lines += ["No generated-default changes.", ""]
    lines += ["🤖 *Generated by GitHub Copilot*", ""]
    return "\n".join(lines)


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True, help="PR merge-base commit")
    parser.add_argument("--output", type=Path, required=True, help="Directory for generated review evidence")
    parser.add_argument("--engine", choices=("docker", "podman"), default="docker")
    parser.add_argument("--update", action="store_true", help=f"Write the expected {REVIEW} for review")
    args = parser.parse_args(argv)
    base = subprocess.run(
        ["git", "rev-parse", "--verify", f"{args.base}^{{commit}}"],
        check=True, capture_output=True, text=True,
    ).stdout.strip()
    changes = pin_changes(
        json.loads(git_file(base, COMPONENTS)),
        json.loads(Path(COMPONENTS).read_text(encoding="utf-8")),
    )
    args.output.mkdir(parents=True, exist_ok=True)
    report_path = args.output / "review.md"
    if not changes:
        report_path.write_text("No Linux containerd version pins changed.\n", encoding="utf-8")
        print("No Linux containerd version pins changed.")
        return 0
    versions = sorted({
        upstream_version(pin)
        for before, after in changes
        for pin in before + after
    })
    defaults = {}
    with tempfile.TemporaryDirectory(prefix="containerd-defaults-") as directory:
        for version in versions:
            print(f"Capturing upstream containerd {version} defaults", flush=True)
            defaults[version] = capture_default(version, args.engine, Path(directory) / version)
            (args.output / f"containerd-{version}-linux-amd64.toml").write_text(
                defaults[version], encoding="utf-8",
            )
    expected = review_report(base, changes, defaults)
    report_path.write_text(expected, encoding="utf-8")
    if args.update:
        Path(REVIEW).write_text(expected, encoding="utf-8")
        print(f"Updated {REVIEW}. Review it and align the AKS templates before committing.")
        return 0
    if not Path(REVIEW).exists() or Path(REVIEW).read_text(encoding="utf-8") != expected:
        print(
            f"Containerd version changed: missing or stale {REVIEW}.\n"
            f"Inspect {report_path}, then run:\n"
            f"python3 .github/scripts/check_containerd_defaults.py --base {base} "
            "--output /tmp/containerd-defaults --update\n"
            "Review and commit the generated report, updating AKS templates where needed.",
            file=sys.stderr,
        )
        return 1
    print(f"Containerd default-diff review is current: {REVIEW}")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except subprocess.CalledProcessError as error:
        if error.stdout:
            print(error.stdout, file=sys.stderr)
        if error.stderr:
            print(error.stderr, file=sys.stderr)
        raise
