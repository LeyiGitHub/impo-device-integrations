"""Validate versioned A02 status replies before using them as idle evidence."""


def decode_status(result):
    if not isinstance(result, dict) or not isinstance(result.get("text"), dict):
        raise ValueError("invalid_device_status_envelope")
    data = result["text"].get("impo_state")
    if not isinstance(data, dict) or type(data.get("fsm")) is not int or data["fsm"] not in range(8):
        raise ValueError("invalid_device_FSM")
    version = data.get("version")
    if type(version) is not int or version not in (1, 2):
        raise ValueError("unsupported_device_state_version")
    flags = ("net_playing", "stable", "listening") if version == 1 else (
        "net_playing", "recording", "pcm_playing", "recording_known", "pcm_known", "stable")
    if any(type(data.get(k)) is not int or data[k] not in (0, 1) for k in flags):
        raise ValueError("invalid_device_state_flag")
    if type(data.get("local_audio_covered")) is not bool:
        raise ValueError("explicit_audio_coverage_required")
    if version == 1:
        if data["local_audio_covered"] or data["listening"] != int(data["fsm"] == 6):
            raise ValueError("invalid_legacy_state_coverage")
        return dict(data), None
    if any(type(data.get(k)) is not int or not 0 <= data[k] <= 0xffffffff for k in ("seq", "pcm_write_seq")):
        raise ValueError("invalid_device_sequence")
    if data["local_audio_covered"] and not (data["stable"] and data["recording_known"] and data["pcm_known"]):
        raise ValueError("inconsistent_device_coverage")
    report = None
    if data["local_audio_covered"]:
        report = {"seq": data["seq"], "fsm": "idle" if data["fsm"] == 3 else
            "listening" if data["fsm"] == 6 else "speaking" if data["fsm"] == 7 else
            "sleep" if data["fsm"] in (4, 5) else "thinking",
            "recording": bool(data["recording"]), "playing": bool(data["net_playing"] or data["pcm_playing"])}
    return {**data, "listening": int(data["fsm"] == 6)}, report
