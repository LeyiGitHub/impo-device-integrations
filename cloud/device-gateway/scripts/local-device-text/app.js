'use strict';
const $ = (id) => document.getElementById(id);
let connection = null, pending = false;
let volumePending = false, confirmedVolume = null, lastAudibleVolume = null;
let refreshing = false;
let inputPending = false, textOnly = null, inputRevision = 0;
let exitPending = false;
let presentationPending = false, presentationEvents = [], chatMessages = [], chatStatus = '聊天记录尚未读取';
let presentationStatus = '动作链路尚未读取';
let localMessages = [];
let activeTurn = null, lastSubmittedTurn = null;
let presentationTarget = 'main';
const errors = {
  device_busy: '当前回复尚未结束。要替换当前问题，请点击“打断并发送”。',
  submission_in_progress: '另一个文字请求正在提交，请稍后再试。',
  device_offline: '设备离线，请等待自动重连。',
  session_changed: '设备刚刚重连，请刷新连接后重新发送。',
  gateway_unreachable: '本地 Gateway 无法连接。',
  gateway_auth_failed: '本地调试认证失效，请检查服务配置。',
  agent_unavailable: 'Agent 暂不可用。',
  submission_unknown: '提交结果不确定。请先观察设备或核对日志，不要立即重发。',
  gateway_rejected: 'Gateway 未接纳请求，请确认设备在线且处于待机。',
  csrf_rejected: '页面凭据已过期，请刷新页面。',
  volume_in_progress: '音量操作正在进行，请稍后再试。',
  volume_unknown: '音量设置结果不确定，不会自动重发。请点击“读取音量”确认。',
  invalid_volume_response: '未收到有效音量回执，请重新读取音量。',
  input_mode_in_progress: '开关正在切换，请稍后。',
  input_mode_changed: '开关状态发生变化，请刷新连接核对。',
  invalid_input_mode_response: '未收到有效开关状态，请刷新连接核对。',
  input_mode_mismatch: '设备与 Gateway 开关不同步，请再次开启完成同步。',
  device_capture_unconfirmed: '设备未确认停止录音，需要新版固件；请勿假定已停收音。',
  exit_unconfirmed: '退出结果未确认，不会自动重发；请观察设备状态后再操作。',
  invalid_presentation_response: '意图链路响应不完整，不能据此判断动作是否下发。',
  invalid_chat_response: '聊天记录响应不完整，已停止展示本次读取结果。',
  chat_history_unavailable: 'Agent 聊天历史暂不可读；动作链路仍可查看。',
  not_found: '当前本地页面或 Gateway 尚未部署意图追踪接口。',
};
function update() {
  $('count').textContent = `${$('text').value.length} / 1500 · Ctrl / ⌘ + Enter 发送`;
  $('send').disabled = pending || !connection?.online || !$('text').value.trim();
  $('send').textContent = pending ? '正在提交…' : '发送给真机 ↗';
  const unavailable = volumePending || !connection?.online;
  $('volume').disabled = unavailable;
  $('volume-read').disabled = unavailable;
  $('volume-apply').disabled = unavailable;
  $('mute').disabled = unavailable || (confirmedVolume === 0 && lastAudibleVolume === null);
  $('mute').textContent = confirmedVolume === 0 ? '恢复声音' : '静音';
  $('input-mode').disabled = inputPending || pending || exitPending || !connection?.online;
  $('input-mode').textContent = inputPending ? '切换中…' : textOnly === null ? '未确认 · 点击开启' : textOnly ? '已开启 · 点击关闭' : '已关闭 · 点击开启';
  $('input-mode').setAttribute('aria-checked', String(textOnly === true));
  $('send').disabled ||= inputPending || exitPending;
  $('interrupt-send').disabled = $('send').disabled;
  $('exit-dialogue').disabled = exitPending || pending || inputPending || !connection?.online;
  $('exit-dialogue').textContent = exitPending ? '正在退出…' : '退出对话（一键 idle）';
}
async function api(path, options) {
  const response = await fetch(path, {...options, cache: 'no-store', signal: AbortSignal.timeout(25000)});
  const body = await response.json();
  if (!response.ok) throw new Error(errors[body.error] || '请求失败，请刷新连接后检查服务状态。');
  return body;
}
async function refresh() {
  if (refreshing) return;
  refreshing = true;
  $('refresh').disabled = true;
  try {
    const oldSession = connection?.session_id;
    const revision = inputRevision;
    connection = await api('/api/state');
    $('presentation-panel').hidden = connection.presentation_available !== true;
    if (revision === inputRevision && !inputPending) {
      textOnly = connection.online && typeof connection.text_only === 'boolean' ? connection.text_only : null;
      showInputMode();
    }
    $('device').textContent = connection.device_id;
    if (connection.watch_device_id && !$('presentation-target').querySelector('[value="watch"]')) {
      const option = document.createElement('option');
      option.value = 'watch'; option.textContent = `Reachy · ${connection.watch_device_id}`;
      $('presentation-target').append(option);
      if (!connection.online) {
        presentationTarget = 'watch';
        $('presentation-target').value = 'watch';
      }
    }
    $('online').textContent = connection.online ? '● 已连接本地 Gateway' : '○ 设备离线';
    $('online').className = 'badge ' + (connection.online ? 'ready' : 'error');
    if (!connection.online || oldSession !== connection.session_id) {
      activeTurn = null; lastSubmittedTurn = null;
      if (presentationTarget === 'main') { presentationEvents = []; chatMessages = []; chatStatus = '等待当前会话的聊天记录'; renderPresentation(); }
      confirmedVolume = null; lastAudibleVolume = null;
      $('volume-value').textContent = '未读取';
      $('volume-status').textContent = connection.online ? '正在读取设备音量…' : '设备离线，重连后可调节音量。';
      if (connection.online) void volumeAction();
    }
    if (connection.presentation_available && (connection.online || connection.watch_device_id)) void pollPresentation();
  } catch (error) {
    connection = null;
    $('presentation-panel').hidden = true;
    activeTurn = null; lastSubmittedTurn = null; presentationEvents = []; chatMessages = [];
    renderPresentation();
    textOnly = null; showInputMode();
    $('online').textContent = error.message;
    $('online').className = 'badge error';
  } finally { refreshing = false; $('refresh').disabled = false; update(); }
}
function presentationLabel(event) {
  switch (event.stage) {
    case 'prepare_sent': return 'Gateway：提前准备提示已写入 Control（不代表动作已执行）';
    case 'prepare_not_sent': return `Gateway：提前准备提示未下发 · ${event.reason_code || '原因未知'}（不代表正式动作失败）`;
    case 'runtime_output': return event.intent === 'NONE' ? '模型：无动作意图（NONE）'
      : event.intent ? `模型意图：${event.intent}${event.action_constraint && event.action_constraint !== 'UNSPECIFIED' ? ` · 明确动作 ${event.action_constraint}` : ''}`
        : 'Runtime 输出：未携带句段动作意图';
    case 'schedule_sent': return `Gateway：动作计划已写入 Control（${event.intent || '意图未标明'}）`;
    case 'schedule_not_sent': return `Gateway：动作计划未下发 · ${event.reason_code || '原因未知'}`;
    case 'schedule_unconfirmed': return `Gateway：下发结果不确定 · ${event.reason_code || '原因未知'}`;
    case 'media_start_failed': return 'Gateway：音频开始事件写入失败';
    case 'device_execution': return `设备回执：${event.phase || '阶段未知'} / ${event.state || '状态未知'}${event.receipt_status ? ` · 存储 ${event.receipt_status}` : ''}`;
    default: return '未知事件';
  }
}
function renderPresentationStatus() {
  $('presentation-status').textContent = `${presentationTarget === 'watch' ? 'Reachy' : '文字调试设备'} · ${chatStatus}；${presentationStatus}；仅当前连接，自动刷新。`;
}
function renderPresentation() {
  const events = presentationTarget === 'main' && activeTurn
    ? presentationEvents.filter(event => event.client_turn_id === activeTurn) : presentationEvents;
  const messages = presentationTarget === 'main' && activeTurn
    ? chatMessages.filter(message => message.client_turn_id === activeTurn || events.some(event => event.run_id && event.run_id === message.run_id))
    : chatMessages;
  $('presentation-summary').textContent = `${messages.length} 条聊天消息 · ${events.length} 条动作链路事件。Agent 回复正文不等于设备已播放。`;
  $('presentation-all').textContent = activeTurn ? '查看本会话全部' : '只看最近发送';
  $('presentation-all').disabled = presentationTarget !== 'main' || (!lastSubmittedTurn && !activeTurn);
  const list = $('presentation-events');
  list.replaceChildren();
  const groups = new Map();
  function group(key, time) {
    if (!groups.has(key)) groups.set(key, {key, time: time || 0, messages: [], events: []});
    const item = groups.get(key);
    if (time && (!item.time || time < item.time)) item.time = time;
    return item;
  }
  for (const message of messages) {
    const key = message.run_id || message.client_turn_id || `message-${groups.size}`;
    group(key, Date.parse(message.created_at || '') || 0).messages.push(message);
  }
  for (const event of events) {
    const key = event.run_id || event.client_turn_id || `event-${event.at_unix_ms}`;
    group(key, event.at_unix_ms).events.push(event);
  }
  if (presentationTarget === 'main') for (const local of localMessages) {
    if (local.session !== connection?.session_id || (activeTurn && activeTurn !== local.client_turn_id)) continue;
    const linkedRun = events.find(event => event.client_turn_id === local.client_turn_id && event.run_id)?.run_id;
    const key = linkedRun || local.client_turn_id;
    const item = group(key, local.at);
    if (!item.messages.some(message => message.role === 'user')) item.messages.unshift({role: 'user', text: local.text, created_at: new Date(local.at).toISOString(), local: true});
  }
  for (const item of [...groups.values()].sort((a, b) => a.time - b.time).slice(-24)) {
    const row = document.createElement('li'); row.className = 'chat-turn';
    for (const message of item.messages) {
      const bubble = document.createElement('div'); bubble.className = `chat-bubble ${message.role}`;
      const who = document.createElement('strong');
      who.textContent = message.role === 'user' ? '你' : 'Agent · 历史正文（非播放回执）';
      const body = document.createElement('p'); body.textContent = message.text;
      bubble.append(who, body); row.append(bubble);
    }
    if (!item.messages.some(message => message.role === 'assistant')) {
      const pendingText = document.createElement('p'); pendingText.className = 'chat-pending';
      pendingText.textContent = '本轮尚无已写入历史的 Agent 回复；可能仍在处理或未生成。'; row.append(pendingText);
    }
    if (item.events.length) {
      const details = document.createElement('details'); details.className = 'chat-evidence'; details.open = true;
      const title = document.createElement('summary'); title.textContent = `动作链路 · ${item.events.length} 条证据`;
      const evidence = document.createElement('ol');
      for (const event of item.events) {
        const line = document.createElement('li');
        line.className = event.stage === 'schedule_not_sent' || event.receipt_status === 'NOT_STORED' ? 'error'
          : event.stage === 'schedule_sent' || (event.stage === 'device_execution' && event.state === 'COMPLETED') ? 'sent' : 'warn';
        const time = document.createElement('time'); time.textContent = new Date(event.at_unix_ms).toLocaleTimeString();
        const label = document.createElement('span');
        label.textContent = presentationLabel(event) + (event.screen_expression ? ` · 表情 ${event.screen_expression.replace('SCREEN_EXPRESSION_', '')}` : '');
        line.append(time, label); evidence.append(line);
      }
      details.append(title, evidence); row.append(details);
    } else {
      const note = document.createElement('p'); note.className = 'chat-pending';
      note.textContent = '暂无可关联的动作链路事件；不能推断没有动作意图。'; row.append(note);
    }
    list.append(row);
  }
  if (!list.children.length) {
    const empty = document.createElement('li'); empty.className = 'chat-empty';
    empty.textContent = '当前连接还没有可展示的聊天或动作记录。'; list.append(empty);
  }
}
async function pollPresentation() {
  if (document.hidden || !connection?.presentation_available || (presentationTarget === 'main' && !connection.online)) return;
  // Independent read: a slow/failed trace must never block available history.
  void pollChat();
  if (presentationPending) return;
  const target = presentationTarget, session = connection.session_id;
  presentationPending = true;
  try {
    const result = await api(target === 'watch' ? '/api/watch/presentation' : '/api/presentation');
    if (presentationTarget !== target || (target === 'main' && (connection?.session_id !== session || result.session_id !== session)) ||
        (target === 'watch' && result.device_id !== connection?.watch_device_id)) return;
    presentationEvents = result.events;
    presentationStatus = `已读取 ${result.events.length} 条动作链路事件`;
    renderPresentationStatus();
    renderPresentation();
  } catch (error) {
    if (presentationTarget === target && connection?.session_id === session) {
      presentationEvents = [];
      presentationStatus = `${error.message} 不能据此判断动作成功或失败`;
      renderPresentationStatus();
      renderPresentation();
    }
  } finally { presentationPending = false; }
}
let chatPending = false;
async function pollChat() {
  if (chatPending || document.hidden || !connection?.presentation_available || (presentationTarget === 'main' && !connection.online)) return;
  const target = presentationTarget, session = connection.session_id;
  chatPending = true;
  try {
    const result = await api(target === 'watch' ? '/api/watch/chat' : '/api/chat');
    if (presentationTarget !== target || (target === 'main' && (connection?.session_id !== session || result.session_id !== session)) ||
        (target === 'watch' && result.device_id !== connection?.watch_device_id)) return;
    chatMessages = result.messages;
    chatStatus = `已读取 ${result.messages.length} 条聊天消息`;
  } catch (error) {
    if (presentationTarget === target && connection?.session_id === session) chatStatus = error.message;
  } finally {
    chatPending = false;
    if (presentationTarget === target && connection?.session_id === session) {
      renderPresentationStatus();
      renderPresentation();
    }
  }
}
$('presentation-all').addEventListener('click', () => {
  if (presentationTarget !== 'main') return;
  activeTurn = activeTurn ? null : lastSubmittedTurn;
  renderPresentation();
});
$('presentation-target').addEventListener('change', () => {
  presentationTarget = $('presentation-target').value;
  presentationEvents = []; chatMessages = []; chatStatus = '聊天记录尚未读取';
  presentationStatus = '动作链路尚未读取';
  $('presentation-status').textContent = '正在读取选中设备的当前会话…';
  renderPresentation();
  void pollPresentation();
});
function showInputMode() {
  $('input-mode-status').textContent = textOnly === null ? '状态未知：请刷新连接。未确认前请勿假定语音已屏蔽。'
    : textOnly ? '设备已确认暂停录音，可直接发送文字。已开始的回复保留。'
    : '正常语音模式。关闭后如未恢复收音，请重新唤醒设备。';
}
async function toggleInputMode() {
  if (inputPending || exitPending || !connection?.online) return;
  const session = connection.session_id, enabled = !textOnly;
  inputPending = true; inputRevision++; update();
  try {
    const result = await api('/api/input-mode', {
      method: 'POST', headers: {'Content-Type': 'application/json', 'X-Console-Token': connection.console_token},
      body: JSON.stringify({session_id: session, enabled})
    });
    if (result.session_id !== session || connection?.session_id !== session) throw new Error(errors.session_changed);
    textOnly = result.enabled; showInputMode();
  } catch (error) {
    textOnly = null;
    $('input-mode-status').textContent = '切换结果待确认，不会自动重发。请刷新连接读取状态。' + error.message;
  } finally { inputPending = false; inputRevision++; update(); }
}
$('input-mode').addEventListener('click', toggleInputMode);
async function exitDialogue() {
  if (exitPending || pending || inputPending || !connection?.online) return;
  const session = connection.session_id;
  exitPending = true; update();
  try {
    const result = await api('/api/exit', {
      method: 'POST', headers: {'Content-Type': 'application/json', 'X-Console-Token': connection.console_token},
      body: JSON.stringify({session_id: session, request_id: crypto.randomUUID()})
    });
    if (result.session_id !== session || connection?.session_id !== session) throw new Error(errors.session_changed);
    $('exit-status').textContent = '服务端对话已结束，设备已接纳退出命令。请确认屏幕回到 idle；不是物理状态回执。';
  } catch (error) {
    $('exit-status').textContent = errors.exit_unconfirmed + ' ' + error.message;
  } finally { exitPending = false; update(); }
}
$('exit-dialogue').addEventListener('click', exitDialogue);
async function volumeAction(value = null) {
  if (volumePending || !connection?.online) return;
  const session = connection.session_id;
  const previousVolume = confirmedVolume;
  volumePending = true; update();
  $('volume-status').className = '';
  $('volume-status').textContent = value === null ? '正在读取设备音量…' : '正在等待设备确认音量…';
  try {
    const payload = {session_id: session};
    if (value !== null) Object.assign(payload, {volume: value, request_id: crypto.randomUUID()});
    const result = await api(value === null ? '/api/volume/read' : '/api/volume', {
      method: 'POST', headers: {'Content-Type': 'application/json', 'X-Console-Token': connection.console_token},
      body: JSON.stringify(payload)
    });
    if (connection?.session_id !== session || result.session_id !== session) throw new Error(errors.session_changed);
    if (previousVolume > 0) lastAudibleVolume = previousVolume;
    confirmedVolume = result.volume;
    if (confirmedVolume > 0) lastAudibleVolume = confirmedVolume;
    $('volume').value = confirmedVolume;
    $('volume-value').textContent = confirmedVolume === 0 ? '0% · 已静音' : `${confirmedVolume}% · 设备已确认`;
    $('volume-status').textContent = value !== null && value !== confirmedVolume
      ? `请求 ${value}%，设备返回 ${confirmedVolume}%。${value === 0 ? '未静音，设备可能设置了最低音量限制。' : '设备对音量做了限制。'}`
      : confirmedVolume === 0
        ? '已静音，不停止回复。' + (lastAudibleVolume === null ? '恢复声音请自行选择音量并应用。' : `恢复声音将调回 ${lastAudibleVolume}%。`)
        : '拖动滑块后点击“应用音量”。静音不停止回复；最低音量由设备决定。';
  } catch (error) {
    confirmedVolume = null;
    $('volume-value').textContent = '音量待确认';
    $('volume-status').className = 'error';
    $('volume-status').textContent = error.name === 'TimeoutError' || error instanceof TypeError
      ? '连接中断，音量结果不确定。不会自动重发，请读取音量确认。' : error.message;
  } finally { volumePending = false; update(); }
}
$('volume').addEventListener('input', () => {
  $('volume-value').textContent = `${$('volume').value}% · 未应用`;
});
$('volume-apply').addEventListener('click', () => volumeAction(Number($('volume').value)));
$('volume-read').addEventListener('click', () => volumeAction());
$('mute').addEventListener('click', () => volumeAction(confirmedVolume === 0 ? lastAudibleVolume : 0));
async function send(interrupt = false) {
  if (pending || inputPending || exitPending || !connection?.online || !$('text').value.trim()) return;
  pending = true; update();
  $('result').closest('section').classList.remove('error');
  $('result').textContent = '正在通过当前真机会话提交…'; $('turn').textContent = '';
  const text = $('text').value.trim();
  try {
    const result = await api(interrupt ? '/api/interrupt' : '/api/turn', {
      method: 'POST', headers: {'Content-Type': 'application/json', 'X-Console-Token': connection.console_token},
      body: JSON.stringify({text, session_id: connection.session_id, request_id: crypto.randomUUID()})
    });
    $('result').textContent = interrupt
      ? '文字插话已接纳：已隔离旧回复并提交新问题。此状态不是设备停止或播放完成回执。'
      : '已接纳，请留意设备的语音和动作。此状态不是播放完成回执。';
    $('turn').textContent = result.client_turn_id;
    activeTurn = result.client_turn_id; lastSubmittedTurn = result.client_turn_id;
    localMessages.push({session: result.session_id, client_turn_id: result.client_turn_id, text, at: Date.now()});
    if (localMessages.length > 40) localMessages.shift();
    activeTurn = null;
    renderPresentation();
    void pollPresentation();
  } catch (error) {
    $('result').closest('section').classList.add('error');
    $('result').textContent = error.name === 'TimeoutError' || error instanceof TypeError
      ? '连接中断，提交结果不确定；不会自动重发。请先观察设备或核对日志。' : error.message;
  } finally { pending = false; update(); }
}
$('text').addEventListener('input', update);
$('text').addEventListener('keydown', (event) => {
  if (event.key === 'Enter' && (event.ctrlKey || event.metaKey) && !event.isComposing) {
    event.preventDefault(); void send();
  }
});
$('send').addEventListener('click', () => send());
$('interrupt-send').addEventListener('click', () => send(true));
$('refresh').addEventListener('click', refresh);
document.querySelectorAll('[data-prompt]').forEach(button => button.addEventListener('click', () => {
  $('text').value = button.dataset.prompt; $('text').focus(); update();
}));
void refresh();
setInterval(() => { if (!pending && !volumePending && !inputPending && !document.hidden) void refresh(); }, 5000);
setInterval(() => { if (!document.hidden) void pollPresentation(); }, 2500);
