"""Offline startup checks using synthetic state, without an Impo connection."""
import json
import os
import sqlite3
from pathlib import Path
import tempfile
import time
import unittest

from impo_devices.authorize import save_private
from impo_devices.config import identity
from impo_devices.container_entrypoint import APPROVED, StartupError, prepare
from impo_devices.core import Journal
from impo_devices.migration import MigrationError, NETWORK_SCHEMA


class ContainerStartupTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name).resolve()
        self.state = self.root / "state"
        self.device = {"id": "arcs-mini", "owner_ref": "synthetic-owner", "enabled": True,
                       "physical_device_id": "synthetic-chip", "product_id": "synthetic-product",
                       "route": "lifelike_network", "commands": ["device.health"], "allowed_targets": [],
                       "service": {"user_id": "synthetic-user", "tenant_id": "synthetic-tenant",
                                   "product_id": "synthetic-cloud-product", "device_id": "synthetic-cloud-device",
                                   "robot_device_id": "synthetic-chip"}}
        stable = identity(self.state, self.device)
        self.directory = self.state / "arcs-mini"
        self.pairing = self.directory / "pairing.json"
        save_private(self.pairing, {"access_token": "SYNTHETIC_ACCESS", "refresh_token": "SYNTHETIC_REFRESH",
                                   "token_type": "device", "api_url_v2": "https://impo.example.invalid/api/v2",
                                   "noise_host": "noise.example.invalid", "access_token_saved_at": time.time(),
                                   "node_id": stable["node_id"], "display_name": "Synthetic LS26"})
        self.journal = Journal(self.state / "operations.sqlite3")
        self.journal.begin("arcs-mini", "unknown-original", "arcs-mini", "synthetic-chip",
                           "speaker.set_volume", {"volume": 70}, time.time() + 10)
        self.journal.finish("arcs-mini", "unknown-original", "unknown", {"not_retried": True})
        self.config = self.root / "device.json"
        save_private(self.config, {"version": 1, "state_dir": str(self.state), "devices": [self.device]})
        self.marker = self.root / "activation-approved"
        self.marker.write_text(APPROVED + "\n")

    def prepare(self, **kwargs):
        prepare(self.config, self.state, self.marker, **kwargs)

    def test_group_modes_restored_without_changing_unknown_history_or_tokens(self):
        token_bytes = self.pairing.read_bytes()
        os.chmod(self.directory, 0o2770)
        os.chmod(self.pairing, 0o660)
        self.prepare()
        self.assertEqual(self.directory.stat().st_mode & 0o7777, 0o700)
        self.assertEqual(self.pairing.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.pairing.read_bytes(), token_bytes)
        self.assertEqual(self.journal.get("arcs-mini", "unknown-original")["status"], "unknown")

    def test_missing_operator_activation_refused(self):
        self.marker.write_text("not approved")
        with self.assertRaises(StartupError):
            self.prepare()

    def test_wrong_owner_and_links_refused_before_permission_changes(self):
        os.chmod(self.pairing, 0o660)
        with self.assertRaises(StartupError):
            self.prepare(uid=os.geteuid() + 1)
        self.assertEqual(self.pairing.stat().st_mode & 0o777, 0o660)
        link = self.directory / "linked.json"
        link.symlink_to(self.pairing)
        with self.assertRaises(StartupError):
            self.prepare()
        link.unlink()
        os.link(self.pairing, link)
        with self.assertRaises(StartupError):
            self.prepare()
        self.assertEqual(self.pairing.stat().st_mode & 0o777, 0o660)

    def test_missing_journal_is_not_created_and_identity_is_not_replaced(self):
        journal = self.state / "operations.sqlite3"
        journal.unlink()
        stable = (self.directory / "identity.json").read_bytes()
        with self.assertRaises(sqlite3.OperationalError):
            self.prepare()
        self.assertFalse(journal.exists())
        self.assertEqual((self.directory / "identity.json").read_bytes(), stable)

    def test_different_device_mapping_or_extra_device_refused(self):
        value = json.loads(self.config.read_text())
        value["devices"][0]["physical_device_id"] = "other-chip"
        save_private(self.config, value)
        with self.assertRaises(ValueError):
            self.prepare()
        (self.state / "other-device").mkdir()
        with self.assertRaises(StartupError):
            self.prepare()

    def test_incomplete_core_schema_refused(self):
        with sqlite3.connect(self.state / "operations.sqlite3") as db:
            db.execute("DROP TABLE operations")
            db.execute("CREATE TABLE operations(source TEXT,target TEXT,physical_device_id TEXT)")
        with self.assertRaises(StartupError):
            self.prepare()

    def test_existing_network_history_is_validated_and_never_recreated(self):
        side = self.directory / "network-operations.sqlite3"
        side.write_bytes(b"not a sqlite database")
        original = side.read_bytes()
        with self.assertRaises(MigrationError):
            self.prepare()
        self.assertEqual(side.read_bytes(), original)
        side.unlink()
        with sqlite3.connect(side) as db:
            db.execute(NETWORK_SCHEMA)
        self.prepare()  # A genuine empty reviewed schema is valid.
        with sqlite3.connect(side) as db:
            db.execute("ALTER TABLE network_operations ADD COLUMN unreviewed TEXT")
        with self.assertRaises(MigrationError):
            self.prepare()

    def test_speech_history_uses_same_validator_and_never_replays_or_changes_pairing(self):
        from impo_devices.lifelike_network import LifeLikeNetworkProvider
        from tests.test_lifelike_speech import voice_context, voice_record
        stable = json.loads((self.directory / "identity.json").read_text())
        cfg = dict(self.device["service"], owner_ref=self.device["owner_ref"], source_node_id=stable["node_id"],
                   base_url="https://synthetic.invalid", provider_state_path=str(self.directory / "network-operations.sqlite3"))
        provider = LifeLikeNetworkProvider(cfg, self.device["physical_device_id"])
        row = provider._prepare("old-speech", "say", "speaker.say", {"text": "连接成功"}, voice_context(provider.scope),
                                time.time() - 10, "speaker.say", {"text": "连接成功"})
        result = voice_record(json.loads(row["body_json"]), provider.scope, status="unknown")
        provider._store(row, result)
        pairing = self.pairing.read_bytes()
        self.prepare()
        self.assertEqual(self.pairing.read_bytes(), pairing)
        with sqlite3.connect(provider.path) as db:
            saved = db.execute("SELECT status,body_json,result_json FROM network_operations").fetchone()
        self.assertEqual(saved[0], "unknown")
        self.assertEqual(saved[1], row["body_json"])
        self.assertEqual(json.loads(saved[2])["speech"]["delivery_id"], result["speech"]["delivery_id"])
        result["speech"]["delivery_id"] = "uncorrelated"
        with sqlite3.connect(provider.path) as db:
            db.execute("UPDATE network_operations SET result_json=?", (json.dumps(result),))
        with self.assertRaises(MigrationError): self.prepare()

    def test_cold_zero_history_startup_accepts_explicit_proof_and_rejects_proof_loss(self):
        from impo_devices.lifelike_network import LifeLikeNetworkProvider
        from tests.test_lifelike_speech import cold_voice_context, voice_record
        stable = json.loads((self.directory / "identity.json").read_text())
        cfg = dict(self.device["service"], owner_ref=self.device["owner_ref"], source_node_id=stable["node_id"],
                   base_url="https://synthetic.invalid", provider_state_path=str(self.directory / "network-operations.sqlite3"))
        provider = LifeLikeNetworkProvider(cfg, self.device["physical_device_id"])
        row = provider._prepare("cold-zero", "say", "speaker.say", {"text": "连接成功"}, cold_voice_context(provider.scope),
                                time.time() - 10, "speaker.say", {"text": "连接成功"})
        provider._store(row, voice_record(json.loads(row["body_json"]), provider.scope, status="unknown"))
        original_pairing = self.pairing.read_bytes()
        self.prepare()
        self.assertEqual(self.pairing.read_bytes(), original_pairing)
        with sqlite3.connect(provider.path) as db:
            body, parameters = db.execute("SELECT body_json,parameters_json FROM network_operations").fetchone()
            self.assertEqual(body, row["body_json"])
            self.assertEqual(parameters, row["parameters_json"])
            params = json.loads(parameters); params["context_proof"]["cold_idle_supported"] = False
            db.execute("UPDATE network_operations SET parameters_json=?", (json.dumps(params),))
        with self.assertRaises(MigrationError): self.prepare()
        self.assertEqual(self.pairing.read_bytes(), original_pairing)


if __name__ == "__main__":
    unittest.main()
