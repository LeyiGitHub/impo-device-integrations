#!/usr/bin/env python3
"""Deploy/manage the restricted mobile Gadget, using the owner's SSH login.

uv run --python 3.12 --with paramiko python setup_reachy_gadget.py deploy
All remote files/services are owned by pollen; no sudo or generic SDK installer.
"""
import argparse
import getpass
import hashlib
import json
from pathlib import Path
import shlex
import tarfile
import uuid
from urllib.parse import urlsplit

import paramiko
from reachy_bridge import ROOT, STATE, CONFIG, local_url

REMOTE = "/home/pollen/.local/share/impo-reachy/gadget"
PYTHON = REMOTE + "/venv/bin/python"
SCRIPT = REMOTE + "/reachy_gadget.py"
UNIT_NAME = "impo-reachy-gadget.service"


def run(client, args, data=None, timeout=180, allow_failure=False):
    stdin, stdout, stderr = client.exec_command(shlex.join(args), timeout=timeout)
    if data is not None:
        stdin.write(data)
        stdin.flush()
    stdin.channel.shutdown_write()
    output = stdout.read().decode(errors="replace")
    errors = stderr.read().decode(errors="replace")
    code = stdout.channel.recv_exit_status()
    if code and not allow_failure:
        raise RuntimeError((errors or output)[-4000:] or f"Command failed: {args[0]}")
    return code, output, errors


def deploy(client):
    code, output, _ = run(client, ["systemctl", "--user", "is-active", UNIT_NAME], allow_failure=True)
    if code == 0:
        raise RuntimeError("The Gadget service already runs; inspect status before planning an update")
    vendor = ROOT / "vendor/impo_gadget_sdk"
    upstream = json.loads((vendor / "UPSTREAM.json").read_text())
    from update_reachy_gadget_remote import FILES
    paths = [ROOT / name for name in sorted(FILES)]
    paths += [vendor / item["path"] for item in upstream["files"]]
    paths += [vendor / "UPSTREAM.json"]
    for item in upstream["files"]:
        data = (vendor / item["path"]).read_bytes()
        git_sha = hashlib.sha1(b"blob " + str(len(data)).encode() + b"\0" + data).hexdigest()
        if git_sha != item["sha"]:
            raise RuntimeError("Vendored upstream hash mismatch: " + item["path"])
    STATE.mkdir(exist_ok=True)
    archive = STATE / "gadget-source.tar.gz"
    with tarfile.open(archive, "w:gz") as tar:
        for path in paths:
            tar.add(path, arcname=str(path.relative_to(ROOT)), recursive=False)
    run(client, ["mkdir", "-p", REMOTE])
    sftp = client.open_sftp()
    try:
        sftp.put(str(archive), REMOTE + "/source.tar.gz")
    finally:
        sftp.close()
    print("Uploaded restricted Gadget source; extracting into its own directory", flush=True)
    extraction = (
        "import tarfile\n"
        f"with tarfile.open({REMOTE + '/source.tar.gz'!r}) as t:\n"
        f" t.extractall({REMOTE!r},filter='data')\n"
    )
    run(client, ["/usr/bin/python3", "-"], extraction)
    manifest = {str(p.relative_to(ROOT)): hashlib.sha256(p.read_bytes()).hexdigest() for p in paths}
    verify = ("from pathlib import Path\nimport hashlib,json\n"
              f"root=Path({REMOTE!r})\nexpected=json.loads({json.dumps(manifest)!r})\n"
              "assert all(hashlib.sha256((root/p).read_bytes()).hexdigest()==h for p,h in expected.items())\n"
              "print('Remote source hashes verified')\n")
    print(run(client, ["/usr/bin/python3", "-"], verify)[1].strip(), flush=True)
    print("Creating an isolated venv using system Bluetooth/GStreamer libraries", flush=True)
    run(client, ["/usr/bin/python3", "-m", "venv", "--system-site-packages", REMOTE + "/venv"])
    print("Installing only the upstream hash-pinned WebSocket dependency", flush=True)
    _, output, _ = run(client, [PYTHON, "-m", "pip", "install", "--require-hashes", "--no-deps", "-r",
                               REMOTE + "/vendor/impo_gadget_sdk/linux/src/impogadget/data/requirements.lock"])
    print(output[-1200:], flush=True)
    print(run(client, [PYTHON, SCRIPT, "execute", "device.health"], "{}")[1].strip(), flush=True)
    # Create the persistent identity before starting another process that may
    # load it, so first setup cannot race two independently generated names.
    print(run(client, [PYTHON, SCRIPT, "info"])[1].strip(), flush=True)
    unit = (
        "[Unit]\nDescription=Impo restricted Reachy Mini Gadget\n"
        "[Service]\nType=simple\n"
        f"WorkingDirectory={REMOTE}\nExecStart={PYTHON} {SCRIPT} run\n"
        "Environment=PYTHONUNBUFFERED=1\nUMask=0077\nNoNewPrivileges=yes\n"
        "Restart=on-failure\nRestartSec=5\nKillMode=control-group\nTimeoutStopSec=8\n"
        "[Install]\nWantedBy=default.target\n"
    )
    run(client, ["mkdir", "-p", "/home/pollen/.config/systemd/user"])
    sftp = client.open_sftp()
    try:
        with sftp.open("/home/pollen/.config/systemd/user/" + UNIT_NAME, "w") as file:
            file.write(unit)
    finally:
        sftp.close()
    run(client, ["systemctl", "--user", "daemon-reload"])
    run(client, ["systemctl", "--user", "enable", "--now", UNIT_NAME])
    print(run(client, [PYTHON, SCRIPT, "info"])[1].strip(), flush=True)
    print(run(client, ["loginctl", "show-user", "pollen", "-p", "Linger"])[1].strip(), flush=True)


def update(client):
    from update_reachy_gadget_remote import FILES
    staging = REMOTE + "/.update-" + uuid.uuid4().hex
    run(client, ["mkdir", "-m", "700", staging])
    for parent in sorted({str(Path(name).parent) for name in FILES} - {"."}):
        run(client, ["mkdir", "-p", "-m", "700", staging + "/" + parent])
    sftp = client.open_sftp()
    try:
        manifest = {}
        for name in FILES:
            data = (ROOT / name).read_bytes()
            manifest[name] = hashlib.sha256(data).hexdigest()
            sftp.put(str(ROOT / name), staging + "/" + name)
        sftp.put(str(ROOT / "update_reachy_gadget_remote.py"), staging + "/update.py")
        with sftp.open(staging + "/manifest.json", "w") as file:
            file.write(json.dumps(manifest))
    finally:
        sftp.close()
    print("Staged update; checking source hashes and acquiring the Gadget movement lock", flush=True)
    print(run(client, [PYTHON, staging + "/update.py", REMOTE, staging], timeout=45)[1].strip(), flush=True)
    print(run(client, [PYTHON, SCRIPT, "info"])[1].strip(), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("deploy", "update", "pair", "status", "stop"))
    args = parser.parse_args()
    host = urlsplit(local_url(json.loads(CONFIG.read_text())["url"])).hostname
    client = paramiko.SSHClient()
    client.load_host_keys(str(STATE / "camera_known_hosts"))
    client.set_missing_host_key_policy(paramiko.RejectPolicy())
    password = getpass.getpass("Robot SSH password: ")
    try:
        client.connect(host, username="pollen", password=password, look_for_keys=False,
                       allow_agent=False, timeout=5, auth_timeout=5)
        del password
        if args.action == "deploy":
            deploy(client)
        elif args.action == "update":
            update(client)
        elif args.action == "pair":
            print(run(client, [PYTHON, SCRIPT, "info"])[1].strip(), flush=True)
            print(run(client, ["systemd-run", "--user", "--unit=impo-reachy-pair", "--collect",
                               "--service-type=exec", "--property=RuntimeMaxSec=650",
                               "--property=TimeoutStopSec=8", "--working-directory=" + REMOTE,
                               PYTHON, SCRIPT, "pair", "--timeout", "600"])[1].strip(), flush=True)
        elif args.action == "stop":
            run(client, ["systemctl", "--user", "stop", UNIT_NAME])
        else:
            print(run(client, [PYTHON, SCRIPT, "info"])[1].strip())
            print(run(client, ["systemctl", "--user", "is-active", UNIT_NAME], allow_failure=True)[1].strip())
            for name in (UNIT_NAME, "impo-reachy-pair.service"):
                print(run(client, ["journalctl", "_SYSTEMD_USER_UNIT=" + name,
                                   "--no-pager", "-n", "15"])[1].strip())
    finally:
        client.close()


if __name__ == "__main__":
    main()
