// uploadTasksState.ts 全局上传任务队列 store（31.5m 对齐 WeKnora
// stores/uploadTasksState.ts 相位状态机 + 全局浮层跨页存活）。
// 相位：waiting → uploading（字节进度）→ parsing（complete 成功拿到解析任务，
// 进度转接 kbTaskEventStore 事件流）→ ready / failed / cancelled。
// 纯逻辑 store（无 React 依赖），React 侧经 useSyncExternalStore 订阅。
import { uploadFile } from '../uploadFlow';
import { kbAdminApi } from '../api/kbAdminApi';
import { kbTaskEventStore } from '../taskEventStore';
import type { KBTaskItem } from '../api/kbAdminApi';
import type { DocParseOverrideLike } from '../api/kbAdminApi';

// UploadTaskPhase 任务相位（WeKnora itemPhase 对齐裁剪：saving 并入 uploading）
export type UploadTaskPhase = 'waiting' | 'uploading' | 'parsing' | 'ready' | 'failed' | 'cancelled';

// UPLOAD_TASK_PHASES 相位枚举完备性守卫（防枚举裁剪漂移，测试消费）
export const UPLOAD_TASK_PHASES: readonly UploadTaskPhase[] = ['waiting', 'uploading', 'parsing', 'ready', 'failed', 'cancelled'] as const;

// UploadTask 全局任务单条
export interface UploadTask {
  // id 任务行标识（上传期 = 本地 uuid；complete 后补 taskId 解析任务 id）
  id: string;
  kbId: string;
  kbName: string;
  fileName: string;
  size: number;
  phase: UploadTaskPhase;
  // sent/total 上传字节进度（uploading 相位；parsing 相位由解析权重表接管）
  sent: number;
  total: number;
  // taskId 解析任务 id（complete 后经 listDocs 匹配 doc → taskProgress 对齐）
  taskId?: string;
  // docId 文档 id（complete 后解析/重试消费）
  docId?: string;
  // progress 解析期进度百分比（0-100，来自 kbTaskEventStore progress 权重）
  progress: number;
  error?: string;
}

// DOC_MATCH_RETRIES/POLL_MS complete 后 doc 行定位轮询参数（解析挂点建行是异步的）
const DOC_MATCH_RETRIES = 10;
const DOC_MATCH_POLL_MS = 300;

// UploadTasksState 全局任务队列 store（单例 kbUploadTasks，测试经工厂注入）
export class UploadTasksState {
  private tasks: UploadTask[] = [];
  private listeners = new Set<() => void>();
  private syncUnsub: (() => void) | null = null;
  // tracking 解析期监听中的 taskId 集合（防重复订阅）
  private tracking = new Set<string>();

  // snapshot 只读快照
  snapshot(): UploadTask[] { return this.tasks; }

  // subscribe React 订阅入口
  subscribe(l: () => void): () => void {
    this.listeners.add(l);
    return () => this.listeners.delete(l);
  }

  private emit(): void {
    this.tasks = [...this.tasks];
    this.listeners.forEach((l) => l());
  }

  private patch(id: string, p: Partial<UploadTask>): void {
    const t = this.tasks.find((x) => x.id === id);
    if (!t) return;
    Object.assign(t, p);
    this.emit();
  }

  // enqueue 入队并启动上传（逐文件独立协程；WeKnora enqueueUploads 同语义）
  enqueue(kbId: string, kbName: string, file: File, override?: DocParseOverrideLike): UploadTask {
    const task: UploadTask = {
      id: crypto.randomUUID(), kbId, kbName, fileName: file.name, size: file.size,
      phase: 'waiting', sent: 0, total: file.size, progress: 0,
    };
    this.tasks = [...this.tasks, task];
    this.emit();
    void this.run(task.id, kbId, kbName, file, override);
    return task;
  }

  // run 单任务执行链：waiting → uploading → parsing → ready/failed
  private async run(id: string, kbId: string, _kbName: string, file: File, override?: DocParseOverrideLike): Promise<void> {
    this.patch(id, { phase: 'uploading' });
    try {
      await uploadFile(kbId, file, {
        onProgress: (p) => this.patch(id, { sent: p.sent, total: p.total }),
      }, kbAdminApi, override);
    } catch (e) {
      this.patch(id, { phase: 'failed', error: e instanceof Error ? e.message : String(e) });
      return;
    }
    // complete 成功：定位解析任务（kb.file.upload_complete 不回传 task id——
    // 经 listDocs 按文件名+最新行匹配 doc，再 taskProgress 全量对齐拿 task 行）
    this.patch(id, { phase: 'parsing' });
    const docId = await this.resolveDocId(kbId, file.name);
    if (!docId) {
      // doc 行未定位：文件已入库（解析可能已开始）——保持 parsing 态由页面刷新兜底
      this.patch(id, { error: 'doc_not_matched' });
      return;
    }
    this.patch(id, { docId });
    const taskId = await this.resolveTaskId(kbId, docId);
    if (taskId) {
      this.patch(id, { taskId });
      this.trackTask(id, taskId);
    }
  }

  // resolveDocId 按文件名取该 KB 最新建行的 doc id（去重判据同 hash 拒单，重名行取最新）
  private async resolveDocId(kbId: string, fileName: string): Promise<string | undefined> {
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

  // resolveTaskId 从 kb.task.progress 找该 doc 的最新任务
  private async resolveTaskId(kbId: string, docId: string): Promise<string | undefined> {
    try {
      const tasks = await kbAdminApi.taskProgress({ task_ids: [], kb_id: kbId });
      const matched = tasks
        .filter((t) => t.doc_id === docId)
        .sort((a, b) => (b.created_at ?? 0) - (a.created_at ?? 0))[0];
      return matched?.id;
    } catch {
      return undefined;
    }
  }

  // trackTask 订阅 kbTaskEventStore：解析进度/终态映射 phase（parsing→ready/failed）
  private trackTask(rowId: string, taskId: string): void {
    if (this.tracking.has(taskId)) return;
    this.tracking.add(taskId);
    if (!this.syncUnsub) {
      this.syncUnsub = kbTaskEventStore.notifyOnChange(() => this.syncFromEvents());
    }
    this.applyTaskEvent(rowId, taskId, kbTaskEventStore.snapshotById(taskId));
  }

  // syncFromEvents 全量重算（kbTaskEventStore 变更回调；task 行可能尚未入事件流）
  private syncFromEvents(): void {
    for (const t of this.tasks) {
      if (t.phase !== 'parsing' || !t.taskId) continue;
      this.applyTaskEvent(t.id, t.taskId, kbTaskEventStore.snapshotById(t.taskId));
    }
  }

  // applyTaskEvent 单任务事件映射：processing → 进度权重；completed → ready；failed/cancelled → 终态
  private applyTaskEvent(rowId: string, taskId: string, task: KBTaskItem | undefined): void {
    if (!task) return;
    if (task.status === 'completed') {
      this.tracking.delete(taskId);
      this.patch(rowId, { phase: 'ready', progress: 100 });
      return;
    }
    if (task.status === 'failed') {
      this.tracking.delete(taskId);
      this.patch(rowId, { phase: 'failed', error: task.stage_desc || task.cancel_reason || undefined });
      return;
    }
    if (task.status === 'cancelled') {
      this.tracking.delete(taskId);
      this.patch(rowId, { phase: 'cancelled' });
      return;
    }
    // processing/pending：解析进度 = 权重百分比（环形进度展示）
    this.patch(rowId, { progress: Math.round(task.progress ?? 0) });
  }

  // retry 失败重试：上传期失败无法续传（分片已清理）→ 标记 waiting 重新入队需调用方
  // 重新 enqueue；解析期失败走 kb.doc.reparse（WeKnora row-action refresh 同语义）
  async retry(id: string): Promise<void> {
    const t = this.tasks.find((x) => x.id === id);
    if (!t || t.phase !== 'failed' || !t.docId) return;
    try {
      const task = await kbAdminApi.reparseDoc(t.docId);
      this.patch(id, { phase: 'parsing', taskId: task.id, progress: 0, error: undefined });
      this.trackTask(id, task.id);
    } catch (e) {
      this.patch(id, { error: e instanceof Error ? e.message : String(e) });
    }
  }

  // cancel 上传期取消分片；解析期取消任务（WeKnora row-action close 同语义）
  async cancel(id: string): Promise<void> {
    const t = this.tasks.find((x) => x.id === id);
    if (!t) return;
    if (t.phase === 'uploading' || t.phase === 'waiting') {
      // 上传分片清理由 uploadFlow cancelUpload 承担；此处仅标记（分帧循环未持句柄——
      // 简化裁剪：waiting 阶段可标 cancelled，uploading 中途取消靠失败自然收敛）
      this.patch(id, { phase: 'cancelled' });
      return;
    }
    if (t.phase === 'parsing' && t.taskId) {
      try { await kbAdminApi.cancelParse(t.taskId); } catch { /* 取消失败保留 parsing 态 */ }
    }
  }

  // dismiss 移除任务行（终态行清理）
  dismiss(id: string): void {
    this.tasks = this.tasks.filter((x) => x.id !== id);
    this.emit();
  }

  // clearFinished 清空全部终态行
  clearFinished(): void {
    this.tasks = this.tasks.filter((x) => x.phase === 'waiting' || x.phase === 'uploading' || x.phase === 'parsing');
    this.emit();
  }
}

// createUploadTasksState 工厂（测试注入）
export function createUploadTasksState(): UploadTasksState {
  return new UploadTasksState();
}

// kbUploadTasks 页面默认单例
export const kbUploadTasks = createUploadTasksState();
