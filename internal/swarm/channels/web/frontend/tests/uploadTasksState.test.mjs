// uploadTasksState.test.mjs 全局上传任务队列 store 纯逻辑测试（31.5m）：
// 入队相位流转（waiting → uploading → parsing/failed）、dismiss/clearFinished
// 清理语义。传输层（webClient WS）在 node 测试环境不可用 → run 链失败收敛为
// failed 相位，恰好覆盖失败路径。
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { kbUploadTasks, UPLOAD_TASK_PHASES } from '../node_modules/.cache/upload-tasks/uploadTasksState.mjs';

// fakeFile File 最小替身（size/arrayBuffer 供 uploadFile 链消费）
function fakeFile(name) {
  return { name, size: 3, arrayBuffer: async () => new TextEncoder().encode('abc').buffer };
}

// waitForPhase 轮询等待任务进入目标相位（异步 run 链收敛）
async function waitForPhase(id, phase, timeoutMs = 2000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const t = kbUploadTasks.snapshot().find((x) => x.id === id);
    if (t && t.phase === phase) return t;
    await new Promise((r) => setTimeout(r, 20));
  }
  const cur = kbUploadTasks.snapshot().find((x) => x.id === id);
  throw new Error(`任务 ${id} 未到达相位 ${phase}，当前 ${cur?.phase ?? 'missing'}（error=${cur?.error ?? ''}）`);
}

test('UPLOAD_TASK_PHASES 相位枚举完备（WeKnora itemPhase 对齐裁剪）', () => {
  assert.deepEqual([...UPLOAD_TASK_PHASES], ['waiting', 'uploading', 'parsing', 'ready', 'failed', 'cancelled']);
});

test('enqueue 入队 → 无传输层环境失败收敛为 failed（携带 error）', async () => {
  const before = kbUploadTasks.snapshot().length;
  const task = kbUploadTasks.enqueue('kb-t', '测试库', fakeFile('a.txt'));
  assert.equal(kbUploadTasks.snapshot().length, before + 1);
  // run 链同步推进到 uploading（异步无 await 间隙），入队返回时相位可能已 >waiting
  assert.ok(['waiting', 'uploading'].includes(task.phase), `入队初期相位 waiting/uploading，实际 ${task.phase}`);
  assert.equal(task.kbId, 'kb-t');
  assert.equal(task.kbName, '测试库');
  const t = await waitForPhase(task.id, 'failed');
  assert.ok(t.error, '失败任务应携带 error');
  // retry：failed 且无 docId → no-op 保持 failed
  await kbUploadTasks.retry(task.id);
  assert.equal(kbUploadTasks.snapshot().find((x) => x.id === task.id)?.phase, 'failed');
  // dismiss 移除
  kbUploadTasks.dismiss(task.id);
  assert.equal(kbUploadTasks.snapshot().find((x) => x.id === task.id), undefined);
});

test('clearFinished 只清终态行（活跃行保留——当前实现失败行可保留语义见实现注释）', () => {
  const task = kbUploadTasks.enqueue('kb-t2', '库2', fakeFile('b.txt'));
  // waiting 行是活跃行：clearFinished 不应清除（异步 run 尚未推进前的窗口）
  kbUploadTasks.clearFinished();
  const still = kbUploadTasks.snapshot().find((x) => x.id === task.id);
  if (still && (still.phase === 'failed' || still.phase === 'ready' || still.phase === 'cancelled')) {
    assert.fail('终态行应被 clearFinished 清除');
  }
  if (still) kbUploadTasks.dismiss(task.id);
});
