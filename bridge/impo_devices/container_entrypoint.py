"""Fail-closed entry point for the single LS26 container, without device I/O.

Only the adapter's own persistent state is chmod'ed. The Gateway pod's fsGroup
can add group access when mounting a volume; it must not leave pairing files
group-readable. This does not prove that the old host is stopped.
"""
from __future__ import annotations

from contextlib import closing
import json
import os
from pathlib import Path
import sqlite3
import stat
import sys

from .migration import OP_COLUMNS, _no_account_secrets, _validate_binding, _validate_network

STATE = Path("/var/lib/impo-ls26/state")
CONFIG = Path("/etc/impo-ls26/device.json")
MARKER = Path("/etc/impo-ls26/activation-approved")
APPROVED = "source-stopped-and-state-verified"


class StartupError(ValueError):
    pass


def _private_tree(root, uid):
    """Hold no-follow descriptors until every entry has passed ownership checks."""
    descriptors = []
    directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    try:
        def visit(fd):
            descriptors.append((fd, True))
            if os.fstat(fd).st_uid != uid:
                raise StartupError("state_owner_mismatch")
            for name in os.listdir(fd):
                if len(descriptors) >= 1024:
                    raise StartupError("state_entry_limit")
                info = os.stat(name, dir_fd=fd, follow_symlinks=False)
                if stat.S_ISDIR(info.st_mode):
                    visit(os.open(name, directory_flags, dir_fd=fd))
                elif stat.S_ISREG(info.st_mode) and info.st_nlink == 1:
                    child = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
                    descriptors.append((child, False))
                    checked = os.fstat(child)
                    if (not stat.S_ISREG(checked.st_mode) or checked.st_nlink != 1 or
                            checked.st_uid != uid or checked.st_ino != info.st_ino or
                            checked.st_dev != info.st_dev):
                        raise StartupError("unsafe_state_file")
                else:
                    raise StartupError("unsafe_state_entry")

        visit(os.open(root, directory_flags))
        # No permission changes are made until the whole tree is validated.
        for fd, directory in descriptors:
            os.fchmod(fd, 0o700 if directory else 0o600)
    finally:
        for fd, _ in reversed(descriptors):
            os.close(fd)


def prepare(config=CONFIG, state=STATE, marker=MARKER, *, uid=None):
    """Validate an already migrated single identity; never create missing state."""
    uid = os.geteuid() if uid is None else uid
    if marker.read_text().strip() != APPROVED:
        raise StartupError("activation_not_approved")
    data = json.loads(config.read_text())
    devices = data.get("devices", [])
    if (data.get("version") != 1 or data.get("state_dir") != str(state) or
            len(devices) != 1 or devices[0].get("id") != "arcs-mini" or
            devices[0].get("route") != "lifelike_network" or devices[0].get("enabled") is not True):
        raise StartupError("single_network_device_required")
    allowed = {"arcs-mini", "operations.sqlite3", "operations.sqlite3-wal", "operations.sqlite3-shm"}
    if not set(os.listdir(state)) <= allowed:
        raise StartupError("unexpected_state_scope")
    _private_tree(state, uid)
    device = devices[0]
    directory = state / "arcs-mini"
    stable = json.loads((directory / "identity.json").read_text())
    pairing = json.loads((directory / "pairing.json").read_text())
    _validate_binding(stable, pairing, device)
    journal = state / "operations.sqlite3"
    # mode=ro prevents an empty volume from becoming a new operation history.
    with closing(sqlite3.connect(journal.as_uri() + "?mode=ro", uri=True, timeout=1)) as db:
        if db.execute("PRAGMA quick_check").fetchone() != ("ok",):
            raise StartupError("state_database_corrupt")
        tables = {row[0] for row in db.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")}
        if tables != {"operations"} or tuple(row[1] for row in db.execute("PRAGMA table_info(operations)")) != OP_COLUMNS:
            raise StartupError("state_database_schema_mismatch")
        count = db.execute("SELECT COUNT(*) FROM operations WHERE source IS NOT ? OR target IS NOT ? OR physical_device_id IS NOT ?",
                           (device["id"], device["id"], device["physical_device_id"])).fetchone()[0]
        if count:
            raise StartupError("state_database_scope_mismatch")
        for parameters, evidence in db.execute("SELECT parameters_summary,evidence FROM operations"):
            _no_account_secrets([json.loads(parameters), json.loads(evidence)])
    side = directory / "network-operations.sqlite3"
    if side.exists():
        scope = {key: device.get("service", {}).get(key) for key in
                 ("user_id", "tenant_id", "product_id", "device_id", "robot_device_id")}
        if not all(isinstance(value, str) and value for value in scope.values()):
            raise StartupError("network_history_scope_missing")
        _validate_network(side, stable, scope)
    elif any((directory / (side.name + suffix)).exists() for suffix in ("-wal", "-shm")):
        raise StartupError("network_history_main_missing")


def main():
    if sys.argv[1:] != ["--config", str(CONFIG), "run", "arcs-mini"] or os.geteuid() != 10001:
        print("container_start_refused: fixed_nonroot_command_required", file=sys.stderr)
        return 1
    os.umask(0o077)
    try:
        prepare()
    except Exception:
        # No config, token, raw SQL exception or private file contents in logs.
        print("container_start_refused: activation_state_or_permissions_invalid", file=sys.stderr)
        return 1
    os.execv(sys.executable, [sys.executable, "-m", "impo_devices", *sys.argv[1:]])


if __name__ == "__main__":
    raise SystemExit(main())
