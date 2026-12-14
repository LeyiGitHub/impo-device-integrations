"""SIMULATED transfer archives and fake tokens only; never a real state export."""
from contextlib import redirect_stderr
from io import BytesIO, StringIO
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import tarfile
import unittest
from unittest.mock import patch

from tests import test_migration as fixtures

SCRIPT = Path(__file__).resolve().parents[1] / 'deploy/ls26_transfer_bundle.py'
spec = importlib.util.spec_from_file_location('transfer_fixture_module', SCRIPT)
transfer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(transfer)


class TransferBundleTests(unittest.TestCase):
    def setUp(self):
        self.fixture = fixtures.MigrationTests('test_scoped_bundle_preserves_identity_tokens_and_all_operation_outcomes')
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.fixture.export()
        self.bundle = self.fixture.bundle
        self.manifest = hashlib.sha256((self.bundle / 'manifest.json').read_bytes()).hexdigest()
        self.archive = self.fixture.root / 'transfer.tar'
        transfer.pack(self.bundle, self.archive, self.manifest)
        self.payload = self.archive.read_bytes()
        self.target = self.fixture.root / 'received'

    def receive(self, payload=None, **kwargs):
        payload = self.payload if payload is None else payload
        return transfer.receive(BytesIO(payload), self.target,
                                kwargs.get('archive_hash', hashlib.sha256(payload).hexdigest()),
                                kwargs.get('manifest_hash', self.manifest), uid=os.geteuid())

    def mutate(self, change):
        output = BytesIO()
        with tarfile.open(fileobj=BytesIO(self.payload), mode='r:') as source, tarfile.open(fileobj=output, mode='w', format=tarfile.USTAR_FORMAT) as target:
            for index, member in enumerate(source):
                data = source.extractfile(member).read()
                change(index, member, target, data)
        return output.getvalue()

    def test_roundtrip_has_only_regular_private_files_and_exact_synthetic_bytes(self):
        result = self.receive()
        self.assertEqual(result['status'], 'verified_offline_bundle_received')
        self.assertFalse(result['state_imported'])
        expected = {p.relative_to(self.bundle): p.read_bytes() for p in self.bundle.rglob('*') if p.is_file()}
        self.assertEqual(expected, {p.relative_to(self.target): p.read_bytes() for p in self.target.rglob('*') if p.is_file()})
        for path in self.target.rglob('*'):
            self.assertFalse(path.is_symlink())
            self.assertEqual(path.stat().st_mode & 0o777, 0o700 if path.is_dir() else 0o600)
            self.assertEqual(path.stat().st_uid, os.geteuid())
        self.assertNotIn('SYNTHETIC_DEVICE_', json.dumps(result))

    def test_existing_archive_and_received_bundle_never_overwritten(self):
        with self.assertRaises(OSError): transfer.pack(self.bundle, self.archive, self.manifest)
        self.assertEqual(self.archive.read_bytes(), self.payload)
        self.receive()
        with self.assertRaises(transfer.TransferRefused): self.receive()

    def test_transfer_parent_requires_private_current_owner_before_upload(self):
        self.target.parent.chmod(0o755)
        try:
            with self.assertRaises(transfer.TransferRefused): self.receive()
            self.assertFalse(self.target.exists())
        finally:
            self.target.parent.chmod(0o700)
        with patch.object(transfer.os, 'geteuid', return_value=os.geteuid() + 1):
            with self.assertRaises(transfer.TransferRefused): self.receive()
        self.assertFalse(self.target.exists())

    def test_secret_file_route_uses_private_regular_file_and_removes_verified_ram_archive(self):
        prepared = self.fixture.root / 'uploaded-bundle.tar'
        prepared.write_bytes(self.payload)
        prepared.chmod(0o600)
        result = transfer.receive_file(prepared, self.target, hashlib.sha256(self.payload).hexdigest(),
                                       self.manifest, uid=os.geteuid())
        self.assertEqual(result['status'], 'verified_offline_bundle_received')
        self.assertFalse(prepared.exists())

    def test_secret_file_public_mode_or_symlink_is_rejected_without_copy(self):
        prepared = self.fixture.root / 'uploaded-bundle.tar'
        prepared.write_bytes(self.payload)
        prepared.chmod(0o640)
        with self.assertRaises(transfer.TransferRefused):
            transfer.receive_file(prepared, self.target, hashlib.sha256(self.payload).hexdigest(), self.manifest, uid=os.geteuid())
        prepared.unlink()
        prepared.symlink_to(self.archive)
        with self.assertRaises(OSError):
            transfer.receive_file(prepared, self.target, hashlib.sha256(self.payload).hexdigest(), self.manifest, uid=os.geteuid())
        self.assertFalse(self.target.exists())

    def test_archive_and_manifest_hash_both_independently_required(self):
        with self.assertRaises(transfer.TransferRefused): self.receive(archive_hash='0' * 64)
        with self.assertRaises(transfer.TransferRefused): self.receive(manifest_hash='0' * 64)
        self.assertFalse(self.target.exists())

    def test_traversal_absolute_and_other_device_paths_rejected_before_extraction(self):
        for name in ('../outside', '/tmp/outside', 'state/other-device/pairing.json', 'state/arcs-mini/../pairing.json'):
            def change(index, member, archive, data):
                if index == 0: member.name = name
                archive.addfile(member, BytesIO(data))
            with self.assertRaises(transfer.TransferRefused): self.receive(self.mutate(change))
            self.assertFalse(self.target.exists())

    def test_symlink_hardlink_fifo_and_directory_tar_members_rejected(self):
        for kind in (tarfile.SYMTYPE, tarfile.LNKTYPE, tarfile.FIFOTYPE, tarfile.DIRTYPE):
            def change(index, member, archive, data):
                if index == 0:
                    member.type, member.size = kind, 0
                    member.linkname = 'state/arcs-mini/pairing.json' if kind in (tarfile.SYMTYPE, tarfile.LNKTYPE) else ''
                    archive.addfile(member)
                else: archive.addfile(member, BytesIO(data))
            with self.assertRaises(transfer.TransferRefused): self.receive(self.mutate(change))
            self.assertFalse(self.target.exists())

    def test_duplicate_members_and_nonprivate_modes_rejected(self):
        def duplicate(index, member, archive, data):
            archive.addfile(member, BytesIO(data))
            if index == 0: archive.addfile(member, BytesIO(data))
        with self.assertRaises(transfer.TransferRefused): self.receive(self.mutate(duplicate))
        def public(index, member, archive, data):
            if index == 0: member.mode = 0o644
            archive.addfile(member, BytesIO(data))
        with self.assertRaises(transfer.TransferRefused): self.receive(self.mutate(public))
        self.assertFalse(self.target.exists())

    def test_changed_payload_hash_rejected_even_with_approved_archive_hash(self):
        def change(index, member, archive, data):
            if member.name == 'device-map.json': data = b'X' * len(data)
            archive.addfile(member, BytesIO(data))
        with self.assertRaises(transfer.TransferRefused): self.receive(self.mutate(change))
        self.assertFalse(self.target.exists())

    def test_compressed_or_trailing_data_and_bounded_upload_rejected(self):
        import gzip
        for payload in (gzip.compress(self.payload), self.payload + b'HIDDEN_SUFFIX'):
            with self.assertRaises((transfer.TransferRefused, tarfile.TarError)): self.receive(payload)
        with patch.object(transfer, 'MAX_ARCHIVE', 4096):
            with self.assertRaises(transfer.TransferRefused): self.receive()
        self.assertFalse(self.target.exists())

    def test_partial_extract_is_retained_and_retry_refused(self):
        original = transfer.os.fsync
        calls = []
        def fail(fd):
            calls.append(fd)
            if len(calls) == 1: raise OSError('SIMULATED_IO_FAILURE')
            original(fd)
        with patch.object(transfer.os, 'fsync', side_effect=fail):
            with self.assertRaises(OSError): self.receive()
        self.assertTrue(self.target.exists())
        before = sorted(str(p.relative_to(self.target)) for p in self.target.rglob('*'))
        with self.assertRaises(transfer.TransferRefused): self.receive()
        self.assertEqual(before, sorted(str(p.relative_to(self.target)) for p in self.target.rglob('*')))

    def test_cli_failure_is_static_without_raw_exception_or_token(self):
        errors = StringIO()
        with patch.object(transfer.sys, 'stdin', type('Input', (), {'buffer': BytesIO(self.payload)})()), patch.multiple(transfer, TARGET=self.target, UID=os.geteuid()), redirect_stderr(errors):
            self.assertEqual(transfer.main(['receive', '--expected-archive-sha256', '0' * 64,
                                            '--expected-manifest-sha256', self.manifest]), 1)
        self.assertIn('offline_transfer_refused', errors.getvalue())
        self.assertNotIn('SYNTHETIC_DEVICE_', errors.getvalue())
        self.assertNotIn(str(self.target), errors.getvalue())


if __name__ == '__main__':
    unittest.main()
