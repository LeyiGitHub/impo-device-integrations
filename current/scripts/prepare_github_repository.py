#!/usr/bin/env python3
"""Curate the verified engineering snapshot into a separate GitHub repository."""
import hashlib
import importlib.util
import json
from pathlib import Path
import re
import zipfile

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "outputs/github-20261120"
REPO = OUT / "impo-device-integrations"
ARCHIVE = ROOT / "outputs/impo-dev-delivery-20261119/IMPO-Hardware-DevKit-20261119.zip"
PREFIX = "IMPO-Hardware-DevKit-20261119/"
MAP = [
    ("01_stackchan/source/", "esp32/stackchan/source/"),
    ("02_motutu/source/", "listenai/motutu/source/"),
    ("03_impo_integration/source/", "bridge/"),
    ("04_sdks/impo-gadget-sdk/", "sdk/impo-gadget-sdk/"),
    ("04_sdks/downstream-patches/", "esp32/patches/"),
    ("05_ls26_reference/source/", "listenai/reference-source/"),
    ("05_ls26_reference/extension/", "listenai/native/"),
    ("06_containers/", "artifacts/container/"),
    ("07_firmware_images/", "artifacts/firmware/"),
    ("08_verification/", "docs/verification/archive/"),
    ("09_cloud_reference/device-gateway/", "cloud/device-gateway/"),
]
BINARY_RESOURCES = {".bin", ".elf", ".exe", ".dll", ".a", ".glb", ".pcm", ".wav", ".mp3", ".docx", ".pdf", ".bundle", ".gz"}


def sha(data):
    return hashlib.sha256(data).hexdigest()


def write(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data)


def dump(path, data):
    write(path, (json.dumps(data, ensure_ascii=False, indent=2) + "\n").encode())


def resource_reason(original):
    p = Path(original)
    if p.suffix.lower() in BINARY_RESOURCES:
        return "binary resource or large artifact; retained in release archive"
    if p.suffix.lower() == ".c" and ("/modules/lisaui/widgets/assets/" in original or "/apps-ui/assets/fonts/" in original):
        # Keep the short handwritten font adapters and descriptors in Git.
        if p.name.startswith(("lv_font_", "body_")) or "/assets/c/" in original:
            return "generated UI/font array; retained in release archive"
    return None


def main():
    REPO.mkdir(parents=True, exist_ok=True)
    rows, resources, omissions = [], [], []
    with zipfile.ZipFile(ARCHIVE) as z:
        manifest = json.loads(z.read(PREFIX + "08_verification/FILE_MANIFEST.json"))
        for row in manifest:
            original = row["path"]
            for old, new in MAP:
                if original.startswith(old):
                    target = new + original[len(old):]
                    break
            else:
                if original == "04_sdks/impo-gadget-sdk-f5542944.bundle":
                    target = "sdk/impo-gadget-sdk-f5542944.bundle"
                else:
                    continue
            if any(part in {".agents", ".codex", ".git", "__pycache__"} for part in Path(target).parts) or (Path(target).name == "AGENTS.md" and not target.startswith("bridge/vendor/impo_gadget_sdk/")):
                omissions.append({"archive_path": original, "reason": "workspace agent instructions, not a runtime dependency"})
                continue
            data = z.read(PREFIX + original)
            assert len(data) == row["bytes"] and sha(data) == row["sha256"], original
            record = {"path": target, "archive_path": original, "bytes": len(data), "sha256": sha(data)}
            reason = resource_reason(original)
            if reason:
                resources.append(dict(record, reason=reason))
                continue
            if target == "bridge/README.md":
                target = "bridge/docs/ORIGINAL_WORKSPACE_README.md"
                record["path"] = target
            write(REPO / target, data)
            rows.append(record)
        # Preserve the existing module layout for core, Reachy and firmware tests.
        runner = z.read(PREFIX + "tools/run_core_tests.py").decode()
        runner = runner.replace('"03_impo_integration/source"', '"bridge"')
        write(REPO / "tools/run_core_tests.py", runner.encode())
        sdk = z.read(PREFIX + "tools/prepare_impo_sdk.py").decode()
        sdk = sdk.replace('"04_sdks/impo-gadget-sdk-f5542944.bundle"', '"sdk/impo-gadget-sdk-f5542944.bundle"')
        sdk = sdk.replace('"04_sdks/downstream-patches"', '"esp32/patches"')
        sdk = sdk.replace('"03_impo_integration/source/firmware/xiaozhi/dependencies.lock"', '"bridge/firmware/xiaozhi/dependencies.lock"')
        write(REPO / "tools/prepare_impo_sdk.py", sdk.encode())
    dump(REPO / "docs/source-map.json", {
        "snapshot_date": "2026-11-19", "organized_date": "2026-11-20",
        "source_archive": ARCHIVE.name, "source_archive_sha256": sha(ARCHIVE.read_bytes()),
        "mappings": [{"archive_prefix": old, "repository_prefix": new} for old, new in MAP],
        "source_files": rows, "resource_files": resources, "omitted_workspace_instructions": omissions,
    })
    # Verify against the locally known private values without printing any value.
    spec = importlib.util.spec_from_file_location("archive_packager", ROOT / "scripts/package_impo_hardware.py")
    packager = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(packager)
    packager.load_known()
    findings = []
    files = [p for p in REPO.rglob("*") if p.is_file()]
    for path in files:
        data = path.read_bytes()
        if any(secret in data for secret in packager.KNOWN):
            findings.append(str(path.relative_to(REPO)))
    assert not findings, findings
    dump(OUT / "source-preparation.json", {"repository": str(REPO), "source_files": len(rows), "release_resource_files": len(resources), "workspace_instructions_omitted": len(omissions), "known_secret_findings": findings, "bytes_in_git_tree": sum(p.stat().st_size for p in files)})
    print((OUT / "source-preparation.json").read_text())


if __name__ == "__main__":
    main()
