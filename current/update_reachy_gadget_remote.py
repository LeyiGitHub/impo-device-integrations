"""Update only our Gadget service while holding its existing movement lock."""
from datetime import datetime, timezone
import fcntl
import hashlib
import json
from pathlib import Path
import py_compile
import shutil
import subprocess
import sys

FILES = {"reachy_gadget.py", "reachy_link.py", "reachy_bridge.py", "reachy_motion.py", "reachy_watch.py", "watch_sensor_remote.py", "camera_capture_remote.py", "reachy_extras.py", "reachy_uplink.py", "reachy_story.py", "impo_devices/core.py"}
FILES |= {"impo_devices/" + name for name in ("__init__.py", "sdk.py", "link.py", "authorize.py", "turns.py", "chat.py", "delegation.py", "delegation_link.py", "story.py")}
FILES.add('reachy_search.py')
FILES.update({'reachy_contract.py', 'reachy_open.py'})
FILES.add('reachy_impo_voice.py')
FILES.add('reachy_dispatch_mode.py')
FILES.add('reachy_dance_catalogue.py')
FILES.add('impo_devices/cloud_route.py')
UNIT = "impo-reachy-gadget.service"


def apply_update(root, staging):
    root, staging = Path(root).resolve(), Path(staging).resolve()
    if staging.parent != root or not staging.name.startswith(".update-"):
        raise RuntimeError("Unexpected update staging directory")
    manifest = json.loads((staging / "manifest.json").read_text())
    if set(manifest) != FILES:
        raise RuntimeError("Unexpected update files")
    for name, expected in manifest.items():
        source = staging / name
        if source.is_symlink() or source.parent.is_symlink() or (root / name).parent.is_symlink() or (root / name).is_symlink() or hashlib.sha256(source.read_bytes()).hexdigest() != expected:
            raise RuntimeError("Update checksum mismatch")
        py_compile.compile(str(source), doraise=True)
    state = root / ".bridge"
    state.mkdir(mode=0o700, exist_ok=True)
    with (state / "movement.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("A Gadget camera/motion operation is active; update not applied")
        backup = state / "backups" / datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%S.%fZ")
        backup.mkdir(parents=True, mode=0o700)
        existed = {name for name in FILES if (root / name).exists()}
        for name in existed:
            (backup / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(root / name, backup / name)
        subprocess.run(["systemctl", "--user", "stop", UNIT], check=True, timeout=15)
        try:
            for name in FILES:
                (root / name).parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                (staging / name).replace(root / name)
            subprocess.run(["systemctl", "--user", "start", UNIT], check=True, timeout=15)
            subprocess.run(["systemctl", "--user", "is-active", "--quiet", UNIT], check=True, timeout=5)
        except Exception:
            subprocess.run(["systemctl", "--user", "stop", UNIT], check=False, timeout=15)
            for name in FILES:
                if name in existed:
                    shutil.copy2(backup / name, root / name)
                else:
                    (root / name).unlink(missing_ok=True)
            subprocess.run(["systemctl", "--user", "start", UNIT], check=False, timeout=15)
            raise
        print(json.dumps({"ok": True, "backup": str(backup), "updated": sorted(FILES),
                          "pairing_preserved": True, "movement_lock_held": True}))


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit("Expected Gadget root and update staging directory")
    apply_update(sys.argv[1], sys.argv[2])
