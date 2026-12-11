// KBDetailContent 知识库详情页（30.10 对齐专家详情形态；31.5b 全面对齐技能详情页）：
// detail-back 返回（返回文案/图标/间距同专家）+ 右侧操作区（新建下拉 / 上传胶囊 / 更多菜单内删除）
// + DetailSection 库配置 + 双页签（文件预览 / 检索测试，同高双 Tab 对齐技能详情内容详情/文件预览）。
// 数据加载 + 任务进度自适应轮询（31.5 收编：kb.task.event 推送面摘除，
// 对齐 WK——文档状态刷新为轮询+退避，仅 in-flight 行轮询）。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Trash2 } from 'lucide-react';
import BackIcon from '../../assets/work-mode/arrow-left.svg?react';
import {
  Button, Dialog, DetailSection, EntityHeader, FilePreviewPanel, FilePreviewTree, PageToolbar, Tabs,
} from '../../components/ui';
import type { FilePreviewTreeNode } from '../../components/ui';
import { DocContentPanel, canPreviewOf } from './DocContentPanel';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBDocItem, KBTaskItem, GlobalDefaults } from './api/kbAdminApi';
import type { KBListItem } from './knowledgePresentation';
import { DocUploadFlow } from './DocUploadFlow';
import { DocCreateMenu } from './DocCreateMenu';
import { SearchTestPanel } from './SearchTestPanel';
import { activeTasksOf } from './docListPresentation';
import { revokeDocBlobUrl } from './docDownload';
import { kbUploadTasks } from './uploadTasks/uploadTasksState';

// KBConfigView config_json 展示视图（缺段回退"未配置"；embedding 缺项回显全局默认）
interface KBConfigView {
  embedModel: string;
  embedUrl: string;
  chunkerType: string;
  // followGlobal embedding 有回显全局默认的缺项（展示"跟随全局"标记用）
  followGlobal: boolean;
}

// parseKBConfig 解析 config_json 为展示行（坏 JSON/缺段逐项回退）。
// embedding 缺项回显全局默认（31.5a 拍板 9：KB embedding 留空=跟随全局，
// 装配侧 buildEmbedModel 已回落 config.yaml embed 段——展示层对齐该语义，
// 空值直显"未配置"曾让用户误判为解析会失败）
function parseKBConfig(configJson: string, globalDefaults?: GlobalDefaults): KBConfigView {
  const none = '';
  let c: { embedding?: { model?: string; model_name?: string; base_url?: string }; chunker?: { type?: string } } = {};
  try {
    const parsed = JSON.parse(configJson);
    if (parsed && typeof parsed === 'object') c = parsed;
  } catch { /* 坏 JSON → 全部回退"未配置" */ }
  // 库内留空 → 全局默认回显 + 跟随标记；全局也没有 → 保持空（"未配置"）
  const embedModelSelf = c.embedding?.model ?? c.embedding?.model_name ?? none;
  const embedUrlSelf = c.embedding?.base_url ?? none;
  const followGlobal = !embedModelSelf || !embedUrlSelf;
  const gModel = globalDefaults?.embed.model ?? '';
  const gUrl = globalDefaults?.embed.base_url ?? '';
  return {
    embedModel: embedModelSelf || gModel,
    embedUrl: embedUrlSelf || gUrl,
    // 31.5c 反馈①：切分策略中文展示（legacy 口径统一为 text）
    chunkerType: c.chunker?.type ? tStrategy(c.chunker.type) : none,
    followGlobal: followGlobal && !!(gModel || gUrl),
  };
}

// tStrategy 切分策略值 → 中文短标签（未知值原样返回）
function tStrategy(v: string): string {
  const labels: Record<string, string> = {
    auto: '自适应切分', heading: '按标题切分', heuristic: '按结构启发切分',
    recursive: '按分隔符递归切分', legacy: '按固定长度切分',
  };
  return labels[v] ?? v;
}

// ConfigRow 配置行（label + value；空值显示"未配置"）
function ConfigRow({ label, value, noneLabel }: { label: string; value: string; noneLabel: string }) {
  return (
    <div className="flex gap-2 text-sm" data-testid="kb-config-row">
      <span className="w-40 shrink-0 text-text-secondary">{label}</span>
      <span className="min-w-0 break-all">{value || <span className="text-text-secondary">{noneLabel}</span>}</span>
    </div>
  );
}

// docStatusBadge 解析状态 → 树节点/标题栏状态徽标（31.5b 反馈①：图标化短标签——
// ✓/✕/⟳N% 替代长文本，避免挤占文件名；活动任务优先生效，progress 0-100 经事件流
// 实时推送；台账行滞后归一：任务 completed → ✓）
function docStatusBadge(doc: KBDocItem, task?: KBTaskItem, withProgress = false): { statusLabel: string; statusVariant: 'ok' | 'warn' | 'error' } | null {
  if (task && (task.status === 'processing' || task.status === 'pending')) {
    return { statusLabel: withProgress ? `⟳ ${Math.round(task.progress)}%` : '⟳', statusVariant: 'warn' };
  }
  // 台账行滞后归一：任务已 completed 而文档行未刷 → 成功
  if (doc.parse_status === 'pending' || doc.parse_status === 'processing') {
    return task?.status === 'completed'
      ? { statusLabel: '✓', statusVariant: 'ok' }
      : { statusLabel: '⟳', statusVariant: 'warn' };
  }
  switch (doc.parse_status) {
    // 31.5c 反馈⑦：后端终态是 completed（'succeeded' 仅 summary/tags 三态子项用），
    // 旧 case 只认 succeeded → 刷新后成功徽标消失
    case 'completed':
    case 'succeeded':
      return { statusLabel: '✓', statusVariant: 'ok' };
    case 'failed': return { statusLabel: '✕', statusVariant: 'error' };
    default: return null;
  }
}

// buildDocTree 文档 → 文件预览树（按 folder_path 分组目录节点；previewable 仅文本/图片类；
// 文件节点带解析状态徽标）
function buildDocTree(docs: KBDocItem[], activeTasks: Map<string, KBTaskItem>): FilePreviewTreeNode[] {
  const dirs = new Map<string, FilePreviewTreeNode>();
  const files: FilePreviewTreeNode[] = [];
  for (const doc of docs) {
    const previewable = canPreviewOf(doc.file_name || '');
    const badge = docStatusBadge(doc, activeTasks.get(doc.id)); // 树徽标：⟳ 不带进度（反馈②）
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
  // initialDocId 上传任务面板「查看」跳转定位的文档（加载后选中）
  initialDocId?: string | null;
}

export function KBDetailContent({ kbId, kb: initialKB, onBack, initialDocId }: KBDetailContentProps) {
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
  // 31.5b：双页签（文件预览 / 检索测试）——文件预览对齐技能详情 FilePreviewPanel 形态
  const [detailTab, setDetailTab] = useState<'files' | 'search'>('files');
  const [selectedDocId, setSelectedDocId] = useState<string | null>(null);
  // 31.5b 反馈：删除文档二次确认（向量库→台账，成功后清除选中并刷新）
  const [deleteDocConfirm, setDeleteDocConfirm] = useState<KBDocItem | null>(null);
  const [deletingDoc, setDeletingDoc] = useState(false);
  const [deleteDocError, setDeleteDocError] = useState('');
  // 解析进度：活动任务快照（kb.task 事件流实时刷新；31.5b 反馈——待解析/无进度不可感知）
  const [tasks, setTasks] = useState<KBTaskItem[]>([]);
  // 全局 embed 默认（详情配置回显：库内留空=跟随全局，31.5a 拍板 9 展示层对齐）
  const [globalDefaults, setGlobalDefaults] = useState<GlobalDefaults | undefined>(undefined);
  // docsRef：任务轮询里对比任务引用的文档是否已进列表（上传弹窗 onUploaded 即刻
  // reload 时文档行尚未异步落库——任务先于列表行出现，需行就位后补拉一次）
  const docsRef = useRef<KBDocItem[]>([]);
  docsRef.current = docs;

  const reload = useCallback(async () => {
    setDocsLoading(true);
    try {
      // 全局默认单独取（失败不拖垮文档列表主链——回显兜底非关键路径）
      let defaults: GlobalDefaults | undefined;
      try {
        defaults = await kbAdminApi.getGlobalDefaults();
      } catch { /* 全局默认拉取失败 → 空值回退"未配置" */ }
      const [detail, list, progress] = await Promise.all([
        kbAdminApi.getKB(kbId),
        kbAdminApi.listDocs(kbId),
        kbAdminApi.taskProgress({ task_ids: [], kb_id: kbId }),
      ]);
      setKb(detail);
      setDocs(list);
      setTasks(progress);
      setGlobalDefaults(defaults);
      setError('');
      // 31.5m-ui：上传任务「查看」跳转定位（加载完成后选中文档）
      if (initialDocId && list.some((d) => d.id === initialDocId)) {
        setSelectedDocId(initialDocId);
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setDocsLoading(false);
    }
  }, [kbId, initialDocId]);

  // 任务进度自适应轮询（31.5 收编：对齐 WK KnowledgeBase.vue updateStatus/
  // pollDelayFor——仅 in-flight 行轮询，1.5s 基准；连续无变化退避 5s；无在途停轮）
  useEffect(() => {
    let timer: number | undefined;
    let stopped = false;
    let unchanged = 0;
    let lastSig = '';
    const tick = async () => {
      if (stopped) return;
      let delay: number;
      try {
        const progress = await kbAdminApi.taskProgress({ task_ids: [], kb_id: kbId });
        setTasks(progress);
        // 上传落地补拉（对齐 WK as-files-land 语义）：任务引用的文档不在当前
        // 列表 → 文档行刚异步落库，reload 一次让文件树出现该行
        const known = new Set(docsRef.current.map((d) => d.id));
        if (progress.some((t) => t.doc_id && !known.has(t.doc_id))) {
          void reload();
        }
        const inflight = progress.some((t) => t.status === 'pending' || t.status === 'processing');
        const sig = JSON.stringify(progress.map((t) => [t.id, t.status, t.progress]));
        unchanged = sig === lastSig ? unchanged + 1 : 0;
        lastSig = sig;
        delay = inflight ? (unchanged >= 4 ? 5000 : 1500) : 0;
      } catch {
        delay = 5000; // 拉取失败退避重试
      }
      if (stopped) return;
      if (delay > 0) timer = window.setTimeout(tick, delay);
    };
    void tick();
    return () => { stopped = true; if (timer !== undefined) window.clearTimeout(timer); };
  }, [kbId, reload]);

  // 挂载加载（31.5 收编回归修复）：库详情/文档列表初载——收编摘除 kb.task.event
  // 推送面时把挂载拉取一并丢失，刷新进入页面 kb.doc.list 不再发出，左侧文件树
  // 恒空（任务轮询独立存活 → "任务在、文档无"假象）。reload 依赖 kbId/initialDocId，
  // 切库/定位跳转自动重拉。
  useEffect(() => {
    void reload();
  }, [reload]);

  // 上传任务队列回写刷新：全局上传队列里本库文档落地（transfer=uploaded）或解析
  // 终态变化时补拉列表——不依赖 kb.task 记录是否先行出现（任务记录缺失/延迟时
  // 上方的任务轮询补拉不会触发，表现为"传完但列表不出行，重进才有"）
  useEffect(() => {
    const seen = new Set<string>();
    return kbUploadTasks.subscribe(() => {
      const { items, batches } = kbUploadTasks.snapshot();
      let need = false;
      for (const item of items) {
        if (batches.find((b) => b.id === item.batchId)?.kbId !== kbId) continue;
        if (item.transfer === 'uploaded') {
          const key = `u-${item.id}`;
          if (!seen.has(key)) { seen.add(key); need = true; }
        }
        if (item.parseStatus && ['completed', 'failed', 'cancelled', 'deleted'].includes(item.parseStatus)) {
          const key = `p-${item.id}-${item.parseStatus}`;
          if (!seen.has(key)) { seen.add(key); need = true; }
        }
      }
      if (need) void reload();
    });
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

  // selectDoc 选中文档（31.5g：内容加载/blob 取用移交 DocContentPanel）
  const selectDoc = useCallback((docId: string) => {
    setSelectedDocId(docId);
  }, []);

  // docTree 文档树（文件预览页签左侧）；docPreviewFile 右侧预览文件描述
  const docTree = useMemo(() => buildDocTree(docs, activeTasksOf(tasks)), [docs, tasks]);
  const selectedDoc = selectedDocId ? docs.find((d) => d.id === selectedDocId) ?? null : null;
  // 选中文档的活动任务（进度条 + 阶段描述消费）
  const selectedTask = selectedDoc ? activeTasksOf(tasks).get(selectedDoc.id) ?? null : null;

  // handleDeleteDocConfirmed 确认后删除文档（kb.doc.delete：向量库先删→台账后删），
  // 成功清除预览选中并刷新文档树
  const handleDeleteDocConfirmed = useCallback(async () => {
    if (!deleteDocConfirm) return;
    setDeletingDoc(true);
    setDeleteDocError('');
    try {
      await kbAdminApi.deleteDoc(deleteDocConfirm.id);
      if (deleteDocConfirm.final_path) revokeDocBlobUrl(deleteDocConfirm.final_path);
      if (selectedDocId === deleteDocConfirm.id) setSelectedDocId(null);
      setDeleteDocConfirm(null);
      setDeletingDoc(false);
      await reload();
    } catch (e) {
      setDeletingDoc(false);
      // 31.5m 反馈④：删除超时按 DOC_DELETE_TIMEOUT 错误码映射中文提示（30s 保护窗）
      const code = (e as { payload?: { error_code?: string } } | null)?.payload?.error_code;
      const msg = e instanceof Error ? e.message : String(e);
      setDeleteDocError(code === 'DOC_DELETE_TIMEOUT'
        ? t('knowledge.docDeleteTimeout', { defaultValue: '删除超时（向量库响应过慢），文档未删除，请稍后重试' })
        : msg);
    }
  }, [deleteDocConfirm, selectedDocId, reload]);
  const cfg = parseKBConfig(kb?.config_json ?? '', globalDefaults);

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
              {/* 31.5c 反馈④：删除为专家详情同款 detail-action 文字链直出按钮；
                  readonly（系统库）直接隐藏——后端本就拒绝删除 */}
              {!kb?.readonly && (
                <button
                  type="button"
                  className="detail-action"
                  onClick={() => setDeleteConfirm(true)}
                  data-testid="kb-detail-delete"
                >
                  <Trash2 size={16} strokeWidth={1.5} aria-hidden="true" />
                  {t('knowledge.kbDelete')}
                </button>
              )}
              {/* 上传/新建合并为单按钮（31.5b 反馈①）：新建下拉同款主色胶囊，按钮名「上传」，
                  下拉项 = 上传（弹层）/ 导入网页 / 手写 Markdown。
                  sealed（历史工单库）文档写被后端拒绝（sealedKBDenySet），直接隐藏；
                  readonly（系统库）只锁库级写，库内上传保留 */}
              {!kb?.sealed && (
                <DocCreateMenu kbId={kbId} label={t('knowledge.upload')} onUpload={() => setUploadOpen(true)} onImported={reload} onImportUrl={handleImportUrl} onImportManual={handleImportManual} error={importError} />
              )}
            </div>
          }
        />
        {error && <p className="text-sm text-red-500" data-testid="kb-detail-error">{error}</p>}
        {/* 基础配置：embedding/切分/检索参数（对齐专家"基本信息"分区位置） */}
        <DetailSection title={t('knowledge.detailConfigTitle')} testId="kb-detail-config">
          <div className="flex flex-col gap-1.5">
            {/* 31.5a 拍板 9 展示层对齐：库内 embedding 留空=跟随全局——回显全局默认并带标记 */}
            <ConfigRow label={t('knowledge.configEmbedding')} value={cfg.embedModel + (cfg.followGlobal ? '（跟随全局）' : '')} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configEmbeddingUrl')} value={cfg.embedUrl} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configChunker')} value={cfg.chunkerType} noneLabel={t('knowledge.configNone')} />
            {/* 31.5c 反馈②：块大小/块重叠不再在库配置展示（默认 512/80，文档级编辑时展示） */}
            {/* 31.5m 反馈⑥：检索参数从库配置摘除——真值链 请求级 → 代码默认（top 30/0.3/hybrid） */}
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
                /* 31.5g：DocContentPanel 直出（预览/合并/分块三视图 + 元信息 + 操作行），
                   替代旧「标题栏+FilePreviewContent + 抽屉两级跳转」链路 */
                selectedDoc ? (
                  <DocContentPanel
                    kbId={kbId}
                    doc={selectedDoc}
                    task={selectedTask}
                    sealed={kb?.sealed ?? false}
                    kbConfigJson={kb?.config_json}
                    kbType={kb?.type}
                    onChanged={() => void reload()}
                    onDeleteDoc={setDeleteDocConfirm}
                  />
                ) : (
                  <div className="flex h-full items-center justify-center text-sm text-text-secondary" data-testid="kb-doc-panel-empty">
                    {t('skills.detail.selectFileToPreview')}
                  </div>
                )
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
        <DocUploadFlow kbId={kbId} kbName={kb?.name || kbId} onUploaded={reload} onClose={() => setUploadOpen(false)} />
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
