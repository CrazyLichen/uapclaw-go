// DocUploadFlow 拖拽上传入口（30.8 spec §3.4）：
// 拖拽 → 确认对话框（文件名/大小/目标 KB）→ uploadFile 分帧链 → 完成 reload。
import { useCallback, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { uploadFile } from './uploadFlow';
import type { UploadProgress } from './uploadFlow';

// DocUploadFlowProps 上传入口入参
interface DocUploadFlowProps {
  kbId: string;
  onUploaded: () => void;
}

export function DocUploadFlow({ kbId, onUploaded }: DocUploadFlowProps) {
  const { t } = useTranslation();
  const inputRef = useRef<HTMLInputElement>(null);
  const [pending, setPending] = useState<File | null>(null);
  const [progress, setProgress] = useState<UploadProgress | null>(null);
  const [error, setError] = useState('');

  const handleFiles = useCallback((files: FileList | null) => {
    if (!files || files.length === 0) return;
    setError('');
    setPending(files[0]);
  }, []);

  const handleConfirm = useCallback(async () => {
    if (!pending) return;
    setProgress({ sent: 0, total: pending.size });
    try {
      await uploadFile(kbId, pending, { onProgress: setProgress });
      setPending(null);
      setProgress(null);
      onUploaded();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setProgress(null);
    }
  }, [kbId, pending, onUploaded]);

  const handleCancel = useCallback(() => {
    setPending(null);
    setProgress(null);
    setError('');
  }, []);

  return (
    <div
      className="doc-upload flex flex-col items-center justify-center gap-2 border border-dashed px-4 py-3 text-sm"
      data-testid="doc-upload"
      onDragOver={(e) => e.preventDefault()}
      onDrop={(e) => { e.preventDefault(); handleFiles(e.dataTransfer.files); }}
    >
      <span>{t('knowledge.dropToUpload')}</span>
      <button
        type="button" className="rounded border px-3 py-1" data-testid="doc-upload-pick"
        onClick={() => inputRef.current?.click()}
      >
        {t('knowledge.pickFile')}
      </button>
      <input
        ref={inputRef} type="file" className="hidden" data-testid="doc-upload-input"
        onChange={(e) => handleFiles(e.target.files)}
      />
      {error && <span className="doc-upload__error text-xs text-red-500" data-testid="doc-upload-error">{error}</span>}
      {pending && (
        <div className="doc-upload__confirm border rounded p-3 text-xs" data-testid="doc-upload-confirm">
          <div>{t('knowledge.uploadConfirmName', { name: pending.name })}</div>
          <div>{t('knowledge.uploadConfirmSize', { size: pending.size })}</div>
          <div>{t('knowledge.uploadConfirmKB', { kbId })}</div>
          {progress && (
            <div data-testid="doc-upload-progress">
              {t('knowledge.uploadProgress', { sent: progress.sent, total: progress.total })}
            </div>
          )}
          <div className="mt-2 flex gap-2">
            <button
              type="button" className="rounded border px-2 py-0.5" data-testid="doc-upload-confirm-btn"
              disabled={progress !== null}
              onClick={handleConfirm}
            >
              {t('knowledge.uploadStart')}
            </button>
            <button type="button" className="rounded border px-2 py-0.5" data-testid="doc-upload-cancel-btn" onClick={handleCancel}>
              {t('knowledge.uploadCancel')}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
