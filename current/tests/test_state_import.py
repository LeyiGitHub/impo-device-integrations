"""SIMULATED one-shot import fixtures, never real state/tokens/services."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import sqlite3
import unittest
from unittest.mock import patch

from tests import test_migration as migration_fixtures

SCRIPT = Path(__file__).resolve().parents[1] / 'deploy/import_into_empty_state_root.py'
spec = importlib.util.spec_from_file_location('offline_import_fixture_module', SCRIPT)
importer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(importer)


class StateImportTests(unittest.TestCase):
    def setUp(self):
        self.fixture = migration_fixtures.MigrationTests('test_scoped_bundle_preserves_identity_tokens_and_all_operation_outcomes')
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.fixture.export()
        self.bundle = self.fixture.bundle
        self.target = self.fixture.root / 'fresh-target'
        self.target.mkdir(mode=0o700)
        self.receipt = self.fixture.root / 'import-receipt.json'
        self.digest = hashlib.sha256((self.bundle / 'manifest.json').read_bytes()).hexdigest()

    def run_import(self, **kwargs):
        return importer._import_bundle(self.bundle, self.target, self.receipt, self.digest,
                                       uid=kwargs.get('uid', os.geteuid()))

    def test_success_preserves_exact_bytes_and_dedup_without_nested_state(self):
        result = self.run_import()
        self.assertEqual(result['status'], 'verified_offline_state_import')
        self.assertTrue(result['target_content_matches_verified_manifest'])
        self.assertFalse(result['runtime_started'])
        self.assertFalse(result['activation_marker_modified'])
        expected = {p.relative_to(self.bundle / 'state'): p.read_bytes()
                    for p in (self.bundle / 'state').rglob('*') if p.is_file()}
        self.assertEqual({p.relative_to(self.target): p.read_bytes()
                          for p in self.target.rglob('*') if p.is_file()}, expected)
        self.assertFalse((self.target / 'state').exists())
        self.assertFalse((self.target / importer.GUARD).exists())
        for path in self.target.rglob('*'):
            self.assertEqual(path.stat().st_uid, os.geteuid())
            self.assertEqual(path.stat().st_mode & 0o777, 0o700 if path.is_dir() else 0o600)
        receipt = self.receipt.read_text()
        self.assertNotIn('SYNTHETIC_DEVICE_', receipt)
        self.assertEqual(self.receipt.stat().st_mode & 0o777, 0o600)
        with self.assertRaises(importer.ImportRefused):
            self.run_import()

    def test_existing_target_never_overwrites_or_cleans_up(self):
        original = self.target / 'original'
        original.write_bytes(b'MUST_REMAIN')
        with self.assertRaises(importer.ImportRefused):
            self.run_import()
        self.assertEqual(original.read_bytes(), b'MUST_REMAIN')
        self.assertEqual(list(self.target.iterdir()), [original])

    def test_target_mode_owner_and_symlink_refused_without_repairs(self):
        self.target.chmod(0o750)
        with self.assertRaises(importer.ImportRefused): self.run_import()
        self.assertEqual(self.target.stat().st_mode & 0o777, 0o750)
        self.target.chmod(0o700)
        with patch.object(importer.os, 'geteuid', return_value=os.geteuid() + 1):
            with self.assertRaises(importer.ImportRefused): self.run_import(uid=os.geteuid())
        real = self.target
        self.target = self.fixture.root / 'symlink-target'
        self.target.symlink_to(real, target_is_directory=True)
        with self.assertRaises(OSError): self.run_import()
        self.assertFalse(list(real.iterdir()))

    def test_unapproved_manifest_digest_and_sdk_rejected_before_target_writes(self):
        self.digest = '0' * 64
        with self.assertRaises(importer.ImportRefused): self.run_import()
        path = self.bundle / 'manifest.json'
        manifest = json.loads(path.read_text())
        manifest['sdk_commit'] = '0' * 40
        path.write_text(json.dumps(manifest))
        self.digest = hashlib.sha256(path.read_bytes()).hexdigest()
        with self.assertRaises(importer.ImportRefused): self.run_import()
        self.assertFalse(list(self.target.iterdir()))

    def test_schema_failure_is_rejected_even_with_matching_file_hashes(self):
        path = self.bundle / 'state/operations.sqlite3'
        with sqlite3.connect(path) as database:
            database.execute('CREATE TABLE unapproved_schema (value TEXT)')
        manifest_path = self.bundle / 'manifest.json'
        manifest = json.loads(manifest_path.read_text())
        manifest['files']['state/operations.sqlite3'].update(bytes=path.stat().st_size,
                                                            sha256=hashlib.sha256(path.read_bytes()).hexdigest())
        manifest_path.write_text(json.dumps(manifest))
        self.digest = hashlib.sha256(manifest_path.read_bytes()).hexdigest()
        with self.assertRaises(ValueError): self.run_import()
        self.assertFalse(list(self.target.iterdir()))

    def test_existing_receipt_is_not_overwritten_and_target_stays_empty(self):
        self.receipt.write_bytes(b'EARLIER_RECEIPT_MUST_REMAIN')
        with self.assertRaises(importer.ImportRefused): self.run_import()
        self.assertEqual(self.receipt.read_bytes(), b'EARLIER_RECEIPT_MUST_REMAIN')
        self.assertFalse(list(self.target.iterdir()))

    def test_partial_failure_keeps_guard_and_refuses_retry(self):
        original = importer._copy_file
        calls = []
        def interrupted(*args):
            calls.append(1)
            if len(calls) == 2:
                raise OSError('SIMULATED_DISK_FAILURE_NO_SECRET')
            original(*args)
        with patch.object(importer, '_copy_file', side_effect=interrupted):
            with self.assertRaises(OSError): self.run_import()
        self.assertTrue((self.target / importer.GUARD).is_dir())
        before = {p.relative_to(self.target): p.read_bytes() for p in self.target.rglob('*') if p.is_file()}
        with self.assertRaises(importer.ImportRefused): self.run_import()
        self.assertEqual(before, {p.relative_to(self.target): p.read_bytes() for p in self.target.rglob('*') if p.is_file()})
        self.assertFalse(self.receipt.exists())

    def test_post_copy_hash_corruption_is_detected(self):
        original = importer._copy_file
        def corrupt(source, destination, name, expected, uid):
            original(source, destination, name, expected, uid)
            fd = os.open(name, os.O_WRONLY, dir_fd=destination)
            try: os.write(fd, b'CORRUPTED_SIMULATION')
            finally: os.close(fd)
        with patch.object(importer, '_copy_file', side_effect=corrupt):
            with self.assertRaises(importer.ImportRefused): self.run_import()
        self.assertTrue((self.target / importer.GUARD).is_dir())
        self.assertFalse(self.receipt.exists())

    def test_concurrent_importers_have_one_winner(self):
        def attempt(_):
            try:
                return self.run_import()['status']
            except (ValueError, OSError):
                return 'refused'
        with ThreadPoolExecutor(max_workers=2) as pool:
            outcomes = list(pool.map(attempt, range(2)))
        self.assertEqual(outcomes.count('verified_offline_state_import'), 1)
        self.assertEqual(outcomes.count('refused'), 1)

    def test_cli_receipt_and_failure_output_do_not_echo_tokens_or_exception(self):
        output, error = StringIO(), StringIO()
        with patch.multiple(importer, BUNDLE=self.bundle, TARGET=self.target, RECEIPT=self.receipt, UID=os.geteuid()), redirect_stdout(output), redirect_stderr(error):
            self.assertEqual(importer.main(['--expected-manifest-sha256', self.digest]), 0)
            self.assertEqual(importer.main(['--expected-manifest-sha256', self.digest]), 1)
        self.assertEqual(json.loads(output.getvalue())['status'], 'verified_offline_state_import')
        self.assertIn('offline_import_refused', error.getvalue())
        self.assertNotIn('SYNTHETIC_DEVICE_', output.getvalue() + error.getvalue())
        self.assertNotIn(str(self.target), output.getvalue() + error.getvalue())


if __name__ == '__main__':
    unittest.main()
