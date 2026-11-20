#ifndef SESSION_PROTOCOL_H
#define SESSION_PROTOCOL_H

#include "protocol.h"

#include <string>

namespace SessionProtocol {

std::string BuildAbortSpeaking(const std::string& session_id, AbortReason reason);
std::string BuildWakeWordDetected(const std::string& session_id, const std::string& wake_word);
std::string BuildStartListening(const std::string& session_id, ListeningMode mode);
std::string BuildStopListening(const std::string& session_id);
std::string BuildMcpMessage(const std::string& session_id, const std::string& payload);

}  // namespace SessionProtocol

#endif  // SESSION_PROTOCOL_H
