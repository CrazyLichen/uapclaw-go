// ChunkListPanel 分块列表面板（30.8 spec §4.2）：
// 分页 + 类型过滤 + chunk 卡片 → ChunkDetailModal 全操作（编辑乐观锁/启停/删除/生成问题/版本历史）。
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBChunkItem, KBGeneratedQuestion } from './api/kbAdminApi';
import { ChunkDetailModal } from './ChunkDetailModal';
import { ChunkRevisionPanel } from './ChunkRevisionPanel';
import { PdfPreview } from './PdfPreview';
import { getDocBlobUrl } from './docDownload';
import { chunkTypes, filterByType, paginate, isRevisionConflict, latestRevisionFromError } from './chunkListPresentation';
import { parseLocators, pdfPageOf } from './locatorsPresentation';
import { CHUNK_PAGE_SIZE } from './chunkListPresentation';

// ChunkListPanelProps 分块列表入参
interface ChunkListPanelProps {
  kbId: string;
  docId: string;
}

export function ChunkListPanel({ kbId, docId }: ChunkListPanelProps) {
  const { t } = useTranslation();
  const [chunks, setChunks] = useState<KBChunkItem[] | null>(null);
  const [total, setTotal] = useState(0);
  const [typeFilter, setTypeFilter] = useState('');
  const [offset, setOffset] = useState(0);
  const [openChunk, setOpenChunk] = useState<KBChunkItem | null>(null);
  const [editingText, setEditingText] = useState('');
  const [questions, setQuestions] = useState<KBGeneratedQuestion[] | null>(null);
  const [showRevisions, setShowRevisions] = useState(false);
  const [pdfUrl, setPdfUrl] = useState('');
  const [error, setError] = useState('');
  const [conflictLatest, setConflictLatest] = useState<number | null>(null);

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
  const page = useMemo(() => paginate(visible, offset), [visible, offset]);
  const types = useMemo(() => chunkTypes(chunks ?? []), [chunks]);

  // openDetail 打开详情弹层并加载生成问题
  const openDetail = useCallback((chunk: KBChunkItem) => {
    setOpenChunk(chunk);
    setEditingText(chunk.text);
    setQuestions(null);
    setShowRevisions(false);
    setConflictLatest(null);
    void kbAdminApi.listQuestions(chunk.id).then(setQuestions).catch((e) => setError(String(e)));
  }, []);

  // saveEdit inline 编辑（乐观锁 revision；冲突提示并按 latest_revision 刷新）
  const saveEdit = useCallback(async () => {
    if (!openChunk) return;
    try {
      const updated = await kbAdminApi.updateChunk({ chunk_id: openChunk.id, kb_id: kbId, text: editingText, revision: openChunk.revision });
      setOpenChunk(updated);
      setConflictLatest(null);
      await reload();
    } catch (e) {
      if (isRevisionConflict(e)) {
        setConflictLatest(latestRevisionFromError(e));
        // 冲突：按最新 revision 重拉 chunk 刷新弹层
        const fresh = await kbAdminApi.getChunk(kbId, docId, openChunk.id);
        if (fresh) { setOpenChunk(fresh); setEditingText(fresh.text); }
      } else {
        setError(e instanceof Error ? e.message : String(e));
      }
    }
  }, [openChunk, kbId, editingText, reload, docId]);

  const toggleEnabled = useCallback(async () => {
    if (!openChunk) return;
    try {
      const updated = await kbAdminApi.toggleChunk(kbId, openChunk.id, !openChunk.enabled, openChunk.revision);
      setOpenChunk(updated);
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [openChunk, kbId, reload]);

  const deleteChunk = useCallback(async () => {
    if (!openChunk) return;
    try {
      await kbAdminApi.deleteChunk(openChunk.id);
      setOpenChunk(null);
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [openChunk, reload]);

  // 30.9a：手动生成分块问题（kb.chunk.generate_questions，成功后重拉问题列表）
  const generateQuestions = useCallback(async () => {
    if (!openChunk) return;
    try {
      await kbAdminApi.generateQuestions(openChunk.id);
      setQuestions(await kbAdminApi.listQuestions(openChunk.id));
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [openChunk, reload]);

  // locate 原文定位：pdf 文档打开 PdfPreview（blob 缓存复用）；其余由弹层描述文字承担
  const locate = useCallback(async () => {
    if (!openChunk) return;
    const locators = parseLocators(openChunk.locators_json);
    const page = pdfPageOf(locators);
    if (page <= 0) return;
    try {
      // 从文档取 final_path（复用 docDownload 缓存）
      const doc = await kbAdminApi.getDoc(docId);
      const url = await getDocBlobUrl(doc.final_path ?? '');
      setPdfUrl(url);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [openChunk, docId]);

  return (
    <div className="chunk-list flex flex-1 flex-col min-h-0" data-testid="chunk-list">
      <div className="chunk-list__toolbar flex items-center gap-1 border-b px-4 py-1.5 text-xs">
        <span className="opacity-60">{t('knowledge.chunkTotal', { total })}</span>
        <button
          key="" type="button"
          className={`rounded px-2 py-0.5 ${typeFilter === '' ? 'bg-blue-500 text-white' : 'border'}`}
          data-testid="chunk-type-all" onClick={() => setTypeFilter('')}
        >
          {t('knowledge.docStatus.all')}
        </button>
        {types.map((ty) => (
          <button
            key={ty} type="button"
            className={`rounded px-2 py-0.5 ${typeFilter === ty ? 'bg-blue-500 text-white' : 'border'}`}
            data-testid={`chunk-type-${ty}`} onClick={() => setTypeFilter(ty)}
          >
            {ty}
          </button>
        ))}
        {error && <span className="chunk-list__error text-red-500" data-testid="chunk-list-error">{error}</span>}
      </div>
      <div className="chunk-list__body flex-1 overflow-y-auto" data-testid="chunk-list-body">
        {page.items.map((c) => (
          <button
            key={c.id} type="button"
            className="chunk-item flex w-full flex-col gap-0.5 border-b px-4 py-2 text-left"
            data-testid={`chunk-item-${c.id}`}
            onClick={() => openDetail(c)}
          >
            <div className="chunk-item__meta flex items-center gap-2 text-xs opacity-70">
              <span className="rounded bg-gray-100 px-1.5 dark:bg-gray-800">{c.chunk_type}</span>
              <span>rev {c.revision}</span>
              <span>{c.enabled ? t('knowledge.chunkEnabled') : t('knowledge.chunkDisabled')}</span>
            </div>
            <div className="chunk-item__text line-clamp-2 text-sm">{c.text}</div>
          </button>
        ))}
      </div>
      <div className="chunk-list__pager flex items-center gap-2 border-t px-4 py-1.5 text-xs" data-testid="chunk-pager">
        <button type="button" className="rounded border px-2 py-0.5" data-testid="chunk-prev" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - CHUNK_PAGE_SIZE))}>
          {t('knowledge.prev')}
        </button>
        <span>{t('knowledge.chunkPageInfo', { from: Math.min(offset + 1, visible.length), to: Math.min(offset + CHUNK_PAGE_SIZE, visible.length), total: visible.length })}</span>
        <button type="button" className="rounded border px-2 py-0.5" data-testid="chunk-next" disabled={!page.hasMore} onClick={() => setOffset(offset + CHUNK_PAGE_SIZE)}>
          {t('knowledge.next')}
        </button>
      </div>
      {openChunk && !pdfUrl && (
        <ChunkDetailModal
          chunk={openChunk}
          onClose={() => { setOpenChunk(null); setShowRevisions(false); }}
          actions={
            <>
              <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="chunk-toggle" onClick={() => void toggleEnabled()}>
                {openChunk.enabled ? t('knowledge.chunkDisableAction') : t('knowledge.chunkEnableAction')}
              </button>
              <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="chunk-revisions-btn" onClick={() => setShowRevisions(true)}>
                {t('knowledge.chunkRevisions')}
              </button>
              <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="chunk-locate" onClick={() => void locate()}>
                {t('knowledge.chunkLocate')}
              </button>
              <button type="button" className="rounded border border-red-300 px-2 py-0.5 text-xs text-red-600" data-testid="chunk-delete" onClick={() => void deleteChunk()}>
                {t('knowledge.chunkDelete')}
              </button>
              {showRevisions && <ChunkRevisionPanel chunk={openChunk} onReverted={(c) => { setOpenChunk(c); setShowRevisions(false); void reload(); }} />}
            </>
          }
        >
        </ChunkDetailModal>
      )}
      {openChunk && pdfUrl && (
        <PdfPreview blobUrl={pdfUrl} locators={parseLocators(openChunk.locators_json)} onClose={() => setPdfUrl('')} />
      )}
      {/* inline 编辑区（弹层 actions 内不易放 textarea，独立在弹层下方） */}
      {openChunk && !pdfUrl && (
        <div className="chunk-edit fixed inset-x-0 bottom-0 z-50 mx-auto flex w-[560px] max-w-[90vw] flex-col gap-2 border bg-white p-3 dark:bg-gray-900" data-testid="chunk-edit-bar">
          <textarea
            className="h-24 rounded border p-2 text-sm" data-testid="chunk-edit-text"
            value={editingText} onChange={(e) => setEditingText(e.target.value)}
          />
          {conflictLatest !== null && (
            <span className="text-xs text-orange-600" data-testid="chunk-edit-conflict">
              {t('knowledge.revisionConflict', { latest: conflictLatest })}
            </span>
          )}
          <div className="flex gap-2">
            <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="chunk-edit-save" onClick={() => void saveEdit()}>
              {t('knowledge.chunkSave')}
            </button>
            <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="chunk-edit-cancel" onClick={() => { setEditingText(openChunk.text); setConflictLatest(null); }}>
              {t('knowledge.uploadCancel')}
            </button>
          </div>
          {questions && (
            <div className="text-xs" data-testid="chunk-questions">
              <span className="opacity-60">{t('knowledge.generatedQuestions')}</span>
              {/* 30.9a：手动生成问题按钮 */}
              <button type="button" className="ml-2 rounded border px-2 py-0.5 text-xs" data-testid="chunk-generate-questions" onClick={() => void generateQuestions()}>
                {t('knowledge.generateQuestions', { defaultValue: '生成问题' })}
              </button>
              {questions.length === 0 ? '—' : (
                <ul>{questions.map((q, i) => <li key={i}>{q.question}</li>)}</ul>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
