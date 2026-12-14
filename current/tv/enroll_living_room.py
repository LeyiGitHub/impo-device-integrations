"""Issue a dedicated pairing only after checking the authorized OnePlus 8 over ADB."""
import argparse
import json
import subprocess
import uuid

from impo_devices.account_pairing import pair_account
from impo_devices.authorize import save_private
from tv.prepare_living_room import ROOT, STATE, call


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--adb", required=True)
    parser.add_argument("--serial", required=True)
    args = parser.parse_args()
    def prop(name):
        return subprocess.check_output([args.adb, "-s", args.serial, "shell", "getprop", name],
                                       text=True).strip()
    observed = {"manufacturer": prop("ro.product.manufacturer"), "model": prop("ro.product.model"),
                "device": prop("ro.product.device"), "android": prop("ro.build.version.release"),
                "physical_device_id": prop("ro.serialno")}
    if (observed["manufacturer"].lower() != "oneplus" or observed["device"] != "OnePlus8" or
            observed["android"] != "13" or not observed["physical_device_id"]):
        raise RuntimeError("ADB device is not the verified OnePlus 8 Android 13 host")
    prepared = json.loads((STATE / "prepared.json").read_text())
    identity_path = STATE / "identity.json"
    if identity_path.exists():
        identity = json.loads(identity_path.read_text())
        if (identity["physical_device_id"] != observed["physical_device_id"] or
                identity["product_id"] != prepared["product_id"]):
            raise RuntimeError("Existing enrollment belongs to another device or product")
    else:
        identity = {**observed, "product_id": prepared["product_id"],
                    "node_id": "impo-oneplus-tv-" + uuid.uuid4().hex}
        save_private(identity_path, identity)
    if not (STATE / "pairing.json").exists():
        key = json.loads((ROOT / ".impo-devices/ls26-developer-key.json").read_text())["token"]
        def pairing_call(api, path, token, body):
            return 200, call("POST", path, body), 10
        pair_account(key=key, name="客厅电视", stable=identity, state_dir=STATE, call=pairing_call)
    prepared.update(paired=True, node_id=identity["node_id"],
                    physical_device_id=identity["physical_device_id"])
    save_private(STATE / "prepared.json", prepared)
    print(json.dumps({"paired": True, "node_id": identity["node_id"], **observed}))


if __name__ == "__main__":
    main()
