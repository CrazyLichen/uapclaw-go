// kbAdminApi.ts kb_admin 域 WS 方法族封装（全走 webClient.request 通用通道）。
// client 参数默认取真实 webClient，测试注入替身（仅边界替身：webClient 是 WS 协议边界）。
import { webClient } from '../../../services/webClient';
import type { KBListItem } from '../knowledgePresentation';

// WSClientShape webClient.request 的最小结构（注入面）
interface WSClientShape {
  request<T = unknown>(method: string, params?: Record<string, unknown>, options?: { timeoutMs?: number }): Promise<T>;
  // on 事件帧监听（kb.search.event 流式消费；返回退订函数）
  on(event: string, handler: (event: { payload: Record<string, unknown> }) => void): () => void;
}

// SEARCH_STREAM_TIMEOUT_MS 流式检索请求建立超时（应答只回 search_id，事件经
// kb.search.event 推送；检索/答案整体时限由后端 searchStreamTimeout 承担）
const SEARCH_STREAM_TIMEOUT_MS = 30_000;


// PreviewResult 试切结果（31.5h：tier/stats 对齐 WeKnora KBChunkingDebug）
export interface PreviewResult {
  chunks: { id: string; text: string }[];
  tier?: string;
  stats?: { count: number; avg_chars: number; min_chars: number; max_chars: number };
}

// DocParseOverrideLike 文档级解析覆盖（对齐后端 DocParseOverride，31.5m：
// chunker/enhance/image_caption 随 upload_complete / reparse 下发，nil 段 = 跟随 KB）
export interface DocParseOverrideLike {
  chunker?: {
    type: string; chunk_size: number; chunk_overlap: number;
    // 31.5m-ui：WeKnora chunkingConfig 可选三字段 + 父子分块
    separators?: string[]; token_limit?: number; languages?: string[];
    enable_parent_child?: boolean; parent_chunk_size?: number;
  };
  // 31.5m-ui：摘要/问题生成拆区（summary_enabled nil = 开启默认）
  enhance?: { enabled: boolean; model?: string; question_count?: number; custom_instructions?: string; summary_enabled?: boolean };
  image_caption?: { enabled: boolean; model?: string; language?: string };
}

// KBTagItem 库标签（kb.tag.list 对齐 WeKnora tag 实体）
export interface KBTagItem {
  id: string;
  kb_id: string;
  name: string;
  color?: string;
  created_at: number;
}

// UploadMeta 上传元数据（31.5m-ui：目的地文件夹 + 标签指派）
export interface UploadMeta {
  folder_path?: string;
  tag_ids?: string[];
}

// GlobalDefaults kb.global.defaults 响应（31.5a：全局 embed/rerank 默认，空值=未配置）
export interface GlobalDefaults {
  embed: { api_key: string; base_url: string; model: string };
  rerank: { api_key: string; base_url: string; model: string };
}

// CreateKBParams kb.kb.create 入参（对齐 handle_kb.go create 分支字段）
export interface CreateKBParams {
  id: string;
  name: string;
  kbType: 'document' | 'graph';
  configJson: string;
  folderPath: string;
}

// CreateKBAdminApi 构造 kb_admin API（测试可注入 fake client）
export function createKBAdminApi(client: WSClientShape = webClient) {
  return {
    // listKBs kb.kb.list → KB 数组
    async listKBs(): Promise<KBListItem[]> {
      const res = await client.request<{ kbs: KBListItem[] }>('kb.kb.list');
      return res.kbs ?? [];
    },
    // getStatistics kb.kb.statistics → 逐 KB 计数
    async getStatistics(): Promise<{ kb_id: string; doc_count: number; chunk_count: number }[]> {
      const res = await client.request<{ statistics: { kb_id: string; doc_count: number; chunk_count: number }[] }>('kb.kb.statistics');
      return res.statistics ?? [];
    },
    // createKB kb.kb.create → 新建 KB
    async createKB(p: CreateKBParams): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.create', {
        id: p.id, name: p.name, type: p.kbType, config_json: p.configJson, folder_path: p.folderPath,
      });
      return res.kb;
    },
    // pinKB kb.kb.pin → 置顶翻转
    async pinKB(id: string, pinned: boolean): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.pin', { id, pinned });
      return res.kb;
    },
    // getKB kb.kb.get → 单库详情（详情占位页标题消费）
    async getKB(id: string): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.get', { id });
      return res.kb;
    },
    // previewChunks kb.chunker.preview → 无状态试切（31.5h：响应补 tier/stats，
    // KBChunkingDebug 对齐——tier=实际胜出切分层，stats=块数/平均/min/max 字数）
    async previewChunks(text: string, chunker: { type: string; chunk_size: number; chunk_overlap: number; separators?: string[]; token_limit?: number; languages?: string[] }): Promise<PreviewResult> {
      const res = await client.request<{
        chunks: { id: string; text: string }[];
        tier?: string;
        stats?: { count: number; avg_chars: number; min_chars: number; max_chars: number };
      }>('kb.chunker.preview', {
        text,
        chunker_type: chunker.type,
        ...(chunker.separators?.length ? { separators: chunker.separators } : {}),
        ...(chunker.token_limit ? { token_limit: chunker.token_limit } : {}),
        ...(chunker.languages?.length ? { languages: chunker.languages } : {}),
        chunk_size: chunker.chunk_size,
        chunk_overlap: chunker.chunk_overlap,
      });
      return { chunks: res.chunks ?? [], tier: res.tier ?? '', stats: res.stats };
    },
    // getGlobalDefaults kb.global.defaults → 全局 embed/rerank 默认（31.5a：创建向导回显）
    async getGlobalDefaults(): Promise<GlobalDefaults> {
      const res = await client.request<GlobalDefaults>('kb.global.defaults');
      return res;
    },

    // ─────────────────────────── 30.8：doc/task/chunk/search/upload/download 全方法 ───────────────────────────

    // listDocs kb.doc.list → 文档数组（status 空串=不过滤）
    async listDocs(kbId: string, status = ''): Promise<KBDocItem[]> {
      const res = await client.request<{ docs: KBDocItem[] }>('kb.doc.list', { kb_id: kbId, status });
      return (res.docs ?? []).map(withFinalPath);
    },
    // getDoc kb.doc.get → 单文档（含 stages_json/三态 enhance 字段/stall_state）
    async getDoc(id: string): Promise<KBDocItem> {
      const res = await client.request<{ doc: KBDocItem }>('kb.doc.get', { id });
      return withFinalPath(res.doc);
    },
    // reparseDoc kb.doc.reparse → 新解析任务（override 非 nil = 重解析即改配置，
    // 31.5m 语义；31.5m-ui 上传确认弹窗 reparse 模式复用）
    async reparseDoc(docId: string, override?: DocParseOverrideLike): Promise<KBTaskItem> {
      const res = await client.request<{ task: KBTaskItem }>('kb.doc.reparse', {
        doc_id: docId,
        ...(override?.chunker ? { chunker: override.chunker } : {}),
        ...(override?.enhance ? { enhance: override.enhance } : {}),
        ...(override?.image_caption ? { image_caption: override.image_caption } : {}),
      });
      return res.task;
    },
    // deleteDoc kb.doc.delete → 删除文档（30.6c 端点，向量库先删→DAO 后删）
    async deleteDoc(id: string): Promise<void> {
      await client.request('kb.doc.delete', { id });
    },
    // batchDeleteDocs kb.doc.batch_delete → 批量删除（逐项 results：id/ok/error）
    async batchDeleteDocs(ids: string[]): Promise<{ id: string; ok: boolean; error?: string }[]> {
      const res = await client.request<{ results: { id: string; ok: boolean; error?: string }[] }>(
        'kb.doc.batch_delete', { ids });
      return res.results ?? [];
    },
    // cancelParse kb.doc.cancel_parse → 取消解析任务
    async cancelParse(taskId: string): Promise<void> {
      await client.request('kb.doc.cancel_parse', { task_id: taskId });
    },
    // initUpload kb.doc.upload → 上传槽位（含 upload_id）
    async initUpload(p: { kb_id: string; file_name: string; size: number; file_hash: string }): Promise<KBUploadSlot> {
      const res = await client.request<{ upload: KBUploadSlot }>('kb.doc.upload', p);
      return res.upload;
    },
    // uploadChunk kb.file.upload_chunk → 数据面分帧（gateway 薄映射 file.upload_chunk；
    // 协议四键：upload_id + target_rel_path（校验必填）+ resolved_path（槽位认领落盘路径）+ data）
    async uploadChunk(p: { upload_id: string; target_rel_path: string; resolved_path: string; data: string }): Promise<void> {
      await client.request('kb.file.upload_chunk', p);
    },
    // completeUpload kb.file.upload_complete → hash 校验后返回文件标识（触发解析挂点在 server 侧）
    async completeUpload(uploadId: string, override?: DocParseOverrideLike, meta?: UploadMeta): Promise<KBUploadedFile> {
      // 31.5m：文档级解析覆盖（chunker/enhance/image_caption 三键；undefined 段 = 跟随 KB/默认）
      // 31.5m-ui：folder_path/tag_ids 上传元数据
      const res = await client.request<{ file: KBUploadedFile }>('kb.file.upload_complete', {
        upload_id: uploadId,
        ...(override?.chunker ? { chunker: override.chunker } : {}),
        ...(override?.enhance ? { enhance: override.enhance } : {}),
        ...(override?.image_caption ? { image_caption: override.image_caption } : {}),
        ...(meta?.folder_path ? { folder_path: meta.folder_path } : {}),
        ...(meta?.tag_ids?.length ? { tag_ids: meta.tag_ids } : {}),
      });
      return res.file;
    },
    // listTags kb.tag.list → 库标签列表（31.5m-ui）
    async listTags(kbId: string): Promise<KBTagItem[]> {
      const res = await client.request<{ tags: KBTagItem[] }>('kb.tag.list', { kb_id: kbId });
      return res.tags ?? [];
    },
    // createTag kb.tag.create → 新建库标签
    async createTag(kbId: string, name: string, color?: string): Promise<KBTagItem> {
      const res = await client.request<{ tag: KBTagItem }>('kb.tag.create', { kb_id: kbId, name, ...(color ? { color } : {}) });
      return res.tag;
    },
    // deleteTag kb.tag.delete → 删除库标签
    async deleteTag(id: string): Promise<void> {
      await client.request('kb.tag.delete', { id });
    },
    // cancelUpload kb.doc.cancel_upload → 清理临时分片
    async cancelUpload(uploadId: string): Promise<void> {
      await client.request('kb.doc.cancel_upload', { upload_id: uploadId });
    },
    // downloadChunk kb.doc.download → 有界分块读（反向流式单帧：data_base64 + eof）
    async downloadChunk(p: { path: string; offset: number; limit: number }): Promise<KBDownloadFrame> {
      return client.request<KBDownloadFrame>('kb.doc.download', p);
    },
    // taskProgress kb.task.progress → 全量任务对齐（断线重连兜底）
    async taskProgress(p: { task_ids: string[]; kb_id: string }): Promise<KBTaskItem[]> {
      const res = await client.request<{ tasks: KBTaskItem[] }>('kb.task.progress', p);
      return res.tasks ?? [];
    },
    // searchStream kb.search.stream 流式检索（31.5 收编批，替代同步 kb.search.test）：
    // 请求应答只回 search_id，检索/答案经 kb.search.event 事件帧分阶段推送
    // （started → hits → answer_delta* → done/error），对齐 WK 聊天流式检索呈现。
    // 返回退订函数（组件卸载必须调用）。
    async searchStream(
      p: { kb_id?: string; kb_ids?: string[]; query: string; top_k: number; score_threshold?: number; use_generated_questions?: boolean; rerank?: { base_url: string; model: string; api_key: string }; rerank_enabled?: boolean; with_answer?: boolean },
      onPhase: (phase: 'started' | 'hits' | 'answer_delta' | 'done' | 'error', data: { hits?: KBSearchHit[]; delta?: string; answer?: string; refs?: KBSearchAnswerRef[]; error?: string; errorCode?: string }) => void,
    ): Promise<() => void> {
      const searchID = await client.request<{ search_id: string }>('kb.search.stream', p, { timeoutMs: SEARCH_STREAM_TIMEOUT_MS })
        .then((r) => r?.search_id ?? '');
      if (!searchID) throw new Error('kb.search.stream 应答缺 search_id');
      let buffer = '';
      const unsub = client.on('kb.search.event', (event) => {
        const ev = event.payload as { search_id?: string; phase?: string; hits?: KBSearchHit[]; delta?: string; answer?: string; refs?: KBSearchAnswerRef[]; error?: string; error_code?: string };
        if (ev.search_id !== searchID) return;
        switch (ev.phase) {
          case 'started':
            onPhase('started', {});
            break;
          case 'hits':
            buffer = '';
            onPhase('hits', { hits: ev.hits ?? [] });
            break;
          case 'answer_delta':
            buffer += ev.delta ?? '';
            onPhase('answer_delta', { delta: ev.delta ?? '' });
            break;
          case 'done':
            // done 兜底携带 hits（2026-12-19：server_push 乱序防线二——hits 帧
            // 可能因 gateway 排队晚于 done，done 里同样有完整命中列表）
            onPhase('done', { answer: ev.answer || buffer, refs: ev.refs ?? [], hits: ev.hits });
            unsub();
            break;
          case 'error':
            onPhase('error', { error: ev.error, errorCode: ev.error_code });
            unsub();
            break;
        }
      });
      return unsub;
    },
    // listChunks kb.chunk.list → 分页分块（含 locators_json 正文定位）
    async listChunks(p: { kb_id: string; doc_id: string; offset: number; limit: number }): Promise<{ chunks: KBChunkItem[]; total: number }> {
      const res = await client.request<{ chunks: KBChunkItem[]; total: number }>('kb.chunk.list', p);
      return { chunks: res.chunks ?? [], total: res.total ?? 0 };
    },
    // getChunk 无 kb.chunk.get 端点：list 全量后按 id 过滤（后端零改动）
    async getChunk(kbId: string, docId: string, chunkId: string): Promise<KBChunkItem | undefined> {
      const { chunks } = await this.listChunks({ kb_id: kbId, doc_id: docId, offset: 0, limit: Number.MAX_SAFE_INTEGER });
      return chunks.find((c) => c.id === chunkId);
    },
    // updateChunk kb.chunk.update（乐观锁 revision；冲突由调用方按 error_code 处理）
    async updateChunk(p: { chunk_id: string; kb_id: string; text: string; revision: number; enabled?: boolean }): Promise<KBChunkItem> {
      const res = await client.request<{ chunk: KBChunkItem }>('kb.chunk.update', p);
      return res.chunk;
    },
    // toggleChunk 启停：enabled 显式传值走 update（不重嵌，text 传空串）
    async toggleChunk(kbId: string, chunkId: string, enabled: boolean, revision: number): Promise<KBChunkItem> {
      const res = await client.request<{ chunk: KBChunkItem }>('kb.chunk.update', {
        chunk_id: chunkId, kb_id: kbId, text: '', revision, enabled,
      });
      return res.chunk;
    },
    // listRevisions kb.chunk.revisions → 版本历史
    async listRevisions(chunkId: string, limit = 20): Promise<KBChunkRevision[]> {
      const res = await client.request<{ revisions: KBChunkRevision[] }>('kb.chunk.revisions', { chunk_id: chunkId, limit });
      return res.revisions ?? [];
    },
    // revertChunk kb.chunk.revert → 回滚到指定版本
    async revertChunk(chunkId: string, targetRevision: number): Promise<KBChunkItem> {
      const res = await client.request<{ chunk: KBChunkItem }>('kb.chunk.revert', { chunk_id: chunkId, target_revision: targetRevision });
      return res.chunk;
    },
    // deleteChunk kb.chunk.delete
    async deleteChunk(chunkId: string): Promise<void> {
      await client.request('kb.chunk.delete', { chunk_id: chunkId });
    },
    // listQuestions kb.chunk.list_questions → 生成问题列表
    async listQuestions(chunkId: string): Promise<KBGeneratedQuestion[]> {
      const res = await client.request<{ questions: KBGeneratedQuestion[] }>('kb.chunk.list_questions', { chunk_id: chunkId });
      return res.questions ?? [];
    },

    // ─────────────────────────── 30.9a：附录 A 登记档 11 方法 ───────────────────────────

    // updateKB kb.kb.update → 全量 KBInfo 更新（后端 parseParams 直收 KBInfo 结构，handle_kb.go:195）
    async updateKB(kb: KBListItem): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.update', kb as unknown as Record<string, unknown>);
      return res.kb;
    },
    // deleteKB kb.kb.delete → 删除知识库（向量库先删→DAO）
    async deleteKB(id: string): Promise<void> {
      await client.request('kb.kb.delete', { id });
    },
    // moveKB kb.kb.move → 改 folder_path（库文件夹归类，同步返回；非跨库文档移动）
    async moveKB(id: string, folderPath: string): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.move', { id, folder_path: folderPath });
      return res.kb;
    },
    // setKBConfig kb.kb.set_config → 全库重解析编排（进度走任务进度自适应轮询）
    async setKBConfig(id: string, configJson: string): Promise<{ kb: KBListItem; results: { doc_id: string; ok: boolean; error?: string }[] }> {
      return client.request('kb.kb.set_config', { id, config_json: configJson });
    },
    // generateKBProfile kb.kb.generate_profile → 同步生成画像返回 kb
    async generateKBProfile(id: string): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.generate_profile', { id });
      return res.kb;
    },
    // updateDoc kb.doc.update → 文档改名/folder_path（handle_kb.go:532）
    async updateDoc(p: { id: string; file_name: string; folder_path: string }): Promise<KBDocItem> {
      const res = await client.request<{ doc: KBDocItem }>('kb.doc.update', p);
      return res.doc;
    },
    // importManual kb.doc.import_manual → 手写 Markdown 入库（落盘复用解析管线，返回 task+doc）
    async importManual(p: { kb_id: string; file_name: string; content: string }): Promise<{ task: KBTaskItem; doc: KBDocItem }> {
      return client.request('kb.doc.import_manual', p);
    },
    // importUrl kb.doc.import_url → 网页导入（DOC_DUPLICATE 由调用方按 error_code 处理，返回 task+doc）
    async importUrl(p: { kb_id: string; url: string }): Promise<{ task: KBTaskItem; doc: KBDocItem }> {
      return client.request('kb.doc.import_url', p);
    },
    // regenerateSummary kb.doc.regenerate_summary → 重新生成摘要
    async regenerateSummary(id: string): Promise<KBDocItem> {
      const res = await client.request<{ doc: KBDocItem }>('kb.doc.regenerate_summary', { id });
      return res.doc;
    },
    // generateQuestions kb.chunk.generate_questions → 手动生成分块问题（返回更新后 chunk meta）
    async generateQuestions(chunkId: string): Promise<KBChunkItem> {
      const res = await client.request<{ chunk: KBChunkItem }>('kb.chunk.generate_questions', { chunk_id: chunkId });
      return res.chunk;
    },
  };
}

// ─────────────────────────── 30.8 类型定义（字段对齐 kbadmin models.go json tag） ───────────────────────────

// KBDocItem kb_doc 行（对齐 DocService.List/Get 响应）
export interface KBDocItem {
  id: string;
  kb_id: string;
  file_name: string;
  folder_path: string;
  parse_status: string;
  stages_json: string;
  last_activity_at: number;
  stall_state: string;
  error_msg: string;
  retry_count: number;
  summary: string;
  tags_json: string;
  // tag_ids_json 上传指派的库标签 ID 集（31.5m-ui）
  tag_ids_json?: string;
  summary_state: string;
  tags_state: string;
  questions_state: string;
  meta_json: string;
  content_hash: string;
  created_at: number;
  updated_at: number;
  final_path?: string;
  [k: string]: unknown;
}

// KBTaskItem kb_task 行（对齐 TaskProgress 响应）
export interface KBTaskItem {
  id: string;
  doc_id: string;
  kb_id: string;
  status: string;
  progress: number;
  stage_desc: string;
  cancel_reason: string;
  created_at: number;
  stages_json?: string;
  [k: string]: unknown;
}

// KBUploadSlot kb.doc.upload 响应槽位
export interface KBUploadSlot {
  upload_id: string;
  [k: string]: unknown;
}

// KBUploadedFile kb.file.upload_complete 收尾结果（对齐 UploadedFile json tag）
export interface KBUploadedFile {
  upload_id: string;
  kb_id: string;
  file_name: string;
  size: number;
  final_path: string;
}

// KBDownloadFrame kb.doc.download 单帧
export interface KBDownloadFrame {
  data_base64: string;
  eof: boolean;
  offset: number;
}

// KBChunkItem kb.chunk.list 单条（ChunkListItem = KBChunkMeta + 向量库正文）
export interface KBChunkItem {
  id: string;
  doc_id: string;
  kb_id: string;
  chunk_type: string;
  enabled: boolean;
  revision: number;
  content_hash: string;
  locators_json: string;
  questions_json: string;
  // steps_json 已完成处理步骤键集（embed/gq/triple；只标成功不标失败）
  steps_json?: string;
  text: string;
  [k: string]: unknown;
}

// KBChunkRevision kb.chunk.revisions 单条
export interface KBChunkRevision {
  id: string;
  chunk_id: string;
  revision: number;
  content_json: string;
  created_at: number;
}

// KBGeneratedQuestion kb.chunk.list_questions 单条
export interface KBGeneratedQuestion {
  question: string;
  [k: string]: unknown;
}

// KBSearchHit kb.search.test 单条命中（对齐 SearchHit json tag）
export interface KBSearchHit {
  text: string;
  score: number;
  doc_id: string;
  chunk_id: string;
  // 来源文档名（后端回查 kb_doc；展示用，缺失留空）
  file_name?: string;
  // 原文定位原文（locators_json 原样透传，parseLocators 消费）
  locators?: string;
  source: string;
  // 31.5d：条目级命中来源（hybrid 融合标注 kb_hybrid_legs：vector/sparse/vector+sparse；空=模式级）
  legs?: string;
  // 图扩展标志（graph_retriever_impl.go GraphExpansion 扩展真实发生路径打标；回落路径缺省）
  graph_expanded?: boolean;
  // 命中三元组溯源（stampSourceTriples：经三元组扩回的 chunk 挂其锚定三元组摘要）
  graph_source_triples?: { kind?: string; subject?: string; predicate?: string; object?: string }[];
  // 向量腿原始分（余弦相似度；legs 含 vector 时有效）
  vector_score?: number;
  // 关键词腿原始分（-bm25 归一；legs 含 sparse 时有效）
  sparse_score?: number;
  // 图检索截断原因（31.5v；graph 路径命中带出）
  graph_truncations?: string[];
  // 问题增强命中（2026-12-10：gq 已在编排层换回正文——命中原因=问题增强，
  // 与向量/关键词腿徽标/图扩展并存）
  gq_hit?: boolean;
  // 命中的生成问题列表（gq 行换回正文时捕获的问题文本）
  questions?: string[];
  kb_ids?: string[];
  metadata?: Record<string, unknown>;
  enabled?: boolean;
}

// KBSearchAnswerRef kb.search.test 答案引用条目（对齐 SearchAnswerRef）
export interface KBSearchAnswerRef {
  ref: number;
  chunk_id: string;
  doc_id: string;
}

// KBSearchTestResult 检索结果面板快照（对齐 SearchTestResult；由 kb.search.stream
// 的 hits/done 事件在面板侧聚合而成，answer/answer_refs 仅 with_answer 时存在）
export interface KBSearchTestResult {
  hits: KBSearchHit[];
  answer?: string;
  answer_refs?: KBSearchAnswerRef[];
}

// kbAdminApi 页面默认单例
export const kbAdminApi = createKBAdminApi();

// withFinalPath 从 meta_json 拍平 final_path（31.5c 反馈②：后端 KBDoc 无独立
// final_path 字段，源文件路径登记在 meta_json.final_path——此前前端读
// doc.final_path 恒 undefined，回退 file_name 导致 kb.doc.download 报
// KB_UPLOAD_NOT_FOUND、文档预览恒"读取失败"）
function withFinalPath(doc: KBDocItem): KBDocItem {
  if (doc.final_path) return doc;
  try {
    const meta = JSON.parse(doc.meta_json ?? '') as { final_path?: string };
    if (meta.final_path) return { ...doc, final_path: meta.final_path };
  } catch { /* 坏 JSON → 回退 undefined，调用方走 file_name 兜底 */ }
  return doc;
}
