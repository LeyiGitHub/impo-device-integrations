"""One-purpose root init for TWO new empty RAM directories, never the state PVC.

Run with UID/GID0 and only CAP_CHOWN, no network/secrets/state mount. This
validates both fresh directories before any change; it accepts no caller paths.
"""
import json
import os
import stat
import sys


def main():
    descriptors = []
    try:
        assert not sys.argv[1:] and os.geteuid() == 0 and os.getegid() == 0
        for path in ('/transfer', '/tmp'):
            fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            descriptors.append(fd)
            info = os.fstat(fd)
            assert (info.st_uid == 0 and info.st_gid == 0 and
                    stat.S_IMODE(info.st_mode) == 0o777 and not os.listdir(fd))
        for fd in descriptors:
            # chmod while still the owner; only the following chown needs CHOWN.
            os.fchmod(fd, 0o700)
            os.fchown(fd, 10001, 10001)
            os.fsync(fd)
            info = os.fstat(fd)
            assert info.st_uid == 10001 and info.st_gid == 10001 and stat.S_IMODE(info.st_mode) == 0o700
        print(json.dumps({'status': 'private_transfer_directories_prepared', 'directories': 2,
                          'uid': 10001, 'gid': 10001, 'mode': '0700',
                          'runtime_started': False}), flush=True)
        return 0
    except Exception:
        print('transfer_setup_refused: two fresh private staging mounts required', file=sys.stderr)
        return 1
    finally:
        for fd in reversed(descriptors):
            os.close(fd)


if __name__ == '__main__':
    raise SystemExit(main())
