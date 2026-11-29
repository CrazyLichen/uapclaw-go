// DocCreateMenu 文档「新建」下拉（30.9a spec §3.2，偏差 D-30-9a-1）：
// 导入网页（kb.doc.import_url）/ 手写 Markdown（kb.doc.import_manual）。
// 上传文件不重复入口——既有 DocUploadFlow 拖拽+选文件承担，三合一下拉裁剪为二项。
// API 调用由父级注入回调并负责刷新；父级抛错（含 error_code）时保留打开态便于修正。
import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { validateUrl, manualFileName } from './docCreatePresentation';

// CreateErrorKind 错误通道：key=本地校验键（走 settingsError.* i18n）；backend=后端返回（error_code 映射，自由文本原样）
type CreateErrorKind = 'key' | 'backend';

// CreateError 归一化错误结构（kind 显式分流，不再用启发式猜测）
interface CreateError {
  kind: CreateErrorKind;
  message?: string;
  error_code?: string;
}

// DocCreateMenuProps 下拉入参
interface DocCreateMenuProps {
  kbId: string;
  // onImported 导入成功后刷新（父级 reload）
  onImported: () => void;
  // onImportUrl 合法 URL 回调（父级调 kbAdminApi.importUrl；失败抛出）
  onImportUrl?: (url: string) => Promise<void>;
  // onImportManual 手写 Markdown 回调（父级调 kbAdminApi.importManual；失败抛出）
  onImportManual?: (p: { file_name: string; content: string }) => Promise<void>;
  // error 父级传入的导入失败信息（后端通道；含 error_code，如 DOC_DUPLICATE）
  error?: { message?: string; error_code?: string } | null;
}

// Pane 当前展开的子面板
type Pane = null | 'url' | 'manual';

export function DocCreateMenu({ onImported, onImportUrl, onImportManual, error }: DocCreateMenuProps) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [pane, setPane] = useState<Pane>(null);
  const [url, setUrl] = useState('');
  const [title, setTitle] = useState('');
  const [content, setContent] = useState('');
  const [localError, setLocalError] = useState<CreateError | null>(null);
  const [busy, setBusy] = useState(false);

  // submitUrl URL 导入提交（非法不派发；父级失败保留打开态）
  const submitUrl = async () => {
    const err = validateUrl(url);
    if (err) { setLocalError({ kind: 'key', message: err }); return; }
    if (!onImportUrl) return;
    setBusy(true);
    try {
      await onImportUrl(url.trim());
      setPane(null);
      setOpen(false);
      setUrl('');
      setLocalError(null);
      onImported();
    } catch (e) {
      // 后端通道：保留原始结构（error_code=DOC_DUPLICATE 需映射重复提示）
      setLocalError({ kind: 'backend', ...(e instanceof Error ? { message: e.message } : (e as { message?: string; error_code?: string })) });
    } finally {
      setBusy(false);
    }
  };

  // submitManual 手写 Markdown 提交
  const submitManual = async () => {
    if (!onImportManual) return;
    setBusy(true);
    try {
      await onImportManual({ file_name: manualFileName(title), content });
      setPane(null);
      setOpen(false);
      setTitle('');
      setContent('');
      setLocalError(null);
      onImported();
    } catch (e) {
      setLocalError({ kind: 'backend', ...(e instanceof Error ? { message: e.message } : (e as { message?: string; error_code?: string })) });
    } finally {
      setBusy(false);
    }
  };

  // errorText 错误展示（三通道显式分流）：
  // ① error_code 有值 → DOC_DUPLICATE 走重复提示，其余原样展示码/文本；
  // ② 本地校验键（kind=key）→ settingsError.* i18n；
  // ③ 后端自由文本（kind=backend 无 error_code）→ 原样展示，无文本回退 importFailed。
  const errorText = (() => {
    const cur: CreateError | null | undefined = localError ?? (error ? { kind: 'backend', message: error.message, error_code: error.error_code } : null);
    if (!cur) return '';
    if (cur.error_code === 'DOC_DUPLICATE') return t('knowledge.importDuplicate', { defaultValue: '文档已存在（重复导入）' });
    if (cur.error_code) return cur.message || cur.error_code;
    if (cur.kind === 'key' && cur.message) return t(`knowledge.settingsError.${cur.message}`, { defaultValue: cur.message });
    return cur.message || t('knowledge.importFailed', { defaultValue: '导入失败，请稍后重试' });
  })();

  return (
    <div className="doc-create relative flex flex-col" data-testid="doc-create">
      <button type="button" className="self-start rounded border px-3 py-1 text-sm" data-testid="doc-create-toggle" onClick={() => { setOpen((v) => !v); setPane(null); setLocalError(null); }}>
        {t('knowledge.docCreateNew')} ▾
      </button>
      {open && pane === null && (
        <div className="absolute z-10 mt-1 flex flex-col rounded border bg-white text-xs dark:bg-gray-900" data-testid="doc-create-dropdown">
          <button type="button" className="px-3 py-1 text-left hover:bg-gray-100 dark:hover:bg-gray-800" data-testid="doc-create-url-item" onClick={() => { setPane('url'); setLocalError(null); }}>
            {t('knowledge.importUrl')}
          </button>
          <button type="button" className="px-3 py-1 text-left hover:bg-gray-100 dark:hover:bg-gray-800" data-testid="doc-create-manual-item" onClick={() => { setPane('manual'); setLocalError(null); }}>
            {t('knowledge.importManual')}
          </button>
        </div>
      )}
      {open && pane === 'url' && (
        <div className="mt-1 flex flex-col gap-2 rounded border p-3 text-xs" data-testid="doc-create-url-pane">
          <input className="rounded border px-2 py-1" data-testid="doc-create-url-input" placeholder={t('knowledge.importUrlPlaceholder')} value={url} onChange={(e) => setUrl(e.target.value)} />
          <button type="button" className="self-start rounded border px-2 py-0.5" disabled={busy} data-testid="doc-create-url-submit" onClick={() => void submitUrl()}>
            {t('knowledge.importSubmit')}
          </button>
        </div>
      )}
      {open && pane === 'manual' && (
        <div className="mt-1 flex flex-col gap-2 rounded border p-3 text-xs" data-testid="doc-create-manual-pane">
          <input className="rounded border px-2 py-1" data-testid="doc-create-manual-title" placeholder={t('knowledge.importManualTitle')} value={title} onChange={(e) => setTitle(e.target.value)} />
          <textarea className="h-32 rounded border p-2" data-testid="doc-create-manual-content" placeholder={t('knowledge.importManualPlaceholder')} value={content} onChange={(e) => setContent(e.target.value)} />
          <button type="button" className="self-start rounded border px-2 py-0.5" disabled={busy} data-testid="doc-create-manual-submit" onClick={() => void submitManual()}>
            {t('knowledge.importSubmit')}
          </button>
        </div>
      )}
      {errorText && <span className="mt-1 text-xs text-red-500" data-testid="doc-create-error">{errorText}</span>}
    </div>
  );
}
