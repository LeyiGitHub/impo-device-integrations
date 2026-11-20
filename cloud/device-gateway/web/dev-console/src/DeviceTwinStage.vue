<script setup lang="ts">
import { computed, ref, watch } from "vue";

import {
  TWIN_PHASES,
  createInitialTwinPresentation,
  type TwinActionStatus,
  type TwinJointName,
  type TwinPhase,
  type TwinPresentationState
} from "./presentation";

interface PublishedTwinCharacter {
  name: string;
  designID: string;
  viewerURL: string;
}

const props = defineProps<{
  state?: TwinPresentationState;
  title?: string;
  compact?: boolean;
  character?: PublishedTwinCharacter;
  characterRefreshing?: boolean;
}>();

const emit = defineEmits<{
  (event: "refresh-character"): void;
}>();

const fallback = createInitialTwinPresentation();
const current = computed(() => props.state ?? fallback);
const characterViewerFailed = ref(false);
const usePublishedCharacter = computed(() => Boolean(props.character?.viewerURL && !characterViewerFailed.value));

watch(
  () => props.character?.viewerURL,
  () => { characterViewerFailed.value = false; },
  { immediate: true }
);

const phaseMeta: Record<TwinPhase, { label: string; detail: string }> = {
  idle: { label: "待机", detail: "等待唤醒" },
  listening: { label: "聆听", detail: "捕获语音" },
  thinking: { label: "思考", detail: "Agent 推理" },
  acting: { label: "执行", detail: "设备动作" },
  speaking: { label: "说话", detail: "语音播放" },
  error: { label: "异常", detail: "链路告警" }
};

const actionSteps: Array<{ key: Exclude<TwinActionStatus, "idle">; label: string }> = [
  { key: "queued", label: "已排队" },
  { key: "executing", label: "执行中" },
  { key: "completed", label: "已完成" },
  { key: "failed", label: "失败" }
];

const jointMeta: Array<{ key: TwinJointName; label: string; code: string }> = [
  { key: "head", label: "头部", code: "HEAD" },
  { key: "leftRoll", label: "左侧张合", code: "L · ROLL" },
  { key: "leftPitch", label: "左侧抬放", code: "L · PITCH" },
  { key: "rightRoll", label: "右侧张合", code: "R · ROLL" },
  { key: "rightPitch", label: "右侧抬放", code: "R · PITCH" },
  { key: "body", label: "躯干", code: "BODY" }
];

const activeVoice = computed(() => ["listening", "speaking"].includes(current.value.phase) && !current.value.micMuted);
const mood = computed(() => emotionMood(current.value.emotion));
const mouthPath = computed(() => {
  if (mood.value === "happy") return "M 238 188 Q 260 208 282 188";
  if (mood.value === "sad") return "M 239 201 Q 260 181 281 201";
  if (mood.value === "angry") return "M 241 194 L 279 194";
  if (mood.value === "surprised") return "M 251 190 Q 260 181 269 190 Q 260 207 251 190";
  if (mood.value === "sleepy") return "M 248 196 Q 260 202 272 196";
  return "M 244 193 Q 260 200 276 193";
});

const displayJoint = (joint: TwinJointName) => props.compact ? 0 : current.value.joints[joint];
const bodyTransform = computed(() => `rotate(${(displayJoint("body") * 0.12).toFixed(2)} 260 390)`);
const headTransform = computed(() => {
  const angle = displayJoint("head");
  return `translate(0 ${(-angle * 0.35).toFixed(2)}) rotate(${(angle * 0.22).toFixed(2)} 260 168)`;
});
const leftRollTransform = computed(() => `rotate(${(-displayJoint("leftRoll") * 1.15).toFixed(2)} 176 276)`);
const leftPitchTransform = computed(() => `rotate(${(-displayJoint("leftPitch") * 0.55).toFixed(2)} 146 330)`);
const rightRollTransform = computed(() => `rotate(${(displayJoint("rightRoll") * 1.15).toFixed(2)} 344 276)`);
const rightPitchTransform = computed(() => `rotate(${(displayJoint("rightPitch") * 0.55).toFixed(2)} 374 330)`);

const evidenceTime = computed(() => {
  if (!current.value.evidence.at) return "--:--:--";
  const value = new Date(current.value.evidence.at);
  if (Number.isNaN(value.getTime())) return "--:--:--";
  return value.toLocaleTimeString("zh-CN", { hour12: false });
});

function formatAngle(value: number): string {
  const rounded = Math.round(value * 10) / 10;
  return `${rounded > 0 ? "+" : ""}${rounded.toFixed(Number.isInteger(rounded) ? 0 : 1)}°`;
}

function actionStepClass(step: Exclude<TwinActionStatus, "idle">): string[] {
  const status = current.value.action.status;
  if (status === "idle") return [];
  if (status === step) return ["is-current"];
  if ((step === "queued" && ["executing", "completed", "failed"].includes(status))
    || (step === "executing" && ["completed", "failed"].includes(status))) return ["is-done"];
  return [];
}

function emotionMood(value: string): "neutral" | "happy" | "sad" | "angry" | "surprised" | "sleepy" {
  const token = value.trim().toLowerCase();
  if (/(开心|大笑|撒娇|喜欢|happy|laugh|love|cute|joy)/.test(token)) return "happy";
  if (/(伤心|难过|sad|cry|upset)/.test(token)) return "sad";
  if (/(生气|愤怒|angry|mad)/.test(token)) return "angry";
  if (/(惊讶|惊喜|surprise|wow)/.test(token)) return "surprised";
  if (/(休眠|困|sleep|tired)/.test(token)) return "sleepy";
  return "neutral";
}
</script>

<template>
  <section
    class="twin-stage"
    :class="[`phase-${current.phase}`, `mood-${mood}`, { 'has-confirmed-evidence': current.evidence.confirmed, 'is-compact': compact }]"
    :aria-label="`${title || '设备数字孪生'}，当前${phaseMeta[current.phase].label}${current.requestToSpeak ? '，小土豆正在申请发言' : ''}`"
  >
    <header class="stage-header">
      <div class="heading-copy">
        <span class="overline"><i /> {{ compact ? "VOICE STATE TWIN" : "DEVICE DIGITAL TWIN" }}</span>
        <h2>{{ title || "六关节设备数字孪生" }}</h2>
      </div>
      <div class="phase-chip" role="status" aria-live="polite">
        <span class="phase-pulse" aria-hidden="true" />
        <span>
          <b>{{ phaseMeta[current.phase].label }}</b>
          <small>{{ current.phase }} · {{ phaseMeta[current.phase].detail }}</small>
        </span>
      </div>
    </header>

    <ol v-if="!compact" class="phase-rail" aria-label="设备生命周期">
      <li
        v-for="phase in TWIN_PHASES"
        :key="phase"
        class="phase-node"
        :class="{ 'is-active': current.phase === phase }"
        :aria-current="current.phase === phase ? 'step' : undefined"
      >
        <i aria-hidden="true" />
        <span>{{ phaseMeta[phase].label }}</span>
        <small>{{ phase }}</small>
      </li>
    </ol>

    <div class="stage-layout">
      <div class="device-canvas">
        <div class="grid-plane" />
        <div class="orbit orbit-one" />
        <div class="orbit orbit-two" />

        <iframe
          v-if="usePublishedCharacter"
          class="published-character-viewer"
          :src="character?.viewerURL"
          :title="`${character?.name || '已发布角色'} 的 3D 形象`"
          allow="fullscreen"
          @error="characterViewerFailed = true"
        />
        <div v-if="usePublishedCharacter" class="published-character-label">
          <span>已发布角色</span>
          <strong>{{ character?.name }}</strong>
          <button
            type="button"
            :disabled="characterRefreshing"
            :aria-label="`刷新 ${character?.name || '已发布'} 角色`"
            @click="emit('refresh-character')"
          >↻</button>
        </div>

        <svg
          v-else
          class="robot-illustration"
          :class="[`mood-${mood}`, { 'voice-active': activeVoice, 'mic-muted': current.micMuted }]"
          viewBox="0 0 520 500"
          role="img"
          :aria-label="compact ? '显示当前语音阶段的状态机器人' : '由六个关节状态驱动的机器人'"
        >
          <ellipse class="floor-shadow" cx="260" cy="453" rx="112" ry="18" />
          <circle class="voice-ring ring-one" cx="260" cy="164" r="112" />
          <circle class="voice-ring ring-two" cx="260" cy="164" r="137" />
          <circle class="voice-ring ring-three" cx="260" cy="164" r="160" />

          <g v-if="current.requestToSpeak" class="request-to-speak-bulb" aria-label="小土豆申请发言，等待主人确认">
            <circle class="request-bulb-glow" cx="260" cy="48" r="31" />
            <path class="request-bulb-rays" d="M260 7V17 M228 19L236 27 M292 19L284 27 M219 48H229 M291 48H301" />
            <path class="request-bulb" d="M260 20c-15 0-27 11-27 25 0 10 6 17 12 22 3 3 4 6 4 10h22c0-4 1-7 4-10 6-5 12-12 12-22 0-14-12-25-27-25Z" />
            <path class="request-bulb-base" d="M250 82h20M253 89h14" />
          </g>

          <g :transform="bodyTransform" class="moving-body">
            <g class="arm arm-left" :transform="leftRollTransform">
              <circle class="joint-halo" cx="176" cy="276" r="22" />
              <circle class="joint-core" cx="176" cy="276" r="11" />
              <path class="limb upper-limb" d="M 169 286 L 146 330" />
              <g :transform="leftPitchTransform">
                <circle class="joint-halo secondary" cx="146" cy="330" r="18" />
                <circle class="joint-core secondary" cx="146" cy="330" r="8" />
                <path class="limb lower-limb" d="M 143 341 L 152 397" />
                <rect class="hand" x="139" y="388" width="27" height="31" rx="12" />
              </g>
            </g>

            <g class="arm arm-right" :transform="rightRollTransform">
              <circle class="joint-halo" cx="344" cy="276" r="22" />
              <circle class="joint-core" cx="344" cy="276" r="11" />
              <path class="limb upper-limb" d="M 351 286 L 374 330" />
              <g :transform="rightPitchTransform">
                <circle class="joint-halo secondary" cx="374" cy="330" r="18" />
                <circle class="joint-core secondary" cx="374" cy="330" r="8" />
                <path class="limb lower-limb" d="M 377 341 L 368 397" />
                <rect class="hand" x="354" y="388" width="27" height="31" rx="12" />
              </g>
            </g>

            <path class="body-shell" d="M 190 272 Q 190 250 214 246 L 306 246 Q 330 250 330 272 L 343 388 Q 345 410 322 414 L 198 414 Q 175 410 177 388 Z" />
            <path class="body-glass" d="M 210 274 Q 210 263 222 260 L 298 260 Q 310 263 310 274 L 318 359 Q 319 371 307 374 L 213 374 Q 201 371 202 359 Z" />
            <path class="chest-line" d="M 223 292 H 297" />
            <circle class="chest-core" cx="260" cy="329" r="25" />
            <circle class="chest-core-inner" cx="260" cy="329" r="12" />
            <path class="chest-signal" d="M 238 393 H 282" />
            <rect class="neck" x="238" y="223" width="44" height="38" rx="16" />

            <g :transform="headTransform" class="moving-head">
              <rect class="ear ear-left" x="139" y="137" width="26" height="63" rx="12" />
              <rect class="ear ear-right" x="355" y="137" width="26" height="63" rx="12" />
              <rect class="head-shell" x="151" y="82" width="218" height="163" rx="63" />
              <path class="head-highlight" d="M 190 96 Q 260 72 330 101" />
              <rect class="screen" x="170" y="108" width="180" height="105" rx="39" />
              <path class="screen-sheen" d="M 190 121 Q 244 105 312 123" />

              <g v-if="mood === 'sleepy'" class="sleep-eyes">
                <path d="M 202 164 Q 220 177 238 164" />
                <path d="M 282 164 Q 300 177 318 164" />
              </g>
              <g v-else class="eyes">
                <g class="eye eye-left">
                  <ellipse cx="220" cy="160" rx="21" ry="25" />
                  <circle class="pupil" cx="223" cy="161" r="9" />
                  <circle class="glint" cx="227" cy="156" r="3" />
                </g>
                <g class="eye eye-right">
                  <ellipse cx="300" cy="160" rx="21" ry="25" />
                  <circle class="pupil" cx="297" cy="161" r="9" />
                  <circle class="glint" cx="301" cy="156" r="3" />
                </g>
                <path class="brow brow-left" d="M 199 132 Q 220 123 240 134" />
                <path class="brow brow-right" d="M 280 134 Q 300 123 321 132" />
              </g>

              <ellipse v-if="current.phase === 'speaking'" class="speaking-mouth" cx="260" cy="194" rx="15" ry="7" />
              <circle v-else-if="current.phase === 'thinking'" class="thinking-mouth" cx="260" cy="193" r="7" />
              <path v-else class="mouth-line" :d="mouthPath" />

              <g v-if="current.phase === 'thinking'" class="thinking-dots">
                <circle cx="324" cy="94" r="5" />
                <circle cx="341" cy="82" r="7" />
                <circle cx="362" cy="67" r="10" />
              </g>
              <path v-if="current.phase === 'error'" class="error-mark" d="M 260 117 V 177 M 260 190 V 194" />
            </g>
          </g>

          <path class="base-stem" d="M 244 411 H 276 L 291 445 H 229 Z" />
          <rect class="base" x="199" y="437" width="122" height="22" rx="11" />
          <circle class="base-light" cx="260" cy="448" r="4" />
        </svg>

        <div class="canvas-caption">
          <span class="emotion-tag"><i /> {{ current.requestToSpeak ? "💡 REQUEST TO SPEAK" : usePublishedCharacter ? `ROLE · ${character?.name}` : compact ? `STATE · ${phaseMeta[current.phase].label}` : `EMOTION · ${current.emotion || "neutral"}` }}</span>
          <div class="voice-meter" :class="{ 'is-active': activeVoice, 'is-muted': current.micMuted }" aria-label="语音波纹">
            <i v-for="index in 9" :key="index" :style="{ animationDelay: `${index * -0.09}s` }" />
          </div>
          <span class="mic-tag" :class="{ muted: current.micMuted }">{{ current.micMuted ? "MIC MUTED" : compact ? activeVoice ? "VOICE ACTIVE" : "VOICE IDLE" : "MIC LIVE" }}</span>
        </div>
      </div>

      <aside v-if="!compact" class="telemetry-panel">
        <div class="panel-label">LIVE DEVICE SIGNALS</div>

        <div class="signal-grid">
          <article class="signal-card">
            <span>GESTURE</span>
            <strong>{{ current.gesture || "NONE" }}</strong>
            <small>最近设备手势</small>
          </article>
          <article class="signal-card" :class="{ active: current.bodyTrack }">
            <span>BODY TRACK</span>
            <strong>{{ current.bodyTrack ? "ON" : "OFF" }}</strong>
            <small>{{ current.bodyCount }} 个目标</small>
          </article>
          <article class="signal-card" :class="{ warning: current.micMuted }">
            <span>MICROPHONE</span>
            <strong>{{ current.micMuted ? "MUTED" : "READY" }}</strong>
            <small>{{ current.micMuted ? "设备静音" : "语音入口可用" }}</small>
          </article>
          <article class="signal-card emotion-card">
            <span>EXPRESSION</span>
            <strong>{{ current.emotion || "neutral" }}</strong>
            <small>屏幕情绪</small>
          </article>
        </div>

        <article class="action-card" :class="`action-${current.action.status}`">
          <header>
            <div>
              <span>ACTION PIPELINE</span>
              <strong>{{ current.action.label || "等待设备动作" }}</strong>
            </div>
            <code>{{ current.action.id || "NO ACTION" }}</code>
          </header>
          <div class="action-track">
            <div
              v-for="step in actionSteps"
              :key="step.key"
              class="action-step"
              :class="actionStepClass(step.key)"
            >
              <i><span /></i>
              <b>{{ step.label }}</b>
              <small>{{ step.key }}</small>
            </div>
          </div>
          <footer>
            <span>SEQ {{ current.action.id ? current.action.sequence : "—" }}</span>
            <b>{{ current.action.status.toUpperCase() }}</b>
          </footer>
        </article>

        <article class="evidence-card" :class="{ confirmed: current.evidence.confirmed }">
          <div class="evidence-icon"><span /></div>
          <div>
            <span>EVIDENCE SOURCE</span>
            <strong>{{ current.evidence.source }}</strong>
            <small>{{ current.evidence.detail }}</small>
          </div>
          <div class="evidence-state">
            <b>{{ current.evidence.confirmed ? "CONFIRMED" : "DERIVED" }}</b>
            <small>{{ evidenceTime }}</small>
          </div>
        </article>
      </aside>
    </div>

    <footer v-if="!compact" class="joint-console">
      <div class="joint-title">
        <span>SIX AXIS POSE</span>
        <small>关节目标角度</small>
      </div>
      <div
        v-for="joint in jointMeta"
        :key="joint.key"
        class="joint-reading"
      >
        <span>{{ joint.code }}</span>
        <strong>{{ formatAngle(current.joints[joint.key]) }}</strong>
        <small>{{ joint.label }}</small>
      </div>
    </footer>
  </section>
</template>

<style scoped>
.twin-stage {
  --twin-bg-deep: #071329;
  --twin-bg-mid: #0b1d3c;
  --twin-bg-high: #102b5c;
  --twin-surface: rgba(20, 45, 88, 0.76);
  --twin-surface-raised: rgba(25, 55, 103, 0.84);
  --twin-line: rgba(126, 194, 255, 0.22);
  --twin-line-strong: rgba(91, 229, 236, 0.34);
  --twin-text-strong: #f5faff;
  --twin-text-primary: #ddebff;
  --twin-text-secondary: #b7cae6;
  --twin-text-muted: #91a9c9;
  --accent: #5be5ec;
  --accent-rgb: 91, 229, 236;
  --signal: #70f0c2;
  position: relative;
  overflow: hidden;
  box-sizing: border-box;
  width: 100%;
  min-width: 0;
  color: var(--twin-text-strong);
  border: 1px solid var(--twin-line-strong);
  border-radius: 24px;
  background:
    radial-gradient(circle at 22% 18%, rgba(48, 217, 232, 0.24), transparent 34%),
    radial-gradient(circle at 88% 4%, rgba(139, 108, 255, 0.26), transparent 34%),
    linear-gradient(128deg, var(--twin-bg-deep) 0%, var(--twin-bg-mid) 52%, var(--twin-bg-high) 100%);
  box-shadow:
    0 28px 72px rgba(8, 22, 50, 0.24),
    inset 0 1px rgba(255, 255, 255, 0.1),
    0 0 36px rgba(48, 217, 232, 0.06);
  isolation: isolate;
}

.twin-stage::before {
  position: absolute;
  inset: 0;
  z-index: -1;
  background-image: linear-gradient(rgba(122, 190, 255, 0.07) 1px, transparent 1px), linear-gradient(90deg, rgba(122, 190, 255, 0.07) 1px, transparent 1px);
  background-size: 42px 42px;
  mask-image: linear-gradient(to bottom, black, transparent 80%);
  content: "";
}

.phase-listening { --accent: #ff7f9d; --accent-rgb: 255, 127, 157; }
.phase-thinking { --accent: #69a7ff; --accent-rgb: 105, 167, 255; }
.phase-acting { --accent: #ffcb6b; --accent-rgb: 255, 203, 107; }
.phase-speaking { --accent: #a98aff; --accent-rgb: 169, 138, 255; }
.phase-error { --accent: #ff718e; --accent-rgb: 255, 113, 142; --signal: #ff718e; }

.stage-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 20px;
  padding: 22px 24px 18px;
  border-bottom: 1px solid var(--twin-line);
}

.heading-copy h2 {
  margin: 7px 0 0;
  overflow: hidden;
  font-size: clamp(18px, 2vw, 24px);
  font-weight: 650;
  letter-spacing: -0.02em;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.heading-copy {
  min-width: 0;
  flex: 1;
}

.overline,
.panel-label,
.joint-title span {
  color: var(--twin-text-secondary);
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.17em;
}

.overline {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.overline i {
  width: 19px;
  height: 1px;
  background: var(--accent);
  box-shadow: 0 0 8px var(--accent);
}

.phase-chip {
  display: flex;
  align-items: center;
  gap: 11px;
  min-width: 160px;
  padding: 10px 13px;
  border: 1px solid rgba(var(--accent-rgb), 0.38);
  border-radius: 14px;
  background: linear-gradient(135deg, rgba(var(--accent-rgb), 0.16), rgba(var(--accent-rgb), 0.055));
}

.phase-chip > span:last-child {
  display: grid;
  gap: 2px;
}

.phase-chip b { color: var(--accent); font-size: 15px; }
.phase-chip small { color: var(--twin-text-secondary); font-size: 11px; }

.phase-pulse {
  width: 10px;
  height: 10px;
  flex: 0 0 auto;
  border: 3px solid rgba(var(--accent-rgb), 0.22);
  border-radius: 50%;
  background: var(--accent);
  box-shadow: 0 0 14px rgba(var(--accent-rgb), 0.8);
  animation: phase-pulse 1.8s ease-out infinite;
}

.phase-rail {
  display: grid;
  grid-template-columns: repeat(6, 1fr);
  margin: 0;
  padding: 0 24px;
  border-bottom: 1px solid var(--twin-line);
  list-style: none;
}

.phase-node {
  position: relative;
  display: grid;
  grid-template-columns: auto 1fr;
  align-items: center;
  column-gap: 8px;
  padding: 13px 8px;
  color: var(--twin-text-muted);
}

.phase-node:not(:last-child)::after {
  position: absolute;
  top: 18px;
  right: -12%;
  width: 24%;
  height: 1px;
  background: rgba(144, 210, 230, 0.16);
  content: "";
}

.phase-node i {
  grid-row: 1 / span 2;
  width: 6px;
  height: 6px;
  border: 1px solid currentColor;
  border-radius: 50%;
}

.phase-node span { font-size: 12px; font-weight: 650; }
.phase-node small { font-size: 10px; letter-spacing: 0.08em; }
.phase-node.is-active { color: var(--accent); }
.phase-node.is-active i { background: var(--accent); box-shadow: 0 0 10px var(--accent); }

.stage-layout {
  display: grid;
  grid-template-columns: minmax(370px, 1.16fr) minmax(320px, 0.84fr);
  min-height: 550px;
}

.device-canvas {
  position: relative;
  display: grid;
  min-width: 0;
  place-items: center;
  overflow: hidden;
  border-right: 1px solid var(--twin-line);
}

.grid-plane {
  position: absolute;
  inset: 48% -10% -25%;
  background-image: linear-gradient(rgba(var(--accent-rgb), 0.11) 1px, transparent 1px), linear-gradient(90deg, rgba(var(--accent-rgb), 0.11) 1px, transparent 1px);
  background-size: 38px 24px;
  transform: perspective(240px) rotateX(54deg);
  transform-origin: center top;
  mask-image: radial-gradient(ellipse at center top, black, transparent 70%);
}

.orbit {
  position: absolute;
  border: 1px solid rgba(var(--accent-rgb), 0.14);
  border-radius: 50%;
}

.orbit::after {
  position: absolute;
  top: 50%;
  left: -3px;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--accent);
  box-shadow: 0 0 12px var(--accent);
  content: "";
}

.orbit-one { width: 420px; height: 420px; animation: orbit-spin 18s linear infinite; }
.orbit-two { width: 330px; height: 330px; border-style: dashed; animation: orbit-spin 13s linear reverse infinite; }

.robot-illustration {
  z-index: 2;
  width: min(94%, 590px);
  max-height: 530px;
  overflow: visible;
  filter: drop-shadow(0 24px 24px rgba(0, 0, 0, 0.34));
}

.published-character-viewer {
  z-index: 2;
  width: min(94%, 590px);
  height: min(94%, 530px);
  border: 0;
  border-radius: 20px;
  background: #111413;
  box-shadow: 0 24px 28px rgba(0, 0, 0, 0.3);
}

.published-character-label {
  position: absolute;
  z-index: 4;
  top: 14px;
  left: 14px;
  display: inline-flex;
  align-items: center;
  max-width: calc(100% - 28px);
  gap: 6px;
  padding: 6px 8px 6px 10px;
  border: 1px solid rgba(var(--accent-rgb), 0.34);
  border-radius: 10px;
  background: rgba(7, 25, 59, 0.78);
  box-shadow: 0 8px 18px rgba(3, 13, 42, 0.22);
  backdrop-filter: blur(8px);
}

.published-character-label span {
  color: var(--twin-text-secondary);
  font-size: 10px;
  font-weight: 680;
  white-space: nowrap;
}

.published-character-label strong {
  overflow: hidden;
  color: var(--accent);
  font-size: 12px;
  font-weight: 760;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.published-character-label button {
  width: 20px;
  height: 20px;
  flex: 0 0 auto;
  padding: 0;
  border: 0;
  border-radius: 6px;
  background: rgba(var(--accent-rgb), 0.12);
  color: var(--accent);
  cursor: pointer;
  font-size: 14px;
  line-height: 1;
}

.published-character-label button:hover:not(:disabled) {
  background: rgba(var(--accent-rgb), 0.22);
}

.published-character-label button:disabled {
  cursor: not-allowed;
  opacity: 0.54;
}

.moving-body,
.moving-head,
.arm,
.arm > g {
  transform-box: view-box;
  transition: transform 540ms cubic-bezier(0.2, 0.8, 0.2, 1);
}

.floor-shadow { fill: rgba(0, 0, 0, 0.36); }
.voice-ring { fill: none; stroke: var(--accent); stroke-width: 1.2; opacity: 0; transform-origin: 260px 164px; }
.voice-active .voice-ring { animation: voice-ring 2.4s ease-out infinite; }
.voice-active .ring-two { animation-delay: -0.8s; }
.voice-active .ring-three { animation-delay: -1.6s; }
.mic-muted .voice-ring { animation: none; opacity: 0; }

.request-bulb-glow { fill: rgba(255, 211, 88, 0.2); animation: request-bulb-glow 1.15s ease-in-out infinite; }
.request-bulb { fill: #ffd65c; stroke: #fff0a6; stroke-width: 2; filter: drop-shadow(0 0 10px rgba(255, 214, 92, 0.96)); animation: request-bulb-bob 1.15s ease-in-out infinite; }
.request-bulb-rays,
.request-bulb-base { fill: none; stroke: #ffe890; stroke-linecap: round; stroke-width: 3; filter: drop-shadow(0 0 5px rgba(255, 214, 92, 0.84)); }

.body-shell,
.head-shell,
.ear,
.hand,
.base,
.base-stem {
  fill: #e9f7ff;
  stroke: rgba(255, 255, 255, 0.76);
  stroke-width: 2;
}

.head-shell { fill: #eef9ff; }
.head-highlight { fill: none; stroke: rgba(255, 255, 255, 0.72); stroke-linecap: round; stroke-width: 4; }
.ear { fill: #9ebbd2; }
.screen { fill: #071a36; stroke: rgba(var(--accent-rgb), 0.5); stroke-width: 2; }
.screen-sheen { fill: none; stroke: rgba(188, 244, 255, 0.08); stroke-width: 5; stroke-linecap: round; }
.body-glass { fill: #0e2444; stroke: rgba(var(--accent-rgb), 0.38); stroke-width: 2; }
.neck { fill: #7898b4; }
.chest-line,
.chest-signal { fill: none; stroke: rgba(var(--accent-rgb), 0.34); stroke-width: 3; stroke-linecap: round; }
.chest-core { fill: rgba(var(--accent-rgb), 0.12); stroke: var(--accent); stroke-width: 2; }
.chest-core-inner { fill: var(--accent); filter: drop-shadow(0 0 7px var(--accent)); }
.base-light { fill: var(--signal); filter: drop-shadow(0 0 5px var(--signal)); }

.limb { fill: none; stroke: #d8eeff; stroke-linecap: round; stroke-width: 23; }
.joint-halo { fill: rgba(var(--accent-rgb), 0.13); stroke: rgba(var(--accent-rgb), 0.45); stroke-width: 1; }
.joint-core { fill: #6686a6; stroke: #f5fbff; stroke-width: 3; }
.joint-halo.secondary { fill: rgba(var(--accent-rgb), 0.1); }
.joint-core.secondary { stroke-width: 2; }

.eyes .eye { transform-box: fill-box; transform-origin: center; animation: blink 5.6s ease-in-out infinite; }
.eyes ellipse { fill: var(--accent); filter: drop-shadow(0 0 8px rgba(var(--accent-rgb), 0.75)); }
.eyes .pupil { fill: #041017; }
.eyes .glint { fill: rgba(255, 255, 255, 0.92); }
.brow { fill: none; stroke: var(--accent); stroke-linecap: round; stroke-width: 4; opacity: 0.16; }
.mouth-line,
.sleep-eyes path { fill: none; stroke: var(--accent); stroke-linecap: round; stroke-width: 5; filter: drop-shadow(0 0 5px rgba(var(--accent-rgb), 0.8)); }
.speaking-mouth { fill: rgba(var(--accent-rgb), 0.16); stroke: var(--accent); stroke-width: 4; filter: drop-shadow(0 0 5px rgba(var(--accent-rgb), 0.72)); }
.thinking-mouth { fill: none; stroke: var(--accent); stroke-width: 4; }
.thinking-dots circle { fill: var(--accent); opacity: 0.72; animation: think-dot 1.5s ease-in-out infinite; }
.thinking-dots circle:nth-child(2) { animation-delay: -0.25s; }
.thinking-dots circle:nth-child(3) { animation-delay: -0.5s; }
.error-mark { fill: none; stroke: #07161d; stroke-linecap: round; stroke-width: 12; }

.mood-happy .eyes .eye { animation-name: blink-happy; }
.mood-sad .brow { opacity: 1; transform-origin: center; transform: rotate(8deg); }
.mood-angry .brow { opacity: 1; }
.mood-angry .brow-left { transform: rotate(12deg); transform-origin: center; }
.mood-angry .brow-right { transform: rotate(-12deg); transform-origin: center; }
.phase-error .screen { fill: #ff687d; stroke: #ff9cab; }
.phase-error .eyes,
.phase-error .mouth-line,
.phase-error .speaking-mouth,
.phase-error .thinking-mouth { opacity: 0; }

.canvas-caption {
  position: absolute;
  right: 18px;
  bottom: 18px;
  left: 18px;
  z-index: 4;
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 10px 12px;
  border: 1px solid rgba(var(--accent-rgb), 0.3);
  border-radius: 12px;
  background: rgba(8, 25, 54, 0.82);
  backdrop-filter: blur(12px);
}

.emotion-tag,
.mic-tag {
  color: var(--twin-text-secondary);
  font-size: 10px;
  font-weight: 700;
  letter-spacing: 0.08em;
  white-space: nowrap;
}

.emotion-tag { display: flex; align-items: center; gap: 7px; }
.emotion-tag i { width: 5px; height: 5px; border-radius: 50%; background: var(--accent); box-shadow: 0 0 8px var(--accent); }
.mic-tag { color: var(--signal); }
.mic-tag.muted { color: #ff8293; }

.voice-meter {
  display: flex;
  flex: 1;
  align-items: center;
  justify-content: center;
  gap: 3px;
  height: 21px;
}

.voice-meter i {
  width: 2px;
  height: 3px;
  border-radius: 2px;
  background: var(--accent);
  opacity: 0.24;
}

.voice-meter.is-active i { opacity: 0.85; animation: meter 0.8s ease-in-out infinite alternate; }
.voice-meter.is-muted i { background: #ff8293; animation: none; }

.telemetry-panel {
  display: flex;
  min-width: 0;
  flex-direction: column;
  gap: 15px;
  padding: 22px;
  background: linear-gradient(180deg, rgba(20, 43, 82, 0.8), rgba(9, 24, 52, 0.66));
}

.signal-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 9px; }
.signal-card {
  display: grid;
  min-width: 0;
  gap: 5px;
  padding: 13px;
  border: 1px solid var(--twin-line);
  border-radius: 13px;
  background: linear-gradient(145deg, var(--twin-surface-raised), var(--twin-surface));
  box-shadow: inset 0 1px rgba(255, 255, 255, 0.04);
}

.signal-card span,
.action-card header span,
.evidence-card > div:nth-child(2) > span {
  color: var(--twin-text-secondary);
  font-size: 10px;
  font-weight: 700;
  letter-spacing: 0.13em;
}

.signal-card strong {
  overflow: hidden;
  color: var(--twin-text-strong);
  font-size: 16px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.signal-card small { color: var(--twin-text-muted); font-size: 10px; }
.signal-card.active { border-color: rgba(121, 246, 195, 0.24); background: rgba(121, 246, 195, 0.055); }
.signal-card.active strong { color: var(--signal); }
.signal-card.warning { border-color: rgba(255, 111, 131, 0.28); }
.signal-card.warning strong { color: #ff8293; }
.emotion-card strong { color: var(--accent); }

.action-card,
.evidence-card {
  border: 1px solid var(--twin-line);
  border-radius: 15px;
  background: linear-gradient(145deg, var(--twin-surface-raised), var(--twin-surface));
  box-shadow: inset 0 1px rgba(255, 255, 255, 0.04);
}

.action-card { padding: 15px; }
.action-card header { display: flex; align-items: flex-start; justify-content: space-between; gap: 10px; }
.action-card header > div { display: grid; min-width: 0; gap: 4px; }
.action-card header strong { overflow: hidden; color: var(--twin-text-strong); font-size: 13px; text-overflow: ellipsis; white-space: nowrap; }
.action-card code { max-width: 110px; overflow: hidden; color: var(--twin-text-muted); font: 10px/1.4 ui-monospace, SFMono-Regular, Menlo, monospace; text-overflow: ellipsis; }

.action-track { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); margin-top: 17px; }
.action-step { position: relative; display: grid; justify-items: center; gap: 4px; color: var(--twin-text-muted); text-align: center; }
.action-step:not(:last-child)::before { position: absolute; top: 6px; left: calc(50% + 8px); width: calc(100% - 16px); height: 1px; background: rgba(139, 204, 225, 0.14); content: ""; }
.action-step i { z-index: 1; display: grid; width: 11px; height: 11px; place-items: center; border: 1px solid currentColor; border-radius: 50%; background: #07131c; }
.action-step i span { width: 3px; height: 3px; border-radius: 50%; background: currentColor; }
.action-step b { font-size: 10px; font-weight: 600; }
.action-step small { font-size: 10px; letter-spacing: 0.04em; }
.action-step.is-done { color: rgba(var(--accent-rgb), 0.68); }
.action-step.is-current { color: var(--accent); }
.action-step.is-current i { background: var(--accent); box-shadow: 0 0 12px rgba(var(--accent-rgb), 0.72); }
.action-failed .action-step.is-current { color: #ff7186; }
.action-failed .action-step.is-current i { background: #ff7186; box-shadow: 0 0 12px rgba(255, 113, 134, 0.7); }

.action-card footer { display: flex; justify-content: space-between; margin-top: 15px; padding-top: 9px; border-top: 1px solid rgba(139, 204, 225, 0.08); }
.action-card footer span,
.action-card footer b { color: var(--twin-text-muted); font-size: 10px; letter-spacing: 0.09em; }
.action-card footer b { color: var(--accent); }
.action-failed footer b { color: #ff7186; }

.evidence-card {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) auto;
  align-items: center;
  gap: 11px;
  margin-top: auto;
  padding: 13px;
}

.evidence-icon { display: grid; width: 29px; height: 29px; place-items: center; border: 1px solid rgba(179, 219, 232, 0.2); border-radius: 50%; }
.evidence-icon span { width: 8px; height: 5px; border-bottom: 1.5px solid currentColor; border-left: 1.5px solid currentColor; color: rgba(187, 221, 232, 0.42); transform: rotate(-45deg) translate(1px, -1px); }
.evidence-card.confirmed .evidence-icon { border-color: rgba(121, 246, 195, 0.35); background: rgba(121, 246, 195, 0.08); box-shadow: 0 0 18px rgba(121, 246, 195, 0.08); }
.evidence-card.confirmed .evidence-icon span { color: var(--signal); }
.evidence-card > div:nth-child(2) { display: grid; min-width: 0; gap: 3px; }
.evidence-card > div:nth-child(2) strong { overflow: hidden; color: var(--twin-text-strong); font-size: 11px; text-overflow: ellipsis; white-space: nowrap; }
.evidence-card > div:nth-child(2) small { overflow: hidden; color: var(--twin-text-muted); font-size: 10px; text-overflow: ellipsis; white-space: nowrap; }
.evidence-state { display: grid; justify-items: end; gap: 3px; }
.evidence-state b { color: var(--twin-text-muted); font-size: 10px; }
.confirmed .evidence-state b { color: var(--signal); }
.evidence-state small { color: var(--twin-text-muted); font: 10px ui-monospace, SFMono-Regular, Menlo, monospace; }

.joint-console {
  display: grid;
  grid-template-columns: 1.25fr repeat(6, minmax(76px, 1fr));
  border-top: 1px solid rgba(153, 220, 241, 0.1);
  background: rgba(6, 19, 43, 0.72);
}

.joint-title,
.joint-reading { display: grid; align-content: center; gap: 4px; min-height: 72px; padding: 10px 14px; }
.joint-title small { color: var(--twin-text-muted); font-size: 10px; }
.joint-reading { border-left: 1px solid rgba(153, 220, 241, 0.08); }
.joint-reading span { color: var(--twin-text-secondary); font-size: 10px; font-weight: 700; letter-spacing: 0.1em; }
.joint-reading strong { color: var(--accent); font: 16px/1 ui-monospace, SFMono-Regular, Menlo, monospace; }
.joint-reading small { color: var(--twin-text-muted); font-size: 10px; }

.twin-stage.is-compact {
  height: 100%;
  min-height: 0;
  border-radius: 22px;
}

.is-compact .stage-header {
  min-height: 78px;
  padding: 16px 18px;
}

.is-compact .heading-copy h2 {
  font-size: 20px;
}

.is-compact .phase-chip {
  min-width: 142px;
  padding: 8px 11px;
}

.is-compact .stage-layout {
  grid-template-columns: 1fr;
  height: calc(100% - 78px);
  min-height: 0;
}

.is-compact .device-canvas {
  min-height: 0;
  border-right: 0;
}

.is-compact .robot-illustration {
  width: min(82%, 430px);
  max-height: calc(100% - 42px);
}

.is-compact .published-character-viewer {
  position: absolute;
  inset: 10px 10px 48px;
  width: calc(100% - 20px);
  height: calc(100% - 58px);
  border-radius: 16px;
}

.is-compact .published-character-label {
  top: 12px;
  left: 12px;
}

.is-compact .orbit-one {
  width: 340px;
  height: 340px;
}

.is-compact .orbit-two {
  width: 270px;
  height: 270px;
}

.is-compact .canvas-caption {
  right: 14px;
  bottom: 14px;
  left: 14px;
}

@keyframes phase-pulse {
  0% { box-shadow: 0 0 0 0 rgba(var(--accent-rgb), 0.55); }
  70%, 100% { box-shadow: 0 0 0 9px rgba(var(--accent-rgb), 0); }
}

@keyframes orbit-spin { to { transform: rotate(360deg); } }
@keyframes voice-ring {
  0% { opacity: 0.42; transform: scale(0.68); }
  100% { opacity: 0; transform: scale(1.08); }
}

@keyframes blink {
  0%, 46%, 50%, 100% { transform: scaleY(1); }
  48% { transform: scaleY(0.08); }
}

@keyframes blink-happy {
  0%, 46%, 50%, 100% { transform: scaleY(0.72); }
  48% { transform: scaleY(0.06); }
}

@keyframes think-dot { 0%, 100% { opacity: 0.2; transform: translateY(3px); } 50% { opacity: 0.9; transform: translateY(-3px); } }
@keyframes meter { from { height: 3px; } to { height: 19px; } }
@keyframes request-bulb-glow { 0%, 100% { opacity: 0.34; transform: scale(0.84); transform-origin: 260px 48px; } 50% { opacity: 0.92; transform: scale(1.08); transform-origin: 260px 48px; } }
@keyframes request-bulb-bob { 0%, 100% { transform: translateY(0); } 50% { transform: translateY(-4px); } }

@media (max-width: 980px) {
  .stage-layout { grid-template-columns: 1fr; }
  .device-canvas { min-height: 520px; border-right: 0; border-bottom: 1px solid rgba(153, 220, 241, 0.09); }
  .joint-console { grid-template-columns: repeat(3, 1fr); }
  .joint-title { grid-column: 1 / -1; min-height: 54px; }
  .joint-reading:nth-child(5) { border-left: 0; }
}

@media (max-width: 620px) {
  .stage-header { align-items: flex-start; padding: 18px; }
  .phase-chip { min-width: 0; }
  .phase-rail { grid-template-columns: repeat(3, 1fr); padding: 5px 12px; }
  .phase-node:not(:last-child)::after { display: none; }
  .stage-layout { min-height: auto; }
  .device-canvas { min-height: 440px; }
  .telemetry-panel { padding: 16px; }
  .canvas-caption { right: 10px; bottom: 10px; left: 10px; }
  .emotion-tag { max-width: 130px; overflow: hidden; text-overflow: ellipsis; }
  .joint-console { grid-template-columns: repeat(2, 1fr); }
  .joint-reading:nth-child(odd) { border-left: 0; }
}

@media (prefers-reduced-motion: reduce) {
  .twin-stage *,
  .twin-stage *::before,
  .twin-stage *::after {
    scroll-behavior: auto !important;
    animation-duration: 0.01ms !important;
    animation-iteration-count: 1 !important;
    transition-duration: 0.01ms !important;
  }
}

@media (max-width: 980px) {
  .twin-stage.is-compact .stage-layout {
    height: calc(100% - 78px);
  }

  .twin-stage.is-compact .device-canvas {
    min-height: 0;
    border-bottom: 0;
  }
}

@media (max-width: 620px) {
  .is-compact .stage-header {
    align-items: center;
    padding: 14px;
  }

  .is-compact .phase-chip small {
    display: none;
  }

  .is-compact .canvas-caption {
    right: 10px;
    bottom: 10px;
    left: 10px;
  }
}
</style>
