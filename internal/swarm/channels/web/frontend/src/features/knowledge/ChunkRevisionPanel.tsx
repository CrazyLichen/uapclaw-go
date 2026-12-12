// ChunkRevisionPanel 版本历史对照面板（30.8 spec §4.2）：
// jsdiff 词级对照渲染（红删绿增）+ 回滚到此版本。
import { useCallback, useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBChunkItem, KBChunkRevision } from './api/kbAdminApi';
import { diffRevisions, pickDefaultPair, revisionText } from './chunkRevisionPresentation';
import type { RevisionDiffSpan } from './chunkRevisionPresentation';

// ChunkRevisionPanelProps 版本面板入参
interface ChunkRevisionPanelProps {
  chunk: KBChunkItem;
  // sealed 封存库（历史工单库）：kb.chunk.revert 被后端拒绝，回滚按钮直接隐藏（对照查看保留）
  sealed?: boolean;
  // onReverted 回滚成功回调（父层刷新）
  onReverted: (chunk: KBChunkItem) => void;
}

// DiffSpans 渲染对照片段
function DiffSpans({ spans }: { spans: RevisionDiffSpan[] }) {
  return (
    <div className="chunk-rev__diff whitespace-pre-wrap [overflow-wrap:anywhere] text-xs" data-testid="chunk-rev-diff">
      {spans.map((s, i) =>
        s.added ? (
          <ins key={i} className="bg-green-100 text-green-800 no-underline dark:bg-green-900">{s.value}</ins>
        ) : s.removed ? (
          <del key={i} className="bg-red-100 text-red-700 dark:bg-red-900">{s.value}</del>
        ) : (
          <span key={i}>{s.value}</span>
        ),
      )}
    </div>
  );
}

export function ChunkRevisionPanel({ chunk, sealed, onReverted }: ChunkRevisionPanelProps) {
  const { t } = useTranslation();
  const [revisions, setRevisions] = useState<KBChunkRevision[] | null>(null);
  const [selectedRev, setSelectedRev] = useState<number | null>(null);
  const [error, setError] = useState('');
  const [reverting, setReverting] = useState(false);

  useEffect(() => {
    void kbAdminApi.listRevisions(chunk.id, 20)
      .then((revs) => {
        setRevisions(revs);
        const pair = pickDefaultPair(revs);
        setSelectedRev(pair ? pair[0].revision : null);
      })
      .catch((e) => setError(String(e)));
  }, [chunk.id]);

  const handleRevert = useCallback(async () => {
    if (selectedRev === null) return;
    setReverting(true);
    try {
      const updated = await kbAdminApi.revertChunk(chunk.id, selectedRev);
      onReverted(updated);
    } catch (e) {
      setError(String(e));
    } finally {
      setReverting(false);
    }
  }, [chunk.id, selectedRev, onReverted]);

  if (revisions === null) {
    return <div className="text-xs text-text-secondary" data-testid="chunk-rev-loading">{error || '…'}</div>;
  }
  if (revisions.length < 2) {
    return <div className="text-xs text-text-secondary" data-testid="chunk-rev-empty">{t('knowledge.revisionNotEnough')}</div>;
  }
  const pair = pickDefaultPair(revisions)!;
  const prev = selectedRev !== null ? revisions.find((r) => r.revision === selectedRev) ?? pair[0] : pair[0];
  const spans = diffRevisions(revisionText(prev), revisionText(pair[1]));
  return (
    <div className="chunk-rev mt-2 flex flex-col gap-2 border-t pt-2" data-testid="chunk-revision-panel">
      <div className="chunk-rev__list flex flex-wrap gap-1 text-xs">
        {revisions.map((r) => (
          <button
            key={r.revision} type="button"
            className={`rounded border px-2 py-0.5 ${prev.revision === r.revision ? 'bg-blue-500 text-white' : ''}`}
            data-testid={`chunk-rev-${r.revision}`}
            onClick={() => setSelectedRev(r.revision)}
          >
            rev {r.revision}
          </button>
        ))}
      </div>
      {error && <span className="text-xs text-red-500" data-testid="chunk-rev-error">{error}</span>}
      <DiffSpans spans={spans} />
      {/* sealed 封存库不允许回滚（kb.chunk.revert 被拒），对照查看保留 */}
      {!sealed && (
        <button
          type="button" className="self-start rounded border px-2 py-0.5 text-xs"
          data-testid="chunk-rev-revert" disabled={reverting || prev.revision === pair[1].revision}
          onClick={() => void handleRevert()}
        >
          {t('knowledge.revertTo', { revision: prev.revision })}
        </button>
      )}
    </div>
  );
}
