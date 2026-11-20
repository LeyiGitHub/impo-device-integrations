<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { Message } from "@arco-design/web-vue";
import zhCN from "@arco-design/web-vue/es/locale/lang/zh-cn";
import {
  IconCode,
  IconCommon,
  IconDelete,
  IconLoading,
  IconPoweroff,
  IconRefresh,
  IconSettings,
  IconSound,
  IconStop,
  IconVoice
} from "@arco-design/web-vue/es/icon";

import {
  type BootstrapConfig,
  type CapturePhase,
  type DeviceState,
  type DuplexMode,
  type ProtocolEvent,
  type RuntimeStatus,
  type VoiceprintCapturePhase,
  type VoiceprintMode,
  VirtualDeviceRuntime
} from "./gateway";
import {
	applyDeviceIDQueryParam,
  devConsoleIdentityFieldLabel,
  invalidDevConsoleIdentityField,
  loadDevConsoleIdentity,
  normalizeDevConsoleIdentity,
  saveDevConsoleIdentity,
  type DevConsoleIdentity,
  type IdentityStorage
} from "./identity";
import {
  publishedCharacterFromHandoff,
  type PublishedCharacter
} from "./published-character";
import {
  projectActiveAcceptedTurn,
  projectCurrentTurn,
  projectLatestAcceptedTurn,
  projectLatestInputTurn,
  visibleCurrentTurnEvents
} from "./current-turn";
import {
  projectChatHistory,
  type ChatHistoryDisplayMessage,
  type ChatHistoryMessage,
  type ChatHistoryResponse,
  type ChatHistorySession
} from "./chat-history";
import DeviceTwinStage from "./DeviceTwinStage.vue";
import {
  createInitialTwinPresentation,
  reduceTwinPresentation,
  type TwinLifecyclePatch,
  type TwinPresentationInput,
  type TwinPresentationState
} from "./presentation";

type ConnectionState = "offline" | "connecting" | "online" | "error";
type TurnPhase = "idle" | "listening" | "thinking" | "speaking" | "interrupted";
type StageState = "waiting" | "active" | "ready" | "disabled" | "error";
type IdentityPresentationTone = "owner" | "participant" | "bypass" | "pending" | "unknown";

interface IdentityPresentation {
  label: string;
  score: string;
  detail: string;
  tone: IdentityPresentationTone;
}

interface VoiceProfile {
  device_id: string;
  owner_label: string;
  threshold: number;
  version?: number;
  registered: boolean;
  updated_at?: string;
  source: string;
}

interface VoiceEnrollment {
  session_id: string;
  device_id: string;
  status: "pending" | "recording" | "registering" | "succeeded" | "failed";
  message?: string;
  voice_profile?: VoiceProfile;
  created_at: string;
  updated_at: string;
  expires_at: string;
}

interface TTSVoice {
  id: string;
  name: string;
  language: string;
  gender: string;
  description: string;
  available: boolean;
  unavailable_reason: string;
}

interface TTSVoiceCatalog {
  voices: TTSVoice[];
  provider: string;
  source: string;
  total: number;
  available_total: number;
  language_scope: string;
  warning: string;
  default_voice_id: string;
  selected_voice_id: string;
  selected_voice_available: boolean;
  selection_mode: "device_config" | "session_override";
}

interface TTSVoiceUpdateResponse {
  voice_id: string;
  selection_mode: "device_config" | "session_override";
  effective_scope: string;
  message: string;
}

const config = ref<BootstrapConfig | null>(null);
const status = ref<RuntimeStatus | null>(null);
const connection = ref<ConnectionState>("offline");
const identityDraft = ref<DevConsoleIdentity>({ device_id: "", product_id: "", agent_id: "" });
const activeIdentity = ref<DevConsoleIdentity | null>(null);
const voiceprintMode = ref<VoiceprintMode>("voiceprint");
const activeVoiceprintMode = ref<VoiceprintMode | null>(null);
const duplexMode = ref<DuplexMode>("full_duplex");
const consoleSessionID = ref("");
const gatewaySessionID = ref("");
const listening = ref(false);
const capturePhase = ref<CapturePhase>("idle");
const captureMutedByPlayback = ref(false);
const turnPhase = ref<TurnPhase>("idle");
const actionBusy = ref(false);
const soundReady = ref(false);
const diagnosticsOpen = ref(false);
const diagnosticsTab = ref("events");
const events = ref<ProtocolEvent[]>([]);
const deviceState = ref<DeviceState>({ volume: 64, expression: "calm", playback: "idle" });
const twinPresentation = ref<TwinPresentationState>(createInitialTwinPresentation());
const expressionOptions = [
  { key: "calm", face: "•ᴗ•", label: "平静" },
  { key: "happy", face: "⌒‿⌒", label: "开心" },
  { key: "surprised", face: "●ᴗ●", label: "惊讶" },
  { key: "sleepy", face: "—ᴗ—", label: "困倦" }
] as const;
const lastTTSURL = ref("");
const voiceProfile = ref<VoiceProfile | null>(null);
const voiceProfileLoading = ref(false);
const voiceOwnerLabel = ref("主人");
const voiceThreshold = ref(0.37);
const voiceEnrollment = ref<VoiceEnrollment | null>(null);
const voiceEnrollmentBusy = ref(false);
const voiceprintCapturePhase = ref<VoiceprintCapturePhase>("idle");
const ttsVoiceCatalog = ref<TTSVoiceCatalog | null>(null);
const selectedTTSVoiceID = ref("");
const ttsVoiceLoading = ref(false);
const ttsVoiceSaving = ref(false);
const publishedCharacterHandoff = publishedCharacterFromHandoff(window.location.search);
const publishedCharacter = ref<PublishedCharacter | null>(publishedCharacterHandoff);
const publishedCharacterLoading = ref(false);
const chatHistoryRawMessages = ref<ChatHistoryMessage[]>([]);
const chatHistoryMessages = ref<ChatHistoryDisplayMessage[]>([]);
const chatHistorySessions = ref<ChatHistorySession[]>([]);
const chatHistoryCurrentSessionID = ref("");
const chatHistoryActiveSessionID = ref("");
const chatHistoryLoadedSessionIDs = ref<string[]>([]);
const chatHistoryScroller = ref<HTMLElement | null>(null);
const chatHistoryLoading = ref(false);
const chatHistoryLoadingMore = ref(false);
const chatHistoryNextPageToken = ref("");
const chatHistoryHasMore = ref(false);
const chatHistoryError = ref("");
const chatHistoryExpanded = ref(false);
let statusTimer = 0;
let groupRequestTimer = 0;
let chatHistoryRefreshTimer = 0;
let chatHistoryRequestGeneration = 0;
let ttsVoiceRequestGeneration = 0;
let ttsVoiceAutoLoadAttempts = 0;
let ttsVoiceAgentWasReady = false;
let twinDeviceKey = "";
let twinBaselineReady = false;
let twinReportedStatusVersion = -1;
let twinReportedStatusFingerprint = "";
const seenTwinEvents = new Map<string, true>();
// A final rejected fragment can arrive after the browser has closed its
// microphone graph. It remains available in diagnostics, but must not replace
// the completed/cancelled turn that the operator just closed.
const currentTurnIgnoredEventIDs = ref(new Set<string>());
const currentTurnWindowStartedAt = ref(0);
const currentTurnWindowOpen = ref(false);
const delayedCaptureEventTypes = new Set([
  "audio_start",
  "continuous_ready",
  "started",
  "vad",
  "asr_final",
  "voice_rejected"
]);
const displayIdentity = computed(() => activeIdentity.value || identityDraft.value);
const identityLocked = computed(() => connection.value === "connecting" || connection.value === "online");
const sessionVoiceprintMode = computed<VoiceprintMode>(() => activeVoiceprintMode.value || voiceprintMode.value);
const sessionUsesASROnly = computed(() => sessionVoiceprintMode.value === "asr_only");
const duplexHint = computed(() => {
  if (duplexMode.value === "full_duplex") return "播报中继续收音，可直接打断回复";
  return "本轮语音提交后暂停收音，模型处理与播报结束后恢复。";
});
const duplexProtocolDetail = computed(() => duplexMode.value === "full_duplex"
  ? "16 kHz · mono · 双工 · 自动切轮"
  : "16 kHz · mono · 单工 · 当前轮结束后自动恢复收音");

watch(identityDraft, (identity) => {
  if (!identityLocked.value && !invalidDevConsoleIdentityField(identity)) {
    saveDevConsoleIdentity(browserIdentityStorage(), identity);
  }
}, { deep: true });

const runtime = new VirtualDeviceRuntime({
  onConnection: (value) => {
    connection.value = value;
    if (["connecting", "offline", "error"].includes(value)) {
      ttsVoiceRequestGeneration += 1;
      ttsVoiceAutoLoadAttempts = 0;
      ttsVoiceAgentWasReady = false;
      ttsVoiceCatalog.value = null;
      selectedTTSVoiceID.value = "";
      consoleSessionID.value = "";
      ttsVoiceLoading.value = false;
      ttsVoiceSaving.value = false;
    }
    if (value === "offline" || value === "error") {
      activeIdentity.value = null;
      activeVoiceprintMode.value = null;
    }
    if (value === "online" && !activeIdentity.value) {
      activeIdentity.value = normalizeDevConsoleIdentity(identityDraft.value);
      activeVoiceprintMode.value = voiceprintMode.value;
    }
    if (value === "online" && chatHistoryExpanded.value) scheduleChatHistoryRefresh(120);
    applyTwinLifecycle({
      connection: value,
      source: "Gateway Session",
      confirmed: value === "online",
      at: Date.now(),
      detail: value === "online" ? "设备会话已建立" : value === "connecting" ? "正在建立设备会话" : value === "error" ? "设备会话异常" : "设备会话已离线"
    });
  },
  onSession: (value) => { gatewaySessionID.value = value; },
  onConsoleSession: (value) => { consoleSessionID.value = value; },
  onListening: (value) => {
    listening.value = value;
    // `starting` also reports `false`, so only an actual idle transition closes
    // the presentation window. This covers manual stop and runtime failures.
    if (!value && capturePhase.value === "idle") currentTurnWindowOpen.value = false;
  },
  onCapturePhase: (value) => {
    capturePhase.value = value;
    if (value === "streaming" && turnPhase.value !== "speaking") turnPhase.value = "listening";
    if (value === "idle" && !["thinking", "speaking"].includes(turnPhase.value)) turnPhase.value = "idle";
    applyTwinLifecycle({
      capturePhase: value,
      turnPhase: turnPhase.value,
      listening: value === "streaming",
      source: "Browser Audio Device",
      confirmed: value === "streaming" || value === "idle",
      at: Date.now(),
      detail: value === "streaming" ? "PCM 16 kHz 正在上行" : `capture ${value}`
    });
  },
  onCaptureMuted: (value) => {
    captureMutedByPlayback.value = value;
    applyTwinLifecycle({
      micMuted: value,
      capturePhase: capturePhase.value,
      turnPhase: turnPhase.value,
      playback: deviceState.value.playback,
      listening: listening.value && !value,
      source: "单工收音控制",
      confirmed: true,
      at: Date.now(),
      detail: value ? "单工本轮处理中，浏览器麦克风与 PCM 上行已暂停" : "单工本轮已结束，浏览器麦克风与 PCM 上行已恢复"
    });
  },
  onVoiceprintCapture: (value) => { voiceprintCapturePhase.value = value; },
  onEvent: (event) => {
    events.value.unshift(event);
    if (events.value.length > 120) events.value.length = 120;
    if (event.type === "error" && capturePhase.value !== "idle") {
      turnPhase.value = "idle";
      Message.error(`连续对话已停止：${event.detail || "Gateway 音频会话失败"}`);
    }
    const isDelayedCaptureEvent = capturePhase.value === "idle" && delayedCaptureEventTypes.has(event.type);
    if (isDelayedCaptureEvent && ["asr_final", "voice_rejected"].includes(event.type)) {
      const retainedEventIDs = new Set(events.value.map((item) => item.id));
      const ignored = new Set(currentTurnIgnoredEventIDs.value);
      ignored.add(event.id);
      currentTurnIgnoredEventIDs.value = new Set(
        [...ignored].filter((eventID) => retainedEventIDs.has(eventID))
      );
    }
    if (event.type === "asr_final" && !isDelayedCaptureEvent) turnPhase.value = "thinking";
    if (event.type === "agent_reply" || event.type === "tts") turnPhase.value = "speaking";
    if (event.type === "playback_interrupt") turnPhase.value = "interrupted";
    if (event.type === "turn_terminal" && deviceState.value.playback !== "playing") {
      turnPhase.value = capturePhase.value === "streaming" ? "listening" : "idle";
    }
    if (chatHistoryExpanded.value && ["asr_final", "agent_reply", "turn_terminal"].includes(event.type)) {
      // The message source is durable Agent history rather than this temporary
      // WebSocket event buffer. A small debounce gives the Agent time to
      // commit the final message revision before the companion reads it.
      scheduleChatHistoryRefresh(event.type === "asr_final" ? 900 : 500);
    }
    rememberMirroredTwinEvent(event.raw);
    applyTwinPresentation({ kind: "protocol-event", event });
    if (isDelayedCaptureEvent) {
      // Gateway may finish classifying the final audio fragment after the
      // microphone graph is closed. Keep it in diagnostics, but do not let it
      // revive the visual twin as "listening" after the user ended the turn.
      turnPhase.value = "idle";
      applyTwinLifecycle({
        phase: "idle",
        capturePhase: "idle",
        turnPhase: "idle",
        playback: deviceState.value.playback,
        listening: false,
        action: null,
        source: "Browser Audio Device",
        confirmed: true,
        at: Date.now(),
        detail: "连续对话已结束，已忽略延迟收音事件"
      });
    }
  },
  onDeviceState: (value) => {
    deviceState.value = value;
    applyTwinLifecycle({
      emotion: value.expression,
      playback: value.playback,
      source: "Browser Device State",
      confirmed: true,
      at: Date.now(),
      detail: `expression ${value.expression} · playback ${value.playback}`
    });
  },
  onTTS: (playback, url) => {
    deviceState.value = { ...deviceState.value, playback };
    if (url) lastTTSURL.value = url;
    if (playback === "loading" || playback === "playing") turnPhase.value = "speaking";
    if (["completed", "stopped", "failed"].includes(playback)) {
      turnPhase.value = capturePhase.value === "streaming" ? "listening" : "idle";
    }
    applyTwinLifecycle({
      playback,
      turnPhase: turnPhase.value,
      source: "Browser Speaker",
      confirmed: playback === "playing" || playback === "completed" || playback === "stopped",
      at: Date.now(),
      detail: playback === "playing" ? "设备扬声器正在播放" : `playback ${playback}`
    });
  }
});

const connectionCopy = computed(() => ({
  offline: { label: "等待连接", detail: "连接设备，建立 Gateway Session" },
  connecting: { label: "正在握手", detail: "正在签发凭证并升级 AIUI WebSocket" },
  online: { label: "设备在线", detail: "浏览器已作为设备接入 Device Gateway" },
  error: { label: "连接异常", detail: "请查看诊断事件后重新连接" }
}[connection.value]));

const gatewayStatus = computed(() => status.value?.gateway.status || (config.value ? "ready" : "loading"));
const agentStatus = computed(() => status.value?.agent.status || "loading");
const catalogCount = computed(() => status.value?.capability?.tools?.length || 0);
const voiceRegistered = computed(() => voiceProfile.value?.registered === true);
const defaultTTSVoice = computed(() => ttsVoiceCatalog.value?.voices.find((voice) => voice.id === ttsVoiceCatalog.value?.default_voice_id));
const publishedCharacterVoiceID = computed(() => publishedCharacter.value?.voice.voice_id || "");
const effectiveTTSVoiceID = computed(() => (
  selectedTTSVoiceID.value || publishedCharacterVoiceID.value || ttsVoiceCatalog.value?.default_voice_id || ""
));
const selectedTTSVoice = computed(() => ttsVoiceCatalog.value?.voices.find((voice) => voice.id === effectiveTTSVoiceID.value));
const publishedCharacterVoiceLabel = computed(() => {
  const voice = publishedCharacter.value?.voice;
  return voice?.display_name || voice?.voice_id || "";
});
const publishedCharacterViewerURL = computed(() => {
	if (!config.value?.itoy_viewer_url || !publishedCharacter.value) return "";
	try {
		const url = new URL(config.value.itoy_viewer_url, window.location.href);
		url.searchParams.set("outfit", publishedCharacter.value.appearance.outfit_id);
		url.searchParams.set("color", publishedCharacter.value.appearance.body_color_id);
		return url.toString();
	} catch {
		return "";
	}
});
const hasPublishedCharacter3D = computed(() => Boolean(publishedCharacter.value && publishedCharacterViewerURL.value));
const selectedTTSVoiceStale = computed(() => Boolean(
  selectedTTSVoiceID.value && ttsVoiceCatalog.value && !ttsVoiceCatalog.value.selected_voice_available
));
const ttsVoiceSummary = computed(() => {
  if (ttsVoiceLoading.value) return "正在读取 Agent 音色目录";
  if (selectedTTSVoiceStale.value) return `${selectedTTSVoice.value?.name || selectedTTSVoiceID.value} · 已失效`;
  if (selectedTTSVoiceID.value && selectedTTSVoice.value) return selectedTTSVoice.value.name || selectedTTSVoice.value.id;
  if (ttsVoiceCatalog.value && publishedCharacterVoiceLabel.value) return `跟随已发布角色配置 · ${publishedCharacterVoiceLabel.value}`;
  if (ttsVoiceCatalog.value) return `跟随设备配置${defaultTTSVoice.value ? ` · Agent 默认 ${defaultTTSVoice.value.name}` : ""}`;
  return connection.value === "online" ? "音色目录暂不可用" : "连接设备后可选择";
});
const currentTurnEvents = computed(() => visibleCurrentTurnEvents(
  events.value,
  currentTurnWindowStartedAt.value,
  currentTurnIgnoredEventIDs.value,
  currentTurnWindowOpen.value
));
// Keep the newest participant observation available for diagnostics, but never
// let it replace an admitted owner turn that is still being generated or whose
// PCM is still playing on the device.
const latestInputTurn = computed(() => projectLatestInputTurn(currentTurnEvents.value));
const activeAcceptedTurn = computed(() => projectActiveAcceptedTurn(currentTurnEvents.value));
const latestAcceptedTurn = computed(() => projectLatestAcceptedTurn(currentTurnEvents.value));
const currentTurn = computed(() => {
  if (activeAcceptedTurn.value) return activeAcceptedTurn.value;
  if (
    latestAcceptedTurn.value?.run
    && (["loading", "playing"].includes(deviceState.value.playback) || turnPhase.value === "speaking")
  ) return latestAcceptedTurn.value;
  return projectCurrentTurn(currentTurnEvents.value);
});
const latestParticipantObservation = computed(() => {
  const observation = latestInputTurn.value;
  if (!observation.input || observation.input.accepted) return null;
  if (!currentTurn.value.input?.accepted) return null;
  if (observation.input.eventId === currentTurn.value.input.eventId) return null;
  return observation;
});
const latestParticipantObservationLabel = computed(() => {
  const identity = latestParticipantObservation.value?.input?.identity.toUpperCase() || "";
  return identity.includes("PARTICIPANT") ? "非主人片段" : "未准入片段";
});
const lastASREvent = computed(() => events.value.find((event) => event.type === "asr_final" || event.type === "voice_rejected"));
// A stale participant candidate must not change the whole page to “群聊观察”
// while a normal owner Run is still generating or playing its answer.
const hasActiveNormalTurn = computed(() => (
  Boolean(activeAcceptedTurn.value?.input?.accepted && activeAcceptedTurn.value.run)
));

const latestGroupStateEvent = computed(() => currentTurnEvents.value.find((event) => event.type === "group_state"));
const latestGroupCandidateEvent = computed(() => currentTurnEvents.value.find((event) => event.type === "group_candidate"));
const latestGroupCueEvent = computed(() => currentTurnEvents.value.find((event) => event.type === "group_cue"));
const latestGroupCue = computed(() => {
  const eventCue = rawObject(latestGroupCueEvent.value?.raw);
  return Object.keys(eventCue).length > 0 ? eventCue : rawObject(status.value?.group_mode?.last_cue);
});
const latestGroupRequestEvent = computed(() => events.value.find((event) => (
  event.type === "group_cue" && rawText(event, "request_status") !== ""
)));
const latestGroupRequest = computed(() => {
  const eventRequest = rawObject(latestGroupRequestEvent.value?.raw);
  return Object.keys(eventRequest).length > 0 ? eventRequest : rawObject(status.value?.group_mode?.active_request);
});
const groupModeState = computed(() => {
  if (!currentTurnWindowOpen.value) return "OFF";
  const stateEvent = latestGroupStateEvent.value;
  if (stateEvent) {
    const state = rawText(stateEvent, "state");
    if (state === "OPEN") return state;
    if (state === "OFF") return state;
    if (state === "PRE_OPEN" && !hasActiveNormalTurn.value) return state;
  }
  if (latestGroupCandidateEvent.value && !hasActiveNormalTurn.value) return "PRE_OPEN";
  return status.value?.group_mode?.state || "OFF";
});
const groupModeTag = computed(() => {
  if (groupModeState.value === "OPEN") {
    return { label: "群聊中", tone: "open", detail: "群聊伴听已开启，参与者语音会作为群聊上下文处理" };
  }
  if (groupModeState.value === "PRE_OPEN") {
    return { label: "群聊观察中", tone: "observing", detail: "正在收集参与者候选，等待 Agent 决定是否开启群聊" };
  }
  return { label: "单人对话", tone: "single", detail: "当前按一对一会话处理" };
});
const groupAutomaticEnabled = computed(() => {
  const stateEvent = latestGroupStateEvent.value || latestGroupCandidateEvent.value;
  const value = rawObject(stateEvent?.raw).automatic_enabled;
  if (typeof value === "boolean") return value;
  if (typeof value === "string") return value === "true";
  if (typeof status.value?.group_mode?.automatic_enabled === "boolean") return status.value.group_mode.automatic_enabled;
  return false;
});
const groupCandidateText = computed(() => rawText(latestGroupCandidateEvent.value, "text") || "—");
const groupCandidateThreshold = computed(() => {
  const threshold = rawNumber(latestGroupCandidateEvent.value, "effective_threshold");
  return threshold > 0 ? threshold.toFixed(2) : "—";
});
const groupCueAction = computed(() => rawValueText(latestGroupCue.value, "action") || "—");
const groupCueReason = computed(() => rawValueText(latestGroupCue.value, "reason_code") || "—");
const groupCueWakeWord = computed(() => rawValueText(latestGroupCue.value, "matched_wake_word") || "—");
const groupCueWakeWords = computed(() => rawValueStringList(latestGroupCue.value, "wake_words").join("、") || "—");
const groupRequestNow = ref(Date.now());
const groupRequestStatus = computed(() => rawValueText(latestGroupRequest.value, "request_status"));
const groupRequestReason = computed(() => rawValueText(latestGroupRequest.value, "request_reason"));
const groupRequestExpiresAt = computed(() => {
  const value = latestGroupRequest.value.request_expires_unix_ms;
  const parsed = typeof value === "number" ? value : Number(value);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
});
const groupRequestActive = computed(() => groupModeState.value === "OPEN" && groupRequestStatus.value === "PENDING" && (
  groupRequestExpiresAt.value === 0 || groupRequestNow.value < groupRequestExpiresAt.value
));
const groupRequestStatusCopy = computed(() => {
  if (groupRequestStatus.value === "PENDING" && !groupRequestActive.value) return "已过期";
  return ({
    PENDING: "等待主人确认",
    ACCEPTED: "主人已同意，正在回复",
    REJECTED: "主人已拒绝",
    SUPERSEDED: "已由主人直接 Cue 处理",
    EXPIRED: "已过期"
  })[groupRequestStatus.value] || "暂无申请";
});
const groupRequestExpiryCopy = computed(() => {
  if (!groupRequestExpiresAt.value) return "—";
  return new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false }).format(groupRequestExpiresAt.value);
});
watch(groupRequestActive, (active) => {
  applyTwinLifecycle({
    requestToSpeak: active,
    source: "Agent Group Cue",
    confirmed: true,
    at: Date.now(),
    detail: active ? "小土豆申请发言，等待主人确认" : "申请发言已结束"
  });
}, { immediate: true });
const latestRunID = computed(() => currentTurn.value.run?.id || "—");
const replyStatusLabel = computed(() => {
  if (currentTurn.value.stage === "group_recorded") return "不创建回复";
  if (!currentTurn.value.input?.accepted) return "等待本轮";
  return ({
    awaiting_run: "正在判定",
    thinking: "正在生成",
    tool_running: "处理中",
    speaking: "正在播报",
    completed: "本轮完成",
    interrupted: "已被打断",
    error: "回复异常",
    rejected: "未创建",
    waiting_input: "等待本轮"
  })[currentTurn.value.stage] || "已创建回复";
});
const halfDuplexTurnLocked = computed(() => (
  duplexMode.value === "half_duplex" && captureMutedByPlayback.value
));
const duplexModeLocked = computed(() => (
  connection.value !== "online" || listening.value || micBusy.value || voiceEnrollmentBusy.value
));
const halfDuplexPauseCopy = computed(() => {
  if (deviceState.value.playback === "playing") return "单工收音已暂停，当前轮回复正在播报…";
  if (deviceState.value.playback === "loading") return "单工收音已暂停，正在准备本轮回复音频…";
  if (turnPhase.value === "thinking") return "单工收音已暂停，Agent 正在生成本轮回复…";
  return "单工收音已暂停，正在完成本轮回复…";
});
const currentTranscript = computed(() => (
  currentTurn.value.input?.text
  || (halfDuplexTurnLocked.value ? "单工收音已暂停，当前不接收新的语音" : listening.value ? "正在等待一句完整语音…" : "等待本轮语音")
));
const identityPresentation = computed<IdentityPresentation>(() => {
  const input = currentTurn.value.input;
  if (!input) {
    if (sessionUsesASROnly.value) {
      return { label: "未校验声纹", score: "", detail: "ASR-only 会话不执行声纹身份判断", tone: "bypass" };
    }
    return voiceRegistered.value
      ? { label: "等待声纹", score: "", detail: "已配置主人声纹，等待本轮语音", tone: "pending" }
      : { label: "未录入声纹", score: "", detail: "尚未配置主人声纹", tone: "unknown" };
  }
  const identity = input.identity.trim().toUpperCase();
  const reason = input.reason.trim();
  const score = typeof input.score === "number" && Number.isFinite(input.score) ? input.score.toFixed(2) : "";
  if (sessionUsesASROnly.value || identity === "IDENTITY_UNAVAILABLE" || reason === "voiceprint_not_configured") {
    return { label: "未校验声纹", score: "", detail: "本会话按 ASR-only 准入", tone: "bypass" };
  }
  if (identity.includes("OWNER")) {
    return { label: "主人", score, detail: score ? `主人声纹匹配，得分 ${score}` : "主人声纹匹配", tone: "owner" };
  }
  if (identity.includes("PARTICIPANT")) {
    const detail = reason === "sentence_score_below_owner_threshold"
      ? "声纹得分低于主人阈值"
      : score ? `未匹配主人声纹，得分 ${score}` : "未匹配主人声纹";
    return { label: "非主人", score, detail, tone: "participant" };
  }
  return input.accepted
    ? { label: "已准入", score, detail: "本轮已通过语音准入", tone: "pending" }
    : { label: "未通过", score, detail: "本轮未通过身份或质量判定", tone: "unknown" };
});
const identitySummary = computed(() => identityPresentation.value.label);
const identityScore = computed(() => identityPresentation.value.score || "—");
const chatHistoryPanelMessages = computed(() => chatHistoryMessages.value);
const chatHistoryCompanionName = computed(() => publishedCharacter.value?.name || "伙伴");
const chatHistoryThinking = computed(() => (
  connection.value === "online" &&
  Boolean(currentTurn.value.run) &&
  ["thinking", "tool_running"].includes(currentTurn.value.stage)
));
const currentTurnStageCopy = computed(() => {
  if (halfDuplexTurnLocked.value) {
    if (deviceState.value.playback === "playing") return "单工播报中";
    if (deviceState.value.playback === "loading") return "TTS 准备中";
    return "单工收音暂停";
  }
  return ({
  waiting_input: connection.value === "online" ? "等待语音" : "设备未连接",
  awaiting_run: "等待 Agent 判定",
  thinking: "Agent 思考中",
  tool_running: "工具执行中",
  speaking: "Agent 正在回复",
  completed: "本轮已完成",
  interrupted: "回复已打断",
  group_recorded: "已记录群聊内容",
  rejected: "本句未提交",
  error: "本轮异常"
}[currentTurn.value.stage]);
});
const currentReplyCopy = computed(() => {
  if (currentTurn.value.reply?.text) return currentTurn.value.reply.text;
  if (halfDuplexTurnLocked.value) return halfDuplexPauseCopy.value;
  return ({
    waiting_input: listening.value ? "MIC LIVE · 等待下一句" : "开始对话后，Agent 当前轮回复会显示在这里",
    awaiting_run: "语音已提交，正在等待 Agent 判定是否创建回复…",
    thinking: "Agent 正在生成本轮回复…",
    tool_running: currentTurn.value.tool ? `正在执行 ${currentTurn.value.tool.name}…` : "Agent 正在执行设备能力…",
    speaking: deviceState.value.playback === "playing" ? "回复音频正在播放，文本证据暂未收到" : "Agent 回复已生成，等待文本证据…",
    completed: "本轮已完成，等待下一句",
    interrupted: "本轮回复已打断",
    group_recorded: "本句已作为群聊内容发送给 Agent 记录，不会创建回复 Run。",
    rejected: "本句未通过身份或质量判定，没有提交给 Agent",
    error: "本轮未完成，请打开诊断查看原因"
  })[currentTurn.value.stage];
});
const linkStages = computed(() => {
  const agentReady = agentStatus.value === "ready";
  const agentDisabled = agentStatus.value === "disabled";
  const hasASR = Boolean(currentTurn.value.input);
  const hasAgent = Boolean(currentTurn.value.run || currentTurn.value.reply);
  const hasTool = Boolean(currentTurn.value.tool);
  const playback = deviceState.value.playback;
  const playbackLabel = ({
    idle: "等待回复", loading: "正在接收流式音频", playing: "设备扬声器播放中",
    completed: "本地播放已结束", stopped: "播放已停止", failed: "音频播放失败"
  })[playback];
  const stage = (label: string, detail: string, state: StageState) => ({
    label, detail, state, ready: state === "ready", active: state === "active", disabled: state === "disabled"
  });
  return [
    stage("设备收音", captureMutedByPlayback.value ? "单工：TTS 播报中，PCM 暂停上行" : capturePhase.value === "streaming" ? "PCM 16 kHz 上行" : connection.value === "online" ? "连续麦克风待命" : "等待设备", captureMutedByPlayback.value ? "ready" : capturePhase.value === "streaming" ? "active" : connection.value === "online" ? "ready" : "waiting"),
    stage("Device Gateway", gatewayStatus.value === "ready" ? "AIUI 会话与路由正常" : "正在读取服务状态", connection.value === "connecting" ? "active" : gatewayStatus.value === "ready" ? "ready" : "error"),
    stage("Speech Identity", hasASR ? identitySummary.value : listening.value ? "ASR 与身份判定中" : "等待语音输入", agentDisabled ? "disabled" : hasASR ? "ready" : listening.value ? "active" : "waiting"),
    stage("Agent Runtime", hasAgent ? `Run ${shortID(latestRunID.value)}` : agentReady ? "Runtime 已就绪" : agentDisabled ? "当前未启用" : "等待 Agent", agentDisabled ? "disabled" : turnPhase.value === "thinking" ? "active" : hasAgent || agentReady ? "ready" : "waiting"),
    stage("LLM / Tools", hasTool ? `${currentTurn.value.tool?.name || "工具"} · ${currentTurn.value.tool?.status || "执行中"}` : turnPhase.value === "thinking" ? "生成与工具编排中" : "等待 Agent Turn", agentDisabled ? "disabled" : turnPhase.value === "thinking" ? "active" : hasTool || hasAgent ? "ready" : "waiting"),
    stage("Speech Synthesis", playback === "loading" ? "等待首个 PCM 包" : playback === "playing" ? "PCM 流式交付中" : playback === "completed" ? "本轮合成完成" : "等待回复文本", agentDisabled ? "disabled" : playback === "loading" ? "active" : ["playing", "completed"].includes(playback) ? "ready" : "waiting"),
    stage("设备播放", playbackLabel, playback === "playing" ? "active" : ["completed", "stopped"].includes(playback) ? "ready" : connection.value === "online" ? "waiting" : "disabled")
  ];
});
const playbackCopy = computed(() => ({
  idle: "等待回复",
  loading: "正在接收流式音频",
  playing: "设备扬声器播放中",
  completed: "本地播放已结束",
  stopped: "播放已停止",
  failed: "音频播放失败"
}[deviceState.value.playback]));
const ttsDeliveryLabel = computed(() => lastTTSURL.value ? "Gateway WAV URL（降级）" : "Gateway PCM 流式直传");
const micBusy = computed(() => capturePhase.value === "starting" || capturePhase.value === "stopping");
function applyTwinPresentation(input: TwinPresentationInput) {
  twinPresentation.value = reduceTwinPresentation(twinPresentation.value, input);
}

function applyTwinLifecycle(patch: TwinLifecyclePatch) {
  applyTwinPresentation({ kind: "lifecycle", patch });
}

function ingestTwinSnapshot(device: RuntimeStatus["device"]) {
  const nextDeviceKey = `${device.product_id || "unknown"}/${device.device_id || "unknown"}`;
  if (twinDeviceKey && twinDeviceKey !== nextDeviceKey) {
    twinPresentation.value = createInitialTwinPresentation();
    seenTwinEvents.clear();
    twinBaselineReady = false;
    twinReportedStatusVersion = -1;
    twinReportedStatusFingerprint = "";
  }
  twinDeviceKey = nextDeviceKey;

  const reported = rawObject(device.reported_status);
  if (Object.keys(reported).length > 0) {
    const versionValue = Number(reported.reported_status_version ?? reported.version);
    const version = Number.isSafeInteger(versionValue) && versionValue >= 0 ? versionValue : -1;
    const fingerprint = stableJSONStringify(reported);
    const isFirstReportedSnapshot = twinReportedStatusVersion < 0 && !twinReportedStatusFingerprint;
    const isNewer = version >= 0
      ? version > twinReportedStatusVersion
      : fingerprint !== twinReportedStatusFingerprint;
    if (isNewer) {
      twinReportedStatusVersion = Math.max(twinReportedStatusVersion, version);
      twinReportedStatusFingerprint = fingerprint;
      const projected = { ...reported };
      if (isFirstReportedSnapshot && projected.raw_status_type === "STATUS_GESTURE") {
        // A gesture is transient. Hydrate durable state without replaying a
        // gesture left behind by a previous browser session.
        delete projected.gesture;
      }
      applyTwinPresentation({
        kind: "reported-status",
        status: projected,
        source: "Device Twin · reported status"
      });
    }
  }

  const recentEvents = Array.isArray(device.recent_events) ? [...device.recent_events] : [];
  recentEvents.sort((left, right) => twinEventTimestamp(left) - twinEventTimestamp(right));
  if (!twinBaselineReady) {
    recentEvents.forEach((event) => { rememberTwinEvent(event); });
    twinBaselineReady = true;
    return;
  }
  for (const event of recentEvents) {
    if (!rememberTwinEvent(event)) continue;
    applyTwinPresentation({ kind: "recent-event", event });
  }
}

function rememberMirroredTwinEvent(value: unknown) {
  const record = rawObject(value);
  if (!record.received_at || !record.raw_type) return;
  rememberTwinEvent(record);
}

function rememberTwinEvent(value: unknown): boolean {
  const record = rawObject(value);
  const receivedAt = typeof record.received_at === "string" ? record.received_at : "";
  const family = typeof record.message_family === "string" ? record.message_family : "event";
  const rawType = typeof record.raw_type === "string" ? record.raw_type : "DEVICE_EVENT";
  if (!receivedAt && rawType === "DEVICE_EVENT") return false;
  const fingerprint = [receivedAt, family, rawType, stableJSONStringify(record.typed_payload)].join("|");
  if (seenTwinEvents.has(fingerprint)) return false;
  seenTwinEvents.set(fingerprint, true);
  while (seenTwinEvents.size > 256) {
    const oldest = seenTwinEvents.keys().next().value as string | undefined;
    if (!oldest) break;
    seenTwinEvents.delete(oldest);
  }
  return true;
}

function twinEventTimestamp(value: unknown): number {
  const receivedAt = rawObject(value).received_at;
  if (typeof receivedAt !== "string") return 0;
  const parsed = Date.parse(receivedAt);
  return Number.isFinite(parsed) ? parsed : 0;
}

function stableJSONStringify(value: unknown): string {
  const normalize = (input: unknown): unknown => {
    if (Array.isArray(input)) return input.map(normalize);
    if (!input || typeof input !== "object") return input;
    return Object.fromEntries(
      Object.entries(input as Record<string, unknown>)
        .sort(([left], [right]) => left.localeCompare(right))
        .map(([key, nested]) => [key, normalize(nested)])
    );
  };
  try {
    return JSON.stringify(normalize(value));
  } catch {
    return String(value);
  }
}

function browserIdentityStorage(): IdentityStorage | null {
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

function devSessionHeaders(additional: Record<string, string> = {}): Record<string, string> {
  return {
    ...additional,
    "X-Device-Gateway-Dev-Session": consoleSessionID.value
  };
}

function clearDeviceScopeState() {
  chatHistoryRequestGeneration += 1;
  if (chatHistoryRefreshTimer) {
    window.clearTimeout(chatHistoryRefreshTimer);
    chatHistoryRefreshTimer = 0;
  }
  status.value = null;
  consoleSessionID.value = "";
  gatewaySessionID.value = "";
  listening.value = false;
  capturePhase.value = "idle";
  captureMutedByPlayback.value = false;
  turnPhase.value = "idle";
  events.value = [];
  currentTurnIgnoredEventIDs.value = new Set();
  currentTurnWindowStartedAt.value = Date.now();
  currentTurnWindowOpen.value = false;
  deviceState.value = { volume: 64, expression: "calm", playback: "idle" };
  twinPresentation.value = createInitialTwinPresentation();
  lastTTSURL.value = "";
  voiceProfile.value = null;
  voiceProfileLoading.value = false;
  voiceOwnerLabel.value = "主人";
  voiceThreshold.value = 0.37;
  voiceEnrollment.value = null;
  ttsVoiceRequestGeneration += 1;
  ttsVoiceAutoLoadAttempts = 0;
  ttsVoiceAgentWasReady = false;
  ttsVoiceCatalog.value = null;
  selectedTTSVoiceID.value = "";
  ttsVoiceLoading.value = false;
  ttsVoiceSaving.value = false;
  publishedCharacter.value = publishedCharacterHandoff;
  publishedCharacterLoading.value = false;
  chatHistoryRawMessages.value = [];
  chatHistoryMessages.value = [];
  chatHistorySessions.value = [];
  chatHistoryCurrentSessionID.value = "";
  chatHistoryActiveSessionID.value = "";
  chatHistoryLoadedSessionIDs.value = [];
  chatHistoryScroller.value = null;
  chatHistoryLoading.value = false;
  chatHistoryLoadingMore.value = false;
  chatHistoryNextPageToken.value = "";
  chatHistoryHasMore.value = false;
  chatHistoryError.value = "";
  chatHistoryExpanded.value = false;
  twinDeviceKey = "";
  twinBaselineReady = false;
  twinReportedStatusVersion = -1;
  twinReportedStatusFingerprint = "";
  seenTwinEvents.clear();
  runtime.resetDeviceScope();
}

async function loadBootstrap() {
  try {
    const response = await fetch(`${import.meta.env.BASE_URL}api/bootstrap`, { credentials: "same-origin" });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const bootstrap = await response.json() as BootstrapConfig;
    config.value = bootstrap;
    const savedIdentity = loadDevConsoleIdentity(browserIdentityStorage(), {
      device_id: bootstrap.device_id,
      product_id: bootstrap.product_id,
      agent_id: bootstrap.agent_id
    });
		identityDraft.value = applyDeviceIDQueryParam(savedIdentity, window.location.search);
    await refreshStatus();
  } catch (error) {
    connection.value = "error";
    Message.error(`控制台初始化失败：${errorText(error)}`);
  }
}

async function refreshStatus() {
  if (!config.value) return;
  try {
    const response = await fetch(config.value.status_endpoint, {
      credentials: "same-origin",
      headers: devSessionHeaders()
    });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const nextStatus = await response.json() as RuntimeStatus;
    status.value = nextStatus;
    scheduleTTSVoiceAutoLoad(nextStatus);
    // Without an authenticated console selector the status endpoint can only
    // return its bootstrap/default binding. Do not project that device into a
    // stored custom identity before it has actually connected.
    if (consoleSessionID.value) {
      runtime.syncReportedStatus(nextStatus.device.reported_status);
      ingestTwinSnapshot(nextStatus.device);
      if (nextStatus.group_mode?.last_cue) runtime.syncGroupCue(nextStatus.group_mode.last_cue);
    }
  } catch {
    status.value = null;
  }
}

function scheduleTTSVoiceAutoLoad(nextStatus: RuntimeStatus) {
  const agentReady = nextStatus.agent.status === "ready";
  if (!agentReady) {
    ttsVoiceAgentWasReady = false;
    ttsVoiceAutoLoadAttempts = 0;
    return;
  }
  if (!ttsVoiceAgentWasReady) {
    ttsVoiceAgentWasReady = true;
    ttsVoiceAutoLoadAttempts = 0;
  }
  if (
    !config.value ||
    !consoleSessionID.value ||
    connection.value !== "online" ||
    ttsVoiceCatalog.value ||
    ttsVoiceLoading.value ||
    ttsVoiceSaving.value ||
    ttsVoiceAutoLoadAttempts >= 3
  ) return;
  ttsVoiceAutoLoadAttempts += 1;
  void refreshTTSVoices(true);
}

async function toggleConnection() {
  if (!config.value || actionBusy.value) return;
  const isConnected = connection.value === "online" || connection.value === "connecting";
  let requestedIdentity: DevConsoleIdentity | null = null;
  let requestedVoiceprintMode: VoiceprintMode | null = null;
  if (!isConnected) {
    requestedIdentity = normalizeDevConsoleIdentity(identityDraft.value);
    const invalidField = invalidDevConsoleIdentityField(requestedIdentity);
    if (invalidField) {
      Message.error(`${devConsoleIdentityFieldLabel(invalidField)} 仅支持 A-Z、a-z、0-9、点、下划线、冒号和短横线，长度须为 1–128`);
      return;
    }
    requestedVoiceprintMode = voiceprintMode.value;
  }
  actionBusy.value = true;
  try {
    if (isConnected) {
      await runtime.disconnect();
      Message.success("设备已安全离线");
    } else {
      clearDeviceScopeState();
      identityDraft.value = requestedIdentity!;
      activeIdentity.value = { ...requestedIdentity! };
      activeVoiceprintMode.value = requestedVoiceprintMode!;
      saveDevConsoleIdentity(browserIdentityStorage(), requestedIdentity!);
      // Some embedded browsers keep AudioContext.resume() pending until a
      // later media gesture. It must not block the Gateway handshake.
      void runtime.unlockAudio().then(() => { soundReady.value = true; }).catch(() => undefined);
      consoleSessionID.value = await runtime.connect(config.value, requestedIdentity!, requestedVoiceprintMode!);
      Message.success("设备已接入 Device Gateway");
      await Promise.all([
        refreshVoiceProfile(true),
        refreshTTSVoices(true),
        refreshPublishedCharacter(true)
      ]);
    }
    await refreshStatus();
  } catch (error) {
    connection.value = "error";
    activeIdentity.value = null;
    activeVoiceprintMode.value = null;
    Message.error(errorText(error));
  } finally {
    actionBusy.value = false;
  }
}

async function toggleListening() {
  if (connection.value !== "online") {
    Message.warning("请先连接设备");
    return;
  }
	if (micBusy.value || voiceEnrollmentBusy.value) return;
	if (!listening.value && agentStatus.value !== "ready") {
		Message.warning("Agent Runtime 未就绪，请先启动 Agent Service");
		return;
	}
  try {
    if (listening.value) {
      // `end` and `cancel` can race with the final ASR event. Start a fresh
      // visual window before closing so a pre-close transcript without a Run
      // cannot remain on the stage as "等待 Agent 判定" forever.
      currentTurnWindowStartedAt.value = Date.now();
      currentTurnWindowOpen.value = false;
      turnPhase.value = "idle";
      await runtime.stopConversation();
      applyTwinLifecycle({
        phase: "idle",
        capturePhase: "idle",
        turnPhase: "idle",
        playback: deviceState.value.playback,
        listening: false,
        source: "Browser Audio Device",
        confirmed: true,
        at: Date.now(),
        detail: "连续对话与设备播放已结束"
      });
      Message.success("连续对话和设备播放已结束");
    } else {
      currentTurnWindowStartedAt.value = Date.now();
      currentTurnWindowOpen.value = true;
      await runtime.startListening();
      soundReady.value = true;
      turnPhase.value = "listening";
      Message.success("连续对话已开启，说完后无需再次点击");
    }
  } catch (error) {
    Message.error(`连续对话切换失败：${errorText(error)}`);
  }
}

function setDuplexMode(mode: DuplexMode) {
  if (duplexModeLocked.value) {
    if (connection.value !== "online") Message.warning("请先连接设备，再选择收音模式");
    return;
  }
  duplexMode.value = mode;
  runtime.setDuplexMode(mode);
}

async function refreshVoiceProfile(silent = false) {
  if (!config.value || connection.value !== "online") return;
  voiceProfileLoading.value = true;
  try {
    const response = await fetch(config.value.voice_profile_endpoint, {
      credentials: "same-origin",
      headers: devSessionHeaders()
    });
    if (!response.ok) throw new Error(await responseMessage(response, "无法读取声纹档案"));
    voiceProfile.value = await response.json() as VoiceProfile;
    if (voiceProfile.value.owner_label) voiceOwnerLabel.value = voiceProfile.value.owner_label;
    if (voiceProfile.value.threshold >= 0.35 && voiceProfile.value.threshold <= 0.95) {
      voiceThreshold.value = voiceProfile.value.threshold;
    }
  } catch (error) {
    if (!silent) Message.error(errorText(error));
  } finally {
    voiceProfileLoading.value = false;
  }
}

async function refreshTTSVoices(silent = false, forceRefresh = false) {
  if (!config.value || !consoleSessionID.value || connection.value !== "online" || agentStatus.value !== "ready" || ttsVoiceLoading.value) return;
  const requestGeneration = ttsVoiceRequestGeneration;
  ttsVoiceLoading.value = true;
  try {
    const suffix = forceRefresh ? "?refresh=true" : "";
    const response = await fetch(`${config.value.tts_voices_endpoint}${suffix}`, {
      credentials: "same-origin",
      headers: devSessionHeaders()
    });
    if (!response.ok) throw new Error(await responseMessage(response, "无法读取 TTS 音色目录"));
    const catalog = await response.json() as TTSVoiceCatalog;
    if (requestGeneration !== ttsVoiceRequestGeneration || connection.value !== "online") return;
    ttsVoiceCatalog.value = catalog;
    selectedTTSVoiceID.value = catalog.selected_voice_id || "";
    if (!silent) Message.success(`已刷新 ${catalog.available_total || catalog.voices.filter((voice) => voice.available).length} 个可用音色`);
  } catch (error) {
    if (requestGeneration === ttsVoiceRequestGeneration && !silent) Message.error(errorText(error));
  } finally {
    if (requestGeneration === ttsVoiceRequestGeneration) ttsVoiceLoading.value = false;
  }
}

async function refreshPublishedCharacter(silent = false) {
	if (!config.value || !consoleSessionID.value || connection.value !== "online" || publishedCharacterLoading.value) return;
	publishedCharacterLoading.value = true;
	try {
		const response = await fetch(config.value.character_endpoint, {
			credentials: "same-origin",
			headers: devSessionHeaders()
		});
		if (response.status === 404) {
			publishedCharacter.value = null;
			if (!silent) Message.info("当前设备尚未发布 iToy 角色");
			return;
		}
		if (!response.ok) throw new Error(await responseMessage(response, "无法读取已发布角色"));
		publishedCharacter.value = await response.json() as PublishedCharacter;
		if (!silent) Message.success(`已加载 ${publishedCharacter.value.name} 的角色配置`);
	} catch (error) {
		if (!silent) Message.error(errorText(error));
	} finally {
		publishedCharacterLoading.value = false;
	}
}

function scheduleChatHistoryRefresh(delayMS = 500) {
  if (!chatHistoryExpanded.value) return;
  if (chatHistoryRefreshTimer) window.clearTimeout(chatHistoryRefreshTimer);
  chatHistoryRefreshTimer = window.setTimeout(() => {
    chatHistoryRefreshTimer = 0;
    void refreshChatHistory(true);
  }, delayMS);
}

async function refreshChatHistory(silent = false) {
  if (!config.value || !consoleSessionID.value || connection.value !== "online" || chatHistoryLoading.value || chatHistoryLoadingMore.value) return;
  const requestGeneration = ++chatHistoryRequestGeneration;
  chatHistoryLoading.value = true;
  try {
    const target = new URL(config.value.chat_history_endpoint, window.location.href);
    target.searchParams.set("page_size", "80");
    const response = await fetch(target, {
      credentials: "same-origin",
      headers: devSessionHeaders()
    });
    if (!response.ok) throw new Error(await responseMessage(response, "无法读取聊天记录"));
    const history = await response.json() as ChatHistoryResponse;
    if (requestGeneration !== chatHistoryRequestGeneration || connection.value !== "online") return;
    chatHistorySessions.value = mergeChatHistorySessions(history.sessions || []);
    chatHistoryCurrentSessionID.value = history.current_session_id || "";
    chatHistoryActiveSessionID.value = chatHistoryCurrentSessionID.value || currentChatHistorySessionID(history);
    chatHistoryLoadedSessionIDs.value = chatHistoryActiveSessionID.value ? [chatHistoryActiveSessionID.value] : [];
    chatHistoryRawMessages.value = history.messages || [];
    chatHistoryMessages.value = projectChatHistory(chatHistoryRawMessages.value);
    chatHistoryNextPageToken.value = history.next_page_token || "";
    syncChatHistoryHasMore(history.has_more);
    chatHistoryError.value = "";
  } catch (error) {
    if (requestGeneration === chatHistoryRequestGeneration) {
      chatHistoryError.value = errorText(error);
      if (!silent) Message.error(chatHistoryError.value);
    }
  } finally {
    if (requestGeneration === chatHistoryRequestGeneration) chatHistoryLoading.value = false;
  }
}

async function openChatHistory() {
  if (connection.value !== "online") return;
  chatHistoryExpanded.value = true;
  await refreshChatHistory(true);
  await nextTick();
  scrollChatHistoryToLatest();
  if (chatHistoryScroller.value && chatHistoryScroller.value.scrollHeight <= chatHistoryScroller.value.clientHeight) {
    void loadMoreChatHistory();
  }
}

async function loadMoreChatHistory() {
  if (
    !config.value ||
    !consoleSessionID.value ||
    connection.value !== "online" ||
    chatHistoryLoading.value ||
    chatHistoryLoadingMore.value ||
    !chatHistoryHasMore.value
  ) return;

  const sessionID = chatHistoryNextPageToken.value
    ? chatHistoryActiveSessionID.value
    : nextChatHistorySessionID();
  if (!sessionID) return;
  const requestGeneration = ++chatHistoryRequestGeneration;
  const previousHeight = chatHistoryScroller.value?.scrollHeight || 0;
  const previousTop = chatHistoryScroller.value?.scrollTop || 0;
  chatHistoryLoadingMore.value = true;
  try {
    const target = new URL(config.value.chat_history_endpoint, window.location.href);
    target.searchParams.set("page_size", "80");
    target.searchParams.set("session_id", sessionID);
    if (chatHistoryNextPageToken.value) target.searchParams.set("page_token", chatHistoryNextPageToken.value);
    const response = await fetch(target, {
      credentials: "same-origin",
      headers: devSessionHeaders()
    });
    if (!response.ok) throw new Error(await responseMessage(response, "无法读取更早的聊天记录"));
    const history = await response.json() as ChatHistoryResponse;
    if (requestGeneration !== chatHistoryRequestGeneration || connection.value !== "online") return;
    if (!chatHistoryLoadedSessionIDs.value.includes(sessionID)) {
      chatHistoryLoadedSessionIDs.value = [...chatHistoryLoadedSessionIDs.value, sessionID];
    }
    chatHistoryActiveSessionID.value = sessionID;
    if (history.sessions?.length) chatHistorySessions.value = mergeChatHistorySessions(history.sessions);
    chatHistoryRawMessages.value = [...chatHistoryRawMessages.value, ...(history.messages || [])];
    chatHistoryMessages.value = projectChatHistory(chatHistoryRawMessages.value);
    chatHistoryNextPageToken.value = history.next_page_token || "";
    syncChatHistoryHasMore(history.has_more);
    chatHistoryError.value = "";
    await nextTick();
    if (chatHistoryScroller.value) {
      chatHistoryScroller.value.scrollTop = Math.max(0, previousTop + chatHistoryScroller.value.scrollHeight - previousHeight);
    }
  } catch (error) {
    if (requestGeneration === chatHistoryRequestGeneration) {
      chatHistoryError.value = errorText(error);
      Message.error(chatHistoryError.value);
    }
  } finally {
    if (requestGeneration === chatHistoryRequestGeneration) chatHistoryLoadingMore.value = false;
  }
}

function currentChatHistorySessionID(history: ChatHistoryResponse): string {
  return history.sessions.find((item) => item.current)?.session_id || history.sessions[0]?.session_id || "";
}

function mergeChatHistorySessions(incoming: ChatHistorySession[]): ChatHistorySession[] {
  const sessions = new Map(chatHistorySessions.value.map((item) => [item.session_id, item]));
  for (const item of incoming) {
    if (item.session_id) sessions.set(item.session_id, item);
  }
  return [...sessions.values()];
}

function nextChatHistorySessionID(): string {
  const loaded = new Set(chatHistoryLoadedSessionIDs.value);
  return [...chatHistorySessions.value]
    .sort((left, right) => historySessionTime(right) - historySessionTime(left))
    .find((item) => item.session_id && !loaded.has(item.session_id))
    ?.session_id || "";
}

function historySessionTime(session: ChatHistorySession): number {
  const timestamp = Date.parse(session.last_message_at || session.started_at || "");
  return Number.isFinite(timestamp) ? timestamp : 0;
}

function syncChatHistoryHasMore(responseHasMore: boolean) {
  chatHistoryHasMore.value = Boolean(
    (responseHasMore && chatHistoryNextPageToken.value) || nextChatHistorySessionID()
  );
}

function handleChatHistoryScroll(event: Event) {
  const element = event.currentTarget as HTMLElement;
  if (element.scrollTop <= 36) void loadMoreChatHistory();
}

function scrollChatHistoryToLatest() {
  if (chatHistoryScroller.value) chatHistoryScroller.value.scrollTop = chatHistoryScroller.value.scrollHeight;
}

async function updateTTSVoice(event: Event) {
  if (!config.value || !consoleSessionID.value || connection.value !== "online" || ttsVoiceSaving.value) return;
  const select = event.currentTarget as HTMLSelectElement;
  const voiceID = select.value.trim();
  const requestGeneration = ttsVoiceRequestGeneration;
  ttsVoiceSaving.value = true;
  try {
    const response = await fetch(config.value.tts_voice_endpoint, {
      method: "PUT",
      credentials: "same-origin",
      headers: devSessionHeaders({ "Content-Type": "application/json" }),
      body: JSON.stringify({ voice_id: voiceID })
    });
    if (!response.ok) throw new Error(await responseMessage(response, "无法切换 TTS 音色"));
    const result = await response.json() as TTSVoiceUpdateResponse;
    if (requestGeneration !== ttsVoiceRequestGeneration || connection.value !== "online") return;
    selectedTTSVoiceID.value = result.voice_id || "";
    if (ttsVoiceCatalog.value) {
      ttsVoiceCatalog.value = {
        ...ttsVoiceCatalog.value,
        selected_voice_id: selectedTTSVoiceID.value,
        selected_voice_available: true,
        selection_mode: result.selection_mode
      };
    }
    Message.success(result.message || "TTS 音色将在下一轮生效");
  } catch (error) {
    if (requestGeneration === ttsVoiceRequestGeneration) {
      select.value = effectiveTTSVoiceID.value;
      Message.error(errorText(error));
    }
  } finally {
    if (requestGeneration === ttsVoiceRequestGeneration) ttsVoiceSaving.value = false;
  }
}

function ttsVoiceOptionLabel(voice: TTSVoice) {
  const traits = [voice.language, voice.gender].filter(Boolean).join(" · ");
  return `${voice.name || voice.id}${traits ? `（${traits}）` : ""}`;
}

async function startVoiceEnrollment() {
  if (!config.value || voiceEnrollmentBusy.value) return;
  if (sessionUsesASROnly.value) {
    Message.info("当前设备会话已选择非声纹模式，关闭设备后可切换为声纹识别");
    return;
  }
  if (connection.value !== "online") {
    Message.warning("请先连接设备");
    return;
  }
  voiceEnrollmentBusy.value = true;
  voiceEnrollment.value = null;
  try {
    if (capturePhase.value !== "idle") await runtime.stopListening();
    turnPhase.value = "idle";
    await runtime.prepareVoiceprintCapture();
    const response = await fetch(config.value.voice_enrollment_endpoint, {
      method: "POST",
      credentials: "same-origin",
      headers: devSessionHeaders({ "Content-Type": "application/json" }),
      body: JSON.stringify({ owner_label: voiceOwnerLabel.value.trim() || "主人", threshold: voiceThreshold.value, duration_ms: 15000 })
    });
    if (!response.ok) throw new Error(await responseMessage(response, "无法创建声纹注册任务"));
    voiceEnrollment.value = await response.json() as VoiceEnrollment;
    await waitForVoiceEnrollment(voiceEnrollment.value.session_id);
  } catch (error) {
    runtime.cancelPreparedVoiceprintCapture();
    Message.error(errorText(error));
  } finally {
    voiceEnrollmentBusy.value = false;
  }
}

function handleVoiceEnrollmentAction() {
  if (sessionUsesASROnly.value) {
    Message.info("当前设备会话已选择非声纹模式，关闭设备后可切换为声纹识别");
    return;
  }
  if (voiceprintCapturePhase.value === "recording") {
    if (runtime.finishVoiceprintCapture()) Message.info("已结束录音，正在提交声纹");
    return;
  }
  void startVoiceEnrollment();
}

async function waitForVoiceEnrollment(sessionID: string) {
  if (!config.value) return;
  const deadline = Date.now() + 55000;
  while (Date.now() < deadline) {
    await delay(650);
    const response = await fetch(`${config.value.voice_enrollment_endpoint}/${encodeURIComponent(sessionID)}`, {
      credentials: "same-origin",
      headers: devSessionHeaders()
    });
    if (!response.ok) {
      if (response.status === 404) {
        await refreshVoiceProfile(true);
        if (voiceRegistered.value) return;
      }
      throw new Error(await responseMessage(response, "无法读取声纹注册进度"));
    }
    const enrollment = await response.json() as VoiceEnrollment;
    voiceEnrollment.value = enrollment;
    if (enrollment.status === "succeeded") {
      runtime.cancelPreparedVoiceprintCapture();
      if (enrollment.voice_profile) voiceProfile.value = enrollment.voice_profile;
      else await refreshVoiceProfile(true);
      Message.success("主人声纹已录入，下一轮对话将自动启用身份门控");
      return;
    }
    if (enrollment.status === "failed") {
      runtime.cancelPreparedVoiceprintCapture();
      throw new Error(enrollment.message || "声纹注册失败");
    }
  }
  runtime.cancelPreparedVoiceprintCapture();
  throw new Error("声纹注册等待超时，请稍后刷新状态或重试");
}

async function removeVoiceProfile(confirmRemoval = true) {
  if (!config.value || voiceEnrollmentBusy.value || !voiceRegistered.value) return false;
  if (sessionUsesASROnly.value) {
    Message.info("当前设备会话已选择非声纹模式，关闭设备后可管理声纹");
    return false;
  }
  if (confirmRemoval && !window.confirm("确认解绑当前主人声纹？解绑后普通对话将回到未注册模式。")) return false;
  voiceEnrollmentBusy.value = true;
  try {
    const response = await fetch(config.value.voice_profile_endpoint, {
      method: "DELETE",
      credentials: "same-origin",
      headers: devSessionHeaders()
    });
    if (!response.ok) throw new Error(await responseMessage(response, "无法解绑声纹"));
    voiceProfile.value = await response.json() as VoiceProfile;
    voiceEnrollment.value = null;
    Message.success("主人声纹已解绑");
    return true;
  } catch (error) {
    Message.error(errorText(error));
    return false;
  } finally {
    voiceEnrollmentBusy.value = false;
  }
}

async function rerecordVoiceProfile() {
  if (sessionUsesASROnly.value) {
    Message.info("当前设备会话已选择非声纹模式，关闭设备后可管理声纹");
    return;
  }
  if (!window.confirm("重新录入会先删除当前主人声纹。确认继续？")) return;
  if (!await removeVoiceProfile(false)) return;
  await startVoiceEnrollment();
}

async function enableSound() {
  try {
    await runtime.unlockAudio();
    soundReady.value = true;
    Message.success("浏览器声音已启用");
  } catch (error) {
    Message.error(`无法启用声音：${errorText(error)}`);
  }
}

function updateVolume(value: number | number[]) {
  const next = Array.isArray(value) ? value[0] : value;
  runtime.setLocalVolume(next, true);
}

function updateVoiceThreshold(value: number | number[]) {
  const next = Array.isArray(value) ? value[0] : value;
  voiceThreshold.value = Math.min(0.95, Math.max(0.35, Number(next.toFixed(2))));
}

function selectExpression(expression: string) {
  runtime.setExpression(expression);
}

function openAgentConsole() {
  if (!config.value?.agent_debug_url) return;
  window.open(config.value.agent_debug_url, "_blank", "noopener,noreferrer");
}

function openDiagnostics(tab = "events") {
  diagnosticsTab.value = tab;
  diagnosticsOpen.value = true;
}

function formatTime(timestamp: number) {
  return new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false }).format(timestamp);
}

function formatHistoryTime(timestamp: number) {
  if (!timestamp) return "已保存";
  return new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false }).format(timestamp);
}

function shortID(value: string) {
  return value.length > 22 ? `${value.slice(0, 10)}…${value.slice(-7)}` : value;
}

function rawObject(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};
}

function rawText(event: ProtocolEvent | undefined, key: string) {
  return rawValueText(rawObject(event?.raw), key);
}

function rawValueText(value: Record<string, unknown>, key: string) {
  const field = value[key];
  return typeof field === "string" ? field.trim() : typeof field === "number" ? String(field) : "";
}

function rawValueStringList(value: Record<string, unknown>, key: string): string[] {
  const field = value[key];
  if (!Array.isArray(field)) return [];
  return field
    .filter((item): item is string => typeof item === "string")
    .map((item) => item.trim())
    .filter(Boolean);
}

function rawStringList(event: ProtocolEvent | undefined, key: string): string[] {
  return rawValueStringList(rawObject(event?.raw), key);
}

function rawNumber(event: ProtocolEvent | undefined, key: string) {
  const value = rawObject(event?.raw)[key];
  const number = typeof value === "number" ? value : Number(value);
  return Number.isFinite(number) ? number : 0;
}

function errorText(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

async function responseMessage(response: Response, fallback: string) {
  const payload = await response.json().catch(() => ({})) as { message?: string; error?: string };
  return payload.message || payload.error || `${fallback}（HTTP ${response.status}）`;
}

function delay(durationMS: number) {
  return new Promise<void>((resolve) => window.setTimeout(resolve, durationMS));
}

onMounted(() => {
  void loadBootstrap();
  statusTimer = window.setInterval(() => void refreshStatus(), 1800);
	groupRequestTimer = window.setInterval(() => { groupRequestNow.value = Date.now(); }, 1000);
});

onBeforeUnmount(() => {
  window.clearInterval(statusTimer);
	window.clearInterval(groupRequestTimer);
  if (chatHistoryRefreshTimer) window.clearTimeout(chatHistoryRefreshTimer);
  runtime.cancelPreparedVoiceprintCapture();
  if (config.value) void runtime.disconnect();
});
</script>

<template>
  <a-config-provider :locale="zhCN">
    <div class="app-shell">
      <header class="topbar">
        <div class="topbar-inner">
          <div class="brand-lockup" aria-label="Device Voice Path">
            <div class="brand-mark"><span class="brand-signal"></span></div>
            <div>
              <strong>Device Voice Path</strong>
              <span>设备语音控制台</span>
            </div>
          </div>

          <div class="topbar-status" aria-label="服务状态">
            <span class="service-chip" :class="`is-${gatewayStatus}`">
              <span class="status-dot"></span> Gateway {{ gatewayStatus === 'ready' ? 'Ready' : gatewayStatus }}
            </span>
            <span class="service-chip" :class="`is-${agentStatus}`">
              <span class="status-dot"></span> Agent {{ agentStatus === 'ready' ? 'Ready' : agentStatus }}
            </span>
          </div>

          <div class="topbar-actions">
            <a-button class="quiet-button diagnostics-trigger" @click="openDiagnostics()">
              <template #icon><icon-code /></template>
              诊断
            </a-button>
          </div>
        </div>
      </header>

      <main class="page-shell">
        <section class="preflight-card" aria-labelledby="preflight-title">
          <h1 id="preflight-title" class="sr-only">Device Voice Path 语音链路演示流程</h1>

          <article class="preflight-step identity-step">
            <header class="step-heading">
              <span>01</span><strong>设备身份</strong>
            </header>
            <div class="preflight-identity-grid">
              <label>
                <span>Device ID</span>
                <input
                  v-model="identityDraft.device_id"
                  maxlength="128"
                  autocomplete="off"
                  spellcheck="false"
                  placeholder="device-001"
                  :disabled="!config || identityLocked"
                />
              </label>
              <label>
                <span>Product ID</span>
                <input
                  v-model="identityDraft.product_id"
                  maxlength="128"
                  autocomplete="off"
                  spellcheck="false"
                  placeholder="browser-device"
                  :disabled="!config || identityLocked"
                />
              </label>
              <label>
                <span>Agent ID</span>
                <input
                  v-model="identityDraft.agent_id"
                  maxlength="128"
                  autocomplete="off"
                  spellcheck="false"
                  placeholder="phoneclaw"
                  :disabled="!config || identityLocked"
                />
              </label>
            </div>
          </article>

          <article class="preflight-step identity-policy-step">
            <header class="step-heading">
              <span>02</span><strong>身份策略</strong>
              <i class="step-state" :class="{ mode: sessionUsesASROnly, policy: !sessionUsesASROnly }">
                {{ sessionUsesASROnly ? (identityLocked ? 'ASR-only 已锁定' : '非声纹') : '声纹模式' }}
              </i>
            </header>
            <div class="identity-mode-switch" :class="{ 'is-asr-only': voiceprintMode === 'asr_only' }" aria-label="身份识别策略">
              <span :class="{ selected: voiceprintMode === 'voiceprint' }">声纹识别</span>
              <button
                type="button"
                class="identity-mode-switch-control"
                role="switch"
                :aria-checked="voiceprintMode === 'voiceprint'"
                :disabled="identityLocked || voiceEnrollmentBusy"
                aria-label="切换声纹识别与非声纹模式"
                @click="voiceprintMode = voiceprintMode === 'voiceprint' ? 'asr_only' : 'voiceprint'"
              />
              <span :class="{ selected: voiceprintMode === 'asr_only' }">非声纹</span>
            </div>
            <p class="identity-mode-hint">
              {{ identityLocked ? '身份策略已随本次设备连接锁定；断开设备后才可切换。' : '连接建立后不可变更。' }}
            </p>
            <p v-if="sessionUsesASROnly" class="identity-policy-summary">本次连接将按 ASR-only 准入；不需要录入声纹，群聊伴听不会开启。</p>
          </article>

          <article class="preflight-step connection-step" :class="`connection-${connection}`">
            <header class="step-heading">
              <span>03</span><strong>连接设备</strong>
            </header>
            <a-button
              type="primary"
              class="preflight-connect-button"
              :loading="actionBusy || connection === 'connecting'"
              :disabled="voiceEnrollmentBusy"
              @click="toggleConnection"
            >
              <template #icon><icon-poweroff /></template>
              {{ connection === 'online' ? '断开设备' : '连接设备' }}
            </a-button>
            <div class="preflight-connection-state" role="status" aria-live="polite">
              <span class="connection-beacon"></span>
              <strong>{{ connectionCopy.label }}</strong>
            </div>
            <button type="button" class="sound-toggle" @click="enableSound">
              <icon-sound /> {{ soundReady ? '声音已启用' : '启用声音' }}
            </button>
          </article>

          <article class="preflight-step voiceprint-step" :class="{ 'is-skipped': sessionUsesASROnly }" :aria-disabled="sessionUsesASROnly">
            <header class="step-heading">
              <span>04</span><strong>声纹档案</strong>
              <i class="step-state" :class="{ ready: voiceRegistered && !sessionUsesASROnly, busy: voiceEnrollmentBusy, mode: sessionUsesASROnly }">
                {{ sessionUsesASROnly ? '本次跳过' : voiceRegistered ? '已录入' : voiceprintCapturePhase === 'recording' ? '录音中' : voiceEnrollmentBusy ? '等待录音' : connection === 'online' ? '待录入' : '等待连接' }}
              </i>
            </header>
            <div class="voiceprint-fields">
              <label class="owner-field">
                <span>主人名称</span>
                <input v-model="voiceOwnerLabel" maxlength="128" :disabled="sessionUsesASROnly || connection !== 'online' || voiceEnrollmentBusy || voiceRegistered" placeholder="主人" />
              </label>
              <div class="threshold-field">
                <div><span>主人判定阈值</span><strong>{{ voiceThreshold.toFixed(2) }}</strong></div>
                <a-slider
                  :model-value="voiceThreshold"
                  :min="0"
                  :max="1"
                  :step="0.01"
                  :disabled="sessionUsesASROnly || connection !== 'online' || voiceEnrollmentBusy || voiceRegistered"
                  @change="updateVoiceThreshold"
                />
              </div>
            </div>
            <div class="voiceprint-enrollment" :class="{ 'with-script': !voiceRegistered || voiceEnrollmentBusy }">
              <p v-if="!voiceRegistered || voiceEnrollmentBusy" class="voiceprint-script" aria-label="声纹录入朗读提示">
                <span>{{ voiceprintCapturePhase === 'recording' ? '请朗读，完成后点击结束' : '录入时请朗读' }}</span>
                <q>你好，我是当前设备的主人。今天我正在录入设备声纹，请记住我的声音，以后只响应我的语音指令。</q>
              </p>
              <div class="voiceprint-actions compact-actions">
                <a-button
                  v-if="!voiceRegistered"
                  type="primary"
                  :loading="voiceEnrollmentBusy && voiceprintCapturePhase !== 'recording'"
                  :disabled="sessionUsesASROnly || connection !== 'online' || (voiceEnrollmentBusy && voiceprintCapturePhase !== 'recording')"
                  @click="handleVoiceEnrollmentAction"
                >
                  <template #icon><icon-stop v-if="voiceprintCapturePhase === 'recording'" /><icon-voice v-else /></template>
                  {{ voiceprintCapturePhase === 'recording' ? '结束并提交' : voiceEnrollmentBusy ? '等待录音开始' : '录制声纹' }}
                </a-button>
                <template v-else>
                  <a-button :disabled="sessionUsesASROnly || voiceEnrollmentBusy || connection !== 'online'" @click="rerecordVoiceProfile">
                    <template #icon><icon-refresh /></template>重录
                  </a-button>
                  <a-button status="danger" :disabled="sessionUsesASROnly || voiceEnrollmentBusy || connection !== 'online'" @click="removeVoiceProfile(true)">
                    <template #icon><icon-delete /></template>解绑
                  </a-button>
                </template>
              </div>
            </div>
          </article>

          <article class="preflight-step voice-step">
            <header class="step-heading">
              <span>05</span><strong>回复音色</strong>
              <button
                type="button"
                class="tts-voice-refresh"
                :disabled="connection !== 'online' || agentStatus !== 'ready' || ttsVoiceLoading || ttsVoiceSaving"
                title="刷新音色目录"
                @click="refreshTTSVoices(false, true)"
              >
                <icon-refresh :spin="ttsVoiceLoading" />
              </button>
            </header>
            <select
              class="tts-voice-select"
              :value="effectiveTTSVoiceID"
              :disabled="connection !== 'online' || ttsVoiceLoading || ttsVoiceSaving || !ttsVoiceCatalog"
              aria-label="选择当前设备会话的 TTS 音色"
              @change="updateTTSVoice"
            >
              <option value="">跟随设备配置</option>
              <option
                v-if="effectiveTTSVoiceID && !selectedTTSVoice"
                :value="effectiveTTSVoiceID"
                disabled
              >{{ selectedTTSVoiceID ? `已失效音色（${selectedTTSVoiceID}）` : publishedCharacterVoiceLabel || effectiveTTSVoiceID }}</option>
              <option
                v-for="voice in ttsVoiceCatalog?.voices || []"
                :key="voice.id"
                :value="voice.id"
                :disabled="!voice.available"
                :title="voice.description || voice.unavailable_reason"
              >{{ ttsVoiceOptionLabel(voice) }}{{ voice.available ? '' : ' · 不可用' }}</option>
            </select>
            <span class="voice-selection-state">{{ ttsVoiceSaving ? '正在切换…' : ttsVoiceSummary }}</span>
          </article>
        </section>

        <details class="secondary-controls">
          <summary>设备辅助控制</summary>
          <div class="secondary-control-grid">
            <div class="inline-device-control">
              <div class="control-label"><span><icon-sound /> 扬声器音量</span><strong>{{ deviceState.volume }}%</strong></div>
              <a-slider :model-value="deviceState.volume" :disabled="connection !== 'online'" @change="updateVolume" />
            </div>
            <div v-if="!hasPublishedCharacter3D" class="inline-device-control">
              <div class="control-label"><span><icon-settings /> 屏幕表情</span><strong>{{ deviceState.expression }}</strong></div>
              <div class="expression-grid">
                <button
                  v-for="item in expressionOptions"
                  :key="item.key"
                  :class="{ selected: deviceState.expression === item.key }"
                  :disabled="connection !== 'online'"
                  :title="`切换为${item.label}表情`"
                  :aria-label="`切换为${item.label}表情`"
                  @click="selectExpression(item.key)"
                >{{ item.face }}</button>
              </div>
            </div>
            <button class="stop-playback compact-stop" :disabled="!['loading', 'playing'].includes(deviceState.playback)" @click="runtime.stopPlayback()">
              <icon-stop /> 停止设备播放
            </button>
          </div>
        </details>

        <section class="live-demo-grid" aria-labelledby="current-turn-title">
          <article class="surface-card current-turn-card">
            <header class="current-turn-header">
              <div class="step-heading">
                <span>06</span>
                <h2 id="current-turn-title">当前轮</h2>
              </div>
              <div class="turn-header-actions">
                <span class="turn-group-tag" :class="`is-${groupModeTag.tone}`" :title="groupModeTag.detail">
                  {{ groupModeTag.label }}
                </span>
                <div class="turn-header-state" role="status" aria-live="polite" :title="currentTurnStageCopy">
                  <span class="live-dot" :class="{ active: listening || turnPhase !== 'idle' }"></span>
                  <strong>{{ currentTurnStageCopy }}</strong>
                </div>
              </div>
            </header>

            <nav class="turn-route" aria-label="当前轮语音链路">
              <button
                v-for="(stage, index) in linkStages"
                :key="stage.label"
                type="button"
                class="turn-route-stage"
                :class="[`is-${stage.state}`, { 'is-last': index === linkStages.length - 1 }]"
                :title="stage.detail"
                @click="openDiagnostics(stage.label === 'Speech Identity' ? 'identity' : stage.label === 'Agent Runtime' || stage.label === 'LLM / Tools' ? 'model' : 'events')"
              >
                <span>{{ stage.label }}</span>
              </button>
            </nav>

            <div class="current-turn-content">
              <section class="turn-input-block">
                <span class="turn-block-label">{{ latestParticipantObservation ? "主人当前轮" : "本轮发言" }}</span>
                <strong>{{ currentTranscript }}</strong>
                <div class="turn-evidence-chips" aria-label="本轮关键证据">
                  <button type="button" class="turn-identity-chip" :class="`is-${identityPresentation.tone}`" :title="identityPresentation.detail" @click="openDiagnostics('identity')">
                    <span>身份</span>
                    <b>{{ identitySummary }}</b>
                    <small v-if="identityScore !== '—'">声纹 {{ identityScore }}</small>
                  </button>
                  <button type="button" :title="currentTurn.run ? `运行标识：${latestRunID}` : '本轮尚未创建回复'" @click="openDiagnostics('model')">
                    <span>回复状态</span>
                    <b>{{ replyStatusLabel }}</b>
                  </button>
                  <button v-if="currentTurn.stage === 'group_recorded'" type="button" @click="openDiagnostics('group')">
                    <span>群聊观察</span>
                    <b>已发送 Agent</b>
                    <small>不创建回复 Run</small>
                  </button>
                  <button
                    v-if="latestParticipantObservation"
                    type="button"
                    class="turn-group-observation-chip"
                    :title="`最新${latestParticipantObservationLabel}：${latestParticipantObservation.input?.text || '—'}`"
                    @click="openDiagnostics('group')"
                  >
                    <span>群聊片段</span>
                    <b>{{ latestParticipantObservationLabel }}已记录</b>
                    <small>{{ latestParticipantObservation.input?.text }}</small>
                  </button>
                  <button v-if="currentTurn.tool" type="button" @click="openDiagnostics('events')">
                    <span>Tool</span>
                    <b>{{ currentTurn.tool.name }}</b>
                    <small>{{ currentTurn.tool.status }}</small>
                  </button>
                </div>
              </section>

              <section class="turn-reply-block">
                <span class="turn-block-label">Agent 当前回复</span>
                <p aria-live="polite">{{ currentReplyCopy }}</p>
              </section>
            </div>

            <div class="turn-mic-bar">
              <div class="duplex-mode-control" aria-label="TTS 播报期间的收音模式">
                <div class="duplex-mode-heading">
                  <span>收音模式</span>
                  <button
                    type="button"
                    class="duplex-mode-switch"
                    :class="{ 'is-full-duplex': duplexMode === 'full_duplex' }"
                    role="switch"
                    :aria-checked="duplexMode === 'full_duplex'"
                    :aria-label="duplexMode === 'full_duplex' ? '当前为双工收音，切换为单工收音' : '当前为单工收音，切换为双工收音'"
                    :disabled="duplexModeLocked"
                    @click="setDuplexMode(duplexMode === 'full_duplex' ? 'half_duplex' : 'full_duplex')"
                  >
                    <span :class="{ selected: duplexMode === 'full_duplex' }">双工</span>
                    <span class="duplex-mode-track" aria-hidden="true"></span>
                    <span :class="{ selected: duplexMode === 'half_duplex' }">单工</span>
                  </button>
                </div>
                <small>{{ duplexHint }}</small>
              </div>
              <button
                class="mic-button"
                :class="{ active: listening }"
                :disabled="connection !== 'online' || micBusy || voiceEnrollmentBusy || (!listening && agentStatus !== 'ready')"
                :aria-label="listening ? '结束连续对话' : '开始连续对话'"
                @click="toggleListening"
              >
                <icon-loading v-if="micBusy" spin />
                <icon-stop v-else-if="listening" />
                <icon-voice v-else />
              </button>
              <div class="turn-mic-copy">
                <div>
                  <div class="turn-mic-status">
                    <span class="live-dot" :class="{ active: listening }"></span>
                    <strong>{{ micBusy ? '正在切换麦克风' : listening ? captureMutedByPlayback ? 'TTS 播报中，收音已暂停' : '连续对话中' : '开始连续对话' }}</strong>
                  </div>
                  <span>{{ listening ? duplexHint : connection !== 'online' ? '连接设备后即可开始连续对话' : agentStatus !== 'ready' ? '等待 Agent Runtime 就绪' : '一次开启，连续演示语音链路' }}</span>
                </div>
              </div>
            </div>
          </article>

          <aside class="compact-twin-wrap" aria-label="语音状态孪生">
            <DeviceTwinStage
              compact
              :state="twinPresentation"
              title="语音状态"
              :character="publishedCharacter ? { name: publishedCharacter.name, designID: publishedCharacter.design_id, viewerURL: publishedCharacterViewerURL } : undefined"
              :character-refreshing="publishedCharacterLoading"
              @refresh-character="refreshPublishedCharacter(false)"
            />
            <button
              v-if="connection === 'online'"
              type="button"
              class="chat-history-trigger"
              :class="{ 'has-character': hasPublishedCharacter3D }"
              :aria-expanded="chatHistoryExpanded"
              aria-controls="device-chat-history"
              @click="openChatHistory"
            >
              <span class="chat-history-live-dot" :class="{ active: chatHistoryThinking }"></span>
              <span>历史对话</span>
            </button>
            <section
              v-if="chatHistoryExpanded"
              class="chat-history-dock"
              role="dialog"
              aria-modal="false"
              aria-label="设备聊天历史"
            >
              <header class="chat-history-dock-header">
                <div class="chat-history-dock-title">
                  <span class="chat-history-live-dot" :class="{ active: chatHistoryThinking }"></span>
                  <span><strong>历史对话</strong><small>向上滚动可继续加载更早消息</small></span>
                </div>
                <div class="chat-history-dock-actions">
                  <button
                    type="button"
                    :disabled="chatHistoryLoading"
                    title="刷新聊天历史"
                    aria-label="刷新聊天历史"
                    @click="refreshChatHistory(false)"
                  ><icon-refresh :spin="chatHistoryLoading" /></button>
                  <button
                    type="button"
                    class="chat-history-close-button"
                    aria-label="关闭历史对话"
                    @click="chatHistoryExpanded = false"
                  >关闭</button>
                </div>
              </header>
              <div
                id="device-chat-history"
                ref="chatHistoryScroller"
                class="chat-history-dock-content"
                @scroll.passive="handleChatHistoryScroll"
              >
                <p v-if="chatHistoryLoading && chatHistoryPanelMessages.length === 0" class="chat-history-placeholder">正在读取已保存的对话…</p>
                <p v-else-if="chatHistoryError" class="chat-history-placeholder is-error">{{ chatHistoryError }}</p>
                <p v-else-if="chatHistoryPanelMessages.length === 0 && !chatHistoryThinking" class="chat-history-placeholder">连接后说一句话，已保存的对话会显示在这里。</p>
                <div v-else class="chat-history-message-list">
                  <p v-if="chatHistoryLoadingMore" class="chat-history-loading-more"><icon-loading spin /> 正在加载更早消息…</p>
                  <article
                    v-for="message in chatHistoryPanelMessages"
                    :key="message.id"
                    class="chat-history-message"
                    :class="`is-${message.role}`"
                  >
                    <span class="chat-history-message-meta">
                      {{ message.role === 'user' ? '你' : message.role === 'assistant' ? chatHistoryCompanionName : message.role === 'intercepted' ? '设备上行' : '系统' }} · {{ formatHistoryTime(message.at) }}
                      <b v-if="message.intercepted" class="chat-history-intercepted-badge">声纹拦截</b>
                    </span>
                    <p>{{ message.text }}</p>
                  </article>
                  <article v-if="chatHistoryThinking" class="chat-history-message is-thinking">
                    <span class="chat-history-message-meta">{{ chatHistoryCompanionName }}</span>
                    <p><i></i><i></i><i></i> 正在思考…</p>
                  </article>
                </div>
              </div>
            </section>
            <div v-if="!hasPublishedCharacter3D" class="twin-expression-quick" aria-label="数字孪生表情快捷控制">
              <span>表情</span>
              <button
                v-for="item in expressionOptions"
                :key="item.key"
                type="button"
                :class="{ selected: deviceState.expression === item.key }"
                :disabled="connection !== 'online'"
                :title="`切换为${item.label}表情`"
                :aria-label="`切换为${item.label}表情`"
                @click="selectExpression(item.key)"
              >{{ item.face }}</button>
            </div>
          </aside>
        </section>
      </main>

      <div class="mobile-command-bar">
        <button class="mobile-link-state" :disabled="voiceEnrollmentBusy" @click="toggleConnection">
          <span class="status-dot" :class="{ online: connection === 'online' }"></span>
          {{ connection === 'online' ? '断开设备' : '连接设备' }}
        </button>
        <button
          class="mobile-mic"
          :class="{ active: listening }"
          :disabled="connection !== 'online' || micBusy || voiceEnrollmentBusy || (!listening && agentStatus !== 'ready')"
          :aria-label="micBusy ? '正在切换麦克风' : listening ? '停止连续对话' : '开始连续对话'"
          @click="toggleListening"
        >
          <icon-loading v-if="micBusy" spin /><icon-stop v-else-if="listening" /><icon-voice v-else />
        </button>
        <button class="mobile-diagnostics" @click="openDiagnostics()"><icon-code /> 诊断</button>
      </div>

      <a-drawer v-model:visible="diagnosticsOpen" :width="720" :footer="false" unmount-on-close class="diagnostics-drawer">
        <template #title>
          <div class="drawer-title">
            <span class="drawer-mark"><icon-code /></span>
            <div><strong>链路诊断</strong><small>Device Gateway protocol inspector</small></div>
            <a-button size="small" class="drawer-deep-link" @click.stop="openAgentConsole">
              <template #icon><icon-common /></template>深度调试
            </a-button>
          </div>
        </template>
        <a-tabs v-model:active-key="diagnosticsTab">
          <a-tab-pane key="history" title="聊天历史">
            <div v-if="chatHistoryLoading && chatHistoryMessages.length === 0" class="drawer-empty">正在读取 Agent 已保存的聊天历史。</div>
            <div v-else-if="chatHistoryError" class="drawer-empty">{{ chatHistoryError }}</div>
            <div v-else-if="chatHistoryMessages.length === 0" class="drawer-empty">完成一轮对话后，已保存的历史会显示在这里。</div>
            <div v-else class="message-list diagnostic-history">
              <div
                v-for="message in chatHistoryMessages"
                :key="message.id"
                class="message-row"
                :class="message.role === 'user' || message.role === 'intercepted' ? 'is-device' : message.role === 'assistant' ? 'is-agent' : 'is-system'"
              >
                <div class="message-avatar">{{ message.role === 'user' ? 'YOU' : message.role === 'intercepted' ? 'UP' : message.role === 'assistant' ? 'AI' : 'SYS' }}</div>
                <div class="message-bubble">
                  <span class="message-meta">{{ formatHistoryTime(message.at) }} · {{ message.role === 'user' ? '你' : message.role === 'intercepted' ? '设备上行（声纹拦截）' : message.role === 'assistant' ? chatHistoryCompanionName : '系统' }}</span>
                  <p class="message-text">{{ message.text }}</p>
                </div>
              </div>
            </div>
          </a-tab-pane>
          <a-tab-pane key="events" title="事件流">
            <div v-if="events.length === 0" class="drawer-empty">连接设备后，协议事件会实时出现在这里。</div>
            <div v-else class="event-stream">
              <div v-for="event in events" :key="event.id" class="event-item" :class="`tone-${event.tone}`">
                <span class="event-direction">{{ event.direction === 'up' ? 'UP' : event.direction === 'down' ? 'DOWN' : 'LOCAL' }}</span>
                <div><strong>{{ event.title }}</strong><p>{{ event.detail || event.type }}</p><time>{{ formatTime(event.at) }}</time></div>
              </div>
            </div>
          </a-tab-pane>
          <a-tab-pane key="identity" title="身份声纹">
            <div class="diagnostic-metric-grid">
              <section><span>本轮转写</span><strong>{{ currentTranscript }}</strong></section>
              <section><span>身份判定</span><strong>{{ identitySummary }}</strong></section>
              <section><span>主人分数</span><strong>{{ identityScore }}</strong></section>
              <section><span>生效阈值</span><strong>{{ rawNumber(lastASREvent, 'effective_threshold') > 0 ? rawNumber(lastASREvent, 'effective_threshold').toFixed(2) : voiceThreshold.toFixed(2) }}</strong></section>
              <section><span>判定模式</span><strong>{{ rawText(lastASREvent, 'identity_mode') || '—' }}</strong></section>
              <section><span>文本质量</span><strong>{{ rawText(lastASREvent, 'quality_status') || '—' }}</strong></section>
            </div>
            <div class="drawer-section-card">
              <div><span>设备声纹档案</span><strong>{{ voiceRegistered ? voiceProfile?.owner_label || '主人' : '未录入' }}</strong></div>
              <p>声纹按 Device ID 归 Agent 管理；浏览器仅采集本次授权音频，不持有 provider voiceprint ID。</p>
              <button type="button" @click="diagnosticsOpen = false">返回主页面管理声纹</button>
            </div>
          </a-tab-pane>
          <a-tab-pane key="group" title="群聊">
            <div class="whitebox-bridge-card">
              <span class="bridge-state">GATEWAY SESSION · READ-ONLY</span>
              <h3>群聊状态机</h3>
              <p>真实显示当前 Gateway Session 的候选参与者、PRE_OPEN / OPEN 状态与 Agent Cue；页面不直接改变群聊状态。</p>
              <div class="bridge-feature-list">
                <span>当前状态 <b>{{ groupModeState }}</b></span>
                <span>自动检测 <b>{{ groupAutomaticEnabled ? '已授权' : '未授权' }}</b></span>
                <span>最近候选 <b>{{ groupCandidateText }}</b></span>
                <span>主人阈值 <b>{{ groupCandidateThreshold }}</b></span>
                <span>最近 Cue <b>{{ groupCueAction }} · {{ groupCueReason }}</b></span>
                <span>命中唤醒词 <b>{{ groupCueWakeWord }}</b></span>
                <span>可用唤醒词 <b>{{ groupCueWakeWords }}</b></span>
                <span>申请发言 <b :class="{ 'request-pending': groupRequestActive }">{{ groupRequestStatusCopy }}</b></span>
                <span v-if="groupRequestReason">申请原因 <b>{{ groupRequestReason }}</b></span>
                <span v-if="groupRequestExpiresAt">申请截止 <b>{{ groupRequestExpiryCopy }}</b></span>
              </div>
              <div class="truth-note">
                <strong>同会话原则</strong>
                <p v-if="sessionUsesASROnly">ASR-only 未校验主人或参与者身份，本会话已关闭群聊伴听和参与者语音采集；普通一对一对话仍可正常使用。</p>
                <p v-else-if="groupCueAction === 'IGNORE' && groupCueReason === 'no_wake_word'">最近主人发言未命中唤醒词，已记入群聊上下文但不会创建回复 Run。请使用上方“可用唤醒词”中的任一名称后再提出问题。</p>
                <p v-else-if="groupModeState === 'PRE_OPEN'">Gateway 已向 Agent 发送参与者候选，等待 Agent 决定是否开启伴听。</p>
                <p v-else-if="groupModeState === 'OPEN'">伴听已由 Agent 确认开启；后续参与者语音会作为 GroupObservation 上报，而不是普通对话 Turn。</p>
                <p v-else>自动检测优先跟随 consumer-service；dev H5 演示在设备策略或该字段缺失时暂时默认开启。consumer-service 明确关闭时仍保持关闭。</p>
                <p v-if="groupRequestActive">💡 小土豆正在申请发言，H5 已亮起机器人头顶灯泡并播放本地“滴”提示。主人可说“{{ groupCueWakeWords === '—' ? '小土豆' : groupCueWakeWords.split('、')[0] }}，你说吧”允许，或说“{{ groupCueWakeWords === '—' ? '小土豆' : groupCueWakeWords.split('、')[0] }}，不用了”拒绝。</p>
                <p v-else-if="groupRequestStatus">最近一次申请状态为“{{ groupRequestStatusCopy }}”。该状态由 Agent 事件投射，页面不会自行伪造或创建回复 Run。</p>
                <p v-else>Agent 尚未发现需要申请发言的可信参与者开放式问题；普通群聊内容仍只会记录，不会主动打断对话。</p>
              </div>
              <a-button type="primary" @click="openAgentConsole"><template #icon><icon-common /></template>在 Agent 原始白盒中查看</a-button>
            </div>
          </a-tab-pane>
          <a-tab-pane key="model" title="模型请求">
            <div class="whitebox-bridge-card">
              <span class="bridge-state">RUN CORRELATION</span>
              <h3>发送给模型的详情</h3>
              <p>保留 Quick / Main 多 lane、attempt、Route Key、messages、tools、context snapshot 和规范化原始请求。</p>
              <div class="run-focus">
                <span>当前 Run</span><strong>{{ latestRunID }}</strong>
              </div>
              <div v-if="events.filter((event) => ['agent_delta', 'agent_reply', 'quick_decision', 'tool_request', 'action_state'].includes(event.type)).length" class="event-stream compact-stream">
                <div v-for="event in events.filter((item) => ['agent_delta', 'agent_reply', 'quick_decision', 'tool_request', 'action_state'].includes(item.type)).slice(0, 8)" :key="event.id" class="event-item" :class="`tone-${event.tone}`">
                  <span class="event-direction">{{ event.type === 'tool_request' ? 'TOOL' : 'AGENT' }}</span>
                  <div><strong>{{ event.title }}</strong><p>{{ event.detail }}</p><time>{{ formatTime(event.at) }}</time></div>
                </div>
              </div>
              <div v-else class="drawer-empty slim">完成一轮真实对话后，这里会先出现 Runtime lane 与工具证据。</div>
              <a-button @click="openAgentConsole"><template #icon><icon-common /></template>打开完整模型请求详情</a-button>
            </div>
          </a-tab-pane>
          <a-tab-pane key="protocol" title="协议状态">
            <div class="protocol-summary">
              <section><span>Transport</span><strong>AIUI WebSocket</strong><small>{{ connection === 'online' ? 'connected' : connection }}</small></section>
              <section><span>Audio uplink</span><strong>Continuous PCM</strong><small>{{ duplexProtocolDetail }}</small></section>
              <section><span>Device capability</span><strong>MCP 2024-11-05</strong><small>{{ catalogCount || config?.capabilities.length || 0 }} tools advertised</small></section>
              <section><span>TTS delivery</span><strong>{{ ttsDeliveryLabel }}</strong><small>{{ playbackCopy }}</small></section>
            </div>
            <div class="truth-note">
              <strong>语义说明</strong>
              <p>浏览器持续上行 PCM，Agent 的 utterance_committed 是每轮结束依据；播放状态会回传 Gateway，用于对齐“停一下”的打断窗口。</p>
            </div>
          </a-tab-pane>
          <a-tab-pane key="raw" title="原始数据">
            <pre class="raw-state">{{ JSON.stringify({ bootstrap: config ? { ...config, ...displayIdentity } : config, active_identity: activeIdentity, runtime: status, gateway_session_id: gatewaySessionID, console_session_id: consoleSessionID, group_mode: { state: groupModeState, automatic_enabled: groupAutomaticEnabled, latest_candidate: groupCandidateText }, device: deviceState, capture_phase: capturePhase, duplex_mode: duplexMode, turn_phase: turnPhase, tts_voice_catalog: ttsVoiceCatalog, selected_tts_voice_id: selectedTTSVoiceID, voice_profile: voiceProfile, voice_enrollment: voiceEnrollment, chat_history: { current_session_id: chatHistoryCurrentSessionID, active_session_id: chatHistoryActiveSessionID, loaded_session_ids: chatHistoryLoadedSessionIDs, sessions: chatHistorySessions, messages: chatHistoryMessages, error: chatHistoryError }, last_tts_url: lastTTSURL, recent_events: events.slice(0, 24) }, null, 2) }}</pre>
          </a-tab-pane>
        </a-tabs>
      </a-drawer>
    </div>
  </a-config-provider>
</template>
