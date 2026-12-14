import json

from impo_devices.authorize import save_private
from impo_devices.xiaoxin_modes import mode_command


def test_native_selection_preserves_active_session_and_original_config(tmp_path):
    save_private(tmp_path / "mode.json", {"mode": "impo"})
    save_private(tmp_path / "last-bootstrap.json", {"mode": "impo"})
    save_private(tmp_path / "bootstrap.json", {"private_config": "unchanged"})
    response = mode_command(tmp_path, "device.mode.set", {"mode": "native"})
    assert response["ok"]
    assert response["payload"]["restart_required"]
    assert not response["payload"]["device_restarted"]
    assert json.loads((tmp_path / "last-bootstrap.json").read_text())["mode"] == "impo"
    assert json.loads((tmp_path / "bootstrap.json").read_text()) == {"private_config": "unchanged"}
    assert mode_command(tmp_path, "device.mode.get", {})["payload"]["configured_mode"] == "native"


def test_rejected_selection_does_not_change_mode(tmp_path):
    save_private(tmp_path / "mode.json", {"mode": "impo"})
    for params in ({}, {"mode": "other"}, {"mode": "native", "restart": True}):
        assert not mode_command(tmp_path, "device.mode.set", params)["ok"]
    assert json.loads((tmp_path / "mode.json").read_text()) == {"mode": "impo"}


def test_can_select_impo_while_hardware_last_booted_native(tmp_path):
    save_private(tmp_path / "mode.json", {"mode": "native"})
    save_private(tmp_path / "last-bootstrap.json", {"mode": "native"})
    response = mode_command(tmp_path, "device.mode.set", {"mode": "impo"})
    assert response["payload"]["restart_required"]
    assert response["payload"]["last_bootstrap_mode"] == "native"
    assert not response["payload"]["mac_bridge_required"]


def test_automatic_routing_does_not_offer_reboot_mode_switching(tmp_path):
    save_private(tmp_path / "mode.json", {"mode": "impo"})
    response = mode_command(tmp_path, "device.mode.get", {}, automatic=True)
    assert response["payload"]["configured_mode"] == "automatic"
    assert not response["payload"]["restart_required"]
    response = mode_command(tmp_path, "device.mode.set", {"mode": "native"}, automatic=True)
    assert not response["ok"]
    assert json.loads((tmp_path / "mode.json").read_text()) == {"mode": "impo"}
