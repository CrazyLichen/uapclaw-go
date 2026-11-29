import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createKBAdminApi } from '../node_modules/.cache/kb-admin-api/kbAdminApi.mjs';

function fakeClient(calls) {
  return {
    async request(method, params) {
      calls.push({ method, params: params ?? {} });
      return canned[method] ?? {};
    },
  };
}
const canned = {
  'kb.kb.list': { kbs: [{ id: 'a', name: 'A', description: '', type: 'document', config_json: '{}', folder_path: '', pinned: false, created_at: 1, updated_at: 2 }] },
  'kb.kb.statistics': { statistics: [{ kb_id: 'a', doc_count: 1, chunk_count: 2 }] },
  'kb.kb.create': { kb: { id: 'new' } },
  'kb.kb.pin': { kb: { id: 'a', pinned: true } },
  'kb.kb.get': { kb: { id: 'a' } },
  'kb.chunker.preview': { chunks: [{ id: 'c1', text: 'abc' }] },
};

test('方法名与参数组装逐一断言', async () => {
  const calls = [];
  const api = createKBAdminApi(fakeClient(calls));
  await api.listKBs();
  await api.getStatistics();
  await api.createKB({ id: '', name: 'N', kbType: 'document', configJson: '{}', folderPath: '' });
  await api.pinKB('a', true);
  await api.previewChunks('示例文本', { type: 'char', chunk_size: 500, chunk_overlap: 50 });
  assert.deepEqual(calls, [
    { method: 'kb.kb.list', params: {} },
    { method: 'kb.kb.statistics', params: {} },
    { method: 'kb.kb.create', params: { id: '', name: 'N', type: 'document', config_json: '{}', folder_path: '' } },
    { method: 'kb.kb.pin', params: { id: 'a', pinned: true } },
    { method: 'kb.chunker.preview', params: { text: '示例文本', chunker_type: 'char', chunk_size: 500, chunk_overlap: 50 } },
  ]);
});

test('listKBs 返回 KB 数组、getStatistics 返回统计数组', async () => {
  const api = createKBAdminApi(fakeClient([]));
  const kbs = await api.listKBs();
  assert.equal(kbs.length, 1);
  assert.equal(kbs[0].id, 'a');
  const stats = await api.getStatistics();
  assert.equal(stats[0].doc_count, 1);
});
