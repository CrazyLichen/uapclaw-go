// kbSettingsPresentation.test.mjs 知识库设置弹窗纯逻辑（分块参数提取/回写/校验/重解析提示判定）
import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_CHUNKER, extractChunker, buildKBConfigJSON, validateBasic, validateChunker, needsReparseHint,
} from '../node_modules/.cache/kb-settings-presentation/kbSettingsPresentation.mjs';

const CFG = JSON.stringify({ embedding: { model: 'm1' }, chunker: { type: 'char', chunk_size: 500, chunk_overlap: 50 }, retrieval: { top_k: 5 } });

test('extractChunker 从 config_json 提取分块参数，缺省回退 char/500/50', () => {
  assert.deepEqual(extractChunker(CFG), { type: 'char', chunk_size: 500, chunk_overlap: 50 });
  assert.deepEqual(extractChunker('{}'), { type: 'char', chunk_size: 500, chunk_overlap: 50 });
  assert.deepEqual(extractChunker('not-json'), { type: 'char', chunk_size: 500, chunk_overlap: 50 });
  assert.deepEqual(extractChunker(JSON.stringify({ chunker: { type: 'token', chunk_size: 800, chunk_overlap: 100 } })), { type: 'token', chunk_size: 800, chunk_overlap: 100 });
  assert.deepEqual(DEFAULT_CHUNKER, { type: 'char', chunk_size: 500, chunk_overlap: 50 });
});

test('buildKBConfigJSON 只替换 chunker 段其余原样保留，坏 JSON 抛 CONFIG_INVALID', () => {
  const out = JSON.parse(buildKBConfigJSON(CFG, { type: 'token', chunk_size: 800, chunk_overlap: 100 }));
  assert.equal(out.embedding.model, 'm1');
  assert.equal(out.retrieval.top_k, 5);
  assert.deepEqual(out.chunker, { type: 'token', chunk_size: 800, chunk_overlap: 100 });
  assert.throws(() => buildKBConfigJSON('not-json', { type: 'char', chunk_size: 1, chunk_overlap: 0 }), /CONFIG_INVALID/);
  assert.throws(() => buildKBConfigJSON('[1,2]', { type: 'char', chunk_size: 1, chunk_overlap: 0 }), /CONFIG_INVALID/);
});

test('validateBasic 名称必填、folder_path 允许空但禁首尾/连续斜杠', () => {
  assert.equal(validateBasic({ name: '  ', folder_path: '' }), 'NAME_REQUIRED');
  assert.equal(validateBasic({ name: 'ok', folder_path: 'a//b' }), 'FOLDER_INVALID');
  assert.equal(validateBasic({ name: 'ok', folder_path: '/a' }), 'FOLDER_INVALID');
  assert.equal(validateBasic({ name: 'ok', folder_path: 'a/' }), 'FOLDER_INVALID');
  assert.equal(validateBasic({ name: 'ok', folder_path: 'a/b' }), '');
  assert.equal(validateBasic({ name: 'ok', folder_path: '' }), '');
});

test('validateChunker 尺寸正整数 overlap 非负且小于 size', () => {
  assert.equal(validateChunker({ type: 'char', chunk_size: 0, chunk_overlap: 0 }), 'SIZE_INVALID');
  assert.equal(validateChunker({ type: 'char', chunk_size: 1.5, chunk_overlap: 0 }), 'SIZE_INVALID');
  assert.equal(validateChunker({ type: 'char', chunk_size: 500, chunk_overlap: -1 }), 'OVERLAP_INVALID');
  assert.equal(validateChunker({ type: 'char', chunk_size: 500, chunk_overlap: 500 }), 'OVERLAP_INVALID');
  assert.equal(validateChunker({ type: 'char', chunk_size: 500, chunk_overlap: 50 }), '');
});

test('needsReparseHint 分块参数任一变更即需全库重解析提示', () => {
  assert.equal(needsReparseHint({ type: 'char', chunk_size: 500, chunk_overlap: 50 }, { type: 'char', chunk_size: 500, chunk_overlap: 50 }), false);
  assert.equal(needsReparseHint({ type: 'char', chunk_size: 500, chunk_overlap: 50 }, { type: 'char', chunk_size: 600, chunk_overlap: 50 }), true);
  assert.equal(needsReparseHint({ type: 'char', chunk_size: 500, chunk_overlap: 50 }, { type: 'token', chunk_size: 500, chunk_overlap: 50 }), true);
  assert.equal(needsReparseHint({ type: 'char', chunk_size: 500, chunk_overlap: 50 }, { type: 'char', chunk_size: 500, chunk_overlap: 60 }), true);
});
