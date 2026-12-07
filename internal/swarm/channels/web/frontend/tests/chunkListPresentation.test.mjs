import { test } from 'node:test';
import assert from 'node:assert/strict';
import { chunkTypes, filterByType, paginate, isRevisionConflict, latestRevisionFromError } from '../node_modules/.cache/chunk-list-presentation/chunkListPresentation.mjs';

const chunk = (id, chunk_type) => ({ id, doc_id: 'd1', kb_id: 'k1', text: 'x', chunk_type, revision: 1, enabled: true, locators_json: '', questions_json: '', content_hash: '' });

test('chunkTypes 提取去重类型（首见序）', () => {
  assert.deepEqual(chunkTypes([chunk('a', 'text'), chunk('b', 'image'), chunk('c', 'text')]), ['text', 'image']);
});

test('filterByType 空串=全部', () => {
  const chunks = [chunk('a', 'text'), chunk('b', 'image')];
  assert.equal(filterByType(chunks, '').length, 2);
  assert.deepEqual(filterByType(chunks, 'image').map((c) => c.id), ['b']);
});

test('paginate 切片与 hasMore', () => {
  const chunks = Array.from({ length: 45 }, (_, i) => chunk(`c${i}`, 'text'));
  const p1 = paginate(chunks, 0);
  assert.equal(p1.items.length, 20);
  assert.equal(p1.hasMore, true);
  const p3 = paginate(chunks, 40);
  assert.equal(p3.items.length, 5);
  assert.equal(p3.hasMore, false);
});

test('isRevisionConflict / latestRevisionFromError', () => {
  assert.equal(isRevisionConflict({ code: 'CHUNK_REVISION_CONFLICT', payload: { latest_revision: 7 } }), true);
  assert.equal(isRevisionConflict({ code: 'KB_NOT_FOUND' }), false);
  assert.equal(isRevisionConflict(undefined), false);
  assert.equal(latestRevisionFromError({ payload: { latest_revision: 7 } }), 7);
  assert.equal(latestRevisionFromError({}), null);
});

test('chunkTypeLabel 全枚举中文标签（未知值原样）', async () => {
  const { chunkTypeLabel } = await import('../node_modules/.cache/chunk-list-presentation/chunkListPresentation.mjs');
  assert.equal(chunkTypeLabel('text'), '文本');
  assert.equal(chunkTypeLabel('parent_text'), '父文本');
  assert.equal(chunkTypeLabel('image_ocr'), '图片 OCR');
  assert.equal(chunkTypeLabel('image_caption'), '图片描述');
  assert.equal(chunkTypeLabel('generated_question'), '生成问题');
  assert.equal(chunkTypeLabel('summary'), '摘要');
  assert.equal(chunkTypeLabel('future_type'), 'future_type');
});
