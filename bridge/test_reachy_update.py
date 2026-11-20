import fcntl
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
from update_reachy_gadget_remote import FILES, apply_update


class UpdateTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.stage = self.root / ".update-test"
        self.stage.mkdir()
        manifest = {}
        for name in FILES:
            (self.root / name).parent.mkdir(parents=True, exist_ok=True)
            (self.stage / name).parent.mkdir(parents=True, exist_ok=True)
            (self.root / name).write_text("version = 'old'\n")
            (self.stage / name).write_text("version = 'new'\n")
            manifest[name] = hashlib.sha256((self.stage / name).read_bytes()).hexdigest()
        (self.stage / "manifest.json").write_text(json.dumps(manifest))
        (self.root / ".gadget-state").mkdir()
        self.pairing = self.root / ".gadget-state/pairing.json"
        self.pairing.write_text("private-fixture")

    def test_active_operation_prevents_service_restart_or_source_changes(self):
        state = self.root / ".bridge"
        state.mkdir()
        with (state / "movement.lock").open("a") as held:
            fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with patch.object(subprocess, "run") as service:
                with self.assertRaisesRegex(RuntimeError, "active"):
                    apply_update(self.root, self.stage)
                service.assert_not_called()
        self.assertIn("old", (self.root / "reachy_gadget.py").read_text())

    def test_update_preserves_pairing_and_touches_only_own_service(self):
        with patch.object(subprocess, "run") as service:
            apply_update(self.root, self.stage)
            self.assertTrue(all(call.args[0][-1] == "impo-reachy-gadget.service" for call in service.call_args_list))
        self.assertEqual(self.pairing.read_text(), "private-fixture")
        self.assertIn("new", (self.root / "reachy_gadget.py").read_text())

    def test_failed_start_restores_previous_source_without_unpairing(self):
        with patch.object(subprocess, "run", side_effect=[None, RuntimeError("start failed"), None, None]):
            with self.assertRaisesRegex(RuntimeError, "start failed"):
                apply_update(self.root, self.stage)
        self.assertIn("old", (self.root / "reachy_gadget.py").read_text())
        self.assertEqual(self.pairing.read_text(), "private-fixture")


if __name__ == "__main__":
    unittest.main()
