import assert from "node:assert/strict";
import test from "node:test";

import { projectConversation } from "../src/conversation.ts";

function event(id, at, type, title, raw = undefined) {
  return { id, at, type, title, raw };
}

test("projects one user turn and one aggregated Agent turn", () => {
  const events = [
    event("a6", 7, "agent_reply", "3. **第三条**。", { run_id: "run-1", delivery_id: "d6", text: "3. **第三条**。" }),
    event("a5", 6, "agent_reply", "从数据到安全治理。", { run_id: "run-1", delivery_id: "d5", text: "从数据到安全治理。" }),
    event("a4", 5, "agent_reply", "2. **第二条**，", { run_id: "run-1", delivery_id: "d4", text: "2. **第二条**，" }),
    event("a3", 4, "agent_reply", "6亿，项目落地。", { run_id: "run-1", delivery_id: "d3", text: "6亿，项目落地。" }),
    event("a2", 3, "agent_reply", "1. **第一条203.", { run_id: "run-1", delivery_id: "d2", text: "1. **第一条203." }),
    event("a1", 2, "agent_reply", "三条核心信息：", { run_id: "run-1", delivery_id: "d1", text: "三条核心信息：" }),
    event("u1", 1, "asr_final", "请给我三条信息")
  ];

  const turns = projectConversation(events);
  assert.equal(turns.length, 2);
  assert.deepEqual(turns.map((turn) => turn.role), ["user", "agent"]);
  assert.equal(
    turns[1].text,
    "三条核心信息：\n1. 第一条203.6亿，项目落地。\n2. 第二条，从数据到安全治理。\n3. 第三条。"
  );
});

test("deduplicates delivery events and separates different runs", () => {
  const events = [
    event("r2", 4, "agent_reply", "第二轮", { run_id: "run-2", delivery_id: "delivery-2", text: "第二轮" }),
    event("dup", 3, "agent_reply", "不应重复", { run_id: "run-1", delivery_id: "delivery-1", text: "不应重复" }),
    event("r1", 2, "agent_reply", "第一轮", { run_id: "run-1", delivery_id: "delivery-1", text: "第一轮" }),
    event("u1", 1, "asr_final", "开始")
  ];

  const turns = projectConversation(events);
  assert.deepEqual(turns.map((turn) => turn.text), ["开始", "第一轮", "第二轮"]);
});

test("keeps protocol noise out of conversation and retains one friendly error", () => {
  const events = [
    event("e2", 5, "error", "设备链路发生错误"),
    event("e1", 4, "agent_error", "Agent Runtime 异常"),
    event("p1", 3, "playback_complete", "播放完成"),
    event("t1", 2, "tool_request", "调用工具"),
    event("u1", 1, "voice_rejected", "这句话没有通过")
  ];

  const turns = projectConversation(events);
  assert.equal(turns.length, 2);
  assert.equal(turns[0].label, "未提交");
  assert.equal(turns[1].role, "system");
  assert.match(turns[1].text, /Agent/);
});

test("projects main deltas immediately and replaces the draft with the final reply", () => {
  const streaming = projectConversation([
    event("d2", 3, "agent_delta", "好", { run_id: "run-stream", output_id: "out", lane: "MAIN", delta_seq: 2, text: "好" }),
    event("d1-dup", 2.5, "agent_delta", "你", { run_id: "run-stream", output_id: "out", lane: "MAIN", delta_seq: 1, text: "你" }),
    event("d1", 2, "agent_delta", "你", { run_id: "run-stream", output_id: "out", lane: "MAIN", delta_seq: 1, text: "你" }),
    event("u1", 1, "asr_final", "打个招呼")
  ]);
  assert.equal(streaming.at(-1)?.text, "你好");

  const finalized = projectConversation([
    event("final", 4, "agent_reply", "你好。", { run_id: "run-stream", delivery_id: "delivery", text: "你好。" }),
    event("d2", 3, "agent_delta", "好", { run_id: "run-stream", output_id: "out", lane: "MAIN", delta_seq: 2, text: "好" }),
    event("d1", 2, "agent_delta", "你", { run_id: "run-stream", output_id: "out", lane: "MAIN", delta_seq: 1, text: "你" }),
    event("u1", 1, "asr_final", "打个招呼")
  ]);
  assert.equal(finalized.at(-1)?.text, "你好。");
});
