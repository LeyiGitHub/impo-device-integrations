"""Build and verify a credential-free, source-only Linux LS26 release.

State migration is a separate stopped-source operation. This archive never
contains state, credentials, host virtual environments, or the Reachy app.
"""
from __future__ import annotations

import argparse
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import tarfile

from .core import DeviceError


SDK_COMMIT = "f554294432dc0af7c5aadbbfa916e5b212f5503c"
# Existing repository's independently recorded upstream blob manifest.
SDK_STAMP_SHA256 = "1e1e35f2c9b6d9b2b8097b9d56c18fb2b3d15fae5b3e21f5d6be6c544c54e909"
SDK_ROOT = "vendor/impo_gadget_sdk"
METADATA = "ls26-release.json"
MAX_ARCHIVE_BYTES = 32 << 20
EXTRA_FILES = (
    "requirements-impo.txt",
    "config/devices.ls26-network.example.json",
    "deploy/impo-ls26-network.service.example",
    "deploy/ls26-linux.requirements.txt",
    "deploy/Dockerfile.ls26-network",
    "deploy/LS26_MIGRATION.md",
)


def _blob_sha(data):
    return hashlib.sha1(b"blob " + str(len(data)).encode() + b"\0" + data).hexdigest()


def _read(root, name):
    path = root / name
    if any(p.is_symlink() for p in (path, *path.parents)) or not path.is_file():
        raise DeviceError("invalid_release", "Release input is missing or is a symlink: " + name)
    value = path.read_bytes()
    if len(value) > MAX_ARCHIVE_BYTES:
        raise DeviceError("invalid_release", "Release input exceeds its size limit")
    return value


def _sdk_files(stamp):
    if (not isinstance(stamp, dict) or stamp.get("commit") != SDK_COMMIT or
            stamp.get("repository") != "https://github.com/impoai/impo-gadget-sdk" or
            not isinstance(stamp.get("files"), list) or not stamp["files"]):
        raise DeviceError("invalid_release", "SDK does not match the fixed upstream version")
    files = {}
    for item in stamp["files"]:
        if not isinstance(item, dict):
            raise DeviceError("invalid_release", "Invalid SDK file record")
        name = item.get("path")
        if (not isinstance(name, str) or not _safe_name(name) or
                not isinstance(item.get("sha"), str) or len(item["sha"]) != 40 or name in files):
            raise DeviceError("invalid_release", "Invalid or duplicate SDK path")
        files[name] = item["sha"]
    return files


def _safe_name(name):
    return (isinstance(name, str) and bool(name) and "\\" not in name and
            not name.startswith("/") and
            all(part not in ("", ".", "..") for part in name.split("/")) and
            str(PurePosixPath(name)) == name)


def _allowed(name):
    if name in EXTRA_FILES or name == SDK_ROOT + "/UPSTREAM.json":
        return True
    parts = name.split("/")
    if len(parts) == 2 and parts[0] == "impo_devices" and parts[1].endswith(".py"):
        return True
    return (name in {SDK_ROOT + "/LICENSE", SDK_ROOT + "/LICENSE-APACHE", SDK_ROOT + "/NOTICE"}
            or (name.startswith(SDK_ROOT + "/linux/src/impogadget/") and
                (name.endswith(".py") or name.endswith("/data/requirements.lock"))))


def build(root, destination):
    root, destination = Path(root).resolve(), Path(destination)
    stamp_raw = _read(root, SDK_ROOT + "/UPSTREAM.json")
    if hashlib.sha256(stamp_raw).hexdigest() != SDK_STAMP_SHA256:
        raise DeviceError("invalid_release", "Recorded upstream manifest has changed")
    stamp = json.loads(stamp_raw)
    sdk = _sdk_files(stamp)
    files = {SDK_ROOT + "/UPSTREAM.json": stamp_raw}
    # Verify the complete recorded vendor tree, even files omitted from runtime.
    for name, sha in sdk.items():
        full = SDK_ROOT + "/" + name
        data = _read(root, full)
        if _blob_sha(data) != sha:
            raise DeviceError("invalid_release", "Recorded SDK file has changed: " + name)
        if _allowed(full):
            files[full] = data
    for path in sorted((root / "impo_devices").glob("*.py")):
        files[path.relative_to(root).as_posix()] = _read(root, path.relative_to(root).as_posix())
    for name in EXTRA_FILES:
        files[name] = _read(root, name)
    if "impo_devices/lifelike_network.py" not in files or "impo_devices/migration.py" not in files:
        raise DeviceError("invalid_release", "Network provider or state migration is missing")
    metadata = {
        "version": 1, "kind": "ls26_linux_source_only", "sdk_commit": SDK_COMMIT,
        "contains_credentials": False, "contains_state": False,
        "files": {name: hashlib.sha256(data).hexdigest() for name, data in sorted(files.items())},
    }
    files[METADATA] = json.dumps(metadata, sort_keys=True, indent=2).encode() + b"\n"
    if sum(map(len, files.values())) > MAX_ARCHIVE_BYTES:
        raise DeviceError("invalid_release", "Release exceeds its size limit")
    # Exclusive creation prevents overwriting any existing untracked artifact.
    fd = os.open(destination, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "wb") as output:
        # Uncompressed tar is deterministic and contains no host ownership/time.
        with tarfile.open(fileobj=output, mode="w") as archive:
            for name, data in sorted(files.items()):
                member = tarfile.TarInfo(name)
                member.size, member.mode, member.mtime = len(data), 0o600, 0
                member.uid = member.gid = 0
                archive.addfile(member, io.BytesIO(data))
        output.flush()
        os.fsync(output.fileno())
    return verify(destination)


def verify(archive_path):
    path = Path(archive_path)
    if path.is_symlink() or not path.is_file() or path.stat().st_size > MAX_ARCHIVE_BYTES:
        raise DeviceError("invalid_release", "Invalid or oversized release archive")
    files, total = {}, 0
    try:
        with tarfile.open(path, "r:") as archive:
            for entry in archive:
                if (not entry.isfile() or not _safe_name(entry.name) or entry.name in files or
                        (entry.name != METADATA and not _allowed(entry.name))):
                    raise DeviceError("invalid_release", "Archive has an unexpected or unsafe entry")
                total += entry.size
                if entry.size < 0 or total > MAX_ARCHIVE_BYTES:
                    raise DeviceError("invalid_release", "Archive content exceeds its size limit")
                with archive.extractfile(entry) as stream:
                    files[entry.name] = stream.read(MAX_ARCHIVE_BYTES + 1)
    except (tarfile.TarError, OSError) as error:
        raise DeviceError("invalid_release", "Archive cannot be read") from error
    try:
        metadata = json.loads(files.pop(METADATA))
        if (metadata.get("version") != 1 or metadata.get("kind") != "ls26_linux_source_only" or
                metadata.get("sdk_commit") != SDK_COMMIT or
                metadata.get("contains_credentials") is not False or metadata.get("contains_state") is not False):
            raise ValueError("metadata")
        actual = {name: hashlib.sha256(data).hexdigest() for name, data in files.items()}
        if metadata["files"] != actual:
            raise ValueError("manifest")
        required = {*EXTRA_FILES, SDK_ROOT + "/UPSTREAM.json", "impo_devices/__main__.py",
                    "impo_devices/lifelike_network.py", "impo_devices/migration.py"}
        if not required <= files.keys():
            raise ValueError("missing required file")
        stamp_raw = files[SDK_ROOT + "/UPSTREAM.json"]
        if hashlib.sha256(stamp_raw).hexdigest() != SDK_STAMP_SHA256:
            raise ValueError("SDK stamp")
        sdk = _sdk_files(json.loads(stamp_raw))
        expected_sdk = {SDK_ROOT + "/" + name for name in sdk if _allowed(SDK_ROOT + "/" + name)}
        if not expected_sdk <= files.keys():
            raise ValueError("missing SDK runtime")
        for name, data in files.items():
            if name.startswith(SDK_ROOT + "/") and name != SDK_ROOT + "/UPSTREAM.json":
                relative = name[len(SDK_ROOT) + 1:]
                if sdk.get(relative) != _blob_sha(data):
                    raise ValueError("SDK blob")
    except (ValueError, KeyError, TypeError) as error:
        if isinstance(error, DeviceError):
            raise
        raise DeviceError("invalid_release", "Release manifest or SDK integrity check failed") from error
    return {"kind": "source_release_integrity_only", "sdk_commit": SDK_COMMIT,
            "file_count": len(files), "archive_sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
            "contains_credentials": False, "contains_state": False,
            "deployed": False, "physical_validation": False}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="mode", required=True)
    child = sub.add_parser("build")
    child.add_argument("--root", default=str(Path(__file__).resolve().parents[1]))
    child.add_argument("--destination", required=True)
    child = sub.add_parser("verify")
    child.add_argument("--archive", required=True)
    args = parser.parse_args()
    try:
        result = build(args.root, args.destination) if args.mode == "build" else verify(args.archive)
        print(json.dumps(result, ensure_ascii=False, indent=2))
        return 0
    except (DeviceError, OSError, ValueError) as error:
        print(json.dumps({"error": getattr(error, "code", "invalid_release"),
                          "failure_type": type(error).__name__}))
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
