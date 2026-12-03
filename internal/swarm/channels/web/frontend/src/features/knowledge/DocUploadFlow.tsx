// DocUploadFlow 上传弹窗（30.8 spec §3.4；31.5c 反馈①②③九项重构）：
// 左右双栏——左栏拖拽/点击选文件（扩展名前端校验）+ 文件信息（每项一行、目标库中文名）；
// 右栏切分器配置（策略/块大小/块重叠常驻，不再勾选）+ 试切预览（默认示例文本，
// 选中文件后取前 64KB；配置变更 debounce 自动刷新；二进制格式不预览给中文提示）。
// 确认 → uploadFile 分帧链 → 完成 onUploaded。
import { useCallback, useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import { Info, X } from 'lucide-react';
import { uploadFile } from './uploadFlow';
import { kbAdminApi } from './api/kbAdminApi';
import { CHUNKER_STRATEGY_OPTIONS } from './kbSettingsPresentation';
import type { UploadProgress } from './uploadFlow';

// SUPPORTED_EXTS 后端解析链支持的扩展名（对齐 handle_kb 报错清单；前端选择时即校验）
const SUPPORTED_EXTS = ['.csv', '.docx', '.pptx', '.gif', '.htm', '.html', '.jfif', '.jpeg', '.jpg', '.json', '.markdown', '.md', '.pdf', '.png', '.tsv', '.txt', '.webp', '.xlsx'];

// BINARY_EXTS 二进制格式（text() 解码必乱码——试切预览给出中文提示而非乱码）
const BINARY_EXTS = ['.pdf', '.docx', '.pptx', '.xlsx', '.gif', '.png', '.jpeg', '.jpg', '.jfif', '.webp'];

// PREVIEW_SOURCE_LIMIT 预览取样上限（64KB）
const PREVIEW_SOURCE_LIMIT = 64 * 1024;

// PREVIEW_DEBOUNCE_MS 配置变更 → 预览刷新的防抖
const PREVIEW_DEBOUNCE_MS = 500;

// DEFAULT_PREVIEW_TEXT 未选文件时的默认示例文本（对齐创建向导"内置示例"惯例；
// ~1080 字：默认 512/80 参数下能切出多块，预览效果可见）
const DEFAULT_PREVIEW_TEXT = Array.from({ length: 12 }, (_, i) =>
  `第 ${i + 1} 段示例：知识库文档解析会把正文按切分策略拆成多个块，每块单独向量化入库。` +
  `本段用于填充试切预览的效果观察，标题层级（## 小节 ${i + 1}）与段落长度会影响切分结果。`).join('\n\n');

// DocUploadFlowProps 上传入口入参
interface DocUploadFlowProps {
  kbId: string;
  // kbName 目标库中文名（31.5c 反馈①：footer 不再裸显 UUID）
  kbName?: string;
  onUploaded: () => void;
  // onClose 关闭回调（31.5b：详情页上传按钮条件渲染本组件；关闭/完成时同步父级状态）
  onClose?: () => void;
}

// fileExt 文件扩展名（小写）
function fileExt(name: string): string {
  const dot = name.lastIndexOf('.');
  return dot >= 0 ? name.slice(dot).toLowerCase() : '';
}

export function DocUploadFlow({ kbId, kbName, onUploaded, onClose }: DocUploadFlowProps) {
  const { t } = useTranslation();
  const inputRef = useRef<HTMLInputElement>(null);
  const [pending, setPending] = useState<File | null>(null);
  const [progress, setProgress] = useState<UploadProgress | null>(null);
  const [error, setError] = useState('');
  // 31.5c 反馈③：切分器配置常驻（不勾选）+ 预览默认可用
  const [strategy, setStrategy] = useState('auto');
  // 默认块大小/重叠对齐 WeKnora（512/80，与后端 kbconfig 默认一致）
  const [chunkSize, setChunkSize] = useState(512);
  const [chunkOverlap, setChunkOverlap] = useState(80);
  // 预览：原文 + 分块对照（31.5c 反馈③）
  const [previewSource, setPreviewSource] = useState(DEFAULT_PREVIEW_TEXT);
  const [previewChunks, setPreviewChunks] = useState<string[]>([]);
  const [previewError, setPreviewError] = useState('');
  const [previewing, setPreviewing] = useState(false);
  // 二进制格式标记（不可文本预览）
  const pendingBinary = pending !== null && BINARY_EXTS.includes(fileExt(pending.name));

  // runPreview 按当前原文试切（kb.chunker.preview dry-run，不落库）
  const runPreview = useCallback(async (text: string) => {
    setPreviewing(true);
    try {
      const chunks = await kbAdminApi.previewChunks(text, { type: strategy, chunk_size: chunkSize, chunk_overlap: chunkOverlap });
      setPreviewChunks(chunks.map((c) => c.text));
      setPreviewError('');
    } catch (e) {
      setPreviewChunks([]);
      setPreviewError(e instanceof Error ? e.message : String(e));
    } finally {
      setPreviewing(false);
    }
  }, [strategy, chunkSize, chunkOverlap]);

  // 选中文件 → 取前 64KB 作预览原文（二进制格式置空，走提示分支）
  useEffect(() => {
    if (!pending) {
      setPreviewSource(DEFAULT_PREVIEW_TEXT);
      return;
    }
    if (BINARY_EXTS.includes(fileExt(pending.name))) {
      setPreviewSource('');
      setPreviewChunks([]);
      setPreviewError('');
      return;
    }
    pending.slice(0, PREVIEW_SOURCE_LIMIT).text().then(setPreviewSource).catch(() => setPreviewSource(''));
  }, [pending]);

  // 31.5c 反馈②：配置或原文变更 → debounce 自动刷新预览（不再手动点击）
  useEffect(() => {
    if (!previewSource) return;
    const timer = setTimeout(() => { void runPreview(previewSource); }, PREVIEW_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [previewSource, runPreview]);

  // chunkerOverride 常驻下发（所见即所得；默认值即跟随库配置语义）
  const chunkerOverride = { type: strategy, chunk_size: chunkSize || 512, chunk_overlap: chunkOverlap || 0 };

  const handleFiles = useCallback((files: FileList | null) => {
    if (!files || files.length === 0) return;
    setError('');
    const file = files[0];
    const ext = fileExt(file.name);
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
        className="agent-management-upload-dialog flex w-[880px] max-w-[92vw] flex-col"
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

        {/* 31.5c 反馈③：左右双栏——左上传配置，右切分器+预览 */}
        <div className="flex min-h-0 flex-1 gap-4">
          {/* 左栏：选文件 + 文件信息（每项一行） */}
          <div className="flex min-w-0 flex-1 flex-col gap-2">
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
            {/* 31.5c 反馈①：文件信息每项一行；目标库中文名 */}
            {pending && (
              <div className="flex flex-col gap-1 rounded-md border px-3 py-2 text-xs" data-testid="doc-upload-fileinfo">
                <span className="break-all">{t('knowledge.uploadConfirmName', { name: pending.name })}</span>
                <span>{t('knowledge.uploadConfirmSize', { size: pending.size })}</span>
                <span className="break-all">{t('knowledge.uploadConfirmKB', { kbId: kbName || kbId })}</span>
                {progress && (
                  <span data-testid="doc-upload-progress">
                    {t('knowledge.uploadProgress', { sent: progress.sent, total: progress.total })}
                  </span>
                )}
              </div>
            )}
            {/* 31.5c 反馈③：报错长文本限高滚动 + 断词换行，不撑爆弹层 */}
            {error && <p className="max-h-24 overflow-y-auto break-all text-xs text-red-500" data-testid="doc-upload-error">{error}</p>}
          </div>

          {/* 右栏：切分器配置（常驻）+ 试切预览 */}
          <div className="flex min-w-0 flex-1 flex-col gap-2 rounded-md border px-3 py-2 text-sm" data-testid="doc-upload-chunker-panel">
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
                data-testid="doc-upload-preview-btn" disabled={previewing || pendingBinary || !previewSource} onClick={() => void runPreview(previewSource)}>
                {previewing ? t('common.loading') : t('knowledge.uploadChunkerPreview', { defaultValue: '试切预览' })}
              </button>
              <span className="text-xs opacity-50">
                {pendingBinary
                  ? t('knowledge.uploadPreviewBinary', { defaultValue: '二进制格式不支持文本试切，入库解析后可在分块列表查看' })
                  : t('knowledge.uploadChunkerPreviewHint', { defaultValue: '取文件前 64KB 试切，不落库；配置变更自动刷新' })}
              </span>
            </div>
            {previewError && <span className="text-xs text-red-500" data-testid="doc-upload-preview-error">{previewError}</span>}
            {previewChunks.length > 0 && (
              <div className="max-h-64 min-h-0 flex-1 overflow-y-auto rounded bg-neutral-50 p-2 text-xs dark:bg-neutral-800" data-testid="doc-upload-preview-chunks">
                {renderPreviewSegments(previewSource, previewChunks, t('knowledge.uploadChunkerGap', { defaultValue: '（未入块内容）' }))}
              </div>
            )}
          </div>
        </div>

        {pending && (
          <footer data-testid="doc-upload-confirm" className="mt-2 flex justify-end gap-2">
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
