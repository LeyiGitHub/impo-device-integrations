#!/usr/bin/env python3
"""Passive capture for this exact Cube MAC; never resets, writes commands or opens LS26."""
import argparse
import datetime
import os
from pathlib import Path
import re
import signal
import subprocess
import termios
import time
from serial.tools.list_ports import comports


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("name", help="New private evidence filename, without extension")
    parser.add_argument("--seconds", type=int, default=1800)
    args = parser.parse_args()
    if not re.fullmatch(r"[a-zA-Z0-9_-]+", args.name) or not 1 <= args.seconds <= 3600:
        parser.error("Use a simple filename and 1–3600 seconds")
    os.umask(0o077)
    evidence = Path(__file__).resolve().parents[2] / ".impo-devices/xiaozhi/evidence"
    evidence.mkdir(parents=True, exist_ok=True)
    path = evidence / (args.name + ".log")
    stop = False

    def finish(*_):
        nonlocal stop
        stop = True

    signal.signal(signal.SIGTERM, finish)
    signal.signal(signal.SIGINT, finish)
    fd = None
    end = time.monotonic() + args.seconds
    with path.open("xb", buffering=0) as out:
        path.with_suffix(".pid").write_text(str(os.getpid()))

        def log(data):
            out.write(datetime.datetime.now(datetime.timezone.utc).isoformat().encode() + b" " + data)

        try:
            while not stop and time.monotonic() < end:
                if fd is None:
                    ports = [p.device for p in comports() if p.vid == 0x303a and p.pid == 0x1001
                             and (p.serial_number or "").lower() == "30:ed:a0:ba:26:f4"]
                    if len(ports) != 1:
                        time.sleep(1)
                        continue
                    # A passive reader can steal esptool's ROM reply bytes.
                    # Never attach while any other process owns this exact port.
                    owners = subprocess.run(["lsof", "-Fp", ports[0]],
                                            capture_output=True, text=True)
                    if owners.returncode not in (0, 1) or owners.stdout.strip():
                        time.sleep(1)
                        continue
                    try:
                        fd = os.open(ports[0], os.O_RDONLY | os.O_NOCTTY | os.O_NONBLOCK)
                        attrs = termios.tcgetattr(fd)
                        attrs[2] &= ~termios.HUPCL
                        termios.tcsetattr(fd, termios.TCSANOW, attrs)
                        log(b"CAPTURE attached exact MAC, passive\n")
                    except OSError:
                        if fd is not None:
                            os.close(fd)
                        fd = None
                        time.sleep(1)
                        continue
                try:
                    data = os.read(fd, 8192)
                except BlockingIOError:
                    time.sleep(.05)
                    continue
                except OSError as error:
                    log(("CAPTURE USB lost errno " + str(error.errno) + "\n").encode())
                    os.close(fd)
                    fd = None
                    continue
                if data:
                    log(data)
                else:
                    time.sleep(.05)
        finally:
            if fd is not None:
                os.close(fd)
            log(b"CAPTURE finished\n")


if __name__ == "__main__":
    main()
