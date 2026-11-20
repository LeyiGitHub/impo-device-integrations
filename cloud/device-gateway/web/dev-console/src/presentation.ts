import type { ProtocolEvent } from "./gateway";

export const TWIN_PHASES = ["idle", "listening", "thinking", "acting", "speaking", "error"] as const;
export type TwinPhase = typeof TWIN_PHASES[number];

export const TWIN_ACTION_STATUSES = ["idle", "queued", "executing", "completed", "failed"] as const;
export type TwinActionStatus = typeof TWIN_ACTION_STATUSES[number];

export interface TwinJoints {
  head: number;
  leftRoll: number;
  leftPitch: number;
  rightRoll: number;
  rightPitch: number;
  body: number;
}

export type TwinJointName = keyof TwinJoints;

export interface TwinActionPresentation {
  id: string;
  label: string;
  status: TwinActionStatus;
  sequence: number;
}

export interface TwinEvidence {
  source: string;
  confirmed: boolean;
  at: number;
  detail: string;
}

export interface TwinPresentationState {
  phase: TwinPhase;
  emotion: string;
  gesture: string;
  bodyTrack: boolean;
  bodyCount: number;
  micMuted: boolean;
	requestToSpeak: boolean;
  joints: TwinJoints;
  action: TwinActionPresentation;
  evidence: TwinEvidence;
}

export interface TwinLifecyclePatch {
  phase?: TwinPhase;
  connection?: "offline" | "connecting" | "online" | "error" | string;
  capturePhase?: "idle" | "starting" | "streaming" | "stopping" | string;
  turnPhase?: "idle" | "listening" | "thinking" | "acting" | "speaking" | "interrupted" | string;
  playback?: "idle" | "loading" | "playing" | "completed" | "stopped" | "failed" | string;
  listening?: boolean;
  thinking?: boolean;
  acting?: boolean;
  speaking?: boolean;
  error?: boolean | string | null;
  emotion?: string;
  gesture?: string;
  bodyTrack?: boolean;
  bodyCount?: number;
  micMuted?: boolean;
	requestToSpeak?: boolean;
  joints?: Partial<TwinJoints>;
  action?: Partial<TwinActionPresentation> | null;
  source?: string;
  confirmed?: boolean;
  at?: number;
  detail?: string;
}

export type TwinPresentationInput =
  | { kind: "protocol-event"; event: ProtocolEvent }
  | { kind: "recent-event"; event: unknown }
  | { kind: "reported-status"; status: Record<string, unknown> | null | undefined; source?: string; at?: number }
  | { kind: "lifecycle"; patch: TwinLifecyclePatch };

export type TwinPresentationOverrides = Partial<Omit<TwinPresentationState, "joints" | "action" | "evidence">> & {
  joints?: Partial<TwinJoints>;
  action?: Partial<TwinActionPresentation>;
  evidence?: Partial<TwinEvidence>;
};

const neutralJoints: TwinJoints = {
  head: 0,
  leftRoll: 0,
  leftPitch: 0,
  rightRoll: 0,
  rightPitch: 0,
  body: 0
};

const jointRanges: Record<TwinJointName, readonly [number, number]> = {
  head: [-15, 15],
  leftRoll: [0, 30],
  leftPitch: [0, 180],
  rightRoll: [0, 30],
  rightPitch: [0, 180],
  body: [-90, 90]
};

const jointNamesByID: Record<number, TwinJointName> = {
  1: "head",
  2: "leftRoll",
  3: "leftPitch",
  4: "rightRoll",
  5: "rightPitch",
  6: "body"
};

const phaseValues = new Set<string>(TWIN_PHASES);

export function createInitialTwinPresentation(overrides: TwinPresentationOverrides = {}): TwinPresentationState {
  const base: TwinPresentationState = {
    phase: "idle",
    emotion: "neutral",
    gesture: "NONE",
    bodyTrack: false,
    bodyCount: 0,
    micMuted: false,
	requestToSpeak: false,
    joints: { ...neutralJoints },
    action: { id: "", label: "等待设备动作", status: "idle", sequence: 0 },
    evidence: { source: "等待设备证据", confirmed: false, at: 0, detail: "尚未收到状态或事件" }
  };
  return {
    ...base,
    ...overrides,
    joints: clampJoints({ ...base.joints, ...overrides.joints }),
    action: { ...base.action, ...overrides.action },
    evidence: { ...base.evidence, ...overrides.evidence }
  };
}

export const initialTwinPresentationState = createInitialTwinPresentation();

/**
 * Projects transport, Device Twin and page lifecycle input into a presentation-only state.
 * It never mutates the previous state and never reads the clock, so it is safe to replay.
 */
export function reduceTwinPresentation(
  state: TwinPresentationState,
  input: TwinPresentationInput
): TwinPresentationState {
  switch (input.kind) {
    case "protocol-event":
      return reduceProtocolEvent(state, input.event);
    case "recent-event":
      return reduceRecentEvent(state, input.event);
    case "reported-status":
      return reduceReportedStatus(state, input.status, input.source, input.at);
    case "lifecycle":
      return reduceLifecycle(state, input.patch);
  }
}

export function reduceTwinPresentationMany(
  state: TwinPresentationState,
  inputs: readonly TwinPresentationInput[]
): TwinPresentationState {
  return inputs.reduce(reduceTwinPresentation, state);
}

function reduceProtocolEvent(state: TwinPresentationState, event: ProtocolEvent): TwinPresentationState {
  const type = event.type.trim().toLowerCase();
  const raw = event.raw;
  const method = deepText(raw, ["method"]);
  const tool = deepText(raw, ["tool_name", "tool", "name"]);
  const isToolCall = method.toLowerCase().includes("tools/call") || type === "tool_request";
  const rawActionID = deepText(raw, ["action_id", "call_id", "command_id"]);
  const isCorrelatedActionState = type === "action_state" && state.action.status !== "idle"
    && (!rawActionID || !state.action.id || rawActionID === state.action.id);
  const isMotionEvent = tool.toLowerCase() === "build_action_sequence" && isToolCall
    || type.startsWith("device_action_")
    || type.includes("mcp_action_result")
    || hasDeepKey(raw, ["joint_id"])
    || isCorrelatedActionState;
  const rawStatus = deepText(raw, ["status", "state", "action_status", "execution_state"]);
  let actionStatus = isMotionEvent ? normalizeActionStatus(rawStatus) : "idle";

  if (type === "tool_request" && isMotionEvent) actionStatus = "queued";
  if (type === "device_action_queued") actionStatus = "queued";
  if (type === "mcp" && isToolCall && isMotionEvent && actionStatus === "idle") actionStatus = "executing";
  if (type === "device_action_result" || type.includes("mcp_action_result")) {
    // A joint ACK confirms that one actuator step ran; it does not prove that
    // the entire queued sequence has finished.
    actionStatus = hasFailureEvidence(raw) ? "failed" : "executing";
  }
  if (["device_action_complete", "device_action_completed"].includes(type)) {
    actionStatus = hasFailureEvidence(raw) ? "failed" : "completed";
  }
  if (type === "mcp_ack" && isMotionEvent) {
    actionStatus = hasDeepKey(raw, ["error"])
      ? "failed"
      : actionStatus === "queued" || actionStatus === "executing" ? actionStatus : "completed";
  }

  const actionChanges = actionStatus === "idle" ? undefined : {
    id: deepText(raw, ["action_id", "call_id", "command_id", "id"]) || state.action.id,
    label: tool || event.title || state.action.label,
    status: actionStatus,
    sequence: deepNumber(raw, ["sequence", "action_index"]) ?? state.action.sequence
  } satisfies Partial<TwinActionPresentation>;
  const actionCancelled = type === "device_action_cancelled" || type === "device_action_cancel";

  const emotion = protocolEmotion(event);
  const gesture = deepText(raw, ["gesture"]);
  const bodyTrack = deepBoolean(raw, ["body_track", "bodyTrack"]);
  const bodyCount = deepNumber(raw, ["body_count", "bodyCount"]);
  const micMuted = deepBoolean(raw, ["mic_mute", "mic_muted", "micMuted"]);
  const joints = deriveJointPatch(raw);
  const phase = protocolPhase(state.phase, event, actionStatus);
	const requestStatus = type === "group_cue" ? deepText(raw, ["request_status"]) : "";
	const requestToSpeak = type === "group_cue" && requestStatus
		? requestStatus === "PENDING"
		: undefined;
  const explicitConfirmation = deepBoolean(raw, ["confirmed", "device_confirmed", "evidence_confirmed"]);
  const confirmedTypes = new Set([
    "connected", "started", "device_state", "device_status", "mcp_ack",
    "playback_complete", "playback_error", "action_state", "device_action_cancelled", "error", "agent_error"
  ]);
  const confirmed = explicitConfirmation
    ?? (confirmedTypes.has(type) || actionStatus === "completed" || actionStatus === "failed");
  const declaredSource = deepText(raw, ["source"]);
  const evidenceSource = type.startsWith("event_")
    ? `Device Twin mirror · ${event.type}`
    : declaredSource
      ? `${declaredSource} · ${event.type}`
      : `Protocol · ${event.type}`;

  return applyPatch(state, {
    phase,
    emotion: emotion || undefined,
    gesture: gesture || undefined,
    bodyTrack,
    bodyCount,
    micMuted,
		requestToSpeak,
    joints,
    action: actionCancelled ? null : actionChanges,
    evidence: {
      source: evidenceSource,
      confirmed,
      at: finiteNumber(event.at) ?? state.evidence.at,
      detail: event.detail || event.title
    }
  });
}

function reduceRecentEvent(state: TwinPresentationState, value: unknown): TwinPresentationState {
  const record = asRecord(value);
  if (!record) return state;
  const payload = asRecord(record.typed_payload) ?? record;
  const rawType = textValue(record.raw_type)
    || deepText(payload, ["raw_event_type", "type"])
    || "DEVICE_EVENT";
  const token = rawType.toUpperCase();
  const status = normalizeActionStatus(deepText(payload, ["status", "state"]));
  const isActionResult = token.includes("MCP_ACTION_RESULT") || token.includes("ACTION_RESULT");
  const resolvedActionStatus = isActionResult
    ? hasFailureEvidence(payload) ? "failed" : "executing"
    : status;
  const actionChanges = isActionResult || resolvedActionStatus !== "idle" ? {
    id: deepText(payload, ["call_id", "action_id", "command_id", "id"]) || state.action.id,
    label: deepText(payload, ["desc", "description", "tool_name", "tool"]) || actionLabelForJoint(payload) || state.action.label,
    status: resolvedActionStatus === "idle" ? "executing" : resolvedActionStatus,
    sequence: deepNumber(payload, ["action_index", "sequence"]) ?? state.action.sequence
  } satisfies Partial<TwinActionPresentation> : undefined;

  let phase = state.phase;
  if (token.includes("ERROR") || resolvedActionStatus === "failed") phase = "error";
  else if (resolvedActionStatus === "queued" || resolvedActionStatus === "executing") phase = "acting";
  else if (resolvedActionStatus === "completed" && state.phase === "acting") phase = "thinking";
  else if (token.includes("WAKEUP")) phase = "listening";
  else if (token.includes("IAT") && deepBoolean(payload, ["is_last"]) === true) phase = "thinking";
  else if (token.includes("IAT")) phase = "listening";
  else if (token.includes("SLEEP") || token.includes("INTERACTION_END")) phase = "idle";

  let emotion = deepText(payload, ["emotion", "expression"]);
  if (!emotion && token.includes("EMOTION")) emotion = deepText(payload, ["name", "message", "value"]);
  let gesture = deepText(payload, ["gesture"]);
  if (!gesture && token.includes("GESTURE")) {
    gesture = deepText(payload, ["name", "message", "value"]) || rawType.replace(/^EVENT_/, "");
  }

  let bodyTrack = deepBoolean(payload, ["body_track", "bodyTrack"]);
  let bodyCount = deepNumber(payload, ["body_count", "bodyCount"]);
  if (token.includes("BODY_DETECTED") || token.includes("BODY_WAKEUP")) {
    bodyTrack ??= true;
    bodyCount ??= Math.max(1, state.bodyCount);
  } else if (token.includes("BODY_LOST")) {
    bodyTrack ??= false;
    bodyCount ??= 0;
  }

  const detail = [
    deepText(payload, ["status"]),
    deepText(payload, ["message", "description"])
  ].filter(Boolean).join(" · ") || rawType;

  return applyPatch(state, {
    phase,
    emotion: emotion || undefined,
    gesture: gesture || undefined,
    bodyTrack,
    bodyCount,
    micMuted: deepBoolean(payload, ["mic_mute", "mic_muted", "micMuted"]),
    joints: deriveJointPatch(payload),
    action: actionChanges,
    evidence: {
      source: `Device Twin · ${rawType}`,
      confirmed: true,
      at: timestampValue(record.received_at) ?? state.evidence.at,
      detail
    }
  });
}

function reduceReportedStatus(
  state: TwinPresentationState,
  status: Record<string, unknown> | null | undefined,
  source = "Device Twin · reported_status",
  at?: number
): TwinPresentationState {
  if (!status) return state;
  const phaseText = deepText(status, ["phase", "lifecycle", "voice_state"]);
  const phase = normalizePhase(phaseText);
  const actionStatus = normalizeActionStatus(deepText(status, ["action_status", "action_state"]));
  const actionChanges = actionStatus === "idle" ? undefined : {
    id: deepText(status, ["action_id", "call_id"]) || state.action.id,
    label: deepText(status, ["action_label", "action_name"]) || state.action.label,
    status: actionStatus,
    sequence: deepNumber(status, ["action_sequence", "sequence"]) ?? state.action.sequence
  } satisfies Partial<TwinActionPresentation>;
  const reportedAt = timestampValue(status.reported_status_updated_at) ?? finiteNumber(at) ?? state.evidence.at;
  const version = finiteNumber(status.reported_status_version ?? status.version);

  return applyPatch(state, {
    phase: phase ?? undefined,
    emotion: deepText(status, ["emotion", "expression"]) || undefined,
    gesture: deepText(status, ["gesture"]) || undefined,
    bodyTrack: deepBoolean(status, ["body_track", "bodyTrack"]),
    bodyCount: deepNumber(status, ["body_count", "bodyCount"]),
    micMuted: deepBoolean(status, ["mic_mute", "mic_muted", "micMuted"]),
    joints: deriveJointPatch(status),
    action: actionChanges,
    evidence: {
      source,
      confirmed: true,
      at: reportedAt,
      detail: version === undefined ? "设备状态已上报" : `reported status v${version}`
    }
  });
}

function reduceLifecycle(state: TwinPresentationState, patch: TwinLifecyclePatch): TwinPresentationState {
  const actionStatus = patch.action?.status ?? state.action.status;
  const phase = inferLifecyclePhase(state.phase, patch, actionStatus);
  const hasError = typeof patch.error === "string" ? patch.error.trim().length > 0 : patch.error === true;
  const detail = patch.detail
    || (typeof patch.error === "string" && patch.error.trim())
    || lifecycleDetail(patch, phase);

  return applyPatch(state, {
    phase: hasError ? "error" : phase,
    emotion: patch.emotion,
    gesture: patch.gesture,
    bodyTrack: patch.bodyTrack,
    bodyCount: patch.bodyCount,
    micMuted: patch.micMuted,
		requestToSpeak: patch.requestToSpeak,
    joints: patch.joints,
    action: patch.action,
    evidence: {
      source: patch.source || "页面生命周期",
      confirmed: patch.confirmed ?? false,
      at: finiteNumber(patch.at) ?? state.evidence.at,
      detail
    }
  });
}

interface StatePatch {
  phase?: TwinPhase;
  emotion?: string;
  gesture?: string;
  bodyTrack?: boolean;
  bodyCount?: number;
  micMuted?: boolean;
	requestToSpeak?: boolean;
  joints?: Partial<TwinJoints>;
  action?: Partial<TwinActionPresentation> | null;
  evidence?: TwinEvidence;
}

function applyPatch(state: TwinPresentationState, patch: StatePatch): TwinPresentationState {
  const nextAction = patch.action === null
    ? createInitialTwinPresentation().action
    : patch.action
      ? { ...state.action, ...patch.action }
      : state.action;
  return {
    ...state,
    ...(patch.phase !== undefined ? { phase: patch.phase } : {}),
    ...(patch.emotion !== undefined ? { emotion: patch.emotion.trim() || "neutral" } : {}),
    ...(patch.gesture !== undefined ? { gesture: patch.gesture.trim() || "NONE" } : {}),
    ...(patch.bodyTrack !== undefined ? { bodyTrack: patch.bodyTrack } : {}),
    ...(patch.bodyCount !== undefined ? { bodyCount: Math.max(0, Math.round(patch.bodyCount)) } : {}),
    ...(patch.micMuted !== undefined ? { micMuted: patch.micMuted } : {}),
		...(patch.requestToSpeak !== undefined ? { requestToSpeak: patch.requestToSpeak } : {}),
    joints: patch.joints ? clampJoints({ ...state.joints, ...patch.joints }) : state.joints,
    action: nextAction,
    evidence: patch.evidence ?? state.evidence
  };
}

function protocolPhase(current: TwinPhase, event: ProtocolEvent, actionStatus: TwinActionStatus): TwinPhase {
  const type = event.type.trim().toLowerCase();
  const groupState = deepText(event.raw, ["state", "group_state"]).toUpperCase();
  if (type === "group_state") return groupState === "OPEN" ? "listening" : "idle";
  if (type === "device_action_cancelled" || type === "device_action_cancel") return "idle";
  if (isIntentionalInterruption(event)) return "idle";
  if (["error", "agent_error", "playback_error", "tts_error", "invalid"].includes(type)
    || actionStatus === "failed") return "error";
  if (["tts", "agent_reply"].includes(type)) return "speaking";
  if (["device_action_queued", "device_action_result"].includes(type) || type.includes("mcp_action_result")
    || actionStatus === "queued" || actionStatus === "executing") return "acting";
  if (["asr_final", "turn_accepted", "agent_delta", "quick_decision"].includes(type)) return "thinking";
  if (type === "run_state") {
    const status = deepText(event.raw, ["status", "state"]).toUpperCase();
    if (status.includes("FAILED")) return "error";
    if (status.includes("COMPLETED") || status.includes("CANCELLED")) return current === "speaking" ? current : "idle";
    return "thinking";
  }
  if (["audio_start", "continuous_ready", "started", "vad", "voice_rejected", "playback_interrupt"].includes(type)) {
    return "listening";
  }
  if (["finish", "disconnect", "turn_terminal", "playback_complete", "playback_stop"].includes(type)) return "idle";
  if (actionStatus === "completed" && current === "acting") return "thinking";
  return current;
}

// Changing companion/group mode intentionally cancels the active response to
// reset the continuous-audio fence. It is a normal state handoff, not a fault.
function isIntentionalInterruption(event: ProtocolEvent): boolean {
  const type = event.type.trim().toLowerCase();
  if (!["agent_error", "error", "playback_error", "tts_error"].includes(type)) return false;
  const token = [
    deepText(event.raw, ["error_code", "code"]),
    deepText(event.raw, ["reason_code", "reason"]),
    event.title,
    event.detail
  ].join(" ").toUpperCase();
  return /(?:CANCELLED|CANCELED|INTERRUPTED|BARGE_IN|GROUP_MODE)/.test(token);
}

function inferLifecyclePhase(
  current: TwinPhase,
  patch: TwinLifecyclePatch,
  actionStatus: TwinActionStatus
): TwinPhase {
  if (patch.phase) return patch.phase;
  const connection = patch.connection?.toLowerCase();
  const capture = patch.capturePhase?.toLowerCase();
  const turn = patch.turnPhase?.toLowerCase();
  const playback = patch.playback?.toLowerCase();
  if (connection === "error" || playback === "failed" || patch.error === true
    || (typeof patch.error === "string" && patch.error.trim())) return "error";
  if (patch.speaking === true || turn === "speaking" || playback === "loading" || playback === "playing") return "speaking";
  if (patch.acting === true || turn === "acting" || actionStatus === "queued" || actionStatus === "executing") return "acting";
  if (patch.thinking === true || turn === "thinking") return "thinking";
  if (patch.listening === true || turn === "listening" || capture === "streaming" || capture === "starting") return "listening";
  if (connection === "offline" || turn === "idle" || turn === "interrupted"
    || playback === "completed" || playback === "stopped") return "idle";
  if (patch.listening === false && patch.thinking === false && patch.acting === false && patch.speaking === false) return "idle";
  return current;
}

function lifecycleDetail(patch: TwinLifecyclePatch, phase: TwinPhase): string {
  const parts = [patch.connection, patch.capturePhase, patch.turnPhase, patch.playback].filter(Boolean);
  return parts.length > 0 ? parts.join(" · ") : `phase ${phase}`;
}

function protocolEmotion(event: ProtocolEvent): string {
  const explicit = deepText(event.raw, ["emotion", "expression"]);
  if (explicit) return explicit;
  const rawName = deepText(event.raw, ["name"]);
  if (event.type.toLowerCase().includes("emotion")) {
    return deepText(event.raw, ["emotion", "expression", "name"]);
  }
  if (rawName === "screen_show_emoji") {
    const args = deepValue(event.raw, ["arguments"]);
    return deepText(args, ["emotion", "expression", "name"]);
  }
  if (event.type === "device_action" && event.title.includes("表情")) return event.detail || "";
  return "";
}

function actionLabelForJoint(value: unknown): string {
  const id = deepNumber(value, ["joint_id", "jointId"]);
  const joint = id === undefined ? undefined : jointNamesByID[Math.round(id)];
  const labels: Record<TwinJointName, string> = {
    head: "头部关节",
    leftRoll: "左臂 Roll",
    leftPitch: "左臂 Pitch",
    rightRoll: "右臂 Roll",
    rightPitch: "右臂 Pitch",
    body: "躯干关节"
  };
  return joint ? labels[joint] : "";
}

function deriveJointPatch(value: unknown): Partial<TwinJoints> | undefined {
  if (!value || typeof value !== "object") return undefined;
  const patch: Partial<TwinJoints> = {};
  const aliases: Record<TwinJointName, string[]> = {
    head: ["head", "head_angle", "joint_head", "joint_1"],
    leftRoll: ["left_roll", "leftRoll", "left_roll_angle", "joint_left_roll", "joint_2"],
    leftPitch: ["left_pitch", "leftPitch", "left_pitch_angle", "joint_left_pitch", "joint_3"],
    rightRoll: ["right_roll", "rightRoll", "right_roll_angle", "joint_right_roll", "joint_4"],
    rightPitch: ["right_pitch", "rightPitch", "right_pitch_angle", "joint_right_pitch", "joint_5"],
    body: ["body", "body_angle", "joint_body", "joint_6"]
  };
  for (const [joint, keys] of Object.entries(aliases) as Array<[TwinJointName, string[]]>) {
    const angle = deepNumber(value, keys);
    if (angle !== undefined) patch[joint] = angle;
  }

  const jointsValue = deepValue(value, ["joints", "joint_angles"]);
  if (Array.isArray(jointsValue)) {
    for (const item of jointsValue) applyJointItem(patch, item);
  } else {
    const jointsRecord = asRecord(jointsValue);
    if (jointsRecord) {
      for (const [key, angleValue] of Object.entries(jointsRecord)) {
        const id = Number(key);
        if (Number.isInteger(id) && jointNamesByID[id]) {
          const angle = finiteNumber(angleValue);
          if (angle !== undefined) patch[jointNamesByID[id]] = angle;
        }
      }
    }
  }

  applyJointItem(patch, value);
  const actions = deepText(value, ["actions", "action_sequence"]);
  if (actions) applyActionSequence(patch, actions);
  return Object.keys(patch).length > 0 ? clampPartialJoints(patch) : undefined;
}

function applyJointItem(patch: Partial<TwinJoints>, value: unknown): void {
  const id = deepNumber(value, ["joint_id", "jointId"]);
  const angle = deepNumber(value, ["target_angle", "angle", "target"]);
  if (id === undefined || angle === undefined) return;
  const joint = jointNamesByID[Math.round(id)];
  if (joint) patch[joint] = angle;
}

function applyActionSequence(patch: Partial<TwinJoints>, actions: string): void {
  for (const segment of actions.split("|")) {
    const fields = segment.trim().split(/\s+/);
    if (fields.length < 2) continue;
    const id = Number(fields[0]);
    const angle = Number(fields[1]);
    const joint = jointNamesByID[id];
    if (joint && Number.isFinite(angle)) patch[joint] = angle;
  }
}

function clampJoints(joints: TwinJoints): TwinJoints {
  return {
    head: clampJoint("head", joints.head),
    leftRoll: clampJoint("leftRoll", joints.leftRoll),
    leftPitch: clampJoint("leftPitch", joints.leftPitch),
    rightRoll: clampJoint("rightRoll", joints.rightRoll),
    rightPitch: clampJoint("rightPitch", joints.rightPitch),
    body: clampJoint("body", joints.body)
  };
}

function clampPartialJoints(joints: Partial<TwinJoints>): Partial<TwinJoints> {
  const result: Partial<TwinJoints> = {};
  for (const [joint, value] of Object.entries(joints) as Array<[TwinJointName, number]>) {
    const finite = finiteNumber(value);
    if (finite !== undefined) result[joint] = clampJoint(joint, finite);
  }
  return result;
}

function clampJoint(joint: TwinJointName, value: number): number {
  const [minimum, maximum] = jointRanges[joint];
  const finite = finiteNumber(value) ?? 0;
  return Math.min(maximum, Math.max(minimum, finite));
}

function normalizePhase(value: string): TwinPhase | null {
  const normalized = value.trim().toLowerCase();
  if (phaseValues.has(normalized)) return normalized as TwinPhase;
  if (normalized.includes("listen")) return "listening";
  if (normalized.includes("think") || normalized.includes("process")) return "thinking";
  if (normalized.includes("act") || normalized.includes("execut")) return "acting";
  if (normalized.includes("speak") || normalized.includes("play")) return "speaking";
  if (normalized.includes("fail") || normalized.includes("error")) return "error";
  if (normalized.includes("idle") || normalized.includes("ready") || normalized.includes("sleep")) return "idle";
  return null;
}

function normalizeActionStatus(value: string): TwinActionStatus {
  const normalized = value.trim().toUpperCase();
  if (!normalized) return "idle";
  if (normalized.includes("FAIL") || normalized.includes("ERROR") || normalized.includes("CANCEL")) return "failed";
  if (normalized.includes("COMPLETE") || normalized.includes("SUCCESS") || normalized.includes("SUCCEED")
    || normalized.includes("DONE") || normalized.includes("FINISH")) return "completed";
  if (normalized.includes("EXECUT") || normalized.includes("RUNNING") || normalized.includes("STARTED")
    || normalized.includes("IN_PROGRESS") || normalized.includes("PROCESSING")) return "executing";
  if (normalized.includes("QUEUE") || normalized.includes("PENDING") || normalized.includes("CREATED")
    || normalized.includes("ACCEPTED")) return "queued";
  return "idle";
}

function deepText(value: unknown, keys: readonly string[]): string {
  return textValue(deepValue(value, keys));
}

function deepNumber(value: unknown, keys: readonly string[]): number | undefined {
  return finiteNumber(deepValue(value, keys));
}

function deepBoolean(value: unknown, keys: readonly string[]): boolean | undefined {
  return booleanValue(deepValue(value, keys));
}

function hasDeepKey(value: unknown, keys: readonly string[]): boolean {
  return deepValue(value, keys) !== undefined;
}

function hasFailureEvidence(value: unknown): boolean {
  if (normalizeActionStatus(deepText(value, ["status", "state", "execution_state"])) === "failed") return true;
  if (deepBoolean(value, ["ok", "success"]) === false) return true;
  const errorCode = deepValue(value, ["error_code", "errorCode"]);
  const numericCode = finiteNumber(errorCode);
  if (numericCode !== undefined) return numericCode !== 0;
  if (typeof errorCode === "string" && errorCode.trim() && errorCode.trim() !== "0") return true;
  const error = deepValue(value, ["error"]);
  if (typeof error === "string") return error.trim().length > 0;
  if (typeof error === "number") return error !== 0;
  if (error && typeof error === "object") return Object.keys(error as object).length > 0;
  const reason = deepText(value, ["reason_code"]);
  return Boolean(reason && !["OK", "SUCCESS", "NONE"].includes(reason.toUpperCase()));
}

function deepValue(value: unknown, keys: readonly string[]): unknown {
  if (!value || typeof value !== "object") return undefined;
  const wanted = new Set(keys.map(normalizeKey));
  const queue: unknown[] = [value];
  const seen = new WeakSet<object>();
  while (queue.length > 0) {
    const current = queue.shift();
    if (!current || typeof current !== "object") continue;
    if (seen.has(current as object)) continue;
    seen.add(current as object);
    if (Array.isArray(current)) {
      queue.push(...current);
      continue;
    }
    const entries = Object.entries(current as Record<string, unknown>);
    for (const [key, nested] of entries) {
      if (wanted.has(normalizeKey(key))) return nested;
    }
    for (const [, nested] of entries) {
      if (nested && typeof nested === "object") queue.push(nested);
    }
  }
  return undefined;
}

function normalizeKey(value: string): string {
  return value.replace(/[-_\s]/g, "").toLowerCase();
}

function asRecord(value: unknown): Record<string, unknown> | null {
  return value && typeof value === "object" && !Array.isArray(value)
    ? value as Record<string, unknown>
    : null;
}

function textValue(value: unknown): string {
  if (typeof value === "string") return value.trim();
  if (typeof value === "number" && Number.isFinite(value)) return String(value);
  return "";
}

function finiteNumber(value: unknown): number | undefined {
  if (typeof value === "number") return Number.isFinite(value) ? value : undefined;
  if (typeof value === "string" && value.trim()) {
    const parsed = Number(value);
    return Number.isFinite(parsed) ? parsed : undefined;
  }
  return undefined;
}

function booleanValue(value: unknown): boolean | undefined {
  if (typeof value === "boolean") return value;
  if (typeof value === "number") return value === 1 ? true : value === 0 ? false : undefined;
  if (typeof value !== "string") return undefined;
  switch (value.trim().toLowerCase()) {
    case "true":
    case "1":
    case "yes":
    case "on":
    case "enabled":
      return true;
    case "false":
    case "0":
    case "no":
    case "off":
    case "disabled":
      return false;
    default:
      return undefined;
  }
}

function timestampValue(value: unknown): number | undefined {
  const numeric = finiteNumber(value);
  if (numeric !== undefined) return numeric > 0 && numeric < 10_000_000_000 ? numeric * 1000 : numeric;
  if (typeof value !== "string" || !value.trim()) return undefined;
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : undefined;
}
