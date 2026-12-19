// kbSettingsPresentation.ts 知识库设置弹窗纯逻辑（分块参数提取/回写/校验/重解析提示判定）。
// 独立于 React 以便 node --test 直测（对齐 knowledgePresentation 惯例）。
import type { WizardChunkerConfig } from './knowledgePresentation';

// DEFAULT_CHUNKER 与 CreateKBWizard 默认值一致（auto/512/80；对齐 WeKnora chunking 包默认，
// type=auto 文档画像自适应，后端 WeknoraStrategy 合法集 auto/heading/heuristic/recursive/legacy；
// 2026-12-19 用户拍板：新建库默认开启父子分块（父块 4096、子块缺省 384 对齐
// WeKnora default），base chunk 对齐 WeKnora 512/80）
export const DEFAULT_CHUNKER: WizardChunkerConfig = {
  type: 'auto', chunk_size: 512, chunk_overlap: 80,
  enable_parent_child: true, parent_chunk_size: 4096,
};

// extractChunker 从 config_json 提取分块参数（坏 JSON/缺段/字段不合法回退默认值）
export function extractChunker(configJson: string): WizardChunkerConfig {
  try {
    const c = JSON.parse(configJson) as { chunker?: Partial<WizardChunkerConfig> };
    const ch = (typeof c === 'object' && c !== null ? c.chunker : undefined) ?? {};
    return {
      type: typeof ch.type === 'string' && ch.type ? ch.type : DEFAULT_CHUNKER.type,
      chunk_size: Number.isFinite(ch.chunk_size) && (ch.chunk_size ?? 0) > 0 ? ch.chunk_size! : DEFAULT_CHUNKER.chunk_size,
      chunk_overlap: Number.isFinite(ch.chunk_overlap) && (ch.chunk_overlap ?? 0) >= 0 ? ch.chunk_overlap! : DEFAULT_CHUNKER.chunk_overlap,
      enable_parent_child: ch.enable_parent_child === true,
      parent_chunk_size: Number.isFinite(ch.parent_chunk_size) && (ch.parent_chunk_size ?? 0) > 0
        ? ch.parent_chunk_size! : DEFAULT_CHUNKER.parent_chunk_size,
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

// CHUNKER_STRATEGY_OPTIONS 切分策略合法集（对齐后端 WeknoraStrategy 直传值；
// legacy 前端展示为 text——两者同为定长递归切分语义，用户口径统一叫 text）
export const CHUNKER_STRATEGY_OPTIONS = ['auto', 'heading', 'heuristic', 'recursive', 'legacy'] as const;

// uploadChunkerPrefill 上传弹窗 chunker 表单的库级预填值（2026-12-14 修复：
// 此前 DocUploadFlow 只预填 enhance 段，chunker 段用组件默认 auto/512/80/父子关
// 整段覆盖库级配置——出厂系统库的父子分块被静默关闭、检索丢父块上下文。
// WeKnora UploadConfirmDialog 同款 kb.chunking_config 预填语义）。
// type 归一：存量旧值 text（及任何非法值）→ legacy（合法集内值原样直传）。
export function uploadChunkerPrefill(configJson: string): {
  strategy: string; chunkSize: number; chunkOverlap: number;
  parentChild: boolean; parentChunkSize: number;
} {
  const c = extractChunker(configJson);
  const strategy = (CHUNKER_STRATEGY_OPTIONS as readonly string[]).includes(c.type) ? c.type : 'legacy';
  return {
    strategy,
    chunkSize: c.chunk_size,
    chunkOverlap: c.chunk_overlap,
    parentChild: c.enable_parent_child === true,
    parentChunkSize: c.parent_chunk_size ?? 4096,
  };
}

// KBEnhanceConfig 库级 AI 增强（问题生成）配置（2026-12-10 恢复库级解析；
// 库级不支持自定义指令——doc 级保留）
export interface KBEnhanceConfig {
  enabled: boolean;
  model: string;
  question_count: number;
  // summary_enabled 摘要开关（2026-12-15 预填补齐：缺省 true=开启，对齐
  // 后端 EnhanceConfig.SummaryEnabled nil=开启语义）
  summary_enabled: boolean;
}

// DEFAULT_ENHANCE 默认增强配置（与后端 EnhanceConfig 缺省口径一致：关/3 问/摘要开）
export const DEFAULT_ENHANCE: KBEnhanceConfig = { enabled: false, model: '', question_count: 3, summary_enabled: true };

// extractEnhance 从 config_json 提取增强配置（坏 JSON/缺段回退默认）
export function extractEnhance(configJson: string): KBEnhanceConfig {
  try {
    const c = JSON.parse(configJson) as { enhance?: Partial<KBEnhanceConfig> };
    const e = (typeof c === 'object' && c !== null ? c.enhance : undefined) ?? {};
    return {
      enabled: e.enabled === true,
      model: typeof e.model === 'string' ? e.model : '',
      question_count: Number.isFinite(e.question_count) && (e.question_count ?? 0) > 0
        ? e.question_count! : DEFAULT_ENHANCE.question_count,
      summary_enabled: e.summary_enabled !== false,
    };
  } catch {
    return { ...DEFAULT_ENHANCE };
  }
}

// buildKBConfigEnhanceJSON 只替换 enhance 段其余配置原样保留（坏 JSON 抛 CONFIG_INVALID）
export function buildKBConfigEnhanceJSON(configJson: string, enhance: KBEnhanceConfig): string {
  let parsed: Record<string, unknown>;
  try {
    parsed = JSON.parse(configJson) as Record<string, unknown>;
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) throw new Error('bad');
  } catch {
    throw new Error('CONFIG_INVALID');
  }
  return JSON.stringify({ ...parsed, enhance });
}

// validateEnhance 增强参数校验（问题数 1-10）
export function validateEnhance(e: KBEnhanceConfig): string {
  if (!Number.isInteger(e.question_count) || e.question_count <= 0 || e.question_count > 10) return 'QUESTION_COUNT_INVALID';
  return '';
}

// validateBasic 基本信息校验（名称必填；folder_path 不得首尾斜杠/连续斜杠）
export function validateBasic(p: { name: string; folder_path: string }): string {
  if (!p.name.trim()) return 'NAME_REQUIRED';
  if (p.folder_path !== '' && (p.folder_path.startsWith('/') || p.folder_path.endsWith('/') || p.folder_path.includes('//'))) return 'FOLDER_INVALID';
  return '';
}

// validateChunker 分块参数校验（尺寸正整数；overlap 非负且小于尺寸；
// 31.5w：父子开启时 parent_chunk_size 正整数且 ≥ chunk_size）
export function validateChunker(c: WizardChunkerConfig): string {
  if (!Number.isInteger(c.chunk_size) || c.chunk_size <= 0) return 'SIZE_INVALID';
  if (!Number.isInteger(c.chunk_overlap) || c.chunk_overlap < 0 || c.chunk_overlap >= c.chunk_size) return 'OVERLAP_INVALID';
  if (c.enable_parent_child) {
    if (!Number.isInteger(c.parent_chunk_size) || (c.parent_chunk_size ?? 0) <= 0) return 'PARENT_SIZE_INVALID';
    if ((c.parent_chunk_size ?? 0) < c.chunk_size) return 'PARENT_SIZE_INVALID';
  }
  return '';
}

// needsReparseHint 判断分块参数是否变更（变更需全库重解析确认提示，spec §3.1；
// 31.5w：父子三字段变更同样触发）
export function needsReparseHint(a: WizardChunkerConfig, b: WizardChunkerConfig): boolean {
  return a.type !== b.type || a.chunk_size !== b.chunk_size || a.chunk_overlap !== b.chunk_overlap
    || a.enable_parent_child !== b.enable_parent_child || a.parent_chunk_size !== b.parent_chunk_size;
}

// KBCaptionConfig 库级图像描述配置（2026-12-14 批：KBConfig.ImageCaption
// enabled=false 业务系统库默认关；nil 段 = 自动）
export interface KBCaptionConfig {
  enabled: boolean;
  model: string;
  language: string;
}

// extractImageCaption 从 config_json 提取图像描述配置（段缺失 = 自动 → enabled
// 回 true；显式 false 硬关；坏 JSON 回退自动）
export function extractImageCaption(configJson: string): KBCaptionConfig {
  try {
    const c = JSON.parse(configJson) as { image_caption?: Partial<KBCaptionConfig> };
    const ic = (typeof c === 'object' && c !== null ? c.image_caption : undefined);
    if (!ic) return { enabled: true, model: '', language: '' };
    return {
      enabled: ic.enabled !== false,
      model: typeof ic.model === 'string' ? ic.model : '',
      language: typeof ic.language === 'string' ? ic.language : '',
    };
  } catch {
    return { enabled: true, model: '', language: '' };
  }
}
