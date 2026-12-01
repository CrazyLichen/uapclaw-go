// SearchTestPanel 检索测试面板（30.8 spec §3.5）：
// 参数区（query/topK/阈值/use_generated_questions + rerank 状态提示）+ 结果卡片（相似度/来源徽标）
// + 点击弹 chunk 详情。31.5b 反馈澄清：rerank 无请求级开关（31.5a 拍板 8：配置存在性即开关，
// APIKey/BaseURL/Model 三项配齐即启用），此处展示状态提示而非可勾选项。
import { useCallback, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBChunkItem, KBSearchHit } from './api/kbAdminApi';
import { ChunkDetailModal } from './ChunkDetailModal';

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
      });
      setHits(result);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [kbId, query, topK, scoreThreshold, useGeneratedQuestions]);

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
    <div className="search-panel flex h-full flex-col gap-2 p-3" data-testid="search-panel">
      <div className="search-panel__params flex flex-col gap-2" data-testid="search-params">
        <textarea
          className="search-panel__query rounded border px-2 py-1.5 text-sm"
          data-testid="search-query"
          placeholder={t('knowledge.searchQueryPlaceholder')}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
        />
        <div className="search-panel__row flex items-center gap-2 text-xs">
          <label>
            {t('knowledge.topKPanel')}
            <input
              type="number" min={1} className="w-16 rounded border px-1 py-0.5" data-testid="search-topk"
              value={topK} onChange={(e) => setTopK(Number(e.target.value) || 1)}
            />
          </label>
          <label>
            {t('knowledge.scoreThresholdPanel')}
            <input
              type="text" className="w-16 rounded border px-1 py-0.5" data-testid="search-threshold"
              placeholder="-" value={scoreThreshold} onChange={(e) => setScoreThreshold(e.target.value)}
            />
          </label>
          {/* rerank 无请求级开关（31.5a 拍板 8：库配置三项配齐即启用），展示状态提示 */}
          <span className="opacity-60" data-testid="search-rerank-hint">
            {t('knowledge.rerankPanelHint', { defaultValue: 'Rerank 由库配置决定（端点三项配齐即启用），命中按精排分排序' })}
          </span>
          <label className="flex items-center gap-1">
            <input type="checkbox" data-testid="search-ugq" checked={useGeneratedQuestions} onChange={(e) => setUseGeneratedQuestions(e.target.checked)} />
            {t('knowledge.useGeneratedQuestionsPanel')}
          </label>
          <button
            type="button" className="search-panel__run rounded border px-3 py-0.5" data-testid="search-run"
            disabled={loading} onClick={handleSearch}
          >
            {t('knowledge.searchRun')}
          </button>
        </div>
        {error && <span className="search-panel__error text-xs text-red-500" data-testid="search-error">{error}</span>}
      </div>
      <div className="search-panel__results flex-1 overflow-y-auto" data-testid="search-results">
        {(hits ?? []).map((hit, i) => (
          <button
            key={`${hit.chunk_id}-${i}`} type="button"
            className="search-hit mb-2 flex w-full flex-col gap-1 rounded border p-2 text-left"
            data-testid={`search-hit-${i}`}
            onClick={() => void handleOpenChunk(hit)}
          >
            <div className="search-hit__meta flex items-center gap-2 text-xs">
              <span className="search-hit__score opacity-70">{t('knowledge.hitScore', { score: hit.score.toFixed(4) })}</span>
              {SOURCE_KEYS.includes(hit.source as typeof SOURCE_KEYS[number]) && (
                <span className="search-hit__source rounded bg-blue-100 px-1.5 py-0.5 text-blue-700 dark:bg-blue-900 dark:text-blue-300" data-testid={`search-hit-source-${i}`}>
                  {t(`knowledge.hitSource.${hit.source}`)}
                </span>
              )}
            </div>
            <div className="search-hit__text line-clamp-3 text-sm">{hit.text}</div>
          </button>
        ))}
        {hits !== null && hits.length === 0 && (
          <div className="search-panel__empty text-sm opacity-60" data-testid="search-empty">{t('knowledge.searchNoHits')}</div>
        )}
      </div>
      {openChunk && (
        <ChunkDetailModal chunk={openChunk} onClose={() => setOpenChunk(null)} />
      )}
    </div>
  );
}
