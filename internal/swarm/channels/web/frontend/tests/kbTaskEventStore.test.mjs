import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createKBTaskEventStore } from '../node_modules/.cache/kb-task-event-store/kbTaskEventStore.mjs';

// fakeClient 极简订阅注册表（webClient.on 是 WS 协议边界，允许边界替身）
function fakeClient() {
  const handlers = new Map();
  return {
    on(event, h) {
      if (!handlers.has(event)) handlers.set(event, new Set());
      handlers.get(event).add(h);
      return () => handlers.get(event).delete(h);
    },
    emit(event, payload) {
      handlers.get(event)?.forEach((h) => h({ payload }));
    },
  };
}

const ev = (over) => ({
  task_id: 't1', doc_id: 'd1', kb_id: 'k1',
  stage: 'parsing', phase: 'started', timestamp: 100, ...over,
});

test('kb.task.event 事件按 task_id upsert（started/error 更新 stage）', () => {
  const store = createKBTaskEventStore();
  let notified = 0;
  store.notifyOnChange(() => { notified += 1; });
  store.applyEvent(ev());
  store.applyEvent(ev({ stage: 'chunking', timestamp: 200 }));
  store.applyEvent(ev({ stage: 'chunking', phase: 'error', error: 'boom', timestamp: 300 }));
  const tasks = store.getTasksForKB('k1');
  assert.equal(tasks.length, 1);
  assert.equal(tasks[0].id, 't1');
  assert.equal(tasks[0].doc_id, 'd1');
  const stages = JSON.parse(tasks[0].stages_json);
  assert.equal(stages.chunking.started_at, 200);
  assert.equal(stages.chunking.error, 'boom');
  assert.equal(notified, 3);
});

test('phase=status 终态写入 status 字段', () => {
  const store = createKBTaskEventStore();
  store.applyEvent(ev({ phase: 'status', status: 'completed', timestamp: 400 }));
  assert.equal(store.getTasksForKB('k1')[0].status, 'completed');
});

test('attach 注册 kb.task.event 监听并消费推送', () => {
  const store = createKBTaskEventStore();
  const client = fakeClient();
  store.attach(client);
  client.emit('kb.task.event', { kb_task_event: ev({ task_id: 't9' }) });
  assert.equal(store.getTasksForKB('k1')[0].id, 't9');
  // 重复 attach 幂等
  store.attach(client);
  client.emit('kb.task.event', { kb_task_event: ev({ task_id: 't10' }) });
  assert.equal(store.getTasksForKB('k1').length, 2);
});

test('alignByProgress 全量覆盖（断线重连兜底）', () => {
  const store = createKBTaskEventStore();
  store.applyEvent(ev());
  store.alignByProgress([
    { id: 't1', doc_id: 'd1', kb_id: 'k1', status: 'completed', progress: 100, stage_desc: '', cancel_reason: '', created_at: 1 },
    { id: 't2', doc_id: 'd2', kb_id: 'k1', status: 'failed', progress: 0, stage_desc: '', cancel_reason: '', created_at: 2 },
  ]);
  const tasks = store.getTasksForKB('k1');
  assert.equal(tasks.length, 2);
  assert.equal(tasks.find((t) => t.id === 't1').status, 'completed');
  assert.equal(tasks.find((t) => t.id === 't2').status, 'failed');
});

test('getTasksForKB 按 kb_id 过滤', () => {
  const store = createKBTaskEventStore();
  store.applyEvent(ev());
  store.applyEvent(ev({ task_id: 't3', kb_id: 'k2' }));
  assert.equal(store.getTasksForKB('k1').length, 1);
  assert.equal(store.getTasksForKB('k2').length, 1);
  assert.equal(store.getTasksForKB('k9').length, 0);
});
