"""Offline, single-device export preparation. Never stops or starts a service.

A released local flock plus an operator attestation is NOT a cross-host lease.
The operator must disable the old service and prove its processes/connections
have exited before transfer, and must reverse that procedure before rollback.
"""
from __future__ import annotations

import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import fcntl
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import sqlite3
import stat
import sys
import time

from .config import load
from .core import Journal, identifier
from .turns import TurnReducer, TurnError

SDK_COMMIT = "f554294432dc0af7c5aadbbfa916e5b212f5503c"
PAIRING_SKILL_COMMIT = "8577fb75388273fe3b954f8933923efce7737912"
OP_COLUMNS = ("source", "request_id", "fingerprint", "target", "physical_device_id", "command",
              "parameters_summary", "requested_at", "deadline", "status", "evidence", "updated_at")
IDENTITY_KEYS = {"device_id", "owner_ref", "physical_device_id", "product_id", "node_id"}
PAIRING_KEYS = {"access_token", "refresh_token", "token_type", "api_url_v2", "noise_host",
                "access_token_saved_at", "node_id", "display_name"}
EXCLUDED = {"identity.lock", "run.lock", "link-state.json", "account-pairing-request.json",
            "enrollment.json", "chat-probe-plan.json"}
NETWORK_COLUMNS = ("action_id", "request_id", "invoke_id", "phase", "owner_ref", "physical_device_id",
                   "source_node_id", "user_id", "tenant_id", "product_id", "device_id", "robot_device_id",
                   "command", "parameters_json", "body_json", "body_sha256", "status", "result_json", "updated_at")
NETWORK_SCHEMA = """CREATE TABLE network_operations (
    action_id TEXT PRIMARY KEY, request_id TEXT NOT NULL, invoke_id TEXT NOT NULL,
    phase TEXT NOT NULL, owner_ref TEXT NOT NULL, physical_device_id TEXT NOT NULL,
    source_node_id TEXT NOT NULL, user_id TEXT NOT NULL, tenant_id TEXT NOT NULL,
    product_id TEXT NOT NULL, device_id TEXT NOT NULL, robot_device_id TEXT NOT NULL,
    command TEXT NOT NULL, parameters_json TEXT NOT NULL, body_json TEXT NOT NULL,
    body_sha256 TEXT NOT NULL, status TEXT NOT NULL, result_json TEXT NOT NULL, updated_at REAL NOT NULL,
    UNIQUE(invoke_id, phase))"""
TURN_STATUSES = {"awaiting_ack", "accepted", "closed", "cancelled", "timed_out"}


class MigrationError(ValueError):
    """Safe error: no private path, response, identifier or credential interpolation."""


def _fail(message):
    raise MigrationError(message)


def _path(value):
    path = Path(value).absolute()
    if ".." in path.parts or any(p.is_symlink() for p in (path, *path.parents)):
        _fail("Paths must not contain traversal or symbolic links; use their resolved absolute paths")
    return path


def _regular(path, *, private=False):
    try:
        info = path.lstat()
    except OSError:
        _fail("A required state file is missing or inaccessible")
    if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
        _fail("State files must be regular files without hard links")
    if private and info.st_mode & 0o077:
        _fail("Private state permissions must be 0600")
    return info


def _json(path, *, private=True):
    info = _regular(path, private=private)
    if info.st_size > 16 * 1024 * 1024:
        _fail("State JSON exceeds its size limit")
    try:
        value = json.loads(path.read_text(encoding="utf-8"))
    except (ValueError, OSError, UnicodeError):
        _fail("State JSON is invalid; it must not be silently omitted or recreated")
    if not isinstance(value, dict):
        _fail("State JSON must be an object")
    return value


def _write(path, value):
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0), 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as output:
        json.dump(value, output, sort_keys=True, indent=2, allow_nan=False)
        output.write("\n")
        output.flush()
        os.fsync(output.fileno())


def _no_account_secrets(value):
    forbidden = {"developer_key", "account_key", "api_key", "access_token", "refresh_token",
                 "authorization", "cookie", "debug_token", "bearer_token"}
    if isinstance(value, dict):
        if any(str(key).lower() in forbidden for key in value):
            _fail("Non-device credential fields are not allowed in migrated history")
        for item in value.values():
            _no_account_secrets(item)
    elif isinstance(value, list):
        for item in value:
            _no_account_secrets(item)
    elif isinstance(value, str) and "impo_dev_" in value:
        _fail("Account developer-key material must not be transferred with device state")


def _validate_binding(stable, pairing, device):
    _no_account_secrets(stable)
    if set(stable) != IDENTITY_KEYS or set(pairing) != PAIRING_KEYS:
        _fail("Identity or pairing schema changed; review the migration whitelist first")
    for key in IDENTITY_KEYS:
        if not isinstance(stable[key], str) or not stable[key] or len(stable[key]) > 256:
            _fail("Identity contains an invalid mapping")
    expected = {"device_id": device["id"], "owner_ref": device["owner_ref"],
                "physical_device_id": device["physical_device_id"], "product_id": device["product_id"]}
    if any(stable[k] != value for k, value in expected.items()) or (device.get("node_id") and device["node_id"] != stable["node_id"]):
        _fail("Configuration and stored single-device identity do not match")
    if pairing.get("node_id") != stable["node_id"] or pairing.get("token_type") != "device":
        _fail("Pairing must belong to the existing single-device node")
    for key in ("access_token", "refresh_token", "api_url_v2", "noise_host", "display_name"):
        if not isinstance(pairing[key], str) or not pairing[key] or len(pairing[key]) > 8192:
            _fail("Pairing contains invalid device credentials or endpoint metadata")
    if any("impo_dev_" in pairing[key] for key in ("access_token", "refresh_token")):
        _fail("An account developer key cannot be used as a single-device credential")
    # Reuse the validated official device-credential response parser, without I/O.
    from .authorize import _pairing
    try:
        _pairing({"pairing": pairing}, stable["node_id"], pairing["display_name"], time.time())
    except ValueError:
        _fail("Pairing validation failed; no new pairing was attempted")


@contextmanager
def _stopped_lock(directory):
    path = directory / "run.lock"  # runtime.process_lock uses exactly this file.
    _regular(path)
    fd = os.open(path, os.O_RDWR | getattr(os, "O_NOFOLLOW", 0))
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            _fail("Source adapter still holds its process lock; stop and disable it before export")
        yield
    finally:
        os.close(fd)


@contextmanager
def _snapshot(path):
    """SQLite backup API captures committed WAL pages; never naked-copy DB/WAL."""
    _regular(path)
    source = target = None
    try:
        source = sqlite3.connect(path.as_uri() + "?mode=ro", uri=True, timeout=1)
        target = sqlite3.connect(":memory:")
        end = time.monotonic() + 15
        def progress(status, remaining, total):
            if time.monotonic() > end:
                _fail("SQLite snapshot did not complete within the bounded preparation window")
        source.backup(target, pages=128, progress=progress, sleep=.05)
        if target.execute("PRAGMA integrity_check").fetchone()[0] != "ok":
            _fail("SQLite snapshot integrity check failed")
        yield target
    except sqlite3.Error:
        _fail("SQLite snapshot or schema validation failed")
    finally:
        if target is not None:
            target.close()
        if source is not None:
            source.close()


def _operations(snapshot, device_id, physical_id, destination):
    tables = {r[0] for r in snapshot.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")}
    if tables != {"operations"} or tuple(r[1] for r in snapshot.execute("PRAGMA table_info(operations)")) != OP_COLUMNS:
        _fail("Shared operation schema changed; review all durable tables before migrating")
    cross = snapshot.execute("SELECT COUNT(*) FROM operations WHERE (source=? OR target=?) AND NOT(source=? AND target=?)",
                             (device_id, device_id, device_id, device_id)).fetchone()[0]
    if cross:
        _fail("Cross-device operation history needs explicit scope reconciliation before single-device export")
    rows = snapshot.execute("SELECT * FROM operations WHERE source=? AND target=? ORDER BY requested_at,request_id",
                            (device_id, device_id)).fetchall()
    if any(row[4] != physical_id for row in rows):
        _fail("Operation history contains a conflicting physical-device mapping")
    for row in rows:
        try:
            _no_account_secrets(json.loads(row[6]))
            _no_account_secrets(json.loads(row[10]))
        except (ValueError, TypeError):
            _fail("Operation history contains invalid JSON or credential material")
    journal = Journal(destination)
    target = journal.connect()
    try:
        with target:
            target.executemany("INSERT INTO operations VALUES (?,?,?,?,?,?,?,?,?,?,?,?)", rows)
    finally:
        target.close()
    counts = {}
    for row in rows:
        counts[row[9]] = counts.get(row[9], 0) + 1
    return {"rows": len(rows), "statuses": counts, "scope": "source_and_target_are_selected_device"}


def _turn(path, stable):
    value = _json(path)
    scope = value.get("scope")
    if (not isinstance(scope, dict) or set(scope) != {"account_ref", "node_id", "session_id"} or
            scope.get("account_ref") != stable["owner_ref"] or scope.get("node_id") != stable["node_id"]):
        _fail("Turn state is outside the selected account/node scope")
    try:
        reducer = TurnReducer(**scope, state_path=path)
    except (TurnError, TypeError):
        _fail("Turn state schema is invalid")
    if set(value) != {"version", "scope", "active", "requests", "parents", "emitted", "pending"}:
        _fail("Turn state schema changed; review persistent cancellation and dedup first")
    requests = value["requests"]
    if any(not isinstance(status, str) or status not in TURN_STATUSES for status in requests.values()):
        _fail("Turn state has an unknown lifecycle status")
    if any(owner not in requests for owner in (*value["parents"].values(), *value["emitted"].values())):
        _fail("Turn deduplication or parent tombstones have missing request owners")
    active = value.get("active")
    if active is not None and (not isinstance(active, dict) or active.get("request_id") not in requests or
                               active.get("status") != requests[active["request_id"]]):
        _fail("Active turn does not match durable request history")
    # Quarantine only the exported copy; never mutate original state or claim remote cancellation.
    reducer.path = None
    cancelled = 0
    if active and active["status"] in {"awaiting_ack", "accepted"}:
        reducer.cancel(active["request_id"])
        cancelled = 1
    reducer.state["pending"] = {}  # no old reply text is eligible for migration playback
    _no_account_secrets(reducer.state)
    return reducer.state, {"requests": len(requests), "emitted": len(value["emitted"]),
                           "locally_quarantined_active_turns": cancelled, "remote_cancellation": "unconfirmed"}


def _files(bundle):
    result = {}
    for path in sorted(bundle.rglob("*")):
        relative = path.relative_to(bundle).as_posix()
        if path.is_symlink():
            _fail("Bundle must not contain symbolic links")
        if path.is_dir():
            if path.stat().st_mode & 0o777 != 0o700:
                _fail("Bundle directories must have mode 0700")
            continue
        info = _regular(path, private=True)
        if info.st_mode & 0o777 != 0o600:
            _fail("Bundle files must have mode 0600")
        if relative != "manifest.json":
            result[relative] = {"bytes": info.st_size, "sha256": hashlib.sha256(path.read_bytes()).hexdigest(), "mode": "0600"}
    return result


def export_device(config_path, device_id, destination, *, source_stopped=False):
    """Create a NEW private bundle. Caller must prove cross-host stop separately."""
    if source_stopped is not True:
        _fail("Export requires an explicit assertion that source/autostart are stopped and connections exited")
    config_path, destination = _path(config_path), _path(destination)
    data, registry, state_root = load(config_path)
    device = registry.devices.get(device_id)
    if not device or not device.get("enabled") or device.get("route") not in {"ls26_usb", "lifelike_network"}:
        _fail("Select the explicitly enabled single LS26 USB or network device")
    directory = _path(state_root / device_id)
    if destination.exists() or not destination.parent.is_dir() or destination.parent.stat().st_mode & 0o077:
        _fail("Destination must not exist and its private parent directory must already exist")
    if state_root == destination or state_root in destination.parents or destination in state_root.parents:
        _fail("Bundle destination must be outside live source state")
    with _stopped_lock(directory):
        stable, pairing = _json(directory / "identity.json"), _json(directory / "pairing.json")
        _validate_binding(stable, pairing, device)
        turns = {}
        side = None
        side_aux = False
        for path in sorted(directory.iterdir()):
            if path.name in {"identity.json", "pairing.json"} or path.name in EXCLUDED or ".log" in path.name or path.suffix in {".tmp", ".pid", ".sock"}:
                continue
            if path.name == "network-operations.sqlite3":
                side = path
                continue
            if path.name in {"network-operations.sqlite3-wal", "network-operations.sqlite3-shm"}:
                side_aux = True
                continue  # backup API includes committed WAL; transient files are never copied
            if path.suffix != ".json" or path.is_symlink() or not path.is_file():
                _fail("Unrecognized device state must be reviewed instead of silently omitted")
            turns[path.name] = _turn(path, stable)
        if side_aux and side is None:
            _fail("Network ledger has transient WAL state but no main database; reconcile it before migration")
        # Validate and snapshot before making a destination. Other devices may
        # write the shared DB, but this selected node's service lock stays held.
        with _snapshot(state_root / "operations.sqlite3") as snapshot:
            destination.mkdir(mode=0o700)  # exclusive reservation; no overwrite even on races
            state = destination / "state"
            state.mkdir(mode=0o700)
            target = state / device_id
            target.mkdir(mode=0o700)
            _write(target / "identity.json", stable)
            _write(target / "pairing.json", pairing)
            operations = _operations(snapshot, device_id, stable["physical_device_id"], state / "operations.sqlite3")
            turn_stats = {}
            for name, (value, stats) in turns.items():
                _write(target / name, value)
                turn_stats[name] = stats
            expected_cloud = None
            if device["route"] == "lifelike_network":
                expected_cloud = {k: device.get("service", {}).get(k) for k in
                                  ("user_id", "tenant_id", "product_id", "device_id", "robot_device_id")}
                if not all(isinstance(value, str) and value for value in expected_cloud.values()):
                    _fail("Network source configuration must retain its verified canonical cloud mapping")
            if side is not None:
                _export_network(side, target / side.name, stable, expected_cloud)
            mapping = {k: device[k] for k in ("id", "owner_ref", "physical_device_id", "product_id")}
            mapping.update(node_id=stable["node_id"], aliases=device.get("aliases", []),
                           display_name=device.get("display_name", device_id), source_route=device["route"],
                           source_commands=device.get("commands", []), allowed_targets=[], network_scope=expected_cloud)
            _no_account_secrets(mapping)
            _write(destination / "device-map.json", mapping)
            manifest = {"format": "impo-single-ls26-state-v1", "created_at": datetime.now(timezone.utc).isoformat(),
                        "scope": {k: stable[k] for k in sorted(IDENTITY_KEYS)},
                        "source_stop": {"operator_asserted": True, "local_process_lock_held_during_export": True,
                                        "cross_host_fencing": "not_provided"},
                        "operations": operations, "turn_states": turn_stats,
                        "network_operation_ledger": side is not None,
                        "excluded": ["account_developer_key", "account_pairing_setup", "other_devices", "Reachy", "Home_Assistant",
                                     "logs", "process_locks", "sockets", "active_connections", "pending_reply_text", "macOS_venv"],
                        "sdk_commit": SDK_COMMIT, "pairing_skill_commit": PAIRING_SKILL_COMMIT,
                        "files": _files(destination)}
            _write(destination / "manifest.json", manifest)  # completeness marker, written last
    return verify_bundle(destination)


def _network_rows(snapshot, stable, expected_cloud=None):
    from .lifelike_network import SCOPES, validate_saved_row
    tables = {r[0] for r in snapshot.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")}
    if tables != {"network_operations"} or tuple(r[1] for r in snapshot.execute("PRAGMA table_info(network_operations)")) != NETWORK_COLUMNS:
        _fail("Network operation schema changed; review all durable ActionID relationships before migration")
    rows = snapshot.execute("SELECT * FROM network_operations ORDER BY action_id").fetchall()
    cloud = None
    for values in rows:
        row = dict(zip(NETWORK_COLUMNS, values))
        if (row["owner_ref"] != stable["owner_ref"] or row["physical_device_id"] != stable["physical_device_id"] or
                row["source_node_id"] != stable["node_id"]):
            _fail("Network operation history is outside this device owner/physical/node scope")
        row_cloud = {key: row[key] for key in SCOPES if key != "source_node_id"}
        if (expected_cloud is not None and row_cloud != expected_cloud) or (cloud is not None and cloud != row_cloud):
            _fail("Network operation history contains a different canonical cloud mapping")
        cloud = row_cloud
        try:
            params, body, result = validate_saved_row(row)
            _no_account_secrets([params, body, result])
        except (ValueError, TypeError, KeyError, IndexError):
            _fail("Network operation correlation or JSON is invalid")
    return rows


def _export_network(source, destination, stable, expected_cloud=None):
    with _snapshot(source) as snapshot:
        rows = _network_rows(snapshot, stable, expected_cloud)
    fd = os.open(destination, os.O_CREAT | os.O_EXCL | os.O_RDWR, 0o600)
    os.close(fd)
    target = sqlite3.connect(destination)
    try:
        with target:
            target.execute(NETWORK_SCHEMA)
            target.executemany("INSERT INTO network_operations VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)", rows)
    finally:
        target.close()


def verify_bundle(bundle):
    """Read-only digest/scope validation. A digest is not an authenticity signature."""
    bundle = _path(bundle)
    if not bundle.is_dir() or bundle.stat().st_mode & 0o777 != 0o700:
        _fail("Bundle root must be a private 0700 directory")
    manifest = _json(bundle / "manifest.json")
    if manifest.get("format") != "impo-single-ls26-state-v1" or manifest.get("files") != _files(bundle):
        _fail("Bundle is incomplete, altered, or contains unexpected files")
    scope = manifest.get("scope", {})
    if set(scope) != IDENTITY_KEYS or not isinstance(scope.get("device_id"), str) or not re.fullmatch(r"[a-z][a-z0-9_-]{0,63}", scope["device_id"]):
        _fail("Bundle scope is invalid")
    target = bundle / "state" / scope["device_id"]
    expected_dirs = {"state", "state/" + scope["device_id"]}
    if {p.relative_to(bundle).as_posix() for p in bundle.rglob("*") if p.is_dir()} != expected_dirs:
        _fail("Bundle directories are outside the declared device scope")
    stable, pairing = _json(target / "identity.json"), _json(target / "pairing.json")
    mapping = _json(bundle / "device-map.json")
    if stable != scope:
        _fail("Bundle identity and manifest scope do not match")
    _validate_binding(stable, pairing, mapping)
    allowed = {"device-map.json", "state/operations.sqlite3", "state/" + scope["device_id"] + "/identity.json",
               "state/" + scope["device_id"] + "/pairing.json"}
    for name in manifest.get("turn_states", {}):
        if PurePosixPath(name).name != name or not name.endswith(".json"):
            _fail("Turn filename is outside the allowed device directory")
        relative = "state/" + scope["device_id"] + "/" + name
        allowed.add(relative)
        value, stats = _turn(target / name, stable)
        if value != _json(target / name):
            _fail("Exported turn must be closed/quarantined and contain no pending reply text")
    if manifest.get("network_operation_ledger"):
        allowed.add("state/" + scope["device_id"] + "/network-operations.sqlite3")
        _validate_network(target / "network-operations.sqlite3", stable, mapping.get("network_scope"))
    if set(manifest["files"]) != allowed:
        _fail("Bundle contains files outside its declared single-device scope")
    with _snapshot(bundle / "state" / "operations.sqlite3") as snapshot:
        tables = {r[0] for r in snapshot.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")}
        if tables != {"operations"} or tuple(r[1] for r in snapshot.execute("PRAGMA table_info(operations)")) != OP_COLUMNS:
            _fail("Exported operation schema is invalid")
        invalid = snapshot.execute("SELECT COUNT(*) FROM operations WHERE source!=? OR target!=? OR physical_device_id!=?",
                                   (scope["device_id"], scope["device_id"], scope["physical_device_id"])).fetchone()[0]
        if invalid or snapshot.execute("SELECT COUNT(*) FROM operations").fetchone()[0] != manifest["operations"]["rows"]:
            _fail("Exported operations are outside the declared device scope")
        for summary, evidence in snapshot.execute("SELECT parameters_summary,evidence FROM operations"):
            try:
                _no_account_secrets([json.loads(summary), json.loads(evidence)])
            except (ValueError, TypeError):
                _fail("Exported operation evidence contains invalid JSON or credential material")
    return {"status": "verified_offline_bundle", "file_count": len(manifest["files"]),
            "manifest_sha256": hashlib.sha256((bundle / "manifest.json").read_bytes()).hexdigest(),
            "cross_host_fencing": "not_provided", "runtime_started": False}


def _validate_network(path, stable, expected_cloud=None):
    with _snapshot(path) as snapshot:
        _network_rows(snapshot, stable, expected_cloud)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="mode", required=True)
    export = sub.add_parser("export")
    export.add_argument("--config", required=True)
    export.add_argument("--device", required=True)
    export.add_argument("--destination", required=True)
    export.add_argument("--source-stopped", action="store_true", required=True,
                        help="Operator asserts old service/autostart stopped and connections exited; not a cross-host lease")
    verify = sub.add_parser("verify")
    verify.add_argument("--bundle", required=True)
    args = parser.parse_args(argv)
    os.umask(0o077)
    try:
        result = (export_device(args.config, args.device, args.destination, source_stopped=args.source_stopped)
                  if args.mode == "export" else verify_bundle(args.bundle))
        print(json.dumps(result, sort_keys=True))
        return 0
    except MigrationError as error:
        print("Migration preparation failed: " + str(error), file=sys.stderr)
        return 1
    except (ValueError, OSError, sqlite3.Error, KeyError, TypeError):
        # Error data can include paths or token contents; do not print it.
        print("Migration preparation failed; inspect configuration, stop assertion, local lock, schema and private permissions", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
