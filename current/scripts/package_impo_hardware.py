#!/usr/bin/env python3
"""Curate local hardware work into a versioned handoff; never touch devices."""
import argparse
import collections
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import time
import zipfile

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "outputs/impo-dev-delivery-20261119"
STAGE = OUT / "IMPO-Hardware-DevKit-20261119"
WORK = OUT / ".packaging-work"
SDK_COMMIT = "f554294432dc0af7c5aadbbfa916e5b212f5503c"
MOTUTU_COMMIT = "48a611fe772db047d426b0b333bb4c9cbf49bd9e"
NATIVE_COMMIT = "76ce8f9bd6301ea4b379a25297c57fa02833393f"
REPOS = {
    "stackchan": Path("/Users/wyg/工程/lifelikecloud/xiaozhi-esp32-customized"),
    "motutu": Path("/Users/wyg/工程/xiaoweisoul/references/smart-car"),
    "native": ROOT / ".impo-devices/firmware-sources/wangdaozhang-native",
    "impo_sdk": ROOT / ".impo-devices/xiaozhi/impo-gadget-sdk",
    "cellular": ROOT / ".impo-devices/xiaozhi/impo-gadget-sdk-cellular",
    "gateway": Path("/Users/wyg/工程/lifelikecloud/device-gateway"),
}
ENV = dict(os.environ, GIT_TERMINAL_PROMPT="0")
ENV.pop("GIT_NO_LAZY_FETCH", None)
SKIP_PARTS = {".git", "__pycache__", ".DS_Store", ".idea", ".pytest_cache"}
REDACTIONS = []
EXCLUSIONS = []
BLOCKED = []
KNOWN = set()


def sha(data):
    return hashlib.sha256(data).hexdigest()


def dump(path, obj):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(obj, ensure_ascii=False, indent=2) + "\n")


def git(repo, *args):
    return subprocess.check_output(["git", "-C", str(repo), *args], env=ENV)


def tree(name, ref):
    rows = []
    for raw in git(REPOS[name], "ls-tree", "-rz", ref).split(b"\0"):
        if not raw:
            continue
        meta, path = raw.split(b"\t", 1)
        mode, typ, oid = meta.decode().split()
        rows.append({"path": path.decode(), "mode": mode, "type": typ, "oid": oid})
    return rows


def forbidden(path):
    p = Path(path)
    return (any(x in SKIP_PARTS for x in p.parts)
            or any(x.startswith(".venv") for x in p.parts)
            or ".private" in p.name or p.name.startswith(".env")
            or p.name in {"tokens.json", "identity.json", "operations.sqlite3"})


def load_known():
    def values(obj):
        if isinstance(obj, dict):
            for k, v in obj.items():
                if re.search(r"token|secret|password|api.?key|developer.?key|^sid$", k, re.I) and isinstance(v, str) and len(v) >= 12:
                    KNOWN.add(v.encode())
                values(v)
        elif isinstance(obj, list):
            for v in obj:
                values(v)
    roots = [ROOT / ".impo-devices/access", ROOT / ".impo-devices/ls26-office",
             ROOT / ".impo-devices/arcs-mini", ROOT / ".impo-devices/xiaowei-mini2"]
    candidates = [ROOT / ".impo-devices/ls26-developer-key.json"]
    for base in roots:
        if base.exists():
            candidates.extend(p for p in base.rglob("*") if p.is_file() and len(p.relative_to(base).parts) <= 3 and re.search(r"token|key|identity|credential", p.name, re.I))
    for p in candidates:
        if not p.exists() or p.stat().st_size > 100000:
            continue
        try:
            values(json.loads(p.read_text()))
        except (ValueError, UnicodeError):
            b = p.read_bytes().strip()
            if re.fullmatch(rb"[0-9a-fA-F]{64}|[A-Za-z0-9_\-.]{32,}", b):
                KNOWN.add(b)


ASSIGN = re.compile(r'''(?<![A-Za-z0-9_.-])(?P<prefix>["']?(?P<key>[A-Za-z_][A-Za-z0-9_.-]{0,119})["']?\s{0,40}(?:=|:)\s{0,40})(?P<quote>["'])(?P<value>[^"'\r\n]{4,4096})(?P=quote)''')
DEFINE = re.compile(r'''(?P<prefix>\#define\s+(?P<key>[A-Za-z_][A-Za-z0-9_]{0,119})\s+)(?P<quote>["'])(?P<value>[^"'\r\n]{4,4096})(?P=quote)''')
INI = re.compile(r'(?m)^(?P<prefix>[ \t]{0,40}(?P<key>[A-Za-z_][A-Za-z0-9_.-]{0,119})[ \t]{0,40}=[ \t]{0,40})(?P<value>[A-Za-z0-9_+\-/=.]{8,4096})[ \t]{0,40}$')
TOKEN = re.compile(r'\b(?:mgst_[A-Za-z0-9_-]{16,256}|sk-[A-Za-z0-9_-]{20,256}|LTAI[A-Za-z0-9]{16,64}|eyJ[A-Za-z0-9_-]{16,2048}\.[A-Za-z0-9_-]{16,2048}\.[A-Za-z0-9_-]{16,2048})\b')


def real_literal(key, value):
    k = key.lower()
    if not re.search(r"password|passwd|secret|api.?key|access.?key|auth.?key|(^|[_\.])sid$|(^|[_\.])pid$|(^|[_\.])token$", k):
        return False
    if re.search(r"replace|example|placeholder|test|dummy|your_|<|\$\{|\{\{|^[xX*]+$", value, re.I):
        return False
    if re.search(r"(?:_key|_name|_field|_path|_url|_file|_prefix)$", k) and not re.search(r"api.?key|access.?key|secret.?key", k):
        return False
    if re.match(r"^(?:user|wifi|device|auth|cloud|network)\.[a-z_.]+$", value):
        return False
    # Do not rewrite protocol labels, KV names, prompts or ordinary source strings.
    if not (re.search(r"[A-Za-z]", value) and re.search(r"[0-9]", value)) and not re.fullmatch(r"[0-9]{8,}", value):
        return False
    if any(c in value for c in ("/", " ", "\\")) and not k.endswith(("sid", "pid", "secret", "password", "token")):
        return False
    return len(value) >= (8 if "password" in k or "passwd" in k else 12)


def sanitize(data, label):
    original = data
    for value in KNOWN:
        if value in data:
            data = data.replace(value, b"REPLACE_WITH_PRIVATE_CREDENTIAL")
    try:
        text = data.decode("utf-8")
    except UnicodeError:
        return data
    if "\0" in text[:4096]:
        return data
    fixture = bool(re.search(r"(^|/)(tests?|test_apps|test_data|testdata|testfiles|fuzz)(/|_)|/test_", label))
    def sub(m):
        k, value = m.group("key"), m.group("value")
        if not fixture and real_literal(k, value):
            KNOWN.add(value.encode())
            replacement = "REPLACE_WITH_YOUR_" + re.sub(r"[^A-Z0-9]+", "_", k.upper())
            q = m.groupdict().get("quote", "")
            return m.group("prefix") + q + replacement + q
        return m.group(0)
    for regex in (ASSIGN, DEFINE, INI):
        text = regex.sub(sub, text)
    if not fixture:
        for m in TOKEN.finditer(text):
            KNOWN.add(m.group().encode())
        text = TOKEN.sub("REPLACE_WITH_PRIVATE_CREDENTIAL", text)
    data = text.encode()
    if data != original:
        REDACTIONS.append({"path": label, "original_sha256": sha(original), "delivered_sha256": sha(data)})
    return data


def put(path, data, mode=0o644, clean=True):
    path.parent.mkdir(parents=True, exist_ok=True)
    if clean:
        data = sanitize(data, str(path.relative_to(STAGE)) if path.is_relative_to(STAGE) else path.name)
    path.write_bytes(data)
    path.chmod(mode)


def export(name, ref, dest, select):
    rows = [r for r in tree(name, ref) if select(r["path"]) and not forbidden(r["path"])]
    proc = subprocess.Popen(["git", "-C", str(REPOS[name]), "cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=ENV)
    total = 0
    try:
        for r in rows:
            if r["type"] != "blob":
                continue
            proc.stdin.write((r["oid"] + "\n").encode()); proc.stdin.flush()
            header = proc.stdout.readline().split()
            if len(header) != 3:
                raise RuntimeError("Missing source object: " + r["path"])
            size = int(header[2]); data = proc.stdout.read(size)
            if len(data) != size or proc.stdout.read(1) != b"\n":
                raise RuntimeError("Incomplete Git blob")
            target = dest / r["path"]
            if r["mode"] == "120000":
                link = data.decode()
                if Path(link).is_absolute() or ".." in Path(link).parts:
                    EXCLUSIONS.append({"path": str(target.relative_to(STAGE)), "reason": "external symlink"})
                    continue
                target.parent.mkdir(parents=True, exist_ok=True)
                if target.is_symlink() and os.readlink(target) == link:
                    pass
                else:
                    target.symlink_to(link)
            else:
                put(target, data, 0o755 if r["mode"] == "100755" else 0o644)
            total += size
    finally:
        proc.stdin.close(); proc.wait(timeout=10)
    print(json.dumps({"exported": name, "files": len(rows), "source_bytes": total}), flush=True)
    dump(dest / "HANDOFF_SOURCE.json", {"source": name, "revision": ref, "git_head": git(REPOS[name], "rev-parse", ref).decode().strip(), "snapshot": "Git tree; documented redactions and exclusions; no history"})


def copy_tree(src, dst, select=lambda p: True):
    for p in sorted(src.rglob("*")):
        rel = p.relative_to(src)
        if forbidden(str(rel)) or not select(str(rel)) or not p.is_file() or p.is_symlink():
            continue
        put(dst / rel, p.read_bytes(), 0o755 if os.access(p, os.X_OK) else 0o644)


def no_sdk(p):
    return not p.startswith(("arcs-sdk/", ".worktrees/", "dist/", "history-bin/", "ota/")) and p != ".mcplog.txt"


def patch(name, out):
    repo = REPOS[name]
    data = git(repo, "diff", "--binary", "HEAD")
    put(out / "changes.patch", data)
    files = git(repo, "ls-files", "--others", "--exclude-standard", "-z").split(b"\0")
    count = 0
    for f in files:
        if not f:
            continue
        rel = f.decode()
        if not rel.startswith("esp32/") or any(x in rel for x in ("managed-before", "dependencies-before", "build-")) or forbidden(rel):
            continue
        p = repo / rel
        if p.is_file() and p.stat().st_size < 2000000:
            put(out / "new-files" / rel, p.read_bytes()); count += 1
    dump(out / "PATCH_INFO.json", {"base_sdk_commit": SDK_COMMIT, "source": name, "new_files": count, "selection": "Current tracked diff plus source-only untracked files; build caches excluded"})


def image(src, dest, info):
    data = src.read_bytes()
    hits = [k for k in KNOWN if len(k) >= 12 and k in data]
    if hits:
        BLOCKED.append({"file": dest.name, "reason": "embedded credential literal", "matches": len(hits)})
        print(json.dumps({"image_excluded": dest.name, "credential_matches": len(hits)}), flush=True)
        return
    put(dest, data, clean=False)
    info.update({"file": dest.name, "bytes": len(data), "sha256": sha(data)})
    dump(dest.with_suffix(".json"), info)


def stage(resume=False):
    if STAGE.exists() and not resume:
        raise SystemExit("Stage exists; preserve it and choose explicit repair instead")
    STAGE.mkdir(parents=True, exist_ok=resume); WORK.mkdir(exist_ok=True)
    load_known()
    export("stackchan", "5f250ec61465175bc8e91e795d15e52c12f0561f", STAGE / "01_stackchan/source", lambda p: True)
    export("motutu", MOTUTU_COMMIT, STAGE / "02_motutu/source", no_sdk)
    export("impo_sdk", SDK_COMMIT, STAGE / "04_sdks/impo-gadget-sdk", lambda p: True)
    export("native", NATIVE_COMMIT, STAGE / "05_ls26_reference/source", no_sdk)
    source = STAGE / "03_impo_integration/source"
    for directory in ("impo_devices", "firmware", "tests", "docs", "config", "deploy", "scripts", "vendor"):
        copy_tree(ROOT / directory, source / directory, lambda p: not p.startswith("artifacts/") and "package_impo_hardware" not in p)
    for p in sorted(ROOT.glob("*.py")):
        if p.name.startswith(("reachy_", "test_reachy_", "setup_reachy_", "update_reachy_", "diagnose_reachy_")):
            put(source / p.name, p.read_bytes())
    for name in ("README.md", "REACHY_MOBILE.md", "requirements-impo.txt", "requirements-impo-test.txt", "CHATGPT_MOTUTU_SOURCE_REVIEW_20261103.txt", "MOTUTU_LSCHAT_G0_G1_20261103.txt"):
        put(source / name, (ROOT / name).read_bytes())
    patch("impo_sdk", STAGE / "04_sdks/downstream-patches/cube-wifi")
    patch("cellular", STAGE / "04_sdks/downstream-patches/cube-cellular")
    for name in ("native_bridge.c", "network_bridge.c", "network_ca.h", "network_clock.h", "install.py", "SOURCES.json"):
        put(STAGE / "05_ls26_reference/extension" / name, (ROOT / "firmware/wangdaozhang" / name).read_bytes())
    ctx = ROOT / ".impo-devices/build-contexts/wangdaozhang-search-default-20261119"
    copy_tree(ctx, STAGE / "06_containers/wangdaozhang-deployed-context")
    # Record deployed source hashes rather than confuse them with the mutable working copy.
    dump(STAGE / "06_containers/deployed-image.json", {
        "reference": "lifelikecloud-dev-acr-registry.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/impo-wangdaozhang@sha256:1fad91cd594fc439819ab91e49b3957b825cabe65fa4c22865c93eb9d9d639eb",
        "architecture": "linux/amd64", "bridge_version": "0.3.6", "runtime_state_included": False,
        "export_format": "docker save archive; no service started by packaging"})
    # Clean public SDK Git bundle preserves the exact HEAD required by the port installer.
    bundle = STAGE / "04_sdks/impo-gadget-sdk-f5542944.bundle"
    if not bundle.exists():
        subprocess.run(["git", "-C", str(REPOS["impo_sdk"]), "bundle", "create", str(bundle), "HEAD"], check=True, env=ENV)
    imagedir = STAGE / "07_firmware_images"
    image(Path("/Users/wyg/Documents/ChatGPT/StackChan/StackChan-UserDemo-V1.5.1-official.bin"), imagedir / "stackchan/StackChan-UserDemo-V1.5.1-official.bin", {"target": "StackChan official UserDemo", "version": "1.5.1", "status": "Historical local official-image file; current sample version and flash layout unverified", "flash_offset": None, "default_action": "Do not flash until model, layout and backup are confirmed"})
    nativebin = ROOT / ".impo-devices/firmware-sources/wangdaozhang-native/build-impo/arcs-mini.bin"
    image(nativebin, imagedir / "ls26-reference/arcs-mini-impo-0.3.6-cp.bin", {"target": "LS26 office reference / arcs_mini; NOT Motutu", "base_revision": NATIVE_COMMIT, "version": "0.3.6", "partition": "CP app", "documented_offset": "0x600000", "status": "Previously built/deployed to separate reference box", "default_action": "Reference only; never flash to Motutu"})
    ap = ROOT / ".bridge/ls26-new-20261118/reference-3.1-ap.bin"
    image(ap, imagedir / "ls26-reference/ap-mini-v3.1.0-r2.bin", {"target": "Matching LS26 upstream AP reference; NOT Motutu", "partition": "AP", "documented_offset": "0x040000", "default_action": "Reference only"})
    cube = ROOT / ".impo-devices/xiaozhi/releases/cube154-0.1.5-01"
    for p in cube.rglob("*.bin"):
        image(p, imagedir / "cube-reference" / p.relative_to(cube), {"target": "Xingzhi Cube 1.54 ML307; NOT Stackchan or Motutu", "version": "0.1.5", "status": "Historical Wi-Fi experiment; voice quality/latency/stability not fully accepted", "default_action": "Reference only"})
    copy_tree(cube, imagedir / "cube-reference", lambda p: p in {"manifest.json", "flash_args"})
    # Later-discovered literals must also be removed from earlier text snapshots.
    for p in sorted(STAGE.rglob("*")):
        if p.is_file() and not p.is_symlink() and p.suffix not in {".bin", ".bundle"}:
            before = p.read_bytes(); after = sanitize(before, str(p.relative_to(STAGE)))
            if before != after:
                p.write_bytes(after)
    dump(STAGE / "08_verification/source-redactions.json", REDACTIONS)
    dump(STAGE / "08_verification/exclusions.json", EXCLUSIONS + BLOCKED)
    # This file remains outside deliverables and only stores secret digests.
    dump(WORK / "credential-fingerprints.json", [{"sha256": sha(k), "bytes": len(k)} for k in KNOWN])
    # Secret literal list is process memory only. Subsequent audits reload private state.
    print(json.dumps({"stage": str(STAGE), "redacted_files": len(REDACTIONS), "blocked_images": BLOCKED, "known_private_values": len(KNOWN)}), flush=True)


def sdk_archive(name):
    ref = MOTUTU_COMMIT if name == "motutu" else NATIVE_COMMIT
    archive = OUT / ("ARCS-SDK-motutu-48a611fe.zip" if name == "motutu" else "ARCS-SDK-ls26-76ce8f9b.zip")
    rows = [r for r in tree(name, ref) if r["path"].startswith("arcs-sdk/") and not r["path"].startswith(("arcs-sdk/samples/", "arcs-sdk/demos/")) and not forbidden(r["path"])]
    load_known(); count = 0; total = 0; last = time.monotonic()
    proc = subprocess.Popen(["git", "-C", str(REPOS[name]), "cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=ENV)
    manifest = []
    try:
        with zipfile.ZipFile(archive, "a" if archive.exists() else "x", compression=zipfile.ZIP_DEFLATED, compresslevel=6, allowZip64=True) as z:
            existing = set(z.namelist())
            for r in rows:
                if r["path"] in existing:
                    old = z.read(r["path"])
                    manifest.append({"path": r["path"], "sha256": sha(old), "bytes": len(old), "git_blob": r["oid"]})
                    count += 1; total += len(old)
            for r in rows:
                if r["type"] != "blob":
                    continue
                if r["path"] in existing:
                    continue
                proc.stdin.write((r["oid"] + "\n").encode()); proc.stdin.flush()
                header = proc.stdout.readline().split(); size = int(header[2])
                data = proc.stdout.read(size)
                if len(data) != size or proc.stdout.read(1) != b"\n":
                    raise RuntimeError("incomplete SDK object")
                data = sanitize(data, name + "/" + r["path"])
                info = zipfile.ZipInfo(r["path"], (2026, 11, 19, 0, 0, 0)); info.compress_type = zipfile.ZIP_DEFLATED
                info.external_attr = int(r["mode"], 8) << 16
                z.writestr(info, data, compresslevel=6)
                manifest.append({"path": r["path"], "sha256": sha(data), "bytes": len(data), "git_blob": r["oid"]})
                count += 1; total += len(data)
                if time.monotonic() - last > 15:
                    print(json.dumps({"sdk": name, "files": count, "uncompressed_MB": total // 1000000}), flush=True); last = time.monotonic()
            z.writestr("HANDOFF_SDK.json", json.dumps({"source_revision": ref, "source": name, "excluded": ["arcs-sdk/samples", "arcs-sdk/demos"], "reason": "Unrelated sample applications and large demonstration data; core SDK, labs build dependencies, headers, libraries, build tools and licenses retained", "redactions": REDACTIONS, "files": manifest}, ensure_ascii=False, indent=2))
    finally:
        proc.stdin.close(); proc.wait(timeout=10)
    print(json.dumps({"sdk_archive": archive.name, "bytes": archive.stat().st_size, "files": count}), flush=True)


def finalize():
    items = []
    for p in sorted(STAGE.rglob("*")):
        if p.is_file() and p.name not in {"FILE_MANIFEST.json", "SHA256SUMS.txt"}:
            items.append({"path": str(p.relative_to(STAGE)), "bytes": p.stat().st_size, "sha256": sha(p.read_bytes())})
    dump(STAGE / "08_verification/FILE_MANIFEST.json", items)
    (STAGE / "08_verification/SHA256SUMS.txt").write_text("".join(x["sha256"] + "  " + x["path"] + "\n" for x in items))
    archive = OUT / "IMPO-Hardware-DevKit-20261119.zip"
    with zipfile.ZipFile(archive, "x", compression=zipfile.ZIP_DEFLATED, compresslevel=6, allowZip64=True) as z:
        for p in sorted(STAGE.rglob("*")):
            if p.is_file():
                # Internal symlinks are materialized for Windows recipients.
                z.write(p, str(Path(STAGE.name) / p.relative_to(STAGE)), compress_type=zipfile.ZIP_STORED if p.suffix in {"gz", "zip", "bundle"} else zipfile.ZIP_DEFLATED)
    deliverables = []
    for p in sorted(OUT.iterdir()):
        if p.is_file() and p.name not in {"DELIVERY_MANIFEST.json", "SHA256SUMS.txt"}:
            h = hashlib.sha256()
            with p.open("rb") as f:
                for b in iter(lambda: f.read(1024 * 1024), b""):
                    h.update(b)
            deliverables.append({"file": p.name, "bytes": p.stat().st_size, "sha256": h.hexdigest()})
    dump(OUT / "DELIVERY_MANIFEST.json", {"date": "2026-11-19", "timezone": "Asia/Shanghai", "artifacts": deliverables, "main_package_files": len(items)})
    (OUT / "SHA256SUMS.txt").write_text("".join(x["sha256"] + "  " + x["file"] + "\n" for x in deliverables))
    print(json.dumps({"artifacts": deliverables, "files": len(items)}, ensure_ascii=False), flush=True)


if __name__ == "__main__":
    p = argparse.ArgumentParser(); p.add_argument("action", choices=["stage", "stage-resume", "sdk-motutu", "sdk-native", "finalize"])
    a = p.parse_args().action
    OUT.mkdir(exist_ok=True, parents=True)
    if a in {"stage", "stage-resume"}: stage(a == "stage-resume")
    elif a.startswith("sdk-"): sdk_archive("motutu" if a == "sdk-motutu" else "native")
    else: finalize()
