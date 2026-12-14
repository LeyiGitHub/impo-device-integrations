"""Dedicated paired IMPO service and EC800M-compatible authenticated WSS."""
import argparse
import asyncio
import hashlib
import json
import os
from pathlib import Path
import secrets
import signal
import ssl
import time
import uuid
from types import SimpleNamespace

from .authorize import save_private
from .sdk import sdk_imports
from .xiaoxin_gateway import Gateway, Peer
from .xiaoxin_route import XiaoxinRoute, device_api_transport


def private_json(path):
    if (path.is_symlink() or not path.is_file() or path.stat().st_uid != os.getuid()
            or path.stat().st_mode & 0o077):
        raise ValueError("private_owned_state_required")
    return json.loads(path.read_text())


def initialize(directory, device_id):
    directory = Path(directory)
    if directory.exists() and (directory.is_symlink() or any(directory.iterdir())):
        raise ValueError("use_a_new_dedicated_xiaoxin_directory")
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    directory.chmod(0o700)
    from impogadget.identity import generate_mac, Identity
    identity = Identity(generate_mac())
    save_private(directory / "identity.json", {"mac": identity.mac})
    save_private(directory / "xiaoxin-scope.json", {"device_id": device_id, "node_id": identity.node_id,
                                                  "scope": "xiaoxin-ec800m-v1"})
    save_private(directory / "media-token.json", {"token": secrets.token_urlsafe(32)})
    return {"node_id": identity.node_id,
            "state": "initialized_unpaired" if device_id else "initialized_awaiting_authenticated_bootstrap",
            "credentials_printed": False}


async def serve(args):
    from .xiaoxin_modes import mode_command
    config, DeviceDescription, _, Outcome, Service, DEFAULT_NOISE_HOST = sdk_imports()
    from .runtime import process_lock
    from .link import MonitoredLinkSession, run_link_with_uplink
    from .xiaoxin_backend import XiaoxinVoiceWorker, diagnostic, device_diagnostic
    from websockets.asyncio.server import serve as ws_serve

    directory = Path(args.state_dir)
    if directory.is_symlink() or directory.stat().st_mode & 0o077 or directory.stat().st_uid != os.getuid():
        raise ValueError("private_state_directory_required")
    directory = directory.resolve()
    scope = private_json(directory / "xiaoxin-scope.json")
    pair = private_json(directory / "pairing.json")
    from impogadget.identity import Identity
    local_node = Identity(private_json(directory / "identity.json")["mac"]).node_id
    if (scope.get("scope") != "xiaoxin-ec800m-v1" or pair.get("node_id") != scope.get("node_id")
            or local_node != scope.get("node_id")):
        raise ValueError("dedicated_pairing_scope_mismatch")
    product = str(uuid.UUID(scope["product_id"]))
    # Set only this process's SDK directory; never modify other devices' state.
    os.environ["IMPOGADGET_STATE_DIR"] = str(directory)
    route = XiaoxinRoute()
    gateway = Gateway(device_id=scope["device_id"], token=private_json(directory / "media-token.json")["token"])
    transcriber = None
    model_directory = Path("/opt/impo/models/xiaoxin-asr")
    if (model_directory / "model.int8.onnx").exists():
        from .xiaoxin_asr import CloudASR
        transcriber = CloudASR(model_directory)
        await transcriber.prepare()
        save_private(directory / "asr-status.json", {"ready": True, "engine": "sensevoice-int8",
            "location": "ACK", "load_ms": transcriber.load_ms, "agent_tasks_dispatched": False})
    def peer_factory(websocket, backend):
        selection = directory / "automatic.json"
        route_options = private_json(selection) if selection.exists() else {}
        if route_options.get("enabled") is not True:
            return Peer(websocket, backend)
        if transcriber is None:
            raise ValueError("automatic_routing_requires_independent_ASR")
        native = private_json(directory.parent / "bootstrap/native-upstream.json")
        if native.get("device_id") != scope["device_id"]:
            raise ValueError("native_device_identity_mismatch")
        from .xiaoxin_automatic import AutomaticPeer
        def route_diagnostic(record):
            flag = directory / "route-diagnostic-enabled.json"
            if flag.exists() and time.time() < private_json(flag).get("expires_at", 0) <= time.time() + 180:
                # A single overwritten private record, enabled only while
                # investigating physical ASR/routing feedback. No audio log.
                save_private(directory / "route-diagnostic.json", record)
        return AutomaticPeer(websocket, backend, native_config=native, device_id=scope["device_id"],
                             route_diagnostic=route_diagnostic, state_polling=route_options.get("status_polling") is True)
    gateway.peer_factory = peer_factory
    async def record_gateway():
        previous = None
        while True:
            save_private(directory / "route-status.json", {**route.state(), "updated_at": time.time()})
            status = gateway.status()
            if status != previous:
                save_private(directory / "gateway-status.json", {**status, "updated_at": time.time()})
                previous = status
            await asyncio.sleep(.5)
    tls = None
    if bool(args.cert) != bool(args.key):
        raise ValueError("both_certificate_and_key_required")
    if args.cert:
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.minimum_version = ssl.TLSVersion.TLSv1_2
        tls.load_cert_chain(args.cert, args.key)
    if args.host not in {"127.0.0.1", "::1", "localhost"} and tls is None:
        raise ValueError("public_listener_requires_tls")

    class Worker(XiaoxinVoiceWorker):
        async def run(self, stop):
            self.transcriber = transcriber
            options = directory / "automatic.json"
            self.segmented_speech_enabled = options.exists() and private_json(options).get("segmented_speech") is True
            gateway.backend = self
            probe = asyncio.create_task(diagnostic(self, directory))
            async def device_probes():
                # Private, once-per-UUID requests can be issued without
                # restarting the live media service. Results, including
                # unknown/failed, are never automatically retried.
                while not stop.is_set():
                    await device_diagnostic(gateway, directory)
                    await asyncio.sleep(1)
            device_probe = asyncio.create_task(device_probes())
            try:
                await stop.wait()
            finally:
                probe.cancel()
                device_probe.cancel()
                await asyncio.gather(probe, device_probe, return_exceptions=True)
                await gateway.detach()

    class XiaoxinService(Service):
        async def _session(self, vm, pairing):
            class Description(DeviceDescription):
                def register_params(self):
                    return {**super().register_params(), "product_id": product, "model_id": "xiaoxin-ec800m"}
            commands = {"device.health": {
                    "description": "Read voice gateway state. Hardware has microphone, speaker and screen; voice replies are played with subtitle pages.",
                    "required": {}, "optional": {}}}
            route_config = directory / "automatic.json"
            automatic = route_config.exists() and private_json(route_config).get("enabled") is True
            if not automatic:
                commands.update({
                    "device.mode.get": {"description": "查询配置模式及最近启动模式，native 为原生小新，impo 为 IMPO。", "required": {}, "optional": {}},
                    "device.mode.set": {"description": "设置下次启动模式：native 恢复原生小新，impo 接入 IMPO。设置后需用户断电重启，不会自动重启或立即切断当前对话。", "required": {"mode": "string"}, "optional": {}}})
            description = Description(node_id=scope["node_id"], display_name="小新 EC800M",
                version="0.2.0", commands=commands)
            def command(name, params, timeout_ms=None):
                if name in {"device.mode.get", "device.mode.set"}:
                    route_config = directory / "automatic.json"
                    automatic = route_config.exists() and private_json(route_config).get("enabled") is True
                    return mode_command(directory.parent / "bootstrap", name, params, automatic=automatic)
                if name != "device.health" or params:
                    return {"ok": False, "error": "unsupported_command"}
                return {"ok": True, "payload": gateway.status()}
            session = MonitoredLinkSession(noise_host=pairing.get("noise_host") or DEFAULT_NOISE_HOST,
                connect=route.connect,
                vm_id=vm["vm_id"] or vm["vm_name"], vm_auth_token=vm["vm_auth_token"],
                device=description, run_command=command,
                recorder=lambda state: save_private(directory / "link-status.json", state))
            self._current = session
            account = vm["vm_id"] or vm["vm_name"]
            state = directory / ("voice-" + hashlib.sha256(account.encode()).hexdigest()[:16])
            state.mkdir(mode=0o700, exist_ok=True)
            try:
                return_outcome = await run_link_with_uplink(session, self._stop,
                    lambda: Worker(session, node_id=scope["node_id"], account_ref=account, state=state,
                                   socket_path=state / "unused.sock", session_id="xiaoxin-voice-v1"))
            except Exception:
                return_outcome = Outcome.CLOSED
            finally:
                await gateway.detach()
                self._current = None
            return return_outcome, time.monotonic() - (session.registered_at or time.monotonic())

    with process_lock(directory), device_api_transport(route):
        service = XiaoxinService(SimpleNamespace(node_id=scope["node_id"]), None, display_name="小新 EC800M")
        loop = asyncio.get_running_loop()
        for signum in (signal.SIGINT, signal.SIGTERM):
            loop.add_signal_handler(signum, service.stop)
        async with ws_serve(gateway.handle, args.host, args.port, ssl=tls,
                            process_request=gateway.authenticate, max_size=16384,
                            max_queue=32, ping_interval=20, ping_timeout=30):
            recorder = asyncio.create_task(record_gateway())
            try:
                await service.run()
            finally:
                recorder.cancel()
                await asyncio.gather(recorder, return_exceptions=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=["init", "pair", "run", "check"])
    parser.add_argument("--state-dir")
    parser.add_argument("--device-id")
    parser.add_argument("--product-id")
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=8769)
    parser.add_argument("--cert")
    parser.add_argument("--key")
    args = parser.parse_args()
    sdk_imports()
    if args.mode == "check":
        import av
        from .xiaoxin_audio import encode_reply, OpusInput
        import io, wave
        buf = io.BytesIO()
        with wave.open(buf, "wb") as out:
            out.setparams((1, 2, 16000, 0, "NONE", ""))
            out.writeframes(b"\0" * 19200)
        frames = encode_reply(buf.getvalue())
        decoder = OpusInput()
        for frame in frames:
            decoder.feed(frame)
        decoder.wav()
        print(json.dumps({"dependencies": "ready", "pyav": av.__version__, "opus_roundtrip": "passed",
                          "device_connected": False, "impo_pairing_verified": False,
                          "firmware_build_verified": False}))
    elif args.mode == "init":
        if not args.state_dir or not args.device_id:
            parser.error("init requires --state-dir and verified --device-id")
        Gateway(device_id=args.device_id, token="x" * 32)
        print(json.dumps(initialize(args.state_dir, args.device_id)))
    elif args.mode == "pair":
        if not args.state_dir or not args.product_id:
            parser.error("pair requires --state-dir and this device's --product-id")
        from .account_pairing import pair_account
        import getpass
        directory = Path(args.state_dir)
        scope = private_json(directory / "xiaoxin-scope.json")
        from impogadget.identity import Identity
        node = Identity(private_json(directory / "identity.json")["mac"]).node_id
        if scope.get("scope") != "xiaoxin-ec800m-v1" or scope.get("node_id") != node:
            raise ValueError("dedicated_pairing_scope_mismatch")
        product = str(uuid.UUID(args.product_id))
        if scope.get("product_id", product) != product:
            raise ValueError("existing_product_scope_preserved")
        save_private(directory / "xiaoxin-scope.json", {**scope, "product_id": product})
        key = os.environ.get("IMPO_ACCOUNT_DEVELOPER_KEY") or getpass.getpass("IMPO account developer key: ")
        print(json.dumps(pair_account(key=key, name="小新 EC800M", state_dir=directory,
                                      stable={"node_id": node, "product_id": product})))
    else:
        if not args.state_dir:
            parser.error("run requires --state-dir")
        asyncio.run(serve(args))


if __name__ == "__main__":
    main()
