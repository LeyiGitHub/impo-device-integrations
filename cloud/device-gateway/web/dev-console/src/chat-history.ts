export type ChatHistoryRole = "user" | "assistant" | "system" | "intercepted";

const legacyEmptyTranscriptPlaceholder = "未识别到有效语音文本";

export interface ChatHistorySession {
  session_id: string;
  revision: number;
  message_count: number;
  started_at?: string;
  last_message_at?: string;
  current: boolean;
}

export interface ChatHistoryMessage {
  message_id: string;
  role: string;
  message_type: string;
  text: string;
  created_at?: string;
  run_id?: string;
  turn_id?: string;
  client_turn_id?: string;
  output_id?: string;
  source_message_id?: string;
  channel?: string;
  partial?: boolean;
  attributes?: Record<string, string>;
  audio_sample_id?: string;
  audio_url?: string;
  audio_duration_ms?: number;
  audio_content_type?: string;
}

export interface ChatHistoryResponse {
  device_id: string;
  current_session_id?: string;
  sessions: ChatHistorySession[];
  messages: ChatHistoryMessage[];
  next_page_token?: string;
  has_more: boolean;
  source: string;
}

export interface ChatHistoryDisplayMessage {
  id: string;
  role: ChatHistoryRole;
  text: string;
  at: number;
  messageType: string;
  intercepted: boolean;
}

/**
 * Makes the durable Agent message stream suitable for the companion UI.
 * Partial delivery fragments are deliberately omitted: the stored final
 * revision is the only version users should see in their conversation log.
 */
export function projectChatHistory(
  messages: readonly ChatHistoryMessage[],
  limit = Number.MAX_SAFE_INTEGER
): ChatHistoryDisplayMessage[] {
  const seen = new Set<string>();
  const result: ChatHistoryDisplayMessage[] = [];
  for (const message of messages) {
    const id = message.message_id?.trim();
    const text = message.text?.trim();
    if (
      !id ||
      !text ||
      message.partial ||
      seen.has(id) ||
      isLegacyEmptyTranscriptDiagnostic(message, text) ||
      isHiddenRejectedVoiceDiagnostic(message) ||
      isGroupModeHistoryMessage(message)
    ) continue;
    const intercepted = isInterceptedParticipantMessage(message);
    const role = intercepted ? "intercepted" : normalizeRole(message.role);
    if (!role) continue;
    seen.add(id);
    result.push({
      id,
      role,
      text,
      at: parseTimestamp(message.created_at),
      messageType: message.message_type?.trim().toLowerCase() || "text",
      intercepted
    });
  }
  result.sort((left, right) => left.at - right.at || left.id.localeCompare(right.id));
  return result.slice(Math.max(0, result.length - Math.max(0, limit)));
}

function isLegacyEmptyTranscriptDiagnostic(message: ChatHistoryMessage, text: string): boolean {
  const attributes = message.attributes || {};
  return text === legacyEmptyTranscriptPlaceholder &&
    attributes.diagnostic_kind === "voiceprint_admission" &&
    attributes.voice_admission_status === "rejected";
}

// Ordinary rejected ASR fragments (for example "I" or a one-character
// fragment) are diagnostics, not conversation messages. Keep the explicit
// non-owner path visible as an intercepted message, but hide all other
// rejected diagnostics from the companion's history.
function isHiddenRejectedVoiceDiagnostic(message: ChatHistoryMessage): boolean {
  const attributes = message.attributes || {};
  return attributes.history_visibility?.trim().toLowerCase() === "diagnostic" &&
    attributes.voice_admission_status?.trim().toLowerCase() === "rejected" &&
    !isInterceptedParticipantMessage(message);
}

// Only explicit group-only observations belong to the companion's temporary
// listening context. PRE_OPEN/OPEN describes the admission environment, not
// the visibility of a completed owner Run; hiding by phase loses legitimate
// one-to-one turns that were created while automatic companion mode watched.
// Gateway filters known group-only turns at the session boundary too; this
// keeps the H5 defensive when a compatible Gateway returns such a record.
function isGroupModeHistoryMessage(message: ChatHistoryMessage): boolean {
  const attributes = message.attributes || {};
  const visibility = attributes.history_visibility?.trim().toLowerCase();
  return visibility === "group";
}

function isInterceptedParticipantMessage(message: ChatHistoryMessage): boolean {
  if (message.role.trim().toLowerCase() !== "user") return false;
  const attributes = message.attributes || {};
  if (attributes.voice_admission_status !== "rejected") return false;
  const identity = attributes.voice_identity?.trim().toUpperCase() || "";
  const reason = attributes.voice_decision_reason?.trim().toLowerCase() || "";
  return identity === "PARTICIPANT" ||
    identity === "PARTICIPANT_CONFIRMED" ||
    reason === "sentence_score_below_owner_threshold" ||
    reason === "participant_not_allowed";
}

function normalizeRole(value: string): ChatHistoryRole | null {
  switch (value.trim().toLowerCase()) {
    case "user":
      return "user";
    case "assistant":
    case "agent":
      return "assistant";
    case "system":
    case "event":
      return "system";
    default:
      return null;
  }
}

function parseTimestamp(value: string | undefined): number {
  if (!value) return 0;
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : 0;
}
