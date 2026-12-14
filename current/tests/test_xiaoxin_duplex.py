import asyncio
from unittest.mock import AsyncMock

import pytest

from impo_devices.xiaoxin_duplex import IdleEvidence, TurnPolicy, TurnRouter, PushQueue


@pytest.mark.parametrize("text,target", [
    ("你去应诺看看哪些设备在线？", "impo"),
    ("你去 IMPO 看看哪些设备在线", "impo"),
    ("你去硬诺看看哪些设备在线。", "impo"),
    ("你去英诺看看哪些设备在线。", "impo"),
    ("你到因诺那边查看哪些设备在线", "impo"),
    ("请英诺帮我查看在线设备", "impo"),
    ("你去英诺哪些设备在线", "impo"),
    ("你去应诺（IMPO）看看哪些设备在线", "impo"),
    ("你去 IMPO 应诺查看在线设备", "impo"),
    ("你去一诺看看哪些设备在线", "impo"),
    ("看看一某一诺看看有哪些是不在线。", "impo"),
    ("你好小新，请你去应诺那边看看哪些设备在线", "impo"),
    ("应诺帮我打开客厅电视", "impo"),
    ("给我讲个故事", "native"),
    ("IMPO 是什么？", "native"),
    ("不要找应诺，给我讲个故事", "native"),
    ("不要去英诺看看设备", "native"),
    ("我听说过英诺这个名字", "native"),
    ("不用去一诺看看哪些设备在线", "native"),
    ("故事里的一个人叫一诺", "native"),
    ("一诺是什么意思", "native"),
    ("退出聊天", "device"),
    ("退出", "device"),
    ("小新停止说话", "device"),
    ("不要退出聊天", "native"),
    ("退出是什么意思", "native"),
])
def test_explicit_invocation_and_native_default(text, target):
    assert TurnPolicy().decide(text).target == target


def test_followup_is_bounded_and_does_not_require_reboot():
    now = [100.0]
    policy = TurnPolicy(clock=lambda: now[0])
    assert policy.decide("你去应诺看看哪些设备在线").target == "impo"
    assert policy.decide("那打开客厅电视").target == "impo"
    now[0] += 46
    assert policy.decide("讲个故事").target == "native"
    assert policy.decide("应诺帮我查一下").target == "impo"
    assert policy.decide("回到小新").target == "native"


def test_unrelated_chat_returns_to_native_even_inside_followup_window():
    policy = TurnPolicy()
    assert policy.decide("你去应诺看看哪些设备在线").target == "impo"
    assert policy.decide("还有哪些在线").target == "impo"
    assert policy.decide("给我讲个短故事").target == "native"


def test_brand_normalization_only_changes_leading_service_not_person_names_in_task():
    from impo_devices.xiaoxin_names import normalize_impo_name
    assert normalize_impo_name("你好，小新，请你去英诺帮我查吴一诺的资料") == "你好，小新，请你去应诺帮我查吴一诺的资料"
    assert normalize_impo_name("给我讲一个吴一诺的故事") == "给我讲一个吴一诺的故事"
    assert normalize_impo_name("你去应诺（IMPO）看看") == "你去应诺看看"


def test_ready_or_old_connection_cannot_prove_device_idle():
    now = [10.0]
    idle = IdleEvidence(clock=lambda: now[0])
    idle.connect("connection-a")
    assert idle.status() == "unknown"
    assert not idle.update("connection-a", {"phase": "ready"})
    report = {"seq": 1, "fsm": "idle", "recording": False, "playing": False}
    assert idle.update("connection-a", report)
    assert idle.status() == "idle"
    assert not idle.update("connection-a", report)
    assert not idle.update("connection-b", {**report, "seq": 2})
    now[0] += 6
    assert idle.status() == "unknown"
    idle.connect("connection-b")
    assert not idle.update("connection-a", {**report, "seq": 3})


@pytest.mark.parametrize("report", [
    {"seq": 1, "fsm": "speaking", "recording": False, "playing": True},
    {"seq": 1, "fsm": "idle", "recording": True, "playing": False},
    {"seq": 1, "fsm": "sleep", "recording": False, "playing": False},
])
def test_non_idle_states_do_not_allow_unsolicited_playback(report):
    idle = IdleEvidence()
    idle.connect("a")
    assert idle.update("a", report)
    assert idle.status() == "busy"


def test_recognition_precedes_exclusive_task_dispatch():
    asr = AsyncMock(return_value="你去应诺看看哪些设备在线")
    native, impo = AsyncMock(), AsyncMock(return_value="test-only")
    router = TurnRouter(asr, native, impo)
    result = asyncio.run(router.run(b"bounded-test-audio"))
    assert result["target"] == "impo"
    native.assert_not_called()
    impo.assert_awaited_once_with(b"bounded-test-audio", "你去应诺看看哪些设备在线")


def test_exit_never_falls_through_to_either_agent_without_local_handler():
    native, impo = AsyncMock(), AsyncMock()
    router = TurnRouter(AsyncMock(return_value="退出聊天"), native, impo)
    result = asyncio.run(router.run(b"audio"))
    assert not result["task_dispatched"]
    native.assert_not_called()
    impo.assert_not_called()


def test_asr_failure_cannot_execute_either_backend():
    native, impo = AsyncMock(), AsyncMock()
    router = TurnRouter(AsyncMock(return_value=""), native, impo)
    assert not (asyncio.run(router.run(b"audio")))["task_dispatched"]
    native.assert_not_called()
    impo.assert_not_called()


def test_impo_failure_is_not_replayed_to_native():
    native = AsyncMock()
    router = TurnRouter(AsyncMock(return_value="应诺帮我打开电视"), native,
                        AsyncMock(side_effect=TimeoutError))
    with pytest.raises(TimeoutError):
        asyncio.run(router.run(b"audio"))
    native.assert_not_called()


def test_push_waits_for_fresh_idle_and_does_not_replay_after_restart(tmp_path):
    now = [100.0]
    idle = IdleEvidence(clock=lambda: now[0])
    idle.connect("device-connection")
    path = tmp_path / "pushes.sqlite3"
    queue = PushQueue(path, idle, allowed_commands={"speaker.say"}, clock=lambda: now[0])
    assert not queue.enqueue("task-a", "speaker.say", {"text": "test"})["executed"]
    assert queue.claim(foreground_busy=False) is None
    idle.update("device-connection", {"seq": 1, "fsm": "idle", "playing": False, "recording": False})
    assert queue.claim(foreground_busy=True) is None
    assert queue.claim(foreground_busy=False)["id"] == "task-a"
    assert queue.claim(foreground_busy=False) is None
    queue.close()
    queue = PushQueue(path, idle, allowed_commands={"speaker.say"}, clock=lambda: now[0])
    assert queue.enqueue("task-a", "speaker.say", {"text": "test"})["state"] == "unknown"
    assert queue.claim(foreground_busy=False) is None
    with pytest.raises(ValueError, match="conflict"):
        queue.enqueue("task-a", "speaker.say", {"text": "changed"})
    queue.close()


def test_queued_push_expires_while_device_busy(tmp_path):
    now = [100.0]
    idle = IdleEvidence(clock=lambda: now[0])
    queue = PushQueue(tmp_path / "pushes.sqlite3", idle, allowed_commands={"speaker.say"}, clock=lambda: now[0])
    queue.enqueue("task-a", "speaker.say", {"text": "test"}, ttl=10)
    now[0] += 11
    idle.connect("a")
    idle.update("a", {"seq": 1, "fsm": "idle", "playing": False, "recording": False})
    assert queue.claim(foreground_busy=False) is None
    assert queue.enqueue("task-a", "speaker.say", {"text": "test"})["state"] == "expired"
    with pytest.raises(ValueError, match="receipt"):
        queue.finish("task-a", "physical_playback_complete")
    queue.close()
