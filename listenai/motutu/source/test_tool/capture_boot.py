"""Capture console via FTDI adapter (COM3). Try auto-reset (ESP32-style and
inverted), then listen for a long window. Writes to boot_log.txt (unbuffered).

Usage: python capture_boot.py [COM_PORT] [SECONDS] [BAUD]
"""
import sys
import time
import serial

PORT = sys.argv[1] if len(sys.argv) > 1 else "COM3"
SECONDS = int(sys.argv[2]) if len(sys.argv) > 2 else 120
BAUD = int(sys.argv[3]) if len(sys.argv) > 3 else 921600
out_path = "boot_log.txt"

try:
    ser = serial.Serial()
    ser.port = PORT
    ser.baudrate = BAUD
    ser.timeout = 0.3
    ser.open()
except Exception as e:
    print(f"[X] open {PORT} failed: {e}")
    sys.exit(1)

ser.reset_input_buffer()

# Try several auto-reset sequences (different boards wire DTR/RTS differently).
print("[*] Attempting auto-reset via DTR/RTS...")
for label, seq in [
    ("esp32-style", [(False, True), (True, False)]),
    ("inverted", [(True, False), (False, True)]),
    ("dtr-pulse", [(False, False), (True, True), (False, False)]),
]:
    try:
        for dtr, rts in seq:
            ser.dtr = dtr
            ser.rts = rts
            time.sleep(0.05)
        time.sleep(0.2)
        peek = ser.read(256)
        if peek:
            print(f"[+] Auto-reset '{label}' produced {len(peek)} bytes!")
            with open(out_path, "wb") as f:
                f.write(peek)
            # continue listening below with this data
            break
    except Exception as e:
        print(f"[!] {label}: {e}")

ser.reset_input_buffer()
print(f"[*] Listening {SECONDS}s @ {BAUD} on {PORT} -> {out_path}")
print("[*] >>> IF NO AUTO-RESET, PRESS RESET ON THE BOARD NOW <<<")
start = time.time()
total = 0
mode = "ab" if total else "wb"
with open(out_path, "wb") as f:
    f.write(f"=== capture @ {BAUD} {time.strftime('%H:%M:%S')} ===\n".encode())
    while time.time() - start < SECONDS:
        data = ser.read(4096)
        if data:
            f.write(data)
            f.flush()
            sys.stdout.write(data.decode("utf-8", errors="replace"))
            sys.stdout.flush()
            total += len(data)
ser.close()
print(f"\n[*] Done. {total} bytes -> {out_path}")
