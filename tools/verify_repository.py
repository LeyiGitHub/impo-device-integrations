#!/usr/bin/env python3
"""Check the curated snapshot's integrity, first-party documentation and layout."""
import argparse
import ast
import hashlib
import json
from pathlib import Path
import re
from urllib.parse import unquote


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--structure-only", action="store_true", help="Skip immutable snapshot hashes when developing changes")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    errors = []
    checked = 0
    if not args.structure_only:
        rows = json.loads((root / "docs/REPOSITORY_MANIFEST.json").read_text())
        for row in rows:
            path = root / row["path"]
            if not path.is_file():
                errors.append("missing: " + row["path"])
                continue
            data = path.read_bytes()
            if len(data) != row["bytes"] or hashlib.sha256(data).hexdigest() != row["sha256"]:
                errors.append("hash mismatch: " + row["path"])
            checked += 1
    docs = [root / "README.md", root / "bridge/README.md", root / "esp32/README.md",
            root / "listenai/README.md", root / "listenai/motutu/README.md",
            root / "reachy/README.md", root / "sdk/README.md", root / "artifacts/README.md",
            root / "CONTRIBUTING.md", root / "THIRD_PARTY.md", *sorted((root / "docs").glob("*.md"))]
    links = 0
    for doc in docs:
        if not doc.exists():
            errors.append("missing guide: " + str(doc.relative_to(root)))
            continue
        for url in re.findall(r"\]\(([^)]+)\)", doc.read_text()):
            if "://" in url or url.startswith(("#", "mailto:")):
                continue
            target = (doc.parent / unquote(url.split("#", 1)[0])).resolve()
            if not target.is_relative_to(root) or not target.exists():
                errors.append(str(doc.relative_to(root)) + " -> " + url)
            links += 1
    for path in (root / "tools").glob("*.py"):
        ast.parse(path.read_text(), filename=str(path))
    # The deployment code checks every vendored file against this upstream list.
    vendor = root / "bridge/vendor/impo_gadget_sdk"
    for row in json.loads((vendor / "UPSTREAM.json").read_text())["files"]:
        path = vendor / row["path"]
        if not path.is_file():
            errors.append("missing vendored SDK file: " + row["path"])
            continue
        data = path.read_bytes()
        blob = hashlib.sha1(b"blob " + str(len(data)).encode() + b"\0" + data).hexdigest()
        if blob != row["sha"]:
            errors.append("vendored SDK mismatch: " + row["path"])
    print(json.dumps({"snapshot_files_checked": checked, "guide_links_checked": links, "errors": errors}, ensure_ascii=False, indent=2))
    return 1 if errors else 0


if __name__ == "__main__":
    raise SystemExit(main())
