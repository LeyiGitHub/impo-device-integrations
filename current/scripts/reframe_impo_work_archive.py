#!/usr/bin/env python3
"""Update the completed-work documentation without changing archived source artifacts."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "outputs/impo-dev-delivery-20261119"
DOCS = ROOT / "docs/work-archive-20261119"
ARCHIVE = OUT / "IMPO-Hardware-DevKit-20261119.zip"
PREFIX = "IMPO-Hardware-DevKit-20261119/"
MANIFEST = "08_verification/FILE_MANIFEST.json"
SUMS = "08_verification/SHA256SUMS.txt"


def digest(data):
    return hashlib.sha256(data).hexdigest()


def encode_json(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode()


def file_info(path):
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            h.update(block)
    return {"file": path.name, "bytes": path.stat().st_size, "sha256": h.hexdigest()}


def main():
    replacements = {"README_先读我.md": (DOCS / "README_先读我.md").read_bytes()}
    for name in ["已完成工作总览.md", "开发与运行.md", "SDK组装与依赖.md", "镜像与恢复说明.md"]:
        replacements["00_docs/" + name] = (DOCS / name).read_bytes()
    obsolete = {"00_docs/交付与完成状态.md"}
    with zipfile.ZipFile(ARCHIVE) as z:
        original = json.loads(z.read(PREFIX + MANIFEST))
        validation_path = "08_verification/VALIDATION_SUMMARY.json"
        validation = json.loads(z.read(PREFIX + validation_path))
        validation["not_verified"] = [
            "Fresh full firmware builds",
            "Physical scenarios left incomplete in the completed-work overview",
            "Long-term stability or production deployment",
        ]
        validation["documentation_revision"] = "2026-11-19 completed-work archive"
        replacements[validation_path] = encode_json(validation)
        image_path = "07_firmware_images/stackchan/StackChan-UserDemo-V1.5.1-official.json"
        image = json.loads(z.read(PREFIX + image_path))
        image["status"] = "Historical local upstream reference file; flash layout unverified"
        replacements[image_path] = encode_json(image)
        existing = set(z.namelist())

    rows = {row["path"]: row for row in original if row["path"] not in obsolete}
    for name, data in replacements.items():
        rows[name] = {"path": name, "bytes": len(data), "sha256": digest(data)}
    ordered = [rows[name] for name in sorted(rows)]
    replacements[MANIFEST] = encode_json(ordered)
    replacements[SUMS] = "".join(f'{r["sha256"]}  {r["path"]}\n' for r in ordered).encode()
    changed = set(replacements) | obsolete
    unchanged = [r for r in original if r["path"] not in changed]
    assert all(rows[r["path"]] == r for r in unchanged)

    with tempfile.TemporaryDirectory(prefix=".impo-archive-docs-", dir=OUT.parent) as scratch:
        candidate = Path(scratch) / ARCHIVE.name
        shutil.copyfile(ARCHIVE, candidate)
        remove = sorted((PREFIX + name) for name in changed if PREFIX + name in existing)
        subprocess.run(["zip", "-dq", str(candidate), *remove], check=True, capture_output=True)
        with zipfile.ZipFile(candidate, "a", compression=zipfile.ZIP_DEFLATED) as z:
            for name, data in replacements.items():
                info = zipfile.ZipInfo(PREFIX + name, date_time=(2026, 11, 19, 12, 0, 0))
                info.compress_type = zipfile.ZIP_DEFLATED
                info.external_attr = 0o100644 << 16
                z.writestr(info, data)
        with zipfile.ZipFile(candidate) as z:
            members = z.namelist()
            assert len(members) == len(set(members)), "Duplicate ZIP members"
            assert set(members) == {PREFIX + r["path"] for r in ordered} | {PREFIX + MANIFEST, PREFIX + SUMS}
            mismatches = []
            for row in ordered:
                data = z.read(PREFIX + row["path"])
                if len(data) != row["bytes"] or digest(data) != row["sha256"]:
                    mismatches.append(row["path"])
            assert not mismatches, mismatches
            for name in ["README_先读我.md", *("00_docs/" + x.name for x in DOCS.glob("*.md") if x.name != "README_先读我.md")]:
                content = z.read(PREFIX + name).decode()
                assert not any(word in content for word in ["寄送", "寄出", "接收方", "交付与完成状态"]), name
        os.replace(candidate, ARCHIVE)

    overview = (DOCS / "已完成工作总览.md").read_text()
    overview = overview.replace("# 已完成工作总览", "# IMPO 已完成工作说明", 1)
    index = """
## 归档文件与阅读方式

| 文件 | 内容 |
| --- | --- |
| [主包：源码、镜像与说明](IMPO-Hardware-DevKit-20261119.zip) | 包含上述源码、我们的适配与补丁、官方 IMPO SDK、容器、参考固件及验证记录 |
| [摩突突配套 ARCS SDK](ARCS-SDK-motutu-48a611fe.zip) | 解压到主包的 `02_motutu/source/` |
| [聆思参考应用配套 ARCS SDK](ARCS-SDK-ls26-76ce8f9b.zip) | 解压到主包的 `05_ls26_reference/source/` |
| [ESP-IDF 6.0.1 源码缓存](ESP-IDF-v6.0.1-local-source-cache.tar.gz) | 解压到自选 SDK 目录 |
| [文件校验清单](SHA256SUMS.txt) | 核对本目录归档文件的 SHA256 |

解压主包后，从 `README_先读我.md` 开始。详细说明包含源码定位、依赖组装、本机测试、SDK 补丁还原、镜像导入与适用范围。主包内 `08_verification/FILE_MANIFEST.json` 记录逐文件哈希，`tools/verify_delivery.py` 可执行完整性检查。

两个 ARCS SDK 对应不同源码版本，分别按表中位置解压。四份归档总计约 1.03 GiB；不使用某平台时，可只取主包和所需依赖。
"""
    outer_doc = OUT / "已完成工作说明.md"
    outer_doc.write_text(overview + index)
    old_doc = OUT / "交付清单与使用说明.md"
    old_doc.unlink(missing_ok=True)
    old_summary = ROOT / "outputs/impo-hardware-handoff-20261119/研发交接说明.txt"
    if old_summary.exists():
        old_summary.write_text(overview + "\n完整归档与说明：../impo-dev-delivery-20261119/已完成工作说明.md\n")

    report_path = OUT / "交付验证结果.json"
    report = json.loads(report_path.read_text())
    report["zip_entries"] = len(ordered) + 2
    report["verified_content_files"] = len(ordered)
    report["hash_mismatches"] = []
    report["documentation_revision"] = "2026-11-19 completed-work archive"
    report["content_preservation"] = {
        "unchanged_content_files": len(unchanged),
        "source_firmware_container_sdk_bytes_changed": False,
        "verification": "All manifest entries read and hashed after documentation update; unaffected manifest rows matched the original",
    }
    report_path.write_bytes(encode_json(report))
    artifacts = [file_info(p) for p in sorted(OUT.iterdir()) if p.is_file() and p.name not in {"DELIVERY_MANIFEST.json", "SHA256SUMS.txt"}]
    manifest = {
        "date": "2026-11-19", "timezone": "Asia/Shanghai", "purpose": "completed-work archive",
        "artifacts": artifacts, "main_package_files": len(ordered),
        "verification_report": report_path.name, "scratch_material_retained": False,
    }
    (OUT / "DELIVERY_MANIFEST.json").write_bytes(encode_json(manifest))
    (OUT / "SHA256SUMS.txt").write_text("".join(f'{r["sha256"]}  {r["file"]}\n' for r in artifacts))
    print(json.dumps({"verified_content_files": len(ordered), "unchanged_content_files": len(unchanged), "zip_entries": len(ordered) + 2, "main_archive": file_info(ARCHIVE), "overview": str(outer_doc)}, ensure_ascii=False))


if __name__ == "__main__":
    main()
