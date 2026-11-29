import { test } from 'node:test';
import assert from 'node:assert/strict';
import { downloadDocBlob, DOWNLOAD_FRAME_LIMIT } from '../node_modules/.cache/doc-download/docDownload.mjs';

function fakeApi(frames, failOnceAtOffset = -1) {
  const calls = [];
  let failed = false;
  return {
    calls,
    async downloadChunk(p) {
      calls.push(p);
      if (p.offset === failOnceAtOffset && !failed) {
        failed = true;
        throw new Error('download interrupted');
      }
      if (p.offset >= frames.total) return { data_base64: '', eof: true, offset: p.offset };
      const slice = frames.bytes.slice(p.offset, Math.min(p.offset + p.limit, frames.total));
      return {
        data_base64: Buffer.from(slice).toString('base64'),
        eof: p.offset + slice.length >= frames.total,
        offset: p.offset,
      };
    },
  };
}

test('downloadDocBlob 多帧顺序聚合（offset 递增到 eof）', async () => {
  const bytes = new Uint8Array(DOWNLOAD_FRAME_LIMIT + 100);
  for (let i = 0; i < bytes.length; i++) bytes[i] = i % 251;
  const api = fakeApi({ bytes, total: bytes.length });
  const blob = await downloadDocBlob('p', api, 0);
  const got = Buffer.from(await blob.arrayBuffer());
  assert.equal(got.length, bytes.length);
  assert.ok(got.equals(Buffer.from(bytes)));
  // 2 帧：0 与 DOWNLOAD_FRAME_LIMIT
  assert.deepEqual(api.calls.map((c) => c.offset), [0, DOWNLOAD_FRAME_LIMIT]);
  assert.deepEqual(api.calls.map((c) => c.limit), [DOWNLOAD_FRAME_LIMIT, DOWNLOAD_FRAME_LIMIT]);
});

test('downloadDocBlob 中断后整段重拉成功', async () => {
  const bytes = new Uint8Array(100);
  const api = fakeApi({ bytes, total: bytes.length }, 0);
  const blob = await downloadDocBlob('p', api, 2);
  const got = Buffer.from(await blob.arrayBuffer());
  assert.equal(got.length, 100);
  // 第一次失败 + 重拉 1 次成功 = 2 次 offset 0 请求
  assert.equal(api.calls.filter((c) => c.offset === 0).length, 2);
});

test('downloadDocBlob 重试耗尽抛原错误', async () => {
  const api = {
    async downloadChunk() { throw new Error('persistent fail'); },
  };
  await assert.rejects(() => downloadDocBlob('p', api, 1), /persistent fail/);
});
