"""Tuya camera controls and sampled visual observations for the personal HA box."""
import asyncio
from collections import deque
from contextlib import suppress
from datetime import datetime, timezone
from pathlib import Path
import time

import numpy as np
import voluptuous as vol
from homeassistant.components.camera import async_get_stream_source
from homeassistant.const import EVENT_HOMEASSISTANT_STOP
from homeassistant.exceptions import HomeAssistantError
from homeassistant.helpers import device_registry, entity_registry
from homeassistant.helpers.storage import Store

from .vision import PersonClassifier

DOMAIN = "impo_tuya"
CAMERA = "camera.ke_ting_zhi_neng_she_xiang_ji"
PRODUCT = "6smztnhugi08ja08"
PRIVACY = "switch.ke_ting_zhi_neng_she_xiang_ji_privacy_mode"
DIRECTIONS = {"up": "0", "right": "2", "down": "4", "left": "6"}
STATUS = "sensor.impo_tuya_observations"


def utcnow():
    return datetime.now(timezone.utc).isoformat()


class Monitor:
    def __init__(self, hass, model, history):
        self.hass, self.model = hass, model
        self.store = Store(hass, 1, DOMAIN + ".events")
        self.history = deque(history, maxlen=12)
        self.lock = asyncio.Lock()
        self.ignore_until = 0
        self.frames = 0
        self.last_frame = None
        self.last_event = {}
        self.status = "starting"
        self.process = None

    def report(self, state):
        self.status = state
        self.hass.states.async_set(STATUS, state, {
            "friendly_name": "涂鸦摄像机画面识别", "last_frame": self.last_frame,
            "frames": self.frames, "recent": list(self.history),
        })

    def observe(self, kind, score=None):
        now = time.monotonic()
        if now - self.last_event.get(kind, -1000) < 12:
            return
        self.last_event[kind] = now
        event = {"kind": kind, "time": utcnow(), "camera": CAMERA}
        if score is not None:
            event["score"] = round(score, 3)
        self.history.appendleft(event)
        self.hass.bus.async_fire("impo_tuya_observation", dict(event))
        self.store.async_delay_save(lambda: list(self.history), 1)
        self.report("monitoring")

    def target(self):
        entity = entity_registry.async_get(self.hass).async_get(CAMERA)
        if not entity or entity.platform != "tuya":
            raise HomeAssistantError("Tuya camera unavailable")
        entry = self.hass.config_entries.async_get_entry(entity.config_entry_id)
        reg = device_registry.async_get(self.hass).async_get(entity.device_id)
        if not reg or not entry or not hasattr(entry, "runtime_data"):
            raise HomeAssistantError("Tuya account unavailable")
        manager = entry.runtime_data.manager
        for domain, identifier in reg.identifiers:
            if domain == "tuya" and (dev := manager.device_map.get(identifier)):
                if dev.product_id == PRODUCT and dev.online:
                    return manager, dev
        raise HomeAssistantError("Configured Tuya camera offline or changed")

    async def move(self, call):
        direction = call.data["direction"]
        manager, device = self.target()
        async def send(code, value):
            if code not in device.function:
                raise HomeAssistantError("Unsupported Tuya function")
            await self.hass.async_add_executor_job(manager.send_commands, device.id, [{"code": code, "value": value}])
        if direction == "stop":
            await send("ptz_stop", True)
            return
        if self.lock.locked():
            raise HomeAssistantError("Camera already moving")
        async with self.lock:
            self.ignore_until = time.monotonic() + 20
            try:
                await send("ptz_control", DIRECTIONS[direction])
                await asyncio.sleep(0.18)
            finally:
                try:
                    await send("ptz_stop", True)
                finally:
                    self.ignore_until = time.monotonic() + 3

    def classify(self, frame, mask):
        # Crop around the moving region as well as testing the full field of view.
        y, x = np.nonzero(mask)
        scores = [self.model.score(frame)]
        if len(x):
            cx = int(np.median(x)) * 4
            left = max(0, min(frame.shape[1] - 120, cx - 60))
            scores.append(self.model.score(frame[:, left:left+120]))
        return max(scores)

    async def consume(self):
        self.target()
        url = await asyncio.wait_for(async_get_stream_source(self.hass, CAMERA), 15)
        if not url:
            raise HomeAssistantError("Tuya stream unavailable")
        args = ["ffmpeg", "-nostdin", "-loglevel", "error"]
        if url.startswith(("rtsp://", "rtsps://")):
            args += ["-rtsp_transport", "tcp"]
        self.process = await asyncio.create_subprocess_exec(*args, "-i", url,
            "-an", "-vf", "fps=2,scale=192:108", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1",
            stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.DEVNULL)
        previous = None
        moving_at = -1000
        hits = 0
        try:
            while self.hass.states.is_state(PRIVACY, "off"):
                raw = await asyncio.wait_for(self.process.stdout.readexactly(192 * 108), 20)
                frame = np.frombuffer(raw, dtype=np.uint8).reshape(108, 192)
                small = frame.reshape(27, 4, 48, 4).mean(axis=(1, 3))
                # Ignore the camera timestamp overlay at the top.
                small[:3] = 0
                self.frames += 1
                self.last_frame = utcnow()
                now = time.monotonic()
                if previous is not None and now > self.ignore_until:
                    mask = np.abs(small - previous) > 16
                    if mask.mean() >= 0.012:
                        moving_at = now
                        self.observe("scene_change")
                    if now - moving_at <= 1.5:
                        score = await self.hass.async_add_executor_job(self.classify, frame, mask)
                        hits = hits + 1 if score >= 0.72 else 0
                        if hits >= 2:
                            self.observe("person_in_motion_scene", score)
                    else:
                        hits = 0
                else:
                    hits = 0
                    moving_at = -1000
                previous = small
                if self.status != "monitoring" or self.frames % 60 == 0:
                    self.report("monitoring")
        finally:
            if self.process.returncode is None:
                with suppress(ProcessLookupError):
                    self.process.kill()
            await self.process.wait()
            self.process = None

    async def run(self):
        backoff = 3
        while True:
            if not self.hass.states.is_state(PRIVACY, "off"):
                self.report("paused_or_unavailable")
                await asyncio.sleep(4)
                continue
            before = self.frames
            try:
                await self.consume()
            except (TimeoutError, OSError, asyncio.IncompleteReadError, HomeAssistantError, ValueError):
                self.report("reconnecting")
            except Exception as exc:
                self.report("error_" + type(exc).__name__)
            backoff = 3 if self.frames != before else min(30, backoff * 2)
            await asyncio.sleep(backoff)


async def async_setup(hass, config):
    store = Store(hass, 1, DOMAIN + ".events")
    model = await hass.async_add_executor_job(PersonClassifier)
    monitor = Monitor(hass, model, await store.async_load() or [])
    hass.services.async_register(DOMAIN, "move", monitor.move,
        schema=vol.Schema({vol.Required("direction"): vol.In([*DIRECTIONS, "stop"])}))
    # This task lives until HA shutdown, independently of startup completion.
    task = hass.async_create_background_task(monitor.run(), "impo_tuya_vision")
    async def stopping(event):
        task.cancel()
        with suppress(asyncio.CancelledError):
            await task
        await monitor.store.async_save(list(monitor.history))
    hass.bus.async_listen_once(EVENT_HOMEASSISTANT_STOP, stopping)
    return True
