#!/usr/bin/env python3
"""Restore hash-pinned resources from the original release ZIP; never runs them."""
import argparse
import hashlib
import json
from pathlib import Path
import zipfile


def file_sha(path):
    h = hashlib.sha256()
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--prefix", default="", help="Restore only a repository path prefix, e.g. sdk/")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    source = json.loads((root / "docs/source-map.json").read_text())
    if file_sha(args.archive) != source["source_archive_sha256"]:
        raise SystemExit("Archive SHA256 mismatch")
    restored = existing = 0
    with zipfile.ZipFile(args.archive) as archive:
        for row in source["resource_files"]:
            if not row["path"].startswith(args.prefix):
                continue
            target = (root / row["path"]).resolve()
            if not target.is_relative_to(root) or ".git" in target.relative_to(root).parts:
                raise SystemExit("Unsafe resource path")
            if target.exists():
                if not target.is_file() or target.stat().st_size != row["bytes"] or file_sha(target) != row["sha256"]:
                    raise SystemExit("Existing file differs; refusing to overwrite: " + row["path"])
                existing += 1
                continue
            data = archive.read("IMPO-Hardware-DevKit-20261119/" + row["archive_path"])
            if len(data) != row["bytes"] or hashlib.sha256(data).hexdigest() != row["sha256"]:
                raise SystemExit("Resource SHA256 mismatch: " + row["path"])
            target.parent.mkdir(parents=True, exist_ok=True)
            with target.open("xb") as f:
                f.write(data)
            restored += 1
    print(json.dumps({"restored": restored, "already_identical": existing, "prefix": args.prefix}))


if __name__ == "__main__":
    main()
