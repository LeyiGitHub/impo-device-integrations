#!/usr/bin/env python3
"""Produce a credential-free build context for the dedicated Xiaoxin service."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil


def package(destination, *, asr_assets=None, asr_wheels=None):
    root = Path(__file__).resolve().parents[1]
    destination = Path(destination).resolve()
    destination.mkdir(mode=0o700, parents=True, exist_ok=False)
    sources = list((root / "impo_devices").glob("*.py"))
    sources += [p for p in (root / "vendor/impo_gadget_sdk/linux/src/impogadget").rglob("*.py")]
    sources += [root / name for name in ("reachy_impo_voice.py", "requirements-impo.txt", "requirements-xiaoxin.txt")]
    for source in sources:
        if source.is_symlink():
            raise ValueError("symlink_in_build_context")
        target = destination / source.relative_to(root)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(source, target)
    if bool(asr_assets) != bool(asr_wheels):
        raise ValueError("model_and_wheels_required_together")
    dockerfile = "Dockerfile.xiaoxin"
    if asr_assets:
        dockerfile = "Dockerfile.xiaoxin-auto"
        pinned = {"model.int8.onnx": "c71f0ce00bec95b07744e116345e33d8cbbe08cef896382cf907bf4b51a2cd51",
                  "tokens.txt": "REPLACE_WITH_PRIVATE_CREDENTIAL"}
        for name in ("model.int8.onnx", "tokens.txt", "LICENSE", "zh.wav"):
            source = Path(asr_assets) / name
            if source.is_symlink() or not source.is_file():
                raise ValueError("invalid_ASR_asset")
            if name in pinned and hashlib.sha256(source.read_bytes()).hexdigest() != pinned[name]:
                raise ValueError("ASR_asset_hash_mismatch")
            target = destination / "asr-model" / name
            target.parent.mkdir(exist_ok=True)
            shutil.copy2(source, target)
        wheels = list(Path(asr_wheels).glob("*.whl"))
        if not wheels:
            raise ValueError("ASR_wheels_missing")
        (destination / "asr-wheels").mkdir()
        for source in wheels:
            if source.is_symlink():
                raise ValueError("symlink_in_ASR_wheels")
            shutil.copy2(source, destination / "asr-wheels" / source.name)
    shutil.copy2(root / "deploy" / dockerfile, destination / "Dockerfile")
    hashes = {str(p.relative_to(destination)): hashlib.sha256(p.read_bytes()).hexdigest()
              for p in sorted(destination.rglob("*")) if p.is_file()}
    (destination / "SOURCES.json").write_text(json.dumps(hashes, indent=2) + "\n")
    return hashes


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("destination")
    parser.add_argument("--asr-assets")
    parser.add_argument("--asr-wheels")
    args = parser.parse_args()
    print(json.dumps({"source_files": len(package(args.destination, asr_assets=args.asr_assets, asr_wheels=args.asr_wheels)), "private_state_included": False}))
