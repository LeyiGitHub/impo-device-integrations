# LEGACY / 历史桥接方案，已暂时放弃。对应设备最终采用原生 IMPO 直连。
# Retained for reference; not a current deployment entry. See docs/CONNECTION_STATUS.md.
"""Run an independent Xiaowei relay, token broker and paired Impo source.

Usage: python -m impo_devices.xiaowei_service --config PRIVATE_CONFIG.json
The private config references existing managed credentials; it contains no
arbitrary upstream URL or executable command. Official SDK remains unchanged.
"""
from __future__ import annotations

import argparse
import asyncio
from datetime import datetime
import importlib.util
import json
import logging
import os
import re
from pathlib import Path
import signal
import ssl
import sys
import threading
import time
import traceback
from types import SimpleNamespace
from http.server import ThreadingHTTPServer
from urllib.request import build_opener, ProxyHandler, HTTPRedirectHandler

from .authorize import save_private
from .runtime import process_lock
from .sdk import sdk_imports
from .link import MonitoredLinkSession, run_link_with_uplink
from .delegation_link import TaskChannelWorker
from .delegation import BRIDGE_VERSION
from .xiaowei_tasks import TaskManager, TaskStore, VERSION
from .xiaowei_relay import TokenRegistry, serve_relay
from .xiaowei_story import StoryStore, command_specs
from .xiaowei_playback import PlaybackController, USBWakeup, build_playback_session, command_specs as playback_specs
from .xiaowei_network import NetworkWakeup, control_handler

def validate_delegation_config(config):
    if config.get("delegation_mode") != "impo_dynamic_discovery" or "targets" in config:
        raise ValueError("Use explicit Impo discovery mode without a local targets list")
    public_host = config.get("relay_public_host")
    if public_host is not None and (not isinstance(public_host, str) or not re.fullmatch(r"[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?", public_host)):
        raise ValueError("Configure an explicit device-visible relay hostname")
    if config.get("relay_path", "/session") not in {"/session", "/impo-xiaowei/session"}:
        raise ValueError("Unsupported relay session path")
    if config.get("deployment") == "ack" and (not public_host or config.get("playback", {}).get("wakeup") != "network_https"):
        raise ValueError("ACK requires an explicit public host and authenticated network wakeup")


def private_json(path):
    path = Path(path)
    if path.is_symlink() or path.stat().st_mode & 0o077:
        raise ValueError("Private config permissions required")
    return json.loads(path.read_text())


def broker_server(config, registry, wakeup=None):
    path = Path(config["broker_source"])
    spec = importlib.util.spec_from_file_location("xiaowei_owned_token_broker", path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    credentials = private_json(config["platform_credentials"])
    runtime = private_json(config["broker_runtime"])
    if runtime["device_id"] != config["device_id"]:
        raise ValueError("Broker device identity mismatch")
    setup = module.Config(credentials["key_id"], credentials["key_secret"], credentials["integration_app_id"],
                          credentials["soul_id"], {runtime["device_id"]: runtime["device_auth"]})

    def issuer(cfg, device):
        class NoRedirect(HTTPRedirectHandler):
            def redirect_request(self, *_args, **_kwargs):
                return None
        result = module.issue_token(cfg, device, opener=build_opener(ProxyHandler({}), NoRedirect).open)
        token = result["data"]
        registry.add(device, token["ws_session_token"], datetime.fromisoformat(token["expires_at"].replace("Z", "+00:00")).timestamp())
        return result

    handler = module.handler_for(setup, issuer=issuer)
    if wakeup is not None:
        handler = control_handler(handler, wakeup, runtime["device_id"], runtime["device_auth"])
    base_handler = handler

    class HealthHandler(base_handler):
        def do_GET(self):
            if self.path == "/impo-xiaowei/healthz":
                return self.send_json(200, {"status": "ok"})
            return super().do_GET()

    handler = HealthHandler
    server = ThreadingHTTPServer((runtime["bind_ip"], config["broker_port"]), handler)
    server.daemon_threads = True
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.load_cert_chain(config["tls_cert"], config["tls_key"])
    server.socket = context.wrap_socket(server.socket, server_side=True)
    return server


async def run(config):
    validate_delegation_config(config)
    directory = Path(config["state_dir"])
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    stable = private_json(directory / "identity.json")
    pairing = private_json(directory / "pairing.json")
    if stable["physical_device_id"] != config["device_id"] or pairing["node_id"] != stable["node_id"]:
        raise ValueError("Paired source identity mismatch")
    save_private(directory / "service-status.json", {"version": VERSION, "delegation_mode": "impo_dynamic_discovery", "impo_registered": False, "chat_subscribed": False,
                                                     "observed_at": time.time(), "physical_online": None})
    store = TaskStore(directory / "xiaowei-tasks.sqlite3")
    manager = TaskManager(store, retain_cancelled_results=True)
    stories = StoryStore(directory / "published-story.json")
    wakeup = (NetworkWakeup(config["device_id"], directory)
              if config.get("playback", {}).get("wakeup") == "network_https" else None)
    playback = (PlaybackController(stories, wakeup or USBWakeup(config["playback"], config["device_id"]),
                                   directory / "playback-operations.sqlite3", config["device_id"])
                if "playback" in config else None)
    registry = TokenRegistry(directory / "xiaowei-issued-tokens.sqlite3")
    server = broker_server(config, registry, wakeup)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    os.environ["IMPOGADGET_STATE_DIR"] = str(directory)
    _, Description, LinkSession, Outcome, Service, default_host = sdk_imports()
    SourceSession = build_playback_session(MonitoredLinkSession, playback) if playback is not None else MonitoredLinkSession

    class SourceDescription(Description):
        def register_params(self):
            return {**super().register_params(), "product_id": stable["product_id"], "platform": sys.platform}

    description = SourceDescription(node_id=stable["node_id"], display_name="小微聆思盒子", version=VERSION,
                                    commands={"device.health": {"description": "Read bridge status and this box's authenticated network heartbeat separately. A heartbeat does not prove audible playback.", "required": {}, "optional": {}}, **command_specs(), **(playback_specs() if playback is not None else {})})

    link_state = {}
    chat_ready = False

    def write_status():
        registered = link_state.get("state") in {"registered", "suspect", "degraded"}
        save_private(directory / "service-status.json", {"version": VERSION, "bridge_core_version": BRIDGE_VERSION,
                     "delegation_mode": "impo_dynamic_discovery", "impo_registered": registered,
                     "chat_subscribed": registered and chat_ready, "link": dict(link_state),
                     "observed_at": time.time(), "physical_online": wakeup.snapshot()["physical_online"] if wakeup else None})

    def link_record(state):
        link_state.clear()
        link_state.update(state)
        write_status()

    def task_ready(ready):
        nonlocal chat_ready
        chat_ready = ready
        write_status()
        if ready:
            print("Xiaowei Impo source registered; shared task subscription ready", flush=True)

    def Worker(session):
        return TaskChannelWorker(session, manager, account_ref=stable["owner_ref"], node_id=stable["node_id"],
                                 session_id="xiaowei-impo-tasks-v1", state_path=directory / "xiaowei-chat.json",
                                 source_kind="xiaowei", on_ready=task_ready)

    class SourceService(Service):
        async def _session(self, vm, pairing):
            def command(name, args, timeout=None):
                if name in command_specs():
                    return stories.command(name, args)
                if name != "device.health" or args:
                    return {"ok": False, "error": "unsupported_command"}
                return {"ok": True, "payload": {"bridge_running": True, "impo_chat_ready": manager.runner is not None,
                                                "bridge_core_version": BRIDGE_VERSION,
                                                "collaboration": {"hub": "impo", "role": "source_and_target", "discovery": "authorized_account_dynamic"},
                                                "version": VERSION, "delegation_mode": "impo_dynamic_discovery", "local_target_catalog": False,
                                                "physical_online": wakeup.snapshot()["physical_online"] if wakeup else None,
                                                "network_wakeup": wakeup.snapshot() if wakeup else None,
                                                "physical_audio_verified": False,
                                                "observed_at": time.time()}}
            session = SourceSession(recorder=link_record, noise_host=pairing.get("noise_host") or default_host,
                                  vm_id=vm["vm_id"] or vm["vm_name"], vm_auth_token=vm["vm_auth_token"],
                                  device=description, run_command=command)
            self._current = session
            started = time.monotonic()
            try:
                outcome = await run_link_with_uplink(session, self._stop, lambda: Worker(session))
            except Exception as error:
                frames = traceback.extract_tb(error.__traceback__)
                location = ",".join(Path(f.filename).name + ":" + str(f.lineno) + ":" + f.name for f in frames[-5:])
                logging.warning("Xiaowei Impo link ended: %s at %s", type(error).__name__, location)
                outcome = Outcome.CLOSED
            finally:
                self._current = None
            return outcome, time.monotonic() - (session.registered_at or started)

    service = SourceService(identity=SimpleNamespace(node_id=stable["node_id"]), executor=None)
    loop = asyncio.get_running_loop()
    for signum in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(signum, service.stop)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.load_cert_chain(config["tls_cert"], config["tls_key"])
    def observe(row):
        path = directory / "relay-events.jsonl"
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
        with os.fdopen(fd, "w") as output:
            output.write(json.dumps(row) + "\n")
    relay = asyncio.create_task(serve_relay(host=config["relay_host"], port=config["relay_port"], ssl_context=context,
                                          device_id=config["device_id"], registry=registry, manager=manager, stop=service._stop, observe=observe, story_store=stories, playback=playback,
                                          public_host=config.get("relay_public_host"), session_path=config.get("relay_path", "/session")))
    try:
        service_task = asyncio.create_task(service.run())
        done, _ = await asyncio.wait({relay, service_task}, return_when=asyncio.FIRST_COMPLETED)
        for task in done:
            task.result()
    finally:
        service.stop()
        relay.cancel()
        await asyncio.gather(relay, return_exceptions=True)
        if 'service_task' in locals():
            try:
                await asyncio.wait_for(asyncio.shield(service_task), 8)
            except (TimeoutError, asyncio.CancelledError):
                service_task.cancel()
                await asyncio.gather(service_task, return_exceptions=True)
        await manager.close()
        if wakeup:
            wakeup.close()
        await asyncio.to_thread(server.shutdown)
        server.server_close()
        store.db.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", required=True)
    args = parser.parse_args()
    os.umask(0o077)
    try:
        config = private_json(args.config)
        with process_lock(Path(config["state_dir"])):
            asyncio.run(run(config))
    except Exception as error:
        print("Xiaowei service failed: " + type(error).__name__, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
