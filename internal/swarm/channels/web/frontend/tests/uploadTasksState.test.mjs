// uploadTasksState.test.mjs 全局上传任务队列 store 纯逻辑测试（31.5m-ui WK
// 三件套移植：transfer/parse 双态相位 + 批次 + 汇总 + 取消/重试）。
// 传输层注入替身：upload 恒失败 → 失败收敛路径；queryStatus 注入可控行状态
// → 解析相位流转（parsing→ready/failed）。
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createUploadTasksState, itemPhase, summarizeItems } from '../node_modules/.cache/upload-tasks/uploadTasksState.mjs';

// fakeFile File 最小替身（size 供进度折算）
function fakeFile(name, size = 3) {
  return { name, size, webkitRelativePath: '', arrayBuffer: async () => new TextEncoder().encode('abc').buffer };
}

// makeStore 构造注入替身的 store（upload 恒失败 + queryStatus 可控行状态）
function makeStore({ rows = null, upload = null, queryStatus = null, timers = null } = {}) {
  const state = createUploadTasksState({
    upload: upload ?? (async () => { throw Object.assign(new Error('传输失败'), { code: 'UPLOAD_FAILED' }); }),
    queryStatus: queryStatus ?? (async (_kbId, docIds) => rows ? docIds.map((id) => rows.get(id)).filter(Boolean) : null),
    timers: timers ?? { setTimer: () => 0, clearTimer: () => {} },
  });
  return state;
}

const snap = (s) => s.snapshot();

test('itemPhase 双态折算（WK itemPhase 1:1：saving/uploaded→parsing/duplicate）', () => {
  const base = { id: 'i', batchId: 'b', name: 'a.txt', relativePath: '', size: 10, loaded: 0, transfer: 'queued' };
  assert.equal(itemPhase(base), 'waiting');
  assert.equal(itemPhase({ ...base, transfer: 'uploading', loaded: 5 }), 'uploading');
  assert.equal(itemPhase({ ...base, transfer: 'uploading', loaded: 10 }), 'saving');
  assert.equal(itemPhase({ ...base, transfer: 'uploaded', parseStatus: 'processing' }), 'parsing');
  assert.equal(itemPhase({ ...base, transfer: 'uploaded', parseStatus: 'completed' }), 'ready');
  assert.equal(itemPhase({ ...base, transfer: 'duplicate' }), 'duplicate');
  assert.equal(itemPhase({ ...base, transfer: 'cancelled' }), 'cancelled');
  assert.equal(itemPhase({ ...base, transfer: 'failed' }), 'failed');
});

test('enqueue 入队（新签名批次）→ 无传输层环境失败收敛为 failed（携带 error）', async () => {
  const s = makeStore();
  s.enqueue({ kbId: 'kb-t', kbName: '测试库', uploads: [{ file: fakeFile('a.txt') }] });
  const snap0 = snap(s);
  assert.equal(snap0.items.length, 1);
  assert.equal(snap0.batches.length, 1);
  assert.equal(snap0.batches[0].kbName, '测试库');
  // upload 恒失败 → 短轮询收敛 failed
  let t;
  for (let i = 0; i < 50 && itemPhase(snap(s).items[0]) !== 'failed'; i++) {
    await new Promise((r) => setTimeout(r, 20));
  }
  t = snap(s).items[0];
  assert.equal(itemPhase(t), 'failed');
  assert.ok(t.error, '失败任务应携带 error');
  // retry：失败且有 payload → 重新入队（queued）
  s.retryItem(t.id);
  assert.equal(itemPhase(snap(s).items[0]), 'uploading');
  // dismiss 清空
  s.dismiss();
  assert.equal(snap(s).items.length, 0);
});

test('duplicate 分类：WS code=DOC_DUPLICATE → duplicate 相位', async () => {
  const s = makeStore({
    upload: async () => { throw Object.assign(new Error('doc duplicate in kb'), { code: 'DOC_DUPLICATE' }); },
  });
  s.enqueue({ kbId: 'kb-t', kbName: '库', uploads: [{ file: fakeFile('dup.txt') }] });
  for (let i = 0; i < 50 && itemPhase(snap(s).items[0]) !== 'duplicate'; i++) {
    await new Promise((r) => setTimeout(r, 20));
  }
  assert.equal(itemPhase(snap(s).items[0]), 'duplicate');
});

test('解析相位流转：uploaded → queryStatus 行状态 → ready/failed', async () => {
  const rows = new Map();
  let pollCount = 0;
  const s = makeStore({
    upload: async () => ({ success: true, data: { id: 'doc-1', parse_status: 'pending' } }),
    queryStatus: async (_kbId, docIds) => {
      pollCount++;
      return docIds.map((id) => ({ id, parse_status: pollCount >= 2 ? 'completed' : 'processing' }));
    },
    timers: { setTimer: (fn) => { const h = setTimeout(fn, 10); return h; }, clearTimer: (h) => clearTimeout(h) },
  });
  s.enqueue({ kbId: 'kb-t', kbName: '库', uploads: [{ file: fakeFile('ok.txt') }] });
  for (let i = 0; i < 100 && itemPhase(snap(s).items[0]) !== 'ready'; i++) {
    await new Promise((r) => setTimeout(r, 20));
  }
  assert.equal(itemPhase(snap(s).items[0]), 'ready');
  assert.ok(pollCount >= 2, '至少轮询两次才收敛 completed');
});

test('summarizeItems 汇总与堆叠条（WK summarizeItems 1:1）', () => {
  const mk = (o) => ({ id: o.id, batchId: 'b', name: o.id, relativePath: '', size: 10, loaded: o.loaded ?? 0, transfer: o.transfer, parseStatus: o.parseStatus, error: o.error, docId: o.docId });
  const items = [
    mk({ id: '1', transfer: 'uploaded', parseStatus: 'completed' }),
    mk({ id: '2', transfer: 'uploading', loaded: 5 }),
    mk({ id: '3', transfer: 'failed' }),
    mk({ id: '4', transfer: 'duplicate' }),
    mk({ id: '5', transfer: 'cancelled' }),
  ];
  const s = summarizeItems(items);
  assert.equal(s.ready, 1);
  assert.equal(s.uploading, 1);
  assert.equal(s.failed, 1);
  assert.equal(s.duplicate, 1);
  assert.equal(s.cancelled, 1);
  assert.equal(s.retryable, 2); // failed + cancelled（WK 同语义：两者均可重试）
  assert.equal(s.transferTotal, 4); // cancelled 不计入
  const denom = 5 - 1;
  assert.equal(s.bar.ready, 1 / denom);
  assert.equal(s.bar.failed, 1 / denom);
  assert.equal(s.bar.duplicate, 1 / denom);
  assert.equal(s.stage, 'uploading'); // 有在传行 → uploading（WK 同语义）
});

// ──────────────────────────── React #185 修复回归 ────────────────────────────

test('snapshot 引用稳定性：两次变更之间 getSnapshot 必须返回同一引用（useSyncExternalStore 契约，修 React #185）', () => {
  const s = makeStore();
  const a = snap(s);
  const b = snap(s);
  assert.equal(a, b, '无变更时 snapshot 必须命中缓存，禁止每次调用新建对象');
  s.enqueue({ kbId: 'kb-t', kbName: '库', uploads: [{ file: fakeFile('a.txt') }] });
  const c = snap(s);
  assert.notEqual(c, a, '变更后 snapshot 必须重建新对象以触发重渲染');
  assert.equal(snap(s), c, '变更后同样保持引用稳定');
  s.dismiss();
  assert.notEqual(snap(s), c);
});

test('notify 接线：enqueue/传输启动/进度/轮询回写必须 emit（订阅者收到变更通知）', async () => {
  let notified = 0;
  let resolveUpload;
  const s = createUploadTasksState({
    upload: () => new Promise((resolve) => { resolveUpload = resolve; }),
    queryStatus: async (_kbId, docIds) => docIds.map((id) => ({ id, parse_status: 'processing' })),
    timers: { setTimer: (fn) => { const h = setTimeout(fn, 5); return h; }, clearTimer: (h) => clearTimeout(h) },
  });
  s.subscribe(() => { notified++; });
  const before = notified;
  s.enqueue({ kbId: 'kb-t', kbName: '库', uploads: [{ file: fakeFile('ok.txt') }] });
  for (let i = 0; i < 50 && notified <= before; i++) await new Promise((r) => setTimeout(r, 10));
  assert.ok(notified > before, 'enqueue 后传输启动必须 emit');
  const afterStart = notified;
  resolveUpload({ success: true, data: { id: 'doc-n', parse_status: 'pending' } });
  for (let i = 0; i < 50 && notified <= afterStart; i++) await new Promise((r) => setTimeout(r, 10));
  assert.ok(notified > afterStart, '传输收尾必须 emit');
  for (let i = 0; i < 50 && itemPhase(snap(s).items[0]) !== 'parsing'; i++) await new Promise((r) => setTimeout(r, 10));
  assert.equal(itemPhase(snap(s).items[0]), 'parsing', '收尾后轮询回写 parseStatus');
  s.dismiss();
});
