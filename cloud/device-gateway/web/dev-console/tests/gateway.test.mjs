import assert from "node:assert/strict";
import test from "node:test";

import {
  PCM16FrameCollector,
  VirtualDeviceRuntime,
  microphoneAccessFailureMessage,
  microphoneUnavailableMessage
} from "../src/gateway.ts";

class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  static instances = [];

  constructor(url) {
    this.url = url;
    this.readyState = FakeWebSocket.CONNECTING;
    this.listeners = new Map();
    this.sent = [];
    FakeWebSocket.instances.push(this);
  }

  addEventListener(type, listener) {
    const listeners = this.listeners.get(type) || [];
    listeners.push(listener);
    this.listeners.set(type, listeners);
  }

  close() {
    this.readyState = FakeWebSocket.CLOSING;
  }

  send(data) {
    this.sent.push(data);
  }

  emit(type, event = {}) {
    if (type === "message") this.readyState = FakeWebSocket.OPEN;
    if (type === "close") this.readyState = FakeWebSocket.CLOSED;
    for (const listener of this.listeners.get(type) || []) listener(event);
  }
}

class FakeAudioBufferSource {
  constructor() {
    this.listeners = new Map();
    this.buffer = null;
    this.stopped = false;
  }

  connect() {}
  disconnect() {}
  start(at = 0) { this.startAt = at; }
  stop() {
    if (this.stopped) return;
    this.stopped = true;
    this.emit("ended");
  }
  addEventListener(type, listener) {
    this.listeners.set(type, listener);
  }
  emit(type) {
    this.listeners.get(type)?.();
  }
}

class FakeAudioContext {
  constructor() {
    this.state = "running";
    this.currentTime = 0;
    this.destination = {};
    this.sources = [];
  }

  createGain() {
    return { gain: { value: 0 }, connect() {}, disconnect() {} };
  }
  createBuffer(channels, frames) {
    const data = Array.from({ length: channels }, () => new Float32Array(frames));
    return { getChannelData: (channel) => data[channel] };
  }
  createBufferSource() {
    const source = new FakeAudioBufferSource();
    this.sources.push(source);
    return source;
  }
}

class FakeHTMLAudio {
  static instances = [];

  constructor(url) {
    this.url = url;
    this.volume = 1;
    this.duration = 2.5;
    this.currentTime = 0;
    this.listeners = new Map();
    FakeHTMLAudio.instances.push(this);
  }

  addEventListener(type, listener) {
    this.listeners.set(type, listener);
  }

  emit(type) {
    this.listeners.get(type)?.();
  }

  async play() {}
  pause() {}
}

const config = {
  session_endpoint: "/debug/device/api/session",
  websocket_path: "/debug/device/ws"
};
const identity = {
  device_id: "device-alice",
  product_id: "browser-device",
  agent_id: "phoneclaw"
};

function issuedSession(consoleSessionID, voiceprintMode = "voiceprint") {
  return {
    ...identity,
    websocket_path: "/debug/device/ws",
    console_session_id: consoleSessionID,
    voiceprint_mode: voiceprintMode
  };
}

function callbacks(states, events, observed = {}) {
  return {
    onConnection: (state) => states.push(state),
    onSession: (sessionID) => observed.sessions?.push(sessionID),
    onListening: () => undefined,
    onCapturePhase: () => undefined,
    onEvent: (event) => events.push(event),
    onDeviceState: (state) => observed.deviceStates?.push(state),
    onTTS: () => undefined
  };
}

async function waitForSocket(count) {
  for (let attempt = 0; attempt < 20 && FakeWebSocket.instances.length < count; attempt += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
  assert.equal(FakeWebSocket.instances.length, count);
  return FakeWebSocket.instances[count - 1];
}

async function waitForSentFrame(socket, id) {
  for (let attempt = 0; attempt < 50; attempt += 1) {
    const frame = socket.sent.map((entry) => JSON.parse(entry)).find((entry) => entry.id === id);
    if (frame) return frame;
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
  assert.fail(`timed out waiting for MCP response ${id}`);
}

async function waitForProtocolEvent(events, type) {
  for (let attempt = 0; attempt < 100; attempt += 1) {
    const event = events.find((entry) => entry.type === type);
    if (event) return event;
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
  assert.fail(`timed out waiting for protocol event ${type}`);
}

async function createConnectedRuntime(context, consoleSessionID, configOverrides = {}) {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const events = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async () => ({
    ok: true,
    async json() {
      return issuedSession(consoleSessionID);
    }
  });
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], events));
  const connecting = runtime.connect({ ...config, ...configOverrides }, identity);
  const socket = await waitForSocket(1);
  socket.emit("message", { data: JSON.stringify({ action: "connected", session_id: `gateway-${consoleSessionID}` }) });
  await connecting;
  socket.sent.length = 0;
  return { runtime, socket, events };
}

test("microphone failures provide actionable browser and macOS guidance", () => {
  assert.match(microphoneUnavailableMessage(false), /安全上下文/);
  assert.match(microphoneUnavailableMessage(true), /Chrome 或 Edge/);
  assert.match(microphoneAccessFailureMessage({ name: "NotAllowedError" }), /地址栏允许/);
  assert.match(microphoneAccessFailureMessage({ name: "NotFoundError" }), /未检测到可用麦克风/);
  assert.match(microphoneAccessFailureMessage({ name: "NotReadableError" }), /占用/);
});

test("microphone capture falls back when optional audio processing constraints are unsupported", async (context) => {
  const navigatorDescriptor = Object.getOwnPropertyDescriptor(globalThis, "navigator");
  const requests = [];
  const stream = { getTracks: () => [] };
  Object.defineProperty(globalThis, "navigator", {
    configurable: true,
    value: {
      mediaDevices: {
        async getUserMedia(constraints) {
          requests.push(constraints);
          if (requests.length === 1) {
            const error = new Error("optional constraints unsupported");
            error.name = "OverconstrainedError";
            throw error;
          }
          return stream;
        }
      }
    }
  });
  context.after(() => {
    if (navigatorDescriptor) Object.defineProperty(globalThis, "navigator", navigatorDescriptor);
    else delete globalThis.navigator;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], []));
  assert.equal(await runtime.acquireMicrophone(), stream);
  assert.equal(requests.length, 2);
  assert.equal(requests[0].audio.channelCount.ideal, 1);
  assert.equal(requests[1].audio, true);
});

test("script processor fallback keeps the PCM16 100 ms framing contract", () => {
  const frames = [];
  const collector = new PCM16FrameCollector(16000, (frame) => frames.push(frame));
  collector.push(new Float32Array(800).fill(0.5));
  assert.equal(frames.length, 0);
  collector.push(new Float32Array(800).fill(0.5));
  assert.equal(frames.length, 1);
  assert.equal(frames[0].byteLength, 3200);
  assert.equal(new DataView(frames[0].buffer).getInt16(0, true), 16383);
});

test("half duplex mutes the browser microphone for the complete admitted turn", () => {
  const muted = [];
  const events = [];
  const track = { enabled: true };
  const runtime = new VirtualDeviceRuntime({
    ...callbacks([], events),
    onCaptureMuted: (value) => muted.push(value)
  });
  runtime.captureStream = { getAudioTracks: () => [track] };

  runtime.setDuplexMode("half_duplex");
  runtime.handleDebugEvent({ action: "debug", data: {
    kind: "asr", asr_type: "utterance_committed", text: "第一句话", should_submit: true
  } });
  assert.equal(track.enabled, false);
  assert.deepEqual(muted, [true]);
  assert.ok(events.some((event) => event.type === "half_duplex_capture_paused"));

  runtime.handleDebugEvent({ action: "debug", data: { kind: "turn_accepted", run_id: "run-1" } });
  runtime.handleDebugEvent({ action: "debug", data: { kind: "terminal", run_id: "run-1", status: "RUN_COMPLETED" } });
  assert.equal(track.enabled, false, "model terminal must not reopen capture before final TTS playback");

  runtime.handleDebugEvent({ action: "debug", data: { kind: "turn_settled", run_id: "run-1", status: "RUN_COMPLETED" } });
  assert.equal(track.enabled, true);
  assert.deepEqual(muted, [true, false]);
  assert.ok(events.some((event) => event.type === "half_duplex_turn_settled"));

  runtime.state.playback = "playing";
  runtime.syncCaptureMutedByPlayback();
  assert.equal(track.enabled, false, "unsolicited control TTS remains protected by playback muting");
  runtime.setDuplexMode("full_duplex");
  assert.equal(track.enabled, true);
  assert.deepEqual(muted, [true, false, true, false]);
  assert.ok(events.some((event) => event.type === "half_duplex_capture_resumed"));
});

test("Gateway audio errors stop an active browser capture and expose the cause", async (context) => {
  const windowDescriptor = Object.getOwnPropertyDescriptor(globalThis, "window");
  Object.defineProperty(globalThis, "window", {
    configurable: true,
    value: { clearTimeout, setTimeout },
  });
  context.after(() => {
    if (windowDescriptor) {
      Object.defineProperty(globalThis, "window", windowDescriptor);
    } else {
      delete globalThis.window;
    }
  });

  const phases = [];
  const events = [];
  const track = { stopped: false, stop() { this.stopped = true; } };
  const runtime = new VirtualDeviceRuntime({
    ...callbacks([], events),
    onCapturePhase: (phase) => phases.push(phase)
  });
  runtime.capturePhase = "streaming";
  runtime.audioFramesReady = true;
  runtime.captureStream = { getTracks: () => [track] };

  await runtime.handleMessage(JSON.stringify({
    action: "error",
    message: "Agent audio stream: Speech Identity is unavailable"
  }));

  assert.equal(runtime.capturePhase, "idle");
  assert.equal(runtime.audioFramesReady, false);
  assert.equal(track.stopped, true);
  assert.deepEqual(phases, ["idle"]);
  const errorEvent = events.find((event) => event.type === "error");
  assert.equal(errorEvent?.direction, "down");
  assert.equal(errorEvent?.title, "设备链路发生错误");
  assert.equal(errorEvent?.detail, "Agent audio stream: Speech Identity is unavailable");
  assert.equal(errorEvent?.tone, "danger");
});

test("PCM stream playback starts on the first binary frame and reports completion", async (context) => {
  const audioContextDescriptor = Object.getOwnPropertyDescriptor(globalThis, "AudioContext");
  globalThis.AudioContext = FakeAudioContext;
  context.after(() => {
    if (audioContextDescriptor) Object.defineProperty(globalThis, "AudioContext", audioContextDescriptor);
    else delete globalThis.AudioContext;
  });

  const { runtime, socket, events } = await createConnectedRuntime(context, "devtab-pcm");
  socket.emit("message", {
    data: JSON.stringify({
      action: "pcm_stream",
      event: "start",
      stream_id: "pcm-stream-1",
      delivery_id: "delivery-1",
      format: { encoding: "PCM_S16LE", sample_rate_hz: 24000, channel_count: 1, bits_per_sample: 16 }
    })
  });
  assert.equal(runtime.state.playback, "loading");

  socket.emit("message", { data: new Int16Array([1200, -1200, 600, -600]).buffer });
  assert.equal(runtime.state.playback, "playing");
  assert.ok(events.some((event) => event.type === "pcm_stream"));
  const started = JSON.parse(socket.sent.at(-1));
  assert.equal(started.action, "playback");
  assert.equal(started.delivery_id, "delivery-1");
  assert.equal(started.state, "started");
  assert.equal(typeof started.occurred_unix_ms, "number");

  socket.emit("message", { data: JSON.stringify({ action: "pcm_stream", event: "end", stream_id: "pcm-stream-1", delivery_id: "delivery-1" }) });
  runtime.audioContext.sources[0].emit("ended");
  assert.equal(runtime.state.playback, "completed");
  const completed = JSON.parse(socket.sent.at(-1));
  assert.equal(completed.action, "playback");
  assert.equal(completed.delivery_id, "delivery-1");
  assert.equal(completed.state, "completed");
});

test("PCM stream cancellation reports terminal feedback before the next reply", async (context) => {
  const audioContextDescriptor = Object.getOwnPropertyDescriptor(globalThis, "AudioContext");
  globalThis.AudioContext = FakeAudioContext;
  context.after(() => {
    if (audioContextDescriptor) Object.defineProperty(globalThis, "AudioContext", audioContextDescriptor);
    else delete globalThis.AudioContext;
  });

  const { runtime, socket } = await createConnectedRuntime(context, "devtab-pcm-cancel");
  socket.emit("message", {
    data: JSON.stringify({
      action: "pcm_stream",
      event: "start",
      stream_id: "pcm-stream-cancel",
      delivery_id: "delivery-cancel",
      format: { encoding: "PCM_S16LE", sample_rate_hz: 24000, channel_count: 1, bits_per_sample: 16 }
    })
  });
  socket.emit("message", { data: new Int16Array([1200, -1200]).buffer });
  socket.sent.length = 0;

  socket.emit("message", {
    data: JSON.stringify({
      action: "pcm_stream",
      event: "cancel",
      stream_id: "pcm-stream-cancel",
      delivery_id: "delivery-cancel",
      reason_code: "USER_BARGE_IN"
    })
  });

  assert.equal(runtime.state.playback, "stopped");
  assert.deepEqual(JSON.parse(socket.sent.at(-1)), {
    action: "playback",
    delivery_id: "delivery-cancel",
    state: "cancelled",
    occurred_unix_ms: JSON.parse(socket.sent.at(-1)).occurred_unix_ms,
    reason_code: "USER_BARGE_IN"
  });
});

test("PCM sentence streams from the same response play in order without cancelling each other", async (context) => {
  const audioContextDescriptor = Object.getOwnPropertyDescriptor(globalThis, "AudioContext");
  globalThis.AudioContext = FakeAudioContext;
  context.after(() => {
    if (audioContextDescriptor) Object.defineProperty(globalThis, "AudioContext", audioContextDescriptor);
    else delete globalThis.AudioContext;
  });

  const { runtime, socket } = await createConnectedRuntime(context, "devtab-pcm-sequence");
  const start = (streamID, deliveryID) => socket.emit("message", { data: JSON.stringify({
    action: "pcm_stream",
    event: "start",
    stream_id: streamID,
    delivery_id: deliveryID,
    cid: "cid-one-response",
    rid: "rid-one-response",
    playback_generation: 7,
    format: { encoding: "PCM_S16LE", sample_rate_hz: 24000, channel_count: 1, bits_per_sample: 16 }
  }) });
  const end = (streamID, deliveryID) => socket.emit("message", { data: JSON.stringify({
    action: "pcm_stream", event: "end", stream_id: streamID, delivery_id: deliveryID
  }) });

  start("pcm-stream-1", "delivery-1");
  socket.emit("message", { data: new Int16Array(2400).buffer });
  end("pcm-stream-1", "delivery-1");
  start("pcm-stream-2", "delivery-2");
  socket.emit("message", { data: new Int16Array(2400).buffer });
  end("pcm-stream-2", "delivery-2");

  assert.equal(runtime.audioContext.sources[0].stopped, false);
  assert.ok(runtime.audioContext.sources[1].startAt >= 0.1,
    "the next sentence must be scheduled after the previous sentence");
  const feedbackBeforeCompletion = socket.sent.map((entry) => JSON.parse(entry)).filter((entry) => entry.action === "playback");
  assert.deepEqual(feedbackBeforeCompletion.map((entry) => [entry.delivery_id, entry.state]), [
    ["delivery-1", "started"],
    ["delivery-2", "started"]
  ]);

  runtime.audioContext.sources[0].emit("ended");
  assert.equal(runtime.state.playback, "playing");
  runtime.audioContext.sources[1].emit("ended");
  assert.equal(runtime.state.playback, "completed");
  const feedback = socket.sent.map((entry) => JSON.parse(entry)).filter((entry) => entry.action === "playback");
  assert.deepEqual(feedback.map((entry) => [entry.delivery_id, entry.state]), [
    ["delivery-1", "started"],
    ["delivery-2", "started"],
    ["delivery-1", "completed"],
    ["delivery-2", "completed"]
  ]);
});

test("a newer playback generation cancels unfinished PCM from the old response", async (context) => {
  const audioContextDescriptor = Object.getOwnPropertyDescriptor(globalThis, "AudioContext");
  globalThis.AudioContext = FakeAudioContext;
  context.after(() => {
    if (audioContextDescriptor) Object.defineProperty(globalThis, "AudioContext", audioContextDescriptor);
    else delete globalThis.AudioContext;
  });

  const { runtime, socket } = await createConnectedRuntime(context, "devtab-pcm-generation");
  const startFrame = (streamID, deliveryID, playbackGeneration) => ({
    action: "pcm_stream", event: "start", stream_id: streamID, delivery_id: deliveryID,
    cid: `cid-${playbackGeneration}`, rid: `rid-${playbackGeneration}`, playback_generation: playbackGeneration,
    format: { encoding: "PCM_S16LE", sample_rate_hz: 24000, channel_count: 1, bits_per_sample: 16 }
  });

  socket.emit("message", { data: JSON.stringify(startFrame("pcm-old", "delivery-old", 7)) });
  socket.emit("message", { data: new Int16Array(2400).buffer });
  socket.emit("message", { data: JSON.stringify({
    action: "pcm_stream", event: "end", stream_id: "pcm-old", delivery_id: "delivery-old"
  }) });
  socket.sent.length = 0;
  socket.emit("message", { data: JSON.stringify(startFrame("pcm-new", "delivery-new", 8)) });

  assert.equal(runtime.audioContext.sources[0].stopped, true);
  const cancelled = socket.sent.map((entry) => JSON.parse(entry)).find((entry) =>
    entry.action === "playback" && entry.delivery_id === "delivery-old");
  assert.equal(cancelled?.state, "cancelled");
  assert.equal(cancelled?.reason_code, "新回复替换旧播放");
  assert.equal(runtime.state.playback, "loading");
});

test("URL TTS playback reports delivery-scoped started and completed terminals", async (context) => {
  const audioDescriptor = Object.getOwnPropertyDescriptor(globalThis, "Audio");
  globalThis.Audio = FakeHTMLAudio;
  FakeHTMLAudio.instances = [];
  context.after(() => {
    if (audioDescriptor) Object.defineProperty(globalThis, "Audio", audioDescriptor);
    else delete globalThis.Audio;
  });

  const { socket } = await createConnectedRuntime(context, "devtab-url-tts");
  globalThis.window.atob = (value) => Buffer.from(value, "base64").toString("binary");
  socket.emit("message", {
    data: JSON.stringify({
      action: "result",
      delivery_id: "delivery-url-1",
      data: {
        sub: "tts",
        content: Buffer.from("https://example.test/reply.wav").toString("base64")
      }
    })
  });
  await new Promise((resolve) => setTimeout(resolve, 0));

  const audio = FakeHTMLAudio.instances.at(-1);
  assert.ok(audio);
  audio.emit("playing");
  const started = JSON.parse(socket.sent.at(-1));
  assert.equal(started.action, "playback");
  assert.equal(started.delivery_id, "delivery-url-1");
  assert.equal(started.state, "started");

  audio.emit("ended");
  const completed = JSON.parse(socket.sent.at(-1));
  assert.equal(completed.action, "playback");
  assert.equal(completed.delivery_id, "delivery-url-1");
  assert.equal(completed.state, "completed");
});

test("voiceprint capture waits for an explicit user completion action", () => {
  const runtime = new VirtualDeviceRuntime(callbacks([], []));
  let completed = 0;
  runtime.finishVoiceprintCaptureRequest = () => { completed += 1; };

  assert.equal(runtime.finishVoiceprintCapture(), true);
  assert.equal(completed, 1);
  assert.equal(runtime.finishVoiceprintCapture(), false, "a second click must not submit the same recording twice");
});

test("ending a conversation stops active playback and suppresses a late TTS frame", async (context) => {
  const { runtime, socket, events } = await createConnectedRuntime(context, "devtab-stop-conversation");
  const audio = {
    paused: false,
    currentTime: 12,
    pause() { this.paused = true; }
  };
  runtime.playbackAudio = audio;
  runtime.state.playback = "playing";

  await runtime.stopConversation();

  assert.equal(audio.paused, true);
  assert.equal(audio.currentTime, 0);
  assert.equal(runtime.state.playback, "stopped");
  assert.deepEqual(JSON.parse(socket.sent.at(-2)), {
    action: "cancel",
    reason_code: "CONVERSATION_ENDED"
  });
  assert.deepEqual(JSON.parse(socket.sent.at(-1)), {
    action: "playback",
    params: { state: "stopped", reason: "连续对话已结束" }
  });

  socket.sent.length = 0;
  globalThis.window.atob = (value) => Buffer.from(value, "base64").toString("binary");
  socket.emit("message", {
    data: JSON.stringify({
      action: "result",
      data: {
        sub: "tts",
        content: Buffer.from("https://example.test/reply.mp3").toString("base64")
      }
    })
  });

  await waitForProtocolEvent(events, "tts_suppressed");
  assert.deepEqual(JSON.parse(socket.sent.at(-1)), {
    action: "playback",
    params: { state: "stopped", reason: "连续对话已结束" }
  });
});

test("connect posts the selected identity policy and releases exactly that console session", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const requests = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async (url, options = {}) => {
    requests.push({ url, options });
    if (options.method === "DELETE") return { ok: true };
    return {
      ok: true,
      async json() {
        return issuedSession("devtab-identity", "asr_only");
      }
    };
  };
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], []));
  const connecting = runtime.connect(config, {
    device_id: " device-alice ",
    product_id: " browser-device ",
    agent_id: " phoneclaw "
  }, "asr_only");
  const socket = await waitForSocket(1);

  assert.equal(requests[0].url, config.session_endpoint);
  assert.equal(requests[0].options.method, "POST");
  assert.equal(requests[0].options.headers["Content-Type"], "application/json");
  assert.deepEqual(JSON.parse(requests[0].options.body), { ...identity, voiceprint_mode: "asr_only" });

  socket.emit("message", { data: JSON.stringify({ action: "connected" }) });
  assert.equal(await connecting, "devtab-identity");
  await runtime.disconnect();

  assert.equal(requests[1].options.method, "DELETE");
  assert.equal(requests[1].options.headers["X-Device-Gateway-Dev-Session"], "devtab-identity");
});

test("connect rejects a mismatched issued identity and releases its credential", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const requests = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async (_url, options = {}) => {
    requests.push(options);
    if (options.method === "DELETE") return { ok: true };
    return {
      ok: true,
      async json() {
        return { ...issuedSession("devtab-mismatch"), agent_id: "another-agent" };
      }
    };
  };
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], []));
  await assert.rejects(runtime.connect(config, identity), /身份与当前配置不一致/);
  assert.equal(FakeWebSocket.instances.length, 0);
  assert.equal(requests.at(-1).method, "DELETE");
  assert.equal(requests.at(-1).headers["X-Device-Gateway-Dev-Session"], "devtab-mismatch");
});

test("a server-side device lease race surfaces its message and releases the credential", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const requests = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async (_url, options = {}) => {
    requests.push(options);
    if (options.method === "DELETE") return { ok: true };
    return {
      ok: true,
      async json() {
        return issuedSession("devtab-device-race");
      }
    };
  };
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], []));
  const connecting = runtime.connect(config, identity);
  const socket = await waitForSocket(1);
  socket.emit("message", {
    data: JSON.stringify({
      action: "error",
      code: "dev_console_device_in_use",
      message: "虚拟设备 device-alice 已在线，请换一个 Device ID 后重试"
    })
  });

  await assert.rejects(connecting, /device-alice 已在线/);
  assert.equal(requests.at(-1).method, "DELETE");
  assert.equal(requests.at(-1).headers["X-Device-Gateway-Dev-Session"], "devtab-device-race");
});

test("a superseded WebSocket cannot clear or feed the new device session", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const states = [];
  const events = [];
  let issuedSessions = 0;
  const releasedSessions = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async (_url, options = {}) => {
    if (options.method === "DELETE") {
      releasedSessions.push(options.headers["X-Device-Gateway-Dev-Session"]);
      return { ok: true };
    }
    issuedSessions += 1;
    return {
      ok: true,
      async json() {
        return issuedSession(`devtab-${issuedSessions}`);
      }
    };
  };
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks(states, events));
  const firstConnect = runtime.connect(config, identity);
  const firstSocket = await waitForSocket(1);
  firstSocket.emit("message", { data: JSON.stringify({ action: "connected" }) });
  assert.equal(await firstConnect, "devtab-1");

  await runtime.disconnect();
  assert.deepEqual(releasedSessions, ["devtab-1"]);
  const secondConnect = runtime.connect(config, identity);
  const secondSocket = await waitForSocket(2);
  secondSocket.emit("message", { data: JSON.stringify({ action: "connected" }) });
  assert.equal(await secondConnect, "devtab-2");

  const eventCount = events.length;
  firstSocket.emit("message", { data: JSON.stringify({ action: "error", message: "stale" }) });
  firstSocket.emit("error");
  firstSocket.emit("close");

  assert.equal(states.at(-1), "online");
  assert.equal(events.length, eventCount);
  assert.equal(await runtime.connect(config, identity), "devtab-2");
  assert.equal(issuedSessions, 2);
});

test("a clean close before the connected frame rejects the handshake", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  const requests = [];
  globalThis.fetch = async (_url, options = {}) => {
    requests.push(options);
    if (options.method === "DELETE") return { ok: true };
    return {
      ok: true,
      async json() {
        return issuedSession("devtab-pending");
      }
    };
  };
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], []));
  const connecting = runtime.connect(config, identity);
  const socket = await waitForSocket(1);
  socket.emit("close");
  await assert.rejects(connecting, /握手完成前关闭/);
  assert.equal(requests.at(-1).method, "DELETE");
  assert.equal(requests.at(-1).headers["X-Device-Gateway-Dev-Session"], "devtab-pending");
});

test("an established connection automatically reissues its credential and reconnects", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const nativeSetTimeout = setTimeout;
  const states = [];
  const events = [];
  const consoleSessions = [];
  const requests = [];
  let issuedSessions = 0;

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout(callback, delay) {
      return nativeSetTimeout(callback, delay === 1000 ? 0 : delay);
    },
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async (_url, options = {}) => {
    requests.push(options);
    if (options.method === "DELETE") return { ok: true };
    issuedSessions += 1;
    return {
      ok: true,
      async json() {
        return issuedSession(`devtab-reconnect-${issuedSessions}`);
      }
    };
  };
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime({
    ...callbacks(states, events),
    onConsoleSession: (sessionID) => consoleSessions.push(sessionID)
  });
  const connecting = runtime.connect(config, identity);
  const firstSocket = await waitForSocket(1);
  firstSocket.emit("message", { data: JSON.stringify({ action: "connected", session_id: "gateway-first" }) });
  await connecting;

  firstSocket.emit("close");
  const secondSocket = await waitForSocket(2);
  assert.equal(new URL(secondSocket.url).searchParams.get("console_session_id"), "devtab-reconnect-2");
  secondSocket.emit("message", { data: JSON.stringify({ action: "connected", session_id: "gateway-second" }) });
  await waitForProtocolEvent(events, "reconnect");

  assert.equal(states.at(-1), "online");
  assert.equal(consoleSessions.at(-1), "devtab-reconnect-2");
  assert.equal(requests.filter((request) => request.method === "DELETE").length, 1);
  assert.ok(events.some((event) => event.type === "reconnect_scheduled"));
  await runtime.disconnect();
});

test("an online device refreshes its credential without reconnecting", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const nativeSetTimeout = setTimeout;
  const requests = [];
  const events = [];
  let refreshTimer = null;

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout(callback, delay) {
      if (delay > 10000) {
        refreshTimer = callback;
        return 9001;
      }
      return nativeSetTimeout(callback, delay);
    },
    clearTimeout(timer) {
      if (timer !== 9001) clearTimeout(timer);
    }
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async (url, options = {}) => {
    requests.push({ url, options });
    if (options.method === "DELETE") return { ok: true };
    if (url === "/debug/device/api/session/refresh") {
      return {
        ok: true,
        async json() {
          return {
            console_session_id: "devtab-refresh",
            expires_at: new Date(Date.now() + 120000).toISOString()
          };
        }
      };
    }
    return {
      ok: true,
      async json() {
        return {
          ...issuedSession("devtab-refresh"),
          expires_at: new Date(Date.now() + 60000).toISOString()
        };
      }
    };
  };
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], events));
  const connecting = runtime.connect({
    ...config,
    session_refresh_endpoint: "/debug/device/api/session/refresh"
  }, identity);
  const socket = await waitForSocket(1);
  socket.emit("message", { data: JSON.stringify({ action: "connected", session_id: "gateway-refresh" }) });
  await connecting;
  assert.equal(typeof refreshTimer, "function");
  refreshTimer();
  await waitForProtocolEvent(events, "credential_refreshed");

  const refreshRequest = requests.find((request) => request.url === "/debug/device/api/session/refresh");
  assert.equal(refreshRequest.options.method, "POST");
  assert.equal(refreshRequest.options.headers["X-Device-Gateway-Dev-Session"], "devtab-refresh");
  assert.equal(FakeWebSocket.instances.length, 1);
  await runtime.disconnect();
});

test("a duplicate virtual device rejection surfaces the server message", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async () => ({
    ok: true,
    async json() {
      return issuedSession("devtab-duplicate");
    }
  });
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], []));
  const connecting = runtime.connect(config, identity);
  const socket = await waitForSocket(1);
  socket.emit("message", {
    data: JSON.stringify({
      action: "error",
      code: "dev_console_device_in_use",
      message: "虚拟设备 device-001 已在另一个标签页中启动"
    })
  });
  await assert.rejects(connecting, /另一个标签页中启动/);
});

test("the connected session and MCP volume update belong to the target tab", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const states = [];
  const events = [];
  const sessions = [];
  const deviceStates = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async () => ({
    ok: true,
    async json() {
      return issuedSession("devtab-target");
    }
  });
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks(states, events, { sessions, deviceStates }));
  const connecting = runtime.connect(config, identity);
  const socket = await waitForSocket(1);
  socket.emit("message", { data: JSON.stringify({ action: "connected", session_id: "sess-target" }) });
  assert.equal(await connecting, "devtab-target");
  assert.equal(sessions.at(-1), "sess-target");

  socket.sent.length = 0;
  socket.emit("message", {
    data: JSON.stringify({
      action: "mcp",
      data: {
        id: "set-volume-1",
        method: "tools/call",
        params: { name: "audio_speaker_set_volume", arguments: { volume: 30 } }
      }
    })
  });
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(deviceStates.at(-1).volume, 30);
  const sent = socket.sent.map((frame) => JSON.parse(frame));
  const acknowledgement = sent.find((frame) => frame.id === "set-volume-1");
  assert.equal(acknowledgement.result.volume, 30);
  assert.equal(sent.some((frame) => frame.type === "status"), false, "MCP state projection must not echo a device status");
});

test("manual and shared volume state use status reporting and monotonic versions", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const deviceStates = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async () => ({
    ok: true,
    async json() {
      return issuedSession("devtab-state");
    }
  });
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], [], { deviceStates }));
  const connecting = runtime.connect(config, identity);
  const socket = await waitForSocket(1);
  socket.emit("message", { data: JSON.stringify({ action: "connected", session_id: "sess-state" }) });
  await connecting;
  socket.sent.length = 0;

  runtime.playbackAudio = { volume: 0.64 };
  runtime.setLocalVolume(45, true);
  assert.equal(deviceStates.at(-1).volume, 45);
  assert.equal(runtime.playbackAudio.volume, 0.45);
  assert.deepEqual(JSON.parse(socket.sent.at(-1)), {
    type: "status",
    data: { type: "STATUS_SPEAKER_VOLUME", value: "45" }
  });

  assert.equal(runtime.syncReportedStatus({ volume: 52, reported_status_version: 5 }), true);
  assert.equal(deviceStates.at(-1).volume, 52);
  assert.equal(runtime.playbackAudio.volume, 0.52);

  socket.emit("message", {
    data: JSON.stringify({ action: "device_state", data: { volume: 30, version: 6 } })
  });
  await Promise.resolve();
  assert.equal(deviceStates.at(-1).volume, 30);
  assert.equal(runtime.playbackAudio.volume, 0.3);

  socket.emit("message", {
    data: JSON.stringify({ action: "device_state", data: { volume: 64, version: 5 } })
  });
  await Promise.resolve();
  assert.equal(deviceStates.at(-1).volume, 30, "an older shared snapshot must not roll the volume back");
  assert.equal(runtime.playbackAudio.volume, 0.3);
});

test("tools/list advertises the browser virtual build_action_sequence capability", async (context) => {
  const { socket } = await createConnectedRuntime(context, "devtab-action-catalog");
  socket.emit("message", {
    data: JSON.stringify({
      action: "mcp",
      data: { id: "list-actions", method: "tools/list", params: {} }
    })
  });

  const response = await waitForSentFrame(socket, "list-actions");
  const tool = response.result.tools.find((entry) => entry.name === "build_action_sequence");
  assert.ok(tool);
  assert.match(tool.description, /浏览器虚拟设备/);
  assert.deepEqual(tool.inputSchema.required, ["desc", "actions", "emotion"]);
  assert.equal(tool.inputSchema.additionalProperties, false);
  assert.equal(response.result.tools.some((entry) => entry.name === "shared_canvas_start"), false);
});

test("tools/list advertises Shared Canvas only when the Gateway enables it", async (context) => {
  const { socket } = await createConnectedRuntime(context, "devtab-canvas-catalog", {
    shared_canvas: {
      available: true,
      tool_endpoint: "/debug/device/api/shared-canvas/tool"
    }
  });
  socket.emit("message", {
    data: JSON.stringify({
      action: "mcp",
      data: { id: "list-canvas", method: "tools/list", params: {} }
    })
  });

  const response = await waitForSentFrame(socket, "list-canvas");
  const names = response.result.tools.map((entry) => entry.name);
  assert.deepEqual(names.filter((name) => name.startsWith("shared_canvas_")), [
    "shared_canvas_start",
    "shared_canvas_inspect",
    "shared_canvas_edit",
    "shared_canvas_control"
  ]);
  const startTool = response.result.tools.find((entry) => entry.name === "shared_canvas_start");
  assert.equal(startTool.inputSchema.properties.duration_seconds.minimum, 30);
  assert.equal(startTool.inputSchema.properties.duration_seconds.maximum, 90);
  assert.deepEqual(startTool.inputSchema.properties.style.enum, ["sketch", "storybook", "ink", "pastel"]);
  assert.match(startTool.description, /动态语义笔画/);
  assert.match(
    startTool.inputSchema.properties.objects.items.properties.primitives.description,
    /semanticLabel.*semanticPath/,
  );
  const primitiveSchema = startTool.inputSchema.properties.objects.items.properties.primitives.items;
  assert.deepEqual(primitiveSchema.properties.type.enum, ["ellipse", "rect", "line", "polyline", "bezier", "text", "stroke"]);
  assert.equal(primitiveSchema.properties.strokeWidth.description, "0.5..48");
  assert.match(primitiveSchema.description, /4、7、10/);
  assert.ok(JSON.stringify(primitiveSchema).length < 3000, "device tool schema must stay small enough for model providers");
  const editTool = response.result.tools.find((entry) => entry.name === "shared_canvas_edit");
  assert.match(editTool.description, /新增未知特征/);
});

test("build_action_sequence queues a virtual response then emits ordered joint evidence", async (context) => {
  const { socket, events } = await createConnectedRuntime(context, "devtab-action-sequence");
  const actions = "1 -15 5000 4000|2 30 10 0|3 180 10 0|4 0 10 0|5 0 10 0|6 90 10 0";
  socket.emit("message", {
    data: JSON.stringify({
      action: "mcp",
      data: {
        id: "action-sequence-1",
        method: "tools/call",
        params: {
          name: "build_action_sequence",
          arguments: { desc: "依次活动六个关节", actions, emotion: "开心" }
        }
      }
    })
  });

  const response = await waitForSentFrame(socket, "action-sequence-1");
  assert.equal(response.result.tool, "build_action_sequence");
  assert.equal(response.result.execution_state, "queued");
  assert.equal(response.result.virtual_device, true);
  assert.equal(response.result.queued_action_count, 6);
  assert.equal(Number.isInteger(response.result.trace_token), true);
  assert.equal(response.result.trace_token > 0, true);
  assert.match(response.result.message, /不代表物理执行/);

  await waitForProtocolEvent(events, "device_action_complete");
  const actionEvents = events.filter((event) => event.type.startsWith("device_action_"));
  assert.deepEqual(actionEvents.map((event) => event.type), [
    "device_action_queued",
    "device_action_result",
    "device_action_result",
    "device_action_result",
    "device_action_result",
    "device_action_result",
    "device_action_result",
    "device_action_complete"
  ]);
  const results = actionEvents.filter((event) => event.type === "device_action_result");
  assert.deepEqual(results.map((event) => event.raw.action_index), [0, 1, 2, 3, 4, 5]);
  assert.deepEqual(results.map((event) => event.raw.joint_id), [1, 2, 3, 4, 5, 6]);
  const { trace_token: traceToken, completed_at_tick: completedAtTick, ...firstResult } = results[0].raw;
  assert.deepEqual(firstResult, {
    call_id: "action-sequence-1",
    source: "browser_virtual_device",
    confirmed: true,
    virtual_device: true,
    action_index: 0,
    joint_id: 1,
    target_angle: -15,
    move_time_ms: 5000,
    wait_time_ms: 4000,
    status: "success",
    error_code: 0
  });
  assert.equal(traceToken, response.result.trace_token);
  assert.equal(Number.isInteger(completedAtTick), true);
  assert.equal(results.every((event) => event.raw.trace_token === traceToken), true);
  assert.equal(results.every((event) => Number.isInteger(event.raw.completed_at_tick)), true);

  const reports = socket.sent
    .map((entry) => JSON.parse(entry))
    .filter((entry) => entry.type === "event" && entry.data?.type === "EVENT_MCP_ACTION_RESULT");
  assert.equal(reports.length, 6);
  const reportedResults = reports.map((entry) => JSON.parse(entry.data.msg));
  assert.deepEqual(reportedResults.map((result) => result.action_index), [0, 1, 2, 3, 4, 5]);
  assert.equal(reportedResults.every((result) => result.trace_token === traceToken), true);
  assert.equal(reportedResults.every((result) => Number.isInteger(result.completed_at_tick)), true);
  assert.match(actionEvents.at(-1).detail, /不代表物理关节执行/);
});

test("ending a conversation cancels queued browser virtual actions", async (context) => {
  const { runtime, socket, events } = await createConnectedRuntime(context, "devtab-action-cancel");
  socket.emit("message", {
    data: JSON.stringify({
      action: "mcp",
      data: {
        id: "action-cancel-1",
        method: "tools/call",
        params: {
          name: "build_action_sequence",
          arguments: { desc: "缓慢抬头", actions: "1 10 500 0", emotion: "认真" }
        }
      }
    })
  });

  await waitForProtocolEvent(events, "device_action_queued");
  await runtime.stopConversation();
  await waitForProtocolEvent(events, "device_action_cancelled");
  await new Promise((resolve) => setTimeout(resolve, 550));

  assert.equal(events.filter((event) => event.type === "device_action_result").length, 0);
  assert.equal(events.filter((event) => event.type === "device_action_complete").length, 0);
  assert.match(events.find((event) => event.type === "device_action_cancelled")?.detail || "", /连续对话已结束/);
});

test("build_action_sequence strictly rejects malformed or unsafe action fields", async (context) => {
  const { socket, events } = await createConnectedRuntime(context, "devtab-action-validation");
  const valid = { desc: "测试动作", actions: "1 0 100 0", emotion: "平静" };
  const cases = [
    { name: "missing field", arguments: { ...valid, actions: "1 0 100" }, match: /exactly 4 fields/ },
    { name: "joint outside six", arguments: { ...valid, actions: "7 0 100 0" }, match: /joint_id/ },
    { name: "angle outside joint range", arguments: { ...valid, actions: "1 16 100 0" }, match: /between -15 and 15/ },
    { name: "fractional duration", arguments: { ...valid, actions: "1 0 100.5 0" }, match: /non-negative integer/ },
    { name: "negative duration", arguments: { ...valid, actions: "1 0 100 -1" }, match: /non-negative integer/ },
    { name: "excessive duration", arguments: { ...valid, actions: "1 0 60001 0" }, match: /between 0 and 60000/ },
    { name: "non-string actions", arguments: { ...valid, actions: [{ id: 1, angle: 0, move: 100, wait: 0 }] }, match: /non-empty string/ },
    { name: "missing description", arguments: { actions: valid.actions, emotion: valid.emotion }, match: /desc/ }
  ];

  for (let index = 0; index < cases.length; index += 1) {
    const testCase = cases[index];
    const id = `invalid-action-${index}`;
    socket.emit("message", {
      data: JSON.stringify({
        action: "mcp",
        data: { id, method: "tools/call", params: { name: "build_action_sequence", arguments: testCase.arguments } }
      })
    });
    const response = await waitForSentFrame(socket, id);
    assert.equal(response.error.code, 2, testCase.name);
    assert.match(response.error.message, testCase.match, testCase.name);
  }
  assert.equal(events.some((event) => event.type === "device_action_queued"), false);
});

test("a duplicate build_action_sequence command id reuses the ACK without executing twice", async (context) => {
  const { socket, events } = await createConnectedRuntime(context, "devtab-action-dedup");
  const frame = {
    action: "mcp",
    data: {
      id: "action-dedup-1",
      method: "tools/call",
      params: {
        name: "build_action_sequence",
        arguments: { desc: "点头", actions: "1 10 100 20|1 0 100 20", emotion: "认真" }
      }
    }
  };

  socket.emit("message", { data: JSON.stringify(frame) });
  socket.emit("message", { data: JSON.stringify(frame) });
  await waitForSentFrame(socket, "action-dedup-1");
  await waitForProtocolEvent(events, "device_action_complete");
  await new Promise((resolve) => setTimeout(resolve, 75));

  assert.equal(events.filter((event) => event.type === "device_action_queued").length, 1);
  assert.equal(events.filter((event) => event.type === "device_action_result").length, 2);
  assert.equal(events.filter((event) => event.type === "device_action_complete").length, 1);
  const acknowledgements = socket.sent.map((entry) => JSON.parse(entry)).filter((entry) => entry.id === "action-dedup-1");
  assert.equal(acknowledgements.length, 2, "a retry still receives the cached command response");
  assert.deepEqual(acknowledgements[0], acknowledgements[1]);
  const reports = socket.sent
    .map((entry) => JSON.parse(entry))
    .filter((entry) => entry.type === "event" && entry.data?.type === "EVENT_MCP_ACTION_RESULT");
  assert.equal(reports.length, 2, "each virtual joint result is reported once despite the duplicate command");
});

test("a mirrored Gateway device_event becomes a read-only ProtocolEvent without write-back", async (context) => {
  const { socket, events } = await createConnectedRuntime(context, "devtab-action-echo");
  const record = {
    received_at: "2026-07-22T12:00:00Z",
    raw_type: "EVENT_MCP_ACTION_RESULT",
    raw_payload: {
      msg: {
        call_id: "action-echo-1",
        source: "browser_virtual_device",
        confirmed: true
      }
    },
    typed_payload: {
      raw_event_type: "EVENT_MCP_ACTION_RESULT",
      call_id: "action-echo-1",
      trace_token: 19,
      action_index: 0,
      joint_id: 3,
      target_angle: 120,
      move_time_ms: 300,
      wait_time_ms: 80,
      status: "success",
      error_code: 0,
      completed_at_tick: 700
    },
    message_family: "event"
  };

  socket.emit("message", {
    data: JSON.stringify({ action: "device_event", data: record })
  });
  await Promise.resolve();

  const echoed = events.find((event) => event.type === "EVENT_MCP_ACTION_RESULT");
  assert.ok(echoed);
  assert.equal(echoed.direction, "down");
  assert.equal(echoed.detail, "success · call action-echo-1");
  assert.deepEqual(echoed.raw, record);
  assert.equal(socket.sent.length, 0, "a Gateway echo must never be sent upstream again");
});

test("an Agent TTS plan exposes its actual Quick or Main lane", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const events = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async () => ({
    ok: true,
    async json() {
      return issuedSession("devtab-lane");
    }
  });
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], events));
  const connecting = runtime.connect(config, identity);
  const socket = await waitForSocket(1);
  socket.emit("message", { data: JSON.stringify({ action: "connected", session_id: "sess-lane" }) });
  await connecting;
  socket.emit("message", {
    data: JSON.stringify({
      action: "debug",
      data: {
        kind: "agent_reply",
        run_id: "run-lane",
        lane: "OUTPUT_QUICK_BRIDGE",
        text: "我先快速回答。"
      }
    })
  });
  await Promise.resolve();

  const reply = events.find((event) => event.type === "agent_reply");
  assert.equal(reply.title, "我先快速回答。");
  assert.equal(reply.detail, "TTS OUTPUT_QUICK_BRIDGE · Run run-lane");
  assert.equal(reply.raw.lane, "OUTPUT_QUICK_BRIDGE");
});

test("a non-fatal Quick failure is shown as a Main fallback warning", async (context) => {
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalWebSocket = globalThis.WebSocket;
  const events = [];

  globalThis.window = {
    location: new URL("http://127.0.0.1:18080/debug/device/"),
    setTimeout,
    clearTimeout
  };
  globalThis.WebSocket = FakeWebSocket;
  globalThis.fetch = async () => ({
    ok: true,
    async json() {
      return issuedSession("devtab-quick-failure");
    }
  });
  FakeWebSocket.instances = [];

  context.after(() => {
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.WebSocket = originalWebSocket;
  });

  const runtime = new VirtualDeviceRuntime(callbacks([], events));
  const connecting = runtime.connect(config, identity);
  const socket = await waitForSocket(1);
  socket.emit("message", { data: JSON.stringify({ action: "connected", session_id: "sess-quick-failure" }) });
  await connecting;
  socket.emit("message", {
    data: JSON.stringify({
      action: "debug",
      data: {
        kind: "quick_decision",
        decision: "QUICK_DECISION_UNSPECIFIED",
        reason_code: "QUICK_ERROR"
      }
    })
  });
  await Promise.resolve();

  const diagnostic = events.find((event) => event.type === "quick_decision");
  assert.equal(diagnostic.title, "Quick 不可用，已切换 Main");
  assert.equal(diagnostic.detail, "QUICK_ERROR");
  assert.equal(diagnostic.tone, "warning");
});

test("projects same-session group candidates and Agent group-state cues", async (context) => {
  const { runtime, socket, events } = await createConnectedRuntime(context, "devtab-group-mode");

  socket.emit("message", {
    data: JSON.stringify({
      action: "debug",
      data: {
        kind: "group_candidate",
        state: "PRE_OPEN",
        observation_id: "group-observation-1",
        text: "我们先把待办整理出来",
        effective_threshold: 0.35,
        automatic_enabled: true
      }
    })
  });
  const candidate = await waitForProtocolEvent(events, "group_candidate");
  assert.equal(candidate.direction, "up");
  assert.equal(candidate.title, "我们先把待办整理出来");
  assert.equal(candidate.detail, "PRE_OPEN · 主人阈值 0.35");
  assert.equal(candidate.raw.observation_id, "group-observation-1");

  socket.emit("message", {
    data: JSON.stringify({
      action: "debug",
      data: {
        kind: "group_state",
        state: "OPEN",
        reason: "agent_group_mode_opened",
        automatic_enabled: true
      }
    })
  });
  const state = await waitForProtocolEvent(events, "group_state");
  assert.equal(state.direction, "down");
  assert.equal(state.title, "伴听模式已开启");
  assert.equal(state.detail, "OPEN · agent_group_mode_opened");

  socket.emit("message", {
    data: JSON.stringify({
      action: "debug",
      data: {
        kind: "group_cue",
        event_id: "group-cue-event-1",
        client_turn_id: "group-cue-1",
        state: "OPEN",
        group_state: "OPEN",
        speaker: "OWNER",
        action: "IGNORE",
        reason_code: "no_wake_word",
        wake_words: ["小土豆", "小聆小聆"],
        text: "那我们就先去公园吧"
      }
    })
  });
  const cue = await waitForProtocolEvent(events, "group_cue");
  assert.equal(cue.direction, "down");
  assert.equal(cue.title, "已记录群聊内容，不创建回复");
  assert.equal(cue.detail, "OPEN · Cue IGNORE · no_wake_word");
  assert.deepEqual(cue.raw.wake_words, ["小土豆", "小聆小聆"]);

  assert.equal(runtime.syncGroupCue({
    event_id: "group-cue-event-1",
    group_state: "OPEN",
    action: "IGNORE",
    reason_code: "no_wake_word"
  }), false);
  assert.equal(events.filter((event) => event.type === "group_cue").length, 1);
});

test("replays the latest persisted group Cue after a WebSocket delivery failure", async (context) => {
  const { runtime, events } = await createConnectedRuntime(context, "devtab-group-cue-replay");

  assert.equal(runtime.syncGroupCue({
    event_id: "group-cue-replay-1",
    group_state: "OPEN",
    speaker: "OWNER",
    action: "ANSWER",
    reason_code: "matched_wake_word",
    matched_wake_word: "小土豆",
    start_normal_run: true
  }), true);
  const cue = await waitForProtocolEvent(events, "group_cue");
  assert.equal(cue.title, "主人 Cue 已识别，正在创建回复");
  assert.equal(cue.detail, "OPEN · Cue ANSWER · matched_wake_word · 唤醒词 小土豆");
});

test("projects an Agent request-to-speak Cue without creating a normal Run", async (context) => {
  const { runtime, events } = await createConnectedRuntime(context, "devtab-request-to-speak");

  assert.equal(runtime.syncGroupCue({
    event_id: "group-request-1",
    group_state: "OPEN",
    speaker: "PARTICIPANT",
    action: "REQUEST_TO_SPEAK",
    reason_code: "participant_open_question",
    request_id: "request:participant-1",
    request_reason: "participant_open_question",
    request_expires_unix_ms: 1_720_000_045_000,
    request_status: "PENDING",
    text: "周末去哪里最合适？"
  }), true);

  const cue = await waitForProtocolEvent(events, "group_cue");
  assert.equal(cue.title, "小土豆申请发言");
  assert.equal(cue.detail, "OPEN · Cue REQUEST_TO_SPEAK · 申请 PENDING · participant_open_question");
  assert.equal(cue.tone, "warning");
  assert.equal(cue.raw.request_status, "PENDING");
  assert.equal(cue.raw.start_normal_run, undefined);
});
