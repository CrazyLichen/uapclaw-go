import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  filterKnowledgeList, filterKnowledgeByType, sortKnowledgeList, searchKnowledgeList,
  buildKBConfigJSON, validateWizardStep,
} from '../node_modules/.cache/knowledge-presentation/knowledgePresentation.mjs';

const FIXTURES = [
  { id: 'a', name: '产品资料', description: 'AI 生成的描述', type: 'document', pinned: true,  created_at: 100, updated_at: 900 },
  { id: 'b', name: '论文库',   description: '',               type: 'graph',    pinned: false, created_at: 200, updated_at: 800 },
  { id: 'c', name: '临时库',   description: '备注',            type: 'document', pinned: false, created_at: 300, updated_at: 1000 },
];

test('filterKnowledgeList 两视图（30.9c 反馈①：置顶视图移除）', () => {
  assert.deepEqual(filterKnowledgeList(FIXTURES, 'all').map(k => k.id), ['a', 'b', 'c']);
  assert.deepEqual(filterKnowledgeList(FIXTURES, 'recent').map(k => k.id), ['a', 'c', 'b'], 'recent=按更新时间取前 10（pinned 的 a 恒置顶）');
});

test('filterKnowledgeByType 库类型筛选', () => {
  assert.deepEqual(filterKnowledgeByType(FIXTURES, 'all').length, 3);
  assert.deepEqual(filterKnowledgeByType(FIXTURES, 'document').map(k => k.id), ['a', 'c']);
  assert.deepEqual(filterKnowledgeByType(FIXTURES, 'graph').map(k => k.id), ['b']);
});

test('sortKnowledgeList 三种排序（pinned 置顶；不改变入参）', () => {
  const byUpdated = sortKnowledgeList(FIXTURES, 'updated_at');
  assert.deepEqual(byUpdated.map(k => k.id), ['a', 'c', 'b'], 'pinned 的 a 恒置顶，其余按更新时间倒序');
  const byCreated = sortKnowledgeList(FIXTURES, 'created_at');
  assert.deepEqual(byCreated.map(k => k.id), ['a', 'c', 'b']);
  // name 排序用 ASCII fixture（localeCompare 中文序随 ICU 环境变化，断言不锚定）
  const ascii = [
    { id: 'n2', name: 'banana', description: '', type: 'document', pinned: false, created_at: 1, updated_at: 1 },
    { id: 'n1', name: 'Apple', description: '', type: 'document', pinned: true,  created_at: 1, updated_at: 1 },
    { id: 'n3', name: 'cherry', description: '', type: 'document', pinned: false, created_at: 1, updated_at: 1 },
  ];
  assert.deepEqual(sortKnowledgeList(ascii, 'name').map(k => k.id), ['n1', 'n2', 'n3'], 'pinned 的 n1 置顶');
  assert.equal(FIXTURES[0].id, 'a', '入参数组不得被原地排序');
});

test('searchKnowledgeList 按 name/description 不区分大小写过滤', () => {
  assert.deepEqual(searchKnowledgeList(FIXTURES, '论文').map(k => k.id), ['b']);
  assert.deepEqual(searchKnowledgeList(FIXTURES, 'AI').map(k => k.id), ['a']);
  assert.equal(searchKnowledgeList(FIXTURES, '  ').length, 3, '空白搜索词返回全量');
});

test('buildKBConfigJSON 组装 config_json（第②③步配置 → KBConfig 契约）', () => {
  const json = buildKBConfigJSON({
    embedding: { provider: 'openai', model_name: 'bge-large', base_url: 'http://e', api_key: 'k' },
    chunker: { type: 'char', chunk_size: 500, chunk_overlap: 50 },
    retrieval: { top_k: 5, score_threshold: 0.3, index_type: 'vector', use_generated_questions: true },
    enhance: { model: 'glm-4.5-flash', question_count: 3, enabled: true },
  });
  const parsed = JSON.parse(json);
  assert.equal(parsed.chunker.chunk_size, 500);
  assert.equal(parsed.retrieval.top_k, 5);
  assert.equal(parsed.embedding.model_name, 'bge-large');
  assert.equal(parsed.enhance.enabled, true);
});

test('validateWizardStep 三步校验', () => {
  assert.deepEqual(validateWizardStep(1, { name: '', kb_type: 'document' }), ['name_required']);
  assert.deepEqual(validateWizardStep(1, { name: 'X', kb_type: '' }), ['kb_type_required']);
  assert.deepEqual(validateWizardStep(2, { chunker: { chunk_size: 0, chunk_overlap: 0 } }), ['chunk_size_positive']);
  assert.deepEqual(validateWizardStep(2, { chunker: { chunk_size: 500, chunk_overlap: 600 } }), ['overlap_le_size']);
  assert.deepEqual(validateWizardStep(3, { retrieval: { top_k: 0 } }), ['top_k_positive']);
  assert.deepEqual(validateWizardStep(3, { retrieval: { top_k: 5 } }), []);
});
