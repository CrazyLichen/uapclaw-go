// taskEventStore.ts kb.task.event 全局任务事件 store（30.8 spec §3.2）。
// webClient 层注册 'kb.task.event' 监听（gateway 拦截分支转出的专用 event 帧），
// 按 task_id upsert；断线重连由页面层调 alignByProgress(kb.task.progress 结果) 兜底。
import { webClient } from '../../services/webClient';
import type { KBTaskItem } from './api/kbAdminApi';

// KBParsedTaskEvent TaskEvent（kbadmin progress.go json tag 对齐）
export interface KBParsedTaskEvent {
  task_id: string;
  doc_id: string;
  kb_id: string;
  stage: string;
  phase: string;
  status?: string;
  error?: string;
  timestamp: number;
}

// STAGE_START_PROGRESS started(stage) 相位到达时的进度基线（31.5b 反馈②：
// 后端进度只在阶段 finished 推进，parsing 长阶段期间恒 0% 不可感知；
// 前端按"上一阶段 finished = 本阶段 started"推导阶段起点权重，纯展示推导不改后端。
// 权重表对齐 kbadmin/progress.go stageProgressWeights）
const STAGE_START_PROGRESS: Record<string, number> = {
  parsing: 0,
  chunking: 25,
  embedding: 50,
  triple: 75,
  extracting: 90,
};

// EventClientShape webClient.on 的最小结构（注入面：仅 WS 协议边界替身）
// handler 收到完整 WsEvent（payload 挂 event.payload），对齐 TypedEventHandler 签名
export interface EventClientShape {
  on(event: string, handler: (event: { payload: Record<string, unknown> }) => void): () => void;
}

type Listener = () => void;

// KBTaskEventStore 任务事件 store（全局单例 kbTaskEventStore，测试经工厂注入 fake client）
export class KBTaskEventStore {
  private tasks = new Map<string, KBTaskItem>();
  private listeners = new Set<Listener>();
  private unsub: (() => void) | null = null;

  // attach 注册 kb.task.event 监听（幂等）
  attach(client: EventClientShape = webClient): void {
    if (this.unsub) return;
    this.unsub = client.on('kb.task.event', (event) => {
      const e = event.payload?.kb_task_event as KBParsedTaskEvent | undefined;
      if (!e || typeof e.task_id !== 'string' || !e.task_id) return;
      this.applyEvent(e);
    });
  }

  // applyEvent 按 task_id upsert：phase=status 终态写 status；stage 变化累进 stages_json
  applyEvent(e: KBParsedTaskEvent): void {
    const cur = this.tasks.get(e.task_id) ?? {
      id: e.task_id, doc_id: e.doc_id, kb_id: e.kb_id,
      status: 'pending', progress: 0, stage_desc: '', cancel_reason: '', created_at: e.timestamp,
    };
    if (e.phase === 'status' && e.status) {
      cur.status = e.status;
    } else if (e.phase === 'started' && STAGE_START_PROGRESS[e.stage] !== undefined) {
      // started(stage)：进度推到本阶段起点权重 + stage_desc 实时显示当前阶段
      // （后端快照只在阶段 finished 推进——31.5b 反馈②：长阶段期间前端自推导展示）
      if (STAGE_START_PROGRESS[e.stage] > cur.progress) {
        cur.progress = STAGE_START_PROGRESS[e.stage];
      }
      cur.stage_desc = e.stage;
      cur.status = 'processing';
    } else if (e.phase === 'finished') {
      cur.stage_desc = e.stage;
    }
    let stages: Record<string, { started_at: number; error: string }> = {};
    try {
      stages = cur.stages_json ? JSON.parse(cur.stages_json) : {};
    } catch {
      stages = {};
    }
    // 同阶段二次事件（如 error 相位）保留首次 started_at，仅更新 error
    stages[e.stage] = { started_at: stages[e.stage]?.started_at ?? e.timestamp, error: e.error ?? '' };
    cur.stages_json = JSON.stringify(stages);
    this.tasks.set(e.task_id, cur);
    this.listeners.forEach((l) => l());
  }

  // alignByProgress 断线重连兜底：kb.task.progress 全量覆盖
  alignByProgress(tasks: KBTaskItem[]): void {
    this.tasks = new Map(tasks.map((t) => [t.id, t]));
    this.listeners.forEach((l) => l());
  }

  // getTasksForKB 按 kb_id 过滤快照
  getTasksForKB(kbId: string): KBTaskItem[] {
    return [...this.tasks.values()].filter((t) => t.kb_id === kbId);
  }

  // snapshotById 单任务快照（31.5m：全局上传任务面板消费；不存在返回 undefined）
  snapshotById(taskId: string): KBTaskItem | undefined {
    return this.tasks.get(taskId);
  }

  // notifyOnChange 注册变更监听（React useEffect 订阅入口）
  notifyOnChange(l: Listener): () => void {
    this.listeners.add(l);
    return () => this.listeners.delete(l);
  }
}

// createKBTaskEventStore 工厂（测试注入 fake client；生产用单例 kbTaskEventStore）
export function createKBTaskEventStore(): KBTaskEventStore {
  return new KBTaskEventStore();
}

// kbTaskEventStore 页面默认单例（模块加载即挂真实 webClient）
export const kbTaskEventStore = createKBTaskEventStore();
kbTaskEventStore.attach();
