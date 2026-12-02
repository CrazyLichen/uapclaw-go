// DocUploadFlow 上传弹窗（30.8 spec §3.4；30.10 复用专家上传弹窗样式类
// agent-management-selection-overlay / agent-management-upload-dialog / __hint / upload-picker）：
// 拖拽/点击选文件 → 扩展名前端校验（不支持的格式在选择时即报错，不再打到后端解析链）→
// 确认 → uploadFile 分帧链 → 完成 onUploaded。
import { useCallback, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import { Info, X } from 'lucide-react';
import { uploadFile } from './uploadFlow';
import type { UploadProgress } from './uploadFlow';

// SUPPORTED_EXTS 后端解析链支持的扩展名（对齐 handle_kb 报错清单；前端选择时即校验）
const SUPPORTED_EXTS = ['.csv', '.docx', '.gif', '.htm', '.html', '.jfif', '.jpeg', '.jpg', '.json', '.markdown', '.md', '.pdf', '.png', '.tsv', '.txt', '.webp', '.xlsx'];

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
      await uploadFile(kbId, pending, { onProgress: setProgress });
      setPending(null);
      setProgress(null);
      onUploaded();
      onClose?.();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setProgress(null);
    }
  }, [kbId, pending, onUploaded, onClose]);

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
