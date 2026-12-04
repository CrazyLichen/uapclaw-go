// UploadTasksPanel 全局上传任务面板（31.5m 对齐 WeKnora UploadTasksPanel.vue：
// 右上角浮层跨页存活；行内相位状态机 waiting/uploading/parsing/ready/failed/
// cancelled + 环形进度 + 重试/取消/移除行操作）。
import { useSyncExternalStore } from 'react';
import { useTranslation } from 'react-i18next';
import type { TFunction } from 'i18next';
import { CheckCircle2, Clock, Loader2, RefreshCw, X, XCircle } from 'lucide-react';
import { kbUploadTasks } from './uploadTasksState';
import type { UploadTask, UploadTaskPhase } from './uploadTasksState';
import { ProgressRing } from './ProgressRing';

// phaseMeta 相位元数据（文案 + 图标形态）
function phaseMeta(t: TFunction, task: UploadTask): { text: string; icon: React.ReactNode } {
  switch (task.phase) {
    case 'waiting':
      return { text: t('knowledge.uploadTaskWaiting', { defaultValue: '等待中' }) as string, icon: <Clock size={14} aria-hidden="true" /> };
    case 'uploading': {
      const kbText = task.total > 0 ? ` ${formatBytes(task.sent)} / ${formatBytes(task.total)}` : '';
      return { text: `${t('knowledge.uploadTaskUploading', { defaultValue: '上传中' }) as string}${kbText}`, icon: <ProgressRing value={(task.sent / Math.max(1, task.total)) * 100} /> };
    }
    case 'parsing':
      return { text: t('knowledge.uploadTaskParsing', { defaultValue: '解析中' }) as string, icon: <ProgressRing value={task.progress} /> };
    case 'ready':
      return { text: t('knowledge.uploadTaskReady', { defaultValue: '已就绪' }) as string, icon: <CheckCircle2 size={14} className="text-green-500" aria-hidden="true" /> };
    case 'failed':
      return { text: task.error ? `${t('knowledge.uploadTaskFailed', { defaultValue: '失败' }) as string} · ${task.error}` : t('knowledge.uploadTaskFailed', { defaultValue: '失败' }) as string, icon: <XCircle size={14} className="text-red-500" aria-hidden="true" /> };
    case 'cancelled':
      return { text: t('knowledge.uploadTaskCancelled', { defaultValue: '已取消' }) as string, icon: <XCircle size={14} className="opacity-50" aria-hidden="true" /> };
  }
}

// formatBytes 字节数人类可读（行内 meta 用）
function formatBytes(n: number): string {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)}MB`;
  if (n >= 1024) return `${(n / 1024).toFixed(0)}KB`;
  return `${n}B`;
}

// UploadTaskRow 任务行（WeKnora UploadTaskRow 同构：图标 + 名称/meta + 右侧操作）
function UploadTaskRow({ task }: { task: UploadTask }) {
  const { t } = useTranslation();
  const meta = phaseMeta(t, task);
  return (
    <div className="flex items-center gap-2 rounded-md px-2 py-1.5 text-xs hover:bg-secondary/60" data-testid={`kb-upload-task-${task.id}`}>
      <span className="min-w-0 flex-1">
        <span className="block truncate font-medium" title={task.fileName}>{task.fileName}</span>
        <span className={`block truncate ${task.phase === 'failed' ? 'text-red-500' : 'text-text-secondary'}`}>{meta.text}</span>
      </span>
      <span className="flex shrink-0 items-center gap-1 text-text-secondary">
        {task.phase === 'uploading' && <Loader2 size={13} className="animate-spin" aria-hidden="true" />}
        {meta.icon}
        {task.phase === 'failed' && task.docId && (
          <button type="button" className="rounded p-1 hover:bg-secondary" aria-label={t('common.retry', { defaultValue: '重试' })} data-testid={`kb-upload-retry-${task.id}`} onClick={() => void kbUploadTasks.retry(task.id)}>
            <RefreshCw size={13} aria-hidden="true" />
          </button>
        )}
        {(task.phase === 'waiting' || task.phase === 'uploading' || task.phase === 'parsing') && (
          <button type="button" className="rounded p-1 hover:bg-secondary" aria-label={t('common.cancel', { defaultValue: '取消' })} data-testid={`kb-upload-cancel-${task.id}`} onClick={() => void kbUploadTasks.cancel(task.id)}>
            <X size={13} aria-hidden="true" />
          </button>
        )}
        {task.phase !== 'waiting' && task.phase !== 'uploading' && task.phase !== 'parsing' && (
          <button type="button" className="rounded p-1 hover:bg-secondary" aria-label={t('common.close', { defaultValue: '移除' })} data-testid={`kb-upload-dismiss-${task.id}`} onClick={() => kbUploadTasks.dismiss(task.id)}>
            <X size={13} aria-hidden="true" />
          </button>
        )}
      </span>
    </div>
  );
}

// UploadTasksPanel 全局面板（有任务时渲染；右上 fixed，z 高于页面低于弹窗）
export function UploadTasksPanel() {
  const { t } = useTranslation();
  const tasks = useSyncExternalStore(
    (cb) => kbUploadTasks.subscribe(cb),
    () => kbUploadTasks.snapshot(),
  );
  if (tasks.length === 0) return null;
  return (
    <div className="fixed right-4 top-16 z-40 w-72 rounded-lg border bg-white p-2 shadow-lg dark:bg-gray-900" data-testid="kb-upload-tasks-panel">
      <div className="flex items-center justify-between px-1 pb-1">
        <span className="text-xs font-medium text-text-secondary">
          {t('knowledge.uploadTaskPanelTitle', { defaultValue: '上传任务' })}
          {' '}({tasks.filter((x) => x.phase === 'ready').length}/{tasks.length})
        </span>
        <button type="button" className="text-xs text-text-secondary hover:text-text" data-testid="kb-upload-clear-finished" onClick={() => kbUploadTasks.clearFinished()}>
          {t('knowledge.uploadTaskClear', { defaultValue: '清除已完成' })}
        </button>
      </div>
      <div className="flex max-h-64 flex-col gap-0.5 overflow-y-auto">
        {tasks.map((task) => <UploadTaskRow key={task.id} task={task} />)}
      </div>
    </div>
  );
}

// phaseType 断言守卫（导出仅供测试；防枚举裁剪漂移）
export const UPLOAD_TASK_PHASES: readonly UploadTaskPhase[] = ['waiting', 'uploading', 'parsing', 'ready', 'failed', 'cancelled'] as const;
