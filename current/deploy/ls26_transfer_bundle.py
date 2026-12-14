"""Reviewed offline LS26 bundle transport, never a runtime or credential logger.

Pack only an already exported/verified bundle. Cloud receive reads a bounded
uncompressed archive from stdin into private RAM-backed staging, authenticates
both operator-approved hashes, and manually creates regular files only.
"""
from contextlib import contextmanager
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat
import sys
import tarfile
import tempfile

sys.path.insert(0, '/opt/impo-ls26/app')
from impo_devices.migration import SDK_COMMIT, PAIRING_SKILL_COMMIT, verify_bundle

MAX_ARCHIVE = 64 << 20
MAX_MEMBERS = 128
MAX_MANIFEST = 1 << 20
TARGET = Path('/transfer/bundle')
SECRET_ARCHIVE = Path('/transfer/uploaded-bundle.tar')
MAX_SECRET_ARCHIVE = 512 << 10
UID = 10001


class TransferRefused(ValueError):
    pass


def _require(condition):
    if not condition:
        raise TransferRefused('offline_transfer_precondition_or_integrity_failed')


def _sha(value):
    _require(isinstance(value, str) and re.fullmatch(r'[a-f0-9]{64}', value) is not None)


def _safe_name(name):
    return (name in {'manifest.json', 'device-map.json', 'state/operations.sqlite3',
                     'state/arcs-mini/network-operations.sqlite3'} or
            re.fullmatch(r'state/arcs-mini/[A-Za-z0-9_.-]{1,100}\.json', name) is not None)


@contextmanager
def _directory(path):
    path = Path(path)
    _require(path.is_absolute() and '..' not in path.parts)
    fd = os.open('/', os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        for name in path.parts[1:]:
            child = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = child
        yield fd
    finally:
        os.close(fd)


def _manifest(raw, expected):
    _require(len(raw) <= MAX_MANIFEST and hashlib.sha256(raw).hexdigest() == expected)
    value = json.loads(raw)
    _require(value.get('format') == 'impo-single-ls26-state-v1' and
             value.get('sdk_commit') == SDK_COMMIT and value.get('pairing_skill_commit') == PAIRING_SKILL_COMMIT and
             value.get('scope', {}).get('device_id') == 'arcs-mini')
    return value


def _inspect(stream, expected_manifest):
    stream.seek(0)
    actual, names, raw_manifest, end = {}, set(), None, 0
    with tarfile.open(fileobj=stream, mode='r:') as archive:
        for member in archive:
            name = member.name
            _require(len(names) < MAX_MEMBERS and name not in names and _safe_name(name) and
                     str(PurePosixPath(name)) == name and '..' not in PurePosixPath(name).parts and
                     member.type == tarfile.REGTYPE and not member.linkname and not member.pax_headers and
                     member.mode == 0o600 and member.uid == 0 and member.gid == 0 and
                     not member.uname and not member.gname and member.mtime == 0 and
                     0 <= member.size <= MAX_ARCHIVE)
            names.add(name)
            digest, count, content = hashlib.sha256(), 0, bytearray()
            with archive.extractfile(member) as source:
                while chunk := source.read(1 << 20):
                    digest.update(chunk)
                    count += len(chunk)
                    if name == 'manifest.json':
                        _require(count <= MAX_MANIFEST)
                        content.extend(chunk)
            _require(count == member.size)
            if name == 'manifest.json':
                raw_manifest = bytes(content)
            else:
                actual[name] = {'bytes': count, 'sha256': digest.hexdigest(), 'mode': '0600'}
            end = member.offset_data + ((member.size + 511) // 512) * 512
        _require(not archive.pax_headers)
    _require(raw_manifest is not None)
    manifest = _manifest(raw_manifest, expected_manifest)
    _require(manifest.get('files') == actual)
    # No second archive, executable suffix or hidden data after the tar terminator.
    stream.seek(end)
    trailer = stream.read(MAX_ARCHIVE + 1)
    _require(1024 <= len(trailer) <= 10240 and not trailer.strip(b'\0'))
    return manifest, names


def pack(bundle, archive_path, expected_manifest):
    bundle, archive_path = Path(bundle).absolute(), Path(archive_path).absolute()
    _sha(expected_manifest)
    verified = verify_bundle(bundle)
    manifest = _manifest((bundle / 'manifest.json').read_bytes(), expected_manifest)
    _require(verified['manifest_sha256'] == expected_manifest)
    _require(bundle != archive_path and bundle not in archive_path.parents)
    with _directory(archive_path.parent) as parent:
        info = os.fstat(parent)
        _require(info.st_uid == os.geteuid() and stat.S_IMODE(info.st_mode) == 0o700)
        fd = os.open(archive_path.name, os.O_RDWR | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=parent)
        with os.fdopen(fd, 'w+b') as output:
            with tarfile.open(fileobj=output, mode='w', format=tarfile.USTAR_FORMAT) as archive:
                names = sorted({'manifest.json', *manifest['files']})
                _require(len(names) <= MAX_MEMBERS)
                for name in names:
                    _require(_safe_name(name))
                    path = bundle / name
                    with _directory(path.parent) as source_parent:
                        source = os.open(path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=source_parent)
                        with os.fdopen(source, 'rb') as data:
                            info = os.fstat(data.fileno())
                            _require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and stat.S_IMODE(info.st_mode) == 0o600)
                            member = tarfile.TarInfo(name)
                            member.size, member.mode = info.st_size, 0o600
                            archive.addfile(member, data)
            output.flush()
            os.fsync(output.fileno())
            archive_bytes = output.tell()
            _require(archive_bytes <= MAX_ARCHIVE)
            _inspect(output, expected_manifest)
            output.seek(0)
            digest = hashlib.file_digest(output, 'sha256').hexdigest()
            _require(verify_bundle(bundle)['manifest_sha256'] == expected_manifest)
        os.fsync(parent)
    return {'status': 'verified_offline_transfer_archive', 'archive_sha256': digest,
            'manifest_sha256': expected_manifest, 'archive_bytes': archive_bytes,
            'contains_only_exported_single_device_state': True,
            'runtime_started': False}


def receive(source, target, expected_archive, expected_manifest, *, uid):
    _sha(expected_archive)
    _sha(expected_manifest)
    _require(os.geteuid() == uid)
    with _directory(target.parent) as parent:
        info = os.fstat(parent)
        _require(info.st_uid == uid and stat.S_IMODE(info.st_mode) == 0o700)
        _require(target.name not in os.listdir(parent))
        # Spool is exclusive, 0600, and removed automatically after inspection.
        # A failed extraction's target is intentionally retained and never merged.
        with tempfile.TemporaryFile(mode='w+b', dir=target.parent) as upload:
            digest, size = hashlib.sha256(), 0
            while chunk := source.read(1 << 20):
                size += len(chunk)
                _require(size <= MAX_ARCHIVE)
                digest.update(chunk)
                upload.write(chunk)
            _require(size > 0 and digest.hexdigest() == expected_archive)
            upload.flush()
            manifest, names = _inspect(upload, expected_manifest)
            os.mkdir(target.name, 0o700, dir_fd=parent)
            destination = os.open(target.name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
            try:
                os.mkdir('state', 0o700, dir_fd=destination)
                state_fd = os.open('state', os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=destination)
                try:
                    os.mkdir('arcs-mini', 0o700, dir_fd=state_fd)
                finally:
                    os.close(state_fd)
                upload.seek(0)
                with tarfile.open(fileobj=upload, mode='r:') as archive:
                    for member in archive:
                        _require(member.name in names)
                        path = target / member.name
                        with _directory(path.parent) as output_parent:
                            output_fd = os.open(path.name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                                                0o600, dir_fd=output_parent)
                            with os.fdopen(output_fd, 'wb') as output, archive.extractfile(member) as data:
                                while chunk := data.read(1 << 20): output.write(chunk)
                                output.flush()
                                os.fsync(output.fileno())
                            os.fsync(output_parent)
                os.fsync(destination)
            finally:
                os.close(destination)
            os.fsync(parent)
            _require(verify_bundle(target)['manifest_sha256'] == expected_manifest)
    return {'status': 'verified_offline_bundle_received', 'archive_sha256': expected_archive,
            'manifest_sha256': expected_manifest, 'files': len(names), 'runtime_started': False,
            'state_imported': False, 'activation_marker_modified': False}


def receive_file(archive_path, target, expected_archive, expected_manifest, *, uid):
    """Read only the fixed private regular file produced by the CHOWN-only init."""
    with _directory(archive_path.parent) as parent:
        info = os.fstat(parent)
        _require(info.st_uid == uid and stat.S_IMODE(info.st_mode) == 0o700)
        fd = os.open(archive_path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
        with os.fdopen(fd, 'rb') as source:
            info = os.fstat(source.fileno())
            _require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_uid == uid and
                     stat.S_IMODE(info.st_mode) == 0o600 and 0 < info.st_size <= MAX_SECRET_ARCHIVE)
            result = receive(source, target, expected_archive, expected_manifest, uid=uid)
        current = os.stat(archive_path.name, dir_fd=parent, follow_symlinks=False)
        _require(current.st_ino == info.st_ino and current.st_dev == info.st_dev)
        os.unlink(archive_path.name, dir_fd=parent)  # only our now-verified RAM archive
        os.fsync(parent)
    return result


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='mode', required=True)
    local = commands.add_parser('pack')
    local.add_argument('--bundle', required=True)
    local.add_argument('--archive', required=True)
    local.add_argument('--expected-manifest-sha256', required=True)
    for mode in ('receive', 'receive-file'):
        remote = commands.add_parser(mode)
        remote.add_argument('--expected-archive-sha256', required=True)
        remote.add_argument('--expected-manifest-sha256', required=True)
    args = parser.parse_args(argv)
    os.umask(0o077)
    try:
        if args.mode == 'pack':
            result = pack(args.bundle, args.archive, args.expected_manifest_sha256)
        elif args.mode == 'receive-file':
            result = receive_file(SECRET_ARCHIVE, TARGET, args.expected_archive_sha256, args.expected_manifest_sha256, uid=UID)
        else:
            result = receive(sys.stdin.buffer, TARGET, args.expected_archive_sha256, args.expected_manifest_sha256, uid=UID)
    except Exception:
        print('offline_transfer_refused: inspect reviewed archive, approved digests, private paths and partial staging', file=sys.stderr)
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
