import { presentAgentText, projectConversation } from "./conversation.ts";
import type { ProtocolEvent } from "./gateway.ts";

export type CurrentTurnStage =
  | "waiting_input"
  | "awaiting_run"
  | "thinking"
  | "tool_running"
  | "speaking"
  | "completed"
  | "interrupted"
  | "group_recorded"
  | "rejected"
  | "error";

export interface CurrentTurnInput {
	eventId: string;
	at: number;
	text: string;
	accepted: boolean;
	identity: string;
	reason: string;
	qualityReason: string;
	score?: number;
}

export interface CurrentTurnRun {
  id: string;
  turnId: string;
  acceptedAt: number;
  status: string;
}

export interface CurrentTurnReply {
  at: number;
  text: string;
}

export interface CurrentTurnTool {
  eventId: string;
  at: number;
  name: string;
  actionId: string;
  status: string;
}

export interface CurrentTurnProjection {
	stage: CurrentTurnStage;
	input: CurrentTurnInput | null;
	run: CurrentTurnRun | null;
	reply: CurrentTurnReply | null;
	tool: CurrentTurnTool | null;
}

const inputTypes = new Set(["asr_final", "voice_rejected", "group_candidate", "group_cue"]);
const unscopedTurnEventTypes = new Set([
  "agent_error",
  "error",
  "playback_complete",
  "playback_error",
  "playback_interrupt",
  "playback_stop",
  "tts",
  "tts_error"
]);

// The console keeps protocol diagnostics after the operator closes the
// microphone. A new listening window must not project those older semantic
// events as a still-active turn, while explicitly ignored late ASR finals stay
// available in diagnostics only.
export function visibleCurrentTurnEvents(
  events: readonly ProtocolEvent[],
  windowStartedAt: number,
  ignoredEventIDs: ReadonlySet<string>,
  windowOpen = true
): ProtocolEvent[] {
  if (!windowOpen) return [];
  return events.filter((event) => event.at >= windowStartedAt && !ignoredEventIDs.has(event.id));
}

/**
 * Projects the newest semantic input and only the runtime evidence correlated
 * with that input. Protocol events must be ordered newest first.
 */
export function projectCurrentTurn(events: readonly ProtocolEvent[]): CurrentTurnProjection {
	const inputIndex = latestInputIndex(events);
	if (inputIndex < 0) return emptyProjection();

	const inputEvent = events[inputIndex];
	const latestInput = projectInputTurn(events, inputIndex);
	const input = latestInput.input!;
	// A rejected participant fragment can arrive while the owner's answer is
	// still being generated or played. It is its own diagnostic event, not a
	// child of that owner turn. Keep the active Run on the main stage until it
	// settles, instead of attaching an unrelated fragment to its transcript.
	if (!input.accepted) {
		const activeProjection = projectActiveAcceptedTurn(events);
		if (activeProjection) return activeProjection;
		const groupInputIndex = events.findIndex((event, index) => (
			index > inputIndex && isGroupContextOnlyInput(event)
		));
		if (groupInputIndex >= 0 && isTrailingRejectedFragment(inputEvent, events[groupInputIndex])) {
			return projectGroupContextInput(projectInput(events[groupInputIndex]));
		}
	}
	return latestInput;
}

/**
 * Returns the latest semantic input exactly as received. Unlike
 * `projectCurrentTurn`, this intentionally does not let an active owner Run
 * hide a later participant observation. The H5 uses it for the compact
 * group-observation indicator while keeping the owner turn on the main stage.
 */
export function projectLatestInputTurn(events: readonly ProtocolEvent[]): CurrentTurnProjection {
	const inputIndex = latestInputIndex(events);
	return inputIndex < 0 ? emptyProjection() : projectInputTurn(events, inputIndex);
}

/**
 * Finds the newest admitted input regardless of its terminal state. The
 * device's playback state remains authoritative when a generic completion
 * event arrives before the speaker has actually finished its PCM queue.
 */
export function projectLatestAcceptedTurn(events: readonly ProtocolEvent[]): CurrentTurnProjection | null {
	for (let index = 0; index < events.length; index += 1) {
		if (!isAcceptedInputEvent(events[index])) continue;
		return projectAcceptedTurn(events, index);
	}
	return null;
}

/** Returns the admitted owner turn that is still generating or being spoken. */
export function projectActiveAcceptedTurn(events: readonly ProtocolEvent[]): CurrentTurnProjection | null {
	for (let index = 0; index < events.length; index += 1) {
		if (!isAcceptedInputEvent(events[index])) continue;
		const projection = projectAcceptedTurn(events, index);
		if (isActiveAcceptedProjection(projection)) return projection;
	}
	return null;
}

function latestInputIndex(events: readonly ProtocolEvent[]): number {
	return events.findIndex((event) => inputTypes.has(event.type) && !isRequestToSpeakEvent(event));
}

function projectInputTurn(events: readonly ProtocolEvent[], inputIndex: number): CurrentTurnProjection {
	const inputEvent = events[inputIndex];
	const input = projectInput(inputEvent);
	if (isGroupContextOnlyInput(inputEvent)) return projectGroupContextInput(input);
	if (!input.accepted) {
		return {
			stage: "rejected",
			input,
      run: null,
      reply: null,
      tool: null
    };
	}
	return projectAcceptedTurn(events, inputIndex);
}

function isActiveAcceptedProjection(projection: CurrentTurnProjection): boolean {
	if (!projection.input?.accepted) return false;
	return ["awaiting_run", "thinking", "tool_running", "speaking"].includes(projection.stage);
}

function isTrailingRejectedFragment(rejected: ProtocolEvent, groupContext: ProtocolEvent): boolean {
	if (rejected.type !== "voice_rejected") return false;
	const elapsedMS = rejected.at - groupContext.at;
	if (elapsedMS < 0 || elapsedMS > 5_000) return false;
	const text = eventText(rejected, "text") || rejected.title;
	return Array.from(text.replaceAll(/\s/g, "")).length <= 4;
}

function projectGroupContextInput(input: CurrentTurnInput): CurrentTurnProjection {
	return {
		stage: "group_recorded",
		input,
		run: null,
		reply: null,
		tool: null
	};
}

function projectAcceptedTurn(events: readonly ProtocolEvent[], inputIndex: number): CurrentTurnProjection {
	const inputEvent = events[inputIndex];
	const input = projectInput(inputEvent);

	// Only events newer than the input can belong to this turn. This boundary is
	// what prevents a new ASR result from inheriting the previous Run or reply.
	const currentWindow = events.slice(0, inputIndex);
  const directRunID = eventText(inputEvent, "run_id");
  const acceptedEvent = directRunID ? inputEvent : findRunAnchor(currentWindow, eventText(inputEvent, "client_turn_id"));
  const runID = directRunID || eventText(acceptedEvent, "run_id");

  if (!acceptedEvent || !runID) {
    return {
      stage: hasUnboundError(currentWindow) ? "error" : "awaiting_run",
      input,
      run: null,
      reply: null,
      tool: null
    };
  }

  const acceptedIndex = currentWindow.indexOf(acceptedEvent);
  const unscopedLimit = acceptedIndex < 0 ? currentWindow.length : acceptedIndex;
  const runEvents = currentWindow.filter((event) => eventText(event, "run_id") === runID);
  const stageEvents = currentWindow.filter((event, index) => {
    const correlatedRunID = eventText(event, "run_id");
    if (correlatedRunID) return correlatedRunID === runID;
    return index < unscopedLimit && unscopedTurnEventTypes.has(event.type);
  });

  const run = projectRun(runID, acceptedEvent, runEvents);
  const reply = projectReply(runID, runEvents);
  const tool = projectTool(runEvents);

  return {
    stage: projectStage(stageEvents),
    input,
    run,
    reply,
    tool
  };
}

function emptyProjection(): CurrentTurnProjection {
  return {
    stage: "waiting_input",
    input: null,
    run: null,
    reply: null,
    tool: null
  };
}

function projectInput(event: ProtocolEvent): CurrentTurnInput {
  const ownerScore = eventNumber(event, "owner_score");
  const voiceprintScore = eventNumber(event, "voiceprint_score");
  const score = positiveNumber(ownerScore) ?? positiveNumber(voiceprintScore);
  const groupCue = event.type === "group_cue";
  const groupCandidate = event.type === "group_candidate";
  const accepted = event.type === "asr_final" || (groupCue && eventRecord(event).start_normal_run === true);
  const text = (groupCue || groupCandidate) ? eventText(event, "text") || event.title.trim() : event.title.trim();

  return {
    eventId: event.id,
    at: event.at,
    text,
    accepted,
		identity: eventText(event, "identity") || eventText(event, "speaker") || (accepted ? "unverified" : "rejected"),
		reason: eventText(event, "decision_reason") || eventText(event, "quality_status"),
		qualityReason: eventText(event, "quality_reason"),
		...(score === undefined ? {} : { score })
	};
}

function isGroupContextOnlyInput(event: ProtocolEvent): boolean {
	return event.type === "group_candidate" || (event.type === "group_cue" && eventRecord(event).start_normal_run !== true);
}

// A request-to-speak is a state notification for the group session, not a
// newly admitted input turn. Rendering it as one would falsely replace the
// latest owner turn with the participant's question.
function isRequestToSpeakEvent(event: ProtocolEvent): boolean {
	return event.type === "group_cue"
		&& eventText(event, "request_status") !== ""
		&& eventRecord(event).start_normal_run !== true;
}

function isAcceptedInputEvent(event: ProtocolEvent): boolean {
	return event.type === "asr_final" || (event.type === "group_cue" && eventRecord(event).start_normal_run === true);
}

function findRunAnchor(events: ProtocolEvent[], clientTurnID = ""): ProtocolEvent | undefined {
  // Walk chronologically from the input so duplicate acceptance events do not
  // make a later Run steal the current input.
  for (let index = events.length - 1; index >= 0; index -= 1) {
    const event = events[index];
    if (
      event.type === "turn_accepted"
      && eventText(event, "run_id")
      && (!clientTurnID || eventText(event, "client_turn_id") === clientTurnID)
    ) return event;
  }
  return undefined;
}

function projectRun(runID: string, acceptedEvent: ProtocolEvent, runEvents: ProtocolEvent[]): CurrentTurnRun {
  const stateEvent = runEvents.find((event) => event.type === "turn_terminal" || event.type === "run_state");
  return {
    id: runID,
    turnId: eventText(acceptedEvent, "turn_id"),
    acceptedAt: acceptedEvent.at,
    status: eventText(stateEvent, "status") || "ACCEPTED"
  };
}

function projectReply(runID: string, runEvents: ProtocolEvent[]): CurrentTurnReply | null {
  const agentTurn = projectConversation(runEvents, Number.MAX_SAFE_INTEGER)
    .find((turn) => turn.role === "agent" && turn.runId === runID);
  if (agentTurn) return { at: agentTurn.at, text: agentTurn.text };

	// Quick is an ephemeral receipt for the current turn. Show it until Main has
	// visible content, but keep it out of durable conversation history so Main
	// replaces rather than duplicates the bridge.
	const quick = [...runEvents].reverse().find((event) => (
		event.type === "agent_delta"
		&& eventText(event, "lane").toUpperCase().includes("QUICK")
		&& eventText(event, "text") !== ""
	));
	if (!quick) return null;
	const text = presentAgentText(eventText(quick, "text") || quick.title);
	return text ? { at: quick.at, text } : null;
}

function projectTool(runEvents: ProtocolEvent[]): CurrentTurnTool | null {
  const latest = runEvents.find((event) => event.type === "tool_request" || event.type === "action_state");
  if (!latest) return null;

  const actionID = eventText(latest, "action_id");
  const request = latest.type === "tool_request"
    ? latest
    : runEvents.find((event) => (
      event.type === "tool_request"
      && (!actionID || eventText(event, "action_id") === actionID)
    ));

  return {
    eventId: latest.id,
    at: latest.at,
    name: eventText(request, "tool_name") || "未命名工具",
    actionId: actionID || eventText(request, "action_id"),
    status: latest.type === "tool_request" ? "REQUESTED" : eventText(latest, "status") || "UPDATED"
  };
}

function projectStage(events: ProtocolEvent[]): CurrentTurnStage {
	// A Quick bridge can finish playing after Main has already failed. Its
	// unscoped playback completion must not overwrite the correlated Run
	// terminal, otherwise the H5 shows “本轮已完成” for a failed answer.
	for (const event of events) {
		if (event.type !== "turn_terminal" && event.type !== "run_state") continue;
		const status = eventText(event, "status").toLowerCase();
		if (isFailure(status)) return "error";
		if (isInterrupted(status)) return "interrupted";
	}
	// A Runtime terminal means that generation has finished, not that the
	// speaker has finished. Gateway emits turn_settled only after the matching
	// PCM delivery has actually completed, so it is the authoritative terminal
	// signal for the current visual turn.
	if (events.some((event) => event.type === "turn_settled")) return "completed";
	const latestPlaybackOrReply = events.find((event) => [
		"playback_error", "tts_error", "playback_interrupt", "playback_stop",
		"playback_complete", "tts", "agent_reply"
	].includes(event.type));
	if (latestPlaybackOrReply) {
		switch (latestPlaybackOrReply.type) {
			case "playback_error":
			case "tts_error":
				return "error";
			case "playback_interrupt":
			case "playback_stop":
				return "interrupted";
			case "playback_complete":
				return "completed";
			default:
				return "speaking";
		}
	}

  for (const event of events) {
    const status = eventText(event, "status").toLowerCase();
    switch (event.type) {
      case "agent_error":
      case "error":
      case "playback_error":
      case "tts_error":
        return "error";
      case "playback_interrupt":
      case "playback_stop":
        return "interrupted";
      case "playback_complete":
        return "completed";
      case "tool_request":
        return "tool_running";
      case "action_state":
        if (isFailure(status)) return "error";
        if (isInterrupted(status)) return "interrupted";
        return isCompleted(status) ? "thinking" : "tool_running";
      case "turn_terminal":
        if (isFailure(status)) return "error";
        if (isInterrupted(status)) return "interrupted";
        return "completed";
      case "run_state":
        if (isFailure(status)) return "error";
        if (isInterrupted(status)) return "interrupted";
        return isCompleted(status) ? "completed" : "thinking";
      case "agent_delta":
      case "quick_decision":
      case "turn_accepted":
        return "thinking";
      default:
        break;
    }
  }
  return "thinking";
}

function hasUnboundError(events: ProtocolEvent[]): boolean {
  return events.some((event) => (
    !eventText(event, "run_id")
    && ["agent_error", "error"].includes(event.type)
  ));
}

function isFailure(status: string): boolean {
  return ["fail", "error", "reject"].some((token) => status.includes(token));
}

function isInterrupted(status: string): boolean {
  return ["cancel", "interrupt", "stop"].some((token) => status.includes(token));
}

function isCompleted(status: string): boolean {
  return ["complete", "success", "succeed", "done", "terminal"].some((token) => status.includes(token));
}

function eventRecord(event: ProtocolEvent | undefined): Record<string, unknown> {
  const raw = event?.raw;
  return raw && typeof raw === "object" && !Array.isArray(raw)
    ? raw as Record<string, unknown>
    : {};
}

function eventText(event: ProtocolEvent | undefined, key: string): string {
  const value = eventRecord(event)[key];
  return typeof value === "string"
    ? value.trim()
    : typeof value === "number"
      ? String(value)
      : "";
}

function eventNumber(event: ProtocolEvent | undefined, key: string): number | undefined {
  const value = eventRecord(event)[key];
  if (typeof value === "number") return Number.isFinite(value) ? value : undefined;
  if (typeof value !== "string" || !value.trim()) return undefined;
  const parsed = Number(value);
  return Number.isFinite(parsed) ? parsed : undefined;
}

function positiveNumber(value: number | undefined): number | undefined {
  return value !== undefined && value > 0 ? value : undefined;
}
