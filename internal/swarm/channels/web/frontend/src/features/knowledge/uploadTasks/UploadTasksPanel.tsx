// UploadTasksPanel 全局上传任务面板（31.5m-ui 一比一移植 WeKnora
// components/upload-tasks/UploadTasksPanel.vue + UploadTaskRow.vue）：
// 36px 徽标 + 标题/副标题、堆叠进度条 + 图例、问题过滤页签、批次分组行、
// 底部全部取消/重试失败、上传中关闭需确认、折叠。字号对齐 WK token
// （--app-text-*：xs=11/sm=12/md=13/base=14/xl=16px）。
import { useMemo, useState, useSyncExternalStore } from 'react';
import { useTranslation } from 'react-i18next';
import {
  ArrowUp, Check, ChevronDown, ChevronRight, FileSearch, Info, MinusCircle,
  RefreshCw, TriangleAlert as ErrorGlyph, Clock as TimeGlyph, X as CloseGlyph,
} from 'lucide-react';
import { itemPhase, kbUploadTasks } from './uploadTasksState';
import type { UploadItem } from './uploadTasksState';

// formatBytes 字节数人类可读（WK formatFileSize 语义）
function formatBytes(n: number): string {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)}MB`;
  if (n >= 1024) return `${(n / 1024).toFixed(0)}KB`;
  return `${n}B`;
}

// parseSettled 已完成解析的行数（transfer=uploaded 且 parse_status 已终态）
function parseSettled(items: UploadItem[]): number {
  return items.filter((x) => x.transfer === 'uploaded' && ['completed', 'failed', 'cancelled', 'deleted'].includes(x.parseStatus ?? '')).length;
}

// PhaseRing 环形进度（WK ProgressRing 语义：SVG 圆环）
function PhaseRing({ value, size = 20, stroke = 2.5 }: { value: number; size?: number; stroke?: number }) {
  const r = (size - stroke) / 2;
  const c = 2 * Math.PI * r;
  const clamped = Math.max(0, Math.min(100, value));
  return (
    <svg width={size} height={size} viewBox={`0 0 ${size} ${size}`} aria-hidden="true" style={{ transform: 'rotate(-90deg)' }}>
      <circle cx={size / 2} cy={size / 2} r={r} fill="none" stroke="currentColor" strokeOpacity={0.2} strokeWidth={stroke} />
      <circle
        cx={size / 2} cy={size / 2} r={r} fill="none" stroke="currentColor" strokeWidth={stroke}
        strokeLinecap="round" strokeDasharray={`${(clamped / 100) * c} ${c}`}
      />
    </svg>
  );
}

// LoaderGlyph t-icon loading 对应物
function LoaderGlyph() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round">
      <path d="M21 12a9 9 0 1 1-6.2-8.56" />
    </svg>
  );
}

// DocGlyph t-icon file 对应物
function DocGlyph() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
      <path d="M14 2v6h6" />
    </svg>
  );
}

// friendlyReason 把链路异常的英文原始报错映射为中文提示（未命中的原样透传）
function friendlyReason(reason: string): string {
  const r = reason.toLowerCase();
  if (r.includes('crypto') || r.includes('subtle') || (r.includes('undefined') && r.includes('digest'))) {
    return '浏览器环境不支持哈希计算，请改用 localhost 或 HTTPS 访问';
  }
  if (r.includes('ws_not_ready') || r.includes('ws_disconnected') || r.includes('websocket')) {
    return '连接已断开，请稍后重试';
  }
  if (r.includes('request_timeout') || r.includes('timeout')) {
    return '请求超时，请重试';
  }
  if (r.includes('failed to fetch') || r.includes('networkerror') || r.includes('network')) {
    return '网络异常，请检查与服务端的连接';
  }
  if (r.includes('doc_duplicate') || r.includes('doc duplicate') || r.includes('duplicate')) {
    return '文件已存在（重复上传）';
  }
  if (r.includes('kb not found') || r.includes('kb_not_found')) {
    return '知识库不存在或已被删除';
  }
  if (r.includes('enhance failed subtasks')) {
    return '解析完成，但摘要/标签/问题生成部分失败（可在文档详情重试）';
  }
  if (r.includes('cancel') || r.includes('aborted')) {
    return '已取消';
  }
  // 兜底：后端原始串不含中文（内部错误码/英文栈）时加前缀，避免面板裸出英文
  if (!/\p{Script=Han}/u.test(reason)) {
    return `服务端提示：${reason}`;
  }
  return reason;
}

// rowMeta 行内相位文案（WK UploadTaskRow meta computed 1:1）
function rowMeta(t: (k: string, o?: { defaultValue?: string }) => string, item: UploadItem): string {
  const phase = itemPhase(item);
  const bytes = (v: number) => formatBytes(v) || '0 B';
  switch (phase) {
    case 'waiting': return `${t('uploadTasks.phaseWaiting', { defaultValue: '等待中' })} · ${bytes(item.size)}`;
    case 'uploading': return `${bytes(item.loaded)} / ${bytes(item.size)}`;
    case 'saving': return t('uploadTasks.phaseSaving', { defaultValue: '保存中' });
    case 'parsing': {
      const label = t('uploadTasks.phaseParsing', { defaultValue: '解析中' });
      // 解析进度随轮询回写（kb.task.progress），未知时保持纯状态文案
      return item.parseProgress != null ? `${label} · ${Math.min(100, Math.max(0, Math.round(item.parseProgress)))}%` : label;
    }
    case 'ready': return t('uploadTasks.phaseReady', { defaultValue: '已就绪' });
    case 'failed': {
      const label = item.transfer === 'failed' ? t('uploadTasks.phaseUploadFailed', { defaultValue: '上传失败' }) : t('uploadTasks.phaseParseFailed', { defaultValue: '解析失败' });
      const reason = item.transfer === 'failed' ? item.error : item.parseError;
      return reason ? `${label} · ${friendlyReason(reason)}` : label;
    }
    case 'duplicate': return t('uploadTasks.phaseDuplicate', { defaultValue: '重复文件' });
    case 'cancelled': return item.parseStatus === 'deleted' ? t('uploadTasks.phaseDeleted', { defaultValue: '已删除' }) : t('uploadTasks.phaseCancelled', { defaultValue: '已取消' });
  }
}

// rowAction 行操作判定（WK action computed 1:1）
type RowAction = 'cancel' | 'retry' | 'open';
function rowAction(item: UploadItem): RowAction | null {
  const phase = itemPhase(item);
  switch (phase) {
    case 'waiting':
    case 'uploading': return 'cancel';
    case 'saving': return null;
    case 'failed':
    case 'cancelled':
      return item.transfer === 'failed' || item.transfer === 'cancelled' ? 'retry' : (item.docId && item.parseStatus !== 'deleted' ? 'open' : null);
    default: return item.docId ? 'open' : null;
  }
}

// TaskRow 单行（WK UploadTaskRow 同构：图标 + 名称/子夹 + meta + 状态 + 操作）
function TaskRow({ item, onCancel, onRetry, onOpen }: {
  item: UploadItem;
  onCancel: (id: string) => void;
  onRetry: (id: string) => void;
  onOpen: (item: UploadItem) => void;
}) {
  const { t } = useTranslation();
  const phase = itemPhase(item);
  const folder = item.relativePath.split('/').slice(0, -1).join('/');
  const action = rowAction(item);
  const meta = rowMeta((k, d) => String(t(k, { defaultValue: d ?? k })), item);
  const ratio = item.size > 0 ? item.loaded / item.size : 0;
  const actionLabel = action === 'cancel' ? t('uploadTasks.cancel', { defaultValue: '取消' })
    : action === 'retry' ? t('uploadTasks.retry', { defaultValue: '重试' })
      : t('uploadTasks.open', { defaultValue: '查看' });
  return (
    <div
      className={`flex items-center gap-3 rounded-lg px-2 py-2 transition-colors hover:bg-secondary ${action === 'open' ? 'cursor-pointer' : ''}`}
      data-testid={`upload-task-row-${item.id}`}
      onClick={() => { if (action === 'open') onOpen(item); }}
    >
      <span className="grid size-4 shrink-0 place-items-center text-text-secondary" aria-hidden="true"><DocGlyph /></span>
      <span className="min-w-0 flex-1">
        <span className="flex items-baseline gap-1">
          <span className="truncate text-[13px]" title={item.relativePath || item.name}>{item.name}</span>
          {folder && <span className="shrink-0 text-[11px] text-text-secondary">{folder}</span>}
        </span>
        <span className="block truncate text-[11px] text-text-secondary" title={meta}>{meta}</span>
      </span>
      <span className="flex shrink-0 items-center gap-1 text-[14px]">
        <span aria-hidden="true" className={phase === 'ready' ? 'text-green-500' : phase === 'failed' ? 'text-red-500' : phase === 'duplicate' ? 'text-amber-500' : 'text-text-secondary'}>
          {phase === 'uploading' ? <PhaseRing value={ratio * 100} />
            : phase === 'waiting' ? <TimeGlyph size={14} />
              : phase === 'saving' || phase === 'parsing' ? <span className="inline-block animate-spin"><LoaderGlyph /></span>
                : phase === 'ready' ? <Check size={14} />
                  : phase === 'failed' ? <ErrorGlyph size={14} />
                    : phase === 'duplicate' ? <Info size={14} />
                      : <MinusCircle size={14} />}
        </span>
        {action && (
          <button
            type="button"
            className="grid size-6 place-items-center rounded text-text-secondary hover:bg-secondary"
            aria-label={actionLabel}
            title={actionLabel}
            data-testid={`upload-task-action-${action}`}
            onClick={(e) => { e.stopPropagation(); if (action === 'cancel') onCancel(item.id); else if (action === 'retry') onRetry(item.id); else onOpen(item); }}
          >
            {action === 'cancel' ? <CloseGlyph size={12} /> : action === 'retry' ? <RefreshCw size={12} /> : <ChevronRight size={12} />}
          </button>
        )}
      </span>
    </div>
  );
}

// useUploadSnapshot React 订阅钩子
function useUploadSnapshot() {
  return useSyncExternalStore(
    (l) => kbUploadTasks.subscribe(l),
    () => kbUploadTasks.snapshot(),
  );
}

export function UploadTasksPanel({ onOpenDoc }: { onOpenDoc?: (kbId: string, docId: string) => void }) {
  const { t } = useTranslation();
  const { items, batches, visible, collapsed, summary: s } = useUploadSnapshot();
  const [filter, setFilter] = useState<'all' | 'issues'>('all');
  const [confirmClose, setConfirmClose] = useState(false);

  const issueCount = s.failed + s.duplicate + s.cancelled;
  const isUploading = s.waiting + s.uploading > 0;
  const parseDone = parseSettled(items);
  const parseTotal = s.uploading + s.parsing + s.ready;
  // 解析加权进度：有 kb.task.progress 回写时按进度均值驱动进度环，
  // 无进度数据时回退 已完成数/总数
  const parseProgressRing = useMemo(() => {
    if (parseTotal === 0) return 0;
    let sum = parseDone * 100; // 终态行按满进度计
    let known = parseDone;
    for (const item of items) {
      if (itemPhase(item) === 'parsing' && item.parseProgress != null) {
        sum += Math.min(100, Math.max(0, item.parseProgress));
        known++;
      }
    }
    if (known === 0) return parseDone / parseTotal;
    // 已知进度的行占未完成集合 → 均值归一化到整体
    return (sum / 100) / parseTotal;
  }, [items, parseDone, parseTotal]);

  const headline = useMemo(() => {
    if (s.stage === 'uploading') return String(t('uploadTasks.titleUploading', { defaultValue: `正在上传 ${s.transferSettled}/${s.transferTotal}` }));
    if (s.stage === 'parsing') return String(t('uploadTasks.titleParsing', { defaultValue: `正在解析 ${parseDone}/${parseTotal}` }));
    if (s.ready === 0 && s.failed + s.duplicate === 0) return String(t('uploadTasks.titleCancelled', { defaultValue: '已取消' }));
    if (issueCount === 0) return String(t('uploadTasks.titleDone', { defaultValue: '全部完成' }));
    return String(t('uploadTasks.titleDoneWithIssues', { defaultValue: `${s.ready} 个成功 · ${issueCount} 个待处理` }));
  }, [s, parseDone, parseTotal, issueCount]);

  const subline = useMemo(() => {
    if (s.stage !== 'uploading') return [...new Set(batches.map((b) => b.kbName))].join('、');
    return `${formatBytes(s.loadedBytes) || '0 B'} / ${formatBytes(s.totalBytes) || '0 B'}`;
  }, [s, batches]);

  const badge = useMemo(() => {
    if (s.stage === 'uploading') return { tone: 'brand', icon: <ArrowUp size={14} />, ring: s.totalBytes > 0 ? s.loadedBytes / s.totalBytes : 0 };
    if (s.stage === 'parsing') return { tone: 'brand', icon: <FileSearch size={14} />, ring: parseProgressRing };
    if (s.ready === 0 && s.failed + s.duplicate === 0) return { tone: 'neutral', icon: <CloseGlyph size={14} />, ring: null };
    if (issueCount > 0) return { tone: 'warning', icon: <ErrorGlyph size={14} />, ring: null };
    return { tone: 'success', icon: <Check size={14} />, ring: null };
  }, [s, parseProgressRing]);

  const legend = [
    { key: 'ready', label: t('uploadTasks.legend.ready', { defaultValue: '已就绪' }), count: s.ready },
    { key: 'active', label: t('uploadTasks.legend.active', { defaultValue: '进行中' }), count: s.uploading + s.parsing },
    { key: 'waiting', label: t('uploadTasks.legend.waiting', { defaultValue: '等待中' }), count: s.waiting },
    { key: 'failed', label: t('uploadTasks.legend.failed', { defaultValue: '失败' }), count: s.failed },
    { key: 'duplicate', label: t('uploadTasks.legend.duplicate', { defaultValue: '重复' }), count: s.duplicate },
  ].filter((e) => e.count > 0);

  const percent = (fraction: number) => `${(fraction * 100).toFixed(2)}%`;
  const overallPercent = Math.round((s.bar.ready + s.bar.failed + s.bar.duplicate) * 100);
  const isIssue = (item: UploadItem) => ['failed', 'duplicate', 'cancelled'].includes(itemPhase(item));
  const shown = filter === 'issues' ? items.filter(isIssue) : items;

  if (!visible || items.length === 0) return null;
  const toneClass = badge.tone === 'success' ? 'text-green-500'
    : badge.tone === 'warning' ? 'text-amber-500'
      : badge.tone === 'neutral' ? 'text-text-secondary' : 'text-[var(--color-chat-accent,#1d4ed8)]';

  const openDoc = (item: UploadItem) => {
    const batch = batches.find((b) => b.id === item.batchId);
    if (item.docId && batch?.kbId) onOpenDoc?.(batch.kbId, item.docId);
  };

  return (
    <section
      className="fixed bottom-6 right-6 z-[60] flex max-h-[calc(100vh-80px)] w-[380px] max-w-[calc(100vw-32px)] flex-col overflow-hidden rounded-xl border border-[var(--td-component-stroke,#e7e7e7)] bg-white shadow-lg dark:bg-gray-900"
      role="region"
      aria-label={t('uploadTasks.panelLabel', { defaultValue: '上传任务' })}
      data-testid="upload-tasks-panel"
    >
      {/* 头部：36px 徽标 + 标题/副标题 + 折叠/关闭 */}
      <header className="flex items-center gap-3 pb-0 pl-4 pr-3 pt-4">
        <span className={`relative grid size-9 shrink-0 place-items-center rounded-full ${toneClass}`} aria-hidden="true">
          {badge.ring !== null && <span className="absolute inset-0"><PhaseRing value={badge.ring * 100} size={36} /></span>}
          <span className={badge.ring !== null ? 'relative z-10' : ''}>{badge.icon}</span>
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate text-[16px] font-medium leading-5" aria-live="polite">{headline}</div>
          <div className="truncate text-[12px] text-text-secondary" title={subline}>{subline}</div>
        </div>
        <div className="flex shrink-0 items-center">
          <button
            type="button"
            className="grid size-7 place-items-center rounded text-text-secondary hover:bg-secondary"
            aria-label={collapsed ? t('uploadTasks.expand', { defaultValue: '展开' }) : t('uploadTasks.collapse', { defaultValue: '折叠' })}
            aria-expanded={!collapsed}
            data-testid="upload-tasks-collapse"
            onClick={() => kbUploadTasks.toggleCollapsed()}
          >
            <ChevronDown size={14} className={collapsed ? 'rotate-180' : ''} />
          </button>
          {isUploading && confirmClose ? (
            <span className="flex items-center gap-1 text-[11px]" data-testid="upload-tasks-close-confirm">
              {t('uploadTasks.closeConfirm', { defaultValue: `还有 ${s.waiting + s.uploading} 个文件在传，确认关闭？` })}
              <button type="button" className="rounded px-1 text-red-500 hover:bg-secondary" data-testid="upload-tasks-close-ok" onClick={() => { setConfirmClose(false); kbUploadTasks.dismiss(); }}>
                {t('uploadTasks.closeConfirmOk', { defaultValue: '确认' })}
              </button>
              <button type="button" className="rounded px-1 hover:bg-secondary" onClick={() => setConfirmClose(false)}>
                {t('uploadTasks.closeConfirmKeep', { defaultValue: '继续' })}
              </button>
            </span>
          ) : (
            <button
              type="button"
              className="grid size-7 place-items-center rounded text-text-secondary hover:bg-secondary"
              aria-label={t('uploadTasks.close', { defaultValue: '关闭' })}
              data-testid="upload-tasks-close"
              onClick={() => {
                if (isUploading) { setConfirmClose(true); return; }
                kbUploadTasks.dismiss();
              }}
            >
              <CloseGlyph size={14} />
            </button>
          )}
        </div>
      </header>

      {/* 堆叠进度条 + 图例（WK panel-progress 同构） */}
      <div className="flex flex-col gap-1.5 px-4 pb-2 pt-2">
        <div
          className="flex h-1.5 w-full overflow-hidden rounded-full bg-secondary"
          role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={overallPercent}
          data-testid="upload-tasks-bar"
        >
          <span className="h-full bg-green-500" style={{ width: percent(s.bar.ready) }} />
          <span className="h-full bg-[var(--color-chat-accent,#1d4ed8)]" style={{ width: percent(s.bar.active) }} />
          <span className="h-full bg-red-500" style={{ width: percent(s.bar.failed) }} />
          <span className="h-full bg-amber-500" style={{ width: percent(s.bar.duplicate) }} />
        </div>
        {!collapsed && legend.length > 0 && (
          <ul className="flex flex-wrap gap-x-3 gap-y-0.5 text-[11px] text-text-secondary">
            {legend.map((e) => (
              <li key={e.key} className="flex items-center gap-1">
                <i
                  aria-hidden="true"
                  className={`inline-block size-1.5 rounded-full ${e.key === 'ready' ? 'bg-green-500' : e.key === 'failed' ? 'bg-red-500' : e.key === 'duplicate' ? 'bg-amber-500' : 'bg-[var(--color-chat-accent,#1d4ed8)]'}`}
                />
                {e.label}<b className="font-medium">{e.count}</b>
              </li>
            ))}
          </ul>
        )}
      </div>

      {!collapsed && (
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
          <div className="flex items-center gap-1 px-4 pb-1 text-[11px] text-text-secondary">
            {s.stage === 'uploading' && <><Info size={12} /><span>{t('uploadTasks.hintUploading', { defaultValue: '文件传输中，可关闭面板后台继续' })}</span></>}
            {s.stage === 'parsing' && <><Check size={12} /><span>{t('uploadTasks.hintParsing', { defaultValue: '解析进行中，完成后自动入检索' })}</span></>}
          </div>

          {issueCount > 0 && items.length > 1 && (
            <div className="flex gap-1 px-4 pb-1 text-[11px]" role="tablist" data-testid="upload-tasks-filter">
              <button type="button" role="tab" aria-selected={filter === 'all'} className={`rounded px-2 py-0.5 ${filter === 'all' ? 'bg-secondary font-medium' : 'hover:bg-secondary'}`} onClick={() => setFilter('all')}>
                {t('uploadTasks.filterAll', { defaultValue: '全部' })}<span className="ml-1">{items.length}</span>
              </button>
              <button type="button" role="tab" aria-selected={filter === 'issues'} className={`rounded px-2 py-0.5 ${filter === 'issues' ? 'bg-secondary font-medium' : 'hover:bg-secondary'}`} onClick={() => setFilter('issues')}>
                {t('uploadTasks.filterIssues', { defaultValue: '待处理' })}<span className="ml-1 text-amber-600">{issueCount}</span>
              </button>
            </div>
          )}

          <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-2">
            {batches.length > 1 ? batches.map((batch) => {
              const group = shown.filter((x) => x.batchId === batch.id);
              if (group.length === 0) return null;
              return (
                <div key={batch.id}>
                  <div className="flex items-center justify-between px-2 py-1 text-[11px] text-text-secondary" title={batch.kbName}>
                    <span className="truncate">{batch.kbName}</span>
                    <span>{group.length}</span>
                  </div>
                  {group.map((item) => (
                    <TaskRow key={item.id} item={item} onCancel={(id) => kbUploadTasks.cancelItem(id)} onRetry={(id) => kbUploadTasks.retryItem(id)} onOpen={openDoc} />
                  ))}
                </div>
              );
            }) : shown.map((item) => (
              <TaskRow key={item.id} item={item} onCancel={(id) => kbUploadTasks.cancelItem(id)} onRetry={(id) => kbUploadTasks.retryItem(id)} onOpen={openDoc} />
            ))}
          </div>

          {(isUploading || s.retryable > 0) && (
            <footer className="flex items-center justify-between px-4 py-2 text-[12px]">
              {isUploading && (
                <button type="button" className="text-text-secondary hover:text-text-primary" data-testid="upload-tasks-cancel-all" onClick={() => kbUploadTasks.cancelAll()}>
                  {t('uploadTasks.cancelAll', { defaultValue: '全部取消' })}
                </button>
              )}
              {s.retryable > 0 && (
                <button type="button" className="ml-auto flex items-center gap-1 text-[var(--color-chat-accent,#1d4ed8)] hover:opacity-80" data-testid="upload-tasks-retry-failed" onClick={() => kbUploadTasks.retryFailed()}>
                  <RefreshCw size={12} />{t('uploadTasks.retryFailed', { defaultValue: `重试失败 ${s.retryable} 项` })}
                </button>
              )}
            </footer>
          )}
        </div>
      )}
    </section>
  );
}
