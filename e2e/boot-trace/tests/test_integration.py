"""Offline tests for boot-trace VHD lifecycle guards."""

import copy
import json
from pathlib import Path
import unittest

import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from prepare_vhd import AZURELINUX_IMAGE_NAME, IMAGE_NAME, instrument_template, validate_environment


class VHDIntegrationTests(unittest.TestCase):
    def setUp(self):
        self.template = {
            "provisioners": [
                {"type": "shell", "inline": "sudo reboot"},
                {"type": "shell", "inline": ["/home/packer/post-install-dependencies.sh"]},
                {"type": "shell", "inline": [
                    "/opt/azure/containers/cleanup-vhd.sh",
                    "waagent -force -deprovision+user",
                ]},
            ],
        }
        self.environment = {
            "BOOT_TRACE_BACKEND": "ftrace", "MODE": "linuxVhdMode", "OS_SKU": "Ubuntu",
            "OS_VERSION": "26.04", "ARCHITECTURE": "X86_64", "HYPERV_GENERATION": "V2",
            "FEATURE_FLAGS": "minimal", "IMG_PUBLISHER": "Canonical",
            "IMG_OFFER": "ubuntu-26_04-lts", "IMG_SKU": "minimal", "IMG_VERSION": "26.04.20260701",
            "SIG_IMAGE_NAME": IMAGE_NAME + "ftrace",
            "GENERATE_PUBLISHING_INFO": "False", "RUN_PREFETCH_OPTIMIZATION": "False",
            "ENABLE_FIPS": "False", "ENABLE_TRUSTED_LAUNCH": "False",
        }
        self.settings = {"img_version": self.environment["IMG_VERSION"],
                         "sig_image_name": self.environment["SIG_IMAGE_NAME"]}

    def test_inserts_install_after_reboot_and_arms_after_last_cleanup(self):
        original = copy.deepcopy(self.template)
        result = instrument_template(self.template, "ftrace", "26.04.20260701", "test-image")
        commands = result["provisioners"]
        post = next(i for i, step in enumerate(commands)
                    if "/home/packer/post-install-dependencies.sh" in step.get("inline", []))
        self.assertIn("install.sh prepare ftrace", commands[post - 1]["inline"][0])
        self.assertEqual(commands[-1]["inline"][0], "/opt/azure/containers/cleanup-vhd.sh")
        self.assertIn("install.sh arm ftrace", commands[-1]["inline"][1])
        self.assertIn("deprovision", commands[-1]["inline"][2])
        self.assertEqual(self.template, original)

    def test_rejects_removed_backend_before_preparing_an_image(self):
        with self.assertRaisesRegex(ValueError, "Expected ftrace"):
            instrument_template(self.template, "lttng", "26.04.20260701", "test-image")
        with self.assertRaisesRegex(ValueError, "BOOT_TRACE_BACKEND must be ftrace"):
            validate_environment(dict(self.environment, BOOT_TRACE_BACKEND="lttng"), self.settings)

    def test_rejects_changed_lifecycle_or_later_reboot(self):
        for broken in (
            {"provisioners": []},
            {"provisioners": self.template["provisioners"] + [{"type": "shell", "inline": "sudo reboot"}]},
        ):
            with self.subTest(template=broken), self.assertRaises(ValueError):
                instrument_template(broken, "ftrace", "26.04.20260701", "test")

    def test_production_definition_publishing_and_base_drift_are_rejected(self):
        self.assertEqual(validate_environment(self.environment, self.settings), ("ftrace", "26.04.20260701"))
        changes = {
            "SIG_IMAGE_NAME": "2604minimalgen2containerd", "GENERATE_PUBLISHING_INFO": "True",
            "RUN_PREFETCH_OPTIMIZATION": "True", "IMG_VERSION": "latest",
            "OS_VERSION": "22.04", "ARCHITECTURE": "ARM64", "FEATURE_FLAGS": "minimal,cvm",
            "BOOT_TRACE_BACKEND": "both",
        }
        for key, value in changes.items():
            with self.subTest(key=key), self.assertRaises(ValueError):
                validate_environment(dict(self.environment, **{key: value}), self.settings)
        with self.assertRaises(ValueError):
            validate_environment(self.environment, dict(self.settings, img_version="26.04.20260702"))

    def test_actual_standard_template_has_supported_final_lifecycle(self):
        root = Path(__file__).resolve().parents[3]
        template = json.loads((root / "vhdbuilder/packer/vhd-image-builder-base.json").read_text())
        result = instrument_template(template, "ftrace", "26.04.20260701", "test")
        self.assertIn("install.sh arm ftrace", result["provisioners"][-1]["inline"][-2])

    def test_azurelinux_uses_an_isolated_ftrace_image_and_the_mariner_lifecycle(self):
        environment = dict(self.environment, OS_SKU="AzureLinux", OS_VERSION="V3",
                           FEATURE_FLAGS="None", IMG_PUBLISHER="MicrosoftCBLMariner",
                           IMG_OFFER="azure-linux-3", IMG_SKU="azure-linux-3-gen2",
                           IMG_VERSION="3.20261105.01", ENABLE_CGROUPV2="True",
                           SIG_IMAGE_NAME=AZURELINUX_IMAGE_NAME + "ftrace")
        settings = {"img_version": environment["IMG_VERSION"],
                    "sig_image_name": environment["SIG_IMAGE_NAME"]}
        self.assertEqual(validate_environment(environment, settings), ("ftrace", "3.20261105.01"))
        for key, value in (("SIG_IMAGE_NAME", "AzureLinuxV3gen2"),
                           ("BOOT_TRACE_BACKEND", "lttng"), ("IMG_VERSION", "latest"),
                           ("IMG_SKU", "azure-linux-3-gen2-fips"), ("ENABLE_CGROUPV2", "False")):
            with self.subTest(key=key), self.assertRaises(ValueError):
                validate_environment(dict(environment, **{key: value}), settings)
        root = Path(__file__).resolve().parents[3]
        template = json.loads((root / "vhdbuilder/packer/vhd-image-builder-mariner.json").read_text())
        result = instrument_template(template, "ftrace", environment["IMG_VERSION"], "azurelinux-test")
        self.assertIn("install.sh arm ftrace", result["provisioners"][-1]["inline"][-2])


if __name__ == "__main__":
    unittest.main()
