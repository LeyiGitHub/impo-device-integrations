import assert from "node:assert/strict";
import test from "node:test";

import {
  createInitialTwinPresentation,
  reduceTwinPresentation
} from "../src/presentation.ts";

function protocol(type, raw = undefined, overrides = {}) {
  return {
    id: `event-${type}`,
    at: 1_720_000_000_000,
    direction: "down",
    type,
    title: type,
    tone: "info",
    raw,
    ...overrides
  };
}

test("creates a neutral six-joint presentation state", () => {
  const state = createInitialTwinPresentation();
  assert.equal(state.phase, "idle");
  assert.deepEqual(Object.keys(state.joints), [
    "head", "leftRoll", "leftPitch", "rightRoll", "rightPitch", "body"
  ]);
  assert.equal(state.action.status, "idle");
  assert.equal(state.evidence.confirmed, false);
});

test("projects confirmed reported device signals", () => {
  const state = reduceTwinPresentation(createInitialTwinPresentation(), {
    kind: "reported-status",
    status: {
      body_track: "ON",
      body_count: 3,
      mic_mute: false,
      gesture: "LIKE",
      emotion: "开心",
      head_angle: 8,
      reported_status_version: 7,
      reported_status_updated_at: "2026-07-22T08:00:00Z"
    }
  });

  assert.equal(state.bodyTrack, true);
  assert.equal(state.bodyCount, 3);
  assert.equal(state.gesture, "LIKE");
  assert.equal(state.emotion, "开心");
  assert.equal(state.joints.head, 8);
  assert.equal(state.evidence.confirmed, true);
  assert.match(state.evidence.detail, /v7/);
});

test("uses a Device Twin joint result as evidence without claiming sequence completion", () => {
  const initial = createInitialTwinPresentation({
    phase: "acting",
    action: { id: "call-1", label: "抬起左臂", status: "executing" }
  });
  const state = reduceTwinPresentation(initial, {
    kind: "recent-event",
    event: {
      received_at: "2026-07-22T08:01:02Z",
      raw_type: "EVENT_MCP_ACTION_RESULT",
      typed_payload: {
        call_id: "call-1",
        action_index: 4,
        joint_id: 3,
        target_angle: 135.5,
        status: "success"
      }
    }
  });

  assert.equal(state.joints.leftPitch, 135.5);
  assert.equal(state.action.status, "executing");
  assert.equal(state.action.sequence, 4);
  assert.equal(state.phase, "acting");
  assert.equal(state.evidence.confirmed, true);
  assert.match(state.evidence.source, /MCP_ACTION_RESULT/);
});

test("maps protocol queue, execution state and completion aliases", () => {
  let state = reduceTwinPresentation(createInitialTwinPresentation(), {
    kind: "protocol-event",
    event: protocol("device_action_queued", {
      action_id: "action-9",
      execution_state: "ACTION_PENDING",
      tool_name: "build_action_sequence"
    })
  });
  assert.equal(state.phase, "acting");
  assert.equal(state.action.status, "queued");

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("action_state", {
      action_id: "action-9",
      execution_state: "ACTION_EXECUTING"
    })
  });
  assert.equal(state.action.status, "executing");

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("device_action_result", {
      action_id: "action-9",
      status: "success",
      error_code: 0,
      joint_id: 1,
      target_angle: 12
    })
  });
  assert.equal(state.action.status, "executing");
  assert.equal(state.phase, "acting");
  assert.equal(state.joints.head, 12);

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("device_action_complete", {
      action_id: "action-9",
      execution_state: "ACTION_COMPLETED",
      error_code: 0
    })
  });
  assert.equal(state.action.status, "completed");
  assert.equal(state.phase, "thinking");
  assert.equal(state.evidence.confirmed, true);
});

test("clears a queued virtual action when the conversation explicitly ends", () => {
  let state = reduceTwinPresentation(createInitialTwinPresentation(), {
    kind: "protocol-event",
    event: protocol("device_action_queued", {
      action_id: "action-cancelled",
      execution_state: "queued",
      tool_name: "build_action_sequence"
    })
  });
  assert.equal(state.phase, "acting");

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("device_action_cancelled", {
      action_id: "action-cancelled",
      execution_state: "cancelled",
      confirmed: true
    })
  });

  assert.equal(state.phase, "idle");
  assert.equal(state.action.status, "idle");
  assert.equal(state.action.id, "");
  assert.equal(state.evidence.confirmed, true);
});

test("does not present capability discovery or read-only tools as joint motion", () => {
  let state = reduceTwinPresentation(createInitialTwinPresentation(), {
    kind: "protocol-event",
    event: protocol("tool_request", {
      method: "tools/call",
      tool_name: "audio_speaker_get_volume",
      action_id: "read-volume"
    })
  });
  assert.equal(state.phase, "idle");
  assert.equal(state.action.status, "idle");

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("mcp_ack", {
      method: "tools/list",
      result: {
        tools: [
          { name: "build_action_sequence", inputSchema: { properties: { actions: { type: "string" } } } },
          { name: "audio_speaker_get_volume" }
        ]
      }
    })
  });
  assert.equal(state.phase, "idle");
  assert.equal(state.action.status, "idle");

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("mcp_ack", {
      method: "tools/call",
      result: { tool: "audio_speaker_get_volume", volume: 64 }
    })
  });
  assert.equal(state.phase, "idle");
  assert.equal(state.action.status, "idle");
});

test("keeps companion mode transitions and expected cancellation out of the error face", () => {
  let state = reduceTwinPresentation(createInitialTwinPresentation({ phase: "error" }), {
    kind: "protocol-event",
    event: protocol("group_state", { state: "OPEN", reason: "agent_group_mode_opened" })
  });
  assert.equal(state.phase, "listening");

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("agent_error", { error_code: "ERROR_CANCELLED", reason_code: "GROUP_MODE_SWITCH" })
  });
  assert.equal(state.phase, "idle");

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("group_state", { state: "OFF", reason: "agent_group_mode_closed" })
  });
  assert.equal(state.phase, "idle");
});

test("shows and clears the request-to-speak lamp from Agent Cue state", () => {
  let state = reduceTwinPresentation(createInitialTwinPresentation(), {
    kind: "protocol-event",
    event: protocol("group_cue", {
      action: "REQUEST_TO_SPEAK",
      request_status: "PENDING",
      request_id: "request:participant-1"
    })
  });
  assert.equal(state.requestToSpeak, true);

  state = reduceTwinPresentation(state, {
    kind: "protocol-event",
    event: protocol("group_cue", {
      action: "ACCEPT_REQUEST_TO_SPEAK",
      request_status: "ACCEPTED",
      request_id: "request:participant-1"
    })
  });
  assert.equal(state.requestToSpeak, false);
});

test("parses an action sequence and lets lifecycle playback take visual priority", () => {
  let state = reduceTwinPresentation(createInitialTwinPresentation(), {
    kind: "protocol-event",
    event: protocol("tool_request", {
      action_id: "action-pose",
      arguments: {
        actions: "1 15 250 0|2 30 250 0|3 180 300 0|4 20 250 0|5 120 300 0|6 -25 350 0"
      }
    })
  });
  assert.deepEqual(state.joints, {
    head: 15,
    leftRoll: 30,
    leftPitch: 180,
    rightRoll: 20,
    rightPitch: 120,
    body: -25
  });

  state = reduceTwinPresentation(state, {
    kind: "lifecycle",
    patch: {
      turnPhase: "speaking",
      playback: "playing",
      emotion: "大笑",
      source: "App playback",
      confirmed: false,
      at: 1_720_000_000_100
    }
  });
  assert.equal(state.phase, "speaking");
  assert.equal(state.emotion, "大笑");
  assert.equal(state.evidence.source, "App playback");
  assert.equal(state.evidence.confirmed, false);
});
