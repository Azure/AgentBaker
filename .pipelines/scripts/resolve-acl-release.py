#!/usr/bin/env python3
"""Freeze the newest published ACL release whose two gallery versions are visible."""

from datetime import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from urllib.error import URLError
from urllib.parse import urljoin, urlsplit
from urllib.request import Request, urlopen

REGISTRY = "https://mcr.microsoft.com"
REPOSITORY = "azurelinux/3.0/azure-container-linux/release"
API = f"{REGISTRY}/v2/{REPOSITORY}"
GALLERY = "ae6ab47f-1fc9-4b67-8f82-4636119119c9-ACL"
MANIFEST_TYPE = "application/vnd.oci.image.manifest.v1+json"
RELEASE_TYPE = "application/vnd.microsoft.acl.release.v1+json"
EMPTY_CONFIG = {
    "mediaType": "application/vnd.oci.empty.v1+json",
    "digest": "sha256:" + hashlib.sha256(b"{}").hexdigest(),
    "size": 2,
}
MAX_SIZE = 65536
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")
RELEASE_TAG = re.compile(r"release-[0-9]{20}")
SHA256 = re.compile(r"sha256:[0-9a-f]{64}")


def json_document(data):
    def unique_keys(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError("Duplicate JSON field")
            result[key] = value
        return result

    return json.loads(data, object_pairs_hook=unique_keys)


def get(url, media_type):
    request = Request(url, headers={"Accept": media_type})
    with urlopen(request, timeout=60) as response:
        body = response.read(MAX_SIZE + 1)
        if len(body) > MAX_SIZE:
            raise ValueError("MCR response exceeds 65536 bytes")
        return body, response.headers


def release_tags():
    url = f"{API}/tags/list?n=100"
    visited = set()
    tags = set()
    while url:
        if url in visited:
            raise ValueError("MCR tag pagination loop")
        visited.add(url)
        body, headers = get(url, "application/json")
        page = json_document(body)
        if not isinstance(page, dict) or page.get("name") != REPOSITORY:
            raise ValueError("Unexpected MCR tag repository")
        values = page.get("tags")
        if values is None:
            values = []
        if not isinstance(values, list) or not all(isinstance(tag, str) for tag in values):
            raise ValueError("Invalid MCR tags")
        for tag in values:
            if RELEASE_TAG.fullmatch(tag):
                if tag in tags:
                    raise ValueError("Duplicate ACL release ID")
                tags.add(tag)
        link = headers.get("Link")
        url = None
        if link:
            match = re.fullmatch(r'<([^>]+)>;\s*rel="?next"?', link.strip())
            if not match:
                raise ValueError("Invalid MCR pagination link")
            url = urljoin(API + "/tags/list", match[1])
            parts = urlsplit(url)
            if (
                parts.scheme != "https"
                or parts.netloc != "mcr.microsoft.com"
                or parts.path != f"/v2/{REPOSITORY}/tags/list"
                or parts.fragment
            ):
                raise ValueError("MCR pagination left the release repository")
    return sorted(tags, reverse=True)


def release_record(tag):
    body, headers = get(f"{API}/manifests/{tag}", MANIFEST_TYPE)
    digest = headers.get("Docker-Content-Digest")
    if digest and digest != "sha256:" + hashlib.sha256(body).hexdigest():
        raise ValueError("MCR manifest digest mismatch")
    manifest = json_document(body)
    if (
        not isinstance(manifest, dict)
        or type(manifest.get("schemaVersion")) is not int
        or manifest["schemaVersion"] != 2
        or manifest.get("mediaType") != MANIFEST_TYPE
        or manifest.get("artifactType") != RELEASE_TYPE
    ):
        raise ValueError("Invalid ACL release manifest")
    config = manifest.get("config")
    if not isinstance(config, dict) or any(config.get(key) != value for key, value in EMPTY_CONFIG.items()):
        raise ValueError("ACL release manifest must use the OCI empty config")
    layers = manifest.get("layers")
    if not isinstance(layers, list) or len(layers) != 1 or not isinstance(layers[0], dict):
        raise ValueError("ACL release manifest must have one layer")
    layer = layers[0]
    if (
        layer.get("mediaType") != RELEASE_TYPE
        or not isinstance(layer.get("annotations"), dict)
        or layer.get("annotations", {}).get("org.opencontainers.image.title") != "release.json"
        or type(layer.get("size")) is not int
        or not 0 < layer["size"] <= MAX_SIZE
        or not isinstance(layer.get("digest"), str)
        or not SHA256.fullmatch(layer["digest"])
    ):
        raise ValueError("Invalid ACL release layer descriptor")
    body, _ = get(f"{API}/blobs/{layer['digest']}", RELEASE_TYPE)
    if len(body) != layer["size"] or "sha256:" + hashlib.sha256(body).hexdigest() != layer["digest"]:
        raise ValueError("ACL release layer size or digest mismatch")
    record = json_document(body)
    if (
        not isinstance(record, dict)
        or set(record) != {"schemaVersion", "releaseId", "galleryName", "images"}
        or type(record["schemaVersion"]) is not int
        or record["schemaVersion"] != 1
        or record["releaseId"] != tag.removeprefix("release-")
        or record["galleryName"] != "acl"
        or not isinstance(record["images"], dict)
        or set(record["images"]) != {"amd64", "arm64"}
    ):
        raise ValueError("Invalid ACL release record")
    for arch, image in record["images"].items():
        if (
            not isinstance(image, dict)
            or set(image) != {"imageDefinition", "version"}
            or image["imageDefinition"] != f"acl-3.0-{arch}"
            or not isinstance(image["version"], str)
            or not VERSION.fullmatch(image["version"])
        ):
            raise ValueError("Invalid ACL release image")
    return record


def timestamp(value):
    if not isinstance(value, str):
        raise ValueError("Expected a timestamp string")
    fraction = re.search(r"\.(\d+)", value)
    whole = re.sub(r"\.\d+", "", value).replace("T", " ")
    # Keep Azure's sub-microsecond precision without floating-point rounding.
    return datetime.strptime(whole, "%Y-%m-%d %H:%M:%S%z"), (
        (fraction[1] if fraction else "") + "000000000"
    )[:9]


def visible_versions(arch, location):
    cutoff = timestamp(os.environ["SYSTEM_PIPELINESTARTTIME"])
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
    return {
        item.get("name") for item in versions
        if item.get("excludeFromLatest") is False and timestamp(item.get("publishedDate")) < cutoff
    }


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
    recorded = json_document(path.read_bytes()) if path.exists() else {}
    if not isinstance(recorded, dict):
        raise ValueError("Expected recorded ACL image versions to be an object")
    required = False
    for arch, values in requests.items():
        if "latest" not in values:
            continue
        key = f"acl-3.0-{arch}"
        version = recorded.get(key)
        if key not in recorded:
            required = True
        elif not isinstance(version, str) or not VERSION.fullmatch(version):
            location = "eastus" if os.environ.get("ENVIRONMENT", "").lower() == "prod" else os.environ.get("PACKER_BUILD_LOCATION", "")
            raise ValueError(
                f"No numeric ACL image version for {key} in {location}: {version!r} (saved source: {path})"
            )
    return required


def main():
    try:
        if not needs_release():
            return 0
        location = os.environ["PACKER_BUILD_LOCATION"]
        if os.environ.get("ENVIRONMENT", "").lower() == "prod":
            location = "eastus"
        visible = {arch: visible_versions(arch, location) for arch in ("amd64", "arm64")}
        for tag in release_tags():
            record = release_record(tag)
            if all(record["images"][arch]["version"] in visible[arch] for arch in visible):
                amd64 = record["images"]["amd64"]["version"]
                arm64 = record["images"]["arm64"]["version"]
                print(f"ACL release resolved: {record['releaseId']}, amd64={amd64}, arm64={arm64} in {location}")
                print(f"##vso[task.setvariable variable=ID;isOutput=true]{record['releaseId']}")
                print(f"##vso[task.setvariable variable=AMD64_VERSION;isOutput=true]{amd64}")
                print(f"##vso[task.setvariable variable=ARM64_VERSION;isOutput=true]{arm64}")
                return 0
        raise ValueError("No published ACL release has both versions present and explicitly unhidden")
    except (ValueError, KeyError, TypeError, OSError, URLError, subprocess.CalledProcessError) as error:
        if isinstance(error, subprocess.CalledProcessError) and error.stderr:
            print(error.stderr, file=sys.stderr)
        message = str(error).replace("\r", " ").replace("\n", " ")
        print(f"##vso[task.logissue type=error]Failed to resolve one ACL release: {message}")
        return 1


if __name__ == "__main__":
    sys.exit(main())
