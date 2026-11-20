#include "session_protocol.h"

#include <cJSON.h>

namespace {

std::string PrintAndDelete(cJSON* root) {
    auto json_str = cJSON_PrintUnformatted(root);
    std::string message = json_str != nullptr ? json_str : "{}";
    if (json_str != nullptr) {
        cJSON_free(json_str);
    }
    cJSON_Delete(root);
    return message;
}

cJSON* CreateBaseMessage(const std::string& session_id, const char* type) {
    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "session_id", session_id.c_str());
    cJSON_AddStringToObject(root, "type", type);
    return root;
}

const char* ListeningModeToString(ListeningMode mode) {
    switch (mode) {
        case kListeningModeRealtime:
            return "realtime";
        case kListeningModeAutoStop:
            return "auto";
        case kListeningModeManualStop:
        default:
            return "manual";
    }
}

const char* AbortReasonToString(AbortReason reason) {
    switch (reason) {
        case kAbortReasonWakeWordDetected:
            return "wake_word_detected";
        case kAbortReasonBargeInStop:
            return "barge_in_stop";
        case kAbortReasonNone:
        default:
            return nullptr;
    }
}

}  // namespace

namespace SessionProtocol {

std::string BuildAbortSpeaking(const std::string& session_id, AbortReason reason) {
    cJSON* root = CreateBaseMessage(session_id, "abort");
    if (const char* reason_text = AbortReasonToString(reason)) {
        cJSON_AddStringToObject(root, "reason", reason_text);
    }
    return PrintAndDelete(root);
}

std::string BuildWakeWordDetected(const std::string& session_id, const std::string& wake_word) {
    cJSON* root = CreateBaseMessage(session_id, "listen");
    cJSON_AddStringToObject(root, "state", "detect");
    cJSON_AddStringToObject(root, "text", wake_word.c_str());
    return PrintAndDelete(root);
}

std::string BuildStartListening(const std::string& session_id, ListeningMode mode) {
    cJSON* root = CreateBaseMessage(session_id, "listen");
    cJSON_AddStringToObject(root, "state", "start");
    cJSON_AddStringToObject(root, "mode", ListeningModeToString(mode));
    return PrintAndDelete(root);
}

std::string BuildStopListening(const std::string& session_id) {
    cJSON* root = CreateBaseMessage(session_id, "listen");
    cJSON_AddStringToObject(root, "state", "stop");
    return PrintAndDelete(root);
}

std::string BuildMcpMessage(const std::string& session_id, const std::string& payload) {
    cJSON* root = CreateBaseMessage(session_id, "mcp");
    cJSON* payload_json = cJSON_Parse(payload.c_str());
    if (payload_json != nullptr) {
        cJSON_AddItemToObject(root, "payload", payload_json);
        return PrintAndDelete(root);
    }

    auto message = PrintAndDelete(root);
    if (!message.empty() && message.back() == '}') {
        message.pop_back();
        message += ",\"payload\":" + payload + "}";
    }
    return message;
}

}  // namespace SessionProtocol
