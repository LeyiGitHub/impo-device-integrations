"""One restricted Impo link per independently authorized physical device.

Only transport and refresh are reused from the pinned official SDK. Its shell
and file executor is never instantiated. Commands keep the original invoke id.
"""
from __future__ import annotations

import asyncio
from contextlib import contextmanager
import fcntl
import json
import logging
import os
from pathlib import Path
import re
import signal
import sys
import time
from types import SimpleNamespace

from .link import run_link_with_uplink
from .sdk import sdk_imports
from . import __version__
from .core import Controller, DeviceError, Journal, private_evidence, utc
from .config import ROOT, identity
from .speech_text import MAX_TEXT_CHARACTERS


SPECS = {
    "device.health": {"description": "Read evidence for this configured device through its selected provider. Gateway connectivity, physical online status, status freshness and actual device volume readback are separate; never infer an audible effect from this query.", "required": {}, "optional": {}},
    "speaker.set_volume": {"description": "Set the configured physical device volume once. A device ACK is not proof of actual audible volume. Do not retry unknown outcomes.", "required": {"volume": {"type": "integer", "description": "Absolute volume percentage 10 through 100."}}, "optional": {}},
    "speaker.say": {"description": "Speak one short, unchanged plain-text phrase on this configured device through its verified playback path. Do not add SSML, Markdown or URLs. Submission, device start and device completion are separate; do not replay an unknown outcome or claim a human heard it.", "required": {"text": {"type": "string", "minLength": 1, "maxLength": MAX_TEXT_CHARACTERS, "description": "Exact short plain text, at most 80 characters and 320 UTF-8 bytes; no rewriting or leading/trailing whitespace."}}, "optional": {}},
    "speaker.stop": {"description": "Request stop on the configured device once. Device acceptance is not evidence playback actually stopped.", "required": {}, "optional": {}},
    "phone.locate": {"description": "Read evidence for the bound iPhone. Sampling time can be unknown; state update and query times are not GPS fix times. At most one optional refresh; old data remains old.", "required": {}, "optional": {"refresh": {"type": "boolean", "description": "Try one bounded location refresh, otherwise read existing evidence."}}},
    "phone.alert": {"description": "Submit ONE critical iOS seeking notification to the bound iPhone. submitted does not prove delivery or actual sound. Do not retry unknown outcomes.", "required": {}, "optional": {}},
}


from .motutu_usb import SPECS as MOTUTU_SPECS
SPECS.update(MOTUTU_SPECS)

_ERROR_REASONS = frozenset({
    "unsupported_voice_contract", "unsupported_tool", "voice_disabled", "voice_busy",
    "device_offline", "invalid_voice_context", "stale_last_seen_at", "stale_observed_at",
    "scope_mismatch", "deadline_expired", "credential_missing", "unauthorized", "forbidden",
    "not_found", "service_http_error", "transport_or_invalid_response", "invalid_response",
    "invalid_voice_http_response", "response_too_large", "dispatch_outcome_unknown",
    "operation_scope_mismatch", "operation_correlation_mismatch", "invalid_speech_receipt",
    "capability_unavailable", "speech_unavailable", "voice_context_changed", "epoch_changed",
    "device_playback_cancelled", "gateway_speech_failed", "unsupported", "invalid_parameters",
    "invalid_config", "request_conflict", "adapter_failure", "provider_failure",
    "speech_disabled", "speech_forbidden", "invalid_observed_capture_fence",
    "missing_playback_capability", "session_not_active", "control_not_current",
    "media_not_current", "invalid_session_generation", "synthesis_not_configured", "debug_voice_blocked", "quiet_voice_blocked",
    "network_device_offline", "network_not_dispatched", "network_result_unknown", "boot_changed",
    "native_voice_busy", "playback_busy", "story_resume_unavailable", "story_not_published",
    "story_text_required", "invalid_story_parameters", "story_storage_unavailable",
    "story_playback_unknown", "story_stop_unknown",
    "usb_busy", "device_busy", "local_wake_required", "device_invalid_parameters",
    "device_rejected", "firmware_changed", "identity_conflict", "usb_disconnected",
    "usb_timeout", "adb_target_not_found", "adb_transport_offline", "usb_transport_failure",
})


def _operation_error(status, evidence, invoke_id):
    """Keep correlation visible even when a client hides structured payload.

    Only bounded IDs and fixed reason codes enter this text; never serialize
    provider evidence, exception messages, account scope or speech parameters.
    """
    evidence = evidence if isinstance(evidence, dict) else {}
    status = status if isinstance(status, str) and status in {"failed", "unknown", "offline", "expired", "unsupported"} else "unknown"
    reason = evidence.get("reason")
    reason = reason if isinstance(reason, str) and reason in _ERROR_REASONS else "reason_unavailable"

    def safe_id(value):
        return (value if isinstance(value, str) and value not in {".", ".."} and
                re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", value) else None)

    not_dispatched = evidence.get("not_dispatched")
    dispatch = "true" if not_dispatched is True else "false" if not_dispatched is False else "unknown"
    details = ["Device operation state: " + status, "reason=" + reason,
               "invoke_id=" + (safe_id(invoke_id) or "unavailable"), "not_dispatched=" + dispatch]
    code = evidence.get("device_error_code")
    if type(code) is int and -4095 <= code < 0:
        details.append("device_error_code=" + str(code))
    if reason == "local_wake_required":
        details.append("requires_local_wake=true; press the robot main button once before a new action request")
    for key in ("project_request_id", "gateway_action_id"):
        value = safe_id(evidence.get(key))
        if value is not None:
            details.append(key + "=" + value)
    diagnostic = evidence.get("voice_context_diagnostic")
    voice_reason = diagnostic.get("say_unavailable_reason") if isinstance(diagnostic, dict) else None
    if isinstance(voice_reason, str) and voice_reason in _ERROR_REASONS:
        details.append("say_unavailable_reason=" + voice_reason)
    return "; ".join(details)


def provider_class(device):
    route = device.get("route")
    if route == "lifelike":
        from .lifelike import LifeLikeProvider
        return LifeLikeProvider
    if route == "lifelike_dev":
        from .lifelike_dev import LifeLikeDevProvider
        return LifeLikeDevProvider
    if route == "lifelike_network":
        from .lifelike_network import LifeLikeNetworkProvider
        return LifeLikeNetworkProvider
    if route == "home_assistant":
        from .phone import PhoneProvider
        return PhoneProvider
    if route == "ls26_usb":
        from .ls26_usb import LS26USBProvider
        return LS26USBProvider
    if route == "motutu_usb":
        from .motutu_usb import MotutuUSBProvider
        return MotutuUSBProvider
    raise DeviceError("unsupported_route", "No implemented provider for " + device["id"])


def providers_for(registry, state_root, selected=None, *, for_original_result=False, _defer_voice_for_run=False):
    providers = {}
    for key, device in registry.devices.items():
        if not device.get("enabled") or (selected is not None and key not in selected):
            continue
        uplink_config(device)
        cfg = device.get("service", {})
        route = device.get("route")
        cls = provider_class(device)
        if route == "lifelike_network":
            if not (state_root / key / "identity.json").is_file():
                raise DeviceError("identity_conflict", "Migrate this device's existing identity before selecting its network provider")
            stable = identity(state_root, device)
            cfg = dict(cfg, owner_ref=stable["owner_ref"], source_node_id=stable["node_id"],
                       provider_state_path=str((state_root / key / "network-operations.sqlite3").resolve()))
            provider = cls(cfg, device["physical_device_id"])
        elif route in {"lifelike", "lifelike_dev", "ls26_usb", "motutu_usb"}:
            provider = cls(cfg, device["physical_device_id"])
        elif route == "home_assistant":
            if device["physical_device_id"] != cfg.get("tracker_entity_id"):
                raise DeviceError("identity_conflict", "Phone physical_device_id must equal its verified bound tracker entity")
            provider = cls(dict(cfg, journal_path=str((state_root / key / "phone.sqlite3").resolve())))
        declared = set(device.get("commands", []))
        deferred_voice = route == "lifelike_network" and "speaker.say" in declared and _defer_voice_for_run
        if deferred_voice and not provider.voice_enabled:
            raise DeviceError("unsupported", "Run requires explicitly enabled speech before waiting for its protected context")
        if route == "lifelike_network" and "speaker.say" in declared and not for_original_result and not deferred_voice:
            provider.verify_voice_capability(time.time() + provider.timeout)
        supported = set(provider.commands)
        if deferred_voice:
            # Construction only: the provider still cannot execute or advertise
            # say. run() holds the process lock and proves it before Service.run.
            supported.add("speaker.say")
        if route == "lifelike_network" and for_original_result:
            # This map is used only by query_operation, not registration or
            # dispatch. Recovery must not depend on a replacement session's
            # handshake or on effect admission remaining enabled.
            supported = set(type(provider).commands) | {"speaker.say"}
        if not declared or not declared <= (supported & set(SPECS)):
            raise DeviceError("unsupported", "Configured commands exceed verified provider capabilities for " + key)
        providers[key] = provider
    return providers


def manifest(device, provider):
    uplink_config(device)
    if not set(device["commands"]) <= (set(provider.commands) & set(SPECS)):
        raise DeviceError("unsupported", "Manifest cannot declare unimplemented commands")
    if "speaker.say" in device["commands"]:
        ready = getattr(provider, "speech_capability_ready", None)
        if not callable(ready) or not ready():
            raise DeviceError("unsupported", "Manifest speech needs a current protected playback handshake")
    commands = []
    for name in sorted(set(device["commands"]) & set(provider.commands)):
        spec = SPECS[name]
        properties = {**spec["required"], **spec["optional"]}
        if name == "speaker.set_volume":
            properties = {"volume": {**properties["volume"], "minimum": 10, "maximum": 100}}
        commands.append({"name": name, "description": spec["description"],
                         "parameters": {"type": "object", "properties": properties,
                                        "required": list(spec["required"]), "additionalProperties": False}})
    return {"minFirmware": __version__,
            "systemPrompt": "This gadget controls only its explicitly configured target. Report submitted, device receipt, execution and unknown separately. Never claim sound or physical completion without actual evidence. Do not retry uncertain physical effects. Location freshness depends on sampling evidence, never query time.",
            "commands": commands, "events": []}


def check_product(device):
    if not re.fullmatch(r"[a-z0-9-]{2,40}", device.get("product_id", "")):
        raise DeviceError("product_not_set", "Set the independently owned Impo product_id before running")


def uplink_config(device):
    """Explicit single-source trial; defaults off without touching any state."""
    value = device.get("uplink", {"enabled": False})
    fields = {"enabled", "contract", "session_id", "source_output_policy"}
    if (not isinstance(value, dict) or set(value) - fields or
            type(value.get("enabled")) is not bool):
        raise DeviceError("invalid_config", "uplink requires an explicit boolean enabled field")
    if not value["enabled"]:
        return None
    if (set(value) != fields or value["contract"] != "ls26-uplink-v1" or
            value["source_output_policy"] != "correlated_reply_only" or
            not isinstance(value["session_id"], str) or
            not re.fullmatch(r"[A-Za-z0-9-]{1,64}", value["session_id"]) or
            device.get("id") != "arcs-mini" or device.get("route") != "lifelike_network" or
            device.get("commands") != ["device.health"]):
        raise DeviceError("invalid_config", "Uplink trial requires the original network LS26, a dedicated chat session and health-only source commands")
    return dict(value)




@contextmanager
def process_lock(directory):
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd = os.open(directory / "run.lock", os.O_CREAT | os.O_RDWR, 0o600)
    with os.fdopen(fd, "w") as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise DeviceError("already_running", "This identity already has a running adapter") from None
        yield




def build_session_class(base, *, monitored=False):
    class RestrictedSession(base):
        def __init__(self, *, controller, source, state_path, **kwargs):
            self.controller, self.source, self.state_path = controller, source, state_path
            if monitored:
                kwargs['recorder'] = self._write_state
            super().__init__(**kwargs)

        def _handle(self, message):
            if message.get("method") == "link.invoke":
                message = dict(message, _received_at=time.time())
            outcome = super()._handle(message)
            if message.get("id") == self._register_id and not message.get("method"):
                self._record("registered" if self.registered_at else "registration_rejected")
            return outcome

        def _record(self, state):
            if monitored:
                self.record(state)
                return
            self._write_state({"state": state, "updated_at": utc()})

        def _write_state(self, value):
            temporary = self.state_path.with_suffix(".tmp")
            temporary.write_text(json.dumps(value))
            os.chmod(temporary, 0o600)
            os.replace(temporary, self.state_path)

        async def _invoke(self, message):
            invoke_id = message.get("id")
            if not isinstance(invoke_id, str) or not invoke_id:
                return
            command, params = message.get("command"), message.get("params", {})
            if monitored:
                self.record(last_command=command if isinstance(command, str) and command in SPECS else "unsupported",
                            last_command_received_at=utc())
            timeout_ms = message.get("timeout_ms", 30000)
            received = message.get("_received_at", time.time())
            try:
                if isinstance(timeout_ms, bool) or not isinstance(timeout_ms, (int, float)) or not 1 <= timeout_ms <= 120000:
                    raise DeviceError("invalid_parameters", "timeout_ms must be 1 through 120000")
                deadline = received + min(timeout_ms / 1000, 60)
                async with self._invokes:
                    payload = await asyncio.to_thread(self.controller.execute, self.source, self.source,
                                                      command, params, invoke_id, deadline)
                ok = payload["status"] not in {"failed", "unknown", "offline", "expired", "unsupported"}
                result = {"ok": ok, "payload": payload}
                if not ok:
                    result["error"] = _operation_error(payload["status"], payload.get("evidence"), invoke_id)
            except DeviceError as error:
                result = {"ok": False, "error": _operation_error("failed", {"reason": error.code}, invoke_id)}
            except Exception:
                result = {"ok": False, "error": _operation_error("unknown", {"reason": "adapter_failure"}, invoke_id)}
            # Never replay after a failed socket write. The journal already owns the id.
            try:
                await self.send({"method": "link.result", "id": invoke_id, **result})
            except Exception as error:
                if not monitored:
                    raise
                self.record(result_delivery="unknown", result_failure_type=type(error).__name__)
                await self._ws.close()
            else:
                if monitored:
                    self.record(last_result_written_at=utc(), result_delivery="written_to_socket_not_server_acknowledged")
    return RestrictedSession


async def _wait_for_voice(provider, device, stop):
    """Run-only admission wait; every attempt is a bounded protected GET.

    Waiting keeps the container alive while its same-Pod Gateway accepts the
    device reconnect. There is no pairing, account refresh, or Noise traffic.
    """
    delay = 1.0
    while not stop.is_set():
        try:
            await asyncio.to_thread(provider.verify_voice_capability, time.time() + min(provider.timeout, 8))
            manifest(device, provider)
        except DeviceError:
            if getattr(provider, "_run_voice_wait_state", None) != "waiting":
                logging.warning("protected_voice_context_state=waiting")
                provider._run_voice_wait_state = "waiting"
        else:
            if stop.is_set():
                return False
            if getattr(provider, "_run_voice_wait_state", None) != "ready":
                logging.warning("protected_voice_context_state=ready")
                provider._run_voice_wait_state = "ready"
            return True
        try:
            await asyncio.wait_for(stop.wait(), timeout=delay)
        except asyncio.TimeoutError:
            pass
        delay = min(delay * 2, 15)
    return False


async def run(device, registry, state_root, provider_map):
    check_product(device)
    uplink = uplink_config(device)
    stable = identity(state_root, device)
    directory = state_root / device["id"]
    if not (directory / "pairing.json").is_file():
        raise DeviceError("account_not_bound", "Complete official account-key pairing before run")
    pairing = json.loads((directory / "pairing.json").read_text())
    if pairing.get("node_id") != stable["node_id"]:
        raise DeviceError("identity_conflict", "Pairing belongs to a different node id")
    os.environ["IMPOGADGET_STATE_DIR"] = str(directory)
    config, Description, LinkSession, Outcome, Service, default_host = sdk_imports()
    controller = Controller(registry, Journal(state_root / "operations.sqlite3"), provider_map)
    route = None
    if device.get("route") == "motutu_usb":
        from .motutu_link import GatewayRoute, MotutuLinkSession
        logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s: %(message)s")
        route = GatewayRoute()
        Session = build_session_class(MotutuLinkSession, monitored=True)
    else:
        Session = build_session_class(LinkSession)

    class ProductDescription(Description):
        def register_params(self):
            return {**super().register_params(), "product_id": device["product_id"],
                    "platform": sys.platform}

    description = ProductDescription(node_id=stable["node_id"], display_name=device.get("display_name", device["id"]),
                                     version=__version__, commands={k: SPECS[k] for k in device["commands"]})

    class RestrictedService(Service):
        async def _session(self, vm, pairing):
            connection_options = {}
            if route is not None:
                connection_options["connect"] = route.connect
            if "speaker.say" in device["commands"]:
                # Every Noise registration needs a fresh protected proof, not
                # an old persisted flag or the presence of a generic MCP tool.
                provider = provider_map[device["id"]]
                if not await _wait_for_voice(provider, device, self._stop):
                    return Outcome.STOPPED, 0
            session = Session(noise_host=pairing.get("noise_host") or default_host,
                              vm_id=vm["vm_id"] or vm["vm_name"], vm_auth_token=vm["vm_auth_token"],
                              device=description, run_command=None, controller=controller, source=device["id"],
                              state_path=directory / "link-state.json", **connection_options)
            self._current = session
            started = time.monotonic()
            session._record("connecting")
            if route is not None:
                session.record(**route.state())
            try:
                if uplink is None:
                    outcome = await session.run(self._stop)
                else:
                    from .uplink_worker import UplinkWorker
                    outcome = await run_link_with_uplink(session, self._stop, lambda: UplinkWorker(
                        session=session, provider=provider_map[device["id"]], directory=directory,
                        chat_scope={"account_ref": stable["owner_ref"], "node_id": stable["node_id"],
                                    "session_id": uplink["session_id"]}))
            except Exception as error:
                logging.warning("Impo link ended: %s", type(error).__name__)
                outcome = Outcome.CLOSED
            finally:
                session._record("disconnected")
                self._current = None
            return outcome, time.monotonic() - (session.registered_at or started)

    service = RestrictedService(identity=SimpleNamespace(node_id=stable["node_id"]), executor=None)
    loop = asyncio.get_running_loop()
    for signum in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(signum, service.stop)
    with process_lock(directory):
        if "speaker.say" in device["commands"]:
            if not await _wait_for_voice(provider_map[device["id"]], device, service._stop):
                return
        if route is not None:
            from .motutu_link import device_api_transport
            with device_api_transport(route):
                await service.run()
        else:
            await service.run()
