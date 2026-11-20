#!/usr/bin/env python3
"""Offline checkout of the pinned SDK with an optional reference port."""
import argparse
import hashlib
from pathlib import Path
import shutil
import subprocess

BASE = "f554294432dc0af7c5aadbbfa916e5b212f5503c"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--variant", choices=["upstream", "cube-wifi", "cube-cellular"], default="upstream")
    parser.add_argument("--destination", type=Path, required=True)
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    dest = args.destination.resolve()
    if dest.exists():
        raise SystemExit("Destination already exists; choose a new path")
    bundle = root / "sdk/impo-gadget-sdk-f5542944.bundle"
    subprocess.run(["git", "clone", "--no-checkout", str(bundle), str(dest)], check=True)
    subprocess.run(["git", "-C", str(dest), "checkout", "--detach", BASE], check=True)
    actual = subprocess.check_output(["git", "-C", str(dest), "rev-parse", "HEAD"], text=True).strip()
    if actual != BASE:
        raise SystemExit("SDK revision mismatch")
    if args.variant != "upstream":
        overlay = root / "esp32/patches" / args.variant
        patch = overlay / "changes.patch"
        subprocess.run(["git", "-C", str(dest), "apply", "--check", str(patch)], check=True)
        subprocess.run(["git", "-C", str(dest), "apply", str(patch)], check=True)
        extra = overlay / "new-files"
        if extra.exists():
            for src in extra.rglob("*"):
                if src.is_file():
                    target = dest / src.relative_to(extra)
                    if target.exists() and target.read_bytes() != src.read_bytes():
                        raise SystemExit("Overlay file conflicts: " + str(target))
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copy2(src, target)
        lock = root / "bridge/firmware/xiaozhi/dependencies.lock"
        if lock.exists():
            shutil.copy2(lock, dest / "esp32/dependencies.lock")
    print("SDK ready at " + str(dest) + "; no hardware was accessed.")


if __name__ == "__main__":
    main()
