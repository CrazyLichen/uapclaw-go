import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  parseStages, stageElapsed, docStage, isStalled, filterDocs, groupDocsByFolder, activeTasksOf,
} from '../node_modules/.cache/doc-list-presentation/docListPresentation.mjs';

const doc = (over) => ({
  id: 'd1', kb_id: 'k1', file_name: 'a.pdf', folder_path: '',
  parse_status: 'completed', stages_json: '', last_activity_at: 0,
  stall_state: 'normal', error_msg: '', retry_count: 0, summary: '',
  tags_json: '[]', summary_state: 'none', tags_state: 'none', questions_state: 'none',
  meta_json: '', content_hash: '', created_at: 1, updated_at: 1, ...over,
});

test('parseStages 容错解析 stages_json（空/坏 JSON 返回空数组）', () => {
  assert.deepEqual(parseStages(''), []);
  assert.deepEqual(parseStages(undefined), []);
  assert.deepEqual(parseStages('not-json'), []);
  const stages = parseStages('{"parsing":{"started_at":100,"finished_at":120},"chunking":{"started_at":121}}');
  assert.equal(stages.length, 2);
  assert.equal(stages[0].stage, 'parsing');
  assert.equal(stages[1].error, '');
});

test('stageElapsed 未结束/倒序返回 0，正常返回毫秒', () => {
  assert.equal(stageElapsed({ stage: 'parsing', started_at: 100, finished_at: 0, error: '' }), 0);
  assert.equal(stageElapsed({ stage: 'parsing', started_at: 120, finished_at: 100, error: '' }), 0);
  assert.equal(stageElapsed({ stage: 'parsing', started_at: 100, finished_at: 125, error: '' }), 25000);
});

test('docStage 取最后活动阶段；isStalled 判停滞', () => {
  const d = doc({ stages_json: '{"parsing":{"started_at":100},"chunking":{"started_at":200}}' });
  assert.equal(docStage(d), 'chunking');
  assert.equal(docStage(doc({ stages_json: '' }), ), '');
  assert.equal(isStalled(doc()), false);
  assert.equal(isStalled(doc({ stall_state: 'stalled' })), true);
});

test('filterDocs 状态×阶段双维过滤', () => {
  const docs = [
    doc({ id: 'd1', parse_status: 'completed', stages_json: '{"parsing":{"started_at":1}}' }),
    doc({ id: 'd2', parse_status: 'failed', stages_json: '{"parsing":{"started_at":1}}' }),
    doc({ id: 'd3', parse_status: 'pending', stages_json: '' }),
    doc({ id: 'd4', parse_status: 'completed', stages_json: '{"parsing":{"started_at":1},"chunking":{"started_at":2}}' }),
  ];
  assert.equal(filterDocs(docs, '', '').length, 4);
  assert.deepEqual(filterDocs(docs, 'failed', '').map((d) => d.id), ['d2']);
  assert.deepEqual(filterDocs(docs, '', 'parsing').map((d) => d.id), ['d1', 'd2']);
  assert.deepEqual(filterDocs(docs, '', 'chunking').map((d) => d.id), ['d4']);
  assert.deepEqual(filterDocs(docs, 'failed', 'parsing').map((d) => d.id), ['d2']);
  assert.deepEqual(filterDocs(docs, 'failed', 'chunking'), []);
});

test('groupDocsByFolder 按文件夹分组（空路径归根目录组）', () => {
  const docs = [
    doc({ id: 'd1', folder_path: 'docs/api' }),
    doc({ id: 'd2', folder_path: '' }),
    doc({ id: 'd3', folder_path: 'docs/api' }),
  ];
  const groups = groupDocsByFolder(docs);
  assert.equal(groups.length, 2);
  assert.equal(groups[0].folder, '');
  assert.equal(groups[0].docs.length, 1);
  assert.equal(groups[1].folder, 'docs/api');
  assert.equal(groups[1].docs.length, 2);
});

test('activeTasksOf 同文档多任务取最新', () => {
  const tasks = [
    { id: 't1', doc_id: 'd1', kb_id: 'k1', status: 'failed', progress: 0, stage_desc: '', cancel_reason: '', created_at: 1 },
    { id: 't2', doc_id: 'd1', kb_id: 'k1', status: 'pending', progress: 0, stage_desc: '', cancel_reason: '', created_at: 2 },
  ];
  const map = activeTasksOf(tasks);
  assert.equal(map.get('d1').id, 't2');
});
