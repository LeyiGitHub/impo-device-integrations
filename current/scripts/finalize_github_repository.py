#!/usr/bin/env python3
"""Freeze the curated snapshot, checksums and a repository-scoped import workflow."""
import gzip
import hashlib
import io
import json
from pathlib import Path
import tarfile

ROOT = Path(__file__).resolve().parents[1]
BASE = ROOT / "outputs/github-20261120"
REPO = BASE / "impo-device-integrations"
ASSETS = BASE / "release-assets"
ARCHIVE_NAME = "impo-device-integrations-source-v2026.11.20.tar.gz"


def sha(path):
    h = hashlib.sha256()
    with path.open("rb") as f:
        for b in iter(lambda: f.read(1024 * 1024), b""):
            h.update(b)
    return h.hexdigest()


def dump(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n")


def main():
    source = json.loads((REPO / "docs/source-map.json").read_text())
    resources = {x["path"] for x in source["resource_files"]}
    ignore = """# Local identities, credentials, evidence and development environments
.DS_Store
**/__pycache__/
**/.pytest_cache/
**/.venv*/
**/.impo-devices/
**/.bridge/
**/.gadget-state/
**/*.local.json
.env
.env.*
!.env.example
downloads/
**/arcs-sdk/
**/build/
**/build-*/
# Resources restored from the versioned release archive
"""
    (REPO / ".gitignore").write_text(ignore + "".join("/" + x.replace("[", "\\[").replace("]", "\\]") + "\n" for x in sorted(resources)))
    artifacts = []
    for path in sorted(ASSETS.iterdir()):
        if path.name == ARCHIVE_NAME or path.name in {"SHA256SUMS.txt", "RELEASE_NOTES.md"}:
            continue
        artifacts.append({"file": path.name, "bytes": path.stat().st_size, "sha256": sha(path), "url": "https://github.com/LeyiGitHub/impo-device-integrations/releases/download/v2026.11.20/" + path.name})
    dump(REPO / "artifacts/releases.json", {"tag": "v2026.11.20", "artifacts": artifacts})

    files = []
    for path in sorted(REPO.rglob("*")):
        if not path.is_file():
            continue
        rel = path.relative_to(REPO).as_posix()
        if rel in resources or rel == "docs/REPOSITORY_MANIFEST.json" or rel.startswith(".github/workflows/") or any(p in {".git", "__pycache__", ".pytest_cache", ".venv"} for p in path.relative_to(REPO).parts):
            continue
        assert not path.is_symlink(), rel
        files.append({"path": rel, "bytes": path.stat().st_size, "sha256": sha(path)})
    dump(REPO / "docs/REPOSITORY_MANIFEST.json", files)
    manifest = REPO / "docs/REPOSITORY_MANIFEST.json"
    paths = [REPO / x["path"] for x in files] + [manifest]
    with (ASSETS / ARCHIVE_NAME).open("wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", fileobj=raw, mtime=0) as gz:
            with tarfile.open(fileobj=gz, mode="w") as archive:
                for path in sorted(paths):
                    data = path.read_bytes()
                    info = tarfile.TarInfo(path.relative_to(REPO).as_posix())
                    info.size = len(data)
                    info.mode = 0o755 if path.stat().st_mode & 0o111 else 0o644
                    info.mtime = 1795132800
                    archive.addfile(info, io.BytesIO(data))
    archive_hash = sha(ASSETS / ARCHIVE_NAME)
    workflow = """name: Engineering checks and source import

on:
  push:
    branches: [main]
  pull_request:
  workflow_dispatch:
    inputs:
      import_sources:
        description: Import the verified v2026.11.20 source snapshot into this repository
        type: boolean
        default: false

permissions:
  contents: read

jobs:
  checks:
    if: ${{ github.event_name != 'workflow_dispatch' || inputs.import_sources != true }}
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-python@v5
        with:
          python-version: '3.12'
      - name: Check repository structure and guide links
        run: |
          if [ -f tools/verify_repository.py ]; then
            python tools/verify_repository.py --structure-only
          else
            echo 'Source snapshot has not been imported yet.'
          fi
      - name: Install pinned test requirements
        if: ${{ hashFiles('bridge/requirements-impo-test.txt') != '' }}
        run: python -m pip install -r bridge/requirements-impo-test.txt
      - name: Run simulated core tests
        if: ${{ hashFiles('tools/run_core_tests.py') != '' }}
        run: python tools/run_core_tests.py

  import:
    if: ${{ github.event_name == 'workflow_dispatch' && inputs.import_sources == true }}
    runs-on: ubuntu-24.04
    permissions:
      contents: write
    concurrency:
      group: initial-source-import
      cancel-in-progress: false
    steps:
      - uses: actions/checkout@v4
        with:
          ref: ${{ github.sha }}
          fetch-depth: 0
      - name: Download the pinned source asset from this repository
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          mkdir -p "$RUNNER_TEMP/impo-source"
          gh release download v2026.11.20 --repo "$GITHUB_REPOSITORY" \\
            --pattern 'ARCHIVE_NAME' --dir "$RUNNER_TEMP/impo-source"
          echo "ARCHIVE_HASH  $RUNNER_TEMP/impo-source/ARCHIVE_NAME" | sha256sum --check
      - name: Extract regular source files with path checks
        run: |
          python3 - <<'PY'
          import os
          from pathlib import Path, PurePosixPath
          import tarfile
          root = Path.cwd().resolve()
          archive = Path(os.environ['RUNNER_TEMP']) / 'impo-source/ARCHIVE_NAME'
          with tarfile.open(archive, 'r:gz') as tar:
              members = tar.getmembers()
              for m in members:
                  p = PurePosixPath(m.name)
                  if (not m.isfile() or p.is_absolute() or '..' in p.parts
                          or '.git' in p.parts or m.name.startswith('.github/workflows/')):
                      raise SystemExit('Unexpected archive path: ' + m.name)
              tar.extractall(root, members=members, filter='data')
          PY
          python3 tools/verify_repository.py
      - name: Commit source snapshot to main without force
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          python3 - <<'PY'
          import json
          from pathlib import Path
          import subprocess
          paths = [r['path'] for r in json.loads(Path('docs/REPOSITORY_MANIFEST.json').read_text())]
          paths.append('docs/REPOSITORY_MANIFEST.json')
          subprocess.run(['git', '--literal-pathspecs', 'add', '-f', '--', *paths], check=True)
          PY
          if ! git diff --cached --quiet; then
            git config user.name 'github-actions[bot]'
            git config user.email '41898282+github-actions[bot]@users.noreply.github.com'
            git commit -m 'Organize IMPO integrations: ESP32, bridge, ListenAI and Reachy'
            git push origin HEAD:main
          fi
          # Align the newly created archive tag with its imported source commit.
          # Only fast-forward this tag from the exact initial repository commit.
          OLD_TAG=$(gh api "repos/$GITHUB_REPOSITORY/git/ref/tags/v2026.11.20" --jq '.object.sha')
          NEW_TAG=$(git rev-parse HEAD)
          if [ "$OLD_TAG" = 'a0a60438ef4d917bf5625a5eae18ea8c835fdf2a' ]; then
            gh api --method PATCH "repos/$GITHUB_REPOSITORY/git/refs/tags/v2026.11.20" \\
              -f sha="$NEW_TAG" -F force=false
          elif [ "$OLD_TAG" != "$NEW_TAG" ]; then
            echo 'Tag changed independently; leaving it unchanged.'
            exit 1
          fi
""".replace("ARCHIVE_NAME", ARCHIVE_NAME).replace("ARCHIVE_HASH", archive_hash)
    path = REPO / ".github/workflows/engineering.yml"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(workflow)
    checksums = []
    for path in sorted(ASSETS.iterdir()):
        if path.is_file() and path.name not in {"SHA256SUMS.txt", "RELEASE_NOTES.md"}:
            checksums.append(f"{sha(path)}  {path.name}\n")
    (ASSETS / "SHA256SUMS.txt").write_text("".join(checksums))
    dump(BASE / "repository-build.json", {"snapshot_files": len(files), "source_archive": ARCHIVE_NAME, "bytes": (ASSETS / ARCHIVE_NAME).stat().st_size, "sha256": archive_hash, "release_assets": [p.name for p in sorted(ASSETS.iterdir())]})
    print((BASE / "repository-build.json").read_text())


if __name__ == "__main__":
    main()
