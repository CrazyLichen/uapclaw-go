// KBDetailContent 知识库详情页（30.10 对齐专家详情形态；31.5b 全面对齐技能详情页）：
// detail-back 返回（返回文案/图标/间距同专家）+ 右侧操作区（新建下拉 / 上传胶囊 / 更多菜单内删除）
// + DetailSection 库配置 + 双页签（文件预览 / 检索测试，同高双 Tab 对齐技能详情内容详情/文件预览）。
// 数据加载 + kbTaskEventStore 订阅（实时刷新）+ 断线重连 kb.task.progress 兜底。
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { ArrowDownToLine, History, RefreshCw, SquarePen, Trash2 } from 'lucide-react';
import BackIcon from '../../assets/work-mode/arrow-left.svg?react';
import MoreIcon from '../../assets/work-mode/more-rimless.svg?react';
import FileCopyIcon from '../../assets/agent-management/file-copy.svg?react';
import { writeClipboard } from '../../utils/writeClipboard';
import {
  Button, Dialog, DetailSection, EntityHeader, FilePreviewContent, FilePreviewPanel, FilePreviewTree,
  PageToolbar, Tabs, downloadPreviewFile, getPreviewCopyText, isPreviewableImagePath,
} from '../../components/ui';
import type { FilePreviewContentFile, FilePreviewTreeNode } from '../../components/ui';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBDocItem, KBTaskItem } from './api/kbAdminApi';
import type { KBListItem } from './knowledgePresentation';
import { DocUploadFlow } from './DocUploadFlow';
import { DocCreateMenu } from './DocCreateMenu';
import { DocManageDrawer } from './DocManageDrawer';
import { SearchTestPanel } from './SearchTestPanel';
import { kbTaskEventStore } from './taskEventStore';
import { activeTasksOf } from './docListPresentation';
import { getDocBlobUrl, revokeDocBlobUrl } from './docDownload';

// KBConfigView config_json 展示视图（缺段回退"未配置"）
interface KBConfigView {
  embedModel: string;
  embedUrl: string;
  chunkerType: string;
  chunkSize: string;
  chunkOverlap: string;
  topK: string;
  threshold: string;
}

// parseKBConfig 解析 config_json 为展示行（坏 JSON/缺段逐项回退）
function parseKBConfig(configJson: string): KBConfigView {
  const none = '';
  let c: { embedding?: { model?: string; base_url?: string }; chunker?: { type?: string; chunk_size?: number; chunk_overlap?: number }; retrieval?: { top_k?: number; score_threshold?: number | null } } = {};
  try {
    const parsed = JSON.parse(configJson);
    if (parsed && typeof parsed === 'object') c = parsed;
  } catch { /* 坏 JSON → 全部回退"未配置" */ }
  return {
    embedModel: c.embedding?.model ?? none,
    embedUrl: c.embedding?.base_url ?? none,
    chunkerType: c.chunker?.type ?? none,
    chunkSize: c.chunker?.chunk_size != null ? String(c.chunker.chunk_size) : none,
    chunkOverlap: c.chunker?.chunk_overlap != null ? String(c.chunker.chunk_overlap) : none,
    topK: c.retrieval?.top_k != null ? String(c.retrieval.top_k) : none,
    threshold: c.retrieval?.score_threshold != null ? String(c.retrieval.score_threshold) : none,
  };
}

// ConfigRow 配置行（label + value；空值显示"未配置"）
function ConfigRow({ label, value, noneLabel }: { label: string; value: string; noneLabel: string }) {
  return (
    <div className="flex gap-2 text-sm" data-testid="kb-config-row">
      <span className="w-40 shrink-0 opacity-60">{label}</span>
      <span className="min-w-0 break-all">{value || <span className="opacity-40">{noneLabel}</span>}</span>
    </div>
  );
}

// PREVIEWABLE_EXTS 文本类可预览扩展名（其余文本外格式走"不可预览/下载"路径；图片由
// FilePreviewContent 按 isPreviewableImagePath 走 downloadUrl 图片预览）
const PREVIEWABLE_EXTS = ['.md', '.markdown', '.txt', '.csv', '.json', '.tsv', '.htm', '.html'];

// docExt 文档扩展名（小写，无扩展名回空串）
function docExt(doc: KBDocItem): string {
  const name = doc.file_name || '';
  const dot = name.lastIndexOf('.');
  return dot >= 0 ? name.slice(dot).toLowerCase() : '';
}

// docStatusBadge 解析状态 → 树节点状态徽标（文本 + 语义配色；31.5b 反馈：树节点标注解析状态）。
// task（活动任务）优先生效：kb_task.progress 0-100 经事件流实时推送，台账行可能滞后；
// processing 徽标带进度百分比，completed/succeeded 归一为成功
function docStatusBadge(doc: KBDocItem, t: (k: string) => string, task?: KBTaskItem): { statusLabel: string; statusVariant: 'ok' | 'warn' | 'error' } | null {
  if (task && (task.status === 'processing' || task.status === 'pending')) {
    return { statusLabel: `${t(`knowledge.docStatus.${task.status}`)} ${Math.round(task.progress)}%`, statusVariant: 'warn' };
  }
  // 台账行滞后归一：任务已 completed 而文档行未刷 → 成功
  if (doc.parse_status === 'pending' || doc.parse_status === 'processing') {
    return { statusLabel: task?.status === 'completed' ? t('knowledge.docStatus.succeeded') : t(`knowledge.docStatus.${doc.parse_status}`), statusVariant: task?.status === 'completed' ? 'ok' : 'warn' };
  }
  switch (doc.parse_status) {
    case 'succeeded': return { statusLabel: t('knowledge.docStatus.succeeded'), statusVariant: 'ok' };
    case 'failed': return { statusLabel: t('knowledge.docStatus.failed'), statusVariant: 'error' };
    default: return null;
  }
}

// buildDocTree 文档 → 文件预览树（按 folder_path 分组目录节点；previewable 仅文本/图片类；
// 文件节点带解析状态徽标）
function buildDocTree(docs: KBDocItem[], t: (k: string) => string, activeTasks: Map<string, KBTaskItem>): FilePreviewTreeNode[] {
  const dirs = new Map<string, FilePreviewTreeNode>();
  const files: FilePreviewTreeNode[] = [];
  for (const doc of docs) {
    const ext = docExt(doc);
    const previewable = PREVIEWABLE_EXTS.includes(ext) || isPreviewableImagePath(doc.file_name || '');
    const badge = docStatusBadge(doc, t, activeTasks.get(doc.id));
    const node: FilePreviewTreeNode = {
      path: doc.id,
      label: doc.file_name,
      kind: 'file',
      previewable,
      ...badge,
    };
    const dir = (doc.folder_path || '').replace(/^\/+|\/+$/g, '');
    if (!dir) {
      files.push(node);
      continue;
    }
    let cur: FilePreviewTreeNode | undefined;
    let prefix = '';
    for (const seg of dir.split('/')) {
      prefix = prefix ? `${prefix}/${seg}` : seg;
      if (!dirs.has(prefix)) dirs.set(prefix, { path: `dir:${prefix}`, label: seg, kind: 'directory', children: [] });
      cur = dirs.get(prefix);
    }
    cur?.children?.push(node);
  }
  return [...dirs.values(), ...files];
}

// KBDetailContentProps 详情页入参（kb 为列表页带入的库对象，标题/配置即时渲染）
interface KBDetailContentProps {
  kbId: string;
  kb?: KBListItem | null;
  onBack: () => void;
}

export function KBDetailContent({ kbId, kb: initialKB, onBack }: KBDetailContentProps) {
  const { t } = useTranslation();
  const [kb, setKb] = useState<KBListItem | null>(initialKB ?? null);
  const [docs, setDocs] = useState<KBDocItem[]>([]);
  const [docsLoading, setDocsLoading] = useState(false);
  const [error, setError] = useState('');
  // 30.9a：导入失败信息（含 DOC_DUPLICATE 错误码，DocCreateMenu 展示）
  const [importError, setImportError] = useState<{ message?: string; error_code?: string } | null>(null);
  // 31.5b：上传弹框（DocUploadFlow 自带 portal 弹层，条件渲染不再外套 Dialog）/ 删除库确认框 / 更多菜单
  const [uploadOpen, setUploadOpen] = useState(false);
  const [deleteConfirm, setDeleteConfirm] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState('');
  const [menuOpen, setMenuOpen] = useState(false);
  // 31.5b：双页签（文件预览 / 检索测试）——文件预览对齐技能详情 FilePreviewPanel 形态
  const [detailTab, setDetailTab] = useState<'files' | 'search'>('files');
  const [selectedDocId, setSelectedDocId] = useState<string | null>(null);
  const [docPreviewText, setDocPreviewText] = useState<string | null>(null);
  const [docPreviewUrl, setDocPreviewUrl] = useState<string | null>(null);
  const [docPreviewStatus, setDocPreviewStatus] = useState<'idle' | 'loading' | 'success' | 'error'>('idle');
  // 31.5b 反馈：文档管理抽屉（分块编辑/版本回滚等），对齐连接器选择抽屉形态
  const [manageDocId, setManageDocId] = useState<string | null>(null);
  // 31.5b 反馈：删除文档二次确认（向量库→台账，成功后清除选中并刷新）
  const [deleteDocConfirm, setDeleteDocConfirm] = useState<KBDocItem | null>(null);
  const [deletingDoc, setDeletingDoc] = useState(false);
  const [deleteDocError, setDeleteDocError] = useState('');
  // 解析进度：活动任务快照（kb.task 事件流实时刷新；31.5b 反馈——待解析/无进度不可感知）
  const [tasks, setTasks] = useState<KBTaskItem[]>([]);

  const reload = useCallback(async () => {
    setDocsLoading(true);
    try {
      const [detail, list, progress] = await Promise.all([
        kbAdminApi.getKB(kbId),
        kbAdminApi.listDocs(kbId),
        kbAdminApi.taskProgress({ task_ids: [], kb_id: kbId }),
      ]);
      setKb(detail);
      setDocs(list);
      kbTaskEventStore.alignByProgress(progress);
      setError('');
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setDocsLoading(false);
    }
  }, [kbId]);

  useEffect(() => {
    kbTaskEventStore.attach();
    // 任务事件 → 活动任务快照（进度徽标/进度条实时刷新；31.5b 反馈根因修复：
    // 此前订阅被移除导致解析状态停在上次快照值）
    const unsub = kbTaskEventStore.notifyOnChange(() => {
      setTasks(kbTaskEventStore.getTasksForKB(kbId));
    });
    void reload();
    return () => { unsub(); };
  }, [kbId, reload]);

  // 30.9a：URL 导入 / 手写 Markdown（失败保留错误码供 DocCreateMenu 提示）
  const handleImportUrl = useCallback(async (url: string) => {
    try {
      await kbAdminApi.importUrl({ kb_id: kbId, url });
      setImportError(null);
    } catch (e) {
      setImportError(e as { message?: string; error_code?: string });
      throw e;
    }
  }, [kbId]);

  const handleImportManual = useCallback(async (p: { file_name: string; content: string }) => {
    try {
      await kbAdminApi.importManual({ kb_id: kbId, file_name: p.file_name, content: p.content });
      setImportError(null);
    } catch (e) {
      setImportError(e as { message?: string; error_code?: string });
      throw e;
    }
  }, [kbId]);

  // 31.5b：删除库（确认后 kb.kb.delete → 返回列表）；系统库（readonly）后端拒绝，菜单项禁用
  const handleDeleteKB = useCallback(async () => {
    setDeleting(true);
    setDeleteError('');
    try {
      await kbAdminApi.deleteKB(kbId);
      setDeleting(false);
      setDeleteConfirm(false);
      onBack();
    } catch (e) {
      setDeleting(false);
      setDeleteError(e instanceof Error ? e.message : String(e));
    }
  }, [kbId, onBack]);

  // selectDoc 选中文档并加载预览内容（文本类解码 UTF-8；图片/二进制取 blob URL 走图片预览或下载）
  const selectDoc = useCallback((docId: string) => {
    const doc = docs.find((d) => d.id === docId);
    if (!doc) return;
    setSelectedDocId(docId);
    setDocPreviewText(null);
    setDocPreviewUrl(null);
    const ext = docExt(doc);
    const isText = PREVIEWABLE_EXTS.includes(ext);
    // 全类型统一取 blob URL：图片走图片预览，其余格式供 FilePreviewContent 下载兜底
    setDocPreviewStatus('loading');
    const filePath = doc.final_path || doc.file_name;
    getDocBlobUrl(filePath)
      .then((url) => {
        setDocPreviewUrl(url);
        if (isText) {
          // 文本类：从同一 blob 解码 UTF-8 文本（getDocBlobUrl 已缓存，无二次拉取）
          return blobTextOf(url).then((text) => setDocPreviewText(text));
        }
        return undefined;
      })
      .then(() => setDocPreviewStatus('success'))
      .catch(() => setDocPreviewStatus('error'));
  }, [docs]);

  // blobTextOf 从 blob URL 读回文本（仅文本预览用；fetch 本地 blob URL 无网络开销）
  async function blobTextOf(url: string): Promise<string> {
    return (await fetch(url)).text();
  }

  // docTree 文档树（文件预览页签左侧）；docPreviewFile 右侧预览文件描述
  const docTree = useMemo(() => buildDocTree(docs, t, activeTasksOf(tasks)), [docs, t, tasks]);
  const selectedDoc = selectedDocId ? docs.find((d) => d.id === selectedDocId) ?? null : null;
  // 选中文档的活动任务（进度条 + 阶段描述消费）
  const selectedTask = selectedDoc ? activeTasksOf(tasks).get(selectedDoc.id) ?? null : null;

  // handleReparseSelected 对当前预览文档发起重解析并刷新树状态徽标
  const handleReparseSelected = useCallback(async () => {
    if (!selectedDoc) return;
    try {
      await kbAdminApi.reparseDoc(selectedDoc.id);
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [selectedDoc, reload]);

  // handleDeleteDocConfirmed 确认后删除文档（kb.doc.delete：向量库先删→台账后删），
  // 成功清除预览选中并刷新文档树
  const handleDeleteDocConfirmed = useCallback(async () => {
    if (!deleteDocConfirm) return;
    setDeletingDoc(true);
    setDeleteDocError('');
    try {
      await kbAdminApi.deleteDoc(deleteDocConfirm.id);
      if (deleteDocConfirm.final_path) revokeDocBlobUrl(deleteDocConfirm.final_path);
      if (selectedDocId === deleteDocConfirm.id) {
        setSelectedDocId(null);
        setDocPreviewText(null);
        setDocPreviewUrl(null);
        setDocPreviewStatus('idle');
      }
      setDeleteDocConfirm(null);
      setDeletingDoc(false);
      await reload();
    } catch (e) {
      setDeletingDoc(false);
      setDeleteDocError(e instanceof Error ? e.message : String(e));
    }
  }, [deleteDocConfirm, selectedDocId, reload]);
  const docPreviewFile: FilePreviewContentFile | null = useMemo(() => {
    if (!selectedDoc) return null;
    // 切换加载中沿用上一次内容占位，避免预览面板高度塌缩（对齐技能详情行为）
    if (docPreviewStatus === 'loading') {
      return { path: selectedDoc.id, content: docPreviewText, downloadUrl: docPreviewUrl };
    }
    // path 传 file_name（非 doc id）：FilePreviewContent 按 path 判定渲染类型
    // （md/json/图片），标题展示也用它（31.5b 反馈②：右侧不再出现 UUID 标题）
    return { path: selectedDoc.file_name, content: docPreviewText, downloadUrl: docPreviewUrl };
  }, [selectedDoc, docPreviewStatus, docPreviewText, docPreviewUrl]);

  // handleCopySelected 复制当前预览文本（专家预览同款 writeClipboard 链）
  const handleCopySelected = useCallback(async () => {
    if (!docPreviewText) return;
    await writeClipboard(getPreviewCopyText(selectedDoc?.file_name ?? '', docPreviewText));
  }, [selectedDoc, docPreviewText]);

  // handleDownloadSelected 下载当前文档（文本走内容、二进制走 blob URL）
  const handleDownloadSelected = useCallback(async () => {
    if (!selectedDoc) return;
    const ok = await downloadPreviewFile({
      filename: selectedDoc.file_name,
      content: docPreviewText,
      downloadUrl: docPreviewUrl,
    });
    if (!ok) setError(t('artifacts.downloadFailed', { name: selectedDoc.file_name }));
  }, [selectedDoc, docPreviewText, docPreviewUrl, t]);

  const cfg = parseKBConfig(kb?.config_json ?? '');

  return (
    // 对齐技能详情骨架：根 flex 列（不滚动）+ 顶层 detail-back（返回/图标/间距同专家）+ detail-body 自滚动
    <div className="knowledge-page flex min-h-0 flex-1 flex-col" data-testid="kb-detail">
      <button type="button" className="detail-back" data-testid="kb-detail-back" onClick={onBack}>
        <BackIcon aria-hidden="true" />
        {t('agentManagement.actions.back')}
      </button>
      <div className="detail-body min-h-0 flex-1 overflow-y-auto" data-testid="kb-detail-body">
        {/* 头部对齐专家详情 EntityHeader：头像+标题+标签；右侧操作区=新建下拉+上传胶囊+更多菜单（删除） */}
        <EntityHeader
          testId="kb-detail-header"
          avatar={{ name: kb?.name || kbId, testId: 'kb-detail-avatar' }}
          title={kb?.name || kbId}
          titleTestId="kb-detail-name"
          tags={kb ? [kb.type === 'graph' ? t('knowledge.typeGraph') : t('knowledge.typeDocument')] : undefined}
          actions={
            <div className="flex items-center gap-2 flex-shrink-0">
              {/* 删除：专家详情同款 MoreIcon 更多菜单，置于上传按钮左侧（31.5b 反馈②） */}
              <div className="relative">
                <button
                  type="button"
                  onClick={() => setMenuOpen((v) => !v)}
                  className={`w-7 h-7 flex items-center justify-center rounded-md text-text hover:bg-secondary ${menuOpen ? 'bg-secondary' : ''}`}
                  aria-expanded={menuOpen}
                  data-testid="kb-detail-menu"
                >
                  <MoreIcon aria-hidden />
                </button>
                {menuOpen ? (
                  <>
                    <div className="fixed inset-0 z-40" onClick={() => setMenuOpen(false)} />
                    <div className="dropdown-menu" data-testid="kb-detail-menu-popover">
                      <button
                        type="button"
                        className="flex items-center w-full px-3 py-2 text-sm text-left text-text hover:bg-secondary disabled:opacity-40 disabled:cursor-not-allowed"
                        disabled={kb?.readonly ?? false}
                        data-testid="kb-detail-menu-delete"
                        onClick={() => { setMenuOpen(false); setDeleteConfirm(true); }}
                      >
                        {t('knowledge.kbDelete')}
                      </button>
                    </div>
                  </>
                ) : null}
              </div>
              {/* 上传/新建合并为单按钮（31.5b 反馈①）：新建下拉同款主色胶囊，按钮名「上传」，
                  下拉项 = 上传（弹层）/ 导入网页 / 手写 Markdown */}
              <DocCreateMenu kbId={kbId} label={t('knowledge.upload')} onUpload={() => setUploadOpen(true)} onImported={reload} onImportUrl={handleImportUrl} onImportManual={handleImportManual} error={importError} />
            </div>
          }
        />
        {error && <p className="text-sm text-red-500" data-testid="kb-detail-error">{error}</p>}
        {/* 基础配置：embedding/切分/检索参数（对齐专家"基本信息"分区位置） */}
        <DetailSection title={t('knowledge.detailConfigTitle')} testId="kb-detail-config">
          <div className="flex flex-col gap-1.5">
            <ConfigRow label={t('knowledge.configEmbedding')} value={cfg.embedModel} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configEmbeddingUrl')} value={cfg.embedUrl} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configChunker')} value={cfg.chunkerType} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configChunkSize')} value={cfg.chunkSize} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configChunkOverlap')} value={cfg.chunkOverlap} noneLabel={t('knowledge.configNone')} />
            {/* 31.5b 反馈⑤：top_k/相似度阈值不再展示——创建向导已移除（真值链 请求级 → 默认 5/不限，
                检索测试页按次指定），配置里残留的旧值不再作为"基础配置"呈现 */}
          </div>
        </DetailSection>
        {/* 31.5b 双页签（文件预览 / 检索测试）：对齐技能详情"内容详情/文件预览"双 Tab 形态，
            PageToolbar + page-tabs，两页签共用同一高度容器 */}
        <div data-testid="kb-detail-tabs-section" className="flex min-h-[480px] flex-col">
          <PageToolbar style={{ marginTop: 0, flexShrink: 0 }}>
            <Tabs
              role="tablist"
              itemTestId="kb-detail-tab"
              className="page-tabs"
              value={detailTab}
              onChange={setDetailTab}
              items={[
                { value: 'files', label: t('skills.detail.tabs.filePreview') },
                { value: 'search', label: t('knowledge.detailSearchTitle') },
              ]}
            />
          </PageToolbar>
          {/* 文件预览：文档树（按 folder_path 分组）+ 内容预览（文本/图片），专家详情文件预览同款 */}
          {detailTab === 'files' ? (
            <FilePreviewPanel
              testId="kb-doc-file-preview"
              left={
                <FilePreviewTree
                  testId="kb-doc-file-tree"
                  ariaLabel={t('skills.detail.fileTree')}
                  nodes={docTree}
                  status={docsLoading ? 'loading' : 'success'}
                  selectedPath={selectedDocId}
                  onSelectFile={selectDoc}
                  // 31.5b 反馈：不可预览文档（图片解析中/二进制等）也可选中——
                  // 预览工具栏（重解析/删除/分块管理）挂在选中文档上，禁选=无法管理
                  allowUnsupportedSelection
                  onRetry={() => void reload()}
                  labels={{
                    loading: t('common.loading'),
                    error: t('skills.detail.filesLoadFailed'),
                    empty: t('skills.detail.noFiles'),
                    retry: t('common.retry'),
                    notPreviewable: t('skills.detail.notPreviewable'),
                  }}
                />
              }
              right={
                /* 对齐专家文件预览右侧形态：单行标题栏（复用 file-preview-content__header
                   系列 CSS——标题/状态徽标/进度/操作按钮同行），下方内容预览（hideHeader 防双标题） */
                <div className="flex min-h-0 flex-1 flex-col">
                  {selectedDoc && (
                    <div className="file-preview-content__header" data-testid="kb-doc-preview-toolbar">
                      <span className="file-preview-content__header-title" title={selectedDoc.file_name} data-testid="kb-doc-preview-title">
                        {selectedDoc.file_name}
                      </span>
                      {(() => {
                        const b = docStatusBadge(selectedDoc, t, selectedTask ?? undefined);
                        return b ? (
                          <span className={`file-preview-tree__entry-badge is-${b.statusVariant}`} data-testid="kb-doc-preview-status">
                            {b.statusLabel}
                          </span>
                        ) : null;
                      })()}
                      {/* 解析进度条（31.5b 反馈：无进度不可感知）+ 阶段描述 */}
                      {selectedTask && (selectedTask.status === 'processing' || selectedTask.status === 'pending') && (
                        <div className="flex min-w-0 items-center gap-2" data-testid="kb-doc-preview-progress">
                          <div className="h-1.5 w-28 overflow-hidden rounded-full bg-secondary">
                            <div className="h-full rounded-full bg-[var(--color-chat-accent)] transition-all" style={{ width: `${Math.min(100, Math.max(0, selectedTask.progress))}%` }} />
                          </div>
                          {selectedTask.stage_desc && <span className="min-w-0 truncate text-xs opacity-60">{selectedTask.stage_desc}</span>}
                        </div>
                      )}
                      {/* 操作按钮：视觉复用专家文件预览 header-actions 按钮样式（同 class 继承） */}
                      <div className="file-preview-content__header-actions">
                        <button
                          type="button"
                          onClick={() => void handleCopySelected()}
                          disabled={docPreviewStatus !== 'success' || !docPreviewText}
                          aria-label={t('agentManagement.files.copy')}
                          title={t('agentManagement.files.copy')}
                          data-testid="kb-doc-preview-copy"
                        >
                          <FileCopyIcon width={16} height={16} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          onClick={() => void handleDownloadSelected()}
                          disabled={docPreviewStatus !== 'success' || (!docPreviewText && !docPreviewUrl)}
                          aria-label={t('agentManagement.files.download')}
                          title={t('agentManagement.files.download')}
                          data-testid="kb-doc-preview-download"
                        >
                          <ArrowDownToLine size={16} strokeWidth={1.5} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          title={t('knowledge.reparse')}
                          aria-label={t('knowledge.reparse')}
                          data-testid="kb-doc-preview-reparse"
                          onClick={() => void handleReparseSelected()}
                        >
                          <RefreshCw size={16} strokeWidth={1.5} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          title={t('knowledge.chunkEdit', { defaultValue: '分块编辑' })}
                          aria-label={t('knowledge.chunkEdit', { defaultValue: '分块编辑' })}
                          data-testid="kb-doc-preview-chunk-edit"
                          onClick={() => setManageDocId(selectedDoc.id)}
                        >
                          <SquarePen size={16} strokeWidth={1.5} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          title={t('knowledge.revisionRollback', { defaultValue: '版本回滚' })}
                          aria-label={t('knowledge.revisionRollback', { defaultValue: '版本回滚' })}
                          data-testid="kb-doc-preview-revision"
                          onClick={() => setManageDocId(selectedDoc.id)}
                        >
                          <History size={16} strokeWidth={1.5} aria-hidden="true" />
                        </button>
                        {/* 删除文档入口（二次确认后 kb.doc.delete，向量库→台账） */}
                        <button
                          type="button"
                          title={t('knowledge.docDelete', { defaultValue: '删除文档' })}
                          aria-label={t('knowledge.docDelete', { defaultValue: '删除文档' })}
                          data-testid="kb-doc-preview-delete"
                          onClick={() => setDeleteDocConfirm(selectedDoc)}
                        >
                          <Trash2 size={16} strokeWidth={1.5} aria-hidden="true" />
                        </button>
                      </div>
                    </div>
                  )}
                  <FilePreviewContent
                  testId="kb-doc-file-preview-content"
                  hideHeader
                  selected={Boolean(selectedDoc)}
                  selectedPreviewable={Boolean(selectedDoc && (PREVIEWABLE_EXTS.includes(selectedDoc ? docExt(selectedDoc) : '') || isPreviewableImagePath(selectedDoc?.file_name || '')))}
                  file={docPreviewFile}
                  status={docPreviewStatus}
                  labels={{
                    selectPrompt: t('skills.detail.selectFileToPreview'),
                    notPreviewable: t('skills.detail.notPreviewable'),
                    loading: t('common.loading'),
                    readError: t('agentManagement.files.readError'),
                    copy: t('agentManagement.files.copy'),
                    copied: t('agentManagement.files.copied'),
                    copyFailed: t('agentManagement.files.copyFailed'),
                    download: t('agentManagement.files.download'),
                    downloadFailed: t('artifacts.downloadFailed', { name: selectedDoc?.file_name ?? '' }),
                    noPreview: t('skills.detail.noPreview'),
                    binaryDownload: t('skills.detail.binaryFileDownload'),
                  }}
                />
                </div>
              }
            />
          ) : (
            /* 检索测试（KB 特有）：与文件预览同高页签 */
            <div className="flex min-h-0 flex-1 flex-col py-3" data-testid="kb-detail-search-panel">
              <SearchTestPanel kbId={kbId} />
            </div>
          )}
        </div>
      </div>
      {/* 31.5b：上传弹层（DocUploadFlow 自带 portal 弹层，不再外套 Dialog——修复双弹层） */}
      {uploadOpen && (
        <DocUploadFlow kbId={kbId} onUploaded={reload} onClose={() => setUploadOpen(false)} />
      )}
      {/* 31.5b：文档管理抽屉（分块编辑/版本回滚/解析管理），关闭后刷新树状态徽标 */}
      {manageDocId && (
        <DocManageDrawer
          kbId={kbId}
          docId={manageDocId}
          fileName={docs.find((d) => d.id === manageDocId)?.file_name ?? manageDocId}
          onClose={() => setManageDocId(null)}
          onChanged={() => void reload()}
        />
      )}
      {/* 31.5b：删除文档二次确认 */}
      <Dialog
        open={deleteDocConfirm !== null}
        titleId="kb-doc-delete-title"
        onCancel={() => setDeleteDocConfirm(null)}
        onBackdropClick={() => setDeleteDocConfirm(null)}
      >
        {deleteDocConfirm && (
          <div className="flex w-[420px] flex-col gap-3 p-4" data-testid="kb-doc-delete-dialog">
            <h3 id="kb-doc-delete-title" className="text-base font-semibold text-text">
              {t('knowledge.docDelete', { defaultValue: '删除文档' })}
            </h3>
            <span className="text-sm">
              {t('knowledge.docDeleteConfirm', { name: deleteDocConfirm.file_name, defaultValue: '确认删除文档「{{name}}」？将同时删除其全部分块与向量索引。' })}
            </span>
            {deleteDocError && <span className="text-xs text-red-500" data-testid="kb-doc-delete-error">{deleteDocError}</span>}
            <div className="flex justify-end gap-2">
              <Button size="sm" disabled={deletingDoc} onClick={() => setDeleteDocConfirm(null)}>
                {t('knowledge.uploadCancel')}
              </Button>
              <Button size="sm" variant="danger" loading={deletingDoc} data-testid="kb-doc-delete-confirm" onClick={() => void handleDeleteDocConfirmed()}>
                {t('knowledge.docDelete', { defaultValue: '删除文档' })}
              </Button>
            </div>
          </div>
        )}
      </Dialog>
      {/* 30.10：删除库二次确认 */}
      <Dialog
        open={deleteConfirm}
        titleId="kb-detail-delete-title"
        onCancel={() => setDeleteConfirm(false)}
        onBackdropClick={() => setDeleteConfirm(false)}
      >
        {deleteConfirm && (
          <div className="flex w-[420px] flex-col gap-3 p-4" data-testid="kb-detail-delete-dialog">
            <h3 id="kb-detail-delete-title" className="text-base font-semibold text-text">
              {t('knowledge.kbDelete')}
            </h3>
            <span className="text-sm">{t('knowledge.kbDeleteConfirm', { name: kb?.name ?? kbId })}</span>
            {deleteError && <span className="text-xs text-red-500" data-testid="kb-detail-delete-error">{deleteError}</span>}
            <div className="flex justify-end gap-2">
              <Button size="sm" disabled={deleting} onClick={() => setDeleteConfirm(false)}>
                {t('knowledge.uploadCancel')}
              </Button>
              <Button size="sm" variant="danger" loading={deleting} data-testid="kb-detail-delete-confirm" onClick={() => void handleDeleteKB()}>
                {t('knowledge.kbDelete')}
              </Button>
            </div>
          </div>
        )}
      </Dialog>
    </div>
  );
}
