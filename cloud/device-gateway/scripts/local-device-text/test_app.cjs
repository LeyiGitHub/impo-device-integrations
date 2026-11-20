const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

function page(fetch) {
  const elements = new Map();
  const document = {
    hidden: false,
    querySelectorAll: () => [],
    getElementById: id => {
      if (!elements.has(id)) elements.set(id, {textContent: '', addEventListener() {}});
      return elements.get(id);
    },
  };
  const ctx = vm.createContext({document, fetch, AbortSignal, setInterval() {}});
  // Do not boot polling; exercise the actual production functions explicitly.
  const source = fs.readFileSync(`${__dirname}/app.js`, 'utf8');
  assert.equal(source.split('\nvoid refresh();\n').length, 2);
  vm.runInContext(source.split('\nvoid refresh();\n')[0], ctx);
  vm.runInContext(`connection = {presentation_available:true, online:false, session_id:'', watch_device_id:'reachy'};
    presentationTarget = 'watch'; renderPresentation = () => {};`, ctx);
  return {run: code => vm.runInContext(code, ctx), status: () => document.getElementById('presentation-status').textContent};
}
const ok = body => ({ok: true, json: async () => body});
const failed = () => ({ok: false, json: async () => ({error: 'invalid_presentation_response'})});
const chat = () => ok({device_id:'reachy', session_id:'robot-session', messages:[{role:'assistant',text:'记录还在'}]});
const flush = () => new Promise(resolve => setImmediate(resolve));

test('chat remains visible when trace rejects prepare/unknown events', async () => {
  const calls = [];
  const p = page(async path => {calls.push(path); return path.endsWith('/chat') ? chat() : failed();});
  await p.run('pollPresentation()'); await flush();
  assert.ok(calls.includes('/api/watch/chat'));
  assert.equal(p.run('chatMessages[0].text'), '记录还在');
  assert.match(p.status(), /已读取 1 条聊天消息/);
  assert.match(p.status(), /意图链路响应不完整/);
  assert.equal(p.run('presentationEvents.length'), 0);
});

test('pending trace does not block independent repeated history refresh', async () => {
  let finish, chatCalls = 0, traceCalls = 0;
  const p = page(path => {
    if (path.endsWith('/chat')) {chatCalls++; return Promise.resolve(chat());}
    traceCalls++;
    return new Promise(resolve => {finish = resolve;});
  });
  const polling = p.run('pollPresentation()'); await flush();
  assert.equal(p.run('chatMessages.length'), 1);
  await p.run('pollPresentation()'); await flush();
  assert.equal(chatCalls, 2); assert.equal(traceCalls, 1);
  finish(failed()); await polling;
  assert.match(p.status(), /已读取 1 条聊天消息/);
  assert.match(p.status(), /不能据此判断动作/);
});

test('preparation labels never claim execution or formal failure', async () => {
  const p = page(async path => path.endsWith('/chat') ? chat() : ok({device_id:'reachy',events:[{stage:'prepare_sent'}]}));
  await p.run('pollPresentation()'); await flush();
  assert.match(p.run("presentationLabel({stage:'prepare_sent'})"), /不代表动作已执行/);
  assert.match(p.run("presentationLabel({stage:'prepare_not_sent'})"), /不代表正式动作失败/);
  assert.match(p.status(), /已读取 1 条动作链路事件/);
});

test('late watch response must not replace newly selected target', async () => {
  let finish;
  const p = page(path => path.endsWith('/chat') ? new Promise(resolve => {finish = resolve;}) : Promise.resolve(failed()));
  await p.run('pollPresentation()');
  p.run("presentationTarget = 'main'; chatStatus = '新目标';");
  finish(chat()); await flush();
  assert.equal(p.run('chatMessages.length'), 0);
  assert.equal(p.run('chatStatus'), '新目标');
});
