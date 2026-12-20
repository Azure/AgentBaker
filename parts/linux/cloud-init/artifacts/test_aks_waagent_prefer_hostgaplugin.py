import importlib.util
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock
import zipfile


class HostGAPluginTest(unittest.TestCase):
    def setUp(self):
        spec = importlib.util.spec_from_file_location(
            "hook", Path(__file__).with_name("aks-waagent-prefer-hostgaplugin.py"))
        self.hook = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.hook)
        work = tempfile.TemporaryDirectory(dir=".")
        self.addCleanup(work.cleanup)
        root = Path(work.name)
        self.marker = root / "prefer_hostgaplugin"
        self.features = root / "enabled_features.sh"
        self.module = root / "hostplugin.py"
        self.egg = root / "agent.egg"
        self.hook.MARKER_FILE = str(self.marker)
        self.hook.ENABLED_FEATURES_FILE = str(self.features)
        self.hook.EGG_GLOB = str(root / "*.egg")
        self.hook.installed_module_path = lambda: str(self.module)
        self.original = b"    is_default_channel=False \n"
        self.module.write_bytes(self.original)
        if not hasattr(os, "chown"):
            chown = mock.patch.object(os, "chown", create=True)
            chown.start()
            self.addCleanup(chown.stop)

    def test_clone_uses_only_its_own_opt_in(self):
        self.marker.touch()
        self.features.write_bytes(b"OTHER=true\r\n PREFER_HOSTGAPLUGIN=true \n"
                                  b"PREFER_HOSTGAPLUGIN=true\nLAST=1")
        older = b"    _is_default_channel = False\n"
        with zipfile.ZipFile(self.egg, "w") as archive:
            archive.writestr(self.hook.MODULE_PATH, older)
        self.hook.main()
        self.assertIn(b"True", self.module.read_bytes())
        with zipfile.ZipFile(self.egg) as archive:
            self.assertIn(b"True", archive.read(self.hook.MODULE_PATH))
        cache = self.module.parent / "__pycache__" / "hostplugin.test.pyc"
        cache.parent.mkdir()
        cache.touch()
        self.hook.reset_preference()
        self.hook.reset_preference()
        self.hook.main()
        self.assertFalse(cache.exists())
        self.assertFalse(self.marker.exists())
        self.assertEqual(self.features.read_bytes(), b"OTHER=true\r\nLAST=1")
        self.assertEqual(self.module.read_bytes(), self.original)
        with zipfile.ZipFile(self.egg) as archive:
            self.assertEqual(archive.read(self.hook.MODULE_PATH), older)
        self.marker.touch()
        self.hook.main()
        self.assertIn(b"True", self.module.read_bytes())

    def test_upstream_true_is_not_ours(self):
        upstream = b"    is_default_channel = True\n"
        self.module.write_bytes(upstream)
        self.marker.touch()
        self.hook.main()
        self.hook.reset_preference()
        self.assertEqual(self.module.read_bytes(), upstream)

    def test_failed_reset_is_retryable_without_opt_in(self):
        self.features.write_bytes(b"PREFER_HOSTGAPLUGIN=true\n")
        self.hook.main()
        self.egg.write_bytes(b"broken")
        self.assertEqual(self.hook.main(), 0)
        with self.assertRaises(zipfile.BadZipFile):
            self.hook.reset_preference()
        self.assertFalse(self.hook.feature_enabled())
        self.egg.unlink()
        self.hook.reset_preference()
        self.assertEqual(self.module.read_bytes(), self.original)
