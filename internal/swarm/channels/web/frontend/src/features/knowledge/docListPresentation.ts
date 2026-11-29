// docListPresentation.ts 知识库详情页文档列表纯逻辑（30.8 spec §3.3）。
// 文件夹分组 / 状态×阶段双维过滤 / 停滞徽标判定 / 时间线解析。
import type { KBDocItem, KBTaskItem } from './api/kbAdminApi';

// DocStatusFilter 状态过滤档位（'' = 全部）
export type DocStatusFilter = '' | 'pending' | 'processing' | 'completed' | 'failed' | 'cancelled';

// DocStageFilter 阶段过滤档位（'' = 全部；阶段取自最新 task 的 stages_json）
export type DocStageFilter = '' | 'parsing' | 'chunking' | 'embedding' | 'extracting';

// ParsedStage stages_json 单阶段（对齐 kbadmin stageRecord json tag）
export interface ParsedStage {
  stage: string;
  started_at: number;
  finished_at: number;
  error: string;
}

// parseStages 解析 stages_json（容错：空/坏 JSON 返回空数组）
export function parseStages(stagesJson: string | undefined): ParsedStage[] {
  if (!stagesJson) return [];
  try {
    const raw = JSON.parse(stagesJson) as Record<string, { started_at?: number; finished_at?: number; error?: string }>;
    return Object.entries(raw).map(([stage, v]) => ({
      stage,
      started_at: v.started_at ?? 0,
      finished_at: v.finished_at ?? 0,
      error: v.error ?? '',
    }));
  } catch {
    return [];
  }
}

// stageElapsed 单阶段耗时毫秒（未结束返回 0）
export function stageElapsed(s: ParsedStage): number {
  if (!s.started_at || !s.finished_at || s.finished_at < s.started_at) return 0;
  return (s.finished_at - s.started_at) * 1000;
}

// docStage 文档当前阶段（stages_json 最后一个有 started_at 的阶段）
export function docStage(doc: KBDocItem): string {
  const stages = parseStages(doc.stages_json);
  const active = stages.filter((s) => s.started_at > 0);
  return active.length > 0 ? active[active.length - 1].stage : '';
}

// isStalled 停滞徽标判定（stall_state != normal 即停滞；30.2 仅标记不自动取消）
export function isStalled(doc: KBDocItem): boolean {
  return doc.stall_state !== 'normal' && doc.stall_state !== '';
}

// filterDocs 状态×阶段双维过滤（阶段对齐 docStage）
export function filterDocs(docs: KBDocItem[], status: DocStatusFilter, stage: DocStageFilter): KBDocItem[] {
  return docs.filter((d) => {
    if (status && d.parse_status !== status) return false;
    if (stage && docStage(d) !== stage) return false;
    return true;
  });
}

// DocGroup 文件夹分组（folder_path 空串归"根目录"组，排序按组名）
export interface DocGroup {
  folder: string;
  docs: KBDocItem[];
}

// groupDocsByFolder 按文件夹分组（组内保持原顺序）
export function groupDocsByFolder(docs: KBDocItem[]): DocGroup[] {
  const byFolder = new Map<string, KBDocItem[]>();
  for (const d of docs) {
    const key = d.folder_path || '';
    if (!byFolder.has(key)) byFolder.set(key, []);
    byFolder.get(key)!.push(d);
  }
  return [...byFolder.entries()]
    .sort((a, b) => a[0].localeCompare(b[0]))
    .map(([folder, ds]) => ({ folder, docs: ds }));
}

// activeTasksOf 按 doc_id 索引活动任务（kbTaskEventStore 快照 → doc 时间线消费）
export function activeTasksOf(tasks: KBTaskItem[]): Map<string, KBTaskItem> {
  const map = new Map<string, KBTaskItem>();
  for (const t of tasks) {
    // 同文档多任务取最新（created_at 大者优先）
    const cur = map.get(t.doc_id);
    if (!cur || t.created_at >= cur.created_at) map.set(t.doc_id, t);
  }
  return map;
}
