"""One-shot OFFLINE import; mount outside the frozen v6 image and review first.

CLI paths and UID are fixed. No activation marker, network, pairing or runtime
is invoked. A failed/partial target is never cleaned up or overwritten.
"""
from contextlib import contextmanager
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import sys

# This script is mounted outside the app; use only the frozen image's app path.
sys.path.insert(0, '/opt/impo-ls26/app')
from impo_devices.migration import PAIRING_SKILL_COMMIT, SDK_COMMIT, verify_bundle

BUNDLE = Path('/transfer/bundle')
TARGET = Path('/var/lib/impo-ls26/state')
RECEIPT = Path('/tmp/ls26-state-import-receipt.json')
UID = 10001
DEVICE = 'arcs-mini'
GUARD = '.offline-import-incomplete'


class ImportRefused(ValueError):
    pass


def _require(condition):
    if not condition:
        raise ImportRefused('offline_import_precondition_or_integrity_failed')


@contextmanager
def _directory(path):
    """Open every component without following links, retaining the final FD."""
    path = Path(path)
    _require(path.is_absolute() and '..' not in path.parts)
    fd = os.open('/', os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        for component in path.parts[1:]:
            child = os.open(component, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = child
        yield fd
    finally:
        os.close(fd)


def _file_info(fd, uid=None):
    info = os.fstat(fd)
    _require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and
             stat.S_IMODE(info.st_mode) == 0o600 and (uid is None or info.st_uid == uid))
    return info


def _hash_file(fd):
    digest, size = hashlib.sha256(), 0
    while chunk := os.read(fd, 1 << 20):
        digest.update(chunk)
        size += len(chunk)
    return {'bytes': size, 'sha256': digest.hexdigest(), 'mode': '0600'}


def _copy_file(source_fd, target_fd, name, expected, uid):
    source = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=source_fd)
    try:
        _file_info(source)
        target = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=target_fd)
        try:
            _file_info(target, uid)
            digest, size = hashlib.sha256(), 0
            while chunk := os.read(source, 1 << 20):
                digest.update(chunk)
                size += len(chunk)
                view = memoryview(chunk)
                while view:
                    count = os.write(target, view)
                    _require(count > 0)
                    view = view[count:]
            _require({'bytes': size, 'sha256': digest.hexdigest(), 'mode': '0600'} == expected)
            os.fsync(target)
        finally:
            os.close(target)
    finally:
        os.close(source)


def _target_files(fd, uid, prefix=''):
    files, directories = {}, set()
    info = os.fstat(fd)
    _require(info.st_uid == uid and stat.S_IMODE(info.st_mode) == 0o700)
    for name in sorted(os.listdir(fd)):
        relative = prefix + name
        info = os.stat(name, dir_fd=fd, follow_symlinks=False)
        if stat.S_ISDIR(info.st_mode):
            child = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            try:
                values, nested = _target_files(child, uid, relative + '/')
                directories.add(relative)
                files.update(values)
                directories.update(nested)
            finally:
                os.close(child)
        else:
            child = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
            try:
                _file_info(child, uid)
                files[relative] = _hash_file(child)
            finally:
                os.close(child)
    return files, directories


def _import_bundle(bundle, target, receipt, expected_manifest_sha256, *, uid):
    """Internal path injection is for temporary fixtures; CLI never accepts paths."""
    _require(os.geteuid() == uid and re.fullmatch(r'[a-f0-9]{64}', expected_manifest_sha256) is not None)
    _require(not receipt.exists() and not receipt.is_symlink())
    # verify_bundle performs the original whitelist, digests and SQLite/scope checks.
    verified = verify_bundle(bundle)
    raw = (bundle / 'manifest.json').read_bytes()
    _require(hashlib.sha256(raw).hexdigest() == expected_manifest_sha256 == verified['manifest_sha256'])
    manifest = json.loads(raw)
    _require(manifest.get('sdk_commit') == SDK_COMMIT and manifest.get('pairing_skill_commit') == PAIRING_SKILL_COMMIT)
    _require(manifest['scope']['device_id'] == DEVICE)
    stop = manifest.get('source_stop', {})
    _require(stop.get('operator_asserted') is True and stop.get('local_process_lock_held_during_export') is True)
    expected = {name[len('state/'):]: value for name, value in manifest['files'].items() if name.startswith('state/')}
    _require(expected and all(name == 'operations.sqlite3' or
                             (name.startswith(DEVICE + '/') and name.count('/') == 1) for name in expected))
    with _directory(target) as destination:
        info = os.fstat(destination)
        _require(info.st_uid == uid and stat.S_IMODE(info.st_mode) == 0o700 and not os.listdir(destination))
        # Exclusive persistent guard serializes importers. Never remove it on failure.
        os.mkdir(GUARD, 0o700, dir_fd=destination)
        os.fsync(destination)
        _require(set(os.listdir(destination)) == {GUARD})
        os.mkdir(DEVICE, 0o700, dir_fd=destination)
        with _directory(bundle / 'state') as source:
            source_device = os.open(DEVICE, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=source)
            target_device = os.open(DEVICE, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=destination)
            try:
                for name, value in sorted(expected.items()):
                    if '/' in name:
                        _copy_file(source_device, target_device, name.split('/')[1], value, uid)
                    else:
                        _copy_file(source, destination, name, value, uid)
                os.fsync(target_device)
            finally:
                os.close(source_device)
                os.close(target_device)
        actual, directories = _target_files(destination, uid)
        _require(actual == expected and directories == {DEVICE, GUARD})
        # Recheck the complete offline source, including its manifest and scope.
        _require(verify_bundle(bundle)['manifest_sha256'] == expected_manifest_sha256)
        os.fsync(destination)
        os.rmdir(GUARD, dir_fd=destination)
        os.fsync(destination)
        actual, directories = _target_files(destination, uid)
        _require(actual == expected and directories == {DEVICE})
    result = {'status': 'verified_offline_state_import', 'manifest_sha256': expected_manifest_sha256,
              'state_files': len(expected),
              'state_content_sha256': hashlib.sha256(json.dumps(actual, sort_keys=True, separators=(',', ':')).encode()).hexdigest(),
              'target_content_matches_verified_manifest': True, 'runtime_started': False,
              'activation_marker_modified': False, 'cross_host_fencing': 'not_provided'}
    # Receipt is outside runtime state, so future exports never mistake it for a turn.
    fd = os.open(receipt, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, 'w') as output:
        json.dump(result, output, sort_keys=True)
        output.write('\n')
        output.flush()
        os.fsync(output.fileno())
    return result


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--expected-manifest-sha256', required=True)
    args = parser.parse_args(argv)
    os.umask(0o077)
    try:
        result = _import_bundle(BUNDLE, TARGET, RECEIPT, args.expected_manifest_sha256, uid=UID)
    except Exception:
        # Never echo paths, SQL, identities, tokens or an exception's raw text.
        print('offline_import_refused: inspect approved scope, bundle, empty target, UID/mode and partial state', file=sys.stderr)
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
