import { test } from 'node:test';
import assert from 'node:assert/strict';
import { sha256Hex, arrayBufferToBase64, uploadFile, UPLOAD_FRAME_SIZE } from '../node_modules/.cache/upload-flow/uploadFlow.mjs';
import { createHash } from 'node:crypto';

test('sha256Hex 与 node crypto 对齐', async () => {
  const data = new TextEncoder().encode('hello world');
  const got = await sha256Hex(data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength));
  const want = createHash('sha256').update('hello world').digest('hex');
  assert.equal(got, want);
});

test('arrayBufferToBase64 与 Buffer 对齐', () => {
  const data = new TextEncoder().encode('abc');
  assert.equal(arrayBufferToBase64(data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength)), Buffer.from('abc').toString('base64'));
});

function fakeFile(name, bytes) {
  return { name, size: bytes.length, arrayBuffer: async () => bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) };
}

function fakeApi(calls) {
  let failOnChunk = -1;
  const api = {
    async initUpload(p) {
      calls.push({ method: 'kb.doc.upload', params: p });
      return { upload_id: 'u1', resolved_path: '/ws/kb_uploads/u1/a.bin' };
    },
    async uploadChunk(p) {
      calls.push({ method: 'kb.file.upload_chunk', params: { upload_id: p.upload_id, target_rel_path: p.target_rel_path, resolved_path: p.resolved_path, data: p.data } });
      if (failOnChunk === calls.filter((c) => c.method === 'kb.file.upload_chunk').length - 1) throw new Error('chunk fail');
    },
    async completeUpload(uploadId) {
      calls.push({ method: 'kb.file.upload_complete', params: { upload_id: uploadId } });
      return { upload_id: uploadId, kb_id: 'k1', file_name: 'a.bin', size: 3, final_path: 'fp' };
    },
    async cancelUpload(uploadId) {
      calls.push({ method: 'kb.doc.cancel_upload', params: { upload_id: uploadId } });
    },
    _failOnChunk(offset) { failOnChunk = offset; },
  };
  return api;
}

test('uploadFile 全链：init → 顺序分帧 → complete，帧大小 64KB', async () => {
  const bytes = new Uint8Array(UPLOAD_FRAME_SIZE * 2 + 10);
  for (let i = 0; i < bytes.length; i++) bytes[i] = i % 251;
  const file = fakeFile('a.bin', bytes);
  const calls = [];
  const api = fakeApi(calls);
  const progress = [];
  const result = await uploadFile('k1', file, { onProgress: (p) => progress.push(p) }, api);
  assert.equal(result.final_path, 'fp');
  assert.equal(calls[0].method, 'kb.doc.upload');
  assert.equal(calls[0].params.file_hash, createHash('sha256').update(bytes).digest('hex'));
  assert.equal(calls[0].params.size, bytes.length);
  // 3 帧：offset 0 / 64KB / 128KB
  const chunkCalls = calls.filter((c) => c.method === 'kb.file.upload_chunk');
  assert.equal(chunkCalls.length, 3);
  // 30.5 数据面协议：每帧带 resolved_path（槽位落盘路径）+ data（base64）
  assert.deepEqual(chunkCalls.map((c) => c.params.resolved_path), Array(3).fill('/ws/kb_uploads/u1/a.bin'));
  assert.deepEqual(chunkCalls.map((c) => c.params.target_rel_path), Array(3).fill('kb_uploads/u1/a.bin'));
  assert.ok(chunkCalls.every((c) => typeof c.params.data === 'string'));
  // 帧内容与源字节一致
  assert.equal(Buffer.from(chunkCalls[2].params.data, 'base64').length, 10);
  assert.equal(calls[calls.length - 1].method, 'kb.file.upload_complete');
  // 进度：3 次，最终 sent=total
  assert.equal(progress[progress.length - 1].sent, bytes.length);
  // 无 cancel（成功路径）
  assert.ok(!calls.some((c) => c.method === 'kb.doc.cancel_upload'));
});

test('uploadFile 失败路径：帧失败 → cancelUpload 清理 → 抛原错误', async () => {
  const file = fakeFile('a.bin', new Uint8Array(UPLOAD_FRAME_SIZE * 2));
  const calls = [];
  const api = fakeApi(calls);
  api._failOnChunk(1); // 第 2 帧（0 起）失败——协议不再下发 offset，按帧序号注入
  await assert.rejects(() => uploadFile('k1', file, {}, api), /chunk fail/);
  assert.ok(calls.some((c) => c.method === 'kb.doc.cancel_upload' && c.params.upload_id === 'u1'));
});
