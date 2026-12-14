"""Source packaging checks; no host state, network, or device calls."""
import hashlib
import io
import json
from pathlib import Path
import shutil
import tarfile
import tempfile
import unittest

from impo_devices.core import DeviceError
from impo_devices import release


class ReleaseTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name) / "source"
        self.root.mkdir()
        vendor = Path(__file__).resolve().parents[1] / release.SDK_ROOT
        shutil.copytree(vendor, self.root / release.SDK_ROOT,
                        ignore=shutil.ignore_patterns("__pycache__", "*.pyc"))
        for name in (*release.EXTRA_FILES, "impo_devices/__main__.py",
                     "impo_devices/lifelike_network.py", "impo_devices/migration.py"):
            p = self.root / name
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text("{}\n" if name.endswith(".json") else "# fixture\n")
        for name in (".impo-devices/arcs-mini/pairing.json", ".bridge/pairing.json",
                     "impo-devices.local.json", ".venv-impo/bin/python", "reachy_gadget.py",
                     "deploy/device.env"):
            p = self.root / name
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text("PRIVATE_SENTINEL")
        self.archive = Path(self.temporary.name) / "release.tar"

    def test_source_only_and_fixed_sdk_without_host_secrets(self):
        result = release.build(self.root, self.archive)
        self.assertFalse(result["contains_credentials"])
        self.assertFalse(result["contains_state"])
        self.assertFalse(result["deployed"])
        self.assertEqual(result["sdk_commit"], release.SDK_COMMIT)
        self.assertNotIn(b"PRIVATE_SENTINEL", self.archive.read_bytes())
        self.assertEqual(self.archive.stat().st_mode & 0o777, 0o600)

    def test_deterministic_and_never_overwrites_existing_destination(self):
        one = release.build(self.root, self.archive)
        two = release.build(self.root, self.archive.with_name("second.tar"))
        self.assertEqual(one["archive_sha256"], two["archive_sha256"])
        with self.assertRaises(FileExistsError):
            release.build(self.root, self.archive)

    def test_changed_vendor_or_manifest_refused(self):
        p = self.root / release.SDK_ROOT / "linux/src/impogadget/link_client.py"
        p.write_text(p.read_text() + "\n# modified\n")
        with self.assertRaises(DeviceError):
            release.build(self.root, self.archive)
        self.assertFalse(self.archive.exists())

    def test_symlink_source_refused(self):
        p = self.root / "impo_devices/private.py"
        p.symlink_to(self.root / "impo-devices.local.json")
        with self.assertRaises(DeviceError):
            release.build(self.root, self.archive)

    def _rewrite(self, transform):
        release.build(self.root, self.archive)
        with tarfile.open(self.archive) as source:
            entries = [(m.name, source.extractfile(m).read()) for m in source]
        modified = self.archive.with_name("modified.tar")
        with tarfile.open(modified, "w") as target:
            for name, data in transform(entries):
                member = tarfile.TarInfo(name)
                member.size = len(data)
                target.addfile(member, io.BytesIO(data))
        return modified

    def test_path_traversal_and_unexpected_file_refused(self):
        modified = self._rewrite(lambda entries: entries + [("../stolen.env", b"private")])
        with self.assertRaises(DeviceError):
            release.verify(modified)

    def test_missing_sdk_runtime_refused_even_if_inventory_rewritten(self):
        missing = release.SDK_ROOT + "/linux/src/impogadget/link_client.py"
        def transform(entries):
            result = []
            for name, data in entries:
                if name == missing:
                    continue
                if name == release.METADATA:
                    metadata = json.loads(data)
                    del metadata["files"][missing]
                    data = json.dumps(metadata).encode()
                result.append((name, data))
            return result
        with self.assertRaises(DeviceError):
            release.verify(self._rewrite(transform))

    def test_payload_tampering_refused(self):
        modified = self._rewrite(lambda entries: [
            (name, data + b"tamper" if name == "impo_devices/__main__.py" else data)
            for name, data in entries])
        with self.assertRaises(DeviceError):
            release.verify(modified)


if __name__ == "__main__":
    unittest.main()
