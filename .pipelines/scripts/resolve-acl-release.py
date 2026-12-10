#!/usr/bin/env python3
"""Freeze the newest published ACL release whose two gallery versions are visible."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys
GALLERY = "ae6ab47f-1fc9-4b67-8f82-4636119119c9-ACL"
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")


def json_document(data):
    def unique_keys(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError("Duplicate JSON field")
            result[key] = value
        return result

    return json.loads(data, object_pairs_hook=unique_keys)


def visible_versions(arch, location):
    result = subprocess.run(
        [
            "az", "sig", "image-version", "list-shared",
            "--gallery-unique-name", GALLERY,
            "--gallery-image-definition", f"acl-3.0-{arch}",
            "--location", location, "--shared-to", "tenant", "--output", "json",
        ],
        check=True, capture_output=True, text=True,
    )
    versions = json_document(result.stdout)
    if not isinstance(versions, list) or not all(isinstance(item, dict) for item in versions):
        raise ValueError("Expected a shared-gallery image version array")
    return {item.get("name") for item in versions if item.get("excludeFromLatest") is False}


def releases(versions):
    result = {}
    for version in versions:
        if not isinstance(version, str) or not VERSION.fullmatch(version):
            raise ValueError("Expected numeric ACL gallery versions")
        date, release_id, counter = map(int, version.split("."))
        candidate = (counter, date, version)
        if release_id not in result or candidate > result[release_id]:
            result[release_id] = candidate
    return {release_id: candidate[2] for release_id, candidate in result.items()}


def needs_release():
    requests = {
        "amd64": [os.environ.get("ACL_REQUESTED_AMD64_VERSION"), os.environ.get("ACL_REQUESTED_CVM_VERSION")],
        "arm64": [os.environ.get("ACL_REQUESTED_ARM64_VERSION")],
    }
    if not any("latest" in values for values in requests.values()):
        return False
    path = Path(os.environ.get(
        "PUBLISHER_BASE_IMAGE_VERSION_JSON", "vhdbuilder/publisher_base_image_version.json"
    ))
    recorded = json_document(path.read_bytes()) if path.is_file() and path.stat().st_size else {}
    if not isinstance(recorded, dict):
        raise ValueError("Expected recorded ACL image versions to be an object")
    required = False
    for arch, values in requests.items():
        if "latest" not in values:
            continue
        version = recorded.get(f"acl-3.0-{arch}")
        if version is None or version == "":
            required = True
        elif not isinstance(version, str) or not VERSION.fullmatch(version):
            raise ValueError("No numeric ACL image version is recorded")
    return required


def main():
    try:
        if not needs_release():
            return 0
        location = os.environ["PACKER_BUILD_LOCATION"]
        if os.environ.get("ENVIRONMENT", "").lower() == "prod":
            location = "eastus"
        visible = {arch: releases(visible_versions(arch, location)) for arch in ("amd64", "arm64")}
        common = visible["amd64"].keys() & visible["arm64"].keys()
        if not common:
            raise ValueError("No published ACL release has both versions present and explicitly unhidden")
        release_id = max(common)
        amd64 = visible["amd64"][release_id]
        arm64 = visible["arm64"][release_id]
        print(f"ACL release resolved: {release_id}, amd64={amd64}, arm64={arm64} in {location}")
        print(f"##vso[task.setvariable variable=ID;isOutput=true]{release_id}")
        print(f"##vso[task.setvariable variable=AMD64_VERSION;isOutput=true]{amd64}")
        print(f"##vso[task.setvariable variable=ARM64_VERSION;isOutput=true]{arm64}")
        return 0
    except (ValueError, KeyError, TypeError, OSError, subprocess.CalledProcessError) as error:
        if isinstance(error, subprocess.CalledProcessError) and error.stderr:
            print(error.stderr, file=sys.stderr)
        message = str(error).replace("\r", " ").replace("\n", " ")
        print(f"##vso[task.logissue type=error]Failed to resolve one ACL release: {message}")
        return 1


if __name__ == "__main__":
    sys.exit(main())
