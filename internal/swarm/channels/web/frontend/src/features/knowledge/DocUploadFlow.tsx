// DocUploadFlow 上传确认弹窗（31.5m 对齐 WeKnora UploadConfirmDialog 三栏形态）：
// 左=文件清单（继续添加下拉：添加文件/上传文件夹/导入URL、逐项移除/批量计数）
// + 中=解析配置分区导航（切分/增强/图像描述，状态徽标）+ 右=当前分区配置表单
// （切分区含试切预览：统计条+tier 标签+可展开 chunk 卡片+示例一键填充；增强区=
// 开关+模型+问题数+自定义指令；图像描述区=开关+视觉模型+描述语言枚举）。
// 确认 → 逐文件入全局上传任务队列（uploadTasksState，右上浮层跨页存活），
// 弹窗即关——弹窗内不再承载上传进度条（31.5m 反馈① WeKnora 行为对齐）。
import { useCallback, useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import { ChevronDown, Plus, X } from 'lucide-react';
import { kbAdminApi } from './api/kbAdminApi';
import type { PreviewResult } from './api/kbAdminApi';
import { CHUNKER_STRATEGY_OPTIONS } from './kbSettingsPresentation';
import { kbUploadTasks } from './uploadTasks/uploadTasksState';

// SUPPORTED_EXTS 后端解析链支持的扩展名（对齐 handle_kb 报错清单；前端选择时即校验）
const SUPPORTED_EXTS = ['.csv', '.docx', '.pptx', '.gif', '.htm', '.html', '.jfif', '.jpeg', '.jpg', '.json', '.markdown', '.md', '.pdf', '.png', '.tsv', '.txt', '.webp', '.xlsx'];

// BINARY_EXTS 二进制格式（text() 解码必乱码——试切预览给出中文提示而非乱码）
const BINARY_EXTS = ['.pdf', '.docx', '.pptx', '.xlsx', '.gif', '.png', '.jpeg', '.jpg', '.jfif', '.webp'];

// PREVIEW_SOURCE_LIMIT 预览取样上限（64KB）
const PREVIEW_SOURCE_LIMIT = 64 * 1024;

// PREVIEW_DEBOUNCE_MS 配置变更 → 预览刷新的防抖
const PREVIEW_DEBOUNCE_MS = 500;

// PreviewSample 预置示例（KBChunkingDebug samples 对齐：一键填充观察切分差异）
const PREVIEW_SAMPLES: { id: string; label: string; build: () => string }[] = [
  {
    id: 'headings',
    label: '带标题文档',
    build: () => Array.from({ length: 6 }, (_, i) =>
      `## 小节 ${i + 1}\n本段演示标题感知切分：标题层级触发 heading 层级聚合，段落长度影响小节内二次切分。知识库文档解析会把正文按切分策略拆成多个块，每块单独向量化入库。`).join('\n\n'),
  },
  {
    id: 'plain',
    label: '纯文本段落',
    build: () => Array.from({ length: 10 }, (_, i) =>
      `第 ${i + 1} 段示例：无标题结构的纯文本走启发式边界或递归兜底切分，块大小（512）与重叠（80）直接决定每块的颗粒度。本段用于填充试切预览的效果观察。`).join('\n\n'),
  },
  {
    id: 'table',
    label: '表格内容',
    build: () => `| 项目 | 金额 | 说明 |\n| --- | --- | --- |\n` +
      Array.from({ length: 8 }, (_, i) => `| 项目 ${i + 1} | ${i + 1}00 | 表格行说明文本，行数超过块大小时触发表头追踪切片。`).join('\n'),
  },
];

// CAPTION_LANGUAGES 描述语言枚举（31.5m 对齐 WeKnora description_language 四枚举；空=自动）
const CAPTION_LANGUAGES = ['chinese', 'english', 'korean', 'russian'] as const;

// fileExt 文件扩展名（小写）
function fileExt(name: string): string {
  const dot = name.lastIndexOf('.');
  return dot >= 0 ? name.slice(dot).toLowerCase() : '';
}

// estimateTokens 近似 token 估算（WeKnora size_tokens_approx 对齐：CJK ≈ 1.6 字符/token 保守上取整）
function estimateTokens(text: string): number {
  return Math.max(1, Math.ceil(text.length / 1.6));
}

// formatSize 文件大小人类可读
function formatSize(size: number): string {
  if (size >= 1024 * 1024) return `${(size / (1024 * 1024)).toFixed(1)} MB`;
  if (size >= 1024) return `${(size / 1024).toFixed(0)} KB`;
  return `${size} B`;
}

// ConfigSection 配置分区 key
type ConfigSection = 'chunker' | 'enhance' | 'image';

// DocUploadFlowProps 上传入口入参
interface DocUploadFlowProps {
  kbId: string;
  // kbName 目标库中文名（左栏目标标签）
  kbName?: string;
  // initialFiles 外部注入的初始文件（全局拖拽/入口下拉通道，挂载即入清单）
  initialFiles?: File[];
  onUploaded: () => void;
  // onClose 关闭回调（详情页上传按钮条件渲染本组件；关闭/完成时同步父级状态）
  onClose?: () => void;
}

export function DocUploadFlow({ kbId, kbName, initialFiles, onUploaded, onClose }: DocUploadFlowProps) {
  const { t } = useTranslation();
  const inputRef = useRef<HTMLInputElement>(null);
  const folderInputRef = useRef<HTMLInputElement>(null);
  const [files, setFiles] = useState<File[]>(() => initialFiles ? [...initialFiles] : []);
  const [error, setError] = useState('');
  const [section, setSection] = useState<ConfigSection>('chunker');
  const addOpenRef = useRef<HTMLDivElement>(null);
  const [addOpen, setAddOpen] = useState(false);
  // 切分配置（分区表单）
  const [strategy, setStrategy] = useState('auto');
  const [chunkSize, setChunkSize] = useState(512);
  const [chunkOverlap, setChunkOverlap] = useState(80);
  // 增强配置（31.5m 结构化：开关+模型+问题数+自定义指令；默认关闭——显式开启才生成）
  const [enhanceEnabled, setEnhanceEnabled] = useState(false);
  const [enhanceModel, setEnhanceModel] = useState('');
  const [enhanceCount, setEnhanceCount] = useState(3);
  const [enhanceInstructions, setEnhanceInstructions] = useState('');
  // 图像描述配置（开关+视觉模型+语言；默认开启=自动语义）
  const [captionEnabled, setCaptionEnabled] = useState(true);
  const [captionModel, setCaptionModel] = useState('');
  const [captionLanguage, setCaptionLanguage] = useState('');
  // URL 导入子面板（继续添加下拉三通道之一）
  const [urlOpen, setUrlOpen] = useState(false);
  const [urlValue, setUrlValue] = useState('');
  const [urlBusy, setUrlBusy] = useState(false);
  // 试切预览（KBChunkingDebug 形态：统计条 + tier + 可展开卡片）
  const [previewSource, setPreviewSource] = useState(PREVIEW_SAMPLES[0]!.build());
  const [preview, setPreview] = useState<PreviewResult | null>(null);
  const [previewError, setPreviewError] = useState('');
  const [previewing, setPreviewing] = useState(false);
  const [expanded, setExpanded] = useState<Set<number>>(new Set());

  const total = files.length;
  const pendingBinary = files.length > 0 && BINARY_EXTS.includes(fileExt(files[0]!.name));

  // appendFiles 继续添加（校验扩展名；去重同名）
  const appendFiles = useCallback((list: FileList | null) => {
    if (!list || list.length === 0) return;
    setError('');
    const next: File[] = [];
    for (const file of Array.from(list)) {
      const ext = fileExt(file.name);
      if (!SUPPORTED_EXTS.includes(ext)) {
        setError(t('knowledge.unsupportedFormat', { ext: ext || `（${file.name}）` }));
        continue;
      }
      if (files.some((f) => f.name === file.name && f.size === file.size)) continue;
      next.push(file);
    }
    if (next.length) setFiles((cur) => [...cur, ...next]);
  }, [files, t]);

  // runPreview 按当前原文试切（kb.chunker.preview dry-run，不落库；31.5h 带 tier/stats）
  const runPreview = useCallback(async (text: string) => {
    setPreviewing(true);
    try {
      const res = await kbAdminApi.previewChunks(text, { type: strategy, chunk_size: chunkSize, chunk_overlap: chunkOverlap });
      setPreview(res);
      setPreviewError('');
    } catch (e) {
      setPreview(null);
      setPreviewError(e instanceof Error ? e.message : String(e));
    } finally {
      setPreviewing(false);
    }
  }, [strategy, chunkSize, chunkOverlap]);

  // 选中文件（首个文本类）→ 取前 64KB 作预览原文；配置变更 debounce 刷新
  useEffect(() => {
    if (files.length === 0) return;
    const first = files[0]!;
    if (BINARY_EXTS.includes(fileExt(first.name))) return;
    first.slice(0, PREVIEW_SOURCE_LIMIT).text().then(setPreviewSource).catch(() => undefined);
  }, [files]);

  useEffect(() => {
    if (!previewSource) return;
    const timer = setTimeout(() => { void runPreview(previewSource); }, PREVIEW_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [previewSource, runPreview]);

  // 点击外部关闭继续添加下拉
  useEffect(() => {
    if (!addOpen) return;
    const onDoc = (e: MouseEvent) => {
      if (addOpenRef.current && !addOpenRef.current.contains(e.target as Node)) setAddOpen(false);
    };
    document.addEventListener('mousedown', onDoc);
    return () => document.removeEventListener('mousedown', onDoc);
  }, [addOpen]);

  // 文档级解析覆盖（31.5m：随 upload_complete 下发；空段省略 = 跟随 KB/默认）
  const buildOverride = useCallback(() => ({
    chunker: { type: strategy, chunk_size: chunkSize || 512, chunk_overlap: chunkOverlap || 0 },
    enhance: enhanceEnabled ? {
      enabled: true,
      ...(enhanceModel ? { model: enhanceModel } : {}),
      question_count: Math.max(1, Math.min(10, enhanceCount || 3)),
      ...(enhanceInstructions ? { custom_instructions: enhanceInstructions } : {}),
    } : undefined,
    image_caption: {
      enabled: captionEnabled,
      ...(captionModel ? { model: captionModel } : {}),
      ...(captionLanguage ? { language: captionLanguage } : {}),
    },
  }), [strategy, chunkSize, chunkOverlap, enhanceEnabled, enhanceModel, enhanceCount, enhanceInstructions, captionEnabled, captionModel, captionLanguage]);

  // handleConfirm 确认上传并解析：逐文件入全局任务队列（右上浮层承接进度与终态），
  // 弹窗即关（WeKnora UploadConfirmDialog → uploadQueue 行为对齐）
  const handleConfirm = useCallback(() => {
    if (files.length === 0) return;
    const override = buildOverride();
    for (const file of files) {
      kbUploadTasks.enqueue(kbId, kbName || kbId, file, override);
    }
    setFiles([]);
    setError('');
    onUploaded();
    onClose?.();
  }, [kbId, kbName, files, onUploaded, onClose, buildOverride]);

  // handleImportUrl 继续添加下拉的 URL 导入通道（kb.doc.import_url，入解析任务）
  const handleImportUrl = useCallback(async () => {
    const url = urlValue.trim();
    if (!url || urlBusy) return;
    setUrlBusy(true);
    try {
      await kbAdminApi.importUrl({ kb_id: kbId, url });
      setUrlValue('');
      setUrlOpen(false);
      setAddOpen(false);
      onUploaded();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setUrlBusy(false);
    }
  }, [urlValue, urlBusy, kbId, onUploaded]);

  const handleCancel = useCallback(() => {
    setFiles([]);
    setError('');
    onClose?.();
  }, [onClose]);

  // navItems 分区导航（状态徽标推导：WeKnora nav-status 同款语义）
  const chunkerStatus = strategy === 'auto'
    ? t('knowledge.uploadChunkerStatusAuto', { defaultValue: `自动 · ${chunkSize}` })
    : `${t(`knowledge.chunkerStrategy.${strategy}`, strategy)} · ${chunkSize}`;
  const enhanceStatus = enhanceEnabled
    ? t('knowledge.uploadEnhanceStatusOn', { defaultValue: `已开启 · ${Math.max(1, Math.min(10, enhanceCount || 3))} 问` })
    : t('knowledge.uploadEnhanceStatusOff', { defaultValue: '关闭' });
  const captionStatus = captionEnabled
    ? (captionLanguage
        ? `${t(`knowledge.captionLanguage.${captionLanguage}`, captionLanguage)}`
        : t('knowledge.uploadImageStatusAuto', { defaultValue: '自动' }))
    : t('knowledge.uploadImageStatusOff', { defaultValue: '关闭' });
  const navItems: { key: ConfigSection; label: string; status: string }[] = [
    { key: 'chunker', label: t('knowledge.uploadSectionChunker', { defaultValue: '切分' }), status: chunkerStatus },
    { key: 'enhance', label: t('knowledge.uploadSectionEnhance', { defaultValue: '增强' }), status: enhanceStatus },
    { key: 'image', label: t('knowledge.uploadSectionImage', { defaultValue: '图像描述' }), status: captionStatus },
  ];

  return createPortal(
    <div
      className="agent-management-selection-overlay"
      role="presentation"
      onMouseDown={(e) => { if (e.target === e.currentTarget) handleCancel(); }}
    >
      <section
        className="agent-management-upload-dialog flex w-[1040px] max-w-[94vw] flex-col"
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

        {/* 三栏：文件清单 / 配置导航 / 配置面板（WeKnora upload-confirm-container 同构） */}
        <div className="flex min-h-0 flex-1 gap-4">
          {/* 左栏：文件清单 */}
          <div className="flex w-[280px] shrink-0 flex-col gap-2 border-r pr-3" data-testid="doc-upload-files-panel">
            <div className="flex items-center gap-2">
              <span className="text-sm font-medium">{t('knowledge.upload')}</span>
              {total > 0 && <span className="rounded bg-secondary px-1.5 py-0.5 text-xs" data-testid="doc-upload-count">{total}</span>}
              <div className="relative ml-auto" ref={addOpenRef}>
                <button type="button" className="rounded border px-1.5 py-0.5 text-xs" data-testid="doc-upload-add-btn" onClick={() => { setAddOpen((v) => !v); setUrlOpen(false); }}>
                  <Plus size={12} className="inline" aria-hidden="true" />
                </button>
                {addOpen && !urlOpen && (
                  <div className="absolute right-0 z-10 mt-1 w-40 rounded-md border bg-white p-1 text-sm shadow-md dark:bg-gray-900" data-testid="doc-upload-add-menu">
                    <button type="button" className="w-full rounded px-2 py-1 text-left text-xs hover:bg-secondary" onClick={() => { setAddOpen(false); inputRef.current?.click(); }}>
                      {t('knowledge.uploadAddFile', { defaultValue: '上传文档' })}
                    </button>
                    <button type="button" className="w-full rounded px-2 py-1 text-left text-xs hover:bg-secondary" onClick={() => { setAddOpen(false); folderInputRef.current?.click(); }}>
                      {t('knowledge.uploadAddFolder', { defaultValue: '上传文件夹' })}
                    </button>
                    <button type="button" className="w-full rounded px-2 py-1 text-left text-xs hover:bg-secondary" data-testid="doc-upload-add-url" onClick={() => setUrlOpen(true)}>
                      {t('knowledge.importUrl')}
                    </button>
                  </div>
                )}
                {addOpen && urlOpen && (
                  <div className="absolute right-0 z-10 mt-1 w-56 rounded-md border bg-white p-2 text-sm shadow-md dark:bg-gray-900" data-testid="doc-upload-url-pane">
                    <input className="w-full rounded border px-2 py-1 text-xs" autoFocus placeholder="https://…" value={urlValue}
                      onChange={(e) => setUrlValue(e.target.value)}
                      onKeyDown={(e) => { if (e.key === 'Enter') void handleImportUrl(); }} />
                    <div className="mt-2 flex justify-end gap-1">
                      <button type="button" className="rounded border px-2 py-0.5 text-xs" onClick={() => { setUrlOpen(false); setAddOpen(false); }}>
                        {t('common.cancel')}
                      </button>
                      <button type="button" className="rounded bg-[var(--color-action-primary)] px-2 py-0.5 text-xs text-white disabled:opacity-50" disabled={urlBusy || !urlValue.trim()} data-testid="doc-upload-url-submit" onClick={() => void handleImportUrl()}>
                        {t('knowledge.importSubmit')}
                      </button>
                    </div>
                  </div>
                )}
              </div>
            </div>
            {/* 目标库标签（文件夹/标签域无对应能力，不做——WeKnora destination 裁剪） */}
            <div className="rounded-md border px-2.5 py-1.5 text-xs" data-testid="doc-upload-destination">
              <span className="text-text-secondary">{t('knowledge.uploadDestination', { defaultValue: '上传至' })}</span>
              <span className="ml-1 font-medium">{kbName || kbId}</span>
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto" data-testid="doc-upload-file-list">
              {files.length === 0 ? (
                <div className="flex h-24 items-center justify-center text-xs text-text-secondary">{t('knowledge.uploadNoItems', { defaultValue: '暂无文件' })}</div>
              ) : (
                <ul className="flex flex-col gap-1">
                  {files.map((f, i) => (
                    <li key={`${f.name}-${i}`} className="flex items-center gap-2 rounded border px-2 py-1.5 text-xs" data-testid={`doc-upload-file-${i}`}>
                      <div className="min-w-0 flex-1">
                        <div className="truncate font-medium" title={f.name}>{f.name}</div>
                        <div className="text-text-secondary">{formatSize(f.size)}</div>
                      </div>
                      <button type="button" className="rounded p-1 hover:bg-secondary" aria-label={t('common.remove', { defaultValue: '移除' })} data-testid={`doc-upload-remove-${i}`} onClick={() => setFiles((cur) => cur.filter((_, j) => j !== i))}>
                        <X size={12} aria-hidden="true" />
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </div>
            {error && <p className="max-h-24 overflow-y-auto break-all text-xs text-red-500" data-testid="doc-upload-error">{error}</p>}
          </div>

          {/* 中栏：解析配置分区导航（WeKnora settings-nav 同款） */}
          <nav className="flex w-[150px] shrink-0 flex-col gap-1 border-r pr-3" aria-label={t('knowledge.uploadConfigNav', { defaultValue: '解析配置' })} data-testid="doc-upload-nav">
            <span className="mb-1 text-xs font-medium text-text-secondary">{t('knowledge.uploadConfigNav', { defaultValue: '解析配置' })}</span>
            {navItems.map((item) => (
              <button
                key={item.key}
                type="button"
                className={`flex flex-col gap-0.5 rounded-md px-2.5 py-1.5 text-left text-sm ${section === item.key ? 'bg-secondary font-medium' : 'hover:bg-secondary/60'}`}
                data-testid={`doc-upload-nav-${item.key}`}
                onClick={() => setSection(item.key)}
              >
                <span>{item.label}</span>
                <span className="text-xs text-text-secondary">{item.status}</span>
              </button>
            ))}
          </nav>

          {/* 右栏：当前分区配置表单 */}
          <div className="flex min-w-0 flex-1 flex-col gap-3 overflow-y-auto pr-1" data-testid="doc-upload-section">
            {section === 'chunker' && (
              <div className="flex flex-col gap-3" data-testid="doc-upload-chunker-panel">
                <div className="grid grid-cols-3 gap-2">
                  <label className="flex flex-col gap-1 text-xs">
                    {t('knowledge.uploadChunkerStrategy', { defaultValue: '切分策略' })}
                    <select className="rounded border px-2 py-1" data-testid="doc-upload-strategy" value={strategy}
                      onChange={(e) => setStrategy(e.target.value)}>
                      {CHUNKER_STRATEGY_OPTIONS.map((s) => (
                        <option key={s} value={s}>{t(`knowledge.chunkerStrategy.${s}`, s)}</option>
                      ))}
                    </select>
                    <span className="text-text-secondary">{t(`knowledge.chunkerStrategyHint.${strategy}`, '')}</span>
                  </label>
                  <label className="flex flex-col gap-1 text-xs">
                    {t('knowledge.wizard.chunkSizeLabel')}
                    <input className="rounded border px-2 py-1" type="number" min={1} data-testid="doc-upload-chunk-size"
                      value={chunkSize} onChange={(e) => setChunkSize(Number(e.target.value) || 512)} />
                    <span className="text-text-secondary">{t('knowledge.uploadChunkSizeHint', { defaultValue: 'auto 下仍生效' })}</span>
                  </label>
                  <label className="flex flex-col gap-1 text-xs">
                    {t('knowledge.wizard.chunkOverlapLabel')}
                    <input className="rounded border px-2 py-1" type="number" min={0} data-testid="doc-upload-chunk-overlap"
                      value={chunkOverlap} onChange={(e) => setChunkOverlap(Number(e.target.value) || 0)} />
                  </label>
                </div>
                {/* 示例一键填充（KBChunkingDebug sample-presets 对齐） */}
                <div className="flex items-center gap-1.5 text-xs">
                  <span className="text-text-secondary">{t('knowledge.uploadSampleLabel', { defaultValue: '示例' })}</span>
                  {PREVIEW_SAMPLES.map((s) => (
                    <button key={s.id} type="button" className="rounded border px-2 py-0.5" data-testid={`doc-upload-sample-${s.id}`}
                      onClick={() => setPreviewSource(s.build())}>
                      {s.label}
                    </button>
                  ))}
                  {pendingBinary && <span className="ml-auto text-text-secondary">{t('knowledge.uploadPreviewBinary', { defaultValue: 'Excel/PDF 等二进制格式暂不支持上传前试切，入库解析后可在分块列表查看实际切分效果' })}</span>}
                </div>
                {previewError && <span className="text-xs text-red-500" data-testid="doc-upload-preview-error">{previewError}</span>}
                {/* 统计条 + tier 标签（WeKnora chunk-stats/profile 对齐） */}
                {preview && (
                  <div className="flex items-center gap-2 rounded border px-2.5 py-1.5 text-xs" data-testid="doc-upload-preview-stats">
                    <span className="rounded bg-blue-100 px-1.5 py-0.5 text-blue-700 dark:bg-blue-900 dark:text-blue-200" data-testid="doc-upload-preview-tier">
                      {preview.tier || 'auto'}
                    </span>
                    {preview.stats && (
                      <span className="text-text-secondary">
                        <strong>{preview.stats.count}</strong> {t('knowledge.uploadStatsChunks', { defaultValue: '块' })} · Ø {preview.stats.avg_chars} · min {preview.stats.min_chars} · max {preview.stats.max_chars}
                      </span>
                    )}
                    {previewing && <span className="ml-auto text-text-secondary">{t('common.loading')}</span>}
                  </div>
                )}
                {/* chunk 卡片（默认折叠展开正文；#序号/字数/~token/字符区间，WeKnora chunk-card 对齐） */}
                <div className="min-h-0 flex-1 overflow-y-auto" data-testid="doc-upload-preview-chunks">
                  {preview?.chunks.map((c, i) => {
                    const open = expanded.has(i);
                    const start = previewSource.indexOf(c.text);
                    const end = start >= 0 ? start + c.text.length : -1;
                    return (
                      <div key={c.id || i} className="mb-1.5 rounded border" data-testid={`doc-upload-preview-chunk-${i}`}>
                        <button
                          type="button"
                          className="flex w-full items-center gap-2 px-2.5 py-1.5 text-xs text-left"
                          onClick={() => setExpanded((cur) => { const n = new Set(cur); if (n.has(i)) { n.delete(i); } else { n.add(i); } return n; })}
                        >
                          <span className="rounded bg-blue-100 px-1 text-[10px] text-blue-700 dark:bg-blue-900 dark:text-blue-200">#{i + 1}</span>
                          <span className="text-text-secondary">{c.text.length} 字 · ~{estimateTokens(c.text)} tok</span>
                          {start >= 0 && <span className="text-text-secondary opacity-70">[{start}–{end}]</span>}
                          <ChevronDown size={12} className={`ml-auto transition-transform ${open ? 'rotate-180' : ''}`} aria-hidden="true" />
                        </button>
                        {open && (
                          <pre className="whitespace-pre-wrap break-all border-t px-2.5 py-1.5 text-xs">{c.text}</pre>
                        )}
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
            {section === 'enhance' && (
              <div className="flex flex-col gap-3 text-sm" data-testid="doc-upload-enhance-panel">
                <label className="flex items-center gap-2 text-xs">
                  <input type="checkbox" data-testid="doc-upload-enhance-enabled" checked={enhanceEnabled}
                    onChange={(e) => setEnhanceEnabled(e.target.checked)} />
                  {t('knowledge.uploadEnhanceEnabled', { defaultValue: '解析完成后执行 AI 增强' })}
                </label>
                <p className="text-xs text-text-secondary">
                  {t('knowledge.uploadEnhanceHint', { defaultValue: '开启后按文档级配置执行：文档摘要、标签抽取、逐块问题生成（提高检索召回）。' })}
                </p>
                {enhanceEnabled && (
                  <>
                    <label className="flex flex-col gap-1 text-xs">
                      {t('knowledge.wizard.enhanceModelLabel')}
                      <input className="rounded border px-2 py-1" data-testid="doc-upload-enhance-model"
                        placeholder={t('knowledge.uploadEnhanceModelPlaceholder', { defaultValue: '留空使用默认模型' })}
                        value={enhanceModel} onChange={(e) => setEnhanceModel(e.target.value)} />
                    </label>
                    <label className="flex flex-col gap-1 text-xs">
                      {t('knowledge.wizard.enhanceQuestionCountLabel')}
                      <input className="rounded border px-2 py-1" data-testid="doc-upload-enhance-count" type="number" min={1} max={10}
                        value={enhanceCount} onChange={(e) => setEnhanceCount(Number(e.target.value) || 3)} />
                      <span className="text-text-secondary">{t('knowledge.wizard.enhanceQuestionCountHint')}</span>
                    </label>
                    <label className="flex flex-col gap-1 text-xs">
                      {t('knowledge.uploadEnhanceInstructions', { defaultValue: '自定义指令' })}
                      <textarea className="h-20 rounded border p-2" data-testid="doc-upload-enhance-instructions" maxLength={4000}
                        placeholder={t('knowledge.uploadEnhanceInstructionsHint', { defaultValue: '追加到问题生成指令（可选，≤4000 字）' })}
                        value={enhanceInstructions} onChange={(e) => setEnhanceInstructions(e.target.value)} />
                    </label>
                  </>
                )}
              </div>
            )}
            {section === 'image' && (
              <div className="flex flex-col gap-3 text-sm" data-testid="doc-upload-image-panel">
                <label className="flex items-center gap-2 text-xs">
                  <input type="checkbox" data-testid="doc-upload-caption-enabled" checked={captionEnabled}
                    onChange={(e) => setCaptionEnabled(e.target.checked)} />
                  {t('knowledge.uploadCaptionEnabled', { defaultValue: '文档内嵌图片生成描述' })}
                </label>
                <p className="text-xs text-text-secondary">
                  {t('knowledge.uploadImageHint', { defaultValue: '开启后图片描述以 <image_caption> 标签内联到原文位置参与检索；无可用视觉模型时自动跳过仅收正文。' })}
                </p>
                {captionEnabled && (
                  <>
                    <label className="flex flex-col gap-1 text-xs">
                      {t('knowledge.uploadCaptionModel', { defaultValue: '视觉模型' })}
                      <input className="rounded border px-2 py-1" data-testid="doc-upload-caption-model"
                        placeholder={t('knowledge.uploadCaptionModelPlaceholder', { defaultValue: '留空使用默认视觉模型（gpt-4o / qwen-vl 系）' })}
                        value={captionModel} onChange={(e) => setCaptionModel(e.target.value)} />
                    </label>
                    <label className="flex flex-col gap-1 text-xs">
                      {t('knowledge.uploadCaptionLanguage', { defaultValue: '描述语言' })}
                      <select className="rounded border px-2 py-1" data-testid="doc-upload-caption-language"
                        value={captionLanguage} onChange={(e) => setCaptionLanguage(e.target.value)}>
                        <option value="">{t('knowledge.uploadCaptionLanguageAuto', { defaultValue: '自动' })}</option>
                        {CAPTION_LANGUAGES.map((lang) => (
                          <option key={lang} value={lang}>{t(`knowledge.captionLanguage.${lang}`, lang)}</option>
                        ))}
                      </select>
                    </label>
                  </>
                )}
              </div>
            )}
          </div>
        </div>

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
            disabled={files.length === 0}
            onClick={handleConfirm}
          >
            {t('knowledge.uploadStart')}
          </button>
        </footer>

        <input
          ref={inputRef} type="file" className="hidden" multiple data-testid="doc-upload-input"
          onChange={(e) => { appendFiles(e.target.files); e.target.value = ''; }}
        />
        <input
          ref={folderInputRef} type="file" className="hidden" multiple
          // @ts-expect-error webkitdirectory 为浏览器非标属性（WeKnora folderInput 同款）
          webkitdirectory="true" data-testid="doc-upload-folder-input"
          onChange={(e) => { appendFiles(e.target.files); e.target.value = ''; }}
        />
      </section>
    </div>,
    document.body,
  );
}
