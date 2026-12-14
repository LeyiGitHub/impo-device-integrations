import pytest
from impo_devices.xiaoxin_state import decode_status
from impo_devices.xiaoxin_duplex import IdleEvidence


def envelope(**edits):
    data = {"version": 2, "fsm": 3, "net_playing": 0, "recording": 0, "pcm_playing": 0,
        "recording_known": 1, "pcm_known": 1, "stable": 1, "local_audio_covered": True,
        "seq": 10, "pcm_write_seq": 20}
    return {"type": "text", "text": {"impo_state": {**data, **edits}}}


def test_full_driver_evidence_can_establish_idle_but_invalidating_does_not_reuse_sequence():
    data, report = decode_status(envelope())
    idle = IdleEvidence()
    idle.connect("current")
    assert idle.update("current", report)
    assert idle.status() == "idle"
    idle.invalidate()
    assert idle.status() == "unknown"
    assert not idle.update("current", report)


@pytest.mark.parametrize("edits", [{"recording": 1}, {"pcm_playing": 1},
    {"net_playing": 1}, {"fsm": 6}, {"fsm": 7}, {"fsm": 5}])
def test_any_active_capture_player_or_unadapted_sleep_is_not_eligible(edits):
    _, report = decode_status(envelope(**edits))
    idle = IdleEvidence()
    idle.connect("current")
    assert idle.update("current", report)
    assert idle.status() == "busy"


@pytest.mark.parametrize("edits", [{"local_audio_covered": False, "recording_known": 0},
    {"local_audio_covered": False, "pcm_known": 0}, {"local_audio_covered": False, "stable": 0}])
def test_unknown_driver_or_unstable_snapshot_never_produces_idle_evidence(edits):
    assert decode_status(envelope(**edits))[1] is None


@pytest.mark.parametrize("edits", [{"recording_known": 0}, {"pcm_known": 0}, {"stable": 0},
    {"recording": True}, {"seq": False}, {"seq": -1}, {"pcm_write_seq": 1 << 32},
    {"fsm": True}, {"version": 3}])
def test_reject_inconsistent_or_wrongly_typed_state(edits):
    with pytest.raises(ValueError):
        decode_status(envelope(**edits))
