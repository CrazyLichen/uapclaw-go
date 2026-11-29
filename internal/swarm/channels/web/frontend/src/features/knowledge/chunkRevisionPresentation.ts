// chunkRevisionPresentation.ts 版本历史纯逻辑（30.8 spec §4.2 jsdiff 对照）。
import { diffWords } from 'diff';
import type { KBChunkRevision } from './api/kbAdminApi';

// RevisionDiffSpan 单个 diff 片段（added/removed 标记渲染红删绿增）
export interface RevisionDiffSpan {
  value: string;
  added: boolean;
  removed: boolean;
}

// revisionText 从 content_json 取正文（{"text": ...} 包裹；容错原样返回）
export function revisionText(rev: KBChunkRevision): string {
  try {
    const obj = JSON.parse(rev.content_json) as { text?: string };
    if (typeof obj?.text === 'string') return obj.text;
  } catch {
    // 非 JSON 包裹则原样
  }
  return rev.content_json;
}

// diffRevisions 两版本词级对照（diffWords：红删绿增渲染数据）
export function diffRevisions(prevText: string, nextText: string): RevisionDiffSpan[] {
  return diffWords(prevText, nextText).map((p) => ({ value: p.value, added: p.added ?? false, removed: p.removed ?? false }));
}

// pickDefaultPair 默认对照对（最新两版相邻；不足两版返回 null）
export function pickDefaultPair(revisions: KBChunkRevision[]): [KBChunkRevision, KBChunkRevision] | null {
  if (revisions.length < 2) return null;
  const sorted = [...revisions].sort((a, b) => a.revision - b.revision);
  return [sorted[sorted.length - 2], sorted[sorted.length - 1]];
}
