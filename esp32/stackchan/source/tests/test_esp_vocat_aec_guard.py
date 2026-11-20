#!/usr/bin/env python3
import re
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


def read(path):
    return (ROOT / path).read_text(encoding="utf-8")


def test_esp_vocat_enables_device_aec():
    config = read("main/boards/esp-vocat/config.json")
    assert '"CONFIG_USE_DEVICE_AEC=y"' in config


def test_echoear_2st_release_config_uses_standard_runtime_wake_word():
    config = read("main/boards/echoear-2st/config.json")
    assert '"CONFIG_USE_DEVICE_AEC=y"' in config
    assert '"CONFIG_FLASH_EXPRESSION_ASSETS=y"' in config
    assert '"CONFIG_USE_CUSTOM_WAKE_WORD=y"' in config
    assert '"CONFIG_CUSTOM_WAKE_WORD=\\"xiao tu dou\\""' in config
    assert '"CONFIG_CUSTOM_WAKE_WORD_DISPLAY=\\"小土豆\\""' in config
    assert '"CONFIG_SR_MN_CN_MULTINET7_QUANT=y"' in config


def test_echoear_2st_board_type_is_registered():
    kconfig = read("main/Kconfig.projbuild")
    cmake = read("main/CMakeLists.txt")
    assert "config BOARD_TYPE_ECHOEAR_2ST" in kconfig
    assert 'set(BOARD_TYPE "echoear-2st")' in cmake
    assert "BOARD_TYPE_ECHOEAR_2ST" in re.search(
        r"config USE_DEVICE_AEC(?P<body>.*?)config USE_SERVER_AEC",
        kconfig,
        flags=re.S,
    ).group("body")


def test_speaking_wake_word_allows_custom_engine_without_device_aec():
    source = read("main/audio/audio_service.cc")
    match = re.search(
        r"bool AudioService::SupportsWakeWordDuringSpeaking\(\) \{(?P<body>.*?)\n\}",
        source,
        flags=re.S,
    )
    assert match, "SupportsWakeWordDuringSpeaking not found"
    body = match.group("body")
    assert "IsAfeWakeWord()" in body
    assert "CustomWakeWord" in body


def test_custom_wake_word_only_needs_voice_processing_when_device_aec_is_enabled():
    source = read("main/audio/audio_service.cc")
    match = re.search(
        r"bool AudioService::NeedsVoiceProcessingForWakeWordDuringSpeaking\(\) \{(?P<body>.*?)\n\}",
        source,
        flags=re.S,
    )
    assert match, "NeedsVoiceProcessingForWakeWordDuringSpeaking not found"
    body = match.group("body")
    assert "CONFIG_USE_DEVICE_AEC" in body
    assert "CustomWakeWord" in body


def test_processed_audio_is_used_for_custom_wake_word_when_aec_is_active():
    source = read("main/audio/audio_service.cc")
    match = re.search(
        r"audio_processor_->OnOutput\(\[this\]\(std::vector<int16_t>&& data\) \{(?P<body>.*?)\n\s*\}\);",
        source,
        flags=re.S,
    )
    assert match, "audio processor output callback not found"
    body = match.group("body")
    feed_index = body.find("FeedProcessedWakeWordInput(data)")
    send_index = body.find("PushTaskToEncodeQueue(kAudioTaskTypeEncodeToSendQueue, std::move(data))")
    assert "ShouldUseProcessedWakeWordInput()" in body
    assert feed_index != -1, "processed AEC output must feed custom wake word detector"
    assert send_index != -1, "processed audio must still be sent to phone/cloud bridge"
    assert feed_index < send_index, "wake word must inspect processed audio before data is moved"


def test_processed_custom_wake_word_input_is_treated_as_mono():
    header = read("main/audio/wake_words/custom_wake_word.h")
    source = read("main/audio/audio_service.cc")
    assert "void FeedMono(const std::vector<int16_t>& data)" in header
    assert "FeedMono(data)" in source


def test_raw_input_does_not_feed_wake_word_when_processed_route_is_active():
    source = read("main/audio/audio_service.cc")
    match = re.search(
        r"/\* Feed the wake word and/or audio processor \*/(?P<body>.*?)\n\s*// Read timeout/error",
        source,
        flags=re.S,
    )
    assert match, "audio input feed block not found"
    body = match.group("body")
    assert "ShouldUseProcessedWakeWordInput()" in body
    assert "&& !use_processed_wake_word_input" in body


def test_entering_listening_always_notifies_phone_bridge():
    source = read("main/application.cc")
    function_start = source.index("void Application::HandleStateChangedEvent()")
    match = re.search(
        r"case kDeviceStateListening:(?P<body>.*?)\n\s*break;",
        source[function_start:],
        flags=re.S,
    )
    assert match, "listening state handler not found"
    body = match.group("body")
    send_index = body.find("SessionProtocol::BuildStartListening(protocol_->session_id(), listening_mode_)")
    conditional_index = body.find("if (play_popup_on_listening_ || !audio_service_.IsAudioProcessorRunning())")
    assert send_index != -1, "listening state must notify the phone bridge"
    assert conditional_index != -1, "audio processor guard not found"
    assert send_index < conditional_index, "listen start must be sent even when realtime AEC keeps the processor running"


def test_speaking_state_enables_wake_word_even_in_realtime_mode():
    source = read("main/application.cc")
    function_start = source.index("void Application::HandleStateChangedEvent()")
    match = re.search(
        r"case kDeviceStateSpeaking:(?P<body>.*?)\n\s*break;",
        source[function_start:],
        flags=re.S,
    )
    assert match, "speaking state handler not found"
    body = match.group("body")
    support_index = body.find("bool supports_barge_in = audio_service_.SupportsWakeWordDuringSpeaking();")
    wake_index = body.find("audio_service_.EnableWakeWordDetection(supports_barge_in);")
    realtime_guard_index = body.find("listening_mode_ != kListeningModeRealtime")
    assert support_index != -1, "speaking state must compute wake word support"
    assert wake_index != -1, "speaking state must enable wake word detection from support flag"
    assert realtime_guard_index != -1, "speaking state must keep the realtime guard for non-barge-in paths"
    assert wake_index > support_index, "wake word detection must be outside the realtime guard"


def test_speaking_state_only_keeps_processor_running_when_required_for_barge_in():
    source = read("main/application.cc")
    function_start = source.index("void Application::HandleStateChangedEvent()")
    match = re.search(
        r"case kDeviceStateSpeaking:(?P<body>.*?)\n\s*break;",
        source[function_start:],
        flags=re.S,
    )
    assert match, "speaking state handler not found"
    body = match.group("body")

    support_check = body.find("bool supports_barge_in = audio_service_.SupportsWakeWordDuringSpeaking();")
    needs_processor = body.find("audio_service_.NeedsVoiceProcessingForWakeWordDuringSpeaking()", support_check)
    enable_processor = body.find("audio_service_.EnableVoiceProcessing(true);", needs_processor)
    disable_processor = body.find("audio_service_.EnableVoiceProcessing(false);", support_check)
    enable_wake_word = body.find("audio_service_.EnableWakeWordDetection(supports_barge_in);", support_check)

    assert support_check != -1, "speaking state must capture barge-in support"
    assert needs_processor != -1, "speaking state must check whether barge-in needs voice processing"
    assert enable_processor != -1, "speaking state must keep processor alive when processed barge-in needs it"
    assert enable_wake_word != -1, "speaking state must enable wake word from the same support flag"
    assert enable_processor < enable_wake_word, "AEC processor must be running before wake word detection"
    assert disable_processor == -1 or enable_processor < disable_processor, (
        "speaking state must not disable voice processing before enabling local barge-in"
    )


def test_speaking_wake_word_interrupt_clears_decoder_before_listening():
    source = read("main/application.cc")
    start = source.index("} else if (state == kDeviceStateSpeaking || state == kDeviceStateListening) {")
    end = source.index("} else if (state == kDeviceStateActivating)", start)
    body = source[start:end]

    queue_clear = body.find("while (audio_service_.PopPacketFromSendQueue());")
    reset_decoder = body.find("audio_service_.ResetDecoder();", queue_clear)
    listening_branch = body.find("if (state == kDeviceStateListening)", queue_clear)

    assert queue_clear != -1, "speaking wake-word interrupt must clear pending uplink audio"
    assert reset_decoder != -1, "speaking wake-word interrupt must clear decoder/playback queues"
    assert listening_branch != -1, "listening/speaking split not found"
    assert reset_decoder < listening_branch, (
        "decoder/playback queues must be cleared before splitting speaking vs listening state"
    )


def test_ble_wake_intent_returns_to_idle_for_phone_start_listening():
    source = read("main/application.cc")
    function_start = source.index("void Application::ContinueWakeWordInvoke")
    start = source.index("#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY", function_start)
    end = source.index("#endif", start)
    body = source[start:end]

    detect_index = body.find("SessionProtocol::BuildWakeWordDetected")
    idle_index = body.find("SetDeviceState(kDeviceStateIdle)")
    return_index = body.find("return;")

    assert detect_index != -1, "BLE gateway wake branch must send listen detect"
    assert idle_index != -1, "BLE gateway wake branch must return to idle"
    assert return_index != -1, "BLE gateway wake branch must wait for phone start_listening"
    assert detect_index < idle_index < return_index, (
        "device must be idle before returning so Android start_listening is accepted"
    )


def test_mobile_bridge_discovery_url_is_cached_for_fallback():
    source = read("main/protocols/websocket_protocol.cc")
    start = source.index("bool WebsocketProtocol::OpenAudioChannelInternal")
    end = source.index("if (token.empty())", start)
    body = source[start:end]

    assert 'Settings settings("esp_bridge", true);' in body
    assert 'Settings settings("esp_mobile_bridge"' not in body
    assert "std::string discovered_url;" in body
    assert "discovered_url = DiscoverMobileBridgeUrl();" in body
    assert "settings.SetString(\"url\", discovered_url);" in body
    assert "add_candidate_url(saved_url);" in body


def test_settings_write_methods_ignore_invalid_handles():
    source = read("main/settings.cc")
    set_string_start = source.index("void Settings::SetString")
    set_int_start = source.index("void Settings::SetInt", set_string_start)
    set_string_body = source[set_string_start:set_int_start]

    assert "nvs_handle_ == 0" in set_string_body
    assert "Namespace %s is not open for writing" in set_string_body


if __name__ == "__main__":
    tests = [
        test_esp_vocat_enables_device_aec,
        test_echoear_2st_release_config_uses_standard_runtime_wake_word,
        test_echoear_2st_board_type_is_registered,
        test_speaking_wake_word_allows_custom_engine_without_device_aec,
        test_custom_wake_word_only_needs_voice_processing_when_device_aec_is_enabled,
        test_processed_audio_is_used_for_custom_wake_word_when_aec_is_active,
        test_processed_custom_wake_word_input_is_treated_as_mono,
        test_raw_input_does_not_feed_wake_word_when_processed_route_is_active,
        test_entering_listening_always_notifies_phone_bridge,
        test_speaking_state_enables_wake_word_even_in_realtime_mode,
        test_speaking_state_only_keeps_processor_running_when_required_for_barge_in,
        test_speaking_wake_word_interrupt_clears_decoder_before_listening,
        test_ble_wake_intent_returns_to_idle_for_phone_start_listening,
        test_mobile_bridge_discovery_url_is_cached_for_fallback,
        test_settings_write_methods_ignore_invalid_handles,
    ]
    for test in tests:
        test()
    print(f"{len(tests)} tests passed")
