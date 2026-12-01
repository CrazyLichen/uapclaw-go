// kbSettingsPresentation.ts 知识库设置弹窗纯逻辑（分块参数提取/回写/校验/重解析提示判定）。
// 独立于 React 以便 node --test 直测（对齐 knowledgePresentation 惯例）。
import type { WizardChunkerConfig } from './knowledgePresentation';

// DEFAULT_CHUNKER 与 CreateKBWizard 默认值一致（text/500/50；type 对齐后端唯一支持的 text）
export const DEFAULT_CHUNKER: WizardChunkerConfig = { type: 'text', chunk_size: 500, chunk_overlap: 50 };

// extractChunker 从 config_json 提取分块参数（坏 JSON/缺段/字段不合法回退默认值）
export function extractChunker(configJson: string): WizardChunkerConfig {
  try {
    const c = JSON.parse(configJson) as { chunker?: Partial<WizardChunkerConfig> };
    const ch = (typeof c === 'object' && c !== null ? c.chunker : undefined) ?? {};
    return {
      type: typeof ch.type === 'string' && ch.type ? ch.type : DEFAULT_CHUNKER.type,
      chunk_size: Number.isFinite(ch.chunk_size) && (ch.chunk_size ?? 0) > 0 ? ch.chunk_size! : DEFAULT_CHUNKER.chunk_size,
      chunk_overlap: Number.isFinite(ch.chunk_overlap) && (ch.chunk_overlap ?? 0) >= 0 ? ch.chunk_overlap! : DEFAULT_CHUNKER.chunk_overlap,
    };
  } catch {
    return { ...DEFAULT_CHUNKER };
  }
}

// buildKBConfigJSON 只替换 chunker 段其余配置原样保留；坏 JSON/非对象抛 CONFIG_INVALID
export function buildKBConfigJSON(configJson: string, chunker: WizardChunkerConfig): string {
  let parsed: Record<string, unknown>;
  try {
    parsed = JSON.parse(configJson) as Record<string, unknown>;
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) throw new Error('bad');
  } catch {
    throw new Error('CONFIG_INVALID');
  }
  return JSON.stringify({ ...parsed, chunker });
}

// validateBasic 基本信息校验（名称必填；folder_path 不得首尾斜杠/连续斜杠）
export function validateBasic(p: { name: string; folder_path: string }): string {
  if (!p.name.trim()) return 'NAME_REQUIRED';
  if (p.folder_path !== '' && (p.folder_path.startsWith('/') || p.folder_path.endsWith('/') || p.folder_path.includes('//'))) return 'FOLDER_INVALID';
  return '';
}

// validateChunker 分块参数校验（尺寸正整数；overlap 非负且小于尺寸）
export function validateChunker(c: WizardChunkerConfig): string {
  if (!Number.isInteger(c.chunk_size) || c.chunk_size <= 0) return 'SIZE_INVALID';
  if (!Number.isInteger(c.chunk_overlap) || c.chunk_overlap < 0 || c.chunk_overlap >= c.chunk_size) return 'OVERLAP_INVALID';
  return '';
}

// needsReparseHint 判断分块参数是否变更（变更需全库重解析确认提示，spec §3.1）
export function needsReparseHint(a: WizardChunkerConfig, b: WizardChunkerConfig): boolean {
  return a.type !== b.type || a.chunk_size !== b.chunk_size || a.chunk_overlap !== b.chunk_overlap;
}
