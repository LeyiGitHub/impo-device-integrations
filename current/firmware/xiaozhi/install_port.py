#!/usr/bin/env python3
"""Apply this board port to an isolated checkout of the pinned official SDK.

No device access, credentials, IDF downloads, flash or eFuse operations.
"""
import argparse
from pathlib import Path
import subprocess

COMMIT = "f554294432dc0af7c5aadbbfa916e5b212f5503c"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sdk", type=Path, required=True)
    args = parser.parse_args()
    sdk = args.sdk.resolve()
    here = Path(__file__).resolve().parent
    head = subprocess.check_output(["git", "-C", str(sdk), "rev-parse", "HEAD"], text=True).strip()
    if head != COMMIT:
        raise SystemExit("SDK commit mismatch; use the pinned isolated checkout")
    patch = here / "integration.patch"
    check = subprocess.run(["git", "-C", str(sdk), "apply", "--check", str(patch)], capture_output=True)
    if check.returncode:
        reverse = subprocess.run(["git", "-C", str(sdk), "apply", "--reverse", "--check", str(patch)], capture_output=True)
        if reverse.returncode:
            raise SystemExit("SDK integration files differ; preserve those changes and reconcile manually")
    sources = {
        "cube_ws_reader.h": "esp32/main/cube_ws_reader.h",
        "cube_link_rx.h": "esp32/components/impo/cube_link_rx.h",
        "board_xingzhi_cube_154_ml307.c": "esp32/components/impo/boards/board_xingzhi_cube_154_ml307.c",
        "cube_pcm.h": "esp32/components/impo/boards/cube_pcm.h",
        "sdkconfig.impo-xingzhi-cube-154-ml307": "esp32/devices/sdkconfig.impo-xingzhi-cube-154-ml307",
        "dependencies.lock": "esp32/dependencies.lock",
    }
    for source, target in sources.items():
        dst = sdk / target
        if dst.exists() and dst.read_bytes() != (here / source).read_bytes():
            raise SystemExit(f"Existing port file differs; preserve it: {dst}")
    if not check.returncode:
        subprocess.run(["git", "-C", str(sdk), "apply", str(patch)], check=True)
    for source, target in sources.items():
        dst = sdk / target
        if not dst.exists():
            dst.write_bytes((here / source).read_bytes())
    print("Pinned board port installed. No device was accessed.")


if __name__ == "__main__":
    main()
