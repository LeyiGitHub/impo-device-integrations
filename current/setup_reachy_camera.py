#!/usr/bin/env python3
"""One-time installation of a camera-only SSH key and IPC snapshot reader.

Run with: uv run --python 3.12 --with paramiko python setup_reachy_camera.py
"""
import getpass
import json
import os
from pathlib import Path
import shlex
import subprocess

import paramiko
from reachy_bridge import CONFIG, ROOT, STATE, local_url, atomic_json
from urllib.parse import urlsplit

REMOTE_SCRIPT = "/home/pollen/.local/share/impo-reachy/camera_capture.py"
REMOTE_PYTHON = "/venvs/mini_daemon/bin/python"


def main():
    host = urlsplit(local_url(json.loads(CONFIG.read_text())["url"])).hostname
    STATE.mkdir(exist_ok=True)
    os.chmod(STATE, 0o700)
    key = STATE / "camera_ed25519"
    if not key.exists():
        subprocess.run(["/usr/bin/ssh-keygen", "-q", "-t", "ed25519", "-N", "",
                        "-f", str(key), "-C", "impo-reachy-camera"], check=True)
    known_hosts = STATE / "camera_known_hosts"
    if not known_hosts.exists():
        raise RuntimeError("Verify and save the robot SSH host key before setup")
    client = paramiko.SSHClient()
    client.load_host_keys(str(known_hosts))
    client.set_missing_host_key_policy(paramiko.RejectPolicy())
    password = getpass.getpass("Robot SSH password: ")
    try:
        client.connect(host, username="pollen", password=password, look_for_keys=False,
                       allow_agent=False, timeout=5, auth_timeout=5)
        del password
        command = "mkdir -p /home/pollen/.local/share/impo-reachy /home/pollen/.ssh && chmod 700 /home/pollen/.ssh"
        _, out, err = client.exec_command(command, timeout=5)
        if out.channel.recv_exit_status():
            raise RuntimeError(err.read().decode())
        sftp = client.open_sftp()
        try:
            sftp.put(str(ROOT / "camera_capture_remote.py"), REMOTE_SCRIPT)
            sftp.chmod(REMOTE_SCRIPT, 0o600)
            auth_path = "/home/pollen/.ssh/authorized_keys"
            try:
                with sftp.open(auth_path) as f:
                    existing = f.read().decode()
            except FileNotFoundError:
                existing = ""
            public = key.with_suffix(".pub").read_text().strip()
            forced = shlex.quote(REMOTE_PYTHON) + " " + shlex.quote(REMOTE_SCRIPT)
            line = 'restrict,command="' + forced + '" ' + public
            if public.split()[1] not in existing:
                with sftp.open(auth_path, "a") as f:
                    f.write(("\n" if existing and not existing.endswith("\n") else "") + line + "\n")
            sftp.chmod(auth_path, 0o600)
        finally:
            sftp.close()
        atomic_json(STATE / "camera.json", {"host": host, "user": "pollen",
                    "key": str(key), "known_hosts": str(known_hosts),
                    "remote_script": REMOTE_SCRIPT, "remote_python": REMOTE_PYTHON})
        print(json.dumps({"ok": True, "camera_ssh_host": host,
                          "key_scope": "forced camera capture command only; no forwarding or PTY"}))
    finally:
        client.close()


if __name__ == "__main__":
    main()
