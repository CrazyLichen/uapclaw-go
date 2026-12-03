// DocDetailContent 文档详情页（30.8 spec §4.1）：
// 上半元信息（摘要/标签/三态 enhance 徽标）+ 下载/预览/重解析 + 下半分块列表（8b T9 接线）。
import { useCallback, useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBDocItem } from './api/kbAdminApi';
import { getDocBlobUrl, revokeDocBlobUrl } from './docDownload';
import { ChunkListPanel } from './ChunkListPanel';

// DocDetailContentProps 文档详情入参
interface DocDetailContentProps {
  kbId: string;
  docId: string;
  onBack: () => void;
}

// ENHANCE_ITEMS 增强三态展示项（31.5d 反馈③：状态符号前带项目名——摘要/标签/问题生成）
const ENHANCE_ITEMS: { key: 'summary_state' | 'tags_state' | 'questions_state'; label: string }[] = [
  { key: 'summary_state', label: '摘要' },
  { key: 'tags_state', label: '标签' },
  { key: 'questions_state', label: '问题生成' },
];

// DocDetailContent 组件
export function DocDetailContent({ kbId, docId, onBack }: DocDetailContentProps) {
  const { t } = useTranslation();
  const [doc, setDoc] = useState<KBDocItem | null>(null);
  const [error, setError] = useState('');
  const [previewUrl, setPreviewUrl] = useState('');

  const reload = useCallback(async () => {
    try {
      const d = await kbAdminApi.getDoc(docId);
      setDoc(d);
      revokeDocBlobUrl(d.final_path ?? '');
      setPreviewUrl('');
      setError('');
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [docId]);

  useEffect(() => {
    void reload();
    return () => revokeDocBlobUrl('');
  }, [reload]);

  const handleDownload = useCallback(async () => {
    if (!doc) return;
    try {
      const url = await getDocBlobUrl(doc.final_path ?? '');
      const a = document.createElement('a');
      a.href = url;
      a.download = doc.file_name;
      a.click();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [doc]);

  const handlePreview = useCallback(async () => {
    if (!doc) return;
    try {
      setPreviewUrl(await getDocBlobUrl(doc.final_path ?? ''));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [doc]);

  const handleReparse = useCallback(async () => {
    try {
      await kbAdminApi.reparseDoc(docId);
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [docId, reload]);

  // 30.9a：重新生成摘要（kb.doc.regenerate_summary，成功就地更新摘要区）
  const handleRegenerateSummary = useCallback(async () => {
    try {
      const updated = await kbAdminApi.regenerateSummary(docId);
      setDoc((cur) => (cur ? { ...cur, summary: updated.summary, summary_state: updated.summary_state } : cur));
      setError('');
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [docId]);

  if (!doc) {
    return (
      <div className="doc-detail flex flex-1 items-center justify-center text-sm text-text-secondary" data-testid="doc-detail-loading">
        {error || t('knowledge.docLoading')}
      </div>
    );
  }
  return (
    <div className="doc-detail flex h-full flex-col" data-testid="doc-detail">
      <div className="doc-detail__header flex items-center gap-2 border-b px-4 py-2">
        <button type="button" className="rounded border px-2 py-1 text-sm" data-testid="doc-detail-back" onClick={onBack}>
          {t('agentManagement.actions.back')}
        </button>
        <span className="text-sm font-medium">{doc.file_name}</span>
        <span className="doc-detail__status rounded px-1.5 py-0.5 text-xs" data-testid="doc-detail-status">
          {t(`knowledge.docStatus.${doc.parse_status}`, doc.parse_status)}
        </span>
        {error && <span className="doc-detail__error text-xs text-red-500" data-testid="doc-detail-error">{error}</span>}
        <div className="ml-auto flex gap-2">
          <button type="button" className="rounded border px-2.5 py-1 text-sm" data-testid="doc-download" onClick={() => void handleDownload()}>
            {t('knowledge.docDownload')}
          </button>
          <button type="button" className="rounded border px-2.5 py-1 text-sm" data-testid="doc-preview" onClick={() => void handlePreview()}>
            {t('knowledge.docPreview')}
          </button>
          <button type="button" className="rounded border px-2.5 py-1 text-sm" data-testid="doc-reparse" onClick={() => void handleReparse()}>
            {t('knowledge.reparse')}
          </button>
          <button type="button" className="rounded border px-2.5 py-1 text-sm" data-testid="doc-regenerate-summary" onClick={() => void handleRegenerateSummary()}>
            {t('knowledge.regenerateSummary', { defaultValue: '重新生成摘要' })}
          </button>
        </div>
      </div>
      {/* 上半元信息：摘要/标签/增强三态（31.5d 反馈③：带项目名徽标——摘要/标签/问题生成
          各自显示状态符号，不再是三个裸「成功」） */}
      <div className="doc-detail__meta grid grid-cols-[auto_1fr] gap-x-3 gap-y-1.5 border-b px-4 py-2 text-sm" data-testid="doc-meta">
        <span className="text-text-secondary">{t('knowledge.docSummary')}</span>
        <span data-testid="doc-detail-summary">{doc.summary || '—'}</span>
        <span className="text-text-secondary">{t('knowledge.docTags')}</span>
        <span data-testid="doc-detail-tags">{safeTags(doc.tags_json)}</span>
        <span className="text-text-secondary">{t('knowledge.enhanceStates')}</span>
        <span className="flex flex-wrap gap-1.5" data-testid="doc-detail-enhance-states">
          {ENHANCE_ITEMS.map((item) => (
            <span
              key={item.key}
              className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 ${
                doc[item.key] === 'succeeded'
                  ? 'border-green-200 bg-green-50 text-green-700'
                  : doc[item.key] === 'failed'
                    ? 'border-red-200 bg-red-50 text-red-600'
                    : 'border-gray-200 bg-gray-50 text-text-secondary'
              }`}
              data-testid={`doc-detail-${item.key}`}
            >
              <span className="font-medium">{item.label}</span>
              <span aria-hidden="true">
                {doc[item.key] === 'succeeded' ? '✓' : doc[item.key] === 'failed' ? '✕' : '—'}
              </span>
            </span>
          ))}
        </span>
      </div>
      {previewUrl && (
        <div className="doc-detail__preview border-b px-4 py-2 text-xs" data-testid="doc-preview-area">
          {/* pdf blob 由 8b T11 PdfPreview 消费；此处先提示就绪 */}
          {t('knowledge.previewReady')}
          <span className="hidden" data-testid="doc-preview-url">{previewUrl}</span>
        </div>
      )}
      {/* 下半分块列表（T9 接线） */}
      <ChunkListPanel kbId={kbId} docId={docId} />
    </div>
  );
}

// safeTags 解析 tags_json（容错）
function safeTags(tagsJson: string): string {
  try {
    const tags = JSON.parse(tagsJson) as string[];
    return Array.isArray(tags) && tags.length > 0 ? tags.join('、') : '—';
  } catch {
    return '—';
  }
}
