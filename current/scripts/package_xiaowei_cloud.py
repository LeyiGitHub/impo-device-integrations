#!/usr/bin/env python3
"""Create a source-only Linux build context; never copy local device state."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil


def package(destination):
    root = Path(__file__).resolve().parents[1]
    destination = Path(destination).resolve()
    destination.mkdir(mode=0o700, parents=True, exist_ok=False)
    files = list((root / "impo_devices").glob("*.py"))
    sdk = root / "vendor/impo_gadget_sdk/linux/src/impogadget"
    files += [p for p in sdk.rglob("*") if p.is_file() and "__pycache__" not in p.parts
              and p.suffix in {".py", ".service"}]
    files += list((root / "vendor/xiaoweisoul").glob("*.py"))
    files += [root / "vendor/xiaoweisoul/SOURCES.json"]
    for source in files:
        if source.is_symlink():
            raise ValueError("Build source must not be a symlink")
        target = destination / source.relative_to(root)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(source, target)
    shutil.copy2(root / "deploy/Dockerfile.xiaowei-network", destination / "Dockerfile")
    shutil.copy2(root / "requirements-impo.txt", destination / "requirements.txt")
    hashes = {str(p.relative_to(destination)): hashlib.sha256(p.read_bytes()).hexdigest()
              for p in sorted(destination.rglob("*")) if p.is_file()}
    (destination / "SOURCES.json").write_text(json.dumps(hashes, indent=2) + "\n")
    return hashes


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("destination")
    args = parser.parse_args()
    print(json.dumps({"source_files": len(package(args.destination)), "private_state_included": False}))
