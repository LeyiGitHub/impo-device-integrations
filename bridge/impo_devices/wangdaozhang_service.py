# LEGACY / 历史桥接方案，已暂时放弃。对应设备最终采用原生 IMPO 直连。
# Retained for reference; not a current deployment entry. See docs/CONNECTION_STATUS.md.
"""Native ListenAI playback and source tools on this device's existing pairing.

Requires the explicitly verified optional firmware extension. There is no
second official conversation socket, replacement cloud, or local target list.
"""
from __future__ import annotations

import argparse
import asyncio
import json
import logging
import os
from pathlib import Path
import signal
import sys
import time
from types import SimpleNamespace

from .authorize import save_private
from .config import identity, load
from .core import Controller, DeviceError, Journal
from .delegation import TaskError, TaskManager, TaskStore
from .delegation_link import TaskChannelWorker
from .link import MonitoredLinkSession, run_link_with_uplink
from .runtime import SPECS, build_session_class, process_lock
from .sdk import sdk_imports
from .wangdaozhang import NativeProvider, VERSION
from .wangdaozhang_story import command_specs as story_specs

STATUS_SPEC = {"description": "Read the last IMPO-owned playback's firmware status. Accepted, completed, interrupted and actual human hearing are different. Never controls native conversation playback.",
               "required": {}, "optional": {}}


class NativeWorker:
    # 0.3.2 keeps the asynchronous native call open for 110s. Wait for the
    # existing 90s IMPO job instead of depending on model-driven polling.
    # Old firmware remains bounded by its own advertised remaining_ms.
    wait_seconds = 95
    def __init__(self, channel_worker, manager, provider, chip):
        self.channel_worker, self.manager = channel_worker, manager
        self.provider, self.chip = provider, chip
        self.result_jobs = {}

    async def _deliver_background_result(self, boot, call, task_id):
        """Observe one durable job; this method can never submit device work."""
        try:
            until = time.monotonic()+100
            while True:
                result = self.manager.query(task_id, self.chip, boot, call)
                if result['state'] not in {'pending', 'submitting'} or time.monotonic() >= until:
                    break
                await asyncio.sleep(0.1)
            value = self._result_value(result)
            if value['state'] in {'pending', 'submitting'}:
                value.update(state='unknown', execution_state='unconfirmed')
            text=json.dumps(value, ensure_ascii=False)
            for attempt in range(2):
                try:
                    receipt = await asyncio.to_thread(self.provider.transport.request, 'task_reply',
                                                     deadline=time.time()+8, expected_boot=boot,
                                                     call_id=call, task_id=task_id, text=text)
                    break
                except DeviceError as error:
                    # Only the idempotent result delivery can be repeated.
                    # Neither this loop nor firmware can execute device work.
                    if attempt or error.code not in {'network_result_unknown','network_not_dispatched','network_device_offline'}:
                        raise
                    await asyncio.sleep(0.5)
            accepted = isinstance(receipt, dict) and receipt.get('ok') is True
            self._record_delivery(dict(call_id=call, boot=boot, kind='background_result',
                                      task_id=task_id, task_state=value['state'],
                                      native_reply_state='submitted' if accepted else 'rejected'))
        except asyncio.CancelledError:
            raise
        except Exception as error:
            logging.warning('native_background_result=%s', getattr(error, 'code', type(error).__name__))
            self._record_delivery(dict(call_id=call, boot=boot, kind='background_result', task_id=task_id,
                                      task_state='unconfirmed_delivery', native_reply_state='unknown'))

    def _record_delivery(self, evidence):
        directory = getattr(self.provider, 'directory', None)
        if directory is None:
            return
        evidence = dict(evidence, observed_at=time.time())
        directory = Path(directory)
        save_private(directory/'native-tool-status.json', evidence)
        path = directory/'native-tool-events.json'
        try:
            history = json.loads(path.read_text()) if path.exists() else []
        except (OSError, ValueError):
            history = []
        save_private(path, (history+[evidence])[-100:])

    @staticmethod
    def _result_value(result):
        value = {k: result[k] for k in ('task_id', 'state', 'from_previous_turn') if k in result}
        if result['state'] == 'reply_received':
            reply = result.get('platform_reply', {}).get('text') or 'IMPO 返回为空，执行未确认。'
            value['platform_reply'] = {'text': reply}
            while len(json.dumps(value, ensure_ascii=False).encode()) > 780:
                reply = reply[:-20]
                value['platform_reply'] = {'text': reply+'（结果已截短）'}
        else:
            value.update(execution_state='unconfirmed',
                         message='原任务最终结果仍在等待或尚未确认，不能判断没发过去或执行失败。只查询原任务，不重发。')
        return value

    async def _accept_background(self, boot, pending):
        call = pending['call_id']
        # Include time waiting behind another task in the 90s deadline. A new
        # request cannot silently wait indefinitely and execute much later.
        budget=min(90, pending['remaining_ms']/1000-10)
        result = self.manager.start(self.chip, boot, call, pending['request'], deadline=time.time()+max(0,budget))
        task_id = result['task_id']
        value = dict(task_id=task_id, state='submitting', execution_state='unconfirmed',
                     message='已受理本轮任务，最终结果仍在等待。不是执行成功或失败，也不代表目标设备占用。结果到达后盒子播报；不要重复委托或反复查询。新独立指令仍可调用impo_delegate。')
        try:
            receipt = await asyncio.to_thread(self.provider.transport.request, 'accept', deadline=time.time()+8,
                                             expected_boot=boot, call_id=call, task_id=task_id,
                                             text=json.dumps(value, ensure_ascii=False))
            self._record_delivery(dict(call_id=call, boot=boot, kind='background_accept', task_id=task_id,
                                      task_state=result['state'],
                                      native_reply_state='submitted' if receipt.get('ok') is True else 'rejected'))
        finally:
            # An uncertain accept receipt cannot justify repeating the action.
            # task_reply can also complete an unacknowledged original call.
            key=(boot, task_id)
            if key not in self.result_jobs:
                job=asyncio.create_task(self._deliver_background_result(boot, call, task_id))
                self.result_jobs[key]=job
                job.add_done_callback(lambda _job: self.result_jobs.pop(key, None))

    async def _poll(self, stop):
        while not stop.is_set():
            try:
                if self.manager.runner is not None:
                    hello = await asyncio.to_thread(self.provider.handshake, time.time()+5)
                    reply = await asyncio.to_thread(self.provider.transport.request, "poll",
                                                    deadline=time.time()+5, expected_boot=hello["boot"])
                    pending = reply.get("pending") if reply.get("ok") is True else None
                    if pending:
                        if (pending.get("provenance") != "native_cloud_tool_arguments"
                                or type(pending.get("remaining_ms")) is not int
                                or pending["remaining_ms"] < 10000):
                            raise DeviceError("stale_tool_call", "No delayed device task dispatch")
                        await self._handle(hello["boot"], pending)
            except asyncio.CancelledError:
                raise
            except Exception as error:
                logging.warning("native_poll=%s", getattr(error, "code", type(error).__name__))
            try:
                await asyncio.wait_for(stop.wait(), 0.8)
            except asyncio.TimeoutError:
                pass

    async def _handle(self, boot, pending):
        call = pending["call_id"]
        if pending.get('background') is True and pending.get('kind') == 'delegate':
            try:
                await self._accept_background(boot, pending)
                return
            except TaskError as error:
                text=json.dumps(dict(state='error', error=str(error), next='本次未受理，不自动重发。'), ensure_ascii=False)
                await asyncio.to_thread(self.provider.transport.request, 'reply', deadline=time.time()+8,
                                        expected_boot=boot, call_id=call, text=text)
                return
        if pending.get("kind") == "story":
            # A local content read, never an agent task or playback action.
            try:
                value = await asyncio.to_thread(self.provider.story.read_native)
            except Exception:
                value = {"state": "error", "error": "story_storage_unavailable"}
            text = json.dumps(value, ensure_ascii=False, separators=(",", ":"))
            if len(text.encode()) > 16000:
                raise DeviceError("invalid_story_state", "Story exceeds native reply capacity")
            receipt = await asyncio.to_thread(self.provider.transport.request, "reply", deadline=time.time()+5,
                                             expected_boot=boot, call_id=call, text=text)
            save_private(Path(self.provider.directory)/"native-story-status.json", {
                "call_id": call, "boot": boot, "state": value["state"],
                "story": {k: v for k, v in (value.get("story") or {}).items() if k != "content"},
                "native_reply_state": "submitted" if receipt.get("ok") else "rejected",
                "observed_at": time.time()})
            return
        # Native cloud tool arguments are never relabelled as exact final ASR.
        budget = 0 if pending.get('background') is True else min(self.wait_seconds, pending["remaining_ms"]/1000-10)
        try:
            if pending.get("kind") == "delegate":
                # One durable task per call; polling or a lost reply cannot
                # resubmit its physical action.
                result = self.manager.start(self.chip, boot, call, pending["request"])
            elif pending.get("kind") == "result":
                result = self.manager.query(pending["task_id"], self.chip, boot, call)
            elif pending.get("kind") == "last_result":
                task_id = self.manager.store.latest_id(self.chip, boot)
                result = self.manager.query(task_id, self.chip, boot, call)
            else:
                raise TaskError("invalid_native_tool_kind")
            task_id = result["task_id"]
            until = time.monotonic()+max(0, budget)
            while time.monotonic() < until and result["state"] in {"pending", "submitting"}:
                await asyncio.sleep(0.1)
                result = self.manager.query(task_id, self.chip, boot, call)
            value = {k: result[k] for k in ("task_id", "state", "from_previous_turn") if k in result}
            if result["state"] == "reply_received":
                reply = result.get("platform_reply", {}).get("text") or "IMPO 返回为空，执行未确认。"
                value["platform_reply"] = {"text": reply}
                # Keep the envelope valid JSON even for a long UTF-8 reply.
                while len(json.dumps(value, ensure_ascii=False).encode()) > 780:
                    reply = reply[:-20]
                    value["platform_reply"] = {"text": reply + "（结果已截短）"}
            else:
                if result["state"] in {"pending", "submitting"}:
                    value.update(result_pending=True, execution_state="unconfirmed",
                                 message="原任务最终结果仍在等待；不能据此说排队、没发过去或失败，任务也可能已经执行。",
                                 next_tool="impo_task_result", next_arguments={"task_id": task_id},
                                 next="用同一task_id查询原结果，不重新委托、不补拍。")
                else:
                    value.update(execution_state="unconfirmed",
                                 message="未收到最终结果，不能判断没发过去或执行失败；任务可能已经执行。",
                                 next_tool="task_result", next_arguments={},
                                 next="只查询原任务，不重发、不补拍。")
        except TaskError as error:
            value = {"state": "error", "error": str(error), "next": "不要重新委托原动作。"}
        text = json.dumps(value, ensure_ascii=False)
        evidence = {"call_id": call, "boot": boot, "kind": pending.get("kind"),
                    "task_id": value.get("task_id"), "task_state": value["state"],
                    "wait_budget_seconds": max(0, budget),
                    "native_reply_state": "unknown"}
        try:
            receipt = await asyncio.to_thread(self.provider.transport.request, "reply", deadline=time.time()+8,
                                             expected_boot=boot, call_id=call, text=text)
            if not isinstance(receipt, dict) or receipt.get("ok") is not True:
                evidence["native_reply_state"] = "rejected"
                raise DeviceError("native_reply_rejected", "Native tool response was not accepted; do not replay")
            evidence["native_reply_state"] = "submitted"
        finally:
            directory = getattr(self.provider, "directory", None)
            if directory is not None:
                evidence["observed_at"] = time.time()
                directory = Path(directory)
                save_private(directory/"native-tool-status.json", evidence)
                # Bounded metadata history distinguishes task completion from
                # delivery to firmware; neither is a human hearing receipt.
                history_path = directory/"native-tool-events.json"
                try:
                    history = json.loads(history_path.read_text()) if history_path.exists() else []
                except (OSError, ValueError):
                    history = []
                save_private(history_path, (history + [evidence])[-100:])

    async def run(self, stop):
        poll = asyncio.create_task(self._poll(stop))
        try:
            await self.channel_worker.run(stop)
        finally:
            poll.cancel()
            await asyncio.gather(poll, return_exceptions=True)
            jobs=list(self.result_jobs.values())
            for job in jobs:
                job.cancel()
            await asyncio.gather(*jobs, return_exceptions=True)

    async def close(self):
        await self.channel_worker.close()


async def run(config_path):
    _, registry, state_root = load(config_path)
    if set(registry.devices) != {"ls26-office"}:
        raise DeviceError("invalid_config", "This service owns only the independently paired Wangdaozhang box")
    device = registry.devices["ls26-office"]
    if device.get("route") != "wangdaozhang_native":
        raise DeviceError("invalid_config", "Use the dedicated native service route")
    if device.get("physical_device_id") != "f17c0a1a322ed2ad":
        raise DeviceError("identity_conflict", "This commissioning service is bound to the inspected chip")
    directory = state_root / device["id"]
    stable = identity(state_root, device)
    pairing = json.loads((directory/"pairing.json").read_text())
    if pairing.get("node_id") != stable["node_id"]:
        raise DeviceError("identity_conflict", "Preserve this device's existing independent pairing")
    provider = NativeProvider(device["service"], stable["physical_device_id"], directory)
    store = TaskStore(directory/"native-tasks.sqlite3", task_prefix="wd-")
    manager = TaskManager(store, retain_cancelled_results=True)
    controller = Controller(registry, Journal(state_root/"operations.sqlite3"), {device["id"]: provider})
    os.environ["IMPOGADGET_STATE_DIR"] = str(directory)
    _, Description, _, Outcome, Service, default_host = sdk_imports()
    Session = build_session_class(MonitoredLinkSession)

    class NativeDescription(Description):
        def register_params(self):
            return {**super().register_params(), "product_id": stable["product_id"], "platform": sys.platform}

    available = {**SPECS, **story_specs(), "speaker.playback_status": STATUS_SPEC}
    specs = {k: available[k] for k in device["commands"]}
    specs["device.health"] = dict(specs["device.health"], description="Read this box's authenticated network identity, native firmware, cloud state and actual/persistent volume. Network reachability and actual conversation/hearing are separate.")
    if set(specs) != provider.commands:
        raise DeviceError("invalid_config", "Native commands must match the finite implementation")
    description = NativeDescription(node_id=stable["node_id"], display_name="王道长盒子", version=VERSION, commands=specs)
    state = {"version": VERSION, "transport": "https_outbound", "impo_registered": False, "chat_subscribed": False,
             "physical_audio_verified": False, "source_input_provenance": "native_cloud_tool_arguments"}

    def record(link):
        state.update(link=link, impo_registered=link.get("state") == "registered", observed_at=time.time())
        save_private(directory/"native-service-status.json", state)

    def ready(value):
        state.update(chat_subscribed=value, observed_at=time.time())
        save_private(directory/"native-service-status.json", state)

    class NativeService(Service):
        async def _session(self, vm, pairing):
            try:
                await asyncio.to_thread(provider.handshake, time.time()+8)
            except Exception as error:
                logging.warning("native_handshake=%s", getattr(error, "code", type(error).__name__))
                await asyncio.sleep(3)
                return Outcome.CLOSED, 0
            session = Session(recorder=record, controller=controller, source=device["id"],
                              state_path=directory/"link-state.json", noise_host=pairing.get("noise_host") or default_host,
                              vm_id=vm["vm_id"] or vm["vm_name"], vm_auth_token=vm["vm_auth_token"],
                              device=description, run_command=None)
            self._current = session
            started = time.monotonic()

            def worker():
                channel = TaskChannelWorker(session, manager, account_ref=stable["owner_ref"],
                                            node_id=stable["node_id"], session_id="wangdaozhang-native-tasks-v1",
                                            state_path=directory/"native-chat.json",
                                            source_kind="wangdaozhang_native", on_ready=ready)
                return NativeWorker(channel, manager, provider, stable["physical_device_id"])

            try:
                outcome = await run_link_with_uplink(session, self._stop, worker)
            except Exception as error:
                logging.warning("native_impo_link=%s", type(error).__name__)
                outcome = Outcome.CLOSED
            finally:
                self._current = None
            return outcome, time.monotonic()-(session.registered_at or started)

    service = NativeService(identity=SimpleNamespace(node_id=stable["node_id"]), executor=None)
    loop = asyncio.get_running_loop()
    for signum in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(signum, service.stop)
    try:
        with process_lock(directory):
            provider.transport.start()
            await service.run()
    finally:
        await manager.close()
        await asyncio.to_thread(provider.story.close)
        await asyncio.to_thread(provider.transport.close)
        await asyncio.to_thread(provider.audio.close)
        store.db.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", required=True)
    args = parser.parse_args()
    os.umask(0o077)
    asyncio.run(run(args.config))


if __name__ == "__main__":
    main()
