import assert from "node:assert/strict";
import test from "node:test";

import { projectChatHistory } from "../src/chat-history.ts";

test("projects durable messages chronologically and maps roles for the companion UI", () => {
  const messages = projectChatHistory([
    { message_id: "assistant-1", role: "assistant", message_type: "text", text: "你好，我是 Kitty", created_at: "2026-07-28T08:00:02Z" },
    { message_id: "user-1", role: "user", message_type: "text", text: "  你好  ", created_at: "2026-07-28T08:00:01Z" },
    { message_id: "system-1", role: "system", message_type: "event", text: "已切换角色", created_at: "2026-07-28T08:00:03Z" }
  ]);

  assert.deepEqual(messages.map((message) => [message.role, message.text]), [
    ["user", "你好"],
    ["assistant", "你好，我是 Kitty"],
    ["system", "已切换角色"]
  ]);
});

test("omits partial, empty and duplicate durable revisions", () => {
  const messages = projectChatHistory([
    { message_id: "partial", role: "assistant", message_type: "text", text: "生成中", partial: true },
    { message_id: "final", role: "assistant", message_type: "text", text: "正式回复", created_at: "2026-07-28T08:00:02Z" },
    { message_id: "final", role: "assistant", message_type: "text", text: "不应重复", created_at: "2026-07-28T08:00:03Z" },
    { message_id: "empty", role: "user", message_type: "text", text: "   " },
    { message_id: "unknown", role: "tool", message_type: "text", text: "工具输入" }
  ]);

  assert.deepEqual(messages.map((message) => message.text), ["正式回复"]);
});

test("omits legacy empty-transcript diagnostics and marks participant speech as intercepted", () => {
  const messages = projectChatHistory([
    {
      message_id: "legacy-empty",
      role: "user",
      message_type: "event",
      text: "未识别到有效语音文本",
      created_at: "2026-07-28T08:00:01Z",
      attributes: { diagnostic_kind: "voiceprint_admission", voice_admission_status: "rejected" }
    },
    {
      message_id: "participant",
      role: "user",
      message_type: "event",
      text: "我能使用吗？",
      created_at: "2026-07-28T08:00:02Z",
      attributes: {
        voice_admission_status: "rejected",
        voice_identity: "PARTICIPANT_CONFIRMED",
        voice_decision_reason: "sentence_score_below_owner_threshold"
      }
    },
    {
      message_id: "owner",
      role: "user",
      message_type: "text",
      text: "主人说的话",
      created_at: "2026-07-28T08:00:03Z"
    }
  ]);

  assert.deepEqual(messages.map((message) => [message.role, message.text, message.intercepted]), [
    ["intercepted", "我能使用吗？", true],
    ["user", "主人说的话", false]
  ]);
});

test("omits group-mode observations while preserving one-to-one intercepted uplink", () => {
  const messages = projectChatHistory([
    {
      message_id: "group-observation",
      role: "user",
      message_type: "event",
      text: "群聊里的一句话",
      attributes: {
        voice_admission_status: "rejected",
        history_visibility: "group",
        group_mode_phase: "OPEN"
      }
    },
    {
      message_id: "ordinary-intercepted",
      role: "user",
      message_type: "event",
      text: "普通单人模式的旁人语音",
      attributes: {
        voice_admission_status: "rejected",
        voice_identity: "PARTICIPANT_CONFIRMED",
        voice_decision_reason: "participant_not_allowed"
      }
    }
  ]);

  assert.deepEqual(messages.map((message) => [message.role, message.text]), [
    ["intercepted", "普通单人模式的旁人语音"]
  ]);
});

test("keeps a normal owner Run even when it was created during PRE_OPEN", () => {
  const messages = projectChatHistory([
    {
      message_id: "owner-pre-open",
      role: "user",
      message_type: "text",
      text: "帮我查一下明天上海会不会下雨",
      created_at: "2026-07-28T08:00:01Z",
      attributes: { group_mode_phase: "PRE_OPEN" }
    },
    {
      message_id: "assistant-pre-open",
      role: "assistant",
      message_type: "text",
      text: "我来查一下。",
      created_at: "2026-07-28T08:00:02Z",
      attributes: { group_mode_phase: "OPEN" }
    }
  ]);

  assert.deepEqual(messages.map((message) => message.text), [
    "帮我查一下明天上海会不会下雨",
    "我来查一下。"
  ]);
});

test("keeps the requested recent message limit", () => {
  const messages = projectChatHistory([
    { message_id: "one", role: "user", message_type: "text", text: "一", created_at: "2026-07-28T08:00:01Z" },
    { message_id: "two", role: "assistant", message_type: "text", text: "二", created_at: "2026-07-28T08:00:02Z" },
    { message_id: "three", role: "user", message_type: "text", text: "三", created_at: "2026-07-28T08:00:03Z" }
  ], 2);

  assert.deepEqual(messages.map((message) => message.text), ["二", "三"]);
});
