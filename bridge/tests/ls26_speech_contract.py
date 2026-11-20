"""Opt-in Python -> real Go routes -> simulated synthesis/device contract.

Launched only by Gateway's test fixture, with a fresh local SQLite ledger.
This is neither a production client nor evidence of audible hardware playback.
"""
import hashlib
import json
import os
from pathlib import Path
import sqlite3
import time
from urllib.parse import urlsplit

from impo_devices.core import DeviceError
from impo_devices.lifelike_network import AUDIO_EPOCH_SEMANTICS, LifeLikeNetworkProvider, validate_saved_row


def main():
    config = json.loads(os.environ["IMPO_TEST_CONTRACT_CONFIG"])
    origin = urlsplit(config["base_url"])
    assert origin.scheme == "http" and origin.hostname == "127.0.0.1" and origin.port
    expected = {"user_id": "user-test", "tenant_id": "tenant_dev", "product_id": "product_dev",
                "device_id": "device_dev", "robot_device_id": "robot_dev", "source_node_id": "impo-node-test"}
    assert all(config.get(key) == value for key, value in expected.items())
    path = Path(config["provider_state_path"])
    assert path.is_absolute() and not path.exists() and path.parent.is_dir()
    config["voice_enabled"] = True
    provider = LifeLikeNetworkProvider(config, "synthetic-chip")
    provider.verify_voice_capability(time.time() + 5)
    observed_epoch = provider.voice_handshake["audio_epoch"]
    assert type(observed_epoch) is int and observed_epoch >= 0
    if os.environ.get("IMPO_TEST_CONTRACT_EXPECT_COLD_IDLE") == "1":
        assert observed_epoch == 0
    if observed_epoch == 0:
        assert provider.voice_handshake["audio_epoch_semantics"] == AUDIO_EPOCH_SEMANTICS
        assert provider.voice_handshake["cold_idle_supported"] is True
    invoke, params = "python-voice-contract", {"text": "连接成功"}
    status, evidence = provider.execute("speaker.say", params, request_id=invoke, deadline=time.time() + 15)
    assert status in {"submitted", "started", "completed"}, status
    action = evidence["gateway_action_id"]
    until = time.time() + 10
    while status != "completed" and time.time() < until:
        time.sleep(.02)
        status, evidence = provider.query_operation(invoke, time.time() + 2)
    assert status == "completed", (status, evidence.get("reason"))
    assert evidence["execution_completed"] is True
    assert evidence["device_completed"] is True
    assert evidence["completion_scope"] == "device_playback_completed"
    assert evidence["audible_effect"] == "not_observed"
    assert type(evidence["audio_epoch"]) is int and evidence["audio_epoch"] == observed_epoch
    assert evidence["text_sha256"] == hashlib.sha256(params["text"].encode()).hexdigest()
    assert params["text"] not in json.dumps(evidence, ensure_ascii=False)
    status, repeated = provider.execute("speaker.say", params, request_id=invoke, deadline=time.time() + 2)
    assert status == "completed" and repeated["gateway_action_id"] == action
    try:
        provider.execute("speaker.say", {"text": "另一个句子"}, request_id=invoke, deadline=time.time() + 2)
    except DeviceError as error:
        assert error.code == "request_conflict", error.code
    else:
        raise AssertionError("changed literal reused an invocation")
    with sqlite3.connect(path) as db:
        db.row_factory = sqlite3.Row
        rows = db.execute("SELECT * FROM network_operations").fetchall()
    assert len(rows) == 1
    saved, body, receipt = validate_saved_row(dict(rows[0]))
    assert saved == params and body["action_id"] == action and receipt["status"] == "completed"
    assert type(body["audio_epoch"]) is int and body["audio_epoch"] == observed_epoch
    assert type(receipt["audio_epoch"]) is int and receipt["audio_epoch"] == observed_epoch
    assert type(receipt["speech"]["audio_epoch"]) is int and receipt["speech"]["audio_epoch"] == observed_epoch
    envelope = json.loads(rows[0]["parameters_json"])
    assert envelope["version"] == (2 if observed_epoch == 0 else 1)
    if observed_epoch == 0:
        assert envelope["context_proof"] == {
            "audio_epoch_semantics": AUDIO_EPOCH_SEMANTICS, "cold_idle_supported": True,
            "audio_epoch": 0, "voice_context_version": body["voice_context_version"]}
    disabled = LifeLikeNetworkProvider({**config, "voice_enabled": False}, "synthetic-chip")
    assert "speaker.say" not in disabled.commands
    assert disabled.query_operation(invoke, time.time() + 2)[0] == "completed"
    print("PASS simulated Python/Go voice HTTP contract: one durable operation, exact receipt, no replay; audio_epoch=" + str(observed_epoch))


if __name__ == "__main__":
    main()
