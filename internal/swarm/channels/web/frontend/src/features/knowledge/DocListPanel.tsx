// DocListPanel 知识库详情页文档列表（30.8 spec §3.3）：
// 文件夹分组 / 状态×阶段双维过滤 tab / 批量操作栏 / 停滞徽标 / 时间线 / 取消重解析按钮。
// 批量删除经 kb.doc.delete/batch_delete（30.6c 端点）。
import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { KBDocItem } from './api/kbAdminApi';
import { DocTimeline } from './DocTimeline';
import {
  filterDocs, groupDocsByFolder, isStalled, docStage, parseStages,
} from './docListPresentation';
import type { DocStatusFilter, DocStageFilter } from './docListPresentation';

// latestStageError 失败文档的最新阶段错误（stages_json 最后一个非空 error）
function latestStageError(doc: KBDocItem): string {
  const stages = parseStages(doc.stages_json);
  for (let i = stages.length - 1; i >= 0; i--) {
    if (stages[i].error) return stages[i].error;
  }
  return '';
}

// DocListPanelProps 列表入参
interface DocListPanelProps {
  docs: KBDocItem[];
  statusFilter: DocStatusFilter;
  stageFilter: DocStageFilter;
  selected: Set<string>;
  onStatusFilterChange: (f: DocStatusFilter) => void;
  onStageFilterChange: (f: DocStageFilter) => void;
  onToggleSelect: (docId: string) => void;
  onToggleSelectAll: () => void;
  onOpenDoc: (docId: string) => void;
  onCancelParse: (taskId: string) => void;
  onReparse: (docId: string) => void;
  onBatchReparse: (docIds: string[]) => void;
  onBatchCancel: (taskIds: string[]) => void;
  onBatchDelete: (docIds: string[]) => void;
  // 30.9a：文档重命名（父级调 kb.doc.update；folder_path 原值透传）
  onRename: (docId: string, fileName: string) => void;
  // docId → 活动 task_id（最新任务；批量取消/取消按钮消费）
  activeTaskIds: Map<string, string>;
}

const STATUS_OPTIONS: DocStatusFilter[] = ['', 'pending', 'processing', 'completed', 'failed', 'cancelled'];
const STAGE_OPTIONS: DocStageFilter[] = ['', 'parsing', 'chunking', 'embedding', 'extracting'];

export function DocListPanel({
  docs, statusFilter, stageFilter, selected,
  onStatusFilterChange, onStageFilterChange,
  onToggleSelect, onToggleSelectAll, onOpenDoc,
  onCancelParse, onReparse, onBatchReparse, onBatchCancel, onBatchDelete, onRename, activeTaskIds,
}: DocListPanelProps) {
  const { t } = useTranslation();
  const visible = filterDocs(docs, statusFilter, stageFilter);
  const groups = groupDocsByFolder(visible);
  const selectedIds = [...selected];
  // 30.9a：行内重命名态（docId + 输入值）
  const [renaming, setRenaming] = useState<string | null>(null);
  const [renameValue, setRenameValue] = useState('');
  return (
    <div className="doc-list flex h-full flex-col min-h-0" data-testid="doc-list">
      {/* 双维过滤 tab */}
      <div className="doc-list__filters flex flex-col gap-1 border-b px-3 py-2">
        <div className="doc-list__status flex gap-1" data-testid="doc-status-filters">
          {STATUS_OPTIONS.map((f) => (
            <button
              key={f || 'all'} type="button"
              className={`rounded px-2 py-0.5 text-xs ${statusFilter === f ? 'bg-blue-500 text-white' : 'border'}`}
              data-testid={`doc-status-${f || 'all'}`}
              onClick={() => onStatusFilterChange(f)}
            >
              {t(`knowledge.docStatus.${f || 'all'}`)}
            </button>
          ))}
        </div>
        <div className="doc-list__stages flex gap-1" data-testid="doc-stage-filters">
          {STAGE_OPTIONS.map((f) => (
            <button
              key={f || 'all'} type="button"
              className={`rounded px-2 py-0.5 text-xs ${stageFilter === f ? 'bg-blue-500 text-white' : 'border'}`}
              data-testid={`doc-stage-${f || 'all'}`}
              onClick={() => onStageFilterChange(f)}
            >
              {t(`knowledge.stage.${f || 'all'}`, f || t('knowledge.stageAll'))}
            </button>
          ))}
        </div>
      </div>
      {/* 批量操作栏（选中 > 0 时浮现） */}
      {selectedIds.length > 0 && (
        <div className="doc-list__batch flex items-center gap-2 border-b px-3 py-1.5 text-xs" data-testid="doc-batch-bar">
          <span>{t('knowledge.batchSelected', { count: selectedIds.length })}</span>
          <button
            type="button" className="rounded border px-2 py-0.5" data-testid="doc-batch-reparse"
            onClick={() => onBatchReparse(selectedIds)}
          >
            {t('knowledge.batchReparse')}
          </button>
          <button
            type="button" className="rounded border px-2 py-0.5" data-testid="doc-batch-cancel"
            onClick={() => onBatchCancel(selectedIds.map((id) => activeTaskIds.get(id)).filter((x): x is string => Boolean(x)))}
          >
            {t('knowledge.batchCancel')}
          </button>
          <button
            type="button" className="rounded border px-2 py-0.5 text-red-600" data-testid="doc-batch-delete"
            onClick={() => onBatchDelete(selectedIds)}
          >
            {t('knowledge.batchDelete')}
          </button>
        </div>
      )}
      {/* 文件夹分组列表 */}
      <div className="doc-list__body flex-1 overflow-y-auto" data-testid="doc-list-body">
        <label className="doc-list__select-all flex items-center gap-2 px-3 py-1 text-xs" data-testid="doc-select-all">
          <input type="checkbox" checked={visible.length > 0 && visible.every((d) => selected.has(d.id))} onChange={onToggleSelectAll} />
          {t('knowledge.selectAll')}
        </label>
        {groups.map((g) => (
          <div key={g.folder || '_root'} className="doc-list__group">
            <div className="doc-list__folder bg-gray-50 px-3 py-1 text-xs font-medium text-text-secondary">
              {g.folder || t('knowledge.folderRoot')}
            </div>
            {g.docs.map((d) => {
              const taskId = activeTaskIds.get(d.id);
              return (
                <div key={d.id} className="doc-item flex flex-col border-b px-3 py-2" data-testid={`doc-item-${d.id}`}>
                  <div className="doc-item__row flex items-center gap-2">
                    <input
                      type="checkbox" data-testid={`doc-select-${d.id}`}
                      checked={selected.has(d.id)} onChange={() => onToggleSelect(d.id)}
                    />
                    <button type="button" className="doc-item__name flex-1 truncate text-left text-sm" onClick={() => onOpenDoc(d.id)}>
                      {d.file_name}
                    </button>
                    <span className="doc-item__status rounded px-1.5 py-0.5 text-xs" data-testid={`doc-status-${d.id}`}>
                      {t(`knowledge.docStatus.${d.parse_status}`, d.parse_status)}
                    </span>
                    {isStalled(d) && (
                      <span className="doc-item__stall rounded bg-orange-100 px-1.5 py-0.5 text-xs text-orange-600" data-testid={`doc-stall-${d.id}`}>
                        {t('knowledge.stalled')}
                      </span>
                    )}
                    {taskId && ['pending', 'processing'].includes(d.parse_status) && (
                      <button
                        type="button" className="doc-item__cancel rounded border px-2 py-0.5 text-xs"
                        data-testid={`doc-cancel-${d.id}`}
                        onClick={() => onCancelParse(taskId)}
                      >
                        {t('knowledge.cancelParse')}
                      </button>
                    )}
                    {['failed', 'completed'].includes(d.parse_status) && (
                      <button
                        type="button" className="doc-item__reparse rounded border px-2 py-0.5 text-xs"
                        data-testid={`doc-reparse-${d.id}`}
                        onClick={() => onReparse(d.id)}
                      >
                        {t('knowledge.reparse')}
                      </button>
                    )}
                    {/* 30.9a：重命名入口 */}
                    <button
                      type="button" className="doc-item__rename rounded border px-2 py-0.5 text-xs"
                      data-testid={`doc-rename-${d.id}`}
                      onClick={() => { setRenaming(d.id); setRenameValue(d.file_name); }}
                    >
                      {t('knowledge.rename', { defaultValue: '重命名' })}
                    </button>
                  </div>
                  {/* 30.9a：行内重命名弹层（空值/原名禁用提交） */}
                  {renaming === d.id && (
                    <div className="doc-item__rename-row flex items-center gap-2 pt-1" data-testid={`doc-rename-row-${d.id}`}>
                      <input
                        className="flex-1 rounded border px-2 py-1 text-sm" data-testid="doc-rename-input"
                        value={renameValue} onChange={(e) => setRenameValue(e.target.value)}
                      />
                      <button
                        type="button" className="rounded border px-2 py-0.5 text-xs"
                        data-testid="doc-rename-submit"
                        disabled={!renameValue.trim() || renameValue.trim() === d.file_name}
                        onClick={() => { onRename(d.id, renameValue.trim()); setRenaming(null); }}
                      >
                        {t('knowledge.save', { defaultValue: '保存' })}
                      </button>
                      <button type="button" className="rounded border px-2 py-0.5 text-xs" data-testid="doc-rename-cancel" onClick={() => setRenaming(null)}>
                        {t('knowledge.uploadCancel')}
                      </button>
                    </div>
                  )}
                  {/* 30.10：解析失败透出具体错误（error_msg 优先，缺省取 stages_json 最后阶段错误） */}
                  {d.parse_status === 'failed' && (d.error_msg || latestStageError(d)) && (
                    <p className="doc-item__error text-xs text-red-500" data-testid={`doc-error-${d.id}`}>
                      {t('knowledge.parseErrorLabel')}{d.error_msg || latestStageError(d)}
                    </p>
                  )}
                  {docStage(d) && (
                    <span className="doc-item__stage text-xs text-text-secondary">
                      {t('knowledge.currentStage', { stage: t(`knowledge.stage.${docStage(d)}`, docStage(d)) })}
                    </span>
                  )}
                  <DocTimeline doc={d} />
                </div>
              );
            })}
          </div>
        ))}
        {visible.length === 0 && (
          <div className="doc-list__empty flex h-32 items-center justify-center text-sm text-text-secondary" data-testid="doc-empty">
            {t('knowledge.docEmpty')}
          </div>
        )}
      </div>
    </div>
  );
}
