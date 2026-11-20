# ReSpeaker Remote Mic Sender

This is the lightweight firmware for the XIAO ESP32S3 mounted on the reSpeaker XVF3800 array.

It does not run Xiaozhi. It captures XVF3800 I2S PCM and streams 16 kHz mono PCM frames to the bound M5Stack Stack-chan firmware over authenticated UDP.

## Flow

```text
XVF3800 I2S firmware -> XIAO ESP32S3 -> authenticated UDP PCM frames -> M5Stack Stack-chan -> existing Xiaozhi AudioService
```

The phone app remains the controller. It should ask the M5Stack device to open a remote-mic pairing window through the existing MCP/device-tool channel, then the ReSpeaker sender binds to that M5 and stores the returned shared secret in NVS.

## Pairing and configuration

The sender stores Wi-Fi, pairing token, bound M5 ID, shared secret, and last M5 IP in NVS. Reflashing is not required for normal Wi-Fi or pairing changes.

1. On M5Stack Stack-chan, call `self.audio_remote_mic.start_pairing` or read `self.audio_remote_mic.get_status`. The response includes the fixed `pairing_token`, `m5_id`, and the UDP ports.
2. If the ReSpeaker sender has no Wi-Fi config, or Wi-Fi connection fails, it starts an open SoftAP named `ReSpeaker-Mic-xxxx`.
3. Connect a phone or computer to that SoftAP and open `http://192.168.4.1`.
4. Enter the office Wi-Fi SSID/password and the M5 pairing token, then save.
5. The sender reboots, joins Wi-Fi, broadcasts a bind request with `mic_id + pairing_token`, receives `m5_id + mic_secret`, and then streams only to that bound M5.

Useful M5 tools:

| Tool | Purpose |
| --- | --- |
| `self.audio_remote_mic.start_pairing` | Returns the fixed M5-derived pairing token |
| `self.audio_remote_mic.get_status` | Shows bound mic ID, ports, and pairing state |
| `self.audio_remote_mic.clear_binding` | Clears the current bound mic |

Packet format is `RSM2`: PCM16 mono, 16 kHz, with source/target ID hashes and a truncated HMAC-SHA256 auth tag.

## Pins

| Signal | XIAO ESP32S3 GPIO |
| --- | --- |
| I2S BCLK | GPIO8 |
| I2S WS/LRCK | GPIO7 |
| I2S DIN | GPIO43 |

## Build

```bash
idf.py set-target esp32s3
idf.py menuconfig
idf.py build
idf.py -p /dev/cu.usbmodemXXXX flash monitor
```

Set `ReSpeaker Remote Mic Sender -> Wi-Fi SSID/password` before flashing.

Those menuconfig values are only bootstrap defaults. After the first boot, use the SoftAP configuration page for changes.
