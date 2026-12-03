// SearchTestPanel 检索测试面板（30.8 spec §3.5；31.5b 反馈：左右排版对齐文件预览）：
// 左栏 = 查询输入 + 检索参数（topK/阈值/生成问题召回 + 检索按钮），
// 右栏 = 结果列表（头部 TopK 条数 + 逐条卡片：排名/相似度/来源徽标/来源文档名/原文定位描述/正文）
// + 点击命中弹 chunk 详情（含 locators 坐标）。
// rerank 无请求级参数（31.5a 拍板 8：库配置端点三项配齐即启用，请求级开关已删除）。
import { useCallback, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { FilePreviewPanel } from '../../components/ui';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBChunkItem, KBSearchHit } from './api/kbAdminApi';
import { ChunkDetailModal } from './ChunkDetailModal';
import { DocLocateView } from './DocLocateView';
import { parseLocators, describeLocators } from './locatorsPresentation';
import { getDocBlobUrl } from './docDownload';

// SearchTestPanelProps 面板入参
interface SearchTestPanelProps {
  kbId: string;
}

export function SearchTestPanel({ kbId }: SearchTestPanelProps) {
  const { t } = useTranslation();
  const [query, setQuery] = useState('');
  const [topK, setTopK] = useState(10);
  const [scoreThreshold, setScoreThreshold] = useState('');
  const [useGeneratedQuestions, setUseGeneratedQuestions] = useState(false);
  // 31.5b：rerank 请求级覆盖（31.5a 拍板 8 的撤销——rerank 从库配置迁移至检索
  // 测试请求级；勾选并填齐三项即按覆盖执行，不填走 config.yaml 全局段）
  const [rerankOn, setRerankOn] = useState(false);
  const [rerank, setRerank] = useState({ base_url: '', model: '', api_key: '' });
  const [hits, setHits] = useState<KBSearchHit[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [openChunk, setOpenChunk] = useState<KBChunkItem | null>(null);
  // 31.5d：命中详情弹层标题用来源文件名（KBChunkItem 无 file_name，随命中暂存）
  const [openChunkFileName, setOpenChunkFileName] = useState('');
  // 31.5h：命中正文展开态
  const [expandedHits, setExpandedHits] = useState<Set<number>>(new Set());
  // 31.5f：命中卡片点击 → 统一原文定位查看器（方案A）；片段详情经查看器头部按钮
  const [locate, setLocate] = useState<{ fileName: string; blobUrl: string; hit: KBSearchHit; docId: string } | null>(null);

  const handleSearch = useCallback(async () => {
    if (!query.trim()) return;
    setLoading(true);
    setError('');
    try {
      const threshold = scoreThreshold.trim() === '' ? undefined : Number(scoreThreshold);
      const result = await kbAdminApi.searchTest({
        kb_id: kbId,
        query,
        top_k: topK,
        score_threshold: Number.isFinite(threshold) ? threshold : undefined,
        use_generated_questions: useGeneratedQuestions,
        rerank: rerankOn && rerank.base_url && rerank.model && rerank.api_key
          ? { base_url: rerank.base_url, model: rerank.model, api_key: rerank.api_key }
          : undefined,
      });
      setHits(result);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [kbId, query, topK, scoreThreshold, useGeneratedQuestions, rerankOn, rerank]);

  // handleOpenLocate 检索命中 → 原文定位查看器（31.5f 方案A：doc blob + DocLocateView）
  const handleOpenLocate = useCallback(async (hit: KBSearchHit) => {
    if (!hit.doc_id) return;
    setOpenChunkFileName(hit.file_name ?? '');
    try {
      const doc = await kbAdminApi.getDoc(hit.doc_id);
      const url = await getDocBlobUrl(doc.final_path ?? '');
      setLocate({ fileName: doc.file_name, blobUrl: url, hit, docId: hit.doc_id });
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [kbId]);

  // handleOpenChunkFromViewer 定位查看器「片段详情」入口（kb.chunk.list 全量过滤）
  const handleOpenChunkFromViewer = useCallback(async (hit: KBSearchHit) => {
    if (!hit.doc_id || !hit.chunk_id) return;
    try {
      const chunk = await kbAdminApi.getChunk(kbId, hit.doc_id, hit.chunk_id);
      if (chunk) setOpenChunk(chunk);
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
            <label className="flex items-center gap-1 text-xs">
              <input type="checkbox" data-testid="search-ugq" checked={useGeneratedQuestions} onChange={(e) => setUseGeneratedQuestions(e.target.checked)} />
              {t('knowledge.useGeneratedQuestionsPanel')}
            </label>
            {/* 31.5b：rerank 请求级覆盖（勾选并填齐三项生效；留空走全局 config.yaml） */}
            <label className="flex items-center gap-1 text-xs">
              <input type="checkbox" data-testid="search-rerank-toggle" checked={rerankOn} onChange={(e) => setRerankOn(e.target.checked)} />
              {t('knowledge.searchRerankOverride', { defaultValue: '启用 rerank 精排（本次覆盖）' })}
            </label>
            {rerankOn && (
              <div className="flex flex-col gap-1 rounded border p-2 text-xs" data-testid="search-rerank-fields">
                <input className="rounded border px-1 py-0.5" data-testid="search-rerank-model" placeholder={t('knowledge.wizard.rerankModel')}
                  value={rerank.model} onChange={(e) => setRerank({ ...rerank, model: e.target.value })} />
                <input className="rounded border px-1 py-0.5" data-testid="search-rerank-url" placeholder={t('knowledge.wizard.rerankBaseUrl')}
                  value={rerank.base_url} onChange={(e) => setRerank({ ...rerank, base_url: e.target.value })} />
                <input className="rounded border px-1 py-0.5" type="password" data-testid="search-rerank-key" placeholder={t('knowledge.wizard.rerankApiKey')}
                  value={rerank.api_key} onChange={(e) => setRerank({ ...rerank, api_key: e.target.value })} />
              </div>
            )}
            <button
              type="button" className="search-panel__run rounded border px-3 py-1 text-sm" data-testid="search-run"
              disabled={loading} onClick={handleSearch}
            >
              {t('knowledge.searchRun')}
            </button>
            {error && <span className="search-panel__error text-xs text-red-500" data-testid="search-error">{error}</span>}
          </div>
        }
        right={
          <div className="flex min-h-0 flex-1 flex-col" data-testid="search-results">
            <div className="flex items-center gap-2 border-b px-3 py-2 text-sm text-text" data-testid="search-results-header">
              <span>{t('knowledge.searchResultsCount', { count: hits?.length ?? 0, defaultValue: 'TopK 命中 {{count}} 条' })}</span>
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto p-3">
              {(hits ?? []).map((hit, i) => {
                const locators = describeLocators(parseLocators(hit.locators));
                // 31.5d：条目级命中来源（legs 精确 > 生成问题 > 模式级 source 兜底；未知值不渲染徽标）
                const LEGS_KEYS = ['vector', 'sparse', 'hybrid', 'vector+sparse', 'generated_question'] as const;
                const legsBadge = (hit.legs ?? (hit.source === 'generated_question' ? 'generated_question' : hit.source)) as typeof LEGS_KEYS[number] | '';
                const legsKnown = LEGS_KEYS.includes(legsBadge as typeof LEGS_KEYS[number]);
                return (
                  <button
                    key={`${hit.chunk_id}-${i}`} type="button"
                    className="search-hit mb-2 flex w-full flex-col gap-1 rounded border p-2 text-left"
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
                      {hit.file_name && (
                        <span className="rounded bg-secondary px-1.5 py-0.5 text-text-secondary" data-testid={`search-hit-doc-${i}`}>
                          {hit.file_name}
                        </span>
                      )}
                      {locators && (
                        <span className="text-text-secondary" data-testid={`search-hit-locators-${i}`}>{locators}</span>
                      )}
                    </div>
                    <div className={expandedHits.has(i) ? 'search-hit__text whitespace-pre-wrap text-sm' : 'search-hit__text line-clamp-3 text-sm'}>{hit.text}</div>
                    {/* 31.5h：显式双入口（WeKnora 引文即点即定位对齐）+ 正文展开切换 */}
                    <div className="flex items-center gap-2" onClick={(e) => e.stopPropagation()}>
                      <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid={`search-hit-locate-${i}`} onClick={() => void handleOpenLocate(hit)}>
                        {t('knowledge.chunkLocate')}
                      </button>
                      <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid={`search-hit-detail-${i}`} onClick={() => void handleOpenChunkFromViewer(hit)}>
                        {t('knowledge.chunkDetailTitle')}
                      </button>
                      <button type="button" className="ml-auto text-xs text-text-secondary" data-testid={`search-hit-expand-${i}`} onClick={() => setExpandedHits((cur) => { const n = new Set(cur); if (n.has(i)) { n.delete(i); } else { n.add(i); } return n; })}>
                        {expandedHits.has(i) ? t('knowledge.hitCollapse', { defaultValue: '收起' }) : t('knowledge.hitExpand', { defaultValue: '展开全文' })}
                      </button>
                    </div>
                  </button>
                );
              })}
              {hits !== null && hits.length === 0 && (
                <div className="search-panel__empty text-sm text-text-secondary" data-testid="search-empty">{t('knowledge.searchNoHits')}</div>
              )}
            </div>
          </div>
        }
      />
      {locate && (
        <DocLocateView
          blobUrl={locate.blobUrl}
          fileName={locate.fileName}
          locators={parseLocators(locate.hit.locators)}
          scope={locate.hit.text}
          sentence={query}
          onOpenDetail={() => void handleOpenChunkFromViewer(locate.hit)}
          onClose={() => setLocate(null)}
        />
      )}
      {openChunk && (
        <ChunkDetailModal
          chunk={openChunk}
          title={openChunkFileName ? `${t('knowledge.chunkDetailTitle')} · ${openChunkFileName}` : undefined}
          onClose={() => setOpenChunk(null)}
        />
      )}
    </>
  );
}
