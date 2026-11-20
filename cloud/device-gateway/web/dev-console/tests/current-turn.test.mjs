import assert from "node:assert/strict";
import test from "node:test";

import {
  projectActiveAcceptedTurn,
  projectCurrentTurn,
  projectLatestAcceptedTurn,
  projectLatestInputTurn,
  visibleCurrentTurnEvents
} from "../src/current-turn.ts";

function event(id, at, type, title, raw = undefined) {
  return {
    id,
    at,
    type,
    title,
    tone: "info",
    direction: "down",
    raw
  };
}

test("returns an empty projection before the first semantic input", () => {
  assert.deepEqual(projectCurrentTurn([
    event("connected", 1, "connected", "Gateway 握手完成")
  ]), {
    stage: "waiting_input",
    input: null,
    run: null,
    reply: null,
    tool: null
  });
});

test("shows a Quick bridge until Main has visible output", () => {
  const quickOnly = projectCurrentTurn([
    event("quick", 4, "agent_delta", "我先想一下。", {
      run_id: "run-quick",
      output_id: "quick:turn-quick",
      lane: "QUICK",
      delta_seq: 1,
      text: "**我先想一下。**"
    }),
    event("accepted", 3, "turn_accepted", "Agent 已接收本轮输入", { run_id: "run-quick" }),
    event("input", 2, "asr_final", "介绍一下杭州")
  ]);
  assert.equal(quickOnly.reply?.text, "我先想一下。");

  const withMain = projectCurrentTurn([
    event("main", 5, "agent_delta", "杭州是浙江省会。", {
      run_id: "run-quick",
      output_id: "assistant:turn-quick",
      lane: "MAIN",
      delta_seq: 1,
      text: "杭州是浙江省会。"
    }),
    event("quick", 4, "agent_delta", "我先想一下。", {
      run_id: "run-quick",
      output_id: "quick:turn-quick",
      lane: "QUICK",
      delta_seq: 1,
      text: "我先想一下。"
    }),
    event("accepted", 3, "turn_accepted", "Agent 已接收本轮输入", { run_id: "run-quick" }),
    event("input", 2, "asr_final", "介绍一下杭州")
  ]);
  assert.equal(withMain.reply?.text, "杭州是浙江省会。");
});

test("does not revive a closed conversation from earlier or ignored ASR finals", () => {
  const events = [
    event("late-final", 102, "asr_final", "迟到的最终转写"),
    event("closed-input", 100, "asr_final", "关闭前的转写")
  ];
  const projection = projectCurrentTurn(visibleCurrentTurnEvents(events, 101, new Set(["late-final"])));

  assert.equal(projection.stage, "waiting_input");
  assert.equal(projection.input, null);
});

test("clears the current-turn projection as soon as the listening window closes", () => {
  const events = [event("participant", 102, "voice_rejected", "非主人片段")];
  const projection = projectCurrentTurn(visibleCurrentTurnEvents(events, 100, new Set(), false));

  assert.equal(projection.stage, "waiting_input");
  assert.equal(projection.input, null);
});

test("does not inherit an old Run, tool, or reply while a new input awaits acceptance", () => {
  const projection = projectCurrentTurn([
    event("late-old-reply", 22, "agent_reply", "旧回复的迟到片段", {
      run_id: "run-old",
      delivery_id: "delivery-old-late",
      text: "旧回复的迟到片段"
    }),
    event("input-new", 21, "asr_final", "这是新的一轮", {
      identity: "OWNER",
      owner_score: 0.91
    }),
    event("old-action", 15, "action_state", "旧工具完成", {
      run_id: "run-old",
      action_id: "action-old",
      status: "SUCCEEDED"
    }),
    event("old-reply", 14, "agent_reply", "旧回复", {
      run_id: "run-old",
      delivery_id: "delivery-old",
      text: "旧回复"
    }),
    event("old-accepted", 12, "turn_accepted", "旧轮已接收", {
      run_id: "run-old",
      turn_id: "turn-old"
    }),
    event("input-old", 11, "asr_final", "旧问题")
  ]);

  assert.equal(projection.stage, "awaiting_run");
  assert.equal(projection.input?.text, "这是新的一轮");
  assert.equal(projection.input?.score, 0.91);
  assert.equal(projection.run, null);
  assert.equal(projection.reply, null);
  assert.equal(projection.tool, null);
});

test("keeps an active accepted turn visible without attaching a later rejected fragment", () => {
	const projection = projectCurrentTurn([
		event("rejected", 30, "voice_rejected", "旁人说的话", {
			identity: "PARTICIPANT",
			decision_reason: "voiceprint_mismatch",
			quality_reason: "ONE_CHAR_FRAGMENT"
		}),
    event("old-reply", 20, "agent_reply", "上一轮回答", {
      run_id: "run-old",
      delivery_id: "delivery-old",
      text: "上一轮回答"
    }),
    event("old-tool", 19, "tool_request", "上一轮工具", {
      run_id: "run-old",
      action_id: "action-old",
      tool_name: "audio_speaker_set_volume"
    }),
    event("old-accepted", 18, "turn_accepted", "上一轮已接收", {
      run_id: "run-old",
      turn_id: "turn-old"
    }),
    event("old-input", 17, "asr_final", "上一轮问题")
  ]);

	assert.equal(projection.stage, "speaking");
	assert.equal(projection.input?.text, "上一轮问题");
	assert.equal(projection.input?.accepted, true);
	assert.equal("rejectedInput" in projection, false);
	assert.equal(projection.run?.id, "run-old");
	assert.equal(projection.reply?.text, "上一轮回答");
	assert.equal(projection.tool?.name, "audio_speaker_set_volume");
});

test("shows a rejected state when no accepted turn exists yet", () => {
	const projection = projectCurrentTurn([
		event("rejected", 30, "voice_rejected", "我", {
			identity: "UNKNOWN",
			decision_reason: "missing_voiceprint_score",
			quality_reason: "ONE_CHAR_FRAGMENT"
		})
	]);

	assert.equal(projection.stage, "rejected");
	assert.equal(projection.input?.accepted, false);
	assert.equal(projection.input?.text, "我");
	assert.equal(projection.reply, null);
});

test("keeps an owner input awaiting Run visible when a newer rejected fragment arrives", () => {
	const projection = projectCurrentTurn([
		event("rejected", 30, "voice_rejected", "运气。", {
			identity: "PARTICIPANT",
			decision_reason: "sentence_score_below_owner_threshold",
			quality_reason: "ACCEPTED"
		}),
		event("old-input", 20, "asr_final", "根据我们刚才说的，你说一下去哪儿比较好。", {
			identity: "OWNER_CONFIRMED"
		})
	]);

	assert.equal(projection.stage, "awaiting_run");
	assert.equal(projection.input?.text, "根据我们刚才说的，你说一下去哪儿比较好。");
	assert.equal(projection.run, null);
});

test("keeps an active owner Run on stage when a participant group observation arrives", () => {
	const projection = projectCurrentTurn([
		event("group-observation", 31, "group_candidate", "检测到参与者候选", {
			state: "OPEN",
			text: "运气。",
			speaker: "PARTICIPANT",
			observation_id: "observation-1"
		}),
		event("rejected", 30, "voice_rejected", "运气。", {
			identity: "PARTICIPANT",
			decision_reason: "sentence_score_below_owner_threshold"
		}),
		event("old-input", 20, "asr_final", "根据我们刚才说的，你说一下去哪儿比较好。")
	]);

	assert.equal(projection.stage, "awaiting_run");
	assert.equal(projection.input?.text, "根据我们刚才说的，你说一下去哪儿比较好。");
	assert.equal(projection.input?.identity, "unverified");
	assert.equal(projection.run, null);
	assert.equal(projection.reply, null);
});

test("separates a later participant observation from an owner turn whose speaker is still active", () => {
  const events = [
    event("group-observation", 35, "group_candidate", "检测到参与者候选", {
      state: "OPEN",
      text: "是的，还是时间错。",
      speaker: "PARTICIPANT",
      observation_id: "observation-1"
    }),
    // Some playback events are not correlated with a Run. This generic event
    // may make the event-only owner projection look completed even while the
    // device still reports that it is playing PCM.
    event("generic-complete", 34, "playback_complete", "快速回复播放完成"),
    event("reply", 33, "agent_reply", "日食是月球运行到太阳和地球中。", {
      run_id: "run-owner",
      delivery_id: "delivery-owner",
      text: "日食是月球运行到太阳和地球中。"
    }),
    event("accepted", 32, "turn_accepted", "本轮已接收", {
      run_id: "run-owner",
      turn_id: "turn-owner"
    }),
    event("owner", 31, "asr_final", "Kitty，帮我用三句话解释什么是日食。", {
      identity: "OWNER",
      owner_score: 0.77
    })
  ];

  const latestInput = projectLatestInputTurn(events);
  const latestAccepted = projectLatestAcceptedTurn(events);

  assert.equal(projectActiveAcceptedTurn(events), null);
  assert.equal(latestInput.stage, "group_recorded");
  assert.equal(latestInput.input?.text, "是的，还是时间错。");
  assert.equal(latestAccepted?.input?.text, "Kitty，帮我用三句话解释什么是日食。");
  assert.equal(latestAccepted?.run?.id, "run-owner");
  assert.equal(latestAccepted?.reply?.text, "日食是月球运行到太阳和地球中。");
});

test("shows a participant group observation when no owner Run is active", () => {
	const projection = projectCurrentTurn([
		event("trailing-fragment", 1_002, "voice_rejected", "嗯", {
			identity: "PARTICIPANT",
			decision_reason: "sentence_score_below_owner_threshold",
			quality_status: "REJECTED"
		}),
		event("group-recorded", 1_000, "group_cue", "已记录群聊内容，不创建回复", {
			text: "我们计划下个月去露营，先把这个计划叫作松果露营742。",
			speaker: "OWNER",
			action: "IGNORE",
			reason_code: "no_wake_word",
			start_normal_run: false
		})
	]);

	assert.equal(projection.stage, "group_recorded");
	assert.equal(projection.input?.text, "我们计划下个月去露营，先把这个计划叫作松果露营742。");
	assert.equal(projection.input?.identity, "OWNER");
	assert.equal(projection.run, null);
});

test("uses an accepted group Cue as the Run input", () => {
	const projection = projectCurrentTurn([
		event("accepted", 33, "turn_accepted", "本轮已接收", {
			client_turn_id: "group-cue-1",
			run_id: "run-group",
			turn_id: "turn-group"
		}),
		event("cue", 32, "group_cue", "主人 Cue 已识别，正在创建回复", {
			client_turn_id: "group-cue-1",
			text: "帮我们总结一下",
			speaker: "OWNER",
			action: "ANSWER",
			start_normal_run: true
		}),
		event("asr", 31, "asr_final", "小土豆，帮我们总结一下")
	]);

	assert.equal(projection.stage, "thinking");
	assert.equal(projection.input?.text, "帮我们总结一下");
	assert.equal(projection.input?.identity, "OWNER");
	assert.equal(projection.run?.id, "run-group");
});

test("does not replace the owner turn with a pending request-to-speak notification", () => {
  const projection = projectCurrentTurn([
    event("request", 33, "group_cue", "小土豆申请发言", {
      action: "REQUEST_TO_SPEAK",
      request_status: "PENDING",
      request_id: "request:participant-1",
      text: "周末去哪里最合适？"
    }),
    event("accepted", 32, "turn_accepted", "本轮已接收", { run_id: "run-owner", turn_id: "turn-owner" }),
    event("owner", 31, "asr_final", "小土豆，推荐一个地点")
  ]);

  assert.equal(projection.input?.text, "小土豆，推荐一个地点");
  assert.equal(projection.run?.id, "run-owner");
  assert.equal(projection.stage, "thinking");
});

test("correlates input, Run, aggregated reply, and tool evidence from one Run", () => {
  const projection = projectCurrentTurn([
    event("reply-2", 28, "agent_reply", "完成。", {
      run_id: "run-new",
      output_id: "output-new",
      delivery_id: "delivery-2",
      text: "完成。"
    }),
    event("reply-1", 27, "agent_reply", "音量已经调整", {
      run_id: "run-new",
      output_id: "output-new",
      delivery_id: "delivery-1",
      text: "音量已经调整"
    }),
    event("action", 26, "action_state", "工具执行中", {
      run_id: "run-new",
      turn_id: "turn-new",
      action_id: "action-new",
      status: "EXECUTING"
    }),
    event("tool", 25, "tool_request", "调用音量工具", {
      run_id: "run-new",
      turn_id: "turn-new",
      action_id: "action-new",
      tool_name: "audio_speaker_set_volume"
    }),
    event("running", 24, "run_state", "Agent RUNNING", {
      run_id: "run-new",
      status: "RUNNING"
    }),
    event("accepted", 23, "turn_accepted", "本轮已接收", {
      run_id: "run-new",
      turn_id: "turn-new"
    }),
    event("input", 22, "asr_final", "把音量调到八十", {
      identity: "OWNER",
      owner_score: 0.88
    }),
    event("old-reply", 10, "agent_reply", "不应出现", {
      run_id: "run-old",
      delivery_id: "old-delivery",
      text: "不应出现"
    })
  ]);

  assert.equal(projection.stage, "speaking");
  assert.equal(projection.input?.text, "把音量调到八十");
  assert.deepEqual(projection.run, {
    id: "run-new",
    turnId: "turn-new",
    acceptedAt: 23,
    status: "RUNNING"
  });
  assert.equal(projection.reply?.text, "音量已经调整完成。");
  assert.deepEqual(projection.tool, {
    eventId: "action",
    at: 26,
    name: "audio_speaker_set_volume",
    actionId: "action-new",
    status: "EXECUTING"
  });
});

test("uses current Run tool state and ignores generic MCP traffic", () => {
  const projection = projectCurrentTurn([
    event("action", 14, "action_state", "动作排队", {
      run_id: "run-1",
      action_id: "action-1",
      status: "QUEUED"
    }),
    event("mcp", 13, "mcp", "Gateway 请求 tools/list", {
      method: "tools/list"
    }),
    event("tool", 12, "tool_request", "调用机器人动作", {
      run_id: "run-1",
      action_id: "action-1",
      tool_name: "build_action_sequence"
    }),
    event("accepted", 11, "turn_accepted", "本轮已接收", {
      run_id: "run-1",
      turn_id: "turn-1"
    }),
    event("input", 10, "asr_final", "向我挥挥手")
  ]);

  assert.equal(projection.stage, "tool_running");
  assert.equal(projection.tool?.name, "build_action_sequence");
  assert.equal(projection.tool?.status, "QUEUED");
});

test("preserves the current reply when playback completes or is interrupted", () => {
  const baseEvents = [
    event("reply", 13, "agent_reply", "这是一条回复", {
      run_id: "run-1",
      delivery_id: "delivery-1",
      text: "这是一条回复"
    }),
    event("accepted", 12, "turn_accepted", "本轮已接收", {
      run_id: "run-1",
      turn_id: "turn-1"
    }),
    event("input", 11, "asr_final", "请回答")
  ];

  const completed = projectCurrentTurn([
    event("complete", 14, "playback_complete", "播放完成"),
    ...baseEvents
  ]);
  assert.equal(completed.stage, "completed");
  assert.equal(completed.reply?.text, "这是一条回复");

  const interrupted = projectCurrentTurn([
    event("interrupt", 14, "playback_interrupt", "播放已打断"),
    ...baseEvents
  ]);
  assert.equal(interrupted.stage, "interrupted");
  assert.equal(interrupted.reply?.text, "这是一条回复");
});

test("keeps the Run in speaking state after model terminal until Gateway settles playback", () => {
  const playing = projectCurrentTurn([
    event("terminal", 16, "turn_terminal", "Agent 模型处理完成", {
      run_id: "run-1",
      status: "SUCCEEDED"
    }),
    event("reply", 15, "agent_reply", "正在播报的回复", {
      run_id: "run-1",
      delivery_id: "delivery-1",
      text: "正在播报的回复"
    }),
    event("accepted", 14, "turn_accepted", "本轮已接收", {
      run_id: "run-1",
      turn_id: "turn-1"
    }),
    event("input", 13, "asr_final", "请回答")
  ]);
  assert.equal(playing.stage, "speaking");

  const settled = projectCurrentTurn([
    event("settled", 17, "turn_settled", "本轮播报已结束", {
      run_id: "run-1",
      status: "SUCCEEDED"
    }),
    event("terminal", 16, "turn_terminal", "Agent 模型处理完成", {
      run_id: "run-1",
      status: "SUCCEEDED"
    }),
    event("reply", 15, "agent_reply", "正在播报的回复", {
      run_id: "run-1",
      delivery_id: "delivery-1",
      text: "正在播报的回复"
    }),
    event("accepted", 14, "turn_accepted", "本轮已接收", {
      run_id: "run-1",
      turn_id: "turn-1"
    }),
    event("input", 13, "asr_final", "请回答")
  ]);
  assert.equal(settled.stage, "completed");
});

test("maps a failed current Run to error without pulling later old events", () => {
  const projection = projectCurrentTurn([
		event("quick-bridge-complete", 14, "playback_complete", "等待语已播放完毕"),
    event("failed", 13, "run_state", "Agent FAILED", {
      run_id: "run-current",
      status: "FAILED"
    }),
    event("accepted", 12, "turn_accepted", "本轮已接收", {
      run_id: "run-current",
      turn_id: "turn-current"
    }),
    event("input", 11, "asr_final", "触发失败"),
    event("old-reply", 10, "agent_reply", "旧回复", {
      run_id: "run-old",
      delivery_id: "old-delivery",
      text: "旧回复"
    })
  ]);

  assert.equal(projection.stage, "error");
  assert.equal(projection.run?.id, "run-current");
  assert.equal(projection.run?.status, "FAILED");
  assert.equal(projection.reply, null);
});
