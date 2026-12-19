// DocUploadFlow 上传确认弹窗（31.5m-ui 一比一复刻 WeKnora
// views/knowledge/components/UploadConfirmDialog.vue）：
// 左=文件清单（继续添加下拉三通道 + 目的地面包屑 + 逐项移除/计数）
// + 中=配置分区导航（tags/chunking/multimodal/summary/question 五区，
// WeKnora navItems 同序同款状态徽标）+ 右=分区配置表单（chunking 含
// separators/token_limit/languages/父子分块；multimodal 含视觉模型/描述语言）。
// 确认 → 逐文件入全局上传任务队列（含目的地/标签随帧下发），弹窗即关。
// reparse 模式：文件清单替换为源文档面板，确认走 kb.doc.reparse 带覆盖。
// 字号对齐技能卡片正文（用户指定）：PageCard body 12px / line-height 22px，
// 弹窗正文统一 12px，容器继承 leading-[22px]；窗口放大到 1200px。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import { ChevronDown, Plus, X } from 'lucide-react';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBTagItem, PreviewResult } from './api/kbAdminApi';
import { CHUNKER_STRATEGY_OPTIONS, extractEnhance, extractImageCaption, uploadChunkerPrefill } from './kbSettingsPresentation';
import { kbUploadTasks } from './uploadTasks/uploadTasksState';

// SUPPORTED_EXTS 后端解析链支持的扩展名（对齐 parser registry 报错清单；前端选择时即校验；
// .doc/.xls 经 docling 纯 Go 解析桥支持，见 parser/docling_parser.go）
const SUPPORTED_EXTS = ['.csv', '.doc', '.docx', '.pptx', '.gif', '.htm', '.html', '.jfif', '.jpeg', '.jpg', '.json', '.markdown', '.md', '.pdf', '.png', '.tsv', '.txt', '.webp', '.xlsx', '.xls'];

// BINARY_EXTS 二进制格式（text() 解码必乱码——试切预览给出中文提示而非乱码）
const BINARY_EXTS = ['.pdf', '.doc', '.docx', '.pptx', '.xlsx', '.xls', '.gif', '.png', '.jpeg', '.jpg', '.jfif', '.webp'];

// PREVIEW_SOURCE_LIMIT 预览取样上限（64KB）
const PREVIEW_SOURCE_LIMIT = 64 * 1024;

// PREVIEW_DEBOUNCE_MS 配置变更 → 预览刷新的防抖
const PREVIEW_DEBOUNCE_MS = 500;

// SEPARATOR_OPTIONS 分隔符多选集（WeKnora separatorOptions 一比一）
const SEPARATOR_OPTIONS: { value: string; label: string }[] = [
  { value: '\n\n', label: '空行（\\n\\n）' },
  { value: '\n', label: '换行（\\n）' },
  { value: '。', label: '中文句号（。）' },
  { value: '！', label: '中文叹号（！）' },
  { value: '？', label: '中文问号（？）' },
  { value: '；', label: '中文分号（；）' },
  { value: ';', label: '英文分号（;）' },
  { value: ' ', label: '空格' },
];

// LANGUAGE_OPTIONS 切分语言集（WeKnora languageOptions 一比一）
const LANGUAGE_OPTIONS: { value: string; label: string }[] = [
  { value: 'de', label: '德语' },
  { value: 'en', label: '英语' },
  { value: 'zh', label: '中文' },
];

// CAPTION_LANGUAGE_OPTIONS 描述语言集（后端枚举 chinese/english/korean/russian；
// WeKnora multimodalConfig.descriptionLanguage 同选项）
const CAPTION_LANGUAGE_OPTIONS: { value: string; label: string }[] = [
  { value: 'chinese', label: '中文' },
  { value: 'english', label: 'English' },
  { value: 'korean', label: '한국어' },
  { value: 'russian', label: 'Русский' },
];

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

// ConfigSectionKey 配置分区 key（WeKnora ConfigSectionKey 可做子集：
// parser/asr/graph 无对应后端能力——本批登记不做）
type ConfigSectionKey = 'tags' | 'chunking' | 'multimodal' | 'summary' | 'question';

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
  // reparseDoc 重解析模式：非空时弹窗为 reparse 形态（源文档面板 + 确认走
  // kb.doc.reparse 带覆盖；WeKnora mode='reparse' 对齐）
  reparseDoc?: { docId: string; fileName: string } | null;
}

export function DocUploadFlow({ kbId, kbName, initialFiles, onUploaded, onClose, reparseDoc }: DocUploadFlowProps) {
  const { t } = useTranslation();
  const inputRef = useRef<HTMLInputElement>(null);
  const folderInputRef = useRef<HTMLInputElement>(null);
  const mode = reparseDoc ? 'reparse' as const : 'file' as const;
  const [files, setFiles] = useState<File[]>(() => initialFiles ? [...initialFiles] : []);
  const [error, setError] = useState('');
  const [section, setSection] = useState<ConfigSectionKey>(mode === 'reparse' ? 'chunking' : 'tags');
  const addOpenRef = useRef<HTMLDivElement>(null);
  const [addOpen, setAddOpen] = useState(false);
  // 切分配置（分区表单；WeKnora chunkingConfig 同字段）
  const [strategy, setStrategy] = useState('auto');
  const [chunkSize, setChunkSize] = useState(512);
  const [chunkOverlap, setChunkOverlap] = useState(80);
  const [separators, setSeparators] = useState<string[]>([]);
  const [tokenLimit, setTokenLimit] = useState(0);
  const [languages, setLanguages] = useState<string[]>([]);
  // 2026-12-19 用户拍板：新建库默认开启父子分块（对齐系统业务库）
  const [parentChild, setParentChild] = useState(true);
  const [parentChunkSize, setParentChunkSize] = useState(4096);
  // 多模态（图像描述；WeKnora multimodalConfig 同字段）
  const [captionEnabled, setCaptionEnabled] = useState(true);
  const [captionModel, setCaptionModel] = useState('');
  const [captionLanguage, setCaptionLanguage] = useState('');
  // 摘要区（WeKnora summary 区）
  const [summaryEnabled, setSummaryEnabled] = useState(true);
  // 问题生成区（WeKnora question 区）
  const [questionEnabled, setQuestionEnabled] = useState(false);
  // 2026-12-10 两级合并：上传表单默认值从所属库 enhance 配置预填——提交即
  // 完整文档级配置（整体覆盖库级，无字段歧义）
  const [enhanceModel, setEnhanceModel] = useState('');
  const [enhanceCount, setEnhanceCount] = useState(3);
  const [enhanceInstructions, setEnhanceInstructions] = useState('');
  // 标签区（WeKnora tags 区：库标签多选）
  const [tags, setTags] = useState<KBTagItem[]>([]);
  const [selectedTagIds, setSelectedTagIds] = useState<string[]>([]);
  const [tagsLoading, setTagsLoading] = useState(false);
  const [tagsLoadFailed, setTagsLoadFailed] = useState(false);
  const [newTagName, setNewTagName] = useState('');
  // 目的地（WeKnora destination 面包屑 + FolderPickerMenu：现有文档夹集选择）
  const [destPickerOpen, setDestPickerOpen] = useState(false);
  const [folders, setFolders] = useState<string[]>([]);
  const [targetFolder, setTargetFolder] = useState('');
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

  // 标签/文档夹装载（tags 区与目的地选择共用）
  useEffect(() => {
    let cancelled = false;
    setTagsLoading(true);
    Promise.all([kbAdminApi.listTags(kbId).catch(() => null), kbAdminApi.listDocs(kbId).catch(() => [])])
      .then(([tagList, docs]) => {
        if (cancelled) return;
        if (tagList) setTags(tagList); else setTagsLoadFailed(true);
        const dirSet = new Set<string>();
        for (const d of docs ?? []) {
          const p = (d.folder_path || '').replace(/\/+$/, '');
          if (p) dirSet.add(p);
        }
        setFolders([...dirSet].sort());
      })
      .finally(() => { if (!cancelled) setTagsLoading(false); });
    return () => { cancelled = true; };
  }, [kbId]);

  // 库级预填（2026-12-10 两级合并语义：表单默认=库级配置，用户修改后提交即
  // 整体覆盖）。chunker 段与 enhance 段同样预填——此前 chunker 漏回显，上传
  // 默认值（512/80/父子关）整段覆盖库级配置（如出厂系统库 500/50/父子开），
  // 父子分块被静默关闭、检索丢父块上下文（WeKnora UploadConfirmDialog 同款
  // 库级 chunking_config 预填语义，2026-12-14 真实 docx 排查确认）
  useEffect(() => {
    let cancelled = false;
    kbAdminApi.getKB(kbId).then((kb) => {
      if (cancelled) return;
      const p = uploadChunkerPrefill(kb.config_json);
      setStrategy(p.strategy);
      setChunkSize(p.chunkSize);
      setChunkOverlap(p.chunkOverlap);
      setParentChild(p.parentChild);
      setParentChunkSize(p.parentChunkSize);
      const e = extractEnhance(kb.config_json);
      // 2026-12-15 修复：库级 false 也要显式同步（此前只正向预填，库级关闭
      // 时 UI 保持自身默认再整体下发覆盖库级——业务系统库问题生成被静默打开）
      setQuestionEnabled(e.enabled);
      setSummaryEnabled(e.summary_enabled);
      if (e.model) setEnhanceModel(e.model);
      setEnhanceCount(e.question_count);
      // image_caption 段库级预填（此前完全漏回显——UI 恒 true 整体下发，
      // 业务系统库默认关闭被文档级覆盖强制打开，逐图 caption 回归）
      const ic = extractImageCaption(kb.config_json);
      setCaptionEnabled(ic.enabled);
      if (ic.model) setCaptionModel(ic.model);
      if (ic.language) setCaptionLanguage(ic.language);
    }).catch(() => { /* 配置读取失败保持默认 */ });
    return () => { cancelled = true; };
  }, [kbId]);

  // appendFiles 继续添加（校验扩展名；去重同名）
  const appendFiles = useCallback((list: FileList | null) => {
    if (!list || list.length === 0) return;
    setError('');
    const next: File[] = [];
    for (const file of Array.from(list)) {
      const ext = fileExt(file.name);
      if (!SUPPORTED_EXTS.includes(ext)) {
        setError(t('knowledge.unsupportedFormat', { ext: `「${ext || file.name}」` }));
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
      const res = await kbAdminApi.previewChunks(text, {
        type: strategy, chunk_size: chunkSize, chunk_overlap: chunkOverlap,
        separators: separators.length ? separators : undefined,
        token_limit: tokenLimit || undefined,
        languages: languages.length ? languages : undefined,
      });
      setPreview(res);
      setPreviewError('');
    } catch (e) {
      setPreview(null);
      setPreviewError(e instanceof Error ? e.message : String(e));
    } finally {
      setPreviewing(false);
    }
  }, [strategy, chunkSize, chunkOverlap, separators, tokenLimit, languages]);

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

  // buildOverride 文档级解析覆盖（随 upload_complete / reparse 下发；空段省略）
  const buildOverride = useCallback(() => ({
    chunker: {
      type: strategy, chunk_size: chunkSize || 512, chunk_overlap: chunkOverlap || 0,
      ...(separators.length ? { separators } : {}),
      ...(tokenLimit ? { token_limit: tokenLimit } : {}),
      ...(languages.length ? { languages } : {}),
      ...(parentChild ? { enable_parent_child: true, parent_chunk_size: parentChunkSize } : {}),
    },
    enhance: (questionEnabled || !summaryEnabled) ? {
      enabled: questionEnabled,
      summary_enabled: summaryEnabled,
      ...(enhanceModel ? { model: enhanceModel } : {}),
      ...(questionEnabled ? { question_count: Math.max(1, Math.min(10, enhanceCount || 3)) } : {}),
      ...(questionEnabled && enhanceInstructions ? { custom_instructions: enhanceInstructions } : {}),
    } : { enabled: false, summary_enabled: summaryEnabled },
    image_caption: {
      enabled: captionEnabled,
      ...(captionModel ? { model: captionModel } : {}),
      ...(captionLanguage ? { language: captionLanguage } : {}),
    },
  }), [strategy, chunkSize, chunkOverlap, separators, tokenLimit, languages, parentChild, parentChunkSize,
    captionEnabled, captionModel, captionLanguage, summaryEnabled, questionEnabled, enhanceModel, enhanceCount, enhanceInstructions]);

  // handleCreateTag 标签区行内新建（WeKnora 标签库在设置区管理——此处提供就近
  // 创建通道避免空库无选项可配）
  const handleCreateTag = useCallback(async () => {
    const name = newTagName.trim();
    if (!name) return;
    try {
      const tag = await kbAdminApi.createTag(kbId, name);
      setTags((cur) => [...cur, tag].sort((a, b) => a.name.localeCompare(b.name)));
      setSelectedTagIds((cur) => [...cur, tag.id]);
      setNewTagName('');
      setTagsLoadFailed(false);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [kbId, newTagName]);

  // handleConfirm 确认上传并解析：逐文件入全局任务队列（右上浮层承接进度与终态），
  // 弹窗即关（WeKnora UploadConfirmDialog → uploadQueue 行为对齐）
  const handleConfirm = useCallback(() => {
    const override = buildOverride();
    if (mode === 'reparse') {
      void (async () => {
        try {
          await kbAdminApi.reparseDoc(reparseDoc!.docId, override);
          onUploaded();
          onClose?.();
        } catch (e) {
          setError(e instanceof Error ? e.message : String(e));
        }
      })();
      return;
    }
    if (files.length === 0) return;
    kbUploadTasks.enqueue({
      kbId,
      kbName: kbName || kbId,
      targetFolder,
      tagIds: selectedTagIds,
      processConfig: override,
      uploads: files.map((file) => ({ file })),
    });
    setFiles([]);
    setError('');
    onUploaded();
    onClose?.();
  }, [mode, reparseDoc, buildOverride, files, kbId, kbName, targetFolder, selectedTagIds, onUploaded, onClose]);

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

  // navItems 分区导航（WeKnora navItems 同序同款状态徽标语义）
  const chunkerStatus = useMemo(() => {
    const parts: string[] = [strategy === 'auto' ? String(t('knowledge.uploadChunkerStatusAuto', { defaultValue: `自动 · ${chunkSize}` })) : `${String(t(`knowledge.chunkerStrategy.${strategy}`, strategy))} · ${chunkSize}`];
    if (parentChild) parts.push('父子');
    if (separators.length) parts.push(`${separators.length} 分隔`);
    return parts.join(' · ');
  }, [strategy, chunkSize, parentChild, separators, t]);
  const captionStatus = captionEnabled
    ? (captionLanguage ? CAPTION_LANGUAGE_OPTIONS.find((l) => l.value === captionLanguage)?.label ?? captionLanguage : String(t('knowledge.uploadImageStatusAuto', { defaultValue: '自动' })))
    : String(t('knowledge.uploadImageStatusOff', { defaultValue: '关闭' }));
  const summaryStatus = summaryEnabled ? String(t('knowledge.uploadSummaryOn', { defaultValue: '已开启' })) : String(t('knowledge.uploadSummaryOff', { defaultValue: '关闭' }));
  const questionStatus = questionEnabled
    ? String(t('knowledge.uploadEnhanceStatusOn', { defaultValue: `已开启 · ${Math.max(1, Math.min(10, enhanceCount || 3))} 问` }))
    : String(t('knowledge.uploadEnhanceStatusOff', { defaultValue: '关闭' }));
  const tagsStatus = selectedTagIds.length === 0 ? String(t('knowledge.uploadTagsNone', { defaultValue: '未选择' })) : String(t('knowledge.uploadTagsCount', { defaultValue: `${selectedTagIds.length} 个` }));
  const navItems: { key: ConfigSectionKey; label: string; status: string }[] = [
    ...(mode === 'file' ? [{ key: 'tags' as const, label: String(t('knowledge.uploadSectionTags', { defaultValue: '标签' })), status: tagsStatus }] : []),
    { key: 'chunking', label: String(t('knowledge.uploadSectionChunker', { defaultValue: '切分' })), status: chunkerStatus },
    { key: 'multimodal', label: String(t('knowledge.uploadSectionImage', { defaultValue: '图像描述' })), status: captionStatus },
    { key: 'summary', label: String(t('knowledge.uploadSectionSummary', { defaultValue: '文档摘要' })), status: summaryStatus },
    { key: 'question', label: String(t('knowledge.uploadSectionQuestion', { defaultValue: '问题生成' })), status: questionStatus },
  ];

  return createPortal(
    <div
      className="agent-management-selection-overlay"
      role="presentation"
      onMouseDown={(e) => { if (e.target === e.currentTarget) handleCancel(); }}
    >
      <section
        className="agent-management-upload-dialog flex w-[1200px] max-w-[94vw] flex-col leading-[22px]"
        role="dialog"
        aria-modal="true"
        aria-labelledby="kb-upload-title"
        data-testid="doc-upload"
        onMouseDown={(e) => e.stopPropagation()}
      >
        <header>
          <h2 id="kb-upload-title" className="text-[16px] font-medium">
            {mode === 'reparse' ? t('knowledge.uploadTitleReparse', { defaultValue: '重新解析' }) : t('knowledge.upload')}
          </h2>
          <button type="button" aria-label={t('common.close', { defaultValue: '关闭' })} data-testid="doc-upload-close" onClick={handleCancel}>
            <X size={18} aria-hidden="true" />
          </button>
        </header>

        {/* 三栏：文件清单 / 配置导航 / 配置面板（WeKnora upload-confirm-container 同构） */}
        <div className="flex min-h-0 flex-1 gap-4">
          {/* 左栏：文件清单 */}
          <div className="flex w-[320px] shrink-0 flex-col gap-2 border-r pr-3" data-testid="doc-upload-files-panel">
            <div className="flex items-center gap-2">
              <span className="text-[13px] font-medium">{t('knowledge.upload')}</span>
              {mode === 'file' && total > 0 && <span className="rounded bg-secondary px-1.5 py-0.5 text-[12px]" data-testid="doc-upload-count">{total}</span>}
              {mode === 'file' && (
                <div className="relative ml-auto" ref={addOpenRef}>
                  <button type="button" className="rounded border px-1.5 py-0.5 text-[12px]" data-testid="doc-upload-add-btn" onClick={() => { setAddOpen((v) => !v); setUrlOpen(false); }}>
                    <Plus size={12} className="inline" aria-hidden="true" />
                  </button>
                  {addOpen && !urlOpen && (
                    <div className="absolute right-0 z-10 mt-1 w-40 rounded-md border bg-white p-1 text-[12px] shadow-md dark:bg-gray-900" data-testid="doc-upload-add-menu">
                      <button type="button" className="w-full rounded px-2 py-1 text-left hover:bg-secondary" onClick={() => { setAddOpen(false); inputRef.current?.click(); }}>
                        {t('knowledge.uploadAddFile', { defaultValue: '上传文档' })}
                      </button>
                      <button type="button" className="w-full rounded px-2 py-1 text-left hover:bg-secondary" onClick={() => { setAddOpen(false); folderInputRef.current?.click(); }}>
                        {t('knowledge.uploadAddFolder', { defaultValue: '上传文件夹' })}
                      </button>
                      <button type="button" className="w-full rounded px-2 py-1 text-left hover:bg-secondary" data-testid="doc-upload-add-url" onClick={() => setUrlOpen(true)}>
                        {t('knowledge.importUrl')}
                      </button>
                    </div>
                  )}
                  {addOpen && urlOpen && (
                    <div className="absolute right-0 z-10 mt-1 w-56 rounded-md border bg-white p-2 text-[12px] shadow-md dark:bg-gray-900" data-testid="doc-upload-url-pane">
                      <input className="w-full rounded border px-2 py-1 text-[12px]" autoFocus placeholder="https://…" value={urlValue}
                        onChange={(e) => setUrlValue(e.target.value)}
                        onKeyDown={(e) => { if (e.key === 'Enter') void handleImportUrl(); }} />
                      <div className="mt-2 flex justify-end gap-1">
                        <button type="button" className="rounded border px-2 py-0.5" onClick={() => { setUrlOpen(false); setAddOpen(false); }}>
                          {t('common.cancel')}
                        </button>
                        <button type="button" className="rounded bg-[var(--color-action-primary)] px-2 py-0.5 text-white disabled:opacity-50" disabled={urlBusy || !urlValue.trim()} data-testid="doc-upload-url-submit" onClick={() => void handleImportUrl()}>
                          {t('knowledge.importSubmit')}
                        </button>
                      </div>
                    </div>
                  )}
                </div>
              )}
            </div>
            {/* 目的地（WeKnora destination-crumb：面包屑 + 下拉选择文档夹） */}
            {mode === 'file' && (
              <div className="relative" data-testid="doc-upload-destination">
                <button
                  type="button"
                  className="flex w-full items-center gap-1 rounded-md border px-2.5 py-1.5 text-[12px]"
                  aria-expanded={destPickerOpen}
                  data-testid="doc-upload-destination-btn"
                  onClick={() => setDestPickerOpen((v) => !v)}
                >
                  <span className="text-text-secondary">{t('knowledge.uploadDestination', { defaultValue: '上传至' })}</span>
                  <span className="ml-1 min-w-0 flex-1 truncate text-left font-medium">{targetFolder || kbName || kbId}</span>
                  <ChevronDown size={12} aria-hidden="true" />
                </button>
                {destPickerOpen && (
                  <div className="absolute left-0 right-0 z-10 mt-1 max-h-48 overflow-y-auto rounded-md border bg-white p-1 text-[12px] shadow-md dark:bg-gray-900" data-testid="doc-upload-dest-menu">
                    <button type="button" className={`w-full rounded px-2 py-1 text-left hover:bg-secondary ${!targetFolder ? 'bg-secondary font-medium' : ''}`} onClick={() => { setTargetFolder(''); setDestPickerOpen(false); }}>
                      {t('knowledge.uploadDestRoot', { defaultValue: '库根目录' })}
                    </button>
                    {folders.map((f) => (
                      <button key={f} type="button" className={`w-full rounded px-2 py-1 text-left hover:bg-secondary ${targetFolder === f ? 'bg-secondary font-medium' : ''}`} onClick={() => { setTargetFolder(f); setDestPickerOpen(false); }}>
                        {f}
                      </button>
                    ))}
                    {folders.length === 0 && <div className="px-2 py-1 text-[12px] text-text-secondary">{t('knowledge.uploadDestEmpty', { defaultValue: '暂无子文件夹（跟随上传路径自动建立）' })}</div>}
                  </div>
                )}
              </div>
            )}
            {mode === 'reparse' ? (
              <div className="rounded-md border px-2.5 py-2 text-[12px]" data-testid="doc-upload-reparse-source">
                <div className="truncate font-medium" title={reparseDoc!.fileName}>{reparseDoc!.fileName}</div>
                <div className="mt-1 text-[12px] text-text-secondary">{t('knowledge.uploadReparseHint', { defaultValue: '确认后将按下方配置重新解析该文档' })}</div>
              </div>
            ) : (
              <div className="min-h-0 flex-1 overflow-y-auto" data-testid="doc-upload-file-list">
                {files.length === 0 ? (
                  <div className="flex h-24 items-center justify-center text-[12px] text-text-secondary">{t('knowledge.uploadNoItems', { defaultValue: '暂无文件' })}</div>
                ) : (
                  <ul className="flex flex-col gap-1">
                    {files.map((f, i) => {
                      const relDir = f.webkitRelativePath ? f.webkitRelativePath.split('/').slice(0, -1).join('/') : '';
                      return (
                        <li key={`${f.name}-${i}`} className="flex items-center gap-2 rounded border px-2 py-1.5 text-[12px]" data-testid={`doc-upload-file-${i}`}>
                          <div className="min-w-0 flex-1">
                            <div className="truncate font-medium" title={f.name}>{f.name}</div>
                            <div className="text-[12px] text-text-secondary">
                              {relDir && <><span className="truncate" title={relDir}>{relDir}</span><span className="mx-0.5">·</span></>}
                              {formatSize(f.size)}
                            </div>
                          </div>
                          <button type="button" className="rounded p-1 hover:bg-secondary" aria-label={t('common.remove', { defaultValue: '移除' })} data-testid={`doc-upload-remove-${i}`} onClick={() => setFiles((cur) => cur.filter((_, j) => j !== i))}>
                            <X size={12} aria-hidden="true" />
                          </button>
                        </li>
                      );
                    })}
                  </ul>
                )}
              </div>
            )}
            {error && <p className="max-h-24 overflow-y-auto break-all text-[12px] text-red-500" data-testid="doc-upload-error">{error}</p>}
          </div>

          {/* 中栏：配置分区导航（WeKnora settings-nav 同款） */}
          <nav className="flex w-[170px] shrink-0 flex-col gap-1 border-r pr-3" aria-label={t('knowledge.uploadConfigNav', { defaultValue: '解析配置' })} data-testid="doc-upload-nav">
            <span className="mb-1 text-[12px] font-medium text-text-secondary">{t('knowledge.uploadConfigNav', { defaultValue: '解析配置' })}</span>
            {navItems.map((item) => (
              <button
                key={item.key}
                type="button"
                className={`flex flex-col gap-0.5 rounded-md px-2.5 py-1.5 text-left text-[12px] ${section === item.key ? 'bg-secondary font-medium' : 'hover:bg-secondary/60'}`}
                data-testid={`doc-upload-nav-${item.key}`}
                onClick={() => setSection(item.key)}
              >
                <span>{item.label}</span>
                <span className="text-[12px] text-text-secondary">{item.status}</span>
              </button>
            ))}
          </nav>

          {/* 右栏：当前分区配置表单 */}
          <div className="flex min-w-0 flex-1 flex-col gap-3 overflow-y-auto pr-1" data-testid="doc-upload-section">
            {section === 'tags' && mode === 'file' && (
              <div className="flex flex-col gap-3" data-testid="doc-upload-tags-panel">
                <div>
                  <h3 className="text-[16px] font-medium">{t('knowledge.uploadSectionTags', { defaultValue: '标签' })}</h3>
                  <p className="mt-1 text-[12px] text-text-secondary">{t('knowledge.uploadTagsDescription', { defaultValue: '为本次上传的文档指派库标签，便于按标签过滤检索。' })}</p>
                </div>
                <div className="flex flex-wrap gap-1.5" data-testid="doc-upload-tag-options">
                  {tags.map((tag) => {
                    const selected = selectedTagIds.includes(tag.id);
                    return (
                      <button
                        key={tag.id}
                        type="button"
                        className={`rounded-full border px-2.5 py-0.5 text-[12px] ${selected ? 'border-[var(--color-action-primary)] bg-[var(--color-action-primary)] text-white' : 'hover:bg-secondary'}`}
                        data-testid={`doc-upload-tag-${tag.id}`}
                        onClick={() => setSelectedTagIds((cur) => selected ? cur.filter((x) => x !== tag.id) : [...cur, tag.id])}
                      >
                        {tag.name}
                      </button>
                    );
                  })}
                  {tagsLoading && <span className="text-[12px] text-text-secondary">{t('common.loading')}</span>}
                  {!tagsLoading && tags.length === 0 && !tagsLoadFailed && (
                    <span className="text-[12px] text-text-secondary">{t('knowledge.uploadTagsEmpty', { defaultValue: '标签库为空，可在下方新建' })}</span>
                  )}
                  {tagsLoadFailed && <span className="text-[12px] text-red-500">{t('knowledge.uploadTagsLoadFailed', { defaultValue: '标签加载失败，请重试' })}</span>}
                </div>
                <div className="flex items-center gap-1.5">
                  <input
                    className="w-40 rounded border px-2 py-1 text-[12px]" placeholder={t('knowledge.uploadTagsNewPlaceholder', { defaultValue: '新建标签' })}
                    value={newTagName} maxLength={128}
                    onChange={(e) => setNewTagName(e.target.value)}
                    onKeyDown={(e) => { if (e.key === 'Enter') void handleCreateTag(); }}
                    data-testid="doc-upload-tag-new-input"
                  />
                  <button type="button" className="rounded border px-2 py-1 text-[12px] disabled:opacity-50" disabled={!newTagName.trim()} data-testid="doc-upload-tag-new-btn" onClick={() => void handleCreateTag()}>
                    {t('knowledge.uploadTagsNewBtn', { defaultValue: '新建' })}
                  </button>
                </div>
              </div>
            )}
            {section === 'chunking' && (
              <div className="flex flex-col gap-3" data-testid="doc-upload-chunker-panel">
                <div>
                  <h3 className="text-[16px] font-medium">{t('knowledge.uploadSectionChunker', { defaultValue: '切分' })}</h3>
                  <p className="mt-1 text-[12px] text-text-secondary">{t('knowledge.uploadChunkerDescription', { defaultValue: '切分策略与参数决定文档入库的块粒度；试切预览即时生效。' })}</p>
                </div>
                <div className="grid grid-cols-3 gap-2">
                  <label className="flex flex-col gap-1 text-[12px]">
                    {t('knowledge.uploadChunkerStrategy', { defaultValue: '切分策略' })}
                    <select className="rounded border px-2 py-1 text-[12px]" data-testid="doc-upload-strategy" value={strategy}
                      onChange={(e) => setStrategy(e.target.value)}>
                      {CHUNKER_STRATEGY_OPTIONS.map((s) => (
                        <option key={s} value={s}>{t(`knowledge.chunkerStrategy.${s}`, s)}</option>
                      ))}
                    </select>
                    <span className="text-[12px] text-text-secondary">{t(`knowledge.chunkerStrategyHint.${strategy}`, '')}</span>
                  </label>
                  <label className="flex flex-col gap-1 text-[12px]">
                    {t('knowledge.wizard.chunkSizeLabel')}
                    <input className="rounded border px-2 py-1 text-[12px]" type="number" min={1} data-testid="doc-upload-chunk-size"
                      value={chunkSize} onChange={(e) => setChunkSize(Number(e.target.value) || 512)} />
                    <span className="text-[12px] text-text-secondary">{t('knowledge.uploadChunkSizeHint', { defaultValue: 'auto 下仍生效' })}</span>
                  </label>
                  <label className="flex flex-col gap-1 text-[12px]">
                    {t('knowledge.wizard.chunkOverlapLabel')}
                    <input className="rounded border px-2 py-1 text-[12px]" type="number" min={0} data-testid="doc-upload-chunk-overlap"
                      value={chunkOverlap} onChange={(e) => setChunkOverlap(Number(e.target.value) || 0)} />
                  </label>
                </div>
                {/* 分隔符 / token 上限 / 语言 / 父子分块（WeKnora chunkingConfig 同字段） */}
                <div className="flex flex-col gap-2 text-[12px]">
                  <div className="flex items-start gap-2">
                    <span className="w-24 shrink-0 pt-1">{t('knowledge.uploadSeparators', { defaultValue: '分隔符' })}</span>
                    <div className="flex flex-wrap gap-1" data-testid="doc-upload-separators">
                      {SEPARATOR_OPTIONS.map((opt) => {
                        const selected = separators.includes(opt.value);
                        return (
                          <button
                            key={opt.value}
                            type="button"
                            className={`rounded border px-1.5 py-0.5 text-[12px] ${selected ? 'border-[var(--color-action-primary)] bg-[var(--color-action-primary)] text-white' : 'hover:bg-secondary'}`}
                            data-testid={`doc-upload-sep-${encodeURIComponent(opt.value)}`}
                            onClick={() => setSeparators((cur) => selected ? cur.filter((x) => x !== opt.value) : [...cur, opt.value])}
                          >
                            {opt.label}
                          </button>
                        );
                      })}
                    </div>
                  </div>
                  <div className="flex items-center gap-2">
                    <span className="w-24 shrink-0">{t('knowledge.uploadTokenLimit', { defaultValue: 'Token 上限' })}</span>
                    <input className="w-28 rounded border px-2 py-1 text-[12px]" type="number" min={0} data-testid="doc-upload-token-limit"
                      value={tokenLimit} onChange={(e) => setTokenLimit(Math.max(0, Number(e.target.value) || 0))} />
                    <span className="text-[12px] text-text-secondary">{t('knowledge.uploadTokenLimitHint', { defaultValue: '0 = 不启用；超限时块大小按 token 预算收缩' })}</span>
                  </div>
                  <div className="flex items-start gap-2">
                    <span className="w-24 shrink-0 pt-1">{t('knowledge.uploadLanguages', { defaultValue: '切分语言' })}</span>
                    <div className="flex gap-1" data-testid="doc-upload-languages">
                      {LANGUAGE_OPTIONS.map((opt) => {
                        const selected = languages.includes(opt.value);
                        return (
                          <button
                            key={opt.value}
                            type="button"
                            className={`rounded border px-2 py-0.5 text-[12px] ${selected ? 'border-[var(--color-action-primary)] bg-[var(--color-action-primary)] text-white' : 'hover:bg-secondary'}`}
                            data-testid={`doc-upload-lang-${opt.value}`}
                            onClick={() => setLanguages((cur) => selected ? cur.filter((x) => x !== opt.value) : [...cur, opt.value])}
                          >
                            {opt.label}
                          </button>
                        );
                      })}
                    </div>
                  </div>
                  <div className="flex items-center gap-2">
                    <span className="w-24 shrink-0">{t('knowledge.uploadParentChild', { defaultValue: '父子分块' })}</span>
                    <input type="checkbox" data-testid="doc-upload-parent-child" checked={parentChild} onChange={(e) => setParentChild(e.target.checked)} />
                    {parentChild && (
                      <label className="flex items-center gap-1 text-[12px]">
                        {t('knowledge.uploadParentChunkSize', { defaultValue: '父块大小' })}
                        <input className="w-24 rounded border px-2 py-1 text-[12px]" type="number" min={512} max={8192} step={64} data-testid="doc-upload-parent-size"
                          value={parentChunkSize} onChange={(e) => setParentChunkSize(Math.max(512, Number(e.target.value) || 4096))} />
                      </label>
                    )}
                  </div>
                </div>
                {/* 示例一键填充（KBChunkingDebug sample-presets 对齐） */}
                <div className="flex items-center gap-1.5 text-[12px]">
                  <span className="text-text-secondary">{t('knowledge.uploadSampleLabel', { defaultValue: '示例' })}</span>
                  {PREVIEW_SAMPLES.map((s) => (
                    <button key={s.id} type="button" className="rounded border px-2 py-0.5" data-testid={`doc-upload-sample-${s.id}`}
                      onClick={() => setPreviewSource(s.build())}>
                      {s.label}
                    </button>
                  ))}
                  {pendingBinary && <span className="ml-auto text-text-secondary">{t('knowledge.uploadPreviewBinary', { defaultValue: 'Excel/PDF 等二进制格式暂不支持上传前试切，入库解析后可在分块列表查看实际切分效果' })}</span>}
                </div>
                {previewError && <span className="text-[12px] text-red-500" data-testid="doc-upload-preview-error">{previewError}</span>}
                {/* 统计条 + tier 标签（WeKnora chunk-stats/profile 对齐） */}
                {preview && (
                  <div className="flex items-center gap-2 rounded border px-2.5 py-1.5 text-[12px]" data-testid="doc-upload-preview-stats">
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
                          className="flex w-full items-center gap-2 px-2.5 py-1.5 text-[12px] text-left"
                          onClick={() => setExpanded((cur) => { const n = new Set(cur); if (n.has(i)) { n.delete(i); } else { n.add(i); } return n; })}
                        >
                          <span className="rounded bg-blue-100 px-1 text-[10px] text-blue-700 dark:bg-blue-900 dark:text-blue-200">#{i + 1}</span>
                          <span className="text-text-secondary">{c.text.length} 字 · ~{estimateTokens(c.text)} tok</span>
                          {start >= 0 && <span className="text-text-secondary opacity-70">[{start}–{end}]</span>}
                          <ChevronDown size={12} className={`ml-auto transition-transform ${open ? 'rotate-180' : ''}`} aria-hidden="true" />
                        </button>
                        {open && (
                          <pre className="whitespace-pre-wrap break-all border-t px-2.5 py-1.5 text-[12px]">{c.text}</pre>
                        )}
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
            {section === 'multimodal' && (
              <div className="flex flex-col gap-3" data-testid="doc-upload-image-panel">
                <div>
                  <h3 className="text-[16px] font-medium">{t('knowledge.uploadSectionImage', { defaultValue: '图像描述' })}</h3>
                  <p className="mt-1 text-[12px] text-text-secondary">{t('knowledge.uploadImageHint', { defaultValue: '开启后按所选视觉模型与语言生成图片描述，以 <image_caption> 标签内联到原文位置参与检索；无可用视觉模型时自动跳过仅收正文。' })}</p>
                </div>
                <label className="flex items-center gap-2 text-[12px]">
                  <input type="checkbox" data-testid="doc-upload-caption-enabled" checked={captionEnabled}
                    onChange={(e) => setCaptionEnabled(e.target.checked)} />
                  {t('knowledge.uploadCaptionEnabled', { defaultValue: '文档内嵌图片生成描述' })}
                </label>
                {captionEnabled && (
                  <>
                    <label className="flex flex-col gap-1 text-[12px]">
                      {t('knowledge.uploadCaptionModel', { defaultValue: '视觉模型' })}
                      <input className="rounded border px-2 py-1 text-[12px]" data-testid="doc-upload-caption-model"
                        placeholder={t('knowledge.uploadCaptionModelPlaceholder', { defaultValue: '留空使用默认视觉模型' })}
                        value={captionModel} onChange={(e) => setCaptionModel(e.target.value)} />
                    </label>
                    <label className="flex flex-col gap-1 text-[12px]">
                      {t('knowledge.uploadCaptionLanguage', { defaultValue: '描述语言' })}
                      <select className="rounded border px-2 py-1 text-[12px]" data-testid="doc-upload-caption-language" value={captionLanguage}
                        onChange={(e) => setCaptionLanguage(e.target.value)}>
                        <option value="">{t('knowledge.uploadCaptionLanguageAuto', { defaultValue: '自动（默认英文）' })}</option>
                        {CAPTION_LANGUAGE_OPTIONS.map((o) => (
                          <option key={o.value} value={o.value}>{o.label}</option>
                        ))}
                      </select>
                      <span className="text-[12px] text-text-secondary">{t('knowledge.uploadCaptionLanguageHint', { defaultValue: '图片描述的输出语言' })}</span>
                    </label>
                  </>
                )}
              </div>
            )}
            {section === 'summary' && (
              <div className="flex flex-col gap-3" data-testid="doc-upload-summary-panel">
                <div>
                  <h3 className="text-[16px] font-medium">{t('knowledge.uploadSectionSummary', { defaultValue: '文档摘要' })}</h3>
                  <p className="mt-1 text-[12px] text-text-secondary">{t('knowledge.uploadSummaryDescription', { defaultValue: '解析完成后生成文档摘要与 AI 标签，展示在文档详情。' })}</p>
                </div>
                <label className="flex items-center gap-2 text-[12px]">
                  <input type="checkbox" data-testid="doc-upload-summary-enabled" checked={summaryEnabled}
                    onChange={(e) => setSummaryEnabled(e.target.checked)} />
                  {t('knowledge.uploadSummaryEnabled', { defaultValue: '生成文档摘要与标签' })}
                </label>
                {!summaryEnabled && (
                  <p className="text-[12px] text-text-secondary">{t('knowledge.uploadSummaryOffHint', { defaultValue: '关闭后仅执行下方问题生成（如已开启），文档无摘要展示。' })}</p>
                )}
              </div>
            )}
            {section === 'question' && (
              <div className="flex flex-col gap-3" data-testid="doc-upload-enhance-panel">
                <div>
                  <h3 className="text-[16px] font-medium">{t('knowledge.uploadSectionQuestion', { defaultValue: '问题生成' })}</h3>
                  <p className="mt-1 text-[12px] text-text-secondary">{t('knowledge.uploadEnhanceHint', { defaultValue: '逐块生成相关问题并独立索引，提高检索召回。' })}</p>
                </div>
                <label className="flex items-center gap-2 text-[12px]">
                  <input type="checkbox" data-testid="doc-upload-enhance-enabled" checked={questionEnabled}
                    onChange={(e) => setQuestionEnabled(e.target.checked)} />
                  {t('knowledge.uploadQuestionEnabled', { defaultValue: '解析完成后执行问题生成' })}
                </label>
                {questionEnabled && (
                  <>
                    <label className="flex flex-col gap-1 text-[12px]">
                      {t('knowledge.wizard.enhanceModelLabel')}
                      <input className="rounded border px-2 py-1 text-[12px]" data-testid="doc-upload-enhance-model"
                        placeholder={t('knowledge.uploadEnhanceModelPlaceholder', { defaultValue: '留空使用默认模型' })}
                        value={enhanceModel} onChange={(e) => setEnhanceModel(e.target.value)} />
                    </label>
                    <label className="flex flex-col gap-1 text-[12px]">
                      {t('knowledge.wizard.enhanceQuestionCountLabel')}
                      <input className="rounded border px-2 py-1 text-[12px]" data-testid="doc-upload-enhance-count" type="number" min={1} max={10}
                        value={enhanceCount} onChange={(e) => setEnhanceCount(Number(e.target.value) || 3)} />
                      <span className="text-[12px] text-text-secondary">{t('knowledge.wizard.enhanceQuestionCountHint')}</span>
                    </label>
                    <label className="flex flex-col gap-1 text-[12px]">
                      {t('knowledge.uploadEnhanceInstructions', { defaultValue: '自定义指令' })}
                      <textarea className="h-20 rounded border p-2 text-[12px]" data-testid="doc-upload-enhance-instructions" maxLength={4000}
                        placeholder={t('knowledge.uploadEnhanceInstructionsHint', { defaultValue: '追加到问题生成指令（可选，≤4000 字）' })}
                        value={enhanceInstructions} onChange={(e) => setEnhanceInstructions(e.target.value)} />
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
            className="rounded-full border px-4 py-1 text-[14px]"
            data-testid="doc-upload-cancel-btn"
            onClick={handleCancel}
          >
            {mode === 'reparse' ? t('common.cancel') : t('knowledge.uploadCancel')}
          </button>
          <button
            type="button"
            className="rounded-full bg-[var(--color-action-primary)] px-4 py-1 text-[14px] text-white disabled:opacity-50"
            data-testid="doc-upload-confirm-btn"
            disabled={mode === 'file' && files.length === 0}
            onClick={handleConfirm}
          >
            {mode === 'reparse'
              ? t('knowledge.uploadStartReparse', { defaultValue: '开始重新解析' })
              : t('knowledge.uploadStart')}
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
