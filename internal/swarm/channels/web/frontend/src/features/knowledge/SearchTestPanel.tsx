// SearchTestPanel 检索测试面板（30.8 spec §3.5；31.5b 反馈：左右排版对齐文件预览）：
// 左栏 = 查询输入 + 检索参数（topK/阈值/过滤问题召回/rerank 开关/答案渲染 + 检索按钮），
// 右栏 = WeKnora 对齐结果区（摘要行「「query」匹配 N 条」+ LLM 答案区 + 逐条卡片）
// + 点击命中弹 chunk 详情（含 locators 坐标）。
// 2026-12-05 spec §2：表单收窄——rerank 改单开关（rerank_enabled，显式关闭语义）；
// 请求级 rerank 三键覆盖输入删除（回落链照旧生效）；topK 默认对齐后端常量 30。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { FilePreviewPanel } from '../../components/ui';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBChunkItem, KBSearchAnswerRef, KBSearchHit, KBSearchTestResult } from './api/kbAdminApi';
import { ChunkDetailModal } from './ChunkDetailModal';
import { DocLocateView } from './DocLocateView';
import { PanelErrorBoundary } from './PanelErrorBoundary';
import { MarkdownRenderer } from '../../components/MarkdownRenderer';
import { parseLocators, describeLocators } from './locatorsPresentation';
import { parseKbCiteHref } from '../../utils/citationMarkdown';
import { getDocBlobUrl } from './docDownload';

// SearchTestPanelProps 面板入参
interface SearchTestPanelProps {
  kbId: string;
}

// UGQTriState 过滤问题召回三态：'default'=跟随默认（不下发）/'on'/'off'
type UGQTriState = 'default' | 'on' | 'off';
// RerankTriState rerank 开关三态：'default'=跟随配置（不下发）/'on'（下发 true）/'off'（下发 false=显式跳过 rerank 腿）
type RerankTriState = 'default' | 'on' | 'off';

export function SearchTestPanel({ kbId }: SearchTestPanelProps) {
  const { t } = useTranslation();
  const [query, setQuery] = useState('');
  // 2026-12-05 spec §2.1：默认 30 对齐后端常量 defaultRetrievalTopK（修复 10≠30 脱节）
  const [topK, setTopK] = useState(30);
  const [scoreThreshold, setScoreThreshold] = useState('');
  const [ugqState, setUgqState] = useState<UGQTriState>('default');
  const [rerankState, setRerankState] = useState<RerankTriState>('default');
  const [withAnswer, setWithAnswer] = useState(true);
  // 31.5 收编批：kb.search.stream 流式消费（对齐 WK 聊天流式检索呈现——
  // 检索中 → 命中先上屏 → 答案流式生成）
  const [hits, setHits] = useState<KBSearchHit[] | null>(null);
  const [answer, setAnswer] = useState('');
  const [answerRefs, setAnswerRefs] = useState<KBSearchAnswerRef[]>([]);
  // phase：idle / searching（检索中）/ answering（命中已上屏，答案生成中）/ done
  const [phase, setPhase] = useState<'idle' | 'searching' | 'answering' | 'done'>('idle');
  const [error, setError] = useState('');
  const [elapsed, setElapsed] = useState(0);
  const unsubRef = useRef<(() => void) | null>(null);
  const [openChunk, setOpenChunk] = useState<KBChunkItem | null>(null);
  // openChunkGQ 命中详情透传的 gq 徽标/命中问题（检索测试面 gq_hit 展示）
  const [openChunkGQ, setOpenChunkGQ] = useState<{ gqHit: boolean; questions?: string[] } | null>(null);
  // 31.5d：命中详情弹层标题用来源文件名（KBChunkItem 无 file_name，随命中暂存）
  const [openChunkFileName, setOpenChunkFileName] = useState('');
  // 31.5h：命中正文展开态
  const [expandedHits, setExpandedHits] = useState<Set<number>>(new Set());
  // 2026-12-05 spec §2.2：答案引用徽标点击 → 高亮对应 chunk 卡片
  const [highlightRef, setHighlightRef] = useState<number | null>(null);
  // 31.5f：命中卡片点击 → 统一原文定位查看器（方案A）；片段详情经查看器头部按钮
  const [locate, setLocate] = useState<{ fileName: string; blobUrl: string; hit: KBSearchHit; docId: string } | null>(null);

  const result: KBSearchTestResult | null = useMemo(
    () => (hits === null ? null : { hits, answer: answer || undefined, answer_refs: answerRefs }),
    [hits, answer, answerRefs],
  );

  // 检索中每秒累计耗时（loading 期间运转）
  useEffect(() => {
    if (phase === 'idle' || phase === 'done') { setElapsed(0); return; }
    const started = Date.now();
    const timer = window.setInterval(() => setElapsed(Math.floor((Date.now() - started) / 1000)), 1000);
    return () => window.clearInterval(timer);
  }, [phase]);

  // 卸载退订（流未终止时离开页面）
  useEffect(() => () => { unsubRef.current?.(); }, []);

  const handleSearch = useCallback(() => {
    if (!query.trim()) return;
    unsubRef.current?.();
    setHits(null);
    setAnswer('');
    setAnswerRefs([]);
    setError('');
    setPhase('searching');
    setExpandedHits(new Set());
    setHighlightRef(null);
    const threshold = scoreThreshold.trim() === '' ? undefined : Number(scoreThreshold);
    void kbAdminApi.searchStream({
      kb_id: kbId,
      query,
      top_k: topK,
      score_threshold: Number.isFinite(threshold) ? threshold : undefined,
      // 三态开关：default 不下发（跟随后端默认/回落链），显式拨动才传值
      use_generated_questions: ugqState === 'default' ? undefined : ugqState === 'on',
      rerank_enabled: rerankState === 'default' ? undefined : rerankState === 'on',
      with_answer: withAnswer,
    }, (ph, data) => {
      switch (ph) {
        case 'started':
        case 'hits':
          if (ph === 'hits') {
            setHits(data.hits ?? []);
            setPhase(withAnswer ? 'answering' : 'done');
          }
          break;
        case 'answer_delta':
          setAnswer((cur) => cur + (data.delta ?? ''));
          break;
        case 'done':
          setAnswer((cur) => data.answer || cur);
          setAnswerRefs(data.refs ?? []);
          // done 兜底携带 hits（2026-12-19）：hits 帧晚于 done 到达时仍可渲染
          if (data.hits?.length) setHits(data.hits);
          setHits((cur) => cur ?? []);
          setPhase('done');
          break;
        case 'error':
          setError(data.error ?? '检索失败');
          if (data.hits && data.hits.length > 0) setHits(data.hits);
          setPhase('done');
          break;
      }
    }).then((unsub) => { unsubRef.current = unsub; }).catch((e) => {
      setError(e instanceof Error ? e.message : String(e));
      setPhase('done');
    });
  }, [kbId, query, topK, scoreThreshold, ugqState, rerankState, withAnswer]);

  // handleRefJump 答案引用徽标 → 滚动并高亮对应 chunk 卡片
  // handleCitationJump <kb> 引用徽标点击 → 按ChunkID 跳对应 chunk 卡片
  // （对齐 WeKnora citation-kb 徽标溯源语义；2026-12-30 B2 批）
  const handleCitationJump = useCallback((chunkId: string) => {
    const idx = (result?.hits ?? []).findIndex((h) => h.chunk_id === chunkId);
    if (idx >= 0) {
      setHighlightRef(idx + 1);
      try {
        document.querySelector(`[data-testid="search-hit-${idx}"]`)?.scrollIntoView({ behavior: 'smooth', block: 'center' });
      } catch { /* ignore */ }
    }
  }, [result]);

  const handleRefJump = useCallback((ref: KBSearchAnswerRef) => {
    setHighlightRef(ref.ref);
    const idx = (result?.hits ?? []).findIndex((h) => h.chunk_id === ref.chunk_id);
    if (idx >= 0) {
      // jsdom 无 scrollIntoView 实现（vitest 渲染测试），找不到或抛错都忽略
      try {
        document.querySelector(`[data-testid="search-hit-${idx}"]`)?.scrollIntoView({ behavior: 'smooth', block: 'center' });
      } catch { /* ignore */ }
    }
  }, [result]);

  // handleOpenLocate 检索命中 → 原文定位查看器（31.5f 方案A：doc blob + DocLocateView）
  const handleOpenLocate = useCallback(async (hit: KBSearchHit) => {
    if (!hit.doc_id) return;
    setOpenChunkFileName(hit.file_name ?? '');
    try {
      const doc = await kbAdminApi.getDoc(hit.doc_id);
      // final_path 缺失回退 file_name（对齐 DocContentPanel；空路径会拉到异常 blob → 乱码/白屏）
      const url = await getDocBlobUrl(doc.final_path || doc.file_name);
      setLocate({ fileName: doc.file_name, blobUrl: url, hit, docId: hit.doc_id });
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, []);

  // handleOpenChunkFromViewer 定位查看器「片段详情」入口（kb.chunk.list 全量过滤）
  const handleOpenChunkFromViewer = useCallback(async (hit: KBSearchHit) => {
    if (!hit.doc_id || !hit.chunk_id) return;
    try {
      const chunk = await kbAdminApi.getChunk(kbId, hit.doc_id, hit.chunk_id);
      if (chunk) {
        setOpenChunk(chunk);
        setOpenChunkGQ({ gqHit: hit.gq_hit === true, questions: hit.questions });
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [kbId]);

  return (
    <>
      {/* 左右排版对齐文件预览：左=输入+参数（296px 侧栏），右=结果列表 */}
      <FilePreviewPanel
        testId="search-panel"
        className="search-panel"
        left={
          <div className="flex flex-col gap-2 p-3" data-testid="search-params">
            <textarea
              className="search-panel__query min-h-24 rounded border px-2 py-1.5 text-sm"
              data-testid="search-query"
              placeholder={t('knowledge.searchQueryPlaceholder')}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            <label className="flex flex-col gap-1 text-xs">
              {t('knowledge.topKPanel')}
              <input
                type="number" min={1} className="rounded border px-1 py-0.5" data-testid="search-topk"
                value={topK} onChange={(e) => setTopK(Number(e.target.value) || 1)}
              />
            </label>
            <label className="flex flex-col gap-1 text-xs">
              {t('knowledge.scoreThresholdPanel')}
              <input
                type="text" className="rounded border px-1 py-0.5" data-testid="search-threshold"
                placeholder="-" value={scoreThreshold} onChange={(e) => setScoreThreshold(e.target.value)}
              />
            </label>
            {/* 2026-12-05 spec §2.1：过滤问题召回三态（default=跟随默认不下发） */}
            <label className="flex flex-col gap-1 text-xs">
              {t('knowledge.useGeneratedQuestionsPanel')}
              <select className="rounded border px-1 py-0.5" data-testid="search-ugq" value={ugqState}
                onChange={(e) => setUgqState(e.target.value as UGQTriState)}>
                <option value="default">{t('knowledge.triStateDefault', { defaultValue: '跟随默认' })}</option>
                <option value="on">{t('knowledge.triStateOn', { defaultValue: '开启' })}</option>
                <option value="off">{t('knowledge.triStateOff', { defaultValue: '关闭' })}</option>
              </select>
            </label>
            {/* 2026-12-05 spec §2.1：rerank 单开关三态——off=显式跳过 rerank 腿（优先于回落链）；三键覆盖输入删除 */}
            <label className="flex flex-col gap-1 text-xs">
              {t('knowledge.searchRerankOverride', { defaultValue: '启用 rerank 精排' })}
              <select className="rounded border px-1 py-0.5" data-testid="search-rerank-toggle" value={rerankState}
                onChange={(e) => setRerankState(e.target.value as RerankTriState)}>
                <option value="default">{t('knowledge.triStateDefault', { defaultValue: '跟随默认' })}</option>
                <option value="on">{t('knowledge.triStateOn', { defaultValue: '开启' })}</option>
                <option value="off">{t('knowledge.triStateOff', { defaultValue: '关闭' })}</option>
              </select>
            </label>
            {/* 2026-12-05 spec §2.1：答案渲染开关（同步一次返回） */}
            <label className="flex items-center gap-1 text-xs">
              <input type="checkbox" data-testid="search-with-answer" checked={withAnswer} onChange={(e) => setWithAnswer(e.target.checked)} />
              {t('knowledge.searchWithAnswer', { defaultValue: '生成答案' })}
            </label>
            <button
              type="button" className="search-panel__run rounded border px-3 py-1 text-sm" data-testid="search-run"
              disabled={phase === 'searching' || phase === 'answering'} onClick={handleSearch}
            >
              {phase === 'searching' || phase === 'answering'
                ? t('knowledge.searchRunningButton', { defaultValue: '检索中…' })
                : t('knowledge.searchRun')}
            </button>
            {(phase === 'searching' || phase === 'answering') && (
              <div className="search-panel__running text-xs text-text-secondary" data-testid="search-running">
                <span data-testid="search-running-text">{t('knowledge.searchRunning', { query, defaultValue: '正在检索知识库：「{{query}}」' })}</span>
                <span className="ml-1 tabular-nums" data-testid="search-running-elapsed">{elapsed}s</span>
                {phase === 'answering' && (
                  <div className="mt-1" data-testid="search-answering-hint">{t('knowledge.searchAnswering', { defaultValue: '检索完成，正在生成答案…' })}</div>
                )}
              </div>
            )}
            {error && <span className="search-panel__error text-xs text-red-500" data-testid="search-error">{error}</span>}
          </div>
        }
        right={
          <div className="flex min-h-0 flex-1 flex-col" data-testid="search-results">
            {/* 2026-12-05 spec §2.2：摘要行对齐 WeKnora knowledgeChunksDisplay（「query」匹配 N 条） */}
            <div className="flex items-center gap-2 border-b px-3 py-2 text-sm text-text" data-testid="search-results-header">
              {hits !== null && (
                <span>
                  {t('knowledge.searchMatches', { query, count: hits.length, defaultValue: '「{{query}}」匹配 {{count}} 条' })}
                </span>
              )}
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto p-3">
              {/* 2026-12-05 spec §2.2：LLM 答案区（with_answer 同步一次返回；引用徽标点击跳对应 chunk 卡片） */}
              {result?.answer && (
                <div className="search-panel__answer mb-3 rounded border p-3 text-sm" data-testid="search-answer">
                  <div className="mb-1 text-xs font-medium text-text-secondary">{t('knowledge.searchAnswerTitle', { defaultValue: '回答' })}</div>
                  {/* 2026-12-15 批：回答走 markdown 渲染——模型回显 kbimg:// 占位时
                      图片可经网关端点展示（对齐 WeKnora 引用源 verbatim 渲染语义）；
                      2026-12-26 批：breaks 开启单换行硬换行——LLM 答案是自由文本，
                      单 \n 若按标准软换行折叠成空格会丢失全部换行结构 */}
                  <MarkdownRenderer
                    content={result.answer}
                    breaks
                    onLinkClick={(href) => {
                      const cite = parseKbCiteHref(href);
                      if (cite) {
                        handleCitationJump(cite.chunkId);
                        return true;
                      }
                      return false;
                    }}
                  />
                  {result.answer_refs && result.answer_refs.length > 0 && (
                    <div className="mt-2 flex flex-wrap gap-1">
                      {result.answer_refs.map((r) => (
                        <button key={r.ref} type="button"
                          className={highlightRef === r.ref
                            ? 'search-answer__ref rounded bg-blue-600 px-1.5 py-0.5 text-xs text-white'
                            : 'search-answer__ref rounded bg-blue-100 px-1.5 py-0.5 text-xs text-blue-700 dark:bg-blue-900 dark:text-blue-300'}
                          data-testid={`search-answer-ref-${r.ref}`} onClick={() => handleRefJump(r)}>
                          [ref-{r.ref}]
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              )}
              {(hits ?? []).map((hit, i) => {
                const locators = describeLocators(parseLocators(hit.locators));
                // 2026-12-18：rerank 后命中正文=父块（LLM 渲染上下文）；界面呈现
                // 子块走 metadata.child_text（呈现层特殊处理，缺省回落 hit.text）
                const childText = typeof (hit.metadata as Record<string, unknown> | undefined)?.child_text === 'string'
                  ? (hit.metadata as Record<string, string>).child_text
                  : undefined;
                // 31.5d：条目级命中来源（legs 精确 > 生成问题 > 模式级 source 兜底；未知值不渲染徽标）
                const LEGS_KEYS = ['vector', 'sparse', 'hybrid', 'vector+sparse', 'generated_question'] as const;
                const legsBadge = (hit.legs ?? (hit.source === 'generated_question' ? 'generated_question' : hit.source)) as typeof LEGS_KEYS[number] | '';
                const legsKnown = LEGS_KEYS.includes(legsBadge as typeof LEGS_KEYS[number]);
                return (
                  <button
                    key={`${hit.chunk_id}-${i}`} type="button"
                    className={
                      highlightRef === i + 1
                        ? 'search-hit search-hit--highlighted mb-2 flex w-full flex-col gap-1 rounded border border-blue-500 p-2 text-left ring-2 ring-blue-300'
                        : 'search-hit mb-2 flex w-full flex-col gap-1 rounded border p-2 text-left'
                    }
                    data-testid={`search-hit-${i}`}
                    onClick={() => void handleOpenLocate(hit)}
                  >
                    <div className="search-hit__meta flex flex-wrap items-center gap-2 text-xs">
                      <span className="font-medium text-text" data-testid={`search-hit-rank-${i}`}>#{i + 1}</span>
                      <span className="search-hit__score text-text" data-testid={`search-hit-score-${i}`}>
                        {t('knowledge.hitScore', { score: hit.score.toFixed(4) })}
                      </span>
                      {/* 31.5d：双路原始分（hybrid 融合标注；非 hybrid 模式缺省不显示） */}
                      {typeof hit.vector_score === 'number' && (
                        <span className="search-hit__vector-score text-text-secondary" data-testid={`search-hit-vector-${i}`}>
                          {t('knowledge.hitVectorScore', { score: hit.vector_score.toFixed(4) })}
                        </span>
                      )}
                      {typeof hit.sparse_score === 'number' && (
                        <span className="search-hit__sparse-score text-text-secondary" data-testid={`search-hit-sparse-${i}`}>
                          {t('knowledge.hitSparseScore', { score: hit.sparse_score.toFixed(4) })}
                        </span>
                      )}
                      {legsKnown && (
                        <span
                          className={
                            legsBadge === 'vector+sparse'
                              ? 'search-hit__source rounded bg-green-100 px-1.5 py-0.5 text-green-700 dark:bg-green-900 dark:text-green-300'
                              : 'search-hit__source rounded bg-blue-100 px-1.5 py-0.5 text-blue-700 dark:bg-blue-900 dark:text-blue-300'
                          }
                          data-testid={`search-hit-source-${i}`}
                        >
                          {t(`knowledge.hitSource.${legsBadge}`, { defaultValue: legsBadge })}
                        </span>
                      )}
                      {/* 2026-12-18：问题增强命中徽标（gq_hit 与 legs 两维正交并存，与徽标叠加展示） */}
                      {hit.gq_hit && (
                        <span
                          className="search-hit__gq rounded bg-purple-100 px-1.5 py-0.5 text-purple-700 dark:bg-purple-900 dark:text-purple-300"
                          data-testid={`search-hit-gq-${i}`}
                        >
                          {t('knowledge.hitGQ', { defaultValue: '生成问题命中' })}
                        </span>
                      )}
                      {/* 图扩展标志（GraphExpansion 扩展真实发生路径；回落 SimpleKB 不显示） */}
                      {hit.graph_expanded && (
                        <span
                          className="search-hit__graph rounded bg-purple-100 px-1.5 py-0.5 text-purple-700 dark:bg-purple-900 dark:text-purple-300"
                          data-testid={`search-hit-graph-${i}`}
                        >
                          {t('knowledge.hitGraphExpanded', { defaultValue: '图扩展' })}
                        </span>
                      )}
                      {/* 命中三元组溯源（stampSourceTriples：经三元组扩回的 chunk 挂其锚定三元组） */}
                      {hit.graph_source_triples && hit.graph_source_triples.length > 0 && (
                        <span
                          className="search-hit__triples text-text-secondary"
                          data-testid={`search-hit-triples-${i}`}
                          title={hit.graph_source_triples.map((tr) => `${tr.subject ?? ''} ${tr.predicate ?? ''} ${tr.object ?? ''}`).join('；')}
                        >
                          {t('knowledge.hitSourceTriples', {
                            defaultValue: '三元组: {{summary}}',
                            summary: hit.graph_source_triples.map((tr) => `${tr.subject ?? ''} ${tr.predicate ?? ''} ${tr.object ?? ''}`).join('；'),
                          })}
                        </span>
                      )}
                      {hit.file_name && (
                        <span className="rounded bg-secondary px-1.5 py-0.5 text-text-secondary" data-testid={`search-hit-doc-${i}`}>
                          {hit.file_name}
                        </span>
                      )}
                      {locators && (
                        <span className="text-text-secondary" data-testid={`search-hit-locators-${i}`}>{locators}</span>
                      )}
                    </div>
                    {/* 命中生成问题列表（gq_hit 时展示本次命中的问题） */}
                    {hit.gq_hit && hit.questions && hit.questions.length > 0 && (
                      <ul className="search-hit__questions list-disc pl-4 text-xs text-text-secondary" data-testid={`search-hit-questions-${i}`}>
                        {hit.questions.map((q) => (
                          <li key={q}>{q}</li>
                        ))}
                      </ul>
                    )}
                    {/* 正文：默认命中子块（呈现契约）；展开切换父块全文（渲染上下文） */}
                    {/* 2026-12-14 批：命中正文含 kbimg:// 占位时经 MarkdownRenderer 渲染为图片
                        （对齐 WeKnora 引用源 verbatim 渲染语义）；纯文本命中保持既有 whitespace 面板 */}
                    {((childText ?? hit.text) ?? '').includes('kbimg://') || (hit.text ?? '').includes('kbimg://') ? (
                      <div className={expandedHits.has(i) ? 'search-hit__text text-sm' : 'search-hit__text line-clamp-3 text-sm'}>
                        <MarkdownRenderer content={expandedHits.has(i) ? hit.text : (childText ?? hit.text)} />
                      </div>
                    ) : (
                      <div className={expandedHits.has(i) ? 'search-hit__text whitespace-pre-wrap [overflow-wrap:anywhere] text-sm' : 'search-hit__text line-clamp-3 text-sm'}>{expandedHits.has(i) ? hit.text : (childText ?? hit.text)}</div>
                    )}
                    {/* 31.5h：显式双入口（WeKnora 引文即点即定位对齐）+ 正文展开切换 */}
                    <div className="flex items-center gap-2" onClick={(e) => e.stopPropagation()}>
                      <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid={`search-hit-locate-${i}`} onClick={() => void handleOpenLocate(hit)}>
                        {t('knowledge.chunkLocate')}
                      </button>
                      <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid={`search-hit-detail-${i}`} onClick={() => void handleOpenChunkFromViewer(hit)}>
                        {t('knowledge.chunkDetailTitle')}
                      </button>
                      <button type="button" className="ml-auto text-xs text-text-secondary" data-testid={`search-hit-expand-${i}`} onClick={() => setExpandedHits((cur) => { const n = new Set(cur); if (n.has(i)) { n.delete(i); } else { n.add(i); } return n; })}>
                        {expandedHits.has(i) ? t('knowledge.hitCollapse', { defaultValue: '收起' }) : (childText ? t('knowledge.hitExpandParent', { defaultValue: '展开父块全文' }) : t('knowledge.hitExpand', { defaultValue: '展开全文' }))}
                      </button>
                    </div>
                  </button>
                );
              })}
              {hits !== null && hits.length === 0 && (
                // 2026-12-05 spec §2.2：0 结果诊断提示对齐 WeKnora CLI emptyContentSearchHint
                // ——可能是无匹配，也可能是 KB 未索引完成
                <div className="search-panel__empty text-sm text-text-secondary" data-testid="search-empty">
                  {t('knowledge.searchNoHits')}
                  <div className="mt-1 text-xs text-text-secondary" data-testid="search-empty-hint">
                    {t('knowledge.searchNoHitsHint', { defaultValue: '可能是无匹配，也可能是知识库尚未索引完成——请检查文档解析状态（parse_status）后再试。' })}
                  </div>
                </div>
              )}
            </div>
          </div>
        }
      />
      {locate && (
        <PanelErrorBoundary onClose={() => setLocate(null)} resetKey={`${locate.docId}-${locate.hit.chunk_id}`}>
          <DocLocateView
            blobUrl={locate.blobUrl}
            fileName={locate.fileName}
            locators={parseLocators(locate.hit.locators)}
            scope={typeof (locate.hit.metadata as Record<string, unknown> | undefined)?.child_text === 'string'
              ? (locate.hit.metadata as Record<string, string>).child_text
              : locate.hit.text}
            sentence={query}
            onOpenDetail={() => void handleOpenChunkFromViewer(locate.hit)}
            onClose={() => setLocate(null)}
          />
        </PanelErrorBoundary>
      )}
      {openChunk && (
        <PanelErrorBoundary onClose={() => { setOpenChunk(null); setOpenChunkGQ(null); }} resetKey={openChunk.id}>
          <ChunkDetailModal
            chunk={openChunk}
            title={openChunkFileName ? `${t('knowledge.chunkDetailTitle')} · ${openChunkFileName}` : undefined}
            gqHit={openChunkGQ?.gqHit}
            questions={openChunkGQ?.questions}
            onClose={() => { setOpenChunk(null); setOpenChunkGQ(null); }}
          />
        </PanelErrorBoundary>
      )}
    </>
  );
}
