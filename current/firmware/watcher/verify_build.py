#!/usr/bin/env python3
"""Check the isolated Watcher build. Does not access hardware."""
import argparse
import hashlib
import json
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("build", type=Path)
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[2]
    product = json.loads((root / "firmware/watcher/SOURCES.json").read_text())["legacy_product_id"]
    config = {}
    for line in (args.build / "sdkconfig").read_text().splitlines():
        if line.startswith("CONFIG_") and "=" in line:
            k, v = line.split("=", 1)
            config[k] = v
    wanted = {
        "CONFIG_IDF_TARGET": '"esp32s3"',
        "CONFIG_IMPO_BOARD_SENSECAP_WATCHER": "y",
        "CONFIG_IMPO_BOARD_ID": '"sensecap_watcher"',
        "CONFIG_SPIRAM": "y", "CONFIG_SPIRAM_MODE_OCT": "y",
        "CONFIG_ESPTOOLPY_FLASHSIZE": '"32MB"',
        "CONFIG_PARTITION_TABLE_CUSTOM_FILENAME": '"partitions_impo.csv"',
        "CONFIG_PARTITION_TABLE_OFFSET": "0x10000",
        "CONFIG_IMPO_CJK_FONT": "y", "CONFIG_IMPO_PTT_MAX_SECONDS": "180", "CONFIG_IMPO_DISABLE_SAVED_NOTES": "y",
    }
    failures = [f"{k}: required setting not applied" for k, v in wanted.items() if config.get(k) != v]
    off = ["CONFIG_IMPO_WATCHER_CAMERA", "CONFIG_HOMEHUB_TUNNEL", "CONFIG_HOMEHUB_OTA_ENABLED",
           "CONFIG_HOMEHUB_NVS_ENCRYPTION", "CONFIG_NVS_ENCRYPTION",
           "CONFIG_HOMEHUB_PAIRING_EFUSE_AUTH", "CONFIG_SECURE_BOOT",
           "CONFIG_SECURE_BOOT_ENABLED", "CONFIG_SECURE_FLASH_ENC_ENABLED"]
    failures.extend(f"{k}: must be disabled" for k in off if config.get(k) not in (None, "n"))
    image = args.build / "impo-gadget.bin"
    if not image.is_file():
        failures.append("Application image missing")
    elif image.stat().st_size > 4 * 1024 * 1024 * .9:
        failures.append("Application has less than 10% slot margin")
    if failures:
        raise SystemExit("\n".join(failures))
    description = root / "firmware/watcher/description.json"
    embedded = args.build.parent / "components/impo/watcher_description.json"
    if embedded.read_bytes() != description.read_bytes():
        raise SystemExit("Embedded Watcher description differs from reviewed metadata")
    report = {"gate": "passed", "legacy_product_id": product, "firmware": "0.1.2",
              "identity_mode": "phone pairing + firmware self-description",
              "description_sha256": hashlib.sha256(description.read_bytes()).hexdigest(),
              "image": str(image.resolve()), "bytes": image.stat().st_size,
              "sha256": hashlib.sha256(image.read_bytes()).hexdigest(),
              "flash_performed": False, "physical_acceptance": False}
    (args.build / "watcher-build-gate.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
