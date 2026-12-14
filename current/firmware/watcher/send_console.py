#!/usr/bin/env python3
"""Send one diagnostic console line without toggling DTR/RTS (macOS only).

A separate passive monitor must collect replies. This is a bench tool, not
the device's runtime bridge or a replacement for authenticated IMPO commands.
"""
import argparse
import array
import fcntl
import os
import termios
import time

from serial.serialposix import IOSSIOSPEED


def main():
    raise SystemExit("Historical one-shot UART helper is disabled. Use console_session.py with a single UART owner and captured replies.")


def historical_main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", required=True)
    parser.add_argument("command")
    args = parser.parse_args()
    allowed = {"status", "power", "snap", "chat.cancel"}
    runs = {"display.show_text", "display.show_animation", "avatar.cheer",
            "speaker.set_volume", "speaker.beep", "speaker.play_url",
            "speaker.say", "speaker.stop", "speaker.status", "voice.configure"}
    cmd = args.command
    ok = cmd in allowed or cmd.startswith("chat=")
    if cmd.startswith("run="):
        ok = cmd[4:].split(" ", 1)[0] in runs
    if not ok or "\n" in cmd or "\r" in cmd or len(cmd.encode()) > 900:
        raise SystemExit("Unsupported diagnostic command or line length")
    if args.port != "/dev/cu.usbmodem56D50207233":
        raise SystemExit("This bench tool is restricted to the identified Watcher port")
    fd = os.open(args.port, os.O_RDWR | os.O_NOCTTY | os.O_NONBLOCK)
    try:
        attrs = termios.tcgetattr(fd)
        attrs[0] = attrs[1] = attrs[3] = 0
        attrs[2] = (attrs[2] & ~(termios.HUPCL | termios.PARENB | termios.CSTOPB | termios.CSIZE)) | termios.CS8 | termios.CLOCAL | termios.CREAD
        attrs[4] = attrs[5] = termios.B115200
        attrs[6][termios.VMIN] = attrs[6][termios.VTIME] = 0
        termios.tcsetattr(fd, termios.TCSANOW, attrs)
        fcntl.ioctl(fd, IOSSIOSPEED, array.array("i", [115200]), 1)
        os.write(fd, b"\n\n")
        termios.tcdrain(fd)
        time.sleep(.1)
        payload = b">" + cmd.encode() + b"\n"
        for pos in range(0, len(payload), 64):
            chunk = payload[pos:pos + 64]
            if os.write(fd, chunk) != len(chunk):
                raise RuntimeError("Short console write; acceptance is unknown")
            termios.tcdrain(fd)
            time.sleep(len(chunk) * 10 / 115200)
        print("Diagnostic line sent; inspect the monitor for its result")
    finally:
        os.close(fd)


if __name__ == "__main__":
    main()
