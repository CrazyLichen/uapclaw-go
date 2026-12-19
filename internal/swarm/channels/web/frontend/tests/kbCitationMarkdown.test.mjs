import assert from 'node:assert/strict';
import test from 'node:test';

import {
  KB_CITE_SCHEME,
  parseKbCiteHref,
  preprocessKbCitationTags,
  stripIncompleteCitationTag,
} from '../node_modules/.cache/kb-citation/citationMarkdown.mjs';

// stripIncompleteCitationTag（WK citationMarkdown.ts:13-31 逐字语义）
test('stripIncompleteCitationTag hides partial kb tag tail', () => {
  assert.equal(stripIncompleteCitationTag('见 <kb doc="A" chunk'), '见 ');
  assert.equal(stripIncompleteCitationTag('见 <k'), '见 ');
  assert.equal(stripIncompleteCitationTag('见 <kb doc="A" chunk_id="c1" /> 后文'), '见 <kb doc="A" chunk_id="c1" /> 后文');
  assert.equal(stripIncompleteCitationTag('a < b 比较'), 'a < b 比较'); // 非 tag 前缀不剥
});

// preprocessKbCitationTags：<kb/> → kb-cite:// markdown 链接（WK <kb> 分支对齐）
test('preprocessKbCitationTags converts kb tag to kb-cite link', () => {
  const got = preprocessKbCitationTags('来源 <kb doc="ESA9100手册" chunk_id="ck-1" kb_id="kb1" /> 补充');
  assert.ok(got.includes(`${KB_CITE_SCHEME}ck-1`), got);
  assert.ok(got.includes('doc=ESA9100%E6%89%8B%E5%86%8C'), got); // doc encodeURIComponent
  assert.ok(got.includes('[ESA9100手册]('), got);
});

test('preprocessKbCitationTags drops tag without doc or chunk_id', () => {
  assert.equal(preprocessKbCitationTags('<kb chunk_id="c1" />'), '');
  assert.equal(preprocessKbCitationTags('<kb doc="A" />'), '');
});

// parseKbCiteHref：链接回解（SearchTestPanel 溯源跳转消费）
test('parseKbCiteHref round-trips chunk id and attrs', () => {
  const parsed = parseKbCiteHref(`${KB_CITE_SCHEME}ck-1?kb_id=kb1&doc=A`);
  assert.deepEqual(parsed, { chunkId: 'ck-1', kbId: 'kb1', doc: 'A' });
  assert.equal(parseKbCiteHref('https://example.com'), undefined);
});
