"""Install the optional app module into the pinned official firmware source.

Changes source files only. Never flashes, resets, changes cloud configuration,
or writes device credentials. Build and hardware acceptance remain separate.
"""
import argparse
import ipaddress
import json
import re
from pathlib import Path
import shutil
import subprocess
from urllib.parse import urlsplit

BASE = "76ce8f9bd6301ea4b379a25297c57fa02833393f"


def install(source, media_origin, network_host=None):
    source = Path(source).resolve()
    url = urlsplit(media_origin)
    if network_host:
        if (not re.fullmatch(r"[a-z0-9]+(?:[.-][a-z0-9]+)+", network_host)
                or url.scheme != "https" or url.hostname != network_host
                or url.port is not None or url.path != "/impo-wangdaozhang/media"):
            raise ValueError("Use the inspected HTTPS network host and media path")
    else:
        ip = ipaddress.IPv4Address(url.hostname)
        if (url.scheme != "http" or not ip.is_private or ip.is_loopback or ip.is_unspecified
                or ip.is_multicast or not url.port or not 1024 <= url.port <= 65535 or url.path):
            raise ValueError("A single private LAN HTTP origin is required")
    if url.query or url.fragment or url.username or url.password:
        raise ValueError("No URL credentials or query fields")
    if (source / ".git").exists():
        base = subprocess.check_output(["git", "-C", str(source), "rev-parse", "HEAD"], text=True).strip()
    else:
        # Handoff snapshots have no Git history; verify the delivered manifest
        # before installing, and use their explicit pinned provenance here.
        provenance = json.loads((source / "HANDOFF_SOURCE.json").read_text())
        base = provenance.get("git_head")
    if base != BASE:
        raise ValueError("Use the inspected official source revision")
    app = source/"apps/arcs-mini"
    # LetterShell divides this allocation between the live command and five
    # history entries. 2048 therefore permits only 340 command bytes, which
    # truncates real JSON/base64 replies even though the RPC accepts 1900.
    conf = app/"prj.conf"
    settings = conf.read_text()
    setting = re.findall(r"^CONFIG_ADB_SHELL_BUFFER_SIZE=(\d+)$", settings, re.MULTILINE)
    if len(setting) != 1:
        raise ValueError("Inspect the application ADB shell buffer setting")
    if int(setting[0]) < 12288:
        settings = re.sub(r"^CONFIG_ADB_SHELL_BUFFER_SIZE=\d+$", "CONFIG_ADB_SHELL_BUFFER_SIZE=12288", settings, flags=re.MULTILINE)
        conf.write_text(settings)
    header = (app/"voice_player/voice_player_tts.h").read_text()
    for function in ("voice_player_tts_claim", "voice_player_tts_play_owned", "voice_player_tts_cancel_owned"):
        if function not in header:
            raise ValueError("Required native playback ownership contract is missing")
    target = app/"impo"
    target.mkdir(exist_ok=True)
    clock_api = (source/"src/middleware/system/listen_system.h").read_text()
    if "ls_sys_time_is_valid" not in clock_api or "ls_sys_get_time" not in clock_api:
        raise ValueError("Required synced-seconds clock API is missing")
    for name in ("native_bridge.c", "network_bridge.c", "network_clock.h", "network_ca.h", "CMakeLists.txt"):
        shutil.copyfile(Path(__file__).parent/name, target/name)
    root = app/"CMakeLists.txt"
    text = root.read_text()
    marker = "add_subdirectory(voice_player)\n"
    if "add_subdirectory(impo)" not in text:
        if text.count(marker) != 1:
            raise ValueError("Application integration point changed")
        text = text.replace(marker, marker+"add_subdirectory(impo)\n")
    config = f'set(IMPO_NATIVE_MEDIA_ORIGIN "{media_origin}")\n'
    if "set(IMPO_NATIVE_MEDIA_ORIGIN" not in text:
        text = text.replace("add_subdirectory(impo)", config+"add_subdirectory(impo)")
    elif config not in text:
        text = re.sub(r'^set\(IMPO_NATIVE_MEDIA_ORIGIN "[^"\n]+"\)\n', config, text, flags=re.MULTILINE)
    if network_host:
        text = re.sub(r'^set\(IMPO_NATIVE_NETWORK_HOST [^\n]+\n', '', text, flags=re.MULTILINE)
        text = text.replace("add_subdirectory(impo)", f'set(IMPO_NATIVE_NETWORK_HOST "{network_host}")\nadd_subdirectory(impo)')
    root.write_text(text)
    return {"base": BASE, "module": str(target), "cloud_credentials_changed": False,
            "native_conversation_replaced": False, "device_flashed": False}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", required=True)
    parser.add_argument("--media-origin", required=True)
    parser.add_argument("--network-host")
    args = parser.parse_args()
    print(install(args.source, args.media_origin, args.network_host))
