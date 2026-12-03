// DocUploadFlow 上传弹窗（30.8 spec §3.4；30.10 复用专家上传弹窗样式类
// agent-management-selection-overlay / agent-management-upload-dialog / __hint / upload-picker）：
// 拖拽/点击选文件 → 扩展名前端校验（不支持的格式在选择时即报错，不再打到后端解析链）→
// 确认 → uploadFile 分帧链 → 完成 onUploaded。
import { useCallback, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import { Info, X } from 'lucide-react';
import { uploadFile } from './uploadFlow';
import { kbAdminApi } from './api/kbAdminApi';
import { CHUNKER_STRATEGY_OPTIONS } from './kbSettingsPresentation';
import type { UploadProgress } from './uploadFlow';

// SUPPORTED_EXTS 后端解析链支持的扩展名（对齐 handle_kb 报错清单；前端选择时即校验）
const SUPPORTED_EXTS = ['.csv', '.docx', '.pptx', '.gif', '.htm', '.html', '.jfif', '.jpeg', '.jpg', '.json', '.markdown', '.md', '.pdf', '.png', '.tsv', '.txt', '.webp', '.xlsx'];

// DocUploadFlowProps 上传入口入参
interface DocUploadFlowProps {
  kbId: string;
  onUploaded: () => void;
  // onClose 关闭回调（31.5b：详情页上传按钮条件渲染本组件；关闭/完成时同步父级状态）
  onClose?: () => void;
}

export function DocUploadFlow({ kbId, onUploaded, onClose }: DocUploadFlowProps) {
  const { t } = useTranslation();
  const inputRef = useRef<HTMLInputElement>(null);
  const [pending, setPending] = useState<File | null>(null);
  const [progress, setProgress] = useState<UploadProgress | null>(null);
  const [error, setError] = useState('');
  // 31.5b 反馈②：文档级切分器可选（默认跟随库配置 auto；展开可选策略/参数 + 试切预览）
  const [chunkerOpen, setChunkerOpen] = useState(false);
  const [strategy, setStrategy] = useState('auto');
  // 31.5c 反馈②：默认块大小/重叠对齐 WeKnora（512/80，与后端 kbconfig 默认一致）
  const [chunkSize, setChunkSize] = useState(512);
  const [chunkOverlap, setChunkOverlap] = useState(80);
  // 31.5c 反馈③：试切预览改为原文+分段对照（previewText 原文 + previewChunks 分块结果）
  const [previewChunks, setPreviewChunks] = useState<string[]>([]);
  const [previewText, setPreviewText] = useState<string>('');
  const [previewError, setPreviewError] = useState('');
  const [previewing, setPreviewing] = useState(false);

  // runPreview 选中文本试切（kb.chunker.preview dry-run，不落库）
  const runPreview = useCallback(async () => {
    if (!pending) return;
    setPreviewing(true);
    try {
      const text = await pending.slice(0, 64 * 1024).text();
      const chunks = await kbAdminApi.previewChunks(text, { type: strategy, chunk_size: chunkSize, chunk_overlap: chunkOverlap });
      setPreviewText(text);
      setPreviewChunks(chunks.map((c) => c.text));
      setPreviewError('');
    } catch (e) {
      setPreviewText('');
      setPreviewChunks([]);
      setPreviewError(e instanceof Error ? e.message : String(e));
    } finally {
      setPreviewing(false);
    }
  }, [pending, strategy, chunkSize, chunkOverlap]);

  // chunkerOverride 展开时按当前表单下发；未展开 = 跟随库配置
  const chunkerOverride = chunkerOpen
    ? { type: strategy, chunk_size: chunkSize || 512, chunk_overlap: chunkOverlap || 0 }
    : undefined;

  const handleFiles = useCallback((files: FileList | null) => {
    if (!files || files.length === 0) return;
    setError('');
    const file = files[0];
    const dot = file.name.lastIndexOf('.');
    const ext = dot >= 0 ? file.name.slice(dot).toLowerCase() : '';
    if (!SUPPORTED_EXTS.includes(ext)) {
      setPending(null);
      setError(t('knowledge.unsupportedFormat', { ext: ext || `（${file.name}）` }));
      return;
    }
    setPending(file);
  }, [t]);

  const handleConfirm = useCallback(async () => {
    if (!pending) return;
    setProgress({ sent: 0, total: pending.size });
    try {
      await uploadFile(kbId, pending, { onProgress: setProgress }, kbAdminApi, chunkerOverride);
      setPending(null);
      setProgress(null);
      onUploaded();
      onClose?.();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setProgress(null);
    }
  }, [kbId, pending, onUploaded, onClose, chunkerOverride]);

  const handleCancel = useCallback(() => {
    setPending(null);
    setProgress(null);
    setError('');
    onClose?.();
  }, [onClose]);

  return createPortal(
    <div
      className="agent-management-selection-overlay"
      role="presentation"
      onMouseDown={(e) => { if (e.target === e.currentTarget) handleCancel(); }}
    >
      <section
        className="agent-management-upload-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby="kb-upload-title"
        data-testid="doc-upload"
        onMouseDown={(e) => e.stopPropagation()}
      >
        <header>
          <h2 id="kb-upload-title">{t('knowledge.upload')}</h2>
          <button type="button" aria-label={t('common.close', { defaultValue: '关闭' })} data-testid="doc-upload-close" onClick={handleCancel}>
            <X size={18} aria-hidden="true" />
          </button>
        </header>

        <p className="agent-management-upload-dialog__hint">
          <Info size={14} aria-hidden="true" />
          <span>{t('knowledge.uploadHint')}</span>
        </p>

        {/* 拖拽/点击选文件区（专家上传弹窗同款 picker 样式） */}
        <div
          className="agent-management-upload-picker"
          role="button"
          tabIndex={0}
          data-testid="doc-upload-picker"
          onClick={() => inputRef.current?.click()}
          onKeyDown={(e) => { if (e.key === 'Enter' || e.key === ' ') inputRef.current?.click(); }}
          onDragOver={(e) => e.preventDefault()}
          onDrop={(e) => { e.preventDefault(); handleFiles(e.dataTransfer.files); }}
        >
          {pending
            ? <span className="text-sm font-medium">{pending.name}</span>
            : <span className="text-sm">{t('knowledge.uploadPickerPlaceholder')}</span>}
        </div>

        {/* 31.5b 反馈②：切分器文档级可选（默认跟随库配置 auto）+ 试切预览 */}
        <div className="rounded-md border px-3 py-2 text-sm">
          <label className="flex items-center gap-2">
            <input type="checkbox" data-testid="doc-upload-chunker-toggle" checked={chunkerOpen}
              onChange={(e) => setChunkerOpen(e.target.checked)} />
            <span>{t('knowledge.uploadChunkerTitle', { defaultValue: '自定义切分器（默认跟随库配置）' })}</span>
          </label>
          {chunkerOpen && (
            <div className="mt-2 flex flex-col gap-2">
              <div className="grid grid-cols-3 gap-2">
                <label className="flex flex-col gap-1 text-xs">
                  {t('knowledge.uploadChunkerStrategy', { defaultValue: '切分策略' })}
                  <select className="rounded border px-2 py-1" data-testid="doc-upload-strategy" value={strategy}
                    onChange={(e) => setStrategy(e.target.value)}>
                    {/* 策略全量放行（后端 WeknoraStrategy 合法集）；legacy 前端口径展示为 text */}
                    {CHUNKER_STRATEGY_OPTIONS.map((s) => (
                      <option key={s} value={s}>{t(`knowledge.chunkerStrategy.${s}`, s)}</option>
                    ))}
                  </select>
                  <span className="opacity-50">{t(`knowledge.chunkerStrategyHint.${strategy}`, '')}</span>
                </label>
                <label className="flex flex-col gap-1 text-xs">
                  {t('knowledge.wizard.chunkSizeLabel')}
                  <input className="rounded border px-2 py-1" type="number" min={1} data-testid="doc-upload-chunk-size"
                    value={chunkSize} onChange={(e) => setChunkSize(Number(e.target.value) || 512)} />
                </label>
                <label className="flex flex-col gap-1 text-xs">
                  {t('knowledge.wizard.chunkOverlapLabel')}
                  <input className="rounded border px-2 py-1" type="number" min={0} data-testid="doc-upload-chunk-overlap"
                    value={chunkOverlap} onChange={(e) => setChunkOverlap(Number(e.target.value) || 0)} />
                </label>
              </div>
              <div className="flex items-center gap-2">
                <button type="button" className="rounded border px-3 py-1 text-xs disabled:opacity-50"
                  data-testid="doc-upload-preview-btn" disabled={!pending || previewing} onClick={() => void runPreview()}>
                  {previewing ? t('common.loading') : t('knowledge.uploadChunkerPreview', { defaultValue: '试切预览' })}
                </button>
                <span className="text-xs opacity-50">{t('knowledge.uploadChunkerPreviewHint', { defaultValue: '取文件前 64KB 试切，不落库' })}</span>
              </div>
              {/* 31.5c 反馈③：原文 + 分段对照——分块在原文上按出现顺序标界，
                  未落入任何分块的间隙文本以弱化样式穿插展示 */}
              {previewError && <span className="text-xs text-red-500" data-testid="doc-upload-preview-error">{previewError}</span>}
              {previewChunks.length > 0 && (
                <div className="max-h-64 overflow-y-auto rounded bg-neutral-50 p-2 text-xs dark:bg-neutral-800" data-testid="doc-upload-preview-chunks">
                  {renderPreviewSegments(previewText, previewChunks, t('knowledge.uploadChunkerGap', { defaultValue: '（未入块内容）' }))}
                </div>
              )}
            </div>
          )}
        </div>

        {/* 31.5b 反馈③：报错长文本限高滚动 + 断词换行，不撑爆弹层 */}
        {error && <p className="max-h-24 overflow-y-auto break-all text-xs text-red-500" data-testid="doc-upload-error">{error}</p>}

        {pending && (
          <footer data-testid="doc-upload-confirm">
            <div className="min-w-0 flex-1 text-xs opacity-70">
              <span>{t('knowledge.uploadConfirmName', { name: pending.name })}</span>
              <span className="mx-1">·</span>
              <span>{t('knowledge.uploadConfirmSize', { size: pending.size })}</span>
              <span className="mx-1">·</span>
              <span>{t('knowledge.uploadConfirmKB', { kbId })}</span>
              {progress && (
                <span className="ml-2" data-testid="doc-upload-progress">
                  {t('knowledge.uploadProgress', { sent: progress.sent, total: progress.total })}
                </span>
              )}
            </div>
            <button
              type="button"
              className="rounded-full border px-4 py-1 text-sm"
              data-testid="doc-upload-cancel-btn"
              onClick={handleCancel}
            >
              {t('knowledge.uploadCancel')}
            </button>
            <button
              type="button"
              className="rounded-full bg-[var(--color-action-primary)] px-4 py-1 text-sm text-white disabled:opacity-50"
              data-testid="doc-upload-confirm-btn"
              disabled={progress !== null}
              onClick={() => void handleConfirm()}
            >
              {t('knowledge.uploadStart')}
            </button>
          </footer>
        )}

        <input
          ref={inputRef} type="file" className="hidden" data-testid="doc-upload-input"
          onChange={(e) => { handleFiles(e.target.files); e.target.value = ''; }}
        />
      </section>
    </div>,
    document.body,
  );
}

// PreviewSegment 预览分段（kind=chunk 已入块 / gap 未入块间隙）
interface PreviewSegment {
  kind: 'chunk' | 'gap';
  index: number;
  text: string;
}

// buildPreviewSegments 把分块映射回原文：顺序 indexOf 定位每块（重叠块从上一
// 块终点之后找首个未消费出现，避免重叠区被重复消费），两块之间的原文记 gap。
// 定位失败的块（前 64KB 截断尾部被切等）直接追加为 chunk 段不丢内容。
function buildPreviewSegments(text: string, chunks: string[]): PreviewSegment[] {
  const segs: PreviewSegment[] = [];
  let cursor = 0;
  for (const c of chunks) {
    if (!c) continue;
    let start = text.indexOf(c, cursor);
    if (start < 0) start = text.indexOf(c);
    if (start < 0) {
      segs.push({ kind: 'chunk', index: segs.filter((s) => s.kind === 'chunk').length + 1, text: c });
      continue;
    }
    if (start > cursor) segs.push({ kind: 'gap', index: 0, text: text.slice(cursor, start) });
    const end = Math.min(start + c.length, text.length);
    segs.push({ kind: 'chunk', index: segs.filter((s) => s.kind === 'chunk').length + 1, text: text.slice(start, end) });
    cursor = Math.max(cursor, end);
  }
  if (cursor < text.length) segs.push({ kind: 'gap', index: 0, text: text.slice(cursor) });
  return segs;
}

// renderPreviewSegments 原文+分段渲染（块=带序号徽标的白底块；gap=弱化斜体）
function renderPreviewSegments(text: string, chunks: string[], gapLabel: string) {
  const segs = buildPreviewSegments(text, chunks);
  return segs.map((s, i) =>
    s.kind === 'chunk' ? (
      <div key={i} className="my-1 rounded border border-blue-200 bg-white p-1.5 dark:bg-neutral-900" data-testid="doc-upload-preview-chunk">
        <span className="mr-1 rounded bg-blue-100 px-1 text-[10px] text-blue-700 dark:bg-blue-900 dark:text-blue-200">#{s.index}</span>
        <span className="whitespace-pre-wrap break-all">{s.text}</span>
      </div>
    ) : (
      <div key={i} className="my-1 whitespace-pre-wrap break-all italic opacity-40" data-testid="doc-upload-preview-gap">
        {s.text.trim() ? s.text : ''}
        <span className="ml-1 text-[10px] not-italic">{gapLabel}</span>
      </div>
    ),
  );
}
