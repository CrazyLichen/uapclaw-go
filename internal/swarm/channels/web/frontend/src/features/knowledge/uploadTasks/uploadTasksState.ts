// uploadTasksState.ts 全局上传任务队列（31.5m-ui 一比一移植 WeKnora
// stores/uploadTasksState.ts + uploadQueue.ts + uploadTasksCore.ts 三件套）：
// transfer/parse 双态折算相位（含 saving/duplicate）、批次分组、有界并发传输、
// 解析状态轮询、取消/重试/全部取消/重试失败、堆叠进度条汇总。
// 纯逻辑 store（无 React 依赖），React 侧经 useSyncExternalStore 订阅。
import { uploadFile } from '../uploadFlow';
import { kbAdminApi } from '../api/kbAdminApi';
import type { DocParseOverrideLike, KBTagItem, UploadMeta } from '../api/kbAdminApi';
import type { WebErrorLike } from './webError';

// ──────────────────────────── 相位规则（WK uploadTasksState.ts 1:1） ────────────────────────────

/** 客户端侧一次 HTTP 上传的生命周期 */
export type TransferStatus = 'queued' | 'uploading' | 'uploaded' | 'failed' | 'duplicate' | 'cancelled';

export interface UploadItem {
  id: string;
  batchId: string;
  name: string;
  /** webkitRelativePath（文件夹上传），平铺上传为 '' */
  relativePath: string;
  size: number;
  /** 已发送字节（multipart 进度折算） */
  loaded: number;
  transfer: TransferStatus;
  /** 传输失败原因 */
  error?: string;
  /** 本次上传创建的文档 id（duplicate = 已存在行） */
  docId?: string;
  /** 后端 parse_status；'deleted' = 行已消失 */
  parseStatus?: string;
  /** 后端解析进度百分比（0-100，kb.task.progress；缺省=未知） */
  parseProgress?: number;
  /** 解析失败原因 */
  parseError?: string;
}

/** 行级单一相位（transfer + parse 双态折算；WK itemPhase 1:1） */
export type ItemPhase =
  | 'waiting' | 'uploading' | 'saving' | 'parsing'
  | 'ready' | 'failed' | 'duplicate' | 'cancelled';

export function itemPhase(item: UploadItem): ItemPhase {
  switch (item.transfer) {
    case 'queued': return 'waiting';
    case 'uploading': return item.size > 0 && item.loaded >= item.size ? 'saving' : 'uploading';
    case 'failed': return 'failed';
    case 'duplicate': return 'duplicate';
    case 'cancelled': return 'cancelled';
  }
  switch (item.parseStatus) {
    case 'completed': return 'ready';
    case 'failed': return 'failed';
    case 'cancelled':
    case 'deleted': return 'cancelled';
    default: return 'parsing';
  }
}

/** 面板持续轮询的解析状态（WK needsParsePolling 1:1） */
export function needsParsePolling(item: UploadItem): boolean {
  if (item.transfer !== 'uploaded' || !item.docId) return false;
  const status = item.parseStatus;
  return !status || status === 'pending' || status === 'processing';
}

// UploadSummary 面板汇总（WK summarizeItems 1:1）
export interface UploadSummary {
  total: number; waiting: number; uploading: number; parsing: number;
  ready: number; failed: number; duplicate: number; cancelled: number;
  /** 已结算的传输数（uploaded/failed/duplicate） */
  transferSettled: number;
  /** 计划传输总数（除传输取消外） */
  transferTotal: number;
  totalBytes: number;
  loadedBytes: number;
  retryable: number; stage: 'uploading' | 'parsing' | 'done';
  bar: { ready: number; active: number; failed: number; duplicate: number };
}

export function summarizeItems(items: readonly UploadItem[]): UploadSummary {
  const summary: UploadSummary = {
    total: items.length, waiting: 0, uploading: 0, parsing: 0, ready: 0,
    failed: 0, duplicate: 0, cancelled: 0, retryable: 0, stage: 'done',
    transferSettled: 0, transferTotal: 0, totalBytes: 0, loadedBytes: 0,
    bar: { ready: 0, active: 0, failed: 0, duplicate: 0 },
  };
  let inFlightUnits = 0;
  for (const item of items) {
    const phase = itemPhase(item);
    switch (phase) {
      case 'waiting': summary.waiting++; break;
      case 'uploading':
      case 'saving':
        summary.uploading++;
        if (item.size > 0) inFlightUnits += Math.min(1, item.loaded / item.size);
        break;
      default: summary[phase]++;
    }
    if (item.transfer === 'cancelled') { summary.retryable++; continue; }
    summary.transferTotal++;
    summary.totalBytes += item.size;
    if (item.transfer === 'uploaded' || item.transfer === 'failed' || item.transfer === 'duplicate') {
      summary.transferSettled++;
      summary.loadedBytes += item.size;
    } else if (item.transfer === 'uploading') {
      summary.loadedBytes += Math.min(item.loaded, item.size);
    }
    if (item.transfer === 'failed') summary.retryable++;
  }
  if (summary.waiting + summary.uploading > 0) summary.stage = 'uploading';
  else if (summary.parsing > 0) summary.stage = 'parsing';
  const denominator = summary.total - summary.cancelled;
  if (denominator > 0) {
    summary.bar = {
      ready: summary.ready / denominator,
      active: (summary.parsing + inFlightUnits) / denominator,
      failed: summary.failed / denominator,
      duplicate: summary.duplicate / denominator,
    };
  }
  return summary;
}

/** 并发启动选择（WK pickNextToStart 1:1：同 conflictKey 不并发） */
export function pickNextToStart<T extends UploadItem>(items: readonly T[], concurrency: number, conflictKey?: (item: T) => string): T[] {
  let running = 0;
  const busyKeys = new Set<string>();
  for (const item of items) {
    if (item.transfer !== 'uploading') continue;
    running++;
    if (conflictKey) busyKeys.add(conflictKey(item));
  }
  const picked: T[] = [];
  for (const item of items) {
    if (running >= concurrency) break;
    if (item.transfer !== 'queued') continue;
    const key = conflictKey?.(item);
    if (key !== undefined) {
      if (busyKeys.has(key)) continue;
      busyKeys.add(key);
    }
    picked.push(item);
    running++;
  }
  return picked;
}

// UploadOutcome 上传结果三分类（WK classifyUploadResult 语义对齐：
// WS error 帧 code=DOC_DUPLICATE → duplicate；其余拒绝/异常 → failed）
export type UploadOutcome =
  | { kind: 'uploaded'; knowledgeId?: string; parseStatus?: string }
  | { kind: 'duplicate'; message?: string }
  | { kind: 'failed'; message?: string };

export function classifyUploadResult(result: unknown): UploadOutcome {
  // WK classifyUploadResult 同形：success=true 携带行 id/parse_status；
  // 拒绝帧按 code 分类（DOC_DUPLICATE → duplicate）
  const err = result as WebErrorLike | undefined;
  if (err && (err.code === 'DOC_DUPLICATE' || String(err.message || '').includes('doc duplicate'))) {
    return { kind: 'duplicate', message: err.message };
  }
  const ok = result as { success?: boolean; data?: { id?: string; parse_status?: string } } | undefined;
  if (ok && ok.success === true) {
    return { kind: 'uploaded', knowledgeId: ok.data?.id, parseStatus: ok.data?.parse_status };
  }
  if (err instanceof Error) {
    return { kind: 'failed', message: err.message };
  }
  return { kind: 'failed' };
}

// ──────────────────────────── 批次与队列（WK uploadQueue.ts 1:1） ────────────────────────────

export interface UploadBatch {
  id: string;
  kbId: string;
  kbName: string;
  /** 目的地文档夹，'' = 库根 */
  targetFolder: string;
  tagIds?: string[];
  processConfig?: DocParseOverrideLike;
}

export interface UploadPayload { file: File }

interface Timers {
  setTimer: (fn: () => void, ms: number) => unknown;
  clearTimer: (handle: unknown) => void;
}

const defaultTimers: Timers = {
  setTimer: (fn, ms) => setTimeout(fn, ms),
  clearTimer: (h) => clearTimeout(h as ReturnType<typeof setTimeout>),
};

export interface UploadQueueDeps {
  concurrency: number;
  pollIntervalMs: number;
  /** 单次状态查询携带的最大 doc 数 */
  pollChunkSize: number;
  /** 单轮轮询在途请求上限（每请求占一连接） */
  pollConcurrency: number;
  upload: (batch: UploadBatch, payload: UploadPayload, onProgress: (ratio: number) => void, signal: AbortSignal) => Promise<unknown>;
  /** 行状态查询：ids 当前 parse_status + 解析进度（null = 请求失败） */
  queryStatus: (kbId: string, docIds: string[]) => Promise<Array<{ id: string; parse_status?: string; progress?: number; error_message?: string }> | null>;
  /** 传输结束回调（批次列表刷新节流由调用方承担） */
  onTransferEnd?: (kbId: string, end: { uploaded: boolean; settled: boolean }) => void;
  /** 异步变异通知（传输启动/进度/收尾、轮询回写）——store 据此失效快照并通知订阅者 */
  notify?: () => void;
  timers?: Timers;
}

/** 连续缺失轮数≥此值才判 deleted（单次异常不误判） */
const MISSING_POLLS_BEFORE_DELETED = 3;

let idSeq = 0;
const nextId = (prefix: string) => `${prefix}-${Date.now().toString(36)}-${(idSeq++).toString(36)}`;

export function createUploadQueue(items: UploadItem[], batches: UploadBatch[], deps: UploadQueueDeps) {
  const { setTimer, clearTimer } = deps.timers ?? defaultTimers;
  const payloads = new Map<string, UploadPayload>();
  const controllers = new Map<string, AbortController>();
  const missingPolls = new Map<string, number>();
  let generation = 0;
  let pollTimer: unknown = null;

  const batchOf = (item: UploadItem) => batches.find((b) => b.id === item.batchId);
  const isBusy = (kbId: string) => items.some((item) =>
    (item.transfer === 'queued' || item.transfer === 'uploading') && batchOf(item)?.kbId === kbId);

  // 同 KB 同尺寸文件不并发——服务端 hash 去重只看已落行，串行才能命中第二份
  const dedupKey = (item: UploadItem) => `${batchOf(item)?.kbId}:${item.size}`;

  const pump = () => {
    for (const item of pickNextToStart(items, deps.concurrency, dedupKey)) void transfer(item);
  };

  const transfer = async (item: UploadItem) => {
    const batch = batchOf(item);
    const payload = payloads.get(item.id);
    if (!batch || !payload) {
      item.transfer = 'failed';
      deps.notify?.();
      return;
    }
    const startedIn = generation;
    const controller = new AbortController();
    controllers.set(item.id, controller);
    item.transfer = 'uploading';
    item.loaded = 0;
    item.error = undefined;
    deps.notify?.();

    let result: unknown;
    try {
      result = await deps.upload(batch, payload, (ratio) => {
        if (item.transfer === 'uploading') {
          item.loaded = Math.min(item.size, Math.round(ratio * item.size));
          deps.notify?.();
        }
      }, controller.signal);
    } catch (error) {
      result = error;
    }
    const latestAttempt = controllers.get(item.id) === controller;
    if (latestAttempt) controllers.delete(item.id);
    const aborted = controller.signal.aborted;

    if (startedIn !== generation) {
      if (!aborted && classifyUploadResult(result).kind === 'uploaded') {
        deps.onTransferEnd?.(batch.kbId, { uploaded: true, settled: !isBusy(batch.kbId) });
      }
      return;
    }
    if (!latestAttempt) return;

    if (aborted || item.transfer !== 'uploading') {
      if (item.transfer === 'uploading') item.transfer = 'cancelled';
    } else {
      const outcome = classifyUploadResult(result);
      if (outcome.kind === 'uploaded') {
        item.transfer = 'uploaded';
        item.loaded = item.size;
        item.docId = outcome.knowledgeId;
        item.parseStatus = outcome.parseStatus || 'pending';
        payloads.delete(item.id);
        schedulePoll();
      } else if (outcome.kind === 'duplicate') {
        item.transfer = 'duplicate';
        item.error = outcome.message;
        payloads.delete(item.id);
      } else {
        item.transfer = 'failed';
        item.error = outcome.message;
      }
    }
    deps.notify?.();
    deps.onTransferEnd?.(batch.kbId, { uploaded: item.transfer === 'uploaded', settled: !isBusy(batch.kbId) });
    pump();
  };

  const add = (batchInput: Omit<UploadBatch, 'id'>, uploads: UploadPayload[]) => {
    const batch: UploadBatch = { ...batchInput, id: nextId('batch') };
    batches.push(batch);
    for (const upload of uploads) {
      const id = nextId('upload');
      payloads.set(id, upload);
      items.push({
        id,
        batchId: batch.id,
        name: upload.file.name,
        relativePath: upload.file.webkitRelativePath || '',
        size: upload.file.size,
        loaded: 0,
        transfer: 'queued',
      });
    }
    pump();
    return batch;
  };

  const cancel = (id: string) => {
    const item = items.find((x) => x.id === id);
    if (!item || (item.transfer !== 'queued' && item.transfer !== 'uploading')) return;
    // 正文已发完 = 服务端已在落库，中断只会隐藏实际创建的行
    if (itemPhase(item) === 'saving') return;
    item.transfer = 'cancelled';
    item.loaded = 0;
    const controller = controllers.get(id);
    if (controller) {
      controller.abort();
      return;
    }
    const kbId = batchOf(item)?.kbId;
    if (kbId && !isBusy(kbId)) deps.onTransferEnd?.(kbId, { uploaded: false, settled: true });
  };

  const cancelAll = () => {
    for (const item of [...items]) cancel(item.id);
  };

  const retry = (id: string) => {
    const item = items.find((x) => x.id === id);
    if (!item || (item.transfer !== 'failed' && item.transfer !== 'cancelled') || !payloads.has(id)) return;
    item.transfer = 'queued';
    item.loaded = 0;
    item.error = undefined;
    pump();
  };

  const retryFailed = () => {
    for (const item of [...items]) retry(item.id);
  };

  /** 清理全部就绪的批次；有问题的批次留下供重试 */
  const pruneFinished = () => {
    for (const batch of [...batches]) {
      const own = items.filter((item) => item.batchId === batch.id);
      if (!own.every((item) => itemPhase(item) === 'ready')) continue;
      for (const item of own) {
        items.splice(items.indexOf(item), 1);
        missingPolls.delete(item.id);
      }
      batches.splice(batches.indexOf(batch), 1);
    }
  };

  function schedulePoll() {
    if (pollTimer !== null || !items.some(needsParsePolling)) return;
    pollTimer = setTimer(() => {
      pollTimer = null;
      void pollNow();
    }, deps.pollIntervalMs);
  }

  const pollNow = async () => {
    const startedIn = generation;
    const byKb = new Map<string, UploadItem[]>();
    for (const item of items) {
      const kbId = needsParsePolling(item) ? batchOf(item)?.kbId : undefined;
      if (!kbId) continue;
      if (!byKb.has(kbId)) byKb.set(kbId, []);
      byKb.get(kbId)!.push(item);
    }
    const chunks: Array<{ kbId: string; chunk: UploadItem[] }> = [];
    for (const [kbId, group] of byKb) {
      for (let i = 0; i < group.length; i += deps.pollChunkSize) {
        chunks.push({ kbId, chunk: group.slice(i, i + deps.pollChunkSize) });
      }
    }
    const queryChunk = async ({ kbId, chunk }: { kbId: string; chunk: UploadItem[] }) => {
      const rows = await deps.queryStatus(kbId, chunk.map((item) => item.docId!)).catch(() => null);
      if (!rows || startedIn !== generation) return;
      const byId = new Map(rows.map((row) => [row.id, row]));
      for (const item of chunk) {
        const row = byId.get(item.docId!);
        if (!row) {
          const misses = (missingPolls.get(item.id) ?? 0) + 1;
          missingPolls.set(item.id, misses);
          if (misses >= MISSING_POLLS_BEFORE_DELETED) item.parseStatus = 'deleted';
          deps.notify?.();
          continue;
        }
        missingPolls.delete(item.id);
        item.parseStatus = row.parse_status;
        item.parseProgress = row.progress;
        item.parseError = row.error_message || undefined;
        deps.notify?.();
      }
    };
    let next = 0;
    const worker = async () => {
      while (next < chunks.length && startedIn === generation) await queryChunk(chunks[next++]);
    };
    await Promise.all(Array.from({ length: Math.min(Math.max(1, deps.pollConcurrency), chunks.length) }, worker));
    if (startedIn === generation) schedulePoll();
  };

  const clear = () => {
    generation++;
    for (const item of items) {
      if (itemPhase(item) !== 'saving') controllers.get(item.id)?.abort();
    }
    controllers.clear();
    payloads.clear();
    missingPolls.clear();
    items.splice(0);
    batches.splice(0);
    if (pollTimer !== null) {
      clearTimer(pollTimer);
      pollTimer = null;
    }
  };

  return { add, cancel, cancelAll, retry, retryFailed, pruneFinished, pollNow, clear };
}

// ──────────────────────────── Store 外壳（WK uploadTasksCore.ts 1:1） ────────────────────────────

/** 并行传输数（WK CONCURRENCY：服务端逐文件 hash 落盘后应答，小并发填满管道） */
const CONCURRENCY = 3;
const POLL_INTERVAL_MS = 3000;
const POLL_CHUNK_SIZE = 40;
const POLL_CONCURRENCY = 4;

export interface EnqueueUploadsInput {
  kbId: string;
  kbName: string;
  targetFolder?: string;
  tagIds?: string[];
  processConfig?: DocParseOverrideLike;
  uploads: UploadPayload[];
}

export class UploadTasksState {
  private items: UploadItem[] = [];
  private batches: UploadBatch[] = [];
  private visible = false;
  private collapsed = false;
  private listeners = new Set<() => void>();
  private queue: ReturnType<typeof createUploadQueue>;
  // 快照缓存：useSyncExternalStore 的 getSnapshot 必须在两次变更之间返回同一
  // 引用（React 用 Object.is 对比），否则每次 render 都判为"store 又变了"→
  // 无限重渲染 → React error #185。emit 时置空重建。
  private cachedSnapshot: {
    items: UploadItem[];
    batches: UploadBatch[];
    visible: boolean;
    collapsed: boolean;
    summary: UploadSummary;
  } | null = null;

  constructor(deps?: Partial<Pick<UploadQueueDeps, 'upload' | 'queryStatus' | 'timers'>>) {
    this.queue = createUploadQueue(this.items, this.batches, {
      concurrency: CONCURRENCY,
      pollIntervalMs: POLL_INTERVAL_MS,
      pollChunkSize: POLL_CHUNK_SIZE,
      pollConcurrency: POLL_CONCURRENCY,
      upload: deps?.upload ?? (async (batch, payload, onProgress) => {        await uploadFile(batch.kbId, payload.file, {
          onProgress: (p) => onProgress(p.total > 0 ? p.sent / p.total : 0),
        }, kbAdminApi, batch.processConfig, {
          folder_path: batch.targetFolder || undefined,
          tag_ids: batch.tagIds,
        } as UploadMeta);
        // complete 帧不回传 doc id——按文件名定位最新行（去重判据同 hash 拒单）
        const docId = await resolveDocIdByName(batch.kbId, payload.file.name);
        return { success: true, data: { id: docId, parse_status: 'pending' } };
      }),
      queryStatus: deps?.queryStatus ?? (async (kbId, docIds) => {
        try {
          const docs = await kbAdminApi.listDocs(kbId);
          // 解析进度随行回写（面板进度环数据源）：kb.task.progress 按 doc_id 映射
          let progressByDoc = new Map<string, number>();
          try {
            const tasks = await kbAdminApi.taskProgress({ task_ids: [], kb_id: kbId });
            progressByDoc = new Map(tasks.filter((t) => t.doc_id).map((t) => [t.doc_id, t.progress]));
          } catch { /* 进度缺失不阻塞状态回写 */ }
          const byId = new Map(docs.map((d) => [d.id, d]));
          const rows: Array<{ id: string; parse_status?: string; progress?: number; error_message?: string }> = [];
          for (const id of docIds) {
            const d = byId.get(id);
            if (d) rows.push({ id, parse_status: d.parse_status as string | undefined, progress: progressByDoc.get(id), error_message: d.error_msg || undefined });
          }
          return rows;
        } catch {
          return null;
        }
      }),
      timers: deps?.timers,
      notify: () => this.emit(),
    });
  }

  // snapshot 面板渲染快照（items/batches 拷贝出快照引用——queue 持有原始
  // 数组原地变异，WK 同构；变更时 emit 通知 + 失效缓存，下次 snapshot()
  // 重建新对象触发重渲染；两次变更之间必须返回同一缓存引用）
  snapshot(): {
    items: UploadItem[];
    batches: UploadBatch[];
    visible: boolean;
    collapsed: boolean;
    summary: UploadSummary;
  } {
    if (!this.cachedSnapshot) {
      this.cachedSnapshot = {
        items: [...this.items],
        batches: [...this.batches],
        visible: this.visible,
        collapsed: this.collapsed,
        summary: summarizeItems(this.items),
      };
    }
    return this.cachedSnapshot;
  }

  subscribe(l: () => void): () => void {
    this.listeners.add(l);
    return () => this.listeners.delete(l);
  }

  private emit(): void {
    // queue 原地变异 items/batches（WK reactive 同构）——通知前先失效快照
    // 缓存（拷贝发生在 snapshot()，重赋值会让 queue 持有的数组与 store 脱钩）
    this.cachedSnapshot = null;
    this.listeners.forEach((l) => l());
  }

  // enqueue 入队（干净完成的批次先清——失败批次留下供重试；WK enqueue 1:1）
  enqueue(input: EnqueueUploadsInput): void {
    if (!input.kbId || input.uploads.length === 0) return;
    this.queue.pruneFinished();
    this.queue.add({
      kbId: input.kbId,
      kbName: input.kbName,
      targetFolder: input.targetFolder || '',
      tagIds: input.tagIds && input.tagIds.length > 0 ? [...input.tagIds] : undefined,
      processConfig: input.processConfig,
    }, input.uploads);
    this.visible = true;
    this.collapsed = false;
    this.emit();
  }

  // dismiss 隐藏面板并清空（发送中的传输中止）
  dismiss(): void {
    this.queue.clear();
    this.visible = false;
    this.emit();
  }

  toggleCollapsed(): void {
    this.collapsed = !this.collapsed;
    this.emit();
  }

  cancelItem(id: string): void { this.queue.cancel(id); this.emit(); }
  cancelAll(): void { this.queue.cancelAll(); this.emit(); }
  retryItem(id: string): void { this.queue.retry(id); this.emit(); }
  retryFailed(): void { this.queue.retryFailed(); this.emit(); }
}

// resolveDocIdByName 按文件名取该 KB 最新建行的 doc id（重名行取最新；
// 轮询重试——解析挂点建行是异步的）
const DOC_MATCH_RETRIES = 10;
const DOC_MATCH_POLL_MS = 300;
async function resolveDocIdByName(kbId: string, fileName: string): Promise<string | undefined> {
  for (let i = 0; i < DOC_MATCH_RETRIES; i++) {
    try {
      const docs = await kbAdminApi.listDocs(kbId);
      const matched = docs
        .filter((d) => d.file_name === fileName)
        .sort((a, b) => (b.created_at ?? 0) - (a.created_at ?? 0))[0];
      if (matched) return matched.id;
    } catch { /* 轮询重试 */ }
    await new Promise((r) => setTimeout(r, DOC_MATCH_POLL_MS));
  }
  return undefined;
}

export function createUploadTasksState(deps?: Partial<Pick<UploadQueueDeps, 'upload' | 'queryStatus' | 'timers' | 'notify'>>): UploadTasksState {
  return new UploadTasksState(deps);
}

// kbUploadTasks 页面默认单例
export const kbUploadTasks = createUploadTasksState();
export type { KBTagItem };
