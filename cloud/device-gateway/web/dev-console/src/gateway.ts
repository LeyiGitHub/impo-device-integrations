import {
  devConsoleIdentityEquals,
  normalizeDevConsoleIdentity,
  type DevConsoleIdentity
} from "./identity.ts";

export type LinkTone = "neutral" | "info" | "success" | "warning" | "danger";
export type CapturePhase = "idle" | "starting" | "streaming" | "stopping";
export type VoiceprintCapturePhase = "idle" | "prepared" | "recording";
// This is selected before a browser device connects and echoed by Gateway.
// The server freezes it into the signed session credential; it is not a
// mutable setting for an already-connected device.
export type VoiceprintMode = "voiceprint" | "asr_only";
// This is a browser-dev-console capture policy. It deliberately does not
// change the Gateway's device interaction policy or a real device's config.
export type DuplexMode = "full_duplex" | "half_duplex";

export interface BootstrapConfig extends DevConsoleIdentity {
  mode: string;
  environment: string;
  robot_device_id: string;
  websocket_path: string;
  status_endpoint: string;
  session_endpoint: string;
  session_refresh_endpoint?: string;
  voice_profile_endpoint: string;
  voice_enrollment_endpoint: string;
  tts_voices_endpoint: string;
  tts_voice_endpoint: string;
  character_endpoint: string;
  chat_history_endpoint: string;
  shared_canvas?: { available?: boolean; tool_endpoint?: string };
  itoy_viewer_url: string;
  agent_debug_url: string;
  audio: { encoding: string; sample_rate_hz: number; channel_count: number };
  capabilities: string[];
}

export interface RuntimeStatus {
  gateway: { status: string };
  agent: { status: string };
  device: {
    device_id: string;
    robot_device_id: string;
    product_id: string;
    session_id?: string;
    online: boolean;
    connection_status: string;
    last_seen_at?: string;
    reported_status?: Record<string, unknown> | null;
    recent_events?: unknown[];
  };
  capability?: {
    catalog_version?: string;
    tools?: Array<{ name: string; description?: string }>;
  };
  group_mode?: {
    state?: "OFF" | "PRE_OPEN" | "OPEN" | string;
    automatic_enabled?: boolean;
    last_cue?: Record<string, unknown>;
	active_request?: Record<string, unknown>;
  };
}

export interface ProtocolEvent {
  id: string;
  at: number;
  direction: "up" | "down" | "local";
  type: string;
  title: string;
  detail?: string;
  tone: LinkTone;
  raw?: unknown;
}

export interface DeviceState {
  volume: number;
  expression: string;
  playback: "idle" | "loading" | "playing" | "completed" | "stopped" | "failed";
}

interface RuntimeCallbacks {
  onConnection: (state: "offline" | "connecting" | "online" | "error") => void;
  onSession: (sessionID: string) => void;
  onConsoleSession?: (sessionID: string) => void;
  onListening: (listening: boolean) => void;
  onCapturePhase: (phase: CapturePhase) => void;
  onCaptureMuted?: (muted: boolean) => void;
  onVoiceprintCapture?: (phase: VoiceprintCapturePhase) => void;
  onEvent: (event: ProtocolEvent) => void;
  onDeviceState: (state: DeviceState) => void;
  onTTS: (state: DeviceState["playback"], url?: string) => void;
}

interface PCMPlaybackStream {
  streamID: string;
  deliveryID: string;
  cid: string;
  rid: string;
  playbackGeneration: number;
  sampleRate: number;
  channels: number;
  nextStartAt: number;
  ended: boolean;
  started: boolean;
  terminalReported: boolean;
  gain: GainNode;
  sources: Set<AudioBufferSourceNode>;
}

type JSONObject = Record<string, unknown>;

interface VirtualJointAction {
  jointID: number;
  targetAngle: number;
  moveTimeMS: number;
  waitTimeMS: number;
}

interface VoiceprintCaptureResult {
  wav: ArrayBuffer;
  durationMS: number;
}

const VIRTUAL_DEVICE_SOURCE = "browser_virtual_device";
const VIRTUAL_ACTION_DELAY_CAP_MS = 25;
const VIRTUAL_ACTION_MAX_SEGMENTS = 160;
const VIRTUAL_ACTION_MAX_FIELD_DURATION_MS = 60000;
const VIRTUAL_ACTION_MAX_TOTAL_DURATION_MS = 600000;
const RECONNECT_MAX_ATTEMPTS = 5;
const RECONNECT_MAX_DELAY_MS = 10000;
const CREDENTIAL_REFRESH_LEAD_MS = 5 * 60 * 1000;
const CREDENTIAL_REFRESH_RETRY_MS = 30 * 1000;
const preferredMicrophoneConstraints: MediaStreamConstraints = {
  audio: {
    channelCount: { ideal: 1 },
    echoCancellation: { ideal: true },
    noiseSuppression: { ideal: true },
    autoGainControl: { ideal: true }
  }
};
const jointAngleRanges: Record<number, readonly [number, number]> = {
  1: [-15, 15],
  2: [0, 30],
  3: [0, 180],
  4: [0, 30],
  5: [0, 180],
  6: [-90, 90]
};

export function microphoneUnavailableMessage(secureContext: boolean): string {
  if (!secureContext) {
    return "当前页面不是安全上下文，浏览器不会提供麦克风接口。请通过 http://127.0.0.1:18080/debug/device/、http://localhost:18080/debug/device/ 或 HTTPS 打开；局域网 HTTP 地址不可用。";
  }
  return "当前浏览器或内嵌容器未提供麦克风接口。请使用桌面 Chrome 或 Edge 直接打开调试页面后重试。";
}

export function microphoneAccessFailureMessage(error: unknown): string {
  const name = microphoneErrorName(error);
  switch (name) {
    case "NotAllowedError":
    case "SecurityError":
      return "麦克风权限被浏览器或系统拒绝。请在地址栏允许此页面使用麦克风，并确认 macOS“系统设置 → 隐私与安全性 → 麦克风”已允许 Chrome。";
    case "NotFoundError":
    case "DevicesNotFoundError":
      return "未检测到可用麦克风，请检查输入设备连接和系统输入设置。";
    case "NotReadableError":
    case "TrackStartError":
      return "麦克风正被其他应用或浏览器标签页占用，请关闭占用后重试。";
    case "OverconstrainedError":
      return "当前麦克风不支持所需的采集参数；页面已尝试基础采集仍失败，请更换输入设备后重试。";
    case "AbortError":
      return "麦克风启动被中断，请稍后重新录制。";
    case "NotSupportedError":
      return "当前浏览器不支持麦克风采集，请使用最新版 Chrome 或 Edge。";
    default:
      return `麦克风启动失败${name ? `（${name}）` : ""}，请检查浏览器与系统麦克风权限后重试。`;
  }
}

function microphoneErrorName(error: unknown): string {
  return error && typeof error === "object" && "name" in error && typeof error.name === "string"
    ? error.name
    : "";
}

export class PCM16FrameCollector {
  private readonly ratio: number;
  private readonly onFrame: (frame: Uint8Array) => void;
  private cursor = 0;
  private frame = new Int16Array(1600);
  private position = 0;

  constructor(sampleRate: number, onFrame: (frame: Uint8Array) => void) {
    this.ratio = Math.max(1, sampleRate) / 16000;
    this.onFrame = onFrame;
  }

  push(samples: Float32Array): void {
    let index = this.cursor;
    while (index < samples.length) {
      const sample = Math.max(-1, Math.min(1, samples[Math.floor(index)] || 0));
      this.frame[this.position++] = sample < 0 ? sample * 0x8000 : sample * 0x7fff;
      if (this.position === this.frame.length) {
        this.onFrame(new Uint8Array(this.frame.buffer.slice(0)));
        this.frame = new Int16Array(1600);
        this.position = 0;
      }
      index += this.ratio;
    }
    this.cursor = index - samples.length;
  }
}

const baseTools = [
  {
    name: "audio_speaker_get_volume",
    description: "读取设备当前扬声器音量",
    inputSchema: { type: "object", properties: {} }
  },
  {
    name: "audio_speaker_set_volume",
    description: "设置设备扬声器音量",
    inputSchema: {
      type: "object",
      properties: { volume: { type: "integer", minimum: 0, maximum: 100 } },
      required: ["volume"]
    }
  },
  {
    name: "ls.playback_control",
    description: "停止设备当前音频播放",
    inputSchema: {
      type: "object",
      properties: { intent: { type: "string", enum: ["STOP"] } },
      required: ["intent"]
    }
  },
  {
    name: "screen_show_emoji",
    description: "切换设备屏幕表情",
    inputSchema: {
      type: "object",
      properties: { name: { type: "string" } },
      required: ["name"]
    }
  },
  {
    name: "build_action_sequence",
    description: "在浏览器虚拟设备中排队模拟 robot-xlr 六关节动作，仅用于演示，不代表物理执行",
    inputSchema: {
      type: "object",
      properties: {
        desc: { type: "string", minLength: 1, maxLength: 500, description: "动作意图描述" },
        actions: {
          type: "string",
          minLength: 1,
          maxLength: 32768,
          description: "动作序列：id angle move wait|...；时长单位为毫秒。角度范围：1=-15..15，2/4=0..30，3/5=0..180，6=-90..90"
        },
        emotion: { type: "string", minLength: 1, maxLength: 32, description: "用于演示表情关联的短情绪词" }
      },
      required: ["desc", "actions", "emotion"],
      additionalProperties: false
    }
  },
  {
    name: "voiceprint_enroll_capture",
    description: "采集设备持有者的声纹注册音频",
    inputSchema: {
      type: "object",
      properties: {
        capture_id: { type: "string" },
        owner_label: { type: "string" },
        duration_ms: { type: "integer", minimum: 1000, maximum: 15000 },
        format: { type: "string", enum: ["wav"] },
        sample_rate: { type: "integer", enum: [16000] },
        sample_width_bits: { type: "integer", enum: [16] },
        channels: { type: "integer", enum: [1] }
      },
      required: ["capture_id", "duration_ms"]
    }
  }
];

const sharedCanvasPrimitiveSchema = {
  type: "object",
  description: "单个严格可编辑图元。ellipse 仅用 cx/cy/rx/ry；rect 仅用 x/y/width/height/radius；line 仅用 x1/y1/x2/y2；polyline、bezier、stroke 使用 points。不要混用其他 type 的几何字段。bezier points 为 4、7、10…点，polyline/stroke 至少 2 点。坐标范围 x=0..1200、y=0..900。",
  properties: {
    id: { type: "string" },
    semanticLabel: { type: "string" },
    semanticPath: { type: "array", items: { type: "string" } },
    type: { type: "string", enum: ["ellipse", "rect", "line", "polyline", "bezier", "text", "stroke"] },
    stroke: { type: "string", description: "#RRGGBB 或 none" },
    fill: { type: "string", description: "#RRGGBB 或 none" },
    strokeWidth: { type: "number", description: "0.5..48" },
    opacity: { type: "number", description: "0..1" },
    cx: { type: "number" },
    cy: { type: "number" },
    rx: { type: "number" },
    ry: { type: "number" },
    x: { type: "number" },
    y: { type: "number" },
    x1: { type: "number" },
    y1: { type: "number" },
    x2: { type: "number" },
    y2: { type: "number" },
    width: { type: "number" },
    height: { type: "number" },
    radius: { type: "number", description: "仅 rect 可用的圆角半径，范围 0..240" },
    points: {
      type: "array",
      description: "按绘制顺序排列的点",
      items: {
        type: "object",
        properties: {
          x: { type: "number" },
          y: { type: "number" },
          pressure: { type: "number" }
        },
        required: ["x", "y"]
      }
    },
    closed: { type: "boolean" },
    text: { type: "string" },
    fontSize: { type: "number" },
    fontFamily: { type: "string", enum: ["rounded", "serif", "handwritten"] },
    variableWidth: { type: "boolean", description: "仅 stroke 可用" }
  },
  required: ["id", "type"]
};

const sharedCanvasTools = [
  {
    name: "shared_canvas_start",
    description: "创建可持续绘制的 Shared Canvas 场景；主对象应拆成动态语义笔画，不限于预设部件，并可在后续按任意细节局部修改",
    inputSchema: {
      type: "object",
      properties: {
        brief: { type: "string", minLength: 1, description: "完整绘画目标" },
        title: { type: "string" },
        theme: { type: "string" },
        style: { type: "string", enum: ["sketch", "storybook", "ink", "pastel"] },
        layout: { type: "string", enum: ["centered", "balanced", "storyboard"] },
        duration_seconds: { type: "integer", minimum: 30, maximum: 90 },
        objects: {
          type: "array",
          minItems: 1,
          items: {
            type: "object",
            properties: {
              client_ref: { type: "string" },
              kind: { type: "string", enum: ["animal", "character", "celestial", "nature", "prop", "text", "composite"] },
              subtype: { type: "string" },
              label: { type: "string" },
              recipe: { type: "string", enum: ["template", "primitives"] },
              attributes: { type: "object" },
              primitives: { type: "array", maxItems: 96, items: sharedCanvasPrimitiveSchema, description: "自定义逐笔图元；recipe=primitives 时必传。每个可独立修改的轮廓或细节使用稳定层级 ID，并可携带 semanticLabel 与 semanticPath" },
              transform: { type: "object" }
            },
            required: ["client_ref", "kind", "subtype", "label"]
          }
        },
        task_id: { type: "string" },
        plan_generation: { type: "integer", minimum: 1 },
        state_revision: { type: "integer", minimum: 1 },
        callback_state_revision: { type: "integer", minimum: 1 }
      },
      required: ["brief", "objects"]
    }
  },
  {
    name: "shared_canvas_inspect",
    description: "读取当前场景、revision、完整图元几何、动态语义路径、选择和绘制状态，用于定位任意细节",
    inputSchema: {
      type: "object",
      properties: {
        scene_id: { type: "string" },
        task_id: { type: "string" }
      }
    }
  },
  {
    name: "shared_canvas_edit",
    description: "基于最新 revision 修改任意局部细节；可新增未知特征、替换语义笔画，或把过粗笔画拆成多个更细图元",
    inputSchema: {
      type: "object",
      properties: {
        scene_id: { type: "string" },
        expected_revision: { type: "integer", minimum: 0 },
        operations: {
          type: "array",
          minItems: 1,
          description: "局部修改优先使用 patch；可新增细节或拆分粗图元，只提交需新增、替换或删除的图元，未列出的图元保持不变",
          items: {
            type: "object",
            properties: {
              op: { type: "string", enum: ["patch", "add", "modify", "transform", "style", "remove", "rename"] },
              object_id: { type: "string", description: "shared_canvas_inspect 返回的对象 ID" },
              remove_primitive_ids: { type: "array", items: { type: "string" }, description: "需要局部擦除的图元 ID" },
              upsert_primitives: { type: "array", maxItems: 96, items: sharedCanvasPrimitiveSchema, description: "需要逐笔重画的新增或替换图元；相同 ID 表示替换，新 ID 表示新增，支持 semanticLabel 与 semanticPath" },
              attributes: { type: "object" },
              object: { type: "object" },
              transform: { type: "object" },
              label: { type: "string" }
            },
            required: ["op"]
          }
        },
        task_id: { type: "string" },
        plan_generation: { type: "integer", minimum: 1 },
        state_revision: { type: "integer", minimum: 1 },
        callback_state_revision: { type: "integer", minimum: 1 }
      },
      required: ["scene_id", "expected_revision", "operations"]
    }
  },
  {
    name: "shared_canvas_control",
    description: "暂停、继续、取消、撤销、重做或查询 Shared Canvas 场景",
    inputSchema: {
      type: "object",
      properties: {
        scene_id: { type: "string" },
        command: { type: "string", enum: ["pause", "resume", "cancel", "undo", "redo", "lock", "unlock", "status"] },
        object_id: { type: "string" },
        task_id: { type: "string" },
        plan_generation: { type: "integer", minimum: 1 },
        state_revision: { type: "integer", minimum: 1 },
        callback_state_revision: { type: "integer", minimum: 1 }
      },
      required: ["scene_id", "command"]
    }
  }
];

const sharedCanvasToolNames = new Set(sharedCanvasTools.map((tool) => tool.name));

export class VirtualDeviceRuntime {
  private callbacks: RuntimeCallbacks;
  private socket: WebSocket | null = null;
  private audioContext: AudioContext | null = null;
  private workletLoaded: Promise<void> | null = null;
  private captureStream: MediaStream | null = null;
  private captureSource: MediaStreamAudioSourceNode | null = null;
  private captureNode: AudioWorkletNode | ScriptProcessorNode | null = null;
  private silentGain: GainNode | null = null;
  private playbackAudio: HTMLAudioElement | null = null;
  private playbackAudioDeliveryID = "";
  private pcmPlayback: PCMPlaybackStream | null = null;
  private pcmPlaybacks = new Map<string, PCMPlaybackStream>();
  private preparedVoiceprintStream: MediaStream | null = null;
  private preparedVoiceprintTimer = 0;
  private voiceprintCapturePhase: VoiceprintCapturePhase = "idle";
  private finishVoiceprintCaptureRequest: (() => void) | null = null;
  private abortVoiceprintCaptureRequest: ((error: Error) => void) | null = null;
  private commandResults = new Map<string, JSONObject>();
  private commandExecutions = new Map<string, Promise<JSONObject>>();
  private sharedCanvasAvailable = false;
  private sharedCanvasToolEndpoint = "";
  private virtualActionGeneration = 0;
  private activeVirtualAction: { callID: string; traceToken: number; actionCount: number; desc: string } | null = null;
  private capturePhase: CapturePhase = "idle";
  private captureGeneration = 0;
  private captureStartPromise: Promise<void> | null = null;
  private captureAckResolve: (() => void) | null = null;
  private captureAckReject: ((error: Error) => void) | null = null;
  private captureAckTimer = 0;
  private activeCID = "";
  private activeRID = "";
  private endSent = false;
  private playbackSuppressed = false;
  private audioFramesReady = false;
  private duplexMode: DuplexMode = "full_duplex";
  private captureMutedByPlayback = false;
  // In half-duplex mode, keep the input side closed for the complete Agent
  // turn, not merely while a browser AudioBufferSource is playing.  A model
  // can spend time thinking before TTS starts, and Quick/Main may leave a
  // silence gap between their replies; neither gap is a safe time to accept a
  // second utterance.
  private halfDuplexTurnPending = false;
  private halfDuplexTurnRunID = "";
  private consoleSessionID = "";
  private sessionEndpoint = "";
  private gatewaySessionID = "";
  private reportedVolumeVersion = -1;
  private seenGroupCueEventIDs = new Set<string>();
  private connectionWanted = false;
  private connectionGeneration = 0;
  private connectionPromise: Promise<string> | null = null;
  private reconnectAttempt = 0;
  private reconnectTimer = 0;
  private credentialRefreshTimer = 0;
  private reconnectConfig: BootstrapConfig | null = null;
  private reconnectIdentity: DevConsoleIdentity | null = null;
  private reconnectVoiceprintMode: VoiceprintMode = "voiceprint";
  private sequence = 0;
  private state: DeviceState = { volume: 64, expression: "calm", playback: "idle" };

  constructor(callbacks: RuntimeCallbacks) {
    this.callbacks = callbacks;
  }

  async connect(
    config: BootstrapConfig,
    identity: DevConsoleIdentity,
    voiceprintMode: VoiceprintMode = "voiceprint"
  ): Promise<string> {
    if (this.socket?.readyState === WebSocket.OPEN) return this.consoleSessionID;
    if (this.connectionPromise) return this.connectionPromise;
    const requestedIdentity = normalizeDevConsoleIdentity(identity);
    this.connectionWanted = true;
    this.reconnectConfig = config;
    this.reconnectIdentity = requestedIdentity;
    this.reconnectVoiceprintMode = voiceprintMode;
    this.reconnectAttempt = 0;
    this.clearReconnectTimer();
    const generation = ++this.connectionGeneration;
    const opening = this.openConnection(config, requestedIdentity, voiceprintMode, generation, false);
    this.connectionPromise = opening;
    try {
      return await opening;
    } catch (error) {
      if (generation === this.connectionGeneration) {
        this.connectionWanted = false;
      }
      throw error;
    } finally {
      if (this.connectionPromise === opening) this.connectionPromise = null;
    }
  }

  private async openConnection(
    config: BootstrapConfig,
    requestedIdentity: DevConsoleIdentity,
    voiceprintMode: VoiceprintMode,
    generation: number,
    reconnecting: boolean
  ): Promise<string> {
    this.clearCredentialRefreshTimer();
    this.sharedCanvasAvailable = config.shared_canvas?.available === true;
    this.sharedCanvasToolEndpoint = config.shared_canvas?.tool_endpoint?.trim() || "";
    this.commandResults.clear();
    this.commandExecutions.clear();
    this.invalidateVirtualActionSequence();
    this.playbackSuppressed = false;
    this.gatewaySessionID = "";
    this.callbacks.onSession("");
    this.callbacks.onConnection("connecting");
    this.emit("local", "session", "正在创建设备凭证", "Gateway 在服务端绑定可信设备身份", "info");
    const response = await fetch(config.session_endpoint, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ...requestedIdentity, voiceprint_mode: voiceprintMode })
    });
    if (!response.ok) throw new Error(await responseMessage(response, "无法创建设备会话"));
    const session = (await response.json()) as Partial<DevConsoleIdentity> & {
      websocket_path?: string;
      console_session_id?: string;
      expires_at?: string;
      voiceprint_mode?: VoiceprintMode;
      h5_binding?: JSONObject;
    };
    const consoleSessionID = session.console_session_id?.trim() || "";
    if (!consoleSessionID) throw new Error("Gateway 未返回浏览器会话标识");
    const issuedIdentity = normalizeDevConsoleIdentity({
      device_id: session.device_id || "",
      product_id: session.product_id || "",
      agent_id: session.agent_id || ""
    });
    if (!devConsoleIdentityEquals(issuedIdentity, requestedIdentity)) {
      await this.releaseConsoleSession(config.session_endpoint, consoleSessionID);
      throw new Error("Gateway 返回的设备调试身份与当前配置不一致，请刷新页面后重试");
    }
    if (session.voiceprint_mode !== voiceprintMode) {
      await this.releaseConsoleSession(config.session_endpoint, consoleSessionID);
      throw new Error("Gateway 返回的身份策略与当前选择不一致，请刷新页面后重试");
    }
    if (!this.connectionWanted || generation !== this.connectionGeneration) {
      await this.releaseConsoleSession(config.session_endpoint, consoleSessionID);
      throw new Error("Gateway WebSocket 连接已取消");
    }
    if (session.h5_binding && typeof session.h5_binding === "object") {
      const created = Boolean(session.h5_binding.device_created);
      const bound = Boolean(session.h5_binding.bound);
      const source = text(session.h5_binding.source) || "consumer-service";
      this.emit(
        "local",
        "h5_binding",
        bound ? "已同步到 H5 配置页" : "H5 配置页绑定状态未知",
        `${created ? "新设备已注册" : "设备已存在"} · ${source}`,
        bound ? "success" : "warning",
        session.h5_binding
      );
    }
    this.consoleSessionID = consoleSessionID;
    this.sessionEndpoint = config.session_endpoint;
    this.callbacks.onConsoleSession?.(consoleSessionID);
    const wsPath = session.websocket_path || config.websocket_path;
    const url = new URL(wsPath, window.location.href);
    url.protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
    url.searchParams.set("console_session_id", consoleSessionID);

    try {
      await new Promise<void>((resolve, reject) => {
        const socket = new WebSocket(url.toString());
        socket.binaryType = "arraybuffer";
        this.socket = socket;
        const timeout = window.setTimeout(() => {
          reject(new Error("等待 Gateway 握手超时"));
          socket.close();
        }, 8000);
        let connected = false;
        socket.addEventListener("message", (event) => {
          // A close/error/message from a superseded WebSocket must never mutate
          // the newer device session (or execute an old TTS/MCP frame).
          if (this.socket !== socket || generation !== this.connectionGeneration) return;
          void this.handleMessage(event.data);
          if (typeof event.data === "string") {
            try {
              const frame = JSON.parse(event.data) as JSONObject;
              if (frame.action === "connected" && !connected) {
                connected = true;
                this.reconnectAttempt = 0;
                window.clearTimeout(timeout);
                this.callbacks.onConnection("online");
                if (reconnecting) {
                  this.emit("local", "reconnect", "设备已重新连接", "Gateway Session 已恢复", "success");
                }
                resolve();
              } else if (frame.action === "error" && !connected) {
                window.clearTimeout(timeout);
                reject(new Error(text(frame.message) || "Gateway 拒绝了设备连接"));
                socket.close();
              }
            } catch {
              // handleMessage records malformed frames.
            }
          }
        });
        socket.addEventListener("error", () => {
          if (this.socket !== socket || generation !== this.connectionGeneration) {
            if (!connected) reject(new Error("Gateway WebSocket 连接已被替换"));
            return;
          }
          this.callbacks.onConnection("error");
          if (!connected) reject(new Error("Gateway WebSocket 连接失败"));
        });
        socket.addEventListener("close", () => {
          window.clearTimeout(timeout);
          if (!connected) reject(new Error("Gateway WebSocket 在握手完成前关闭"));
          if (this.socket !== socket || generation !== this.connectionGeneration) return;
          ++this.captureGeneration;
          this.invalidateVirtualActionSequence();
          this.rejectCaptureAck(new Error("Gateway 连接已关闭"));
          this.stopCaptureGraph();
          this.setCapturePhase("idle");
          this.cancelPreparedVoiceprintCapture();
          this.clearHalfDuplexTurnFence("Gateway 连接已关闭");
          this.clearCredentialRefreshTimer();
          const closedConsoleSessionID = this.consoleSessionID;
          const closedSessionEndpoint = this.sessionEndpoint;
          this.socket = null;
          this.consoleSessionID = "";
          this.sessionEndpoint = "";
          this.gatewaySessionID = "";
          this.callbacks.onConsoleSession?.("");
          this.callbacks.onSession("");
          this.callbacks.onConnection("offline");
          this.emit("local", "disconnect", "设备已离线", "Gateway Session 已释放", "warning");
          if (connected) {
            const released = this.releaseConsoleSession(closedSessionEndpoint, closedConsoleSessionID);
            if (this.connectionWanted) {
              void released.finally(() => this.scheduleReconnect());
            }
          }
        });
      });
    } catch (error) {
      if (this.consoleSessionID === consoleSessionID) {
        this.consoleSessionID = "";
        this.sessionEndpoint = "";
        this.callbacks.onConsoleSession?.("");
      }
      await this.releaseConsoleSession(config.session_endpoint, consoleSessionID);
      throw error;
    }
    const credentialExpiresAt = Date.parse(session.expires_at || "");
    this.scheduleCredentialRefresh(config, consoleSessionID, credentialExpiresAt, generation);
    return consoleSessionID;
  }

  async disconnect(): Promise<void> {
    this.connectionWanted = false;
    ++this.connectionGeneration;
    this.clearReconnectTimer();
    this.clearCredentialRefreshTimer();
    this.invalidateVirtualActionSequence();
    if (this.capturePhase !== "idle") await this.stopListening();
    this.cancelPreparedVoiceprintCapture();
    this.stopPlayback("设备主动断开");
    const consoleSessionID = this.consoleSessionID;
    const sessionEndpoint = this.sessionEndpoint;
    this.consoleSessionID = "";
    this.sessionEndpoint = "";
    this.callbacks.onConsoleSession?.("");
    this.socket?.close(1000, "web device disconnected");
    this.socket = null;
    this.gatewaySessionID = "";
    this.callbacks.onSession("");
    this.callbacks.onConnection("offline");
    await this.releaseConsoleSession(sessionEndpoint, consoleSessionID);
  }

  private scheduleReconnect(): void {
    if (!this.connectionWanted || this.reconnectTimer || !this.reconnectConfig || !this.reconnectIdentity) return;
    if (this.reconnectAttempt >= RECONNECT_MAX_ATTEMPTS) {
      this.connectionWanted = false;
      this.callbacks.onConnection("error");
      this.emit("local", "reconnect_exhausted", "自动重连已停止", `连续 ${RECONNECT_MAX_ATTEMPTS} 次连接失败`, "danger");
      return;
    }
    const attempt = ++this.reconnectAttempt;
    const delayMS = Math.min(1000 * (2 ** (attempt - 1)), RECONNECT_MAX_DELAY_MS);
    this.callbacks.onConnection("connecting");
    this.emit("local", "reconnect_scheduled", "正在恢复设备连接", `第 ${attempt}/${RECONNECT_MAX_ATTEMPTS} 次 · ${delayMS}ms 后重试`, "info");
    this.reconnectTimer = window.setTimeout(() => {
      this.reconnectTimer = 0;
      if (!this.connectionWanted || !this.reconnectConfig || !this.reconnectIdentity) return;
      const generation = ++this.connectionGeneration;
      void this.openConnection(
        this.reconnectConfig,
        this.reconnectIdentity,
        this.reconnectVoiceprintMode,
        generation,
        true
      ).catch((error) => {
        if (!this.connectionWanted || generation !== this.connectionGeneration) return;
        this.emit("local", "reconnect_failed", "设备重连失败", error instanceof Error ? error.message : String(error), "warning");
        this.scheduleReconnect();
      });
    }, delayMS);
  }

  private clearReconnectTimer(): void {
    if (this.reconnectTimer) {
      window.clearTimeout(this.reconnectTimer);
      this.reconnectTimer = 0;
    }
  }

  private scheduleCredentialRefresh(
    config: BootstrapConfig,
    consoleSessionID: string,
    expiresAt: number,
    generation: number
  ): void {
    this.clearCredentialRefreshTimer();
    if (!Number.isFinite(expiresAt) || expiresAt <= Date.now()) return;
    const remainingMS = expiresAt - Date.now();
    const leadMS = Math.min(CREDENTIAL_REFRESH_LEAD_MS, Math.max(1000, remainingMS * 0.2));
    const delayMS = Math.max(1000, remainingMS - leadMS);
    this.credentialRefreshTimer = window.setTimeout(() => {
      this.credentialRefreshTimer = 0;
      void this.refreshCredential(config, consoleSessionID, expiresAt, generation);
    }, delayMS);
  }

  private scheduleCredentialRefreshRetry(
    config: BootstrapConfig,
    consoleSessionID: string,
    expiresAt: number,
    generation: number
  ): void {
    this.clearCredentialRefreshTimer();
    const remainingMS = expiresAt - Date.now();
    if (remainingMS <= 1000) {
      this.socket?.close(4001, "device credential expired");
      return;
    }
    const delayMS = Math.max(1000, Math.min(CREDENTIAL_REFRESH_RETRY_MS, remainingMS - 1000));
    this.credentialRefreshTimer = window.setTimeout(() => {
      this.credentialRefreshTimer = 0;
      void this.refreshCredential(config, consoleSessionID, expiresAt, generation);
    }, delayMS);
  }

  private async refreshCredential(
    config: BootstrapConfig,
    consoleSessionID: string,
    expiresAt: number,
    generation: number
  ): Promise<void> {
    if (!this.connectionWanted || generation !== this.connectionGeneration ||
      this.consoleSessionID !== consoleSessionID || this.socket?.readyState !== WebSocket.OPEN) return;
    const endpoint = config.session_refresh_endpoint?.trim() || `${config.session_endpoint}/refresh`;
    try {
      const response = await fetch(endpoint, {
        method: "POST",
        credentials: "same-origin",
        headers: { "X-Device-Gateway-Dev-Session": consoleSessionID }
      });
      if (!response.ok) {
        const status = Number(response.status || 0);
        const message = await responseMessage(response, "设备凭证续期失败");
        this.emit("local", "credential_refresh_failed", "设备凭证续期失败", message, "warning");
        if (status === 401 || status === 403 || status === 409) {
          this.socket?.close(4001, "device credential refresh rejected");
          return;
        }
        this.scheduleCredentialRefreshRetry(config, consoleSessionID, expiresAt, generation);
        return;
      }
      const refreshed = await response.json() as { console_session_id?: string; expires_at?: string };
      if ((refreshed.console_session_id || "").trim() !== consoleSessionID) {
        throw new Error("Gateway 返回了不匹配的设备会话");
      }
      const refreshedExpiresAt = Date.parse(refreshed.expires_at || "");
      if (!Number.isFinite(refreshedExpiresAt) || refreshedExpiresAt <= Date.now()) {
        throw new Error("Gateway 返回了无效的设备凭证有效期");
      }
      this.emit("local", "credential_refreshed", "设备凭证已续期", "当前连接保持在线", "success");
      this.scheduleCredentialRefresh(config, consoleSessionID, refreshedExpiresAt, generation);
    } catch (error) {
      if (!this.connectionWanted || generation !== this.connectionGeneration || this.consoleSessionID !== consoleSessionID) return;
      this.emit("local", "credential_refresh_failed", "设备凭证续期失败", errorText(error), "warning");
      this.scheduleCredentialRefreshRetry(config, consoleSessionID, expiresAt, generation);
    }
  }

  private clearCredentialRefreshTimer(): void {
    if (this.credentialRefreshTimer) {
      window.clearTimeout(this.credentialRefreshTimer);
      this.credentialRefreshTimer = 0;
    }
  }

  private async releaseConsoleSession(endpoint: string, consoleSessionID: string): Promise<void> {
    if (!endpoint || !consoleSessionID) return;
    await fetch(endpoint, {
      method: "DELETE",
      credentials: "same-origin",
      keepalive: true,
      headers: { "X-Device-Gateway-Dev-Session": consoleSessionID }
    }).catch(() => undefined);
  }

  async unlockAudio(): Promise<void> {
    const context = this.ensureAudioContext();
    const resumeAttempt = context.state === "running" ? Promise.resolve() : context.resume();
    const mediaAttempt = this.playbackAudio && this.state.playback === "failed"
      ? this.playbackAudio.play()
      : this.primeHTMLMedia();
    void withTimeout(resumeAttempt, 1500, "AudioContext 恢复超时").catch(() => undefined);
    await withTimeout(mediaAttempt, 1500, "浏览器声音授权超时");
    this.emit("local", "audio", "设备扬声器已启用", `浏览器输出采样率 ${context.sampleRate} Hz`, "success");
  }

  async startListening(): Promise<void> {
    if (!this.socket || this.socket.readyState !== WebSocket.OPEN) throw new Error("请先启动设备");
    if (this.capturePhase === "streaming") return;
    if (this.capturePhase === "starting" && this.captureStartPromise) return this.captureStartPromise;
    if (this.capturePhase === "stopping") throw new Error("麦克风正在停止，请稍后重试");
    const generation = ++this.captureGeneration;
    this.setCapturePhase("starting");
    this.endSent = false;
    const start = this.startContinuousCapture(generation);
    this.captureStartPromise = start;
    try {
      await start;
    } finally {
      if (this.captureStartPromise === start) this.captureStartPromise = null;
    }
  }

  async stopListening(): Promise<void> {
    if (this.capturePhase === "idle") return;
    ++this.captureGeneration;
    this.setCapturePhase("stopping");
    this.rejectCaptureAck(new Error("连续对话已结束"));
    this.stopCaptureGraph();
    if (!this.endSent && this.activeCID) {
      this.send({ action: "end", cid: this.activeCID, rid: this.activeRID });
      this.endSent = true;
    }
    this.activeCID = "";
    this.activeRID = "";
    this.setCapturePhase("idle");
    this.emit("up", "audio_end", "连续对话已结束", "AIUI end · 麦克风已安全关闭", "success");
  }

  async stopConversation(): Promise<void> {
    // Ending the demonstration conversation should be an audible stop as
    // well: a late TTS frame from the just-finished capture must not restart
    // the browser speaker until the user explicitly starts listening again.
    this.playbackSuppressed = true;
    // The web console is the virtual actuator. A user ending the conversation
    // must retire its queued motion too; otherwise delayed joint evidence can
    // incorrectly revive the twin as "acting" after the turn has ended.
    this.cancelVirtualActionSequence("连续对话已结束");
    try {
      await this.stopListening();
      // `end` only closes audio capture. An Agent run can still be producing
      // TTS at that point, so explicitly retire the dialogue turn too. Without
      // this fence, a new recording re-enables playback for old queued audio.
      this.send({ action: "cancel", reason_code: "CONVERSATION_ENDED" });
    } finally {
      this.stopPlayback("连续对话已结束");
    }
  }

  private async acquireMicrophone(): Promise<MediaStream> {
    const mediaDevices = typeof navigator === "undefined" ? undefined : navigator.mediaDevices;
    const secureContext = typeof window !== "undefined" && window.isSecureContext;
    const diagnostics = {
      origin: typeof window === "undefined" ? "" : window.location.origin,
      secure_context: secureContext,
      media_devices_available: Boolean(mediaDevices),
      get_user_media_available: typeof mediaDevices?.getUserMedia === "function"
    };
    if (typeof mediaDevices?.getUserMedia !== "function") {
      const message = microphoneUnavailableMessage(secureContext);
      this.emit("local", "microphone_unavailable", "浏览器未提供麦克风接口", message, "danger", diagnostics);
      throw new Error(message);
    }

    try {
      return await mediaDevices.getUserMedia(preferredMicrophoneConstraints);
    } catch (error) {
      // 不把回声消除、降噪等处理能力当作录音的硬前置条件。部分 USB
      // 麦克风不支持这些约束，但基础音频采集仍足以完成声纹录入。
      if (microphoneErrorName(error) === "OverconstrainedError") {
        try {
          return await mediaDevices.getUserMedia({ audio: true });
        } catch (fallbackError) {
          this.reportMicrophoneFailure(fallbackError, diagnostics, true);
          throw new Error(microphoneAccessFailureMessage(fallbackError));
        }
      }
      this.reportMicrophoneFailure(error, diagnostics, false);
      throw new Error(microphoneAccessFailureMessage(error));
    }
  }

  private reportMicrophoneFailure(error: unknown, diagnostics: Record<string, unknown>, usedFallback: boolean): void {
    const name = microphoneErrorName(error);
    const message = microphoneAccessFailureMessage(error);
    this.emit(
      "local",
      "microphone_access_error",
      "浏览器麦克风启动失败",
      message,
      "danger",
      { ...diagnostics, error_name: name, fallback_to_basic_audio: usedFallback }
    );
  }

  async prepareVoiceprintCapture(): Promise<void> {
    if (this.capturePhase !== "idle") throw new Error("请先结束连续对话，再录入声纹");
    this.cancelPreparedVoiceprintCapture();
    this.stopPlayback("开始声纹录制");
    const context = this.ensureAudioContext();
    const resumeAttempt = context.state === "running" ? Promise.resolve() : context.resume();
    const processorAttempt = this.ensurePCM16Processor(context);
    const stream = await this.acquireMicrophone();
    try {
      await withTimeout(Promise.all([resumeAttempt, processorAttempt]), 3000, "浏览器音频处理器未能启动");
    } catch (error) {
      stream.getTracks().forEach((track) => track.stop());
      throw error;
    }
    this.preparedVoiceprintStream = stream;
    this.preparedVoiceprintTimer = window.setTimeout(() => this.cancelPreparedVoiceprintCapture(), 30000);
    this.setVoiceprintCapturePhase("prepared");
    this.emit("local", "voiceprint_ready", "麦克风已准备", "等待 Gateway 下发采集指令；开始后请朗读，完成后点击“结束并提交”", "info");
  }

  finishVoiceprintCapture(): boolean {
    const finish = this.finishVoiceprintCaptureRequest;
    if (!finish) return false;
    this.finishVoiceprintCaptureRequest = null;
    finish();
    return true;
  }

  cancelPreparedVoiceprintCapture(): void {
    window.clearTimeout(this.preparedVoiceprintTimer);
    this.preparedVoiceprintTimer = 0;
    const abort = this.abortVoiceprintCaptureRequest;
    this.finishVoiceprintCaptureRequest = null;
    this.abortVoiceprintCaptureRequest = null;
    abort?.(new Error("声纹录制已取消"));
    this.preparedVoiceprintStream?.getTracks().forEach((track) => track.stop());
    this.preparedVoiceprintStream = null;
    this.setVoiceprintCapturePhase("idle");
  }

  setLocalVolume(volume: number, reportStatus = false): void {
    const normalized = clamp(Math.round(volume), 0, 100);
    this.applyVolume(normalized);
    if (reportStatus) {
      this.send({
        type: "status",
        data: { type: "STATUS_SPEAKER_VOLUME", value: String(normalized) }
      });
      this.emit("up", "device_status", "扬声器音量已上报", `STATUS_SPEAKER_VOLUME · ${normalized}%`, "success");
    }
  }

  syncReportedStatus(reportedStatus: Record<string, unknown> | null | undefined): boolean {
    const reported = object(reportedStatus);
    const rawVolume = reported.volume;
    const volume = typeof rawVolume === "string" && rawVolume.trim() === "" ? Number.NaN : Number(rawVolume);
    if (!Number.isFinite(volume) || volume < 0 || volume > 100) return false;

    const rawVersion = reported.reported_status_version ?? reported.version;
    const parsedVersion = typeof rawVersion === "string" && rawVersion.trim() === "" ? Number.NaN : Number(rawVersion);
    const version = Number.isSafeInteger(parsedVersion) && parsedVersion >= 0 ? parsedVersion : 0;
    if (version <= this.reportedVolumeVersion) return false;

    this.reportedVolumeVersion = version;
    this.applyVolume(clamp(Math.round(volume), 0, 100));
    return true;
  }

  resetDeviceScope(): void {
    this.reportedVolumeVersion = -1;
    this.seenGroupCueEventIDs.clear();
    this.clearHalfDuplexTurnFence("设备会话已重置");
    this.sequence = 0;
    this.state = { volume: 64, expression: "calm", playback: "idle" };
    this.publishDeviceState();
  }

  setDuplexMode(mode: DuplexMode): void {
    if (this.duplexMode === mode) return;
    this.duplexMode = mode;
    this.syncCaptureMutedByPlayback();
    const halfDuplex = mode === "half_duplex";
    this.emit(
      "local",
      "duplex_mode",
      halfDuplex ? "已切换为单工收音" : "已切换为双工收音",
      halfDuplex ? "语音准入后，模型处理和整轮 TTS 播报结束前暂停浏览器麦克风与 PCM 上行" : "模型处理和 TTS 播报期间继续浏览器麦克风与 PCM 上行",
      "info"
    );
  }

  setExpression(expression: string): void {
    this.state.expression = expression;
    this.publishDeviceState();
  }

  stopPlayback(reason = "用户停止播放"): void {
    const wasActive = this.state.playback === "loading" || this.state.playback === "playing";
    const pcmPlaybackStopped = this.stopPCMPlayback(reason, true);
    const deliveryID = this.playbackAudioDeliveryID;
    if (this.playbackAudio) {
      this.playbackAudio.pause();
      this.playbackAudio.currentTime = 0;
      this.playbackAudio = null;
    }
    this.playbackAudioDeliveryID = "";
    if (wasActive) {
      if (!pcmPlaybackStopped) {
        if (deliveryID) this.sendPlaybackFeedback(deliveryID, "cancelled", reason);
        else this.send({ action: "playback", params: { state: "stopped", reason } });
      }
      this.state.playback = "stopped";
      this.syncCaptureMutedByPlayback();
      this.callbacks.onTTS("stopped");
      this.publishDeviceState();
      this.emit("local", "playback_stop", "设备播放已停止", reason, "warning");
    }
  }

  private async handleMessage(data: unknown): Promise<void> {
    if (data instanceof ArrayBuffer) {
      this.handlePCMPlaybackChunk(data);
      return;
    }
    if (data instanceof Blob) {
      this.handlePCMPlaybackChunk(await data.arrayBuffer());
      return;
    }
    if (typeof data !== "string") {
      this.emit("down", "binary", "收到未知 Gateway 二进制帧", "该帧未关联到当前 PCM 播放流", "warning");
      return;
    }
    let frame: JSONObject;
    try {
      frame = JSON.parse(data) as JSONObject;
    } catch {
      this.emit("down", "invalid", "收到无法解析的消息", data.slice(0, 160), "danger");
      return;
    }
    const action = text(frame.action) || "message";
    const descriptions: Record<string, [string, string, LinkTone]> = {
      connected: ["Gateway 握手完成", "AIUI WebSocket 已连接", "success"],
      started: ["Gateway 已接收音频会话", "PCM 数据可以开始上行", "success"],
      vad: ["检测到语音活动", "Gateway 返回 VAD 状态", "info"],
      finish: ["本轮交互已完成", "Gateway 收到 Agent terminal", "success"],
      error: ["设备链路发生错误", text(frame.message) || text(frame.code), "danger"]
    };
    const description = descriptions[action];
    if (description) this.emit("down", action, description[0], description[1], description[2], frame);
    if (action === "connected") {
      const sessionID = text(frame.session_id) || text(object(frame.data).session_id);
      this.gatewaySessionID = sessionID;
      this.callbacks.onSession(sessionID);
    }
    if (action === "device_state") {
      const reported = object(frame.data);
      if (this.syncReportedStatus(reported)) {
        this.emit("down", "device_state", "设备状态已同步", `扬声器音量 ${this.state.volume}%`, "success", frame);
      }
    }
    if (action === "status") {
      const data = object(frame.data);
      this.syncReportedStatus(object(data.reported_status));
    }
    if (action === "device_event") {
      const record = object(frame.data);
      const rawType = text(record.raw_type) || "DEVICE_EVENT";
      const payload = object(record.typed_payload);
      const status = text(payload.status);
      const callID = text(payload.call_id);
      this.emit(
        "down",
        rawType,
        `Gateway 已归档 ${rawType}`,
        [status, callID ? `call ${shortID(callID)}` : ""].filter(Boolean).join(" · ") || "设备事件已写入 Twin",
        status === "failed" ? "danger" : "success",
        record
      );
    }
    if (action === "started") {
      const cid = text(frame.cid);
      const rid = text(frame.rid);
      if (this.capturePhase === "starting" && cid === this.activeCID && rid === this.activeRID) {
        // Keep the previous conversation's audio suppressed until Gateway has
        // accepted this capture epoch. This closes the race where an old TTS
        // URL arrives between clicking record and receiving `started`.
        this.playbackSuppressed = false;
        this.audioFramesReady = true;
        this.setCapturePhase("streaming");
        this.resolveCaptureAck();
        this.emit("local", "continuous_ready", "连续对话已就绪", "每轮说完后无需点击，Agent 将自动判断语句结束", "success");
      } else {
        this.emit("down", "stale_started", "忽略过期的音频确认", `cid ${shortID(cid || "unknown")}`, "warning", frame);
      }
    }
    if (action === "mcp") await this.handleMCP(frame);
    if (action === "pcm_stream") this.handlePCMPlaybackControl(frame);
    if (action === "result") await this.handleResult(frame);
    if (action === "debug") this.handleDebugEvent(frame);
    if (action === "finish" || action === "error") {
      this.audioFramesReady = false;
      this.rejectCaptureAck(new Error(action === "error" ? text(frame.message) || "Gateway 音频会话失败" : "Gateway 音频会话已结束"));
      this.stopCaptureGraph();
      this.setCapturePhase("idle");
    }
  }

  private async handleMCP(frame: JSONObject): Promise<void> {
    const data = object(frame.data);
    const id = text(data.id) || text(frame.id);
    const method = text(data.method) || text(frame.method);
    const params = object(data.params);
    this.emit("down", "mcp", `Gateway 请求 ${method || "设备能力"}`, id ? `command ${shortID(id)}` : undefined, "info", frame);
    if (!id || !method) return;
    const cached = this.commandResults.get(id);
    if (cached) {
      this.send(cached);
      return;
    }
    const pending = this.commandExecutions.get(id);
    if (pending) {
      this.send(await pending);
      return;
    }
    let execution: Promise<JSONObject>;
    if (method === "initialize") {
      execution = Promise.resolve({
        id, action: "mcp", method,
        result: { protocolVersion: "2024-11-05", serverInfo: { name: "device-gateway-web-console", version: "1.0.0" }, capabilities: { tools: {} } }
      });
    } else if (method === "tools/list") {
      const tools = this.sharedCanvasAvailable ? [...baseTools, ...sharedCanvasTools] : baseTools;
      execution = Promise.resolve({ id, action: "mcp", method, result: { tools } });
    } else if (method === "tools/call") {
      execution = this.executeTool(id, method, params);
    } else {
      execution = Promise.resolve({ id, action: "mcp", method, error: { code: 3, message: `Unsupported MCP method: ${method}` } });
    }
    this.commandExecutions.set(id, execution);
    let response: JSONObject;
    try {
      response = await execution;
    } finally {
      if (this.commandExecutions.get(id) === execution) this.commandExecutions.delete(id);
    }
    this.commandResults.set(id, response);
    if (text(object(response.result).tool) === "voiceprint_enroll_capture") {
      window.setTimeout(() => {
        if (this.commandResults.get(id) === response) this.commandResults.delete(id);
      }, 60000);
    }
    this.send(response);
    this.emit("up", "mcp_ack", `设备已响应 ${method}`, `command ${shortID(id)}`, "success", redactAudioPayload(response));
  }

  private handlePCMPlaybackControl(frame: JSONObject): void {
    const event = text(frame.event);
    const streamID = text(frame.stream_id);
    const deliveryID = text(frame.delivery_id);
    if (event === "start") {
      const format = object(frame.format);
      const sampleRate = Number(format.sample_rate_hz);
      const channels = Number(format.channel_count);
      const encoding = text(format.encoding);
      if (!streamID || !deliveryID || encoding !== "PCM_S16LE" ||
        !Number.isInteger(sampleRate) || sampleRate < 8000 || sampleRate > 48000 ||
        !Number.isInteger(channels) || channels < 1 || channels > 2) {
        this.emit("down", "pcm_stream_invalid", "PCM 播放流格式无效", "Gateway 返回的 PCM 流缺少有效的格式或关联信息", "danger", frame);
        return;
      }
      if (this.playbackSuppressed) {
        this.sendPlaybackFeedback(deliveryID, "cancelled", "CONVERSATION_ENDED");
        this.emit("down", "pcm_stream_suppressed", "已忽略结束对话后的 PCM", "连续对话已经结束，未启动设备播放", "neutral", frame);
        return;
      }
      const cid = text(frame.cid);
      const rid = text(frame.rid);
      const playbackGeneration = Number(frame.playback_generation) || 0;
      const context = this.ensureAudioContext();
      const active = [...this.pcmPlaybacks.values()];
      const continuation = active.length > 0 && active.every((playback) =>
        this.isSamePCMResponse(playback, cid, rid, playbackGeneration));
      if (active.length > 0 && !continuation) {
        this.stopPlayback("新回复替换旧播放");
      }
      const nextStartAt = continuation
        ? Math.max(context.currentTime, ...active.map((playback) => playback.nextStartAt))
        : context.currentTime;
      const gain = context.createGain();
      gain.gain.value = this.state.volume / 100;
      gain.connect(context.destination);
      const playback: PCMPlaybackStream = {
        streamID,
        deliveryID,
        cid,
        rid,
        playbackGeneration,
        sampleRate,
        channels,
        nextStartAt,
        ended: false,
        started: false,
        terminalReported: false,
        gain,
        sources: new Set()
      };
      this.pcmPlayback = playback;
      this.pcmPlaybacks.set(this.pcmPlaybackKey(streamID, deliveryID), playback);
      this.state.playback = "loading";
      this.syncCaptureMutedByPlayback();
      this.callbacks.onTTS("loading", `pcm://${streamID}`);
      this.publishDeviceState();
      this.emit("down", "pcm_stream", "回复 PCM 已直传设备", "首个 PCM 到达即播放，不等待完整 WAV", "success", frame);
      return;
    }

    const playback = this.pcmPlaybacks.get(this.pcmPlaybackKey(streamID, deliveryID));
    if (!playback) return;
    if (event === "end") {
      playback.ended = true;
      this.completePCMPlaybackIfReady(playback);
      return;
    }
    if (event === "cancel") {
      const reasonCode = text(frame.reason_code);
      const reason = reasonCode || "Gateway 已取消 PCM 播放";
      this.stopPCMPlaybackStream(playback, reason, false);
      this.sendPlaybackFeedback(playback.deliveryID, "cancelled", reasonCode);
      if (this.pcmPlaybacks.size === 0 && (this.state.playback === "loading" || this.state.playback === "playing")) {
        this.state.playback = "stopped";
        this.syncCaptureMutedByPlayback();
        this.callbacks.onTTS("stopped");
        this.publishDeviceState();
      }
      this.emit("down", "pcm_stream_cancelled", "PCM 播放已取消", reason, "warning", frame);
    }
  }

  private handlePCMPlaybackChunk(buffer: ArrayBuffer): void {
    const playback = this.pcmPlayback;
    if (!playback || this.playbackSuppressed || buffer.byteLength === 0) return;
    const bytesPerFrame = playback.channels * 2;
    const frameCount = Math.floor(buffer.byteLength / bytesPerFrame);
    if (frameCount === 0) return;
    const samples = new Int16Array(buffer, 0, frameCount * playback.channels);
    const context = this.ensureAudioContext();
    const audioBuffer = context.createBuffer(playback.channels, frameCount, playback.sampleRate);
    for (let channel = 0; channel < playback.channels; channel += 1) {
      const output = audioBuffer.getChannelData(channel);
      for (let frame = 0; frame < frameCount; frame += 1) {
        output[frame] = samples[frame * playback.channels + channel] / 32768;
      }
    }
    const source = context.createBufferSource();
    source.buffer = audioBuffer;
    source.connect(playback.gain);
    playback.sources.add(source);
    source.addEventListener("ended", () => {
      playback.sources.delete(source);
      source.disconnect();
      this.completePCMPlaybackIfReady(playback);
    }, { once: true });
    const startAt = Math.max(playback.nextStartAt, context.currentTime + 0.02);
    source.start(startAt);
    playback.nextStartAt = startAt + frameCount / playback.sampleRate;
    if (!playback.started) {
      playback.started = true;
      this.state.playback = "playing";
      this.syncCaptureMutedByPlayback();
      this.sendPlaybackFeedback(playback.deliveryID, "started");
      this.callbacks.onTTS("playing", `pcm://${playback.streamID}`);
      this.publishDeviceState();
    }
  }

  private stopPCMPlayback(reason: string, notifyGateway: boolean): boolean {
    const playbacks = new Set(this.pcmPlaybacks.values());
    if (this.pcmPlayback) playbacks.add(this.pcmPlayback);
    if (playbacks.size === 0) return false;
    this.pcmPlayback = null;
    this.pcmPlaybacks.clear();
    for (const playback of playbacks) {
      this.stopPCMPlaybackStream(playback, reason, notifyGateway);
    }
    return true;
  }

  private stopPCMPlaybackStream(playback: PCMPlaybackStream, reason: string, notifyGateway: boolean): void {
    playback.terminalReported = true;
    this.pcmPlaybacks.delete(this.pcmPlaybackKey(playback.streamID, playback.deliveryID));
    if (this.pcmPlayback === playback) this.pcmPlayback = null;
    for (const source of playback.sources) {
      try { source.stop(); } catch { /* the source may have ended already */ }
      source.disconnect();
    }
    playback.sources.clear();
    playback.gain.disconnect();
    if (notifyGateway) this.sendPlaybackFeedback(playback.deliveryID, "cancelled", reason);
  }

  private completePCMPlaybackIfReady(playback: PCMPlaybackStream): void {
    if (playback.terminalReported || !playback.ended || playback.sources.size !== 0) return;
    playback.terminalReported = true;
    this.pcmPlaybacks.delete(this.pcmPlaybackKey(playback.streamID, playback.deliveryID));
    if (this.pcmPlayback === playback) this.pcmPlayback = null;
    playback.gain.disconnect();
    this.sendPlaybackFeedback(playback.deliveryID, "completed");
    if (this.pcmPlaybacks.size === 0) {
      this.state.playback = "completed";
      this.syncCaptureMutedByPlayback();
      this.callbacks.onTTS("completed", `pcm://${playback.streamID}`);
      this.publishDeviceState();
    }
    this.emit("local", "pcm_playback_complete", "浏览器 PCM 播放结束", "已向 Gateway 回传真实播放完成", "success");
  }

  private pcmPlaybackKey(streamID: string, deliveryID: string): string {
    return `${streamID}\u0000${deliveryID}`;
  }

  private isSamePCMResponse(playback: PCMPlaybackStream, cid: string, rid: string, generation: number): boolean {
    if (generation > 0 || playback.playbackGeneration > 0) {
      return generation > 0 && generation === playback.playbackGeneration;
    }
    return cid !== "" && rid !== "" && cid === playback.cid && rid === playback.rid;
  }

  private sendPlaybackFeedback(deliveryID: string, state: "started" | "completed" | "cancelled" | "failed", reasonCode = ""): void {
    if (!deliveryID) return;
    const frame: JSONObject = {
      action: "playback",
      delivery_id: deliveryID,
      state,
      occurred_unix_ms: Date.now()
    };
    if (reasonCode) frame.reason_code = reasonCode;
    this.send(frame);
  }

  private async executeTool(id: string, method: string, params: JSONObject): Promise<JSONObject> {
    const name = text(params.name) || text(params.tool) || text(params.action);
    const args = object(params.arguments);
    if (sharedCanvasToolNames.has(name)) {
      return this.executeSharedCanvasTool(id, method, name, args);
    }
    if (name === "audio_speaker_get_volume") {
      return this.toolSuccess(id, method, name, { volume: this.state.volume });
    }
    if (name === "audio_speaker_set_volume") {
      const requested = Number(args.volume ?? params.volume);
      if (!Number.isFinite(requested)) return this.toolFailure(id, method, name, "volume must be a number");
      this.setLocalVolume(requested);
      this.emit("local", "device_action", "扬声器音量已调整", `当前音量 ${this.state.volume}%`, "success");
      return this.toolSuccess(id, method, name, { volume: this.state.volume });
    }
    if (name === "ls.playback_control") {
      this.stopPlayback("Agent 请求停止播放");
      return this.toolSuccess(id, method, name, { playback: "stopped" });
    }
    if (name === "screen_show_emoji") {
      const expression = text(args.name) || text(args.expression) || "calm";
      this.setExpression(expression);
      this.emit("local", "device_action", "屏幕表情已切换", expression, "success");
      return this.toolSuccess(id, method, name, { expression });
    }
    if (name === "build_action_sequence") {
      const descValue = args.desc ?? params.desc;
      const actionsValue = args.actions ?? params.actions;
      const emotionValue = args.emotion ?? params.emotion;
      if (typeof descValue !== "string" || !descValue.trim()) {
        return this.toolFailure(id, method, name, "desc must be a non-empty string");
      }
      if (typeof emotionValue !== "string" || !emotionValue.trim()) {
        return this.toolFailure(id, method, name, "emotion must be a non-empty string");
      }
      if (descValue.trim().length > 500) return this.toolFailure(id, method, name, "desc must not exceed 500 characters");
      if (emotionValue.trim().length > 32) return this.toolFailure(id, method, name, "emotion must not exceed 32 characters");
      const parsed = parseVirtualActionSequence(actionsValue);
      if (parsed.ok === false) return this.toolFailure(id, method, name, parsed.message);

      const traceToken = stableTraceToken(id);
      const execution = {
        call_id: id,
        trace_token: traceToken,
        segment_count: parsed.actions.length,
        queued_action_count: parsed.actions.length,
        failed_action_count: 0,
        invalid_segment_count: 0,
        execution_state: "queued",
        virtual_device: true,
        message: "浏览器虚拟动作已入队，仅用于演示，不代表物理执行"
      };
      this.queueVirtualActionSequence(id, traceToken, parsed.actions, descValue.trim(), emotionValue.trim());
      return this.toolSuccess(id, method, name, execution);
    }
    if (name === "voiceprint_enroll_capture") {
      const duration = Number(args.duration_ms ?? params.duration_ms ?? 5000);
      if (!Number.isInteger(duration) || duration < 1000 || duration > 15000) {
        return this.toolFailure(id, method, name, "duration_ms must be between 1000 and 15000");
      }
      if (this.capturePhase !== "idle") {
        return this.toolFailure(id, method, name, "continuous conversation must stop before voiceprint capture");
      }
      try {
        const captured = await this.captureVoiceprintWAV(duration);
        const encoded = bytesToBase64(new Uint8Array(captured.wav));
        this.emit("local", "voiceprint_captured", "主人声纹录音完成", `${(captured.durationMS / 1000).toFixed(1)} 秒 · WAV 16 kHz / mono`, "success");
        return {
          id, action: "mcp", method,
          result: { tool: name, audio_base64: encoded, content_type: "audio/wav", duration_ms: captured.durationMS }
        };
      } catch (error) {
        this.emit("local", "voiceprint_capture_error", "声纹录音失败", errorText(error), "danger");
        return this.toolFailure(id, method, name, errorText(error));
      }
    }
    return this.toolFailure(id, method, name || "unknown", "tool is not available on this device");
  }

  private async executeSharedCanvasTool(id: string, method: string, name: string, args: JSONObject): Promise<JSONObject> {
    if (!this.sharedCanvasAvailable || !this.sharedCanvasToolEndpoint || !this.consoleSessionID) {
      return this.toolFailure(id, method, name, "Shared Canvas is not configured for this virtual device");
    }
    try {
      const response = await fetch(this.sharedCanvasToolEndpoint, {
        method: "POST",
        credentials: "same-origin",
        headers: {
          "Content-Type": "application/json",
          "X-Device-Gateway-Dev-Session": this.consoleSessionID
        },
        body: JSON.stringify({ call_id: id, name, arguments: args })
      });
      if (!response.ok) throw new Error(await responseMessage(response, "Shared Canvas tool failed"));
      const result = object(await response.json());
      const sceneID = text(result.scene_id);
      this.emit(
        "local",
        "shared_canvas_tool",
        `画板工具 ${name} 已执行`,
        sceneID ? `Scene ${shortID(sceneID)} · revision ${text(result.revision) || "-"}` : "Shared Canvas 已响应",
        "success",
        result
      );
      return this.toolSuccess(id, method, name, result);
    } catch (error) {
      const message = errorText(error);
      this.emit("local", "shared_canvas_error", `画板工具 ${name} 失败`, message, "danger");
      return this.toolFailure(id, method, name, message);
    }
  }

  private queueVirtualActionSequence(
    callID: string,
    traceToken: number,
    actions: VirtualJointAction[],
    desc: string,
    emotion: string
  ): void {
    // robot-xlr clears its pending motion queue when a new sequence arrives.
    const generation = ++this.virtualActionGeneration;
    this.activeVirtualAction = { callID, traceToken, actionCount: actions.length, desc };
    window.setTimeout(() => void this.runVirtualActionSequence(generation, callID, traceToken, actions, desc, emotion), 0);
  }

  private invalidateVirtualActionSequence(): void {
    ++this.virtualActionGeneration;
    this.activeVirtualAction = null;
  }

  private cancelVirtualActionSequence(reason: string): void {
    const active = this.activeVirtualAction;
    this.invalidateVirtualActionSequence();
    if (!active) return;
    this.emit(
      "local",
      "device_action_cancelled",
      "浏览器虚拟动作已取消",
      reason,
      "warning",
      {
        call_id: active.callID,
        trace_token: active.traceToken,
        action_count: active.actionCount,
        desc: active.desc,
        execution_state: "cancelled",
        source: VIRTUAL_DEVICE_SOURCE,
        confirmed: true,
        virtual_device: true
      }
    );
  }

  private async runVirtualActionSequence(
    generation: number,
    callID: string,
    traceToken: number,
    actions: VirtualJointAction[],
    desc: string,
    emotion: string
  ): Promise<void> {
    if (generation !== this.virtualActionGeneration) return;
    const common = {
      call_id: callID,
      trace_token: traceToken,
      source: VIRTUAL_DEVICE_SOURCE,
      confirmed: true,
      virtual_device: true
    };
    this.emit(
      "local",
      "device_action_queued",
      "浏览器虚拟动作已入队",
      `${actions.length} 个关节动作 · 仅用于演示，不代表物理执行`,
      "info",
      { ...common, execution_state: "queued", action_count: actions.length, desc, emotion }
    );

    for (let index = 0; index < actions.length; index += 1) {
      const action = actions[index];
      await virtualActionDelay(action);
      if (generation !== this.virtualActionGeneration) return;
      const result = {
        ...common,
        action_index: index,
        joint_id: action.jointID,
        target_angle: action.targetAngle,
        move_time_ms: action.moveTimeMS,
        wait_time_ms: action.waitTimeMS,
        status: "success",
        error_code: 0,
        completed_at_tick: browserCompletedTick()
      };
      this.emit(
        "local",
        "device_action_result",
        `虚拟关节 ${action.jointID} 动作完成`,
        `#${index + 1} · ${action.targetAngle}° · 浏览器模拟确认`,
        "success",
        result
      );
      this.send({
        type: "event",
        data: { type: "EVENT_MCP_ACTION_RESULT", msg: JSON.stringify(result) }
      });
    }

    this.emit(
      "local",
      "device_action_complete",
      "浏览器虚拟动作序列完成",
      `${actions.length} 个动作均已模拟，不代表物理关节执行`,
      "success",
      { ...common, execution_state: "completed", action_count: actions.length, status: "success", error_code: 0 }
    );
    if (generation === this.virtualActionGeneration && this.activeVirtualAction?.callID === callID) {
      this.activeVirtualAction = null;
    }
  }

  private toolSuccess(id: string, method: string, tool: string, value: JSONObject): JSONObject {
    return {
      id, action: "mcp", method,
      result: { tool, ...value, content: [{ type: "text", text: JSON.stringify({ ok: true, ...value }) }] }
    };
  }

  private toolFailure(id: string, method: string, tool: string, message: string): JSONObject {
    return { id, action: "mcp", method, error: { code: 2, message, tool } };
  }

  private async handleResult(frame: JSONObject): Promise<void> {
    const data = object(frame.data);
    const sub = text(data.sub);
    const numberedIATInterrupt = sub === "iat"
      && data.is_last === false
      && typeof data.result_id === "number"
      && Number.isFinite(data.result_id);
    if (numberedIATInterrupt) {
      const transcript = text(data.text);
      this.stopPlayback(transcript ? `检测到新语音：${transcript}` : "Gateway 请求打断当前播放");
      this.emit(
        "down",
        "playback_interrupt",
        "Gateway 已打断设备播放",
        transcript ? `非最终 IAT · ${transcript}` : "带编号的非最终 IAT",
        "warning",
        frame
      );
      return;
    }
    if (sub !== "tts") {
      this.emit("down", "result", "收到设备结果", "非 TTS 结果", "info", frame);
      return;
    }
    const deliveryID = text(frame.delivery_id) || text(data.delivery_id);
    const encoded = text(data.content);
    let decoded = "";
    try {
      decoded = window.atob(encoded);
    } catch {
      this.emit("down", "tts_error", "TTS 地址解析失败", "Gateway 返回了无效的 base64 content", "danger", frame);
      return;
    }
    let url: string;
    try {
      const parsed = new URL(decoded, window.location.href);
      if (parsed.protocol !== "http:" && parsed.protocol !== "https:") throw new Error("unsupported TTS URL protocol");
      url = parsed.toString();
    } catch {
      this.emit("down", "tts_error", "TTS 地址无效", "Gateway 返回的播放地址不是有效 HTTP URL", "danger", frame);
      return;
    }
    if (this.playbackSuppressed) {
      if (deliveryID) this.sendPlaybackFeedback(deliveryID, "cancelled", "CONVERSATION_ENDED");
      else this.send({ action: "playback", params: { state: "stopped", reason: "连续对话已结束" } });
      this.emit("down", "tts_suppressed", "已忽略结束对话后的回复音频", "连续对话已经结束，未启动设备播放", "neutral", frame);
      return;
    }
    this.emit("down", "tts", "回复音频已交付设备", "设备扬声器正在拉取 Gateway TTS 流", "success", frame);
    this.stopPlayback("新回复替换旧播放");
    const audio = new Audio(url);
    audio.volume = this.state.volume / 100;
    this.playbackAudio = audio;
    this.playbackAudioDeliveryID = deliveryID;
    this.state.playback = "loading";
    this.syncCaptureMutedByPlayback();
    this.callbacks.onTTS("loading", url);
    this.publishDeviceState();
    audio.addEventListener("playing", () => {
      const remainingMS = Number.isFinite(audio.duration)
        ? Math.max(0, Math.round((audio.duration - audio.currentTime) * 1000))
        : 0;
      if (deliveryID) this.sendPlaybackFeedback(deliveryID, "started");
      else this.send({ action: "playback", params: { state: "playing", remaining_ms: remainingMS } });
      this.state.playback = "playing";
      this.syncCaptureMutedByPlayback();
      this.callbacks.onTTS("playing", url);
      this.publishDeviceState();
    });
    audio.addEventListener("ended", () => {
      if (deliveryID) this.sendPlaybackFeedback(deliveryID, "completed");
      else this.send({ action: "playback", params: { state: "ended" } });
      this.playbackAudio = null;
      this.playbackAudioDeliveryID = "";
      this.state.playback = "completed";
      this.syncCaptureMutedByPlayback();
      this.callbacks.onTTS("completed", url);
      this.publishDeviceState();
      this.emit("local", "playback_complete", "浏览器本地播放结束", deliveryID ? "调试设备已向 Gateway 回传播放完成；不代表生产固件" : "未收到交付标识，不计入生产播放终态", "success");
    });
    audio.addEventListener("error", () => {
      if (deliveryID) this.sendPlaybackFeedback(deliveryID, "failed", "BROWSER_AUDIO_ERROR");
      else this.send({ action: "playback", params: { state: "failed" } });
      this.playbackAudio = null;
      this.playbackAudioDeliveryID = "";
      this.state.playback = "failed";
      this.syncCaptureMutedByPlayback();
      this.callbacks.onTTS("failed", url);
      this.publishDeviceState();
      this.emit("local", "playback_error", "回复音频播放失败", "请检查 TTS 地址和浏览器声音权限", "danger");
    });
    try {
      await audio.play();
    } catch (error) {
      if (deliveryID) this.sendPlaybackFeedback(deliveryID, "failed", "BROWSER_AUTOPLAY_REJECTED");
      else this.send({ action: "playback", params: { state: "failed" } });
      this.state.playback = "failed";
      this.syncCaptureMutedByPlayback();
      this.emit("local", "audio_permission", "浏览器阻止了自动播放", errorText(error), "warning");
      this.callbacks.onTTS("failed", url);
      this.publishDeviceState();
    }
  }

  private handleDebugEvent(frame: JSONObject): void {
    const data = object(frame.data);
    const kind = text(data.kind);
    if (kind === "asr") {
      const transcript = text(data.text);
      if (!transcript || text(data.asr_type) !== "utterance_committed") return;
      const shouldSubmit = data.should_submit === true;
      const identity = text(data.identity) || "unverified";
      const reason = text(data.decision_reason) || text(data.quality_status);
      this.emit(
        "up",
        shouldSubmit ? "asr_final" : "voice_rejected",
        transcript,
        shouldSubmit ? `语音已准入 · ${identity}${reason ? ` · ${reason}` : ""}` : `本句未提交 · ${reason || identity}`,
        shouldSubmit ? "success" : "warning",
        data
      );
      if (shouldSubmit) this.armHalfDuplexTurnFence("ASR 已准入本轮语音");
      return;
    }
    if (kind === "agent_reply") {
      const reply = text(data.text);
      if (!reply) return;
      const lane = text(data.lane);
      this.emit(
        "down",
        "agent_reply",
        reply,
        [`TTS ${lane || "OUTPUT"}`, `Run ${shortID(text(data.run_id) || "pending")}`].join(" · "),
        "info",
        data
      );
      return;
    }
    if (kind === "group_candidate") {
      const phase = text(data.state) || "PRE_OPEN";
      const transcript = text(data.text);
      const threshold = Number(data.effective_threshold);
      this.emit(
        "up",
        "group_candidate",
        transcript || "检测到参与者候选",
        [
          phase,
          Number.isFinite(threshold) && threshold > 0 ? `主人阈值 ${threshold.toFixed(2)}` : "",
        ].filter(Boolean).join(" · "),
        "info",
        data
      );
      return;
    }
    if (kind === "playback_asr_suppressed") {
      const reason = text(data.reason) || "playback_artifact";
      this.emit(
        "up",
        "playback_asr_suppressed",
        "播报期间已过滤非主人短片段",
        [reason, text(data.text) ? `“${text(data.text)}”` : ""].filter(Boolean).join(" · "),
        "neutral",
        data
      );
      return;
    }
    if (kind === "group_state") {
      const state = text(data.state) || "OFF";
      const reason = text(data.reason);
      this.emit(
        "down",
        "group_state",
        state === "OPEN" ? "伴听模式已开启" : state === "PRE_OPEN" ? "伴听模式等待 Agent 判定" : "伴听模式已关闭",
        [state, reason].filter(Boolean).join(" · "),
        state === "OPEN" ? "success" : "info",
        data
      );
      return;
    }
    if (kind === "group_cue") {
      this.syncGroupCue(data);
      return;
    }
    if (kind === "turn_accepted") {
      this.armHalfDuplexTurnFence("Agent 已接收本轮输入", text(data.run_id));
      this.emit("down", "turn_accepted", "Agent 已接收本轮输入", `Run ${shortID(text(data.run_id))}`, "info", data);
      return;
    }
    if (kind === "run_state") {
      const status = text(data.status) || "RUNNING";
      this.emit("down", "run_state", `Agent ${status}`, `Run ${shortID(text(data.run_id) || "pending")}${text(data.reason_code) ? ` · ${text(data.reason_code)}` : ""}`, status.includes("FAILED") ? "danger" : "info", data);
      return;
    }
    if (kind === "output_delta") {
      const lane = text(data.lane) || "OUTPUT";
      const delta = text(data.text);
      this.emit("down", "agent_delta", delta || `${lane} 输出`, `${lane} · ${data.is_final === true ? "final" : `delta ${String(data.delta_seq || "—")}`}`, "info", data);
      return;
    }
    if (kind === "quick_decision") {
      const decision = text(data.decision) || "QUICK_DECISION";
      const reason = text(data.reason_code);
      const unavailable = ["QUICK_ERROR", "QUICK_TIMEOUT", "QUICK_NO_DECISION"].includes(reason);
      this.emit(
        "down",
        "quick_decision",
        unavailable ? "Quick 不可用，已切换 Main" : `Quick · ${decision}`,
        [text(data.wait_mode), reason].filter(Boolean).join(" · "),
        unavailable ? "warning" : "info",
        data
      );
      return;
    }
    if (kind === "tool_request") {
      const tool = text(data.tool_name) || "未命名工具";
      this.emit("down", "tool_request", `Agent 调用 ${tool}`, `${text(data.execution_domain) || "execution domain —"}${data.approval_required === true ? " · 需要批准" : ""}`, "warning", data);
      return;
    }
    if (kind === "action_state") {
      this.emit("down", "action_state", `工具执行 ${text(data.status) || "更新"}`, `Action ${shortID(text(data.action_id) || "pending")}`, text(data.status).includes("FAILED") ? "danger" : "success", data);
      return;
    }
    if (kind === "agent_error") {
      this.clearHalfDuplexTurnFence("Agent Runtime 异常");
      this.emit("down", "agent_error", "Agent Runtime 异常", [text(data.error_code), text(data.reason_code)].filter(Boolean).join(" · "), "danger", data);
      return;
    }
    if (kind === "turn_settled") {
      const runID = text(data.run_id);
      const status = text(data.status);
      const failed = status.includes("FAILED");
      if (!this.halfDuplexTurnRunID || this.halfDuplexTurnRunID === runID) {
        this.clearHalfDuplexTurnFence("本轮模型与 TTS 已结束");
      }
      this.emit(
        "down",
        "turn_settled",
        failed ? "本轮处理失败，连续对话仍保持" : "本轮播报已结束",
        `Run ${shortID(runID || "pending")}`,
        failed ? "danger" : "success",
        data
      );
      return;
    }
    if (kind === "terminal") {
      this.emit("down", "turn_terminal", "Agent 模型处理完成", text(data.status), "success", data);
    }
  }

  syncGroupCue(value: unknown): boolean {
    const data = object(value);
    const action = text(data.action) || "IGNORE";
    const reason = text(data.reason_code);
    const matchedWakeWord = text(data.matched_wake_word);
	const requestStatus = text(data.request_status);
    const startsRun = data.start_normal_run === true;
    const eventKey = text(data.event_id) || [text(data.client_turn_id), text(data.utterance_id), action, reason].join("|");
    if (eventKey && this.seenGroupCueEventIDs.has(eventKey)) return false;
    if (eventKey) {
      this.seenGroupCueEventIDs.add(eventKey);
      while (this.seenGroupCueEventIDs.size > 128) {
        const oldest = this.seenGroupCueEventIDs.values().next().value;
        if (!oldest) break;
        this.seenGroupCueEventIDs.delete(oldest);
      }
    }
    const isPendingRequest = action === "REQUEST_TO_SPEAK" && requestStatus === "PENDING";
    // A group-only observation has no RunTerminal.  It must release the
    // optimistic ASR admission fence, otherwise half-duplex would stay muted.
    if (!startsRun && !this.halfDuplexTurnRunID) this.clearHalfDuplexTurnFence("群聊内容未创建回复 Run");
    if (isPendingRequest) this.playRequestToSpeakTone();
    const title = isPendingRequest
      ? "小土豆申请发言"
      : startsRun
        ? "主人 Cue 已识别，正在创建回复"
        : action === "IGNORE" && reason === "no_wake_word"
          ? "已记录群聊内容，不创建回复"
          : action === "REJECT_NON_OWNER_CUE"
            ? "非主人 Cue 已拒绝"
            : "群聊 Cue 已处理";
    this.emit(
      "down",
      "group_cue",
      title,
      [text(data.group_state), `Cue ${action}`, requestStatus ? `申请 ${requestStatus}` : "", reason, matchedWakeWord ? `唤醒词 ${matchedWakeWord}` : ""]
        .filter(Boolean)
        .join(" · "),
      startsRun ? "success" : isPendingRequest || action === "REJECT_NON_OWNER_CUE" ? "warning" : "info",
      data
    );
    return true;
  }

  private async startContinuousCapture(generation: number): Promise<void> {
    const context = this.ensureAudioContext();
    const resumeAttempt = context.state === "running" ? Promise.resolve() : context.resume();
    let stream: MediaStream;
    try {
      stream = await this.acquireMicrophone();
    } catch (error) {
      if (generation === this.captureGeneration) this.setCapturePhase("idle");
      throw error;
    }
    if (generation !== this.captureGeneration || this.capturePhase !== "starting" || this.socket?.readyState !== WebSocket.OPEN) {
      stream.getTracks().forEach((track) => track.stop());
      return;
    }
    try {
      await withTimeout(resumeAttempt, 2500, "浏览器音频处理器未能启动");
      await this.ensurePCM16Processor(context);
      if (generation !== this.captureGeneration || this.capturePhase !== "starting") {
        stream.getTracks().forEach((track) => track.stop());
        return;
      }
      const source = context.createMediaStreamSource(stream);
      const node = await this.createPCM16CaptureNode(context, (chunk) => {
        const socket = this.socket;
        if (this.canForwardCapturedAudio() && socket) {
          socket.send(chunk);
        }
      });
      const gain = context.createGain();
      gain.gain.value = 0;
      source.connect(node);
      node.connect(gain);
      gain.connect(context.destination);
      this.captureStream = stream;
      this.captureSource = source;
      this.captureNode = node;
      this.silentGain = gain;
      this.syncCaptureMutedByPlayback();
      this.audioFramesReady = false;
      const stamp = Date.now();
      this.activeCID = `web-${stamp}`;
      this.activeRID = String(stamp);
      const acknowledged = new Promise<void>((resolve, reject) => {
        this.captureAckResolve = resolve;
        this.captureAckReject = reject;
        this.captureAckTimer = window.setTimeout(() => this.rejectCaptureAck(new Error("Gateway 未确认连续音频会话")), 5000);
      });
      this.send({
        action: "start",
        cid: this.activeCID,
        rid: this.activeRID,
        tag: "device-gateway-web-continuous",
        params: { data_type: "audio", aue: "raw", fullduplex: true }
      });
      this.emit(
        "up",
        "audio_start",
        "连续对话正在启动",
        this.duplexMode === "half_duplex"
          ? "AIUI start · 连续 PCM16 / 16 kHz / mono · 浏览器单工上行闸门"
          : "AIUI start · 双工 · PCM16 / 16 kHz / mono",
        "info"
      );
      await acknowledged;
    } catch (error) {
      if (generation === this.captureGeneration) {
        this.stopCaptureGraph();
        this.activeCID = "";
        this.activeRID = "";
        this.setCapturePhase("idle");
      } else {
        stream.getTracks().forEach((track) => track.stop());
      }
      throw error;
    }
  }

  private async captureVoiceprintWAV(durationMS: number): Promise<VoiceprintCaptureResult> {
    this.stopPlayback("声纹录制开始");
    window.clearTimeout(this.preparedVoiceprintTimer);
    this.preparedVoiceprintTimer = 0;
    const stream = this.preparedVoiceprintStream || await this.acquireMicrophone();
    this.preparedVoiceprintStream = null;
    const context = this.ensureAudioContext();
    const resumeAttempt = context.state === "running" ? Promise.resolve() : context.resume();
    let source: MediaStreamAudioSourceNode | null = null;
    let node: AudioWorkletNode | ScriptProcessorNode | null = null;
    let gain: GainNode | null = null;
    try {
      await withTimeout(resumeAttempt, 2500, "浏览器音频处理器未能启动");
      await this.ensurePCM16Processor(context);
      source = context.createMediaStreamSource(stream);
      gain = context.createGain();
      gain.gain.value = 0;
      const targetBytes = Math.round(durationMS * 32);
      const chunks: Uint8Array[] = [];
      let bytes = 0;
      let acceptChunk: (chunk: Uint8Array) => void = () => undefined;
      node = await this.createPCM16CaptureNode(context, (chunk) => acceptChunk(chunk));
      source.connect(node);
      node.connect(gain);
      gain.connect(context.destination);
      this.setVoiceprintCapturePhase("recording");
      this.emit("local", "voiceprint_recording", "正在录制主人声纹", `请朗读引导语，完成后点击“结束并提交” · 最长 ${durationMS / 1000} 秒`, "info");
      const pcm = await new Promise<Uint8Array>((resolve, reject) => {
        let settled = false;
        let timeout = 0;
        const fail = (error: Error) => {
          if (settled) return;
          settled = true;
          window.clearTimeout(timeout);
          reject(error);
        };
        const finish = () => {
          if (settled) return;
          if (bytes < 32000) {
            fail(new Error("有效录音不足 1 秒，请继续朗读后再点击结束"));
            return;
          }
          settled = true;
          window.clearTimeout(timeout);
          const joined = new Uint8Array(Math.min(bytes, targetBytes));
          let offset = 0;
          for (const chunk of chunks) {
            const remaining = joined.length - offset;
            if (remaining <= 0) break;
            const part = chunk.subarray(0, remaining);
            joined.set(part, offset);
            offset += part.length;
          }
          resolve(joined);
        };
        timeout = window.setTimeout(() => fail(new Error(`声纹录音超过 ${durationMS / 1000} 秒上限，请重新开始并在朗读完成后点击结束`)), durationMS + 1000);
        this.finishVoiceprintCaptureRequest = finish;
        this.abortVoiceprintCaptureRequest = fail;
        acceptChunk = (chunk: Uint8Array) => {
          if (settled) return;
          chunks.push(chunk);
          bytes += chunk.byteLength;
          if (bytes >= targetBytes) {
            fail(new Error(`声纹录音达到 ${durationMS / 1000} 秒上限，请重新开始并在朗读完成后点击结束`));
          }
        };
      });
      return { wav: pcm16WAV(pcm, 16000, 1), durationMS: Math.round(pcm.byteLength / 32) };
    } finally {
      this.finishVoiceprintCaptureRequest = null;
      this.abortVoiceprintCaptureRequest = null;
      this.setVoiceprintCapturePhase("idle");
      node?.disconnect();
      source?.disconnect();
      gain?.disconnect();
      stream.getTracks().forEach((track) => track.stop());
    }
  }

  private setCapturePhase(phase: CapturePhase): void {
    this.capturePhase = phase;
    this.callbacks.onCapturePhase(phase);
    this.callbacks.onListening(phase === "streaming");
  }

  private canForwardCapturedAudio(): boolean {
    return this.capturePhase === "streaming"
      && this.audioFramesReady
      && !this.captureMutedByPlayback
      && this.socket?.readyState === WebSocket.OPEN;
  }

  private syncCaptureMutedByPlayback(): void {
    const playbackActive = this.state.playback === "loading" || this.state.playback === "playing";
    const muted = this.duplexMode === "half_duplex" &&
      (playbackActive || this.halfDuplexTurnPending) && this.captureStream !== null;
    if (this.captureMutedByPlayback === muted) return;
    this.captureMutedByPlayback = muted;
    for (const track of this.captureStream?.getAudioTracks() || []) track.enabled = !muted;
    this.callbacks.onCaptureMuted?.(muted);
    this.emit(
      "local",
      muted ? "half_duplex_capture_paused" : "half_duplex_capture_resumed",
      muted ? "单工已暂停麦克风" : "单工已恢复麦克风",
      muted
        ? "本轮模型处理或 TTS 播报期间不采集、不上行 PCM"
        : "本轮模型与 TTS 已结束，恢复连续收音",
      "info"
    );
  }

  private armHalfDuplexTurnFence(reason: string, runID = ""): void {
    if (!this.halfDuplexTurnPending) {
      this.halfDuplexTurnPending = true;
      this.emit("local", "half_duplex_turn_started", "单工已锁定本轮收音", reason, "info");
    }
    if (runID) this.halfDuplexTurnRunID = runID;
    this.syncCaptureMutedByPlayback();
  }

  private clearHalfDuplexTurnFence(reason: string): void {
    if (!this.halfDuplexTurnPending && !this.halfDuplexTurnRunID) return;
    this.halfDuplexTurnPending = false;
    this.halfDuplexTurnRunID = "";
    this.syncCaptureMutedByPlayback();
    this.emit("local", "half_duplex_turn_settled", "单工本轮已结束", reason, "info");
  }

  private setVoiceprintCapturePhase(phase: VoiceprintCapturePhase): void {
    if (this.voiceprintCapturePhase === phase) return;
    this.voiceprintCapturePhase = phase;
    this.callbacks.onVoiceprintCapture?.(phase);
  }

  private resolveCaptureAck(): void {
    window.clearTimeout(this.captureAckTimer);
    this.captureAckTimer = 0;
    const resolve = this.captureAckResolve;
    this.captureAckResolve = null;
    this.captureAckReject = null;
    resolve?.();
  }

  private rejectCaptureAck(error: Error): void {
    window.clearTimeout(this.captureAckTimer);
    this.captureAckTimer = 0;
    const reject = this.captureAckReject;
    this.captureAckResolve = null;
    this.captureAckReject = null;
    reject?.(error);
  }

  private send(frame: JSONObject): void {
    if (!this.socket || this.socket.readyState !== WebSocket.OPEN) return;
    this.socket.send(JSON.stringify(frame));
  }

  private emit(
    direction: ProtocolEvent["direction"],
    type: string,
    title: string,
    detail: string | undefined,
    tone: LinkTone,
    raw?: unknown
  ): void {
    this.callbacks.onEvent({ id: `${Date.now()}-${++this.sequence}`, at: Date.now(), direction, type, title, detail, tone, raw });
  }

  private publishDeviceState(): void {
    this.callbacks.onDeviceState({ ...this.state });
  }

  private applyVolume(volume: number): void {
    const changed = this.state.volume !== volume;
    this.state.volume = volume;
    if (this.playbackAudio) this.playbackAudio.volume = volume / 100;
    for (const playback of this.pcmPlaybacks.values()) playback.gain.gain.value = volume / 100;
    if (changed) this.publishDeviceState();
  }

  private ensureAudioContext(): AudioContext {
    if (!this.audioContext) this.audioContext = new AudioContext();
    return this.audioContext;
  }

  // This is a local browser notification, not Agent TTS. It is deliberately
  // played only after a prior user gesture has unlocked the AudioContext, so a
  // pending request cannot bypass browser autoplay/permission rules.
  private playRequestToSpeakTone(): void {
    const context = this.audioContext;
    if (!context || context.state !== "running") return;
    try {
      const now = context.currentTime;
      const gain = context.createGain();
      const oscillator = context.createOscillator();
      oscillator.type = "sine";
      oscillator.frequency.setValueAtTime(880, now);
      oscillator.frequency.exponentialRampToValueAtTime(1175, now + 0.1);
      gain.gain.setValueAtTime(0.0001, now);
      gain.gain.exponentialRampToValueAtTime(0.075, now + 0.012);
      gain.gain.exponentialRampToValueAtTime(0.0001, now + 0.14);
      oscillator.connect(gain);
      gain.connect(context.destination);
      oscillator.start(now);
      oscillator.stop(now + 0.15);
      oscillator.addEventListener("ended", () => {
        oscillator.disconnect();
        gain.disconnect();
      }, { once: true });
    } catch {
      // A notification must never disturb the Gateway voice path.
    }
  }

  private async primeHTMLMedia(): Promise<void> {
    const objectURL = URL.createObjectURL(silentWaveBlob());
    const audio = new Audio(objectURL);
    audio.preload = "auto";
    try {
      await audio.play();
      audio.pause();
    } finally {
      URL.revokeObjectURL(objectURL);
    }
  }

  private canUseAudioWorklet(context: AudioContext): boolean {
    return typeof AudioWorkletNode !== "undefined" && typeof context.audioWorklet?.addModule === "function";
  }

  private ensurePCM16Processor(context: AudioContext): Promise<void> {
    if (this.canUseAudioWorklet(context)) return this.ensureWorklet(context);
    if (typeof context.createScriptProcessor === "function") return Promise.resolve();
    return Promise.reject(new Error("当前浏览器不支持语音采集处理器。请使用 HTTPS 或 localhost 下的桌面 Chrome/Edge。"));
  }

  private async createPCM16CaptureNode(
    context: AudioContext,
    onChunk: (chunk: Uint8Array) => void
  ): Promise<AudioWorkletNode | ScriptProcessorNode> {
    if (this.canUseAudioWorklet(context)) {
      await this.ensureWorklet(context);
      const node = new AudioWorkletNode(context, "pcm16");
      node.port.onmessage = ({ data }: MessageEvent<ArrayBuffer>) => onChunk(new Uint8Array(data.slice(0)));
      return node;
    }
    if (typeof context.createScriptProcessor !== "function") {
      throw new Error("当前浏览器不支持语音采集处理器。请使用 HTTPS 或 localhost 下的桌面 Chrome/Edge。");
    }
    const collector = new PCM16FrameCollector(context.sampleRate, onChunk);
    const node = context.createScriptProcessor(4096, 1, 1);
    node.onaudioprocess = (event) => {
      if (event.inputBuffer.numberOfChannels > 0) collector.push(event.inputBuffer.getChannelData(0));
    };
    this.emit("local", "audio_processor_fallback", "已启用兼容语音采集", "浏览器未提供 AudioWorklet，已降级为 ScriptProcessor · PCM16 / 16 kHz / mono", "warning");
    return node;
  }

  private ensureWorklet(context: AudioContext): Promise<void> {
    if (!this.workletLoaded) {
      this.workletLoaded = context.audioWorklet.addModule(`${import.meta.env.BASE_URL}audio-worklet.js`).catch((error) => {
        this.workletLoaded = null;
        throw new Error(`浏览器 AudioWorklet 初始化失败：${errorText(error)}`);
      });
    }
    return this.workletLoaded;
  }

  private stopCaptureGraph(): void {
    this.audioFramesReady = false;
    this.captureNode?.disconnect();
    this.captureSource?.disconnect();
    this.silentGain?.disconnect();
    this.captureStream?.getTracks().forEach((track) => track.stop());
    this.captureNode = null;
    this.captureSource = null;
    this.silentGain = null;
    this.captureStream = null;
    this.syncCaptureMutedByPlayback();
  }
}

function object(value: unknown): JSONObject {
  return value && typeof value === "object" && !Array.isArray(value) ? value as JSONObject : {};
}

function text(value: unknown): string {
  return typeof value === "string" ? value.trim() : typeof value === "number" ? String(value) : "";
}

function shortID(value: string): string {
  return value.length > 18 ? `${value.slice(0, 8)}…${value.slice(-6)}` : value;
}

function clamp(value: number, minimum: number, maximum: number): number {
  return Math.min(maximum, Math.max(minimum, value));
}

function parseVirtualActionSequence(value: unknown):
  | { ok: true; actions: VirtualJointAction[] }
  | { ok: false; message: string } {
  if (typeof value !== "string" || !value.trim()) return { ok: false, message: "actions must be a non-empty string" };
  if (value.length > 32768) return { ok: false, message: "actions must not exceed 32768 characters" };

  const segments = value.split("|");
  if (segments.length > VIRTUAL_ACTION_MAX_SEGMENTS) {
    return { ok: false, message: `actions must contain at most ${VIRTUAL_ACTION_MAX_SEGMENTS} segments` };
  }

  const actions: VirtualJointAction[] = [];
  let totalDurationMS = 0;
  for (let index = 0; index < segments.length; index += 1) {
    const segment = segments[index].trim();
    const fields = segment ? segment.split(/\s+/) : [];
    if (fields.length !== 4) return { ok: false, message: `actions segment ${index + 1} must contain exactly 4 fields` };

    const [jointText, angleText, moveText, waitText] = fields;
    if (!/^[1-6]$/.test(jointText)) return { ok: false, message: `actions segment ${index + 1} joint_id must be an integer from 1 to 6` };
    if (!/^[+-]?(?:\d+(?:\.\d+)?|\.\d+)$/.test(angleText)) {
      return { ok: false, message: `actions segment ${index + 1} angle must be a finite decimal number` };
    }
    if (!/^\d+$/.test(moveText) || !/^\d+$/.test(waitText)) {
      return { ok: false, message: `actions segment ${index + 1} move and wait must be non-negative integer milliseconds` };
    }

    const jointID = Number(jointText);
    const targetAngle = Number(angleText);
    const moveTimeMS = Number(moveText);
    const waitTimeMS = Number(waitText);
    const [minimumAngle, maximumAngle] = jointAngleRanges[jointID];
    if (!Number.isFinite(targetAngle) || targetAngle < minimumAngle || targetAngle > maximumAngle) {
      return { ok: false, message: `actions segment ${index + 1} angle for joint ${jointID} must be between ${minimumAngle} and ${maximumAngle}` };
    }
    if (!Number.isSafeInteger(moveTimeMS) || !Number.isSafeInteger(waitTimeMS)
      || moveTimeMS > VIRTUAL_ACTION_MAX_FIELD_DURATION_MS || waitTimeMS > VIRTUAL_ACTION_MAX_FIELD_DURATION_MS) {
      return { ok: false, message: `actions segment ${index + 1} move and wait must each be between 0 and ${VIRTUAL_ACTION_MAX_FIELD_DURATION_MS}` };
    }
    totalDurationMS += moveTimeMS + waitTimeMS;
    if (totalDurationMS > VIRTUAL_ACTION_MAX_TOTAL_DURATION_MS) {
      return { ok: false, message: `actions total duration must not exceed ${VIRTUAL_ACTION_MAX_TOTAL_DURATION_MS} milliseconds` };
    }
    actions.push({ jointID, targetAngle, moveTimeMS, waitTimeMS });
  }
  return { ok: true, actions };
}

function virtualActionDelay(action: VirtualJointAction): Promise<void> {
  const delayMS = Math.min(action.moveTimeMS + action.waitTimeMS, VIRTUAL_ACTION_DELAY_CAP_MS);
  return new Promise((resolve) => window.setTimeout(resolve, delayMS));
}

function stableTraceToken(value: string): number {
  let hash = 2166136261;
  for (const byte of new TextEncoder().encode(value)) {
    hash = Math.imul(hash ^ byte, 16777619) >>> 0;
  }
  return hash === 0 ? 1 : hash;
}

function browserCompletedTick(): number {
  const tick = typeof performance === "undefined" ? Date.now() : performance.now();
  return Math.max(0, Math.floor(tick));
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

async function responseMessage(response: Response, fallback: string): Promise<string> {
  const payload = await response.json().catch(() => ({})) as { message?: string; error?: string };
  return payload.message || payload.error || `${fallback}（HTTP ${response.status}）`;
}

function withTimeout<T>(promise: Promise<T>, timeoutMs: number, message: string): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const timer = window.setTimeout(() => reject(new Error(message)), timeoutMs);
    promise.then(
      (value) => { window.clearTimeout(timer); resolve(value); },
      (error) => { window.clearTimeout(timer); reject(error); }
    );
  });
}

function silentWaveBlob(): Blob {
  const buffer = new ArrayBuffer(46);
  const view = new DataView(buffer);
  const ascii = (offset: number, value: string) => {
    for (let index = 0; index < value.length; index += 1) view.setUint8(offset + index, value.charCodeAt(index));
  };
  ascii(0, "RIFF");
  view.setUint32(4, 38, true);
  ascii(8, "WAVE");
  ascii(12, "fmt ");
  view.setUint32(16, 16, true);
  view.setUint16(20, 1, true);
  view.setUint16(22, 1, true);
  view.setUint32(24, 8000, true);
  view.setUint32(28, 16000, true);
  view.setUint16(32, 2, true);
  view.setUint16(34, 16, true);
  ascii(36, "data");
  view.setUint32(40, 2, true);
  view.setInt16(44, 0, true);
  return new Blob([buffer], { type: "audio/wav" });
}

function pcm16WAV(pcm: Uint8Array, sampleRate: number, channels: number): ArrayBuffer {
  const buffer = new ArrayBuffer(44 + pcm.byteLength);
  const view = new DataView(buffer);
  const ascii = (offset: number, value: string) => {
    for (let index = 0; index < value.length; index += 1) view.setUint8(offset + index, value.charCodeAt(index));
  };
  ascii(0, "RIFF");
  view.setUint32(4, 36 + pcm.byteLength, true);
  ascii(8, "WAVE");
  ascii(12, "fmt ");
  view.setUint32(16, 16, true);
  view.setUint16(20, 1, true);
  view.setUint16(22, channels, true);
  view.setUint32(24, sampleRate, true);
  view.setUint32(28, sampleRate * channels * 2, true);
  view.setUint16(32, channels * 2, true);
  view.setUint16(34, 16, true);
  ascii(36, "data");
  view.setUint32(40, pcm.byteLength, true);
  new Uint8Array(buffer, 44).set(pcm);
  return buffer;
}

function bytesToBase64(bytes: Uint8Array): string {
  const parts: string[] = [];
  const size = 0x8000;
  for (let offset = 0; offset < bytes.length; offset += size) {
    const chunk = bytes.subarray(offset, Math.min(offset + size, bytes.length));
    parts.push(String.fromCharCode(...chunk));
  }
  return window.btoa(parts.join(""));
}

function redactAudioPayload(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(redactAudioPayload);
  if (!value || typeof value !== "object") return value;
  const output: JSONObject = {};
  for (const [key, entry] of Object.entries(value as JSONObject)) {
    if (key === "audio_base64") {
      output[key] = `[redacted ${typeof entry === "string" ? entry.length : 0} chars]`;
    } else if (key === "audio_url") {
      output[key] = "[redacted audio URL]";
    } else {
      output[key] = redactAudioPayload(entry);
    }
  }
  return output;
}
