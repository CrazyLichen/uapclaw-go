// textDecode.test.mjs 文本解码兜底测试（对齐 WeKnora decodeCSVBlob/isValidUTF8 口径）：
// BOM → 严格 UTF-8 → GBK 回落（Windows ANSI 中文文本不再乱码）。
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { decodeTextBytes, isValidUTF8 } from '../node_modules/.cache/text-decode/textDecode.mjs';

test('isValidUTF8 拒绝非法字节（GBK 序列非合法 UTF-8，对齐 WK filePreview.test）', () => {
  // GBK for "蜡,1"
  const gbk = new Uint8Array([0xc0, 0xaf, 0x2c, 0x31]);
  assert.equal(isValidUTF8(gbk), false);
  assert.equal(new TextDecoder('gbk').decode(gbk), '蜡,1');
  assert.equal(isValidUTF8(new TextEncoder().encode('蜡,1')), true);
});

test('decodeTextBytes：UTF-8 原样 / GBK 回落 / BOM 剥离', () => {
  assert.equal(decodeTextBytes(new TextEncoder().encode('# 标题\n正文')), '# 标题\n正文');
  const gbk = new Uint8Array([0xc0, 0xaf, 0x2c, 0x31]);
  assert.equal(decodeTextBytes(gbk), '蜡,1');
  const bom = new Uint8Array([0xef, 0xbb, 0xbf, ...new TextEncoder().encode('中文')]);
  assert.equal(decodeTextBytes(bom), '中文');
});
