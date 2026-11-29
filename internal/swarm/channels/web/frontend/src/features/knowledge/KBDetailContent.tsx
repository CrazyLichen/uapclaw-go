// KBDetailContent 知识库详情页容器（30.8 spec §3）：左文档列表 + 右检索测试面板。
// 数据加载 + kbTaskEventStore 订阅（实时刷新）+ 断线重连 kb.task.progress 兜底。
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBDocItem, KBTaskItem } from './api/kbAdminApi';
import { DocListPanel } from './DocListPanel';
import { DocUploadFlow } from './DocUploadFlow';
import { DocCreateMenu } from './DocCreateMenu';
import { DocDetailContent } from './DocDetailContent';
import { SearchTestPanel } from './SearchTestPanel';
import { kbTaskEventStore } from './taskEventStore';
import { activeTasksOf } from './docListPresentation';
import type { DocStatusFilter, DocStageFilter } from './docListPresentation';

// KBDetailContentProps 详情页入参
interface KBDetailContentProps {
  kbId: string;
  onBack: () => void;
}

export function KBDetailContent({ kbId, onBack }: KBDetailContentProps) {
  const { t } = useTranslation();
  const [docs, setDocs] = useState<KBDocItem[]>([]);
  const [tasks, setTasks] = useState<KBTaskItem[]>([]);
  const [statusFilter, setStatusFilter] = useState<DocStatusFilter>('');
  const [stageFilter, setStageFilter] = useState<DocStageFilter>('');
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [error, setError] = useState('');
  const [openDocId, setOpenDocId] = useState<string | null>(null);
  // 30.9a：导入失败信息（含 DOC_DUPLICATE 错误码，DocCreateMenu 展示）
  const [importError, setImportError] = useState<{ message?: string; error_code?: string } | null>(null);

  const reload = useCallback(async () => {
    try {
      const [list, progress] = await Promise.all([
        kbAdminApi.listDocs(kbId),
        kbAdminApi.taskProgress({ task_ids: [], kb_id: kbId }),
      ]);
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

  if (openDocId) {
    return (
      <DocDetailContent kbId={kbId} docId={openDocId} onBack={() => { setOpenDocId(null); void reload(); }} />
    );
  }

  return (
    <div className="kb-detail flex h-full flex-col" data-testid="kb-detail">
      <div className="kb-detail__header flex items-center gap-2 border-b px-4 py-2">
        <button type="button" className="kb-detail__back rounded border px-2 py-1 text-sm" data-testid="kb-detail-back" onClick={onBack}>
          {t('knowledge.backToList')}
        </button>
        <span className="kb-detail__kbid text-sm font-medium">{kbId}</span>
        {error && <span className="kb-detail__error text-sm text-red-500" data-testid="kb-detail-error">{error}</span>}
      </div>
      <div className="kb-detail__body flex min-h-0 flex-1">
        <div className="kb-detail__left flex w-1/2 min-w-0 flex-col border-r">
          <div className="flex flex-col gap-2 px-1">
            <DocUploadFlow kbId={kbId} onUploaded={reload} />
            {/* 30.9a：新建下拉（URL 导入/手写 Markdown，D-30-9a-1 裁剪上传项） */}
            <DocCreateMenu kbId={kbId} onImported={reload} onImportUrl={handleImportUrl} onImportManual={handleImportManual} error={importError} />
          </div>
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
        <div className="kb-detail__right flex-1 min-w-0">
          <SearchTestPanel kbId={kbId} />
        </div>
      </div>
    </div>
  );
}
