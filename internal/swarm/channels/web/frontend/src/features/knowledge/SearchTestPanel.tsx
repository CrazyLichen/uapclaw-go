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
import { parseLocators, describeLocators } from './locatorsPresentation';

// SearchTestPanelProps 面板入参
interface SearchTestPanelProps {
  kbId: string;
}

// SOURCE_BADGES 召回来源徽标 key（对齐 SearchHit.Source：vector/sparse/hybrid/generated_question）
const SOURCE_KEYS = ['vector', 'sparse', 'hybrid', 'generated_question'] as const;

export function SearchTestPanel({ kbId }: SearchTestPanelProps) {
  const { t } = useTranslation();
  const [query, setQuery] = useState('');
  const [topK, setTopK] = useState(5);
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

  // handleOpenChunk 检索命中 → chunk 详情弹层（kb.chunk.list 全量过滤实现）
  const handleOpenChunk = useCallback(async (hit: KBSearchHit) => {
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
            <div className="flex items-center gap-2 border-b px-3 py-2 text-sm text-text-muted" data-testid="search-results-header">
              {t('knowledge.searchResultsCount', { count: hits?.length ?? 0, defaultValue: 'TopK 命中 {{count}} 条' })}
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto p-3">
              {(hits ?? []).map((hit, i) => {
                const locators = describeLocators(parseLocators(hit.locators));
                return (
                  <button
                    key={`${hit.chunk_id}-${i}`} type="button"
                    className="search-hit mb-2 flex w-full flex-col gap-1 rounded border p-2 text-left"
                    data-testid={`search-hit-${i}`}
                    onClick={() => void handleOpenChunk(hit)}
                  >
                    <div className="search-hit__meta flex flex-wrap items-center gap-2 text-xs">
                      <span className="font-medium opacity-70" data-testid={`search-hit-rank-${i}`}>#{i + 1}</span>
                      <span className="search-hit__score opacity-70">{t('knowledge.hitScore', { score: hit.score.toFixed(4) })}</span>
                      {SOURCE_KEYS.includes(hit.source as typeof SOURCE_KEYS[number]) && (
                        <span className="search-hit__source rounded bg-blue-100 px-1.5 py-0.5 text-blue-700 dark:bg-blue-900 dark:text-blue-300" data-testid={`search-hit-source-${i}`}>
                          {t(`knowledge.hitSource.${hit.source}`)}
                        </span>
                      )}
                      {hit.file_name && (
                        <span className="rounded bg-secondary px-1.5 py-0.5 text-text-secondary" data-testid={`search-hit-doc-${i}`}>
                          {hit.file_name}
                        </span>
                      )}
                      {locators && (
                        <span className="opacity-60" data-testid={`search-hit-locators-${i}`}>{locators}</span>
                      )}
                    </div>
                    <div className="search-hit__text line-clamp-3 text-sm">{hit.text}</div>
                  </button>
                );
              })}
              {hits !== null && hits.length === 0 && (
                <div className="search-panel__empty text-sm opacity-60" data-testid="search-empty">{t('knowledge.searchNoHits')}</div>
              )}
            </div>
          </div>
        }
      />
      {openChunk && (
        <ChunkDetailModal chunk={openChunk} onClose={() => setOpenChunk(null)} />
      )}
    </>
  );
}
