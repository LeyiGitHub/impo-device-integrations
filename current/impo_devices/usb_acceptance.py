"""One prepared LS26 volume decrease; execute from the real Impo computer tool.

The immutable private plan fixes target/configuration, expected volume, expiry
and durable request ID. Journal replay never dispatches again. The caller/UI
provides evidence of Impo origin; this module does not authenticate that origin.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import time
import uuid

from .authorize import save_private
from .config import ROOT, load
from .core import Controller, DeviceError, Journal, private_evidence, utc
from .ls26_usb import LS26USBProvider
from .runtime import process_lock

CONFIG = ROOT / "impo-devices.local.json"


def context(config=CONFIG):
    config = Path(config)
    _, registry, state = load(config)
    device = registry.devices.get("arcs-mini", {})
    if not device.get("enabled") or device.get("route") != "ls26_usb":
        raise DeviceError("invalid_config", "Acceptance requires the enabled, physically bound LS26 USB route")
    digest = hashlib.sha256(config.read_bytes()).hexdigest()
    return registry, state, device, digest


def validate_plan(plan, device, digest, now):
    if (not isinstance(plan, dict) or plan.get("version") != 1 or plan.get("device") != "arcs-mini" or
            plan.get("physical_device_id") != device["physical_device_id"] or plan.get("config_sha256") != digest):
        raise DeviceError("identity_conflict", "Acceptance mapping/configuration changed; no dispatch")
    before, target = plan.get("expected_volume"), plan.get("target_volume")
    if (isinstance(before, bool) or not isinstance(before, int) or
            isinstance(target, bool) or not isinstance(target, int) or not 10 <= target < before <= 100 or before-target > 5):
        raise DeviceError("invalid_parameters", "Acceptance permits only a decrease of at most five points, minimum ten")
    if not isinstance(plan.get("expires_at_epoch"), (int, float)) or not now < plan["expires_at_epoch"] <= now+1800:
        raise DeviceError("expired", "Prepared acceptance expired; no dispatch")
    if not isinstance(plan.get("request_id"), str) or not plan["request_id"].startswith("usb-accept-"):
        raise DeviceError("invalid_parameters", "Prepared stable request ID is required")


def prepare():
    registry, state, device, digest = context()
    path = state / "acceptance/ls26-volume-once.json"
    if path.exists() or path.is_symlink():
        raise DeviceError("plan_exists", "Existing acceptance plan preserved; inspect its result before preparing anything else")
    provider = LS26USBProvider(device["service"], device["physical_device_id"])
    controller = Controller(registry, Journal(state/"operations.sqlite3"), {device["id"]: provider})
    health = controller.execute(device["id"], device["id"], "device.health", {}, "accept-preflight-"+uuid.uuid4().hex, time.time()+10)
    if health["status"] != "completed":
        raise DeviceError("preflight_failed", "No successful real USB read; no acceptance plan or write")
    before = health["evidence"]["volume"]
    now = time.time()
    plan = {"version": 1, "device": device["id"], "physical_device_id": device["physical_device_id"],
            "config_sha256": digest, "expected_volume": before, "target_volume": max(10, before-5),
            "request_id": "usb-accept-"+uuid.uuid4().hex, "prepared_at": utc(now), "expires_at_epoch": now+1800,
            "preflight_request_id": health["request_id"], "volume_source": "device_persistent_kv"}
    validate_plan(plan, device, digest, now)
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    with os.fdopen(os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "w") as file:
        json.dump(plan, file, indent=2)
        file.flush()
        os.fsync(file.fileno())
    return {"status": "prepared_read_only", **plan, "write_performed": False}


def execute():
    registry, state, device, digest = context()
    path = state / "acceptance/ls26-volume-once.json"
    if path.is_symlink() or not path.is_file() or path.stat().st_size > 8192:
        raise DeviceError("invalid_plan", "A private prepared acceptance plan is required")
    with process_lock(path.parent):
        plan = json.loads(path.read_text())
        journal = Journal(state/"operations.sqlite3")
        # Return an existing outcome even after plan expiry; never write twice.
        previous = journal.get(device["id"], plan.get("request_id", ""))
        if previous is not None:
            return {"status": "existing_result_not_redispatched", "setting": previous, "physical_effect": "not_observed"}
        validate_plan(plan, device, digest, time.time())
        provider = LS26USBProvider(device["service"], device["physical_device_id"], expected_volume=plan["expected_volume"])
        controller = Controller(registry, journal, {device["id"]: provider})
        setting = controller.execute(device["id"], device["id"], "speaker.set_volume", {"volume": plan["target_volume"]},
                                     plan["request_id"], min(time.time()+15, plan["expires_at_epoch"]))
        # Provider has closed its original shell. Open a NEW session and issue a
        # new getter, even for an unknown setter result. No write retry/failover.
        independent = LS26USBProvider(device["service"], device["physical_device_id"])
        reader = Controller(registry, journal, {device["id"]: independent})
        readback = reader.execute(device["id"], device["id"], "device.health", {},
                                  "accept-readback-"+uuid.uuid4().hex, time.time()+10)
        matched = readback["status"] == "completed" and readback["evidence"].get("volume") == plan["target_volume"]
        result = {"status": "device_setting_and_readback_verified" if setting["status"] == "device_received" and matched else "not_verified",
                  "request_id": plan["request_id"], "expected_volume": plan["expected_volume"], "target_volume": plan["target_volume"],
                  "setting": setting, "independent_readback": readback, "stored_value_matches": matched,
                  "physical_effect": "awaiting_user_observation", "not_retried": True,
                  "evidence_scope": "firmware_service_ack_and_device_persistent_kv_in_new_shell"}
        save_private(state / ("evidence/"+plan["request_id"]+".json"), private_evidence(result))
        return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=["prepare", "execute"])
    args = parser.parse_args()
    os.umask(0o077)
    try:
        result = prepare() if args.mode == "prepare" else execute()
        print(json.dumps(private_evidence(result), ensure_ascii=False, indent=2))
        return 0 if result["status"] in {"prepared_read_only", "device_setting_and_readback_verified", "existing_result_not_redispatched"} else 1
    except (ValueError, OSError, KeyError, TypeError) as error:
        preflight = args.mode == "prepare" or (isinstance(error, DeviceError) and error.code in {
            "invalid_plan", "identity_conflict", "invalid_parameters", "expired", "invalid_config", "already_running"})
        print(json.dumps({"status": "failed" if preflight else "unknown", "reason": getattr(error, "code", type(error).__name__),
                          "not_dispatched": True if preflight else None, "not_retried": True}))
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
