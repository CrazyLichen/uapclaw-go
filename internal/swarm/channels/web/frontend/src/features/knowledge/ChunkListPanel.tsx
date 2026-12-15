// ChunkListPanel 分块列表面板（31.5d 复刻 WeKnora doc-content.vue「查看分块」形态）：
// 内嵌卡片列表替代旧「详情弹框 + 底部编辑条」断层布局——每卡片「片段 N + 字数」标题 +
// 正文全量展示 + 卡片内行内编辑 + 图标操作（问题/历史/定位/启停/删除，均为卡片内展开面板）。
// 停用分块整卡灰显（对齐 WeKnora chunk-item--disabled）。
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Crosshair, HelpCircle, History, Pencil, Power, Trash2 } from 'lucide-react';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBChunkItem, KBGeneratedQuestion } from './api/kbAdminApi';
import { ChunkRevisionPanel } from './ChunkRevisionPanel';
import { DocLocateView } from './DocLocateView';
import { getDocBlobUrl } from './docDownload';
import { chunkTypes, filterByType, paginate, isRevisionConflict, latestRevisionFromError, chunkTypeLabel } from './chunkListPresentation';
import { parseLocators, describeLocators } from './locatorsPresentation';
import { CHUNK_PAGE_SIZE } from './chunkListPresentation';
import { Pagination } from '../../components/common/Pagination';
import { MarkdownRenderer } from '../../components/MarkdownRenderer/MarkdownRenderer';

// ChunkListPanelProps 分块列表入参
interface ChunkListPanelProps {
  kbId: string;
  docId: string;
  // onLocate 定位上抛（31.5g：DocContentPanel 接管后切预览视图原地高亮；
  // 未传时保留内置 DocLocateView 全屏覆盖兜底）
  onLocate?: (chunk: KBChunkItem) => void;
  // sealed 封存库（历史工单库）：分块写被后端拒绝（sealedKBDenySet），
  // 不允许的操作直接隐藏按钮（2026-12-11 用户拍板）；浏览/定位/问题列表查看保留
  sealed?: boolean;
}

// tChunkType 分块类型 → 中文标签（映射在 chunkListPresentation.chunkTypeLabel，
// 全枚举 text/parent_text/image_ocr/image_caption/generated_question/summary；
// 切分策略是库/文档级配置，不落到单块类型上）
function tChunkType(v: string): string {
  return chunkTypeLabel(v);
}

// chunkSteps 分块已完成步骤键集（steps_json 容错解析；空/坏 JSON 返回空数组）
function chunkSteps(stepsJson: string | undefined): string[] {
  if (!stepsJson) return [];
  try {
    const arr = JSON.parse(stepsJson) as unknown;
    return Array.isArray(arr) ? (arr.filter((s) => typeof s === 'string') as string[]) : [];
  } catch {
    return [];
  }
}

// STEP_BADGES 步骤键 → 展示徽标（2026-12-11 用户拍板：查看分块可见每块已完成
// 哪些处理步骤——只标成功不标失败；未标记 = 该步骤未完成或失败）
const STEP_BADGES: { key: string; labelKey: string; testId: string }[] = [
  { key: 'embed', labelKey: 'knowledge.chunkStepEmbed', testId: 'chunk-step-embed' },
  { key: 'gq', labelKey: 'knowledge.chunkStepGq', testId: 'chunk-step-gq' },
  { key: 'triple', labelKey: 'knowledge.chunkStepTriple', testId: 'chunk-step-triple' },
];

export function ChunkListPanel({ kbId, docId, onLocate, sealed }: ChunkListPanelProps) {
  const { t } = useTranslation();
  const [chunks, setChunks] = useState<KBChunkItem[] | null>(null);
  const [total, setTotal] = useState(0);
  const [typeFilter, setTypeFilter] = useState('');
  const [offset, setOffset] = useState(0);
  // pageSize 每页条数（2026-12-18 反馈①：此前 CHUNK_PAGE_SIZE 写死、
  // onPageSizeChange 空实现——下拉切换 20/50/10 无效）
  const [pageSize, setPageSize] = useState(CHUNK_PAGE_SIZE);
  const [error, setError] = useState('');
  // 行内编辑态（单卡片：editingChunkId 命中即展开 textarea）
  const [editingChunkId, setEditingChunkId] = useState<string | null>(null);
  const [editingText, setEditingText] = useState('');
  const [conflictLatest, setConflictLatest] = useState<number | null>(null);
  // 卡片内展开面板：问题 / 历史（单开语义，对齐 WeKnora popup）
  const [questionsChunkId, setQuestionsChunkId] = useState<string | null>(null);
  const [questions, setQuestions] = useState<KBGeneratedQuestion[] | null>(null);
  const [generating, setGenerating] = useState(false);
  const [historyChunkId, setHistoryChunkId] = useState<string | null>(null);
  // 定位：统一 DocLocateView（31.5f 全格式）；无任何 locator 时提示不支持
  const [locateDoc, setLocateDoc] = useState<{ fileName: string; blobUrl: string; chunk: KBChunkItem } | null>(null);
  const [locateHintChunkId, setLocateHintChunkId] = useState<string | null>(null);
  // 删除确认（卡片内确认条）
  const [deleteChunkId, setDeleteChunkId] = useState<string | null>(null);

  const reload = useCallback(async () => {
    try {
      const res = await kbAdminApi.listChunks({ kb_id: kbId, doc_id: docId, offset: 0, limit: Number.MAX_SAFE_INTEGER });
      setChunks(res.chunks);
      setTotal(res.total);
      setError('');
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [kbId, docId]);

  useEffect(() => { void reload(); }, [reload]);

  const visible = useMemo(() => filterByType(chunks ?? [], typeFilter), [chunks, typeFilter]);
  const page = useMemo(() => paginate(visible, offset, pageSize), [visible, offset, pageSize]);
  const types = useMemo(() => chunkTypes(chunks ?? []), [chunks]);

  // 2026-12-18 反馈②：过滤/删除使结果缩水时把当前页钳回有效范围——
  // 此前 offset 不重置不钳制，非首页点类型过滤切到空区间恒「无结果」
  useEffect(() => {
    const totalPages = Math.max(1, Math.ceil(visible.length / pageSize));
    const curPage = Math.floor(offset / pageSize) + 1;
    if (curPage > totalPages) setOffset((totalPages - 1) * pageSize);
  }, [visible.length, pageSize, offset]);

  // saveEdit 行内保存（乐观锁 revision；冲突提示并按 latest 重拉刷新卡片）
  const saveEdit = useCallback(async (chunk: KBChunkItem) => {
    try {
      await kbAdminApi.updateChunk({ chunk_id: chunk.id, kb_id: kbId, text: editingText, revision: chunk.revision });
      setEditingChunkId(null);
      setConflictLatest(null);
      await reload();
    } catch (e) {
      if (isRevisionConflict(e)) {
        setConflictLatest(latestRevisionFromError(e));
        const fresh = await kbAdminApi.getChunk(kbId, docId, chunk.id);
        if (fresh) {
          setChunks((cur) => (cur ?? []).map((c) => (c.id === fresh.id ? fresh : c)));
          setEditingText(fresh.text);
        }
      } else {
        setError(e instanceof Error ? e.message : String(e));
      }
    }
  }, [kbId, docId, editingText, reload]);

  const toggleEnabled = useCallback(async (chunk: KBChunkItem) => {
    try {
      const updated = await kbAdminApi.toggleChunk(kbId, chunk.id, !chunk.enabled, chunk.revision);
      setChunks((cur) => (cur ?? []).map((c) => (c.id === updated.id ? updated : c)));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [kbId]);

  const deleteChunk = useCallback(async (chunk: KBChunkItem) => {
    try {
      await kbAdminApi.deleteChunk(chunk.id);
      setDeleteChunkId(null);
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [reload]);

  // toggleQuestions 展开/收起问题面板（展开时拉取列表）
  const toggleQuestions = useCallback((chunk: KBChunkItem) => {
    if (questionsChunkId === chunk.id) { setQuestionsChunkId(null); return; }
    setQuestionsChunkId(chunk.id);
    setHistoryChunkId(null);
    setQuestions(null);
    void kbAdminApi.listQuestions(chunk.id).then(setQuestions).catch((e) => setError(String(e)));
  }, [questionsChunkId]);

  // regenerateQuestions 手动重新生成问题（30.9a 端点；成功后重拉列表）
  const regenerateQuestions = useCallback(async (chunk: KBChunkItem) => {
    setGenerating(true);
    try {
      await kbAdminApi.generateQuestions(chunk.id);
      setQuestions(await kbAdminApi.listQuestions(chunk.id));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setGenerating(false);
    }
  }, []);

  // toggleHistory 展开/收起版本历史面板
  const toggleHistory = useCallback((chunk: KBChunkItem) => {
    if (historyChunkId === chunk.id) { setHistoryChunkId(null); return; }
    setHistoryChunkId(chunk.id);
    setQuestionsChunkId(null);
  }, [historyChunkId]);

  // locate 原文定位（31.5f）：取 doc → blob URL → DocLocateView 按格式分发；
  // 无任何 locator 锚的 chunk 仍提示不支持（WeKnora 无锚引文同款降级）
  const locate = useCallback(async (chunk: KBChunkItem) => {
    setLocateHintChunkId(null);
    if (onLocate) {
      const locators = parseLocators(chunk.locators_json);
      if (locators.length === 0) { setLocateHintChunkId(chunk.id); return; }
      onLocate(chunk);
      return;
    }
    const locators = parseLocators(chunk.locators_json);
    if (locators.length === 0) {
      setLocateHintChunkId(chunk.id);
      return;
    }
    try {
      const doc = await kbAdminApi.getDoc(docId);
      const url = await getDocBlobUrl(doc.final_path ?? '');
      setLocateDoc({ fileName: doc.file_name, blobUrl: url, chunk });
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [docId, onLocate]);

  const startEdit = useCallback((chunk: KBChunkItem) => {
    setEditingChunkId(chunk.id);
    setEditingText(chunk.text);
    setConflictLatest(null);
    setQuestionsChunkId(null);
    setHistoryChunkId(null);
  }, []);

  return (
    <div className="chunk-list flex flex-1 flex-col min-h-0" data-testid="chunk-list">
      <div className="chunk-list__toolbar flex items-center gap-1 border-b px-4 py-1.5 text-xs">
        <span className="text-text-secondary">{t('knowledge.chunkTotal', { total })}</span>
        <button
          key="" type="button"
          className={`rounded px-2 py-0.5 ${typeFilter === '' ? 'bg-blue-500 text-white' : 'border'}`}
          data-testid="chunk-type-all" onClick={() => { setTypeFilter(''); setOffset(0); }}
        >
          {t('knowledge.docStatus.all')}
        </button>
        {types.map((ty) => (
          <button
            key={ty} type="button"
            className={`rounded px-2 py-0.5 ${typeFilter === ty ? 'bg-blue-500 text-white' : 'border'}`}
            data-testid={`chunk-type-${ty}`} onClick={() => { setTypeFilter(ty); setOffset(0); }}
          >
            {tChunkType(ty)}
          </button>
        ))}
        {error && <span className="chunk-list__error text-red-500" data-testid="chunk-list-error">{error}</span>}
      </div>
      <div className="chunk-list__body flex-1 overflow-y-auto px-4 py-2" data-testid="chunk-list-body">
        {page.items.map((c, i) => {
          const locators = parseLocators(c.locators_json);
          const locatorText = describeLocators(locators);
          const editing = editingChunkId === c.id;
          return (
            <div
              key={c.id}
              className={`kb-chunk-card mb-2 rounded-lg border ${c.enabled ? '' : 'kb-chunk-card--disabled opacity-50'}`}
              data-testid={`chunk-item-${c.id}`}
              data-enabled={c.enabled}
            >
              {/* 卡片头：片段 N + 类型/字数 meta + 右侧图标操作（WeKnora chunk-header 形态） */}
              <div className="kb-chunk-card__header flex items-center gap-2 px-3 py-1.5 text-xs text-text-secondary">
                <span className="font-medium text-text" data-testid={`chunk-index-${c.id}`}>
                  {t('knowledge.chunkSegment', { n: offset + i + 1 })}
                </span>
                <span className="rounded bg-secondary px-1.5 py-0.5">{tChunkType(c.chunk_type)}</span>
                {/* 31.5m：对齐 WeKnora chunk-meta「N 字符 · ~M tokens」；rev 移入历史版本弹窗 */}
                <span>{t('knowledge.chunkWordCount', { n: c.text.length })} · ~{Math.max(1, Math.ceil(c.text.length / 1.6))} tok</span>
                <span className={c.enabled ? 'text-green-600' : 'text-orange-500'}>
                  {c.enabled ? t('knowledge.chunkEnabled') : t('knowledge.chunkDisabled')}
                </span>
                {/* 步骤徽标（只标成功：embed/gq/triple；未标记=未完成或失败） */}
                <div className="flex items-center gap-1" data-testid={`chunk-steps-${c.id}`}>
                  {STEP_BADGES.filter((b) => chunkSteps(c.steps_json).includes(b.key)).map((b) => (
                    <span key={b.key} className="rounded bg-green-50 px-1.5 py-0.5 text-green-700 dark:bg-green-900" data-testid={`${b.testId}-${c.id}`}>
                      ✓ {t(b.labelKey)}
                    </span>
                  ))}
                </div>
                <div className="kb-chunk-card__actions ml-auto flex items-center gap-0.5">
                  {/* sealed（历史工单库）分块写被后端拒绝（sealedKBDenySet），写操作直接隐藏；
                      问题/历史面板保留只读查看（列表拉取），面板内的写按钮单独隐藏 */}
                  {!sealed && (
                    <button type="button" className="kb-icon-btn" data-testid={`chunk-edit-${c.id}`} title={t('knowledge.chunkEditAction')} onClick={() => startEdit(c)}>
                      <Pencil size={14} strokeWidth={1.5} aria-hidden="true" />
                    </button>
                  )}
                  <button type="button" className="kb-icon-btn" data-testid={`chunk-questions-${c.id}`} title={t('knowledge.generatedQuestions')} onClick={() => toggleQuestions(c)}>
                    <HelpCircle size={14} strokeWidth={1.5} aria-hidden="true" />
                  </button>
                  <button type="button" className="kb-icon-btn" data-testid={`chunk-revisions-btn-${c.id}`} title={t('knowledge.chunkRevisions')} onClick={() => toggleHistory(c)}>
                    <History size={14} strokeWidth={1.5} aria-hidden="true" />
                  </button>
                  <button type="button" className="kb-icon-btn" data-testid={`chunk-locate-${c.id}`} title={t('knowledge.chunkLocate')} onClick={() => void locate(c)}>
                    <Crosshair size={14} strokeWidth={1.5} aria-hidden="true" />
                  </button>
                  {!sealed && (
                    <>
                      <button
                        type="button" className="kb-icon-btn"
                        data-testid={`chunk-toggle-${c.id}`}
                        title={c.enabled ? t('knowledge.chunkDisableTip') : t('knowledge.chunkEnableTip')}
                        onClick={() => void toggleEnabled(c)}
                      >
                        <Power size={14} strokeWidth={1.5} aria-hidden="true" className={c.enabled ? 'text-green-600' : ''} />
                      </button>
                      <button type="button" className="kb-icon-btn text-red-500" data-testid={`chunk-delete-${c.id}`} title={t('knowledge.chunkDelete')} onClick={() => setDeleteChunkId(c.id)}>
                        <Trash2 size={14} strokeWidth={1.5} aria-hidden="true" />
                      </button>
                    </>
                  )}
                </div>
              </div>
              {/* 卡片体：正文全量展示（编辑态切行内 textarea） */}
              {editing ? (
                <div className="px-3 pb-2">
                  <textarea
                    className="h-28 w-full rounded border p-2 text-sm" data-testid={`chunk-edit-text-${c.id}`}
                    value={editingText} onChange={(e) => setEditingText(e.target.value)}
                  />
                  {conflictLatest !== null && (
                    <div className="mt-1 text-xs text-orange-600" data-testid="chunk-edit-conflict">
                      {t('knowledge.revisionConflict', { latest: conflictLatest })}
                    </div>
                  )}
                  <div className="mt-1.5 flex gap-2">
                    <button type="button" className="rounded border bg-blue-500 px-2.5 py-0.5 text-xs text-white" data-testid={`chunk-edit-save-${c.id}`} onClick={() => void saveEdit(c)}>
                      {t('knowledge.chunkSave')}
                    </button>
                    <button type="button" className="rounded border px-2.5 py-0.5 text-xs" data-testid={`chunk-edit-cancel-${c.id}`} onClick={() => setEditingChunkId(null)}>
                      {t('knowledge.uploadCancel')}
                    </button>
                  </div>
                </div>
              ) : (
                /* 2026-12-15 批：正文含 kbimg:// 占位时经 MarkdownRenderer 渲染为图片
                   （检索命中面板同款口径）；纯文本块保持既有 whitespace 面板 */
                (c.text ?? '').includes('kbimg://') ? (
                  <div className="kb-chunk-card__text px-3 pb-2 text-sm" data-testid={`chunk-text-${c.id}`}>
                    <MarkdownRenderer content={c.text} />
                  </div>
                ) : (
                  <div className="kb-chunk-card__text whitespace-pre-wrap [overflow-wrap:anywhere] px-3 pb-2 text-sm" data-testid={`chunk-text-${c.id}`}>{c.text}</div>
                )
              )}
              {/* 卡片脚：定位描述 + 非 PDF 定位提示 */}
              {(locatorText || locateHintChunkId === c.id) && (
                <div className="border-t px-3 py-1 text-xs text-text-secondary" data-testid={`chunk-locator-${c.id}`}>
                  {locatorText && <span>{t('knowledge.locatorLabel')}：{locatorText}</span>}
                  {locateHintChunkId === c.id && (
                    <span className="text-orange-500">{t('knowledge.locateUnsupported')}</span>
                  )}
                </div>
              )}
              {/* 删除确认条 */}
              {deleteChunkId === c.id && (
                <div className="flex items-center gap-2 border-t px-3 py-1.5 text-xs" data-testid={`chunk-delete-confirm-${c.id}`}>
                  <span className="text-text-secondary">{t('knowledge.chunkDeleteConfirm')}</span>
                  <button type="button" className="rounded border border-red-300 px-2 py-0.5 text-red-600" onClick={() => void deleteChunk(c)}>
                    {t('knowledge.chunkDelete')}
                  </button>
                  <button type="button" className="rounded border px-2 py-0.5" onClick={() => setDeleteChunkId(null)}>
                    {t('knowledge.uploadCancel')}
                  </button>
                </div>
              )}
              {/* 问题面板（卡片内展开） */}
              {questionsChunkId === c.id && (
                <div className="border-t px-3 py-2 text-sm" data-testid={`chunk-questions-panel-${c.id}`}>
                  <div className="mb-1 flex items-center gap-2 text-xs text-text-secondary">
                    <span>{t('knowledge.generatedQuestions')}</span>
                    {questions && <span>({questions.length})</span>}
                    {/* sealed 封存库隐藏手动生成问题（kb.chunk.generate_questions 被拒），列表查看保留 */}
                    {!sealed && (
                      <button type="button" className="ml-auto rounded border px-2 py-0.5 text-xs" disabled={generating} data-testid={`chunk-generate-questions-${c.id}`} onClick={() => void regenerateQuestions(c)}>
                        {generating ? t('knowledge.generatingQuestions') : t('knowledge.generateQuestions')}
                      </button>
                    )}
                  </div>
                  {questions === null ? (
                    <div className="text-xs text-text-secondary">{t('common.loading')}</div>
                  ) : questions.length === 0 ? (
                    <div className="text-xs text-text-secondary">{t('knowledge.noGeneratedQuestions')}</div>
                  ) : (
                    <ul className="ml-4 list-disc text-sm">
                      {questions.map((q, qi) => <li key={qi}>{q.question}</li>)}
                    </ul>
                  )}
                </div>
              )}
              {/* 版本历史面板（卡片内展开；复用 jsdiff 对照 + 回滚链） */}
              {historyChunkId === c.id && (
                <div className="border-t px-3 py-2" data-testid={`chunk-history-${c.id}`}>
                  <ChunkRevisionPanel
                    chunk={c}
                    sealed={sealed}
                    onReverted={(updated) => {
                      setChunks((cur) => (cur ?? []).map((x) => (x.id === updated.id ? updated : x)));
                      setHistoryChunkId(null);
                      void reload();
                    }}
                  />
                </div>
              )}
            </div>
          );
        })}
      </div>
      <Pagination
        className="chunk-list__pager border-t px-4 py-1.5 text-xs"
        page={Math.floor(offset / pageSize) + 1}
        totalPages={Math.max(1, Math.ceil(visible.length / pageSize))}
        total={visible.length}
        pageSize={pageSize}
        onPageChange={(p) => setOffset((p - 1) * pageSize)}
        onPageSizeChange={(n) => { setPageSize(n); setOffset(0); }}
      />
      {locateDoc && (
        <DocLocateView
          blobUrl={locateDoc.blobUrl}
          fileName={locateDoc.fileName}
          locators={parseLocators(locateDoc.chunk.locators_json)}
          scope={locateDoc.chunk.text}
          onClose={() => setLocateDoc(null)}
        />
      )}
    </div>
  );
}
