#!/usr/bin/env python3
"""Install the complete cellular variant into a clean pinned SDK checkout.

Refuses unknown local changes. No device, account or network access.
"""
import argparse
from pathlib import Path
import subprocess

PIN = "f554294432dc0af7c5aadbbfa916e5b212f5503c"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sdk", type=Path, required=True)
    args = parser.parse_args()
    sdk = args.sdk.resolve()
    here = Path(__file__).resolve().parent
    head = subprocess.check_output(["git", "-C", str(sdk), "rev-parse", "HEAD"], text=True).strip()
    if head != PIN:
        raise SystemExit("SDK commit differs; use a separate checkout at the pinned commit")
    patch = here / "integration.patch"
    check = subprocess.run(["git", "-C", str(sdk), "apply", "--check", str(patch)], capture_output=True)
    if check.returncode:
        reverse = subprocess.run(["git", "-C", str(sdk), "apply", "--reverse", "--check", str(patch)], capture_output=True)
        if reverse.returncode:
            raise SystemExit("SDK differs from both baseline and this variant; preserve and reconcile local changes")
    lock = sdk / "esp32/dependencies.lock"
    expected_lock = (here / "dependencies.lock").read_bytes()
    if lock.exists() and lock.read_bytes() != expected_lock:
        raise SystemExit("Existing dependency lock differs; preserve it or use a clean isolated checkout")
    if not check.returncode:
        subprocess.run(["git", "-C", str(sdk), "apply", str(patch)], check=True)
    if not lock.exists():
        lock.write_bytes(expected_lock)
    print("Pinned cellular variant prepared; no device or credentials accessed")


if __name__ == "__main__":
    main()
