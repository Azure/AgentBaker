#!/usr/bin/env python3
"""Resolve a PR-pinned ACL 4.0 source without changing the ACL 3.0 default."""

import argparse
import json
import os
import re
import subprocess
import sys

# Gallery: existing .acl-base-image-vars.yaml. Definitions follow
# acl-3.0-{amd64,arm64}. Regions: the ACL 3.0 production replica set.
GALLERY = "ae6ab47f-1fc9-4b67-8f82-4636119119c9-ACL"
DEFINITIONS = {"amd64": "acl-4.0-amd64", "arm64": "acl-4.0-arm64"}
REGIONS = {"westus2", "centralus", "eastus", "westus", "westus3", "westeurope"}
RELEASE_VERSION = re.compile(r"4\.0\.[0-9]{10}")


def azure(*args):
    result = subprocess.run(
        ["az", *args], check=True, capture_output=True, text=True, timeout=120
    )
    return json.loads(result.stdout)


def context():
    region = os.environ.get("PACKER_BUILD_LOCATION", "")
    if "cvm" in os.environ.get("FEATURE_FLAGS", ""):
        region = os.environ.get("CVM_PACKER_BUILD_LOCATION") or region
    if os.environ.get("ENVIRONMENT", "").lower() == "prod":
        region = "eastus"  # Matches produce-packer-settings.sh's final Linux override.
    if region not in REGIONS:
        raise ValueError("Final build region is outside the proposed ACL 4.0 replica set")
    subscription = os.environ.get("SUBSCRIPTION_ID") or azure("account", "show")["id"]
    if not isinstance(subscription, str) or not re.fullmatch(r"[a-zA-Z0-9-]+", subscription):
        raise ValueError("Invalid consumer subscription")
    return region, subscription


def gallery_args(arch, region, subscription):
    return [
        "--subscription", subscription, "--location", region,
        "--gallery-unique-name", GALLERY,
        "--gallery-image-definition", DEFINITIONS[arch],
        "--output", "json",
    ]


def require_pin(version):
    if not isinstance(version, str) or not RELEASE_VERSION.fullmatch(version):
        raise ValueError("ACL 4.0 requires a PR-pinned 4.0.YYYYMMDDNN gallery version")
    return version


def check_version(arch, version, region, subscription):
    image = azure(
        "sig", "image-version", "show-shared",
        *gallery_args(arch, region, subscription), "--gallery-image-version", version,
    )
    if not isinstance(image, dict) or image.get("name") != version:
        raise ValueError("Pinned ACL 4.0 source is missing or does not match the requested version")


def resolve(version, region, subscription):
    version = require_pin(version)
    for arch in DEFINITIONS:
        check_version(arch, version, region, subscription)
    return version


def variable(name, value):
    value = value.replace("%", "%AZP25").replace("\r", "%0D").replace("\n", "%0A")
    print(f"##vso[task.setvariable variable={name}]{value}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["resolve", "check"])
    args = parser.parse_args()
    try:
        version = require_pin(os.environ.get("ACL40_VERSION"))
        if os.environ.get("HYPERV_GENERATION") != "V2" or os.environ.get("ENABLE_FIPS", "").lower() == "true" or os.environ.get("FEATURE_FLAGS", "None") != "None":
            raise ValueError("ACL 4.0 proposed preview sources support regular Gen2 only; FIPS/CVM come later")
        arch = os.environ["ACL40_ARCHITECTURE"]
        if arch not in DEFINITIONS:
            raise ValueError("ACL40_ARCHITECTURE must be amd64 or arm64")
        if args.command == "check":
            if os.environ.get("SIG_SOURCE_GALLERY_UNIQUE_NAME") != GALLERY or os.environ.get("SIG_SOURCE_IMAGE_NAME") != DEFINITIONS[arch]:
                raise ValueError("Pinned source does not match the proposed ACL 4.0 gallery definition")
            if os.environ.get("SIG_SOURCE_IMAGE_VERSION") != version:
                raise ValueError("Resolved source version does not match the PR-pinned ACL 4.0 version")
        region, subscription = context()
        version = resolve(version, region, subscription)
        if args.command == "check":
            print("Revalidated the PR-pinned ACL 4.0 version on both architectures in the final build region")
            return 0
        variable("SIG_SOURCE_GALLERY_UNIQUE_NAME", GALLERY)
        variable("SIG_SOURCE_IMAGE_NAME", DEFINITIONS[arch])
        variable("SIG_SOURCE_IMAGE_VERSION", version)
        variable("ACL40_SOURCE_ENABLED", "true")
        variable("ACL40_ARCHITECTURE", arch)
        return 0
    except (ValueError, KeyError, TypeError, OSError, subprocess.SubprocessError) as error:
        if isinstance(error, subprocess.CalledProcessError) and error.stderr:
            print(error.stderr, file=sys.stderr)
        message = str(error).replace("%", "%AZP25").replace("\r", " ").replace("\n", " ")
        print(f"##vso[task.logissue type=error]ACL 4.0 source selection failed: {message}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
