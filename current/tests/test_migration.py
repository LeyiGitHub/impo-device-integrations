"""SIMULATED offline migration: temporary files only; no real state/service/device."""
from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import time
import unittest
from unittest.mock import patch

from impo_devices.authorize import save_private
from impo_devices.config import identity
from impo_devices.core import Journal
from impo_devices.migration import MigrationError, export_device, main, verify_bundle
from impo_devices.runtime import process_lock
from impo_devices.turns import TurnReducer


class MigrationTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.state = self.root / 'live-state'
        self.device = {'id': 'arcs-mini', 'owner_ref': 'test-owner', 'enabled': True,
                       'physical_device_id': 'test-chip', 'product_id': 'a6a6c96d-f18d-4ab8-9fd5-6e43ea6cfc43',
                       'route': 'ls26_usb', 'commands': ['device.health', 'speaker.set_volume'],
                       'aliases': ['测试盒子'], 'allowed_targets': [], 'service': {'usb_serial': 'mock-only'}}
        self.config = self.root / 'devices.json'
        save_private(self.config, {'version': 1, 'state_dir': str(self.state), 'devices': [self.device]})
        self.stable = identity(self.state, self.device)
        self.directory = self.state / self.device['id']
        (self.directory / 'run.lock').touch(mode=0o600)
        self.pairing = {'access_token': 'SYNTHETIC_DEVICE_ACCESS_SECRET',
                        'refresh_token': 'SYNTHETIC_DEVICE_REFRESH_SECRET', 'token_type': 'device',
                        'api_url_v2': 'https://impo.example.invalid/api/v2', 'noise_host': 'noise.example.invalid',
                        'access_token_saved_at': time.time(), 'node_id': self.stable['node_id'], 'display_name': 'Test LS26'}
        save_private(self.directory / 'pairing.json', self.pairing)
        self.journal = Journal(self.state / 'operations.sqlite3')
        self.journal.begin('arcs-mini', 'completed1', 'arcs-mini', 'test-chip', 'device.health', {}, time.time() + 10)
        self.journal.finish('arcs-mini', 'completed1', 'completed', {'execution_completed': True, 'scope': 'read_only'})
        self.journal.begin('arcs-mini', 'unknown1', 'arcs-mini', 'test-chip', 'speaker.set_volume', {'volume': 75}, time.time()+10)
        self.journal.finish('arcs-mini', 'unknown1', 'unknown', {'not_retried': True})
        self.journal.begin('arcs-mini', 'expired1', 'arcs-mini', 'test-chip', 'speaker.set_volume', {'volume': 75}, time.time()-1)
        self.journal.begin('arcs-mini', 'interrupted1', 'arcs-mini', 'test-chip', 'speaker.set_volume', {'volume': 75}, time.time()+10)
        # Unrelated shared DB history must leave no recoverable pages in bundle.
        self.journal.begin('other-device', 'other1', 'other-device', 'other-chip', 'device.health', {}, time.time()+10)
        self.journal.finish('other-device', 'other1', 'unknown', {'secret': 'OTHER_DEVICE_PRIVATE_MARKER'})
        save_private(self.state / 'ls26-developer-key.json', {'key': 'ACCOUNT_DEVELOPER_KEY_MUST_NEVER_MOVE'})
        save_private(self.state / 'ha-api-token.json', {'token': 'UNRELATED_HA_TOKEN_MUST_NEVER_MOVE'})
        save_private(self.directory / 'account-pairing-request.json', {'key_fingerprint': 'ACCOUNT_SETUP_MUST_NOT_MOVE'})
        save_private(self.directory / 'chat-probe-plan.json', {'diagnostic': 'PLAN_NOT_RUNTIME_STATE'})
        (self.directory / 'runtime.log').write_text('LOG_PRIVATE_MARKER')
        self.turn_path = self.directory / 'chat-probe-turns.json'
        self.reducer = TurnReducer(account_ref='test-owner', node_id=self.stable['node_id'], session_id='test-chat', state_path=self.turn_path)
        self.reducer.begin('old-turn')
        self.reducer.accept_ack('old-turn', {'message_id': 'parent-old'})
        event = {'type': 'event', 'event': 'message.assistant', 'payload': {
            'message_id': 'emitted-old', 'reply_to_message_id': 'parent-old', 'text': 'already emitted'}}
        self.reducer.feed_event(event, **self.reducer.scope)
        self.reducer.cancel('old-turn')
        self.reducer.begin('active-turn')
        self.reducer.accept_ack('active-turn', {'message_id': 'parent-active'})
        # Provisional text is suppressed in the export, never replayed on target.
        self.reducer.state['pending']['provisional'] = {'parent': 'parent-active', 'final': False, 'text': 'PENDING_TEXT_MUST_NOT_MOVE'}
        self.reducer._save()
        self.bundle = self.root / 'new-bundle'

    def export(self, **kwargs):
        return export_device(self.config, 'arcs-mini', self.bundle, source_stopped=True, **kwargs)

    def test_export_requires_explicit_stop_assertion_and_released_same_runtime_lock(self):
        with self.assertRaises(MigrationError):
            export_device(self.config, 'arcs-mini', self.bundle)
        with process_lock(self.directory), self.assertRaises(MigrationError):
            self.export()
        self.assertFalse(self.bundle.exists())
        self.export()
        self.assertFalse((self.bundle / 'state/arcs-mini/run.lock').exists())

    def test_scoped_bundle_preserves_identity_tokens_and_all_operation_outcomes(self):
        result = self.export()
        self.assertEqual(result['status'], 'verified_offline_bundle')
        self.assertFalse(result['runtime_started'])
        self.assertEqual(result['cross_host_fencing'], 'not_provided')
        target = self.bundle / 'state/arcs-mini'
        self.assertEqual(json.loads((target / 'identity.json').read_text()), self.stable)
        self.assertEqual(json.loads((target / 'pairing.json').read_text()), self.pairing)
        journal = Journal(self.bundle / 'state/operations.sqlite3')
        for request_id, expected in [('completed1', 'completed'), ('unknown1', 'unknown'), ('expired1', 'expired')]:
            self.assertEqual(journal.get('arcs-mini', request_id)['status'], expected)
        self.assertIsNone(journal.get('other-device', 'other1'))
        fresh, duplicate = journal.begin('arcs-mini', 'interrupted1', 'arcs-mini', 'test-chip',
                                         'speaker.set_volume', {'volume': 75}, time.time()+30)
        self.assertFalse(fresh)
        self.assertEqual(duplicate['status'], 'unknown')
        for marker in (b'ACCOUNT_DEVELOPER_KEY_MUST_NEVER_MOVE', b'UNRELATED_HA_TOKEN_MUST_NEVER_MOVE',
                       b'OTHER_DEVICE_PRIVATE_MARKER', b'ACCOUNT_SETUP_MUST_NOT_MOVE',
                       b'PLAN_NOT_RUNTIME_STATE', b'LOG_PRIVATE_MARKER', b'PENDING_TEXT_MUST_NOT_MOVE'):
            raw = b''.join(p.read_bytes() for p in self.bundle.rglob('*') if p.is_file())
            self.assertNotIn(marker, raw)

    def test_wal_commit_is_included_using_sqlite_backup_while_connection_is_open(self):
        writer = sqlite3.connect(self.state / 'operations.sqlite3')
        self.addCleanup(writer.close)
        writer.execute('PRAGMA journal_mode=WAL')
        writer.execute('PRAGMA wal_autocheckpoint=0')
        row = writer.execute("SELECT * FROM operations WHERE request_id='completed1'").fetchone()
        row = tuple('wal-only-row' if index == 1 else value for index, value in enumerate(row))
        writer.execute('INSERT INTO operations VALUES (?,?,?,?,?,?,?,?,?,?,?,?)', row)
        writer.commit()
        self.assertTrue((self.state / 'operations.sqlite3-wal').exists())
        self.export()
        target = Journal(self.bundle / 'state/operations.sqlite3')
        self.assertEqual(target.get('arcs-mini', 'wal-only-row')['status'], 'completed')
        self.assertFalse(any(p.name.endswith(('-wal', '-shm')) for p in self.bundle.rglob('*')))

    def test_turn_quarantine_is_only_in_copy_and_old_emissions_remain_deduplicated(self):
        original = self.turn_path.read_bytes()
        self.export()
        self.assertEqual(self.turn_path.read_bytes(), original)
        path = self.bundle / 'state/arcs-mini/chat-probe-turns.json'
        reducer = TurnReducer(**self.reducer.scope, state_path=path)
        self.assertEqual(reducer.status, 'cancelled')
        self.assertEqual(reducer.state['requests']['old-turn'], 'cancelled')
        self.assertEqual(reducer.state['emitted']['emitted-old'], 'old-turn')
        self.assertEqual(reducer.state['parents']['parent-old'], 'old-turn')
        self.assertEqual(reducer.state['pending'], {})
        reducer.begin('new-turn')
        reducer.accept_ack('new-turn', {'message_id': 'parent-new'})
        for parent in ('parent-old', 'parent-active'):
            event = {'type': 'event', 'event': 'message.assistant', 'payload': {
                'message_id': 'late-' + parent, 'reply_to_message_id': parent, 'text': 'must not replay'}}
            self.assertEqual(reducer.feed_event(event, **reducer.scope), [])

    def test_target_never_overwrites_and_live_source_directory_is_rejected(self):
        self.bundle.mkdir(mode=0o700)
        sentinel = self.bundle / 'keep'
        sentinel.write_text('existing destination')
        with self.assertRaises(MigrationError):
            self.export()
        self.assertEqual(sentinel.read_text(), 'existing destination')
        with self.assertRaises(MigrationError):
            export_device(self.config, 'arcs-mini', self.state / 'bundle', source_stopped=True)

    def test_unknown_or_cross_device_durable_state_fails_closed(self):
        save_private(self.directory / 'unreviewed-ledger.json', {'unexpected': True})
        with self.assertRaises(MigrationError):
            self.export()
        (self.directory / 'unreviewed-ledger.json').unlink()
        self.journal.begin('other-device', 'cross', 'arcs-mini', 'test-chip', 'device.health', {}, time.time()+10)
        with self.assertRaises(MigrationError):
            self.export()
        self.assertFalse((self.bundle / 'manifest.json').exists())

    def test_pairing_scope_extra_secret_and_wrong_turn_node_are_rejected(self):
        save_private(self.directory / 'pairing.json', dict(self.pairing, developer_key='NEVER_MOVE'))
        with self.assertRaises(MigrationError):
            self.export()
        save_private(self.directory / 'pairing.json', self.pairing)
        data = json.loads(self.turn_path.read_text())
        data['scope']['node_id'] = 'other-node'
        save_private(self.turn_path, data)
        with self.assertRaises(MigrationError):
            self.export()

    def test_manifest_checks_digests_unexpected_files_symlinks_and_private_modes(self):
        self.export()
        target = self.bundle / 'state/arcs-mini/pairing.json'
        with target.open('a') as output:
            output.write(' ')
        with self.assertRaises(MigrationError):
            verify_bundle(self.bundle)
        save_private(target, self.pairing)
        # Restore canonical bytes via a fresh export, avoiding a manual hash update.
        self.bundle = self.root / 'second-bundle'
        self.export()
        extra = self.bundle / 'extra-secret'
        extra.write_text('no')
        extra.chmod(0o600)
        with self.assertRaises(MigrationError):
            verify_bundle(self.bundle)
        extra.unlink()
        target = self.bundle / 'state/arcs-mini/pairing.json'
        target.chmod(0o644)
        with self.assertRaises(MigrationError):
            verify_bundle(self.bundle)
        target.chmod(0o600)
        symlink = self.bundle / 'link'
        symlink.symlink_to(target)
        with self.assertRaises(MigrationError):
            verify_bundle(self.bundle)

    def network_provider(self):
        from impo_devices.lifelike_network import LifeLikeNetworkProvider
        cfg = {'base_url': 'https://gateway.example.invalid', 'owner_ref': self.stable['owner_ref'],
               'source_node_id': self.stable['node_id'], 'user_id': 'cloud-user', 'tenant_id': 'cloud-tenant',
               'product_id': 'cloud-product', 'device_id': 'canonical-cloud-device', 'robot_device_id': 'cloud-robot',
               'writes_enabled': True, 'provider_state_path': str(self.directory / 'network-operations.sqlite3')}
        self.device.update(route='lifelike_network', service=cfg)
        save_private(self.config, {'version': 1, 'state_dir': str(self.state), 'devices': [self.device]})
        return LifeLikeNetworkProvider(cfg, self.stable['physical_device_id'])

    def prepare_network(self, provider, invoke_id='network1', phase='set_volume'):
        context = {'session_id': 'current-session', 'connection_epoch': 5, 'catalog_version': 'catalog1'}
        return provider._prepare(invoke_id, phase, 'speaker.set_volume', {'volume': 74}, context,
                                 time.time() - 1, 'ls.set_volume',
                                 {'intent': 'set', 'value': '74', 'unit': '百分比'})

    def test_network_ledger_preserves_original_body_digest_action_and_expired_prepared_ambiguity(self):
        provider = self.network_provider()
        original = self.prepare_network(provider)
        writer = sqlite3.connect(provider.path)
        self.addCleanup(writer.close)
        writer.execute('PRAGMA journal_mode=WAL')
        writer.execute('PRAGMA wal_autocheckpoint=0')
        # A committed row in WAL must be included without raw-copying WAL.
        writer.execute("UPDATE network_operations SET status='unknown' WHERE invoke_id='network1'")
        writer.commit()
        self.export()
        db = sqlite3.connect(self.bundle / 'state/arcs-mini/network-operations.sqlite3')
        self.addCleanup(db.close)
        db.row_factory = sqlite3.Row
        row = dict(db.execute('SELECT * FROM network_operations').fetchone())
        for field in ('action_id', 'request_id', 'invoke_id', 'phase', 'body_json', 'body_sha256',
                      'owner_ref', 'physical_device_id', 'source_node_id', 'parameters_json'):
            self.assertEqual(row[field], original[field])
        self.assertEqual(row['status'], 'unknown')
        # The original physical/chip id is preserved separately from canonical cloud device id.
        self.assertEqual(row['physical_device_id'], 'test-chip')
        self.assertEqual(row['device_id'], 'canonical-cloud-device')
        self.assertFalse(any(p.name.endswith(('-wal', '-shm')) for p in self.bundle.rglob('*')))

    def test_network_ledger_wrong_scope_or_body_digest_fails_closed(self):
        provider = self.network_provider()
        self.prepare_network(provider)
        db = sqlite3.connect(provider.path)
        self.addCleanup(db.close)
        db.execute("UPDATE network_operations SET source_node_id='other-node'")
        db.commit()
        with self.assertRaises(MigrationError):
            self.export()
        # Retry preparation requires a wholly new destination; no overwrite.
        self.bundle = self.root / 'second-network-bundle'
        db.execute('UPDATE network_operations SET source_node_id=?,body_sha256=?', (self.stable['node_id'], 'bad-digest'))
        db.commit()
        with self.assertRaises(MigrationError):
            self.export()

    def test_speech_phase_preserves_original_text_hash_delivery_and_unknown_without_replay(self):
        from tests.test_lifelike_speech import voice_context, voice_record
        provider = self.network_provider()
        context = voice_context(provider.scope)
        row = provider._prepare('original-say', 'say', 'speaker.say', {'text': '连接成功'}, context,
                                time.time() - 10, 'speaker.say', {'text': '连接成功'})
        record = voice_record(json.loads(row['body_json']), provider.scope, status='unknown')
        provider._store(row, record)
        self.export()
        with sqlite3.connect(self.bundle / 'state/arcs-mini/network-operations.sqlite3') as db:
            db.row_factory = sqlite3.Row
            exported = dict(db.execute("SELECT * FROM network_operations WHERE invoke_id='original-say'").fetchone())
        for field in ('action_id', 'request_id', 'body_json', 'body_sha256', 'parameters_json'):
            self.assertEqual(exported[field], row[field])
        self.assertEqual(exported['status'], 'unknown')
        self.assertEqual(json.loads(exported['result_json'])['speech']['delivery_id'], record['speech']['delivery_id'])
        self.assertEqual(json.loads(exported['parameters_json'])['text_sha256'], record['text_sha256'])
        verify_bundle(self.bundle)

    def test_speech_text_hash_or_forged_physical_completion_is_rejected_by_migration(self):
        from tests.test_lifelike_speech import voice_context, voice_record
        provider = self.network_provider()
        row = provider._prepare('bad-say', 'say', 'speaker.say', {'text': '连接成功'}, voice_context(provider.scope),
                                time.time() + 5, 'speaker.say', {'text': '连接成功'})
        params = json.loads(row['parameters_json']); params['text_sha256'] = '0' * 64
        with sqlite3.connect(provider.path) as db:
            db.execute('UPDATE network_operations SET parameters_json=?', (json.dumps(params),))
        with self.assertRaises(MigrationError): self.export()
        self.bundle = self.root / 'second-speech-bundle'
        record = voice_record(json.loads(row['body_json']), provider.scope, status='completed')
        record['speech']['device_completed'] = None
        with sqlite3.connect(provider.path) as db:
            db.execute('UPDATE network_operations SET parameters_json=?,status=?,result_json=?',
                       (row['parameters_json'], 'completed', json.dumps(record)))
        with self.assertRaises(MigrationError): self.export()

    def test_cold_zero_proof_survives_export_and_only_queries_original_action(self):
        from impo_devices.lifelike_network import LifeLikeNetworkProvider
        from tests.test_lifelike_speech import cold_voice_context, voice_record
        provider = self.network_provider()
        row = provider._prepare('cold-before-migration', 'say', 'speaker.say', {'text': '连接成功'},
                                cold_voice_context(provider.scope), time.time() - 30, 'speaker.say', {'text': '连接成功'})
        body = json.loads(row['body_json'])
        provider._store(row, voice_record(body, provider.scope, status='unknown'))
        self.export()
        verify_bundle(self.bundle)
        exported_path = self.bundle / 'state/arcs-mini/network-operations.sqlite3'
        with sqlite3.connect(exported_path) as db:
            db.row_factory = sqlite3.Row
            exported = dict(db.execute('SELECT * FROM network_operations').fetchone())
        for field in ('action_id', 'request_id', 'body_json', 'body_sha256', 'parameters_json'):
            self.assertEqual(exported[field], row[field])
        self.assertEqual(json.loads(exported['parameters_json'])['context_proof']['audio_epoch'], 0)
        replacement = LifeLikeNetworkProvider(dict(self.device['service'], provider_state_path=str(exported_path),
                                                   voice_enabled=False), self.stable['physical_device_id'])
        record = voice_record(body, provider.scope, status='completed')
        with patch.object(replacement, '_http', return_value={'operation': record}) as transport:
            state, evidence = replacement.query_operation('cold-before-migration', time.time() + 2)
        self.assertEqual(state, 'completed')
        self.assertEqual(evidence['audio_epoch'], 0)
        transport.assert_called_once()
        self.assertEqual(transport.call_args.args[0:2], ('GET', '/operations/' + row['action_id']))
        self.assertEqual(transport.call_args.kwargs, {'voice': True})

    def test_cold_zero_missing_context_proof_cannot_be_exported(self):
        from tests.test_lifelike_speech import cold_voice_context
        provider = self.network_provider()
        row = provider._prepare('invalid-cold', 'say', 'speaker.say', {'text': '连接成功'}, cold_voice_context(provider.scope),
                                time.time() + 5, 'speaker.say', {'text': '连接成功'})
        params = json.loads(row['parameters_json']); params.pop('context_proof'); params['version'] = 1
        with sqlite3.connect(provider.path) as db:
            db.execute('UPDATE network_operations SET parameters_json=?', (json.dumps(params),))
        with self.assertRaises(MigrationError): self.export()

    def test_network_unreviewed_schema_and_empty_extra_bundle_directory_are_rejected(self):
        self.export()
        (self.bundle / 'unrelated-device').mkdir(mode=0o700)
        with self.assertRaises(MigrationError):
            verify_bundle(self.bundle)
        self.bundle = self.root / 'network-schema-bundle'
        provider = self.network_provider()
        db = sqlite3.connect(provider.path)
        self.addCleanup(db.close)
        db.execute('ALTER TABLE network_operations ADD COLUMN unreviewed TEXT')
        db.commit()
        with self.assertRaises(MigrationError):
            self.export()

    def test_account_credentials_in_selected_history_are_rejected_not_copied(self):
        self.journal.finish('arcs-mini', 'unknown1', 'unknown', {'developer_key': 'impo_dev_SYNTHETIC_ACCOUNT_KEY'})
        with self.assertRaises(MigrationError):
            self.export()
        self.assertFalse((self.bundle / 'manifest.json').exists())

    def test_every_exported_file_and_directory_is_private(self):
        self.export()
        for path in (self.bundle, *self.bundle.rglob('*')):
            self.assertEqual(path.stat().st_mode & 0o777, 0o700 if path.is_dir() else 0o600)

    def test_cli_output_contains_only_safe_verification_metadata(self):
        stdout, stderr = StringIO(), StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            code = main(['export', '--config', str(self.config), '--device', 'arcs-mini',
                         '--destination', str(self.bundle), '--source-stopped'])
        self.assertEqual(code, 0)
        self.assertIn('manifest_sha256', stdout.getvalue())
        for secret in self.pairing['access_token'], self.pairing['refresh_token'], 'ACCOUNT_DEVELOPER_KEY_MUST_NEVER_MOVE':
            self.assertNotIn(secret, stdout.getvalue() + stderr.getvalue())


if __name__ == '__main__':
    unittest.main()
