#!/usr/bin/env python3
"""Read Reachy Mini network status over BLE, using its official protocol.

Optional diagnostic: uv run --python 3.12 --with bleak python reachy_ble_status.py
The PIN is prompted at the terminal, never saved or passed on the command line.
"""
import argparse
import asyncio
import getpass
import json
import re

from bleak import BleakClient, BleakScanner

SERVICE = "12345678-1234-5678-1234-56789abcdef0"
COMMAND = "12345678-1234-5678-1234-56789abcdef1"
RESPONSE = "12345678-1234-5678-1234-56789abcdef2"
NETWORK = "12345678-1234-5678-1234-56789abcdef4"


async def inspect(address=None):
    devices = await BleakScanner.discover(timeout=15, return_adv=True)
    candidates = []
    for device, adv in devices.values():
        name = adv.local_name or device.name or ""
        if "reachy" in name.lower() or SERVICE in adv.service_uuids:
            if not address or device.address == address:
                candidates.append(device)
    if len(candidates) != 1:
        return {"ok": False, "error": "No unique Reachy Mini found nearby",
                "nearby_ble_count": len(devices),
                "candidates": [{"name": d.name, "address": d.address} for d in candidates]}
    device = candidates[0]
    print("Connecting to " + (device.name or device.address), flush=True)
    async with BleakClient(device, timeout=15) as client:
        if not client.services.get_characteristic(COMMAND):
            raise RuntimeError("Device does not expose the official Reachy command service")
        pin = getpass.getpass("Robot PIN (last 5 serial digits): ")
        if not re.fullmatch(r"[0-9]{5}", pin):
            raise ValueError("PIN must contain exactly five digits")
        notifications = asyncio.Queue()

        def notified(sender, data):
            notifications.put_nowait(bytes(data).decode("utf-8", errors="replace"))

        await client.start_notify(RESPONSE, notified)

        async def exchange(command):
            while not notifications.empty():
                notifications.get_nowait()
            await client.write_gatt_char(COMMAND, command.encode(), response=True)
            await asyncio.sleep(0.2)
            response = bytes(await client.read_gatt_char(RESPONSE)).decode("utf-8", errors="replace")
            if response != "OK: working":
                return response
            deadline = asyncio.get_running_loop().time() + 12
            while asyncio.get_running_loop().time() < deadline:
                try:
                    response = await asyncio.wait_for(notifications.get(), timeout=1)
                except asyncio.TimeoutError:
                    response = bytes(await client.read_gatt_char(RESPONSE)).decode("utf-8", errors="replace")
                if response != "OK: working":
                    return response
            raise TimeoutError("Robot did not return network status")

        auth = await exchange("PIN_" + pin)
        del pin
        if auth.strip() != "OK: Connected":
            return {"ok": False, "error": "Robot did not accept authentication", "response": auth}
        result = {"ok": True, "device": device.name, "address": device.address}
        if client.services.get_characteristic(NETWORK):
            result["network"] = bytes(await client.read_gatt_char(NETWORK)).decode("utf-8", errors="replace")
        reply = await exchange("WIFI_STATUS")
        try:
            result["wifi"] = json.loads(reply)
        except json.JSONDecodeError:
            result["wifi_response"] = reply
            if not result.get("network"):
                result["ok"] = False
        await client.stop_notify(RESPONSE)
        return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--device", help="Select one discovered device by its macOS BLE UUID")
    args = parser.parse_args()
    try:
        result = asyncio.run(inspect(args.device))
    except (Exception, KeyboardInterrupt) as e:
        result = {"ok": False, "error": type(e).__name__ + ": " + str(e)}
    print(json.dumps(result, ensure_ascii=False, indent=2))
    return 0 if result["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
