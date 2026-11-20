"""Explicit configuration and identities; never read the Reachy state directory."""
from __future__ import annotations

import fcntl
import json
import os
from pathlib import Path
import uuid

from .core import DeviceError, Registry, identifier

ROOT = Path(__file__).resolve().parents[1]


def load(path):
    data = json.loads(Path(path).read_text())
    if not isinstance(data, dict) or data.get("version") != 1 or not isinstance(data.get("devices"), list):
        raise DeviceError("invalid_config", "Expected version 1 and a devices array")
    registry = Registry(data["devices"])
    state_root = Path(data.get("state_dir", ".impo-devices"))
    if not state_root.is_absolute():
        state_root = Path(path).resolve().parent / state_root
    state_root = state_root.resolve()
    protected = {(ROOT / ".bridge").resolve(), (ROOT / ".gadget-state").resolve()}
    if any(p == state_root or p in state_root.parents for p in protected):
        raise DeviceError("invalid_config", "New devices cannot use existing Reachy state")
    for key in registry.devices:
        directory = (state_root / key).resolve()
        if any(p == directory or p in directory.parents for p in protected):
            raise DeviceError("invalid_config", "Device state cannot use existing Reachy directories")
    return data, registry, state_root


def identity(state_root, device):
    directory = Path(state_root) / identifier(device["id"])
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    lock_fd = os.open(directory / "identity.lock", os.O_CREAT | os.O_RDWR, 0o600)
    with os.fdopen(lock_fd, "w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        path = directory / "identity.json"
        if path.exists():
            value = json.loads(path.read_text())  # corruption is an error, not a new Gadget
            if (value.get("device_id") != device["id"] or
                    value.get("owner_ref") != device["owner_ref"] or
                    value.get("physical_device_id") != device["physical_device_id"] or
                    value.get("product_id", "") != device.get("product_id", "") or
                    (device.get("node_id") and value.get("node_id") != device["node_id"])):
                raise DeviceError("identity_conflict", "Identity mapping changed; reconcile explicitly before running")
            identifier(value.get("node_id"), "stored node id")
            return value
        value = {"device_id": device["id"], "owner_ref": device["owner_ref"],
                 "physical_device_id": device["physical_device_id"],
                 "product_id": device.get("product_id", ""),
                 "node_id": device.get("node_id") or "impo-device-" + uuid.uuid4().hex}
        identifier(value["node_id"], "node_id")
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as file:
            json.dump(value, file)
            file.flush()
            os.fsync(file.fileno())
        return value
