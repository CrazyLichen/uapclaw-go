// DocContentPanel 文档内容面板（31.5g 复刻 WeKnora doc-content.vue 交互）：
// 选中文档直出单一面板，三视图互斥切换——预览（可预览格式）/ 合并视图（不可预览
// 兜底：全量 chunk 正文拼接）/ 查看分块（ChunkListPanel 内联）；分块「定位」上抛
// 本面板切预览视图原地高亮（docx/xlsx/pptx/pdf/md/text 经渲染器 locate* props；
// 不可预览格式回落 DocLocateView 全屏覆盖）。头部操作行 + 元信息 section（摘要/
// 标签/增强三态）从 DocDetailContent 平移。
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { FilePreviewContent, downloadPreviewFile } from '../../components/ui';
import type { FilePreviewContentFile } from '../../components/ui';
import { DocxPreview } from '../../components/ArtifactsPanel/DocxPreview';
import { PresentationPreview } from '../../components/ArtifactsPanel/PresentationPreview';
import { mergedDocMarkdown } from './knowledgePresentation';
import { SpreadsheetPreview } from '../../components/ArtifactsPanel/SpreadsheetPreview';
import { MarkdownRenderer } from '../../components/MarkdownRenderer/MarkdownRenderer';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBDocItem, KBChunkItem } from './api/kbAdminApi';
import type { KBTaskItem } from './api/kbAdminApi';
import { ChunkListPanel } from './ChunkListPanel';
import { DocUploadFlow } from './DocUploadFlow';
import { PdfPreview } from './PdfPreview';
import { DocLocateView } from './DocLocateView';
import { PanelErrorBoundary } from './PanelErrorBoundary';
import { getDocBlobUrl, revokeDocBlobUrl } from './docDownload';
import { TextLocateView } from './TextLocateView';
import { parseSourceLocators } from '../../utils/sourceLocate/sourceLocator';
import type { KBSourceLocator } from '../../utils/sourceLocate/sourceLocator';
import { decodeBlobText } from '../../utils/textDecode';
import { isPreviewableImagePath } from '../../components/ui';
import { extractChunker, extractEnhance } from './kbSettingsPresentation';

// docConfigFlags 配置开关展示项（2026-12-11 用户拍板：文档级三态废弃，改为
// 展示该文档所在库的 gq/三元组/父子分块开关状态）——从 config_json + kb 类型推导
function docConfigFlags(configJson: string | undefined, kbType: string | undefined): { labelKey: string; testId: string; on: boolean }[] {
  const enhance = extractEnhance(configJson ?? '{}');
  return [
    { labelKey: 'knowledge.docFlagGq', testId: 'doc-flag-gq', on: enhance.enabled && enhance.question_count > 0 },
    { labelKey: 'knowledge.docFlagTriple', testId: 'doc-flag-triple', on: kbType === 'graph' },
    { labelKey: 'knowledge.cardParentChild', testId: 'doc-flag-parent-child', on: extractChunker(configJson ?? '{}').enable_parent_child === true },
  ];
}

// TEXT_PREVIEW_EXTS 文本类扩展名（预览分发器 text 分支；html 走 iframe 由
// FilePreviewContent 承担）
const TEXT_PREVIEW_EXTS = ['.md', '.markdown', '.txt', '.csv', '.tsv', '.json', '.log'];

// docExt 小写扩展名（无扩展名回空串）
function docExt(name: string): string {
  const dot = name.lastIndexOf('.');
  return dot >= 0 ? name.slice(dot).toLowerCase() : '';
}

// canPreviewOf 扩展名 → 是否可预览（WeKnora canPreview 同语义；audio/video/epub
// 无渲染器落 merged）
export function canPreviewOf(fileName: string): boolean {
  const ext = docExt(fileName);
  if (TEXT_PREVIEW_EXTS.includes(ext) || ext === '.pdf' || ext === '.docx' || ext === '.pptx' || ext === '.xlsx' || ext === '.xlsm' || ext === '.htm' || ext === '.html') return true;
  return isPreviewableImagePath(fileName);
}

// DocContentPanelProps 面板入参
interface DocContentPanelProps {
  kbId: string;
  doc: KBDocItem;
  // task 选中文档的活动解析任务（状态徽标 + 进度条）
  task?: KBTaskItem | null;
  // onChanged 解析动作（重解析/摘要再生/分块变更）后回调（父级刷新树）
  onChanged?: () => void;
  // onDeleteDoc 删除入口上抛（确认弹框由父级持有）
  onDeleteDoc?: (doc: KBDocItem) => void;
  // sealed 封存库（历史工单库）：文档写被后端拒绝（sealedKBDenySet），
  // 不允许的操作直接隐藏按钮（2026-12-11 用户拍板）；下载/预览只读操作保留
  sealed?: boolean;
  // kbConfigJson 所在库 config_json（配置开关展示：gq/父子分块推导）
  kbConfigJson?: string;
  // kbType 所在库类型（graph = 三元组提取开启）
  kbType?: string;
}

// statusBadge 解析状态徽标（⟳ N% / ✓ / ✕，对齐树徽标口径）
function statusBadge(doc: KBDocItem, task?: KBTaskItem | null, withProgress = false): { label: string; variant: 'ok' | 'warn' | 'error' } | null {
  if (task && (task.status === 'processing' || task.status === 'pending')) {
    return { label: withProgress ? `⟳ ${Math.round(task.progress)}%` : '⟳', variant: 'warn' };
  }
  if (doc.parse_status === 'pending' || doc.parse_status === 'processing') {
    return task?.status === 'completed' ? { label: '✓', variant: 'ok' } : { label: '⟳', variant: 'warn' };
  }
  switch (doc.parse_status) {
    case 'completed':
    case 'succeeded': return { label: '✓', variant: 'ok' };
    case 'failed': return { label: '✕', variant: 'error' };
    default: return null;
  }
}

// safeTags tags_json 容错解析（自 DocDetailContent 平移）
function safeTags(tagsJson: string): string {
  try {
    const tags = JSON.parse(tagsJson) as string[];
    return Array.isArray(tags) && tags.length > 0 ? tags.join('、') : '—';
  } catch {
    return '—';
  }
}

export function DocContentPanel({ kbId, doc, task, onChanged, onDeleteDoc, sealed, kbConfigJson, kbType }: DocContentPanelProps) {
  const { t } = useTranslation();
  const canPreview = canPreviewOf(doc.file_name);
  // WeKnora：可预览默认 preview，否则 merged（音频同款兜底语义）
  const [viewMode, setViewMode] = useState<'preview' | 'merged' | 'chunks'>(canPreview ? 'preview' : 'merged');
  const [blobUrl, setBlobUrl] = useState('');
  const [error, setError] = useState('');
  // 定位态：原地高亮（可预览格式）或全屏覆盖（不可预览）。文本类（md/txt/csv…）
  // 原地走 TextLocateView（此前只 setLocate 却没人消费——md 点定位回到原文但不
  // 滚动不高亮，31.5g 反馈修复）；locateChunk 携带分块正文供 quote 兜底匹配
  const [locateChunk, setLocateChunk] = useState<KBChunkItem | null>(null);
  const [overlayLocate, setOverlayLocate] = useState<KBChunkItem | null>(null);
  const locate: KBSourceLocator[] = locateChunk ? parseSourceLocators(locateChunk.locators_json) : [];
  // merged 视图数据（全量 chunk 正文拼接）
  const [mergedText, setMergedText] = useState<string | null>(null);
  // 预览文本（text 分支 + 下载/复制消费）
  const [previewText, setPreviewText] = useState<string | null>(null);
  const [regenerating, setRegenerating] = useState(false);

  useEffect(() => {
    setViewMode(canPreview ? 'preview' : 'merged');
    setLocateChunk(null);
    setOverlayLocate(null);
    setMergedText(null);
  }, [doc.id, canPreview]);

  useEffect(() => {
    let cancelled = false;
    const filePath = doc.final_path || doc.file_name;
    getDocBlobUrl(filePath)
      .then((url) => { if (!cancelled) setBlobUrl(url); })
      .catch((e) => { if (!cancelled) setError(e instanceof Error ? e.message : String(e)); });
    return () => { cancelled = true; };
  }, [doc.final_path, doc.file_name]);

  useEffect(() => () => { if (doc.final_path) revokeDocBlobUrl(doc.final_path); }, [doc.final_path]);

  // previewText 文本类取内容（复制/下载消费；二进制留空走 blob 下载）。
  // 解码走 BOM/UTF-8/GBK 兜底（Windows GBK 文本不再乱码，对齐 WeKnora decodeCSVBlob）
  useEffect(() => {
    if (!blobUrl || !TEXT_PREVIEW_EXTS.includes(docExt(doc.file_name))) { setPreviewText(null); return; }
    let cancelled = false;
    fetch(blobUrl).then((r) => r.blob()).then((blob) => decodeBlobText(blob))
      .then((text) => { if (!cancelled) setPreviewText(text.includes('\u0000') ? null : text); }).catch(() => undefined);
    return () => { cancelled = true; };
  }, [blobUrl, doc.file_name]);

  // mergedChunks 合并视图懒加载（首次切到 merged 时拉全量 chunk）
  useEffect(() => {
    if (viewMode !== 'merged' || mergedText !== null) return;
    void kbAdminApi.listChunks({ kb_id: kbId, doc_id: doc.id, offset: 0, limit: Number.MAX_SAFE_INTEGER })
      .then((res) => setMergedText(mergedDocMarkdown(res.chunks.map((c) => c.text))))
      .catch((e) => setError(e instanceof Error ? e.message : String(e)));
  }, [viewMode, mergedText, kbId, doc.id]);

  // handleLocate ChunkListPanel 定位上抛：可预览 → 切预览视图原地高亮；否则全屏覆盖
  const handleLocate = useCallback((chunk: KBChunkItem) => {
    const locators = parseSourceLocators(chunk.locators_json);
    if (canPreview && locators.length > 0) {
      setLocateChunk(chunk);
      setViewMode('preview');
      setOverlayLocate(null);
    } else {
      setOverlayLocate(chunk);
    }
  }, [canPreview]);

  const handleDownload = useCallback(async () => {
    const ok = await downloadPreviewFile({ filename: doc.file_name, content: previewText, downloadUrl: blobUrl || undefined });
    if (!ok) setError(t('artifacts.downloadFailed', { name: doc.file_name }));
  }, [doc.file_name, previewText, blobUrl, t]);

  // handleReparse 重新解析改走确认弹窗（31.5m-ui：WeKnora reparse 模式——
  // 源文档面板 + 解析配置可改，确认后 kb.doc.reparse 带覆盖下发）
  const [reparseOpen, setReparseOpen] = useState(false);
  const handleReparse = useCallback(() => setReparseOpen(true), []);

  const handleRegenerateSummary = useCallback(async () => {
    setRegenerating(true);
    try {
      await kbAdminApi.regenerateSummary(doc.id);
      onChanged?.();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setRegenerating(false);
    }
  }, [doc.id, onChanged]);

  const badge = statusBadge(doc, task, true);

  // previewFile FilePreviewContent 文本/图片/pdf 分支消费（path 用 file_name 判型）
  const previewFile: FilePreviewContentFile | null = useMemo(() => {
    if (viewMode !== 'preview' || !canPreview) return null;
    if (docExt(doc.file_name) === '.pdf' || docExt(doc.file_name) === '.docx' || docExt(doc.file_name) === '.pptx' || docExt(doc.file_name) === '.xlsx' || docExt(doc.file_name) === '.xlsm') return null; // 专用渲染器分支
    return { path: doc.file_name, content: previewText, downloadUrl: blobUrl };
  }, [viewMode, canPreview, doc.file_name, previewText, blobUrl]);

  // pptx 跳页锚：正文块 slide 锚 + 图片块 page_no 锚（image_caption/ocr 的
  // page_no 存的就是 slide 序号，2026-12-26 反馈④：图片块此前不跳页恒第一页）
  const locateSlide = locate?.find((l) => l.type === 'slide')?.slide ?? locate?.find((l) => l.type === 'image')?.page_no;
  const sheetLoc = locate?.find((l) => l.type === 'sheet');
  const locateQuotes = locate?.map((l) => l.quote || '').filter(Boolean);
  const ext = docExt(doc.file_name);

  return (
    <div className="doc-content-panel flex min-h-0 flex-1 flex-col" data-testid="doc-content-panel">
      {/* 头部操作行（WeKnora header-actions 同位）：标题+状态徽标+进度+操作 */}
      <div className="flex items-center gap-2 border-b px-3 py-1.5" data-testid="doc-panel-header">
        <span className="truncate text-sm font-medium" title={doc.file_name} data-testid="doc-panel-title">{doc.file_name}</span>
        {badge && (
          <span className={`file-preview-tree__entry-badge is-${badge.variant}`} data-testid="doc-panel-status">{badge.label}</span>
        )}
        {task && (task.status === 'processing' || task.status === 'pending') && (
          <div className="flex min-w-0 items-center gap-1" data-testid="doc-panel-progress">
            <div className="h-1 w-20 overflow-hidden rounded-full bg-secondary">
              <div className="h-full rounded-full bg-[var(--color-chat-accent)] transition-all" style={{ width: `${Math.min(100, Math.max(0, task.progress))}%` }} />
            </div>
            {task.stage_desc && <span className="min-w-0 truncate text-xs text-text-secondary">{t(`knowledge.stage.${task.stage_desc}`, task.stage_desc)}</span>}
          </div>
        )}
        <div className="ml-auto flex shrink-0 items-center gap-1">
          <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="doc-panel-download" onClick={() => void handleDownload()}>
            {t('knowledge.docDownload')}
          </button>
          {/* sealed（历史工单库）文档写被后端拒绝（sealedKBDenySet），不允许的操作直接隐藏 */}
          {!sealed && (
            <>
              <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="doc-panel-reparse" onClick={() => void handleReparse()}>
                {t('knowledge.reparse')}
              </button>
              <button type="button" className="rounded border px-2 py-0.5 text-xs" disabled={regenerating} data-testid="doc-panel-regenerate-summary" onClick={() => void handleRegenerateSummary()}>
                {t('knowledge.regenerateSummary', { defaultValue: '重新生成摘要' })}
              </button>
              {onDeleteDoc && (
                <button type="button" className="rounded border border-red-300 px-2 py-0.5 text-xs text-red-600" data-testid="doc-panel-delete" onClick={() => onDeleteDoc(doc)}>
                  {t('knowledge.docDelete', { defaultValue: '删除文档' })}
                </button>
              )}
            </>
          )}
        </div>
      </div>
      {error && <span className="px-3 py-1 text-xs text-red-500" data-testid="doc-panel-error">{error}</span>}
      {/* 元信息 section（摘要/标签/增强三态；自 DocDetailContent 平移） */}
      <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1.5 border-b px-3 py-2 text-sm" data-testid="doc-panel-meta">
        <span className="text-text-secondary">{t('knowledge.docSummary')}</span>
        <span data-testid="doc-panel-summary">{doc.summary || '—'}</span>
        <span className="text-text-secondary">{t('knowledge.docTags')}</span>
        <span data-testid="doc-panel-tags">{safeTags(doc.tags_json)}</span>
        {/* 处理配置开关（2026-12-11 用户拍板：原摘要/标签/问题生成三态改为
            该文档所在库的 gq/三元组/父子分块开关展示；三态成败不再展示——
            chunk 级成功步骤见分块列表 steps_json 徽标） */}
        <span className="text-text-secondary">{t('knowledge.docConfigFlags')}</span>
        <span className="flex flex-wrap gap-1.5" data-testid="doc-panel-config-flags">
          {docConfigFlags(kbConfigJson, kbType).map((flag) => (
            <span
              key={flag.testId}
              className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 ${
                flag.on
                  ? 'border-green-200 bg-green-50 text-green-700'
                  : 'border-gray-200 bg-gray-50 text-text-secondary'
              }`}
              data-testid={flag.testId}
            >
              <span className="font-medium">{t(flag.labelKey)}</span>
              <span aria-hidden="true">{flag.on ? '✓' : '—'}</span>
            </span>
          ))}
        </span>
      </div>
      {/* 视图切换按钮组（WeKnora view-mode-buttons 同款：互斥条件渲染） */}
      <div className="flex items-center gap-2 border-b px-3 py-1.5" data-testid="doc-panel-viewbar">
        <button
          type="button"
          className={`rounded px-2.5 py-0.5 text-xs ${viewMode === 'preview' ? 'bg-blue-500 text-white' : 'border'}`}
          data-testid="doc-panel-view-preview"
          onClick={() => setViewMode('preview')}
        >
          {t('knowledge.viewPreview')}
        </button>
        <button
          type="button"
          className={`rounded px-2.5 py-0.5 text-xs ${viewMode === 'merged' ? 'bg-blue-500 text-white' : 'border'}`}
          data-testid="doc-panel-view-merged"
          onClick={() => setViewMode('merged')}
        >
          {t('knowledge.viewMerged')}
        </button>
        <button
          type="button"
          className={`rounded px-2.5 py-0.5 text-xs ${viewMode === 'chunks' ? 'bg-blue-500 text-white' : 'border'}`}
          data-testid="doc-panel-view-chunks"
          onClick={() => setViewMode('chunks')}
        >
          {t('knowledge.viewChunks')}
        </button>
      </div>
      {/* 视图内容 */}
      <div className="flex min-h-0 flex-1 flex-col" data-testid="doc-panel-body">
        {viewMode === 'preview' && canPreview && blobUrl && (
          ext === '.docx' ? (
            <DocxPreview url={blobUrl} title={doc.file_name} locateQuotes={locateQuotes} locateLocators={locate ?? undefined} />
          ) : ext === '.pptx' ? (
            <PresentationPreview artifactId={`kb-${doc.id}`} url={blobUrl} title={doc.file_name} locateSlide={locateSlide || undefined} />
          ) : ext === '.xlsx' || ext === '.xlsm' ? (
            <SpreadsheetPreview url={blobUrl} title={doc.file_name} locateSheet={sheetLoc?.sheet} locateRow={sheetLoc?.row_start} />
          ) : ext === '.pdf' ? (
            <PdfPreview blobUrl={blobUrl} locators={locate} embedded onClose={() => setLocateChunk(null)} />
          ) : (
            locateChunk && TEXT_PREVIEW_EXTS.includes(ext) ? (
              /* 文本类原地定位（md 渲染 DOM quote 匹配；txt char_range 偏移；csv 行号） */
              <TextLocateView
                blobUrl={blobUrl}
                fileName={doc.file_name}
                locators={locate}
                scope={locateChunk.text}
                markdownMode={ext === '.md' || ext === '.markdown'}
                csvRowMode={ext === '.csv' || ext === '.tsv'}
                onClose={() => setLocateChunk(null)}
              />
            ) : (
            <FilePreviewContent
              testId="doc-panel-file-preview"
              hideHeader
              selected
              selectedPreviewable
              file={previewFile}
              status={blobUrl ? 'success' : 'loading'}
              labels={{
                selectPrompt: t('skills.detail.selectFileToPreview'),
                notPreviewable: t('skills.detail.notPreviewable'),
                loading: t('common.loading'),
                readError: t('agentManagement.files.readError'),
                copy: t('agentManagement.files.copy'),
                copied: t('agentManagement.files.copied'),
                copyFailed: t('agentManagement.files.copyFailed'),
                download: t('agentManagement.files.download'),
                downloadFailed: t('artifacts.downloadFailed', { name: doc.file_name }),
                noPreview: t('skills.detail.noPreview'),
                binaryDownload: t('skills.detail.binaryFileDownload'),
              }}
            />
            )
          )
        )}
        {viewMode === 'preview' && canPreview && !blobUrl && (
          <div className="flex flex-1 items-center justify-center text-sm text-text-secondary">{t('common.loading')}</div>
        )}
        {viewMode === 'merged' && (
          <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3" data-testid="doc-panel-merged">
            {mergedText === null
              ? <div className="text-sm text-text-secondary">{t('common.loading')}</div>
              : <MarkdownRenderer content={mergedText} />}
          </div>
        )}
        {/* 查看分块：常驻挂载、非激活时 hidden（2026-12-26 反馈⑥：切预览定位
            后回到分块列表不再丢分页/滚动位置）；key=doc.id 换文档重置 */}
        <div className={viewMode === 'chunks' ? 'flex min-h-0 flex-1 flex-col' : 'hidden'} data-testid="doc-panel-chunks-host">
          <ChunkListPanel key={doc.id} kbId={kbId} docId={doc.id} onLocate={handleLocate} sealed={sealed} />
        </div>
      </div>
      {/* 重解析确认弹窗（31.5m-ui：WeKnora mode=reparse 同形态） */}
      {reparseOpen && (
        <DocUploadFlow
          kbId={kbId}
          kbName={doc.file_name}
          onUploaded={onChanged ?? (() => undefined)}
          onClose={() => setReparseOpen(false)}
          reparseDoc={{ docId: doc.id, fileName: doc.file_name }}
        />
      )}
      {/* 不可预览格式的定位兜底：全屏覆盖查看器 */}
      {overlayLocate && (
        <PanelErrorBoundary onClose={() => setOverlayLocate(null)} resetKey={overlayLocate.id}>
          <DocLocateView
            blobUrl={blobUrl}
            fileName={doc.file_name}
            locators={parseSourceLocators(overlayLocate.locators_json)}
            scope={overlayLocate.text}
            onClose={() => setOverlayLocate(null)}
          />
        </PanelErrorBoundary>
      )}
    </div>
  );
}
