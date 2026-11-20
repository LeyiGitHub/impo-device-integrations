"""Operational CLI. Outputs diagnostic evidence without precise location by default."""
import argparse
import asyncio
import json
import os
from pathlib import Path
import sys
import time

from .config import identity, load
from .core import Controller, DeviceError, Journal, private_evidence
from .runtime import check_product, manifest, provider_class, providers_for, run


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", default="impo-devices.local.json")
    sub = parser.add_subparsers(dest="mode", required=True)
    sub.add_parser("doctor")
    for mode in ("init", "manifest", "run", "bind", "health"):
        child = sub.add_parser(mode)
        child.add_argument("device")
    child = sub.add_parser("result")
    child.add_argument("device")
    child.add_argument("request_id")
    child = sub.add_parser("network-result", help="Read the original Gateway operation; never submit or replay it")
    child.add_argument("device")
    child.add_argument("request_id")
    child = sub.add_parser("set-volume", help="Finite local USB volume control; no general device shell")
    child.add_argument("device")
    child.add_argument("volume", type=int)
    child.add_argument("--request-id", required=True)
    args = parser.parse_args()
    os.umask(0o077)
    try:
        data, registry, state_root = load(args.config)
        if args.mode == "doctor":
            rows = []
            for key, device in registry.devices.items():
                row = {"device": key, "enabled": device.get("enabled", False), "route": device.get("route"),
                       "physical_mapping_configured": bool(device.get("physical_device_id")),
                       "product_configured": bool(device.get("product_id")), "pairing_file_present": (state_root/key/"pairing.json").exists(),
                       "physical_online": None, "impo_connected": None}
                link = state_root/key/"link-state.json"
                if link.exists():
                    row["last_link_observation"] = json.loads(link.read_text())
                cfg = device.get("service", {})
                row["service_url_configured"] = bool(cfg.get("base_url"))
                row["service_credential_configured"] = bool(os.environ.get(cfg.get("token_env", "")))
                rows.append(row)
            print(json.dumps({"check_kind": "local_configuration_only", "devices": rows}, ensure_ascii=False, indent=2))
            return 0
        device = registry.devices.get(args.device)
        if not device:
            raise DeviceError("unknown_target", "Unknown configured device")
        if not device.get("enabled"):
            raise DeviceError("not_configured", "Configure verified physical identity, account, route and enable device first")
        if args.mode == "result":
            print(json.dumps(Journal(state_root/"operations.sqlite3").get(args.device, args.request_id), ensure_ascii=False, indent=2))
            return 0
        if args.mode in {"init", "bind"}:
            check_product(device)
            stable = identity(state_root, device)
        if args.mode == "init":
            print(json.dumps(stable, ensure_ascii=False, indent=2))
            return 0
        if args.mode == "bind":
            from .account_pairing import pair_account
            import getpass
            key = os.environ.get("IMPO_API_KEY") or getpass.getpass("Approved Impo developer API key: ")
            result = pair_account(key=key, name=device.get("display_name", device["id"]),
                                  stable=stable, state_dir=state_root/device["id"])
            print(json.dumps(result, ensure_ascii=False, indent=2))
            return 0
        if args.mode == "manifest":
            provider = provider_class(device)
            if device.get("route") == "lifelike_network" and "speaker.say" in device.get("commands", []):
                # Speech cannot be advertised from the class-level capability
                # list or an enabled flag. This performs only the protected GET
                # handshake, never an operation, pairing or manifest write.
                provider = providers_for(registry, state_root, selected={args.device})[args.device]
            print(json.dumps(manifest(device, provider), ensure_ascii=False, indent=2))
            return 0
        providers = providers_for(registry, state_root, selected={args.device},
                                  for_original_result=args.mode == "network-result", _defer_voice_for_run=args.mode == "run")
        if args.mode == "network-result":
            if device.get("route") != "lifelike_network":
                raise DeviceError("unsupported_route", "Original-operation lookup requires the network provider")
            state, evidence = providers[args.device].query_operation(args.request_id, time.time()+10)
            print(json.dumps(private_evidence({"check_kind": "read_only_original_operation_query",
                                               "status": state, "evidence": evidence,
                                               "local_controller_journal_modified": False}),
                             ensure_ascii=False, indent=2))
            return 0 if state not in {"failed", "unknown", "expired", "offline", "unsupported"} else 1
        if args.mode == "health":
            controller = Controller(registry, Journal(state_root/"operations.sqlite3"), providers)
            # Only read-only status is available here. Effects require a real Impo invocation.
            result = controller.execute(args.device, args.device, "device.health", {},
                                         "health-"+str(time.time_ns()), time.time()+10)
            print(json.dumps(private_evidence(result), ensure_ascii=False, indent=2))
            return 0 if result["status"] == "completed" else 1
        elif args.mode == "run":
            asyncio.run(run(device, registry, state_root, providers))
        elif args.mode == "set-volume":
            if device.get("route") != "ls26_usb":
                raise DeviceError("unsupported_route", "This direct command is restricted to the physically bound USB provider")
            controller = Controller(registry, Journal(state_root/"operations.sqlite3"), providers)
            result = controller.execute(args.device, args.device, "speaker.set_volume", {"volume": args.volume},
                                         args.request_id, time.time()+15)
            print(json.dumps(private_evidence(result), ensure_ascii=False, indent=2))
            return 0 if result["status"] == "device_received" else 1
        return 0
    except (ValueError, OSError, KeyError, TypeError) as error:
        # Configuration parsing errors may contain input data; display only safe errors.
        if isinstance(error, DeviceError):
            print(error.code+": "+str(error), file=sys.stderr)
        elif hasattr(error, "code"):
            print(str(error.code)+": "+str(error), file=sys.stderr)
        else:
            print("Configuration or runtime failure: "+type(error).__name__, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
