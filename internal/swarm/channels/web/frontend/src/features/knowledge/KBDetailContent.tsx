// KBDetailContent 知识库详情页（30.10 对齐专家详情形态：detail-back 返回 + 右侧操作
// （上传弹框/删除库）+ DetailSection 分区——库配置基本信息 / 内容详情（文件列表，点击预览）/ 检索测试。
// 数据加载 + kbTaskEventStore 订阅（实时刷新）+ 断线重连 kb.task.progress 兜底。
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { ArrowLeft, Trash2, Upload } from 'lucide-react';
import { Button, Dialog, DetailSection, EntityHeader } from '../../components/ui';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBDocItem, KBTaskItem } from './api/kbAdminApi';
import type { KBListItem } from './knowledgePresentation';
import { DocListPanel } from './DocListPanel';
import { DocUploadFlow } from './DocUploadFlow';
import { DocCreateMenu } from './DocCreateMenu';
import { DocDetailContent } from './DocDetailContent';
import { SearchTestPanel } from './SearchTestPanel';
import { kbTaskEventStore } from './taskEventStore';
import { activeTasksOf } from './docListPresentation';
import type { DocStatusFilter, DocStageFilter } from './docListPresentation';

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

// KBDetailContentProps 详情页入参（kb 为列表页带入的库对象，标题/配置即时渲染；
// getKB 仅作刷新兜底——此前 getKB 未返回时标题回退显示内部 id）
interface KBDetailContentProps {
  kbId: string;
  kb?: KBListItem | null;
  onBack: () => void;
}

export function KBDetailContent({ kbId, kb: initialKB, onBack }: KBDetailContentProps) {
  const { t } = useTranslation();
  const [kb, setKb] = useState<KBListItem | null>(initialKB ?? null);
  const [docs, setDocs] = useState<KBDocItem[]>([]);
  const [tasks, setTasks] = useState<KBTaskItem[]>([]);
  const [statusFilter, setStatusFilter] = useState<DocStatusFilter>('');
  const [stageFilter, setStageFilter] = useState<DocStageFilter>('');
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [error, setError] = useState('');
  const [openDocId, setOpenDocId] = useState<string | null>(null);
  // 30.9a：导入失败信息（含 DOC_DUPLICATE 错误码，DocCreateMenu 展示）
  const [importError, setImportError] = useState<{ message?: string; error_code?: string } | null>(null);
  // 30.10：上传弹框 / 删除库确认框
  const [uploadOpen, setUploadOpen] = useState(false);
  const [deleteConfirm, setDeleteConfirm] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState('');

  const reload = useCallback(async () => {
    try {
      const [detail, list, progress] = await Promise.all([
        kbAdminApi.getKB(kbId),
        kbAdminApi.listDocs(kbId),
        kbAdminApi.taskProgress({ task_ids: [], kb_id: kbId }),
      ]);
      setKb(detail);
      setDocs(list);
      kbTaskEventStore.alignByProgress(progress);
      setTasks(progress);
      setError('');
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [kbId]);

  useEffect(() => {
    kbTaskEventStore.attach();
    const unsub = kbTaskEventStore.notifyOnChange(() => {
      setTasks(kbTaskEventStore.getTasksForKB(kbId));
    });
    void reload();
    return () => { unsub(); };
  }, [kbId, reload]);

  // activeTaskIds docId → 最新活动任务 id（批量取消/条目取消按钮消费）
  const activeTaskIds = useMemo(() => {
    const map = new Map<string, string>();
    for (const [docId, task] of activeTasksOf(tasks)) map.set(docId, task.id);
    return map;
  }, [tasks]);

  const toggleSelect = useCallback((docId: string) => {
    setSelected((cur) => {
      const next = new Set(cur);
      if (next.has(docId)) next.delete(docId); else next.add(docId);
      return next;
    });
  }, []);

  const toggleSelectAll = useCallback(() => {
    setSelected((cur) => {
      const visible = docs.map((d) => d.id);
      const allSelected = visible.length > 0 && visible.every((id) => cur.has(id));
      return allSelected ? new Set<string>() : new Set(visible);
    });
  }, [docs]);

  const handleCancelParse = useCallback(async (taskId: string) => {
    try {
      await kbAdminApi.cancelParse(taskId);
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [reload]);

  const handleReparse = useCallback(async (docId: string) => {
    try {
      await kbAdminApi.reparseDoc(docId);
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [reload]);

  const handleBatchReparse = useCallback(async (docIds: string[]) => {
    try {
      await Promise.all(docIds.map((id) => kbAdminApi.reparseDoc(id)));
      setSelected(new Set());
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [reload]);

  const handleBatchCancel = useCallback(async (taskIds: string[]) => {
    try {
      await Promise.all(taskIds.map((id) => kbAdminApi.cancelParse(id)));
      setSelected(new Set());
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [reload]);

  const handleBatchDelete = useCallback(async (docIds: string[]) => {
    try {
      await kbAdminApi.batchDeleteDocs(docIds);
      setSelected(new Set());
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [reload]);

  // ── 30.9a：URL 导入 / 手写 Markdown（失败保留错误码供 DocCreateMenu 提示）──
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

  // 30.9a：文档重命名（folder_path 原值透传，仅改 file_name）
  const handleRename = useCallback(async (docId: string, fileName: string) => {
    try {
      await kbAdminApi.updateDoc({ id: docId, file_name: fileName, folder_path: (docs.find((d) => d.id === docId)?.folder_path ?? '') });
      setError('');
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [docs, reload]);

  // 30.10：删除库（确认后 kb.kb.delete → 返回列表）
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

  if (openDocId) {
    return (
      <DocDetailContent kbId={kbId} docId={openDocId} onBack={() => { setOpenDocId(null); void reload(); }} />
    );
  }

  const cfg = parseKBConfig(kb?.config_json ?? '');

  return (
    // 30.10 对齐专家详情骨架：根 flex 列 + 顶层 detail-back + detail-body 自滚动（修复无法下拉）
    <div className="knowledge-page flex min-h-0 flex-1 flex-col" data-testid="kb-detail">
      <button type="button" className="detail-back flex-none" data-testid="kb-detail-back" onClick={onBack}>
        <ArrowLeft size={16} />
        {t('knowledge.backToList')}
      </button>
      <div className="detail-body min-h-0 flex-1 overflow-y-auto" data-testid="kb-detail-body">
        {/* 头部对齐专家详情 EntityHeader：头像+标题+标签，右侧操作区（上传/删除，与新建知识库按钮同款 Button 格式） */}
        <EntityHeader
          testId="kb-detail-header"
          avatar={{ name: kb?.name || kbId, testId: 'kb-detail-avatar' }}
          title={kb?.name || kbId}
          titleTestId="kb-detail-name"
          tags={kb ? [kb.type === 'graph' ? t('knowledge.typeGraph') : t('knowledge.typeDocument')] : undefined}
          actions={
            <div className="detail-actions">
              {/* 31.5b：新建（导入网页/手动创建）下拉对齐专家创建按钮形态，置于头部操作区；
                  上传为既有独立入口，降为次要按钮保持层级（专家页主操作=创建） */}
              <DocCreateMenu kbId={kbId} onImported={reload} onImportUrl={handleImportUrl} onImportManual={handleImportManual} error={importError} />
              <Button variant="secondary" size="sm" data-testid="kb-detail-upload" onClick={() => setUploadOpen(true)}>
                <Upload size={14} />
                {t('knowledge.upload')}
              </Button>
              {/* 31.5 系统库（readonly）：后端拒 kb.kb.delete，前端禁用删除按钮 */}
              <Button variant="secondary" size="sm" data-testid="kb-detail-delete" disabled={kb?.readonly ?? false} onClick={() => setDeleteConfirm(true)}>
                <Trash2 size={14} />
                {t('knowledge.kbDelete')}
              </Button>
            </div>
          }
        />
        {error && <p className="text-sm text-red-500" data-testid="kb-detail-error">{error}</p>}
        {/* 基础配置：embedding/切分/检索参数（对齐专家"能力介绍"分区位置） */}
        <DetailSection title={t('knowledge.detailConfigTitle')} testId="kb-detail-config">
          <div className="flex flex-col gap-1.5">
            <ConfigRow label={t('knowledge.configEmbedding')} value={cfg.embedModel} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configEmbeddingUrl')} value={cfg.embedUrl} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configChunker')} value={cfg.chunkerType} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configChunkSize')} value={cfg.chunkSize} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configChunkOverlap')} value={cfg.chunkOverlap} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configTopK')} value={cfg.topK} noneLabel={t('knowledge.configNone')} />
            <ConfigRow label={t('knowledge.configThreshold')} value={cfg.threshold} noneLabel={t('knowledge.configNone')} />
          </div>
        </DetailSection>
        {/* 文件列表（点击条目预览）——新建/导入入口已收敛到头部操作区（31.5b 对齐专家形态） */}
        <div className="flex flex-col gap-2" data-testid="kb-detail-content">
          <DocListPanel
            docs={docs}
            statusFilter={statusFilter}
            stageFilter={stageFilter}
            selected={selected}
            onStatusFilterChange={setStatusFilter}
            onStageFilterChange={setStageFilter}
            onToggleSelect={toggleSelect}
            onToggleSelectAll={toggleSelectAll}
            onOpenDoc={setOpenDocId}
            onCancelParse={handleCancelParse}
            onReparse={handleReparse}
            onBatchReparse={handleBatchReparse}
            onBatchCancel={handleBatchCancel}
            onBatchDelete={handleBatchDelete}
            onRename={(id, name) => void handleRename(id, name)}
            activeTaskIds={activeTaskIds}
          />
        </div>
        {/* 检索测试（KB 特有保留） */}
        <DetailSection title={t('knowledge.detailSearchTitle')} testId="kb-detail-search">
          <SearchTestPanel kbId={kbId} />
        </DetailSection>
      </div>
      {/* 30.10：上传弹框（拖拽/选择文件 → 分帧上传 → 完成刷新） */}
      <Dialog
        open={uploadOpen}
        titleId="kb-upload-dialog-title"
        onCancel={() => setUploadOpen(false)}
        onBackdropClick={() => setUploadOpen(false)}
      >
        {uploadOpen && (
          <div className="flex w-[420px] flex-col gap-3 p-4" data-testid="kb-upload-dialog">
            <h3 id="kb-upload-dialog-title" className="text-base font-semibold text-text">
              {t('knowledge.upload')}
            </h3>
            <DocUploadFlow kbId={kbId} onUploaded={reload} />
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
