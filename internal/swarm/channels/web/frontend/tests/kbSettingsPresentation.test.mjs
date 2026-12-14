// kbSettingsPresentation.test.mjs 知识库设置弹窗纯逻辑（分块参数提取/回写/校验/重解析提示判定；
// 31.5w 增父子分块三字段用例）
import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_CHUNKER, extractChunker, buildKBConfigJSON, validateBasic, validateChunker, needsReparseHint,
  uploadChunkerPrefill,
} from '../node_modules/.cache/kb-settings-presentation/kbSettingsPresentation.mjs';

const CFG = JSON.stringify({ embedding: { model: 'm1' }, chunker: { type: 'char', chunk_size: 500, chunk_overlap: 50 }, retrieval: { top_k: 5 } });

test('extractChunker 从 config_json 提取分块参数，缺省回退默认值（31.5w 含父子字段）', () => {
  assert.deepEqual(extractChunker(CFG), { type: 'char', chunk_size: 500, chunk_overlap: 50, enable_parent_child: false, parent_chunk_size: 4096 });
  assert.deepEqual(extractChunker('{}'), { type: 'auto', chunk_size: 512, chunk_overlap: 80, enable_parent_child: false, parent_chunk_size: 4096 });
  assert.deepEqual(extractChunker('not-json'), { type: 'auto', chunk_size: 512, chunk_overlap: 80, enable_parent_child: false, parent_chunk_size: 4096 });
  assert.deepEqual(extractChunker(JSON.stringify({ chunker: { type: 'token', chunk_size: 800, chunk_overlap: 100 } })), { type: 'token', chunk_size: 800, chunk_overlap: 100, enable_parent_child: false, parent_chunk_size: 4096 });
  assert.deepEqual(DEFAULT_CHUNKER, { type: 'auto', chunk_size: 512, chunk_overlap: 80, enable_parent_child: false, parent_chunk_size: 4096 });
  // 父子字段显式配置透传
  assert.deepEqual(
    extractChunker(JSON.stringify({ chunker: { type: 'text', chunk_size: 512, chunk_overlap: 50, enable_parent_child: true, parent_chunk_size: 8192 } })),
    { type: 'text', chunk_size: 512, chunk_overlap: 50, enable_parent_child: true, parent_chunk_size: 8192 },
  );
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

test('validateChunker 父子开启时父块尺寸须正整数且 ≥ chunk_size（31.5w）', () => {
  assert.equal(validateChunker({ type: 'text', chunk_size: 512, chunk_overlap: 50, enable_parent_child: true, parent_chunk_size: 4096 }), '');
  assert.equal(validateChunker({ type: 'text', chunk_size: 512, chunk_overlap: 50, enable_parent_child: true, parent_chunk_size: 0 }), 'PARENT_SIZE_INVALID');
  assert.equal(validateChunker({ type: 'text', chunk_size: 512, chunk_overlap: 50, enable_parent_child: true, parent_chunk_size: 256 }), 'PARENT_SIZE_INVALID');
  // 关闭时父块尺寸不参与校验
  assert.equal(validateChunker({ type: 'text', chunk_size: 512, chunk_overlap: 50, enable_parent_child: false }), '');
});

test('needsReparseHint 分块参数任一变更即需全库重解析提示（31.5w 含父子字段）', () => {
  const base = { type: 'char', chunk_size: 500, chunk_overlap: 50, enable_parent_child: false, parent_chunk_size: 4096 };
  assert.equal(needsReparseHint(base, { ...base }), false);
  assert.equal(needsReparseHint(base, { ...base, chunk_size: 600 }), true);
  assert.equal(needsReparseHint(base, { ...base, type: 'token' }), true);
  assert.equal(needsReparseHint(base, { ...base, chunk_overlap: 60 }), true);
  assert.equal(needsReparseHint(base, { ...base, enable_parent_child: true }), true);
  assert.equal(needsReparseHint(base, { ...base, enable_parent_child: true, parent_chunk_size: 8192 }), true);
  assert.equal(needsReparseHint(base, { ...base, parent_chunk_size: 8192 }), true);
});

test('uploadChunkerPrefill 上传弹窗库级预填：出厂父子配置整段带入，旧值 text 归一 legacy', () => {
  // 出厂系统库配置（auto/500/50 + 父子开 + parent 4096）应整段预填——此前
  // chunker 段漏回显，上传默认 512/80/父子关整段覆盖库级配置（2026-12-14 真实
  // docx 排查确认的检索丢父块根因）
  assert.deepEqual(
    uploadChunkerPrefill(JSON.stringify({ chunker: { type: 'auto', chunk_size: 500, chunk_overlap: 50, enable_parent_child: true, parent_chunk_size: 4096 } })),
    { strategy: 'auto', chunkSize: 500, chunkOverlap: 50, parentChild: true, parentChunkSize: 4096 },
  );
  // 存量旧值 text 不在合法集 → 归一 legacy（下拉可匹配，提交经后端 WeknoraStrategy 兼容）
  assert.deepEqual(
    uploadChunkerPrefill(JSON.stringify({ chunker: { type: 'text', chunk_size: 500, chunk_overlap: 50 } })),
    { strategy: 'legacy', chunkSize: 500, chunkOverlap: 50, parentChild: false, parentChunkSize: 4096 },
  );
  // 空配置回退 DEFAULT_CHUNKER（预填后表单仍等于上传默认，行为不回归）
  assert.deepEqual(
    uploadChunkerPrefill('{}'),
    { strategy: 'auto', chunkSize: 512, chunkOverlap: 80, parentChild: false, parentChunkSize: 4096 },
  );
});
