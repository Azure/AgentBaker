#!/usr/bin/env python3
"""Make WALinuxAgent download extension artifacts through the HostGAPlugin channel first.

By default WALinuxAgent downloads extension manifests and packages directly from storage
(e.g. umsa*.blob.core.windows.net) and only falls back to the HostGAPlugin channel
(168.63.129.16:32526) after the direct download fails. In network isolated clusters direct
storage access is blocked, so every agent start pays for one failed direct download before
the fallback succeeds - and that happens before the CSE extension can even be downloaded.

WALinuxAgent has no configuration option to change the default channel, so this script flips
the initial value of HostPluginProtocol.is_default_channel in the installed agent sources.

The VHD is shared between network isolated and regular clusters, so this script is a no-op
unless the node was bootstrapped with the PREFER_HOSTGAPLUGIN feature, delivered through
custom data. It runs as ExecStartPre of the agent service and must never fail the agent start:
each file is patched independently and replaced atomically, so a failed or interrupted run
leaves the agent unpatched rather than half-written.

PIS calls --reset before capture. Unlike agent startup, reset must fail on errors so a
clone cannot inherit the bake VM's opt-in or our edits to the retained agent.
"""

import glob
import io
import os
import re
import stat
import sys
import tempfile
import zipfile

ENABLED_FEATURES_FILE = "/opt/azure/containers/enabled_features.sh"
MARKER_FILE = "/opt/azure/containers/prefer_hostgaplugin"
FEATURE_LINE = "PREFER_HOSTGAPLUGIN=true"

MODULE_PATH = "azurelinuxagent/common/protocol/hostplugin.py"
EGG_GLOB = "/var/lib/waagent/WALinuxAgent-*/bin/WALinuxAgent-*.egg"
# Newer agents use "is_default_channel", older ones "_is_default_channel".
ASSIGNMENT = rb"^([ \t]*_?is_default_channel[ \t]*=[ \t]*)"
PATTERN = re.compile(ASSIGNMENT + rb"False([ \t]*)$", re.MULTILINE)
TAG = b"  # AKS: PREFER_HOSTGAPLUGIN"
PATCHED = re.compile(ASSIGNMENT + b"True" + re.escape(TAG) + rb"([ \t]*)$", re.MULTILINE)


def log(msg):
    print("aks-waagent-prefer-hostgaplugin: " + msg, flush=True)


def feature_enabled():
    if os.path.isfile(MARKER_FILE):
        return True
    try:
        with open(ENABLED_FEATURES_FILE, encoding="utf-8") as f:
            return any(line.strip() == FEATURE_LINE for line in f)
    except OSError:
        return False


def patch_source(content, reset=False):
    if reset:
        # Never change an upstream True default.
        return PATCHED.subn(rb"\1False\2", content)
    if TAG in content:
        return content, 0
    return PATTERN.subn(rb"\1True" + TAG + rb"\2", content, count=1)


def installed_module_path():
    """Return the hostplugin.py that importing the agent would load, without running agent code."""
    for entry in sys.path:
        path = os.path.join(entry, MODULE_PATH)
        if os.path.isfile(path):
            return path
    return None


def replace_file(path, data):
    """Atomically replace path with data, keeping its owner and mode."""
    st = os.stat(path)
    fd, tmp = tempfile.mkstemp(dir=os.path.dirname(path), suffix=".tmp")
    try:
        with os.fdopen(fd, "wb") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.chown(tmp, st.st_uid, st.st_gid)
        os.chmod(tmp, stat.S_IMODE(st.st_mode))
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)


def patch_installed_module(path, reset=False):
    with open(path, "rb") as f:
        patched, count = patch_source(f.read(), reset)
    if count == 0:
        return
    # On cleanup failure leave the tag in place so reset can be retried.
    for pyc in glob.glob(os.path.join(os.path.dirname(path), "__pycache__", "hostplugin.*.pyc")):
        os.remove(pyc)
    replace_file(path, patched)
    log(("restored " if reset else "patched ") + path)


def patch_egg(egg, reset=False):
    with zipfile.ZipFile(egg) as src:
        if MODULE_PATH not in src.namelist():
            return
        patched, count = patch_source(src.read(MODULE_PATH), reset)
        if count == 0:
            return
        buf = io.BytesIO()
        with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as dst:
            for item in src.infolist():
                name = item.filename
                # drop stale bytecode for the patched module so the patched source is used
                if "hostplugin" in name and name.endswith((".pyc", ".pyo")):
                    continue
                dst.writestr(item, patched if name == MODULE_PATH else src.read(item))
    replace_file(egg, buf.getvalue())
    log(("restored " if reset else "patched ") + egg)


def reset_preference():
    try:
        os.unlink(MARKER_FILE)
    except FileNotFoundError:
        pass
    try:
        with open(ENABLED_FEATURES_FILE, encoding="utf-8", newline="") as f:
            lines = f.readlines()
    except FileNotFoundError:
        lines = []
    kept = [line for line in lines if line.strip() != FEATURE_LINE]
    if kept != lines:
        replace_file(ENABLED_FEATURES_FILE, "".join(kept).encode("utf-8"))

    # Check every target even if a previous reset already removed the opt-in.
    module = installed_module_path()
    if module is not None:
        patch_installed_module(module, reset=True)
    for egg in glob.glob(EGG_GLOB):
        patch_egg(egg, reset=True)
    log("reset complete")


def try_patch(patch, path):
    # One failure (e.g. read-only /usr on ACL, or a corrupt egg) must not leave the other
    # targets unpatched.
    try:
        patch(path)
    except Exception as e:  # pylint: disable=broad-except
        log("skipped {0}: {1}".format(path, e))


def main():
    if not feature_enabled():
        return 0
    module = installed_module_path()
    if module is not None:
        try_patch(patch_installed_module, module)
    for egg in glob.glob(EGG_GLOB):
        try_patch(patch_egg, egg)
    return 0


if __name__ == "__main__":
    if sys.argv[1:] == ["--reset"]:
        reset_preference()
        sys.exit(0)
    try:
        sys.exit(main())
    except Exception as e:  # pylint: disable=broad-except
        log("unexpected error: {0}".format(e))
        sys.exit(0)
