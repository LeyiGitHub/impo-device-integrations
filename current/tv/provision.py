"""Deliver only the new TV's issued device pairing over an authorized ADB transport."""
import argparse
import json
import socket
import struct
import subprocess
from pathlib import Path

parser = argparse.ArgumentParser()
parser.add_argument("--adb", required=True)
parser.add_argument("--serial", required=True)
parser.add_argument("--pairing", required=True, type=Path)
parser.add_argument("--identity", required=True, type=Path)
parser.add_argument("--display-name", default="客厅小米电视")
args = parser.parse_args()
identity = json.loads(args.identity.read_text())
pair = json.loads(args.pairing.read_text())
if pair["node_id"] != identity["node_id"] or pair["display_name"] != args.display_name:
    raise SystemExit("Incorrect TV enrollment")
pair["product_id"] = identity["product_id"]
raw = json.dumps(pair).encode()
adb = [args.adb, "-s", args.serial]
port = int(subprocess.check_output(adb + ["forward","tcp:0","localabstract:cn.itoy.impo.tv.enroll"]))
try:
    with socket.create_connection(("127.0.0.1",port), timeout=5) as client:
        client.sendall(struct.pack(">I",len(raw)) + raw)
        if client.recv(1) != b"\x01":
            raise SystemExit("TV did not acknowledge credential storage")
    print("TV acknowledged storage of its own pairing")
finally:
    subprocess.run(adb + ["forward","--remove","tcp:"+str(port)], check=True)
