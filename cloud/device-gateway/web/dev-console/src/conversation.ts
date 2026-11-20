export type ConversationRole = "user" | "agent" | "system";

export interface ConversationSourceEvent {
  id: string;
  at: number;
  type: string;
  title: string;
  raw?: unknown;
}

export interface ConversationTurn {
  id: string;
  at: number;
  role: ConversationRole;
  text: string;
  label: string;
  runId?: string;
}

interface MutableAgentTurn extends ConversationTurn {
  parts: string[];
  streamText: string;
  finalized: boolean;
  deltaKeys: Set<string>;
}

const errorTypes = new Set(["agent_error", "error", "playback_error"]);

/**
 * Converts transport/runtime events into the small set of turns people expect
 * from a conversation. The raw event stream remains available in diagnostics.
 */
export function projectConversation(
  events: ConversationSourceEvent[],
  limit = 12
): ConversationTurn[] {
  const turns: Array<ConversationTurn | MutableAgentTurn> = [];
  const agentTurns = new Map<string, MutableAgentTurn>();
  const seenDeliveries = new Set<string>();

  for (const event of [...events].reverse()) {
    if (event.type === "asr_final" || event.type === "voice_rejected") {
      const transcript = event.title.trim();
      if (!transcript) continue;
      turns.push({
        id: `user-${event.id}`,
        at: event.at,
        role: "user",
        text: transcript,
        label: event.type === "voice_rejected" ? "未提交" : "你"
      });
      continue;
    }

    if (event.type === "agent_delta") {
		const raw = asRecord(event.raw);
		const lane = stringValue(raw.lane).toUpperCase();
		if (lane.includes("QUICK")) continue;
		const segment = stringValue(raw.text) || event.title.trim();
		if (!segment) continue;

		const runId = stringValue(raw.run_id);
		const outputId = stringValue(raw.output_id);
		const groupKey = runId || outputId || event.id;
		let turn = agentTurns.get(groupKey);
		if (!turn) {
			turn = newMutableAgentTurn(groupKey, runId, event.at);
			agentTurns.set(groupKey, turn);
			turns.push(turn);
		}
		if (turn.finalized) continue;
		const deltaKey = `${outputId || "output"}:${stringValue(raw.delta_seq) || event.id}`;
		if (turn.deltaKeys.has(deltaKey)) continue;
		turn.deltaKeys.add(deltaKey);
		const operation = stringValue(raw.operation).toUpperCase();
		turn.streamText = operation.includes("REPLACE") ? segment : turn.streamText + segment;
		turn.text = presentAgentText(turn.streamText);
		continue;
	}

    if (event.type === "agent_reply") {
      const raw = asRecord(event.raw);
      const segment = stringValue(raw.text) || event.title.trim();
      if (!segment) continue;

      const runId = stringValue(raw.run_id);
      const outputId = stringValue(raw.output_id);
      const deliveryId = stringValue(raw.delivery_id);
      const deliveryKey = deliveryId
        ? `${runId || "pending"}:${deliveryId}`
        : `event:${event.id}`;
      if (seenDeliveries.has(deliveryKey)) continue;
      seenDeliveries.add(deliveryKey);

      const groupKey = runId || outputId || event.id;
      let turn = agentTurns.get(groupKey);
      if (!turn) {
		turn = newMutableAgentTurn(groupKey, runId, event.at);
        agentTurns.set(groupKey, turn);
        turns.push(turn);
      }
		if (!turn.finalized) {
			turn.finalized = true;
			turn.streamText = "";
			turn.parts = [];
		}
      turn.parts.push(segment);
      turn.text = presentAgentText(joinAgentSegments(turn.parts));
      continue;
    }

    if (errorTypes.has(event.type)) {
      const previous = turns.at(-1);
      if (previous?.role === "system" && Math.abs(event.at - previous.at) < 1500) continue;
      turns.push({
        id: `system-${event.id}`,
        at: event.at,
        role: "system",
        text: event.type === "agent_error"
          ? "Agent 暂时无法完成本轮回复，请查看诊断后重试。"
          : event.title,
        label: "系统"
      });
    }
  }

  return turns
    .map(({ id, at, role, text, label, runId }) => ({ id, at, role, text, label, runId }))
    .filter((turn) => turn.text.length > 0)
    .slice(-limit);
}

function newMutableAgentTurn(groupKey: string, runId: string, at: number): MutableAgentTurn {
	return {
		id: `agent-${groupKey}`,
		at,
		role: "agent",
		text: "",
		label: "Agent",
		runId: runId || undefined,
		parts: [],
		streamText: "",
		finalized: false,
		deltaKeys: new Set<string>()
	};
}

function joinAgentSegments(parts: string[]): string {
  let result = "";
  for (const value of parts) {
    const part = value.trim();
    if (!part) continue;
    if (!result) {
      result = part;
      continue;
    }
    const startsListItem = /^(?:[-•]|\d+[.、])\s*/.test(part);
    result += startsListItem ? `\n${part}` : part;
  }
  return result;
}

export function presentAgentText(value: string): string {
  return value
    .replace(/^\s{0,3}#{1,6}\s+/gm, "")
    .replace(/\*\*/g, "")
    .replace(/__+/g, "")
    .replace(/`([^`]+)`/g, "$1")
    .replace(/[ \t]+\n/g, "\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim();
}

function asRecord(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {};
}

function stringValue(value: unknown): string {
  return typeof value === "string" ? value.trim() : typeof value === "number" ? String(value) : "";
}
