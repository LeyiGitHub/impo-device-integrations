#!/usr/bin/env python3
"""Own the Watcher UART with explicit inactive DTR/RTS; commands use a file queue."""
import argparse
import json
import os
from pathlib import Path
import termios
import time

import serial


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    parser.add_argument("--reset", action="store_true")
    parser.add_argument("--sync-reset", action="store_true", help="Identify ROM and restart without writing flash")
    parser.add_argument("--seconds", type=int, default=900)
    args = parser.parse_args()
    if args.port != "/dev/cu.usbmodem56D50207233":
        raise SystemExit("This diagnostic tool is restricted to the identified Watcher ESP32 port")
    os.umask(0o077)
    args.evidence.mkdir(mode=0o700, parents=True, exist_ok=False)
    queue = args.evidence / "queue.jsonl"
    queue.touch()
    if args.sync_reset:
        import esptool
        esp = esptool.detect_chip(args.port, baud=115200, connect_attempts=2)
        mac = ":".join(f"{x:02x}" for x in esp.read_mac())
        if esp.CHIP_NAME != "ESP32-S3" or mac != "8c:bf:ea:8f:3a:2c":
            esp._port.close()
            raise RuntimeError("Unexpected physical device")
        print("ROM identity verified; no flash writes", flush=True)
        s = esp._port
        esp.hard_reset()
        s.timeout = .05
    else:
        s = serial.Serial(port=None, baudrate=115200, timeout=.05, rtscts=False, dsrdtr=False, exclusive=True)
        s.dtr = False
        s.rts = False
        s.port = args.port
        s.open()
    attrs = termios.tcgetattr(s.fd)
    attrs[2] &= ~termios.HUPCL
    termios.tcsetattr(s.fd, termios.TCSANOW, attrs)
    s.dtr = False
    s.rts = False
    s.reset_input_buffer()
    s.reset_output_buffer()
    if args.reset:
        s.rts = True
        time.sleep(.12)
        s.rts = False
    print("UART owned at 115200, DTR/RTS inactive; file command queue ready", flush=True)
    consumed = 0
    started = time.monotonic()
    try:
        with (args.evidence / "serial.log").open("ab") as log, (args.evidence / "sent.jsonl").open("a") as sent:
            while time.monotonic() - started < args.seconds and not (args.evidence / "stop").exists():
                data = s.read(max(1, s.in_waiting))
                if data:
                    log.write(data)
                    log.flush()
                lines = queue.read_text().splitlines()
                while consumed < len(lines) and time.monotonic() - started > 25:
                    item = json.loads(lines[consumed])
                    if "raw" in item:
                        if item["raw"] != "m":
                            raise RuntimeError("Only the documented built-in MP3 test key is allowed")
                        s.write(b"m")
                        s.flush()
                        item["sent_unix"] = time.time()
                        sent.write(json.dumps(item, ensure_ascii=False) + "\n")
                        sent.flush()
                        consumed += 1
                        print("Sent built-in MP3 test", item.get("id", consumed), flush=True)
                        continue
                    cmd = item["line"]
                    if not (cmd in ["status", "power", "snap", "chat.cancel"] or cmd.startswith(("run=", "chat=", "chat+="))):
                        raise RuntimeError("Unsupported console command")
                    if "\n" in cmd or "\r" in cmd or len(cmd.encode()) > 900:
                        raise RuntimeError("Invalid console line")
                    s.write(b"\n\n")
                    s.flush()
                    time.sleep(.1)
                    data = b">" + cmd.encode() + b"\n"
                    for pos in range(0, len(data), 64):
                        chunk = data[pos:pos + 64]
                        if s.write(chunk) != len(chunk):
                            raise RuntimeError("Short write; acceptance unknown")
                        s.flush()
                        time.sleep(len(chunk) * 10 / 115200)
                    item["sent_unix"] = time.time()
                    sent.write(json.dumps(item, ensure_ascii=False) + "\n")
                    sent.flush()
                    consumed += 1
                    print("Sent console command", item.get("id", consumed), flush=True)
    finally:
        s.dtr = False
        s.rts = False
        s.close()


if __name__ == "__main__":
    main()
