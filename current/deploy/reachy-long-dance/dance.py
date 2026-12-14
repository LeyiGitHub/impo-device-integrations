"""Bounded official dance jobs, using the same cancellable motion writer."""

import asyncio
import logging
import time
import uuid

import numpy as np
from scipy.spatial.transform import Rotation, Slerp

from .reachy_dance_catalogue import PHRASES, PHRASE_SECONDS, SHOWS, STAGE_BPM, catalogue

logger = logging.getLogger(__name__)

# Start with smooth moves; each complete trajectory is still checked by IK.
ROUTINES = ("routine", "routine_gentle", "routine_playful")
MOVES = ("pendulum_swing", "head_tilt_roll", "side_to_side_sway")
AVAILABLE = (*ROUTINES, *MOVES, *SHOWS)
PREPARABLES = (*ROUTINES, *MOVES, *PHRASES)


class DanceRoutine:
    """A local choreography assembled from official moves, with smooth joins."""

    anchor_body = 0.0

    def __init__(self, selected="routine", factory=None):
        self.preparation_spec = selected if factory is None else None
        if factory is None:
            from reachy_mini_dances_library.dance_move import DanceMove

            factory = DanceMove
        names = {
            "routine": (
                "head_tilt_roll",
                "side_to_side_sway",
                "dizzy_spin",
                "pendulum_swing",
            ),
            "routine_gentle": (
                "pendulum_swing",
                "side_to_side_sway",
                "pendulum_swing",
                "head_tilt_roll",
            ),
            "routine_playful": (
                "head_tilt_roll",
                "pendulum_swing",
                "head_tilt_roll",
                "side_to_side_sway",
            ),
            **PHRASES,
        }.get(selected, (selected,))
        self.segments = []
        self.duration = 0.0
        neutral = (np.eye(4), np.deg2rad([-10.0, 10.0]), 0.0)
        previous = neutral
        for name in names:
            clip = factory(name)
            clip.default_bpm = STAGE_BPM if selected in PHRASES else 60
            self._append(1.0, self._blend(previous, clip.evaluate(0)))
            self._append(float(clip.duration), clip.evaluate)
            previous = clip.evaluate(clip.duration)
        self._append(1.0, self._blend(previous, neutral))
        if selected in PHRASES:
            remaining = PHRASE_SECONDS - self.duration
            if remaining < -1e-6:
                raise ValueError("Stage phrase exceeds its complete time slot")
            if remaining > 1e-6:
                self._append(remaining, lambda _t: neutral)

    def _append(self, duration, evaluate):
        self.segments.append((self.duration, duration, evaluate))
        self.duration += duration

    @staticmethod
    def _blend(a, b):
        rotations = Slerp([0, 1], Rotation.from_matrix([a[0][:3, :3], b[0][:3, :3]]))

        def evaluate(t):
            u = min(1.0, max(0.0, t))
            u = min(1.0, max(0.0, 10 * u**3 - 15 * u**4 + 6 * u**5))
            pose = np.eye(4)
            pose[:3, :3] = rotations(u).as_matrix()
            pose[:3, 3] = (1 - u) * a[0][:3, 3] + u * b[0][:3, 3]
            return (
                pose,
                (1 - u) * np.asarray(a[1]) + u * np.asarray(b[1]),
                (1 - u) * a[2] + u * b[2],
            )

        return evaluate

    def evaluate(self, t):
        t = min(self.duration, max(0.0, float(t)))
        for start, duration, evaluate in self.segments:
            if t <= start + duration:
                pose, antennas, body = evaluate(t - start)
                # Preserve the original trajectory on every channel. Safety
                # validation may reject a move, never silently shrink it.
                return np.array(pose, copy=True), np.asarray(antennas).copy(), float(body)
        raise ValueError("Invalid dance time")


class DanceService:
    def __init__(self, capabilities):
        self.caps = capabilities
        self.task = None
        self.warmup_task = None
        self._started = asyncio.Event()
        self.status = {"state": "idle", "available_moves": list(AVAILABLE),
                       "programmes": catalogue()}

    def start_warmup(self):
        if self.warmup_task is None:
            self.warmup_task = asyncio.create_task(self._warmup())

    async def _warmup(self):
        import os
        import sys
        from pathlib import Path
        process = None
        try:
            env = dict(os.environ, OPENBLAS_NUM_THREADS="1", OMP_NUM_THREADS="1", MKL_NUM_THREADS="1",
                       PYTHONPATH=str(Path(__file__).resolve().parent.parent))
            process = await asyncio.create_subprocess_exec(sys.executable, "-m", "reachy_gateway.dance_prepare", "--warmup",
                env=env, stdout=asyncio.subprocess.DEVNULL, stderr=asyncio.subprocess.DEVNULL)
            async with asyncio.timeout(180):
                code = await process.wait()
            logger.info("DANCE_CACHE_WARMUP exit_code=%s", code)
        except asyncio.CancelledError:
            raise
        except Exception as exc:
            logger.warning("DANCE_CACHE_WARMUP failed=%s", type(exc).__name__)
        finally:
            if process is not None and process.returncode is None:
                try:
                    process.kill()
                except ProcessLookupError:
                    pass
                await process.wait()

    async def stop_warmup(self):
        if self.warmup_task is not None and not self.warmup_task.done():
            self.warmup_task.cancel()
            await asyncio.gather(self.warmup_task, return_exceptions=True)

    def start(self, args):
        if self.task and not self.task.done():
            return {"status": "error", "error": "Dance already running; stop it first"}
        name = args.get("name") or args.get("move", "random")
        if not isinstance(name, str):
            return {"status": "error", "error": "Invalid dance name"}
        repeat = args.get("repeat", 1)
        if type(repeat) is not int or not 1 <= repeat <= 3:
            return {"status": "error", "error": "Invalid repeat"}
        if name in SHOWS and repeat != 1:
            return {"status": "error", "error": "Long dance programmes run once; repeat must be 1"}
        item = None
        try:
            if hasattr(self.caps, "scenes"):
                if name == "random":
                    item = self.caps.scenes.choose("dance")
                else:
                    try:
                        item = self.caps.scenes.choose("dance", name)
                    except ValueError:
                        if name not in AVAILABLE:
                            raise
            if item:
                name = item.get("dance", item["id"])
            if item and "document" in item:
                clips = [(name, item["document"])]
            else:
                if name == "random":
                    name = "routine"
                if name not in AVAILABLE:
                    raise ValueError("Invalid dance")
                if name in SHOWS:
                    clips = [(part, DanceRoutine(part)) for part in SHOWS[name]["phrases"]]
                else:
                    clips = [(name, DanceRoutine(name))]
        except (ImportError, KeyError, ValueError, OSError) as exc:
            return {"status": "error", "error": str(exc)}
        self.status = {
            "state": "starting",
            "move": name,
            "repeat": repeat,
            "dance_id": uuid.uuid4().hex,
            "created_unix_ms": round(time.time() * 1000),
            "available_moves": list(AVAILABLE),
            "programmes": catalogue(),
            "segments_total": len(clips) * repeat,
            "segments_completed": 0,
            "nominal_seconds": SHOWS[name]["seconds"] if name in SHOWS else None,
            "audio_included": False,
        }
        self._started = asyncio.Event()
        self.task = asyncio.create_task(self._run(clips, name, repeat))
        return {"status": "accepted", "move": name, "repeat": repeat,
                "dance_id": self.status["dance_id"]}

    async def start_confirmed(self, args, *, timeout=45):
        await self.stop_warmup()  # Foreground preparation gets the CPU first.
        accepted = self.start(args)
        if accepted.get("status") != "accepted":
            return accepted
        task, event, status = self.task, self._started, self.status
        waiter = asyncio.create_task(event.wait())
        try:
            done, _ = await asyncio.wait((task, waiter), timeout=timeout,
                                         return_when=asyncio.FIRST_COMPLETED)
            if not done:
                task.cancel()
                await asyncio.gather(task, return_exceptions=True)
                return {**accepted, "status": "error", "error": "Dance startup timed out"}
            if task.done():
                state = status["state"]
                return {**accepted, "status": state,
                        "result": status.get("result"),
                        "error": status.get("error", "")}
            return {**accepted, "status": "started", "execution_complete": False,
                    "confirmation": "validated_entry_and_motion_started"}
        except asyncio.CancelledError:
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
            raise
        finally:
            waiter.cancel()
            await asyncio.gather(waiter, return_exceptions=True)

    def _confirm_started(self):
        self.status["state"] = "running"
        self.status.setdefault("started_unix_ms", round(time.time() * 1000))
        self._started.set()
        logger.info("DANCE_EXECUTION_STARTED move=%s", self.status.get("move"))

    async def _run(self, clips, name, repeat):
        try:
            async with self.caps.pause_tracking():
                for _ in range(repeat):
                    for segment_name, clip in clips:
                        if self.caps.posture != "awake" or self.caps._closed:
                            self.status["state"] = "cancelled"
                            return
                        self.status.update(active_segment=segment_name,
                                           segment_index=self.status["segments_completed"] + 1)
                        if isinstance(clip, dict):
                            result = await self.caps.motion.play_choreography(clip, on_started=self._confirm_started)
                        else:
                            result = await self.caps.motion.play_recorded(
                                clip, name="dance:" + segment_name, sound=False, on_started=self._confirm_started
                            )
                        self.status["result"] = result
                        if result.get("status") != "completed":
                            self.status["state"] = result.get("status", "error")
                            return
                        self.status["segments_completed"] += 1
                self.status["state"] = "completed"
        except asyncio.CancelledError:
            self.status["state"] = "cancelled"
            raise
        except Exception as exc:  # noqa: BLE001 -- Report asynchronous task failures.
            self.status.update(state="error", error=str(exc))
        finally:
            self.status["finished_unix_ms"] = round(time.time() * 1000)
            logger.info("DANCE_EXECUTION_TERMINAL move=%s state=%s result=%s error=%s",
                        name, self.status.get("state"), self.status.get("result"), self.status.get("error"))
            self.caps.tracking.reset_target()

    async def stop(self):
        if self.task and not self.task.done():
            self.task.cancel()
            await asyncio.gather(self.task, return_exceptions=True)
        return {"status": "completed", "dance": dict(self.status)}
