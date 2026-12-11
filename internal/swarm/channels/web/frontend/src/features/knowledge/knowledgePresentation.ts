// knowledgePresentation.ts 知识库列表页纯逻辑（过滤视图/排序/搜索/config 组装/向导校验）。
// 独立于 React 以便 node --test 直测（对齐 rsiPresentation 惯例）。

// KBListItem kb.kb.list 返回条目（对齐后端 KBInfo json 标签）
export interface KBListItem {
  id: string;
  name: string;
  description: string;
  type: string;
  config_json: string;
  folder_path: string;
  pinned: boolean;
  // 31.5 系统库标记（对齐后端 KBInfo json 标签）：readonly 拒 KB 级写（update/delete/pin 等），
  // sealed 额外拒文档/分块写（历史工单库形态）；前端据此禁用对应按钮
  readonly: boolean;
  sealed: boolean;
  created_at: number;
  updated_at: number;
}

// KBStatisticsItem kb.kb.statistics 返回条目
export interface KBStatisticsItem {
  kb_id: string;
  doc_count: number;
  chunk_count: number;
}

// KnowledgeView 顶部 Tab 过滤视图（30.9c 反馈①：全部/最近更新两视图；
// 置顶不再单独成视图——"全部"内 pinned 项置顶排序）
export type KnowledgeView = 'all' | 'recent';
// KnowledgeTypeFilter 库类型筛选（"全部" Tab 下的 chips）
export type KnowledgeTypeFilter = 'all' | 'document' | 'graph';
// KnowledgeSortKey 排序键
export type KnowledgeSortKey = 'updated_at' | 'created_at' | 'name';

// filterKnowledgeList 顶部 Tab 过滤（recent = 按更新时间取前 10）
export function filterKnowledgeList(list: KBListItem[], view: KnowledgeView): KBListItem[] {
  if (view === 'recent') return sortKnowledgeList(list, 'updated_at').slice(0, 10);
  return list;
}

// filterKnowledgeByType 库类型筛选（typeFilter='all' 全量透传）
export function filterKnowledgeByType(list: KBListItem[], typeFilter: KnowledgeTypeFilter): KBListItem[] {
  if (typeFilter === 'all') return list;
  return list.filter(kb => kb.type === typeFilter);
}

// sortKnowledgeList 排序（纯函数，不原地改入参；pinned 项恒置顶，name 按字典序）
export function sortKnowledgeList(list: KBListItem[], key: KnowledgeSortKey): KBListItem[] {
  const sorted = [...list];
  sorted.sort((l, r) => {
    if (l.pinned !== r.pinned) return l.pinned ? -1 : 1;
    if (key === 'name') return l.name.localeCompare(r.name);
    return r[key] - l[key]; // updated_at / created_at 均倒序
  });
  return sorted;
}

// searchKnowledgeList 搜索过滤（name/description 包含匹配，忽略大小写；空白词全量）
export function searchKnowledgeList(list: KBListItem[], query: string): KBListItem[] {
  const q = query.trim().toLowerCase();
  if (!q) return list;
  return list.filter(kb =>
    kb.name.toLowerCase().includes(q) || kb.description.toLowerCase().includes(q));
}

// mergedDocMarkdown 合并视图正文组装：chunk 正文以空行拼接后，把单个换行转
// markdown 硬换行（"  \n"）。根因修复（2026-12-18）：settle 沉淀正文各节之间
// 是单 \n（BuildCaseText strings.Join "\n"），MarkdownRenderer 按 markdown
// 语义把软换行折叠为空格——文件预览合并视图里"表象：…方案：…"全挤一行。
// 空行段落边界（\n\n）与既有硬换行（行尾空格+\n）不重复处理；\r\n 先归一。
export function mergedDocMarkdown(chunkTexts: string[]): string {
  const joined = chunkTexts.join('\n\n');
  return joined.replace(/\r\n?/g, '\n').replace(/(?<!\n)(?<!  )\n(?!\n)/g, '  \n');
}

// WizardChunkerConfig 第②步 chunker 配置（对齐后端 ChunkerConfig；
// 31.5w 增父子分块三字段——enable_parent_child/parent_chunk_size，child 尺寸
// 复用 chunk_size，对齐 WeKnora chunking 语义）
export interface WizardChunkerConfig {
  type: string;
  chunk_size: number;
  chunk_overlap: number;
  enable_parent_child?: boolean;
  parent_chunk_size?: number;
}

// WizardEmbeddingConfig embedding 端点配置（对齐后端 EmbeddingEndpointConfig）
export interface WizardEmbeddingConfig {
  provider: string;
  model_name: string;
  base_url: string;
  api_key: string;
}

// buildKBConfigJSON 组装 config_json（键名对齐 kbconfig.go KBConfig json 标签）。
// 31.5m 反馈⑥：检索参数与增强从创建配置摘除（检索走请求级+代码默认，增强随
// 文档级上传下发），创建期只写 embedding。
export function buildKBConfigJSON(input: {
  embedding: WizardEmbeddingConfig;
}): string {
  return JSON.stringify({ embedding: input.embedding });
}

// WizardErrorCode 向导校验错误码（i18n 键后缀）
export type WizardErrorCode =
  | 'name_required'
  | 'kb_type_required'
  | 'chunk_size_positive'
  | 'overlap_le_size'
  | 'top_k_positive';

// validateWizardStep 按步校验向导表单（返回错误码数组，空数组=通过）。
// 31.5m：step3 检索校验随创建表单检索分区摘除（step 入参保留兼容既有调用位）。
export function validateWizardStep(
  step: 1 | 2 | 3,
  form: { name?: string; kb_type?: string; chunker?: WizardChunkerConfig; retrieval?: { top_k?: number } },
): WizardErrorCode[] {
  const errors: WizardErrorCode[] = [];
  if (step === 1) {
    if (!form.name?.trim()) errors.push('name_required');
    if (!form.kb_type) errors.push('kb_type_required');
  }
  if (step === 2 && form.chunker) {
    if (!(form.chunker.chunk_size > 0)) errors.push('chunk_size_positive');
    if (form.chunker.chunk_overlap > form.chunker.chunk_size) errors.push('overlap_le_size');
  }
  if (step === 3 && form.retrieval) {
    if (!(form.retrieval.top_k !== undefined && form.retrieval.top_k > 0)) errors.push('top_k_positive');
  }
  return errors;
}
