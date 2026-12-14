#!/usr/bin/env python3
"""Export an offline Xiaowei source without changing its identity or ledgers."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import sqlite3


def export(source, destination):
    source, destination = Path(source).resolve(), Path(destination).resolve()
    if destination.exists():
        raise ValueError("Destination must be new")
    with (source / "run.lock").open("a+") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        identity = json.loads((source / "identity.json").read_text())
        pairing = json.loads((source / "pairing.json").read_text())
        if identity["node_id"] != pairing["node_id"]:
            raise ValueError("Identity and pairing differ")
        with sqlite3.connect(f"file:{source / 'xiaowei-tasks.sqlite3'}?mode=ro", uri=True) as db:
            states = dict(db.execute("SELECT state,COUNT(*) FROM tasks GROUP BY state"))
        if set(states) - {"reply_received", "cancelled", "unknown", "failed", "expired", "rejected"}:
            raise ValueError("Source still has nonterminal tasks")
        destination.mkdir(mode=0o700, parents=True)
        files = ["identity.json", "pairing.json", "manifest.json", "product.json",
                 "published-story.json", "xiaowei-chat.json"]
        for name in files:
            path = source / name
            if path.exists():
                if path.is_symlink():
                    raise ValueError("Do not export symlinks")
                shutil.copy2(path, destination / name)
                (destination / name).chmod(0o600)
        counts = {}
        for name in ["xiaowei-tasks.sqlite3", "xiaowei-issued-tokens.sqlite3", "playback-operations.sqlite3"]:
            with sqlite3.connect(f"file:{source / name}?mode=ro", uri=True) as before:
                with sqlite3.connect(destination / name) as after:
                    before.backup(after)
                    if after.execute("PRAGMA integrity_check").fetchone()[0] != "ok":
                        raise ValueError("Exported ledger integrity failed")
                    tables = [r[0] for r in after.execute("SELECT name FROM sqlite_master WHERE type='table'")]
                    counts[name] = {}
                    for table in tables:
                        quoted = '"' + table.replace('"', '""') + '"'
                        original = before.execute("SELECT * FROM " + quoted).fetchall()
                        copied = after.execute("SELECT * FROM " + quoted).fetchall()
                        if original != copied:
                            raise ValueError("Ledger rows differ")
                        counts[name][table] = len(copied)
            (destination / name).chmod(0o600)
        hashes = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in destination.iterdir()}
        return {"node_id": identity["node_id"], "physical_device_id": identity["physical_device_id"],
                "task_states": states, "table_counts": counts, "files": hashes}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source")
    parser.add_argument("destination")
    parser.add_argument("--evidence", required=True)
    args = parser.parse_args()
    os.umask(0o077)
    result = export(args.source, args.destination)
    Path(args.evidence).write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps({"identity_preserved": True, "ledgers_verified": len(result["table_counts"])}))
