// chunkListPresentation.ts 分块列表纯逻辑（30.8 spec §4.2）：类型过滤 + 分页切片。
import type { KBChunkItem } from './api/kbAdminApi';

// CHUNK_PAGE_SIZE 分页大小
export const CHUNK_PAGE_SIZE = 20;

// chunkTypes 提取去重类型列表（保持首见序）
export function chunkTypes(chunks: KBChunkItem[]): string[] {
  const seen = new Set<string>();
  for (const c of chunks) seen.add(c.chunk_type);
  return [...seen];
}

// filterByType 按类型过滤（type 空串=全部）
export function filterByType(chunks: KBChunkItem[], type: string): KBChunkItem[] {
  if (!type) return chunks;
  return chunks.filter((c) => c.chunk_type === type);
}

// paginate 分页切片（offset 起始下标，返回切片与是否还有下一页）
export function paginate(chunks: KBChunkItem[], offset: number, limit = CHUNK_PAGE_SIZE): { items: KBChunkItem[]; hasMore: boolean } {
  return {
    items: chunks.slice(offset, offset + limit),
    hasMore: offset + limit < chunks.length,
  };
}

// isRevisionConflict 判定错误码是否乐观锁冲突（CHUNK_REVISION_CONFLICT）
// 双路取码：webClient WebError.code（gateway res.code）或 payload.error_code（kbadmin 直发）
export function isRevisionConflict(error: unknown): boolean {
  const e = error as { code?: string; payload?: { error_code?: string } } | undefined;
  return e?.code === 'CHUNK_REVISION_CONFLICT' || e?.payload?.error_code === 'CHUNK_REVISION_CONFLICT';
}

// latestRevisionFromError 冲突错误中取最新 revision（latest_revision 附带字段）
export function latestRevisionFromError(error: unknown): number | null {
  const payload = error as { payload?: { latest_revision?: number }; latest_revision?: number } | undefined;
  const v = payload?.payload?.latest_revision ?? payload?.latest_revision;
  return typeof v === 'number' ? v : null;
}
