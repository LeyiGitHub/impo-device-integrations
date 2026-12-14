"""Run the dedicated bootstrap and paired media services in one cloud process."""
import argparse
import asyncio
from pathlib import Path
import signal
import ssl
from types import SimpleNamespace

from .authorize import save_private
from .runtime import process_lock
from .xiaoxin_bootstrap import Bootstrap
from .xiaoxin_service import private_json, serve


def bind_observed_identity(runtime, bootstrap):
    scope_path = runtime / "xiaoxin-scope.json"
    scope = private_json(scope_path)
    observed = private_json(bootstrap / "observed-device.json")
    device = observed.get("device_id")
    if (not isinstance(device, str) or not 1 <= len(device) <= 80 or
            observed.get("source") != "authenticated_original_firmware_bootstrap" or
            scope.get("scope") != "xiaoxin-ec800m-v1"):
        raise ValueError("unverified_hardware_protocol_identity")
    if scope.get("device_id") not in (None, device):
        raise ValueError("existing_hardware_binding_preserved")
    if scope.get("device_id") is None:
        save_private(scope_path, {**scope, "device_id": device,
                                 "device_id_source": observed["source"]})
    return device


async def run(args):
    from aiohttp import web
    root = Path(args.state_dir)
    bootstrap, runtime = root / "bootstrap", root / "runtime"
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.minimum_version = ssl.TLSVersion.TLSv1_2
    tls.load_cert_chain(args.cert, args.key)
    relay = Bootstrap(bootstrap, media_state=runtime, media_port=8769)
    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGTERM, signal.SIGINT):
        loop.add_signal_handler(sig, stop.set)
    async def start_media_when_bound():
        while not (bootstrap / "observed-device.json").exists():
            await asyncio.sleep(.5)
        bind_observed_identity(runtime, bootstrap)
        print("Authenticated hardware identity bound; starting dedicated IMPO link.", flush=True)
        await serve(SimpleNamespace(state_dir=str(runtime), host="127.0.0.1", port=8769, cert=None, key=None))
    with process_lock(bootstrap):
        runner = web.AppRunner(relay.application(), access_log=None)
        await runner.setup()
        try:
            await web.TCPSite(runner, "0.0.0.0", args.port, ssl_context=tls).start()
            print("Xiaoxin bootstrap ready; native mode is the default.", flush=True)
            media = asyncio.create_task(start_media_when_bound())
            stopping = asyncio.create_task(stop.wait())
            try:
                done, _ = await asyncio.wait((media, stopping), return_when=asyncio.FIRST_COMPLETED)
                if media in done:
                    await media
            finally:
                media.cancel()
                stopping.cancel()
                await asyncio.gather(media, stopping, return_exceptions=True)
        finally:
            await runner.cleanup()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state-dir", required=True)
    parser.add_argument("--cert", required=True)
    parser.add_argument("--key", required=True)
    parser.add_argument("--port", type=int, default=8770)
    args = parser.parse_args()
    asyncio.run(run(args))


if __name__ == "__main__":
    main()
