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

// ─────────────────────────── 30.8 T2：doc/task/chunk/search/upload/download 全方法 ───────────────────────────

const canned308 = {
  'kb.doc.list': { docs: [{ id: 'd1', kb_id: 'k1', file_name: 'a.pdf', parse_status: 'completed' }] },
  'kb.doc.get': { doc: { id: 'd1', summary_state: 'succeeded' } },
  'kb.doc.reparse': { task: { id: 't1', doc_id: 'd1', status: 'pending' } },
  'kb.doc.cancel_parse': { cancelled: true },
  'kb.doc.delete': { deleted: true },
  'kb.doc.batch_delete': { results: [{ id: 'd1', ok: true }] },
  'kb.doc.upload': { upload: { upload_id: 'u1' } },
  'kb.file.upload_chunk': {},
  'kb.file.upload_complete': { file: { upload_id: 'u1', final_path: 'p', file_hash: 'h', file_name: 'a.pdf', size: 3 } },
  'kb.doc.cancel_upload': { cancelled: true },
  'kb.doc.download': { data_base64: 'AAAA', eof: true, offset: 0 },
  'kb.task.progress': { tasks: [{ id: 't1', status: 'completed' }] },
  'kb.search.stream': { search_id: 'sid-1' },
  'kb.chunk.list': { chunks: [{ id: 'c1', doc_id: 'd1', kb_id: 'k1', text: '正文', revision: 1, enabled: true, locators_json: '[]' }], total: 1 },
  'kb.chunk.update': { chunk: { id: 'c1', revision: 2 } },
  'kb.chunk.revisions': { revisions: [{ id: 'r1', chunk_id: 'c1', revision: 1, content_json: '{"text":"旧"}' }] },
  'kb.chunk.revert': { chunk: { id: 'c1', revision: 3 } },
  'kb.chunk.delete': { deleted: true },
  'kb.chunk.list_questions': { questions: [{ question: 'Q' }] },
};

function fakeClient308(calls) {
  return {
    async request(method, params) {
      calls.push({ method, params: params ?? {} });
      return canned308[method] ?? {};
    },
    on(event, handler) {
      calls.push({ event, handler: typeof handler });
      return () => undefined;
    },
  };
}

test('30.8 doc/task/upload/download/search 方法名与参数组装逐一断言', async () => {
  const calls = [];
  const api = createKBAdminApi(fakeClient308(calls));
  await api.listDocs('k1', '');
  await api.getDoc('d1');
  await api.reparseDoc('d1');
  await api.cancelParse('t1');
  await api.deleteDoc('d1');
  await api.batchDeleteDocs(['d1']);
  await api.initUpload({ kb_id: 'k1', file_name: 'a.pdf', size: 3, file_hash: 'h' });
  await api.uploadChunk({ upload_id: 'u', target_rel_path: 'kb_uploads/u/a.pdf', resolved_path: 'rp', data: 'AA==' });
  await api.completeUpload('u');
  await api.cancelUpload('u');
  await api.downloadChunk({ path: 'p', offset: 0, limit: 100 });
  await api.taskProgress({ task_ids: ['t1'], kb_id: 'k1' });
  await api.searchStream({ kb_id: 'k1', query: 'q', top_k: 5 }, () => {});
  assert.deepEqual(calls, [
    { method: 'kb.doc.list', params: { kb_id: 'k1', status: '' } },
    { method: 'kb.doc.get', params: { id: 'd1' } },
    { method: 'kb.doc.reparse', params: { doc_id: 'd1' } },
    { method: 'kb.doc.cancel_parse', params: { task_id: 't1' } },
    { method: 'kb.doc.delete', params: { id: 'd1' } },
    { method: 'kb.doc.batch_delete', params: { ids: ['d1'] } },
    { method: 'kb.doc.upload', params: { kb_id: 'k1', file_name: 'a.pdf', size: 3, file_hash: 'h' } },
    { method: 'kb.file.upload_chunk', params: { upload_id: 'u', target_rel_path: 'kb_uploads/u/a.pdf', resolved_path: 'rp', data: 'AA==' } },
    { method: 'kb.file.upload_complete', params: { upload_id: 'u' } },
    { method: 'kb.doc.cancel_upload', params: { upload_id: 'u' } },
    { method: 'kb.doc.download', params: { path: 'p', offset: 0, limit: 100 } },
    { method: 'kb.task.progress', params: { task_ids: ['t1'], kb_id: 'k1' } },
    { method: 'kb.search.stream', params: { kb_id: 'k1', query: 'q', top_k: 5 } },
    { event: 'kb.search.event', handler: 'function' },
  ]);
  assert.equal((await api.listDocs('k1'))[0].id, 'd1');
  assert.equal((await api.batchDeleteDocs(['d1']))[0].ok, true);
  assert.equal((await api.completeUpload('u')).final_path, 'p');
  assert.equal((await api.downloadChunk({ path: 'p', offset: 0, limit: 100 })).eof, true);
  assert.equal((await api.taskProgress({ task_ids: [], kb_id: 'k1' }))[0].status, 'completed');
});

test('30.8 chunk 族方法名与参数组装逐一断言（getChunk 用 list 过滤）', async () => {
  const calls = [];
  const api = createKBAdminApi(fakeClient308(calls));
  await api.listChunks({ kb_id: 'k1', doc_id: 'd1', offset: 0, limit: 20 });
  const chunk = await api.getChunk('k1', 'd1', 'c1');
  await api.updateChunk({ chunk_id: 'c1', kb_id: 'k1', text: '新文', revision: 1 });
  await api.toggleChunk('k1', 'c1', false, 2);
  await api.listRevisions('c1', 20);
  await api.revertChunk('c1', 3);
  await api.deleteChunk('c1');
  await api.listQuestions('c1');
  assert.deepEqual(calls, [
    { method: 'kb.chunk.list', params: { kb_id: 'k1', doc_id: 'd1', offset: 0, limit: 20 } },
    // getChunk：list 全量后按 id 过滤（后端无 kb.chunk.get 端点，零改动）
    { method: 'kb.chunk.list', params: { kb_id: 'k1', doc_id: 'd1', offset: 0, limit: 9007199254740991 } },
    { method: 'kb.chunk.update', params: { chunk_id: 'c1', kb_id: 'k1', text: '新文', revision: 1 } },
    // toggleChunk：enabled 显式传值走 update（不重嵌）
    { method: 'kb.chunk.update', params: { chunk_id: 'c1', kb_id: 'k1', text: '', revision: 2, enabled: false } },
    { method: 'kb.chunk.revisions', params: { chunk_id: 'c1', limit: 20 } },
    { method: 'kb.chunk.revert', params: { chunk_id: 'c1', target_revision: 3 } },
    { method: 'kb.chunk.delete', params: { chunk_id: 'c1' } },
    { method: 'kb.chunk.list_questions', params: { chunk_id: 'c1' } },
  ]);
  assert.equal(chunk.text, '正文');
  assert.equal((await api.listRevisions('c1'))[0].revision, 1);
  assert.equal((await api.listQuestions('c1'))[0].question, 'Q');
});

// ─────────────────────────── 30.9a：附录 A 登记档 11 方法 ───────────────────────────

const canned309a = {
  'kb.kb.update': { kb: { id: 'a', name: 'n2' } },
  'kb.kb.delete': { deleted: true },
  'kb.kb.move': { kb: { id: 'a', folder_path: 'a/b' } },
  'kb.kb.set_config': { kb: { id: 'a' }, results: [{ doc_id: 'd1', ok: true }] },
  'kb.kb.generate_profile': { kb: { id: 'a', description: 'AI 画像' } },
  'kb.doc.update': { doc: { id: 'd1', file_name: 'new.md' } },
  'kb.doc.import_manual': { task: { id: 't1' }, doc: { id: 'd2', file_name: '手写.md' } },
  'kb.doc.import_url': { task: { id: 't2' }, doc: { id: 'd3', file_name: 'page.html' } },
  'kb.doc.regenerate_summary': { doc: { id: 'd1', summary: '新摘要' } },
  'kb.chunk.generate_questions': { chunk: { id: 'c1', revision: 2 } },
};

function fakeClient309a(calls) {
  return {
    async request(method, params) {
      calls.push({ method, params: params ?? {} });
      return canned309a[method] ?? {};
    },
  };
}

test('30.9a 登记档 11 方法名与参数组装逐一断言（对齐 handle_kb.go 各分支入参）', async () => {
  const calls = [];
  const api = createKBAdminApi(fakeClient309a(calls));
  const kbFull = { id: 'a', name: 'n2', description: 'd', type: 'document', config_json: '{}', folder_path: '', pinned: false, created_at: 1, updated_at: 2 };
  await api.updateKB(kbFull);
  await api.deleteKB('a');
  await api.moveKB('a', 'a/b');
  await api.setKBConfig('a', '{"chunker":{}}');
  await api.generateKBProfile('a');
  await api.updateDoc({ id: 'd1', file_name: 'new.md', folder_path: '' });
  await api.importManual({ kb_id: 'k1', file_name: '手写.md', content: '# hi' });
  await api.importUrl({ kb_id: 'k1', url: 'https://example.com' });
  await api.regenerateSummary('d1');
  await api.generateQuestions('c1');
  assert.deepEqual(calls, [
    // kb.kb.update：后端 parseParams 直收 KBInfo 全量结构（handle_kb.go:195）
    { method: 'kb.kb.update', params: kbFull },
    { method: 'kb.kb.delete', params: { id: 'a' } },
    // kb.kb.move：folder_path 归类（非 WeKnora 跨库移动）
    { method: 'kb.kb.move', params: { id: 'a', folder_path: 'a/b' } },
    // kb.kb.set_config：全库重解析编排（服务端自动登记推送渠道）
    { method: 'kb.kb.set_config', params: { id: 'a', config_json: '{"chunker":{}}' } },
    { method: 'kb.kb.generate_profile', params: { id: 'a' } },
    { method: 'kb.doc.update', params: { id: 'd1', file_name: 'new.md', folder_path: '' } },
    { method: 'kb.doc.import_manual', params: { kb_id: 'k1', file_name: '手写.md', content: '# hi' } },
    { method: 'kb.doc.import_url', params: { kb_id: 'k1', url: 'https://example.com' } },
    { method: 'kb.doc.regenerate_summary', params: { id: 'd1' } },
    { method: 'kb.chunk.generate_questions', params: { chunk_id: 'c1' } },
  ]);
  assert.equal((await api.updateKB(kbFull)).name, 'n2');
  assert.equal((await api.moveKB('a', 'a/b')).folder_path, 'a/b');
  assert.equal((await api.setKBConfig('a', '{}')).results[0].ok, true);
  assert.equal(typeof (await api.generateKBProfile('a')).description, 'string');
  assert.equal((await api.importManual({ kb_id: 'k1', file_name: 'x.md', content: 'c' })).task.id, 't1');
  assert.equal((await api.importUrl({ kb_id: 'k1', url: 'https://e.com' })).doc.file_name, 'page.html');
  assert.equal((await api.regenerateSummary('d1')).summary, '新摘要');
  assert.equal((await api.generateQuestions('c1')).revision, 2);
});
