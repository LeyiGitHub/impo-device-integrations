"""Feed the selected Xiaomi MiBeacon into Home Assistant's Bluetooth integration."""
import asyncio
import re

from bluetooth_data_tools import monotonic_time_coarse
from habluetooth import BaseHaRemoteScanner
import voluptuous as vol

from homeassistant.components import bluetooth
from homeassistant.const import EVENT_HOMEASSISTANT_STOP
from homeassistant.core import callback

from .relay import SensorRelay

DOMAIN = "echoear_mibeacon"
MI_SERVICE = "0000fe95-0000-1000-8000-00805f9b34fb"
MAC = vol.Match(re.compile(r"^(?:[0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$"))
CONFIG_SCHEMA = vol.Schema({
    DOMAIN: vol.Schema({
        vol.Required("receiver_mac"): MAC,
        vol.Required("sensor_mac"): MAC,
        vol.Required("relay_key"): vol.Match(re.compile(r"^[0-9A-Fa-f]{64}$")),
    })
}, extra=vol.ALLOW_EXTRA)


async def async_setup(hass, config):
    settings = config[DOMAIN]
    address = settings["sensor_mac"].upper()
    scanner = BaseHaRemoteScanner(
        settings["receiver_mac"].upper(), "EchoEar-2ST", connectable=False
    )

    @callback
    def on_sample(rssi, service):
        scanner._async_on_advertisement(
            address, rssi, None, [MI_SERVICE], {MI_SERVICE: service}, {}, None,
            {}, monotonic_time_coarse()
        )

    protocol = SensorRelay(bytes.fromhex(settings["relay_key"]),
                           bytes.fromhex(address.replace(":", "")), on_sample)
    transport, _ = await asyncio.get_running_loop().create_datagram_endpoint(
        lambda: protocol, local_addr=("0.0.0.0", 33195)
    )
    try:
        unregister = bluetooth.async_register_scanner(hass, scanner, source_domain=DOMAIN)
        try:
            stop_scanner = scanner.async_setup()
        except Exception:
            unregister()
            raise
    except Exception:
        transport.close()
        raise

    @callback
    def stop(_event):
        transport.close()
        stop_scanner()
        unregister()

    hass.bus.async_listen_once(EVENT_HOMEASSISTANT_STOP, stop)
    return True
