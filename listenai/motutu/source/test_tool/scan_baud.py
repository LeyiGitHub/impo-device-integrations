"""Scan baud rates: for each, auto-reset (esp32-style) then capture without
clearing the buffer. Find which baud produces real console output.

Usage: python scan_baud.py [COM_PORT]
"""
import sys
import time
import serial

PORT = sys.argv[1] if len(sys.argv) > 1 else "COM3"
BAUDS = [921600, 1152000, 1500000, 1000000, 2000000, 9600, 115200, 57600, 460800, 750000]

def open_port(baud):
    s = serial.Serial()
    s.port = PORT
    s.baudrate = baud
    s.timeout = 0.3
    try:
        s.open()
        return s
    except Exception as e:
        print(f"[!] open @ {baud}: {e}")
        return None

def esp32_reset(s):
    # esp32-style: DTR=0,RTS=1 then DTR=1,RTS=0
    s.dtr = False
    s.rts = True
    time.sleep(0.1)
    s.dtr = True
    s.rts = False
    time.sleep(0.05)

results = []
for baud in BAUDS:
    s = open_port(baud)
    if s is None:
        continue
    # discard stale
    time.sleep(0.05)
    s.read(s.in_waiting or 4096)
    esp32_reset(s)
    t0 = time.time()
    buf = bytearray()
    while time.time() - t0 < 8.0:
        data = s.read(4096)
        if data:
            buf += data
    s.close()
    printable = sum(1 for b in buf if 32 <= b < 127 or b in (9, 10, 13))
    print(f"[@{baud:>8}] got {len(buf)} bytes, printable {printable}")
    if buf:
        with open(f"boot_{baud}.bin", "wb") as f:
            f.write(buf)
        results.append((baud, len(buf), printable, bytes(buf)))
    time.sleep(0.3)

# Pick the baud with most printable bytes
if results:
    results.sort(key=lambda r: r[2], reverse=True)
    best = results[0]
    print(f"\n[***] BEST baud={best[0]} bytes={best[1]} printable={best[2]}")
    print("--- preview ---")
    print(best[3][:1200].decode("utf-8", errors="replace"))
    with open("boot_log.txt", "wb") as f:
        f.write(best[3])
    print("\n[***] saved -> boot_log.txt")
else:
    print("\n[X] No baud produced any output. Device may be fully hung or console not on this UART.")
