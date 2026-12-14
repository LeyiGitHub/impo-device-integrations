#!/usr/bin/env python3
"""Read-only build configuration gate. Does not authorize or perform flashing."""
import argparse
import hashlib
import json
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("build", type=Path)
    args = parser.parse_args()
    build = args.build.resolve()
    config = {}
    for line in (build / "sdkconfig").read_text().splitlines():
        if line.startswith("CONFIG_") and "=" in line:
            key, value = line.split("=", 1)
            config[key] = value
    required = {
        "CONFIG_IDF_TARGET": '"esp32s3"',
        "CONFIG_IMPO_BOARD_XINGZHI_CUBE_154_ML307": "y",
        "CONFIG_IMPO_BOARD_ID": '"xingzhi_cube_154_ml307"',
        "CONFIG_IMPO_HATCH": "y",
        "CONFIG_SPIRAM": "y", "CONFIG_SPIRAM_MODE_OCT": "y",
        "CONFIG_ESPTOOLPY_FLASHSIZE": '"16MB"',
        "CONFIG_GADGET_PRODUCT_ID": '"4ba7fbe0-0595-42fa-a61e-b60a367e26ab"',
        "CONFIG_PARTITION_TABLE_CUSTOM_FILENAME": '"partitions_impo.csv"',
        "CONFIG_PARTITION_TABLE_OFFSET": "0x10000",
    }
    errors = [key + " mismatch" for key, value in required.items() if config.get(key) != value]
    forbidden = ["CONFIG_HOMEHUB_NVS_ENCRYPTION", "CONFIG_NVS_ENCRYPTION",
                 "CONFIG_HOMEHUB_PAIRING_EFUSE_AUTH", "CONFIG_SECURE_BOOT",
                 "CONFIG_IMPO_VOICE_SAVE_NOTES",
                 "CONFIG_SECURE_BOOT_ENABLED", "CONFIG_SECURE_FLASH_ENC_ENABLED",
                 "CONFIG_HOMEHUB_OTA_ENABLED", "CONFIG_HOMEHUB_TUNNEL"]
    errors += [key + " must be off" for key in forbidden if config.get(key) not in (None, "n")]
    image = build / "impo-gadget.bin"
    if not image.is_file():
        errors.append("Target image missing")
    elif image.stat().st_size > int(4 * 1024 * 1024 * .9):
        errors.append("Less than 10 percent OTA-slot margin; review before flashing")
    if errors:
        raise SystemExit("\n".join(errors))
    print(json.dumps({"config_gate": "passed", "image": str(image),
                      "bytes": image.stat().st_size,
                      "sha256": hashlib.sha256(image.read_bytes()).hexdigest(),
                      "hardware_acceptance": "not_proven", "flash_performed": False}, indent=2))


if __name__ == "__main__":
    main()
