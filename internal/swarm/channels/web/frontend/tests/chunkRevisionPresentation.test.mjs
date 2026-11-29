import { test } from 'node:test';
import assert from 'node:assert/strict';
import { revisionText, diffRevisions, pickDefaultPair } from '../node_modules/.cache/chunk-revision-presentation/chunkRevisionPresentation.mjs';

const rev = (revision, content_json) => ({ id: `r${revision}`, chunk_id: 'c1', revision, content_json, created_at: revision });

test('revisionText 从 content_json 取正文（容错原样）', () => {
  assert.equal(revisionText(rev(1, '{"text":"旧文"}')), '旧文');
  assert.equal(revisionText(rev(1, 'plain')), 'plain');
  assert.equal(revisionText(rev(1, 'not-json')), 'not-json');
});

test('diffRevisions 词级对照（删/增片段标记）', () => {
  const spans = diffRevisions('hello world', 'hello brave world');
  const added = spans.filter((s) => s.added).map((s) => s.value.trim());
  const removed = spans.filter((s) => s.removed).map((s) => s.value.trim());
  assert.deepEqual(added, ['brave']);
  assert.deepEqual(removed, []);
});

test('diffRevisions 删除标记', () => {
  const spans = diffRevisions('a b c', 'a c');
  assert.ok(spans.some((s) => s.removed && s.value.trim() === 'b'));
});

test('pickDefaultPair 取相邻最新两版；不足两版 null', () => {
  assert.equal(pickDefaultPair([rev(1, '{}')]), null);
  const [prev, next] = pickDefaultPair([rev(3, '{}'), rev(1, '{}'), rev(2, '{}')]);
  assert.equal(prev.revision, 2);
  assert.equal(next.revision, 3);
});
