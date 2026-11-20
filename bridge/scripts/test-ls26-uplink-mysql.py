"""Run the uplink transaction test in a new, disposable loopback-only MySQL.

No online credentials or existing containers are modified. Requires the
already cached pinned test image; docker is instructed never to pull it.
"""
import argparse
import json
import os
from pathlib import Path
import secrets
import subprocess
import time

IMAGE = "mysql@sha256:b3b90af2a6552ae30c266fdb7d5dd55f3afb72404bb78d37fe8a23eb857fd3fb"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--gateway", type=Path, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    if args.evidence.exists():
        raise ValueError("evidence path must be new")
    suffix = secrets.token_hex(6)
    name, database = "ls26-uplink-it-" + suffix, "ls26_uplink_test_" + suffix
    password = secrets.token_urlsafe(32)
    env = dict(os.environ, MYSQL_ROOT_PASSWORD=password, MYSQL_PWD=password)
    evidence = {"kind": "isolated_real_mysql_uplink", "database": database, "image": IMAGE,
                "online_credentials_used": False, "physical_device_effect": False}

    def run(command, **kwargs):
        return subprocess.run(command, capture_output=True, text=True, env=env,
                              timeout=kwargs.pop("timeout", 30), **kwargs)

    created = False
    try:
        result = run(["docker", "run", "--pull=never", "-d", "--name", name, "--cpus", "1",
                      "--memory", "1g", "--pids-limit", "128", "--tmpfs", "/var/lib/mysql:rw,size=512m",
                      "-p", "127.0.0.1::3306", "-e", "MYSQL_ROOT_PASSWORD",
                      "-e", "MYSQL_DATABASE=" + database, IMAGE])
        if result.returncode:
            raise RuntimeError("isolated_container_create_failed")
        created = True
        for _ in range(40):
            result = run(["docker", "exec", "-e", "MYSQL_PWD", name, "mysql", "-uroot", "-Nse", "SELECT 1"])
            if result.returncode == 0:
                break
            time.sleep(1)
        else:
            raise RuntimeError("isolated_mysql_start_timeout")
        result = run(["docker", "exec", "-i", "-e", "MYSQL_PWD", name, "mysql", "-uroot", database],
                     input=(args.gateway / "deploy/sql/ls26-uplink.sql").read_text())
        if result.returncode:
            raise RuntimeError("isolated_schema_failed")
        port = run(["docker", "port", name, "3306"]).stdout.strip().rsplit(":", 1)[1]
        env["DEVICE_GATEWAY_LS26_UPLINK_TEST_MYSQL_DSN"] = (
            f"root:{password}@tcp(127.0.0.1:{port})/{database}?parseTime=true")
        result = run(["go", "test", "-race", "./internal/ls26uplink", "-run",
                      "TestMySQLUplinkConcurrentClaimAndRestart", "-count=1", "-v"],
                     cwd=args.gateway, timeout=90)
        evidence.update(exit_code=result.returncode, output=(result.stdout + result.stderr).replace(password, "[redacted]"))
    finally:
        if created:
            evidence["created_container_removed"] = run(["docker", "rm", "-f", name]).returncode == 0
        fd = os.open(args.evidence, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as file:
            json.dump(evidence, file, indent=2)
        print(json.dumps(evidence))
    return evidence.get("exit_code", 1)


if __name__ == "__main__":
    raise SystemExit(main())
