"""Runtime task ownership only; no account, network or device effects."""
import asyncio
import unittest

from impo_devices.core import DeviceError
from impo_devices.runtime import run_link_with_uplink, uplink_config


class ConfigTests(unittest.TestCase):
    def device(self):
        return {"id": "arcs-mini", "route": "lifelike_network", "commands": ["device.health"],
                "uplink": {"enabled": True, "contract": "ls26-uplink-v1", "session_id": "ls26-voice-v1",
                           "source_output_policy": "correlated_reply_only"}}

    def test_default_off_and_strict_enable(self):
        self.assertIsNone(uplink_config({}))
        self.assertIsNone(uplink_config({"uplink": {"enabled": False}}))
        self.assertEqual(uplink_config(self.device())["session_id"], "ls26-voice-v1")
        for value in (None, {}, True, {"enabled": 1}, {"enabled": "true"}, {"enabled": True}):
            with self.subTest(value=value), self.assertRaises(DeviceError):
                uplink_config({"uplink": value})

    def test_reject_other_devices_and_duplicate_output_paths(self):
        for key, value in (("id", "another-device"), ("route", "ls26_usb"),
                           ("commands", ["device.health", "speaker.say"])):
            device = self.device()
            device[key] = value
            with self.subTest(key=key), self.assertRaises(DeviceError):
                uplink_config(device)
        for key, value in (("session_id", "bad/session"), ("source_output_policy", "prompt-only"),
                           ("contract", "unknown")):
            device = self.device()
            device["uplink"][key] = value
            with self.subTest(key=key), self.assertRaises(DeviceError):
                uplink_config(device)


class LifecycleTests(unittest.IsolatedAsyncioTestCase):
    async def scenario(self, *, link_ends=False, worker_fails=False, close_fails=False):
        stop, started, registered, closed = (asyncio.Event() for _ in range(4))
        instances = []

        class Session:
            registered_at = None

            async def run(self, local_stop):
                await registered.wait()
                self.registered_at = 1
                if link_ends:
                    return "closed"
                try:
                    await local_stop.wait()
                    return "stopped"
                finally:
                    closed.set()

        session = Session()

        class Worker:
            did_close = False

            def __init__(self):
                self.assert_registered = session.registered_at is not None
                instances.append(self)

            async def run(self, local_stop):
                started.set()
                if worker_fails:
                    raise RuntimeError("synthetic worker failure")
                await local_stop.wait()

            async def close(self):
                self.did_close = True
                if close_fails:
                    raise RuntimeError("synthetic close failure")

        task = asyncio.create_task(run_link_with_uplink(session, stop, Worker))
        await asyncio.sleep(.01)
        self.assertEqual(instances, [])
        registered.set()
        if not link_ends:
            await asyncio.wait_for(started.wait(), 1)
            if not worker_fails:
                stop.set()
        if worker_fails or close_fails:
            with self.assertRaises(RuntimeError):
                await asyncio.wait_for(task, 2)
        else:
            self.assertEqual(await asyncio.wait_for(task, 2), "closed" if link_ends else "stopped")
        for instance in instances:
            self.assertTrue(instance.assert_registered)
            self.assertTrue(instance.did_close)
        if not link_ends:
            self.assertTrue(closed.is_set())

    async def test_external_stop_closes_both(self):
        await self.scenario()

    async def test_link_ends_before_registration_consumer(self):
        await self.scenario(link_ends=True)

    async def test_worker_failure_stops_original_link(self):
        await self.scenario(worker_fails=True)

    async def test_cleanup_failure_still_stops_original_link(self):
        await self.scenario(close_fails=True)
