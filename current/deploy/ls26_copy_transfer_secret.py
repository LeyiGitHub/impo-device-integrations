"""CHOWN-only root init: one immutable Secret subPath -> private RAM, then handoff.

Mount ONLY /source-bundle-ro/bundle.tar (0400 regular file), /transfer and /tmp.
Never mount the state PVC, ops, grants, account credentials or service tokens.
Exactly one argument is the independently approved archive SHA256, not a secret.
"""
import hashlib
import json
import os
import re
import stat
import sys


def main():
    descriptors, source, output = [], None, None
    try:
        assert (os.geteuid() == 0 and os.getegid() == 0 and len(sys.argv) == 2 and
                re.fullmatch(r'[a-f0-9]{64}', sys.argv[1]))
        for path in ('/transfer', '/tmp'):
            fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            descriptors.append(fd)
            info = os.fstat(fd)
            assert (info.st_uid == 0 and info.st_gid == 0 and
                    stat.S_IMODE(info.st_mode) in (0o777, 0o1777) and not os.listdir(fd))
        source = os.open('/source-bundle-ro/bundle.tar', os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        info = os.fstat(source)
        assert (stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_uid == 0 and
                info.st_gid == 0 and stat.S_IMODE(info.st_mode) == 0o400 and 0 < info.st_size <= 512 << 10)
        # Both directories remain root-owned until the verified file is ready.
        for fd in descriptors: os.fchmod(fd, 0o700)
        output = os.open('uploaded-bundle.tar', os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                         0o600, dir_fd=descriptors[0])
        digest, size = hashlib.sha256(), 0
        while chunk := os.read(source, 1 << 16):
            digest.update(chunk)
            size += len(chunk)
            assert size <= 512 << 10
            view = memoryview(chunk)
            while view:
                count = os.write(output, view)
                assert count > 0
                view = view[count:]
        assert size == info.st_size and digest.hexdigest() == sys.argv[1]
        os.fsync(output)
        os.fchown(output, 10001, 10001)
        checked = os.fstat(output)
        assert checked.st_uid == 10001 and checked.st_gid == 10001 and stat.S_IMODE(checked.st_mode) == 0o600
        os.fsync(output)
        for fd in descriptors:
            os.fchown(fd, 10001, 10001)
            os.fsync(fd)
            checked = os.fstat(fd)
            assert checked.st_uid == 10001 and checked.st_gid == 10001 and stat.S_IMODE(checked.st_mode) == 0o700
        print(json.dumps({'status': 'private_archive_copied_from_single_secret_key',
                          'archive_sha256': digest.hexdigest(), 'archive_bytes': size,
                          'uid': 10001, 'file_mode': '0600', 'directory_mode': '0700',
                          'runtime_started': False}), flush=True)
        return 0
    except Exception:
        print('secret_transfer_setup_refused: approved bounded archive and fresh private staging required', file=sys.stderr)
        return 1
    finally:
        for fd in (output, source, *reversed(descriptors)):
            if fd is not None: os.close(fd)


if __name__ == '__main__':
    raise SystemExit(main())
