from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


def read(path: str) -> str:
    return (ROOT / path).read_text()


def test_esp_hello_includes_stable_device_identity():
    source = read("main/protocols/websocket_protocol.cc")

    assert 'cJSON_AddStringToObject(root, "device_id", SystemInfo::GetMacAddress().c_str())' in source
    assert 'cJSON_AddStringToObject(root, "client_id", Board::GetInstance().GetUuid().c_str())' in source
    assert 'cJSON_AddStringToObject(root, "pairing_code", GetPairingCode().c_str())' in source
    assert 'socket->SetHeader("Pairing-Code", GetPairingCode().c_str())' in source


def test_esp_discovery_request_includes_identity_pairing_code_and_bound_server():
    source = read("main/protocols/websocket_protocol.cc")

    assert "BuildMobileBridgeDiscoveryRequest" in source
    assert '"openclaw_esp_bridge_discover"' in source
    assert '"device_id"' in source
    assert '"client_id"' in source
    assert '"pairing_code"' in source
    assert '"bound_server_id"' in source
    assert "GetPairingCode" in source


def test_esp_discovery_ignores_unbound_phoneclaw_offers():
    source = read("main/protocols/websocket_protocol.cc")

    assert 'settings.GetString("server_id")' in source
    assert "offer_server_id" in source
    assert "Bridge discovery offer server_id mismatch" in source
    assert "accepting rebind candidate" not in source
    assert "PAIR_TRACE discovery_decision allowed=false reason=server_id_mismatch" in source
    assert "while (true)" in source


def test_esp_saves_phoneclaw_server_id_after_hello():
    source = read("main/protocols/websocket_protocol.cc")

    assert 'cJSON_GetObjectItem(root, "server_id")' in source
    assert 'settings.SetString("server_id", server_id->valuestring)' in source


def test_esp_shows_pairing_code_and_accepts_unbind_command():
    source = read("main/application.cc")

    assert '"配对码：" + websocket_protocol->GetPairingCode()' in source
    assert "GetPairingCode()" in source
    assert "display->SetStatus(message.c_str())" in source
    assert '"esp_bridge_binding"' in source
    assert '"unbind"' in source
    assert 'bridge_settings.EraseKey("server_id")' in source


def test_unbound_bridge_keeps_pairing_code_after_control_channel_opens():
    source = read("main/application.cc")

    assert "bool should_show_pairing_code = bound_server_id.empty();" in source
    assert "should_show_pairing_code = bound_server_id.empty();" in source
    assert 'if (!bridge_settings.GetString("server_id").empty())' in source
    assert "ClearChatMessages();" in source


if __name__ == "__main__":
    tests = [
        test_esp_hello_includes_stable_device_identity,
        test_esp_discovery_request_includes_identity_pairing_code_and_bound_server,
        test_esp_discovery_ignores_unbound_phoneclaw_offers,
        test_esp_saves_phoneclaw_server_id_after_hello,
        test_esp_shows_pairing_code_and_accepts_unbind_command,
        test_unbound_bridge_keeps_pairing_code_after_control_channel_opens,
    ]
    for test in tests:
        test()
    print(f"{len(tests)} tests passed")
