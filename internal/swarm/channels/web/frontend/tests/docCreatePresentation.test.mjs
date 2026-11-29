// docCreatePresentation.test.mjs 文档「新建」下拉纯逻辑（URL 校验/手动 Markdown 文件名推断/错误映射）
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { validateUrl, manualFileName } from '../node_modules/.cache/doc-create-presentation/docCreatePresentation.mjs';

test('validateUrl 仅接受 http(s) 绝对地址，空值/非法协议/非 URL 报错', () => {
  assert.equal(validateUrl('https://example.com/a'), '');
  assert.equal(validateUrl('http://example.com'), '');
  assert.equal(validateUrl('ftp://x'), 'URL_INVALID');
  assert.equal(validateUrl('example.com'), 'URL_INVALID');
  assert.equal(validateUrl('not a url'), 'URL_INVALID');
  assert.equal(validateUrl('  '), 'URL_REQUIRED');
});

test('manualFileName 标题推断 .md 文件名并清理路径分隔符，空标题回退 manual', () => {
  assert.equal(manualFileName('安装指南'), '安装指南.md');
  assert.equal(manualFileName('a/b\\c'), 'abc.md');
  assert.equal(manualFileName('  '), 'manual.md');
  assert.equal(manualFileName('  笔记  '), '笔记.md');
});
