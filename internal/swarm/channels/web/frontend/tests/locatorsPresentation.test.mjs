import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  parseLocators, describeLocator, describeLocators, pdfPageOf, pdfBBoxesOf, toViewportRect,
} from '../node_modules/.cache/locators-presentation/locatorsPresentation.mjs';

test('parseLocators 容错解析（空/坏 JSON/非数组）', () => {
  assert.deepEqual(parseLocators(''), []);
  assert.deepEqual(parseLocators(undefined), []);
  assert.deepEqual(parseLocators('not-json'), []);
  assert.deepEqual(parseLocators('{"a":1}'), []);
  const locs = parseLocators('[{"type":"text","page_no":2,"line_bboxes":[[1,2,3,4]]}]');
  assert.equal(locs.length, 1);
  assert.equal(locs[0].page_no, 2);
});

test('describeLocator 三类定位描述（pdf 页 / docx 段 / txt 区间）', () => {
  assert.equal(describeLocator({ type: 'text', page_no: 3 }), '第 3 页');
  assert.equal(describeLocator({ type: 'paragraph', paragraph: 7 }), '第 7 段');
  assert.equal(describeLocator({ type: 'char_range', char_start: 10, char_end: 20 }), '字符 [10, 20)');
  assert.equal(describeLocator({ type: 'text' }), '');
});

test('describeLocators 去重聚合', () => {
  const locs = [
    { type: 'text', page_no: 3 },
    { type: 'text', page_no: 3 },
    { type: 'paragraph', paragraph: 7 },
    { type: 'text' },
  ];
  assert.equal(describeLocators(locs), '第 3 页、第 7 段');
  assert.equal(describeLocators([{ type: 'text' }]), '');
});

test('pdfPageOf/pdfBBoxesOf 提取 pdf 锚数据', () => {
  const locs = [
    { type: 'text', page_no: 2, line_bboxes: [[1, 2, 3, 4]] },
    { type: 'image', page_no: 2, line_bboxes: [[5, 6, 7, 8]] },
    { type: 'char_range', char_start: 0, char_end: 9 },
  ];
  assert.equal(pdfPageOf(locs), 2);
  assert.deepEqual(pdfBBoxesOf(locs), [[1, 2, 3, 4], [5, 6, 7, 8]]);
  assert.equal(pdfPageOf([{ type: 'char_range', char_start: 0 }]), 0);
});

test('toViewportRect viewport 转换 + 规整化（倒序矩形也得到正宽高）', () => {
  // 1:1 viewport，PDF points 直映像素
  const viewport = { convertToViewportRectangle: (rect) => rect.map((v) => v * 2) };
  const r = toViewportRect([10, 20, 30, 40], viewport);
  assert.deepEqual(r, { left: 20, top: 40, width: 40, height: 40 });
  // y 翻转型 viewport（viewport[3] - y * scale）产生倒序 → 规整化
  const flipped = { convertToViewportRectangle: ([x0, y0, x1, y1]) => [x0, 100 - y0 * 2, x1, 100 - y1 * 2] };
  const r2 = toViewportRect([10, 20, 30, 40], flipped);
  assert.equal(r2.top, 20);
  assert.equal(r2.height, 40);
});
