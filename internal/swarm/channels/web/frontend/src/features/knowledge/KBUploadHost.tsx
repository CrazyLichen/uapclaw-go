// KBUploadHost 全局上传宿主（31.5m 对齐 WeKnora views/platform/index.vue 全局
// 拖拽捕获 + components/upload-mask.vue 遮罩 + KbUploadSourceDropdown 入口语义）：
// document capture 层监听 dragenter/over/leave/drop（dragCounter 计数防子元素误触，
// dataTransfer.types 含 Files 才算 OS 文件拖拽）；拖入显示全屏遮罩（大 SVG 插图 +
// 格式说明），drop 后递归收集文件（webkitGetAsEntry 目录 DFS）→ 选目标库 → 打开
// 上传确认弹窗（复用 DocUploadFlow initialFiles）。KB 未建时提示先创建。
import { useCallback, useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import { kbAdminApi } from './api/kbAdminApi';
import type { KBListItem } from './knowledgePresentation';
import { DocUploadFlow } from './DocUploadFlow';

// isFileDrag 该拖拽事件是否携带 OS 文件（WeKnora isFileDrag 同判定）
function isFileDrag(e: DragEvent): boolean {
  return Array.from(e.dataTransfer?.types ?? []).includes('Files');
}

// DroppedEntry DataTransferItem.webkitGetAsEntry 的最小结构（目录 DFS 替身面）
interface DroppedEntry {
  isFile: boolean;
  isDirectory: boolean;
  file: (cb: (f: File) => void, errCb?: (e: unknown) => void) => void;
  createReader: () => { readEntries: (cb: (entries: DroppedEntry[]) => void, errCb?: (e: unknown) => void) => void };
  fullPath?: string;
}

// collectFiles 递归收集拖入文件（WeKnora collectDroppedFiles 同语义：entry API
// 目录 DFS 保留相对路径信息；entry 不可用回退 dataTransfer.files 平铺）
async function collectFiles(items: DataTransferItemList): Promise<File[]> {
  const out: File[] = [];
  const entries: DroppedEntry[] = [];
  let plain: File[] | null = null;
  for (const item of Array.from(items)) {
    const entry = (item as DataTransferItem & { webkitGetAsEntry?: () => DroppedEntry | null }).webkitGetAsEntry?.() as DroppedEntry | null | undefined;
    if (entry) entries.push(entry);
  }
  if (entries.length === 0) {
    // 回退：entry API 不可用（如 Firefox 旧版）直接取 files 平铺
    return [];
  }
  const readDir = (entry: DroppedEntry): Promise<DroppedEntry[]> =>
    new Promise((resolve) => {
      const reader = entry.createReader();
      const acc: DroppedEntry[] = [];
      const readBatch = () => {
        reader.readEntries((batch) => {
          if (batch.length === 0) { resolve(acc); return; }
          acc.push(...batch);
          readBatch(); // readEntries 单批最多 100 条，循环读到空
        }, () => resolve(acc));
      };
      readBatch();
    });
  const asFile = (entry: DroppedEntry): Promise<File | null> =>
    new Promise((resolve) => entry.file((f) => resolve(f), () => resolve(null)));
  const walk = async (entry: DroppedEntry): Promise<void> => {
    if (entry.isFile) {
      const f = await asFile(entry);
      if (f) out.push(f);
      return;
    }
    if (entry.isDirectory) {
      // 跳过隐藏目录（WeKnora 同语义）
      const name = entry.fullPath?.split('/').pop() ?? '';
      if (name.startsWith('.')) return;
      for (const child of await readDir(entry)) await walk(child);
    }
  };
  for (const e of entries) await walk(e);
  void plain;
  return out;
}

// KBUploadHostProps 宿主入参
interface KBUploadHostProps {
  // initialFiles 外部注入的初始文件（入口下拉等通道；全局拖拽不经过此 prop）
  initialFiles?: File[];
}

// KBUploadHost 全局挂载点（App.tsx App 根内渲染一次）
export function KBUploadHost({ initialFiles }: KBUploadHostProps) {
  const { t } = useTranslation();
  const [maskVisible, setMaskVisible] = useState(false);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [kbs, setKbs] = useState<KBListItem[] | null>(null);
  const [pendingFiles, setPendingFiles] = useState<File[]>([]);
  // uploadKBId 选定目标库后打开上传弹窗（null=关闭）
  const [uploadKB, setUploadKB] = useState<{ id: string; name: string; files: File[] } | null>(null);
  const dragCounter = useRef(0);

  // 全局拖拽捕获（capture 阶段；mask 只拦 OS 文件拖拽）
  useEffect(() => {
    const onEnter = (e: DragEvent) => {
      if (!isFileDrag(e)) return;
      dragCounter.current++;
      e.preventDefault();
      setMaskVisible(true);
    };
    const onOver = (e: DragEvent) => {
      if (!isFileDrag(e)) return;
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
    };
    const onLeave = (e: DragEvent) => {
      if (!isFileDrag(e)) return;
      dragCounter.current = Math.max(0, dragCounter.current - 1);
      if (dragCounter.current === 0) setMaskVisible(false);
      void e;
    };
    const onDrop = (e: DragEvent) => {
      if (!isFileDrag(e)) return;
      e.preventDefault();
      dragCounter.current = 0;
      setMaskVisible(false);
      void collectFiles(e.dataTransfer?.items ?? new DataTransferItemList()).then((files) => {
        const list = files.length > 0 ? files : Array.from(e.dataTransfer?.files ?? []);
        if (list.length === 0) return;
        setPendingFiles(list);
        setPickerOpen(true);
        void kbAdminApi.listKBs().then(setKbs).catch(() => setKbs([]));
      });
    };
    document.addEventListener('dragenter', onEnter, true);
    document.addEventListener('dragover', onOver, true);
    document.addEventListener('dragleave', onLeave, true);
    document.addEventListener('drop', onDrop, true);
    return () => {
      document.removeEventListener('dragenter', onEnter, true);
      document.removeEventListener('dragover', onOver, true);
      document.removeEventListener('dragleave', onLeave, true);
      document.removeEventListener('drop', onDrop, true);
    };
  }, []);

  // 外部注入初始文件（入口下拉通道）：有则直接进选库/上传
  const consumedInitial = useRef(false);
  useEffect(() => {
    if (consumedInitial.current || !initialFiles || initialFiles.length === 0) return;
    consumedInitial.current = true;
    setPendingFiles(initialFiles);
    setPickerOpen(true);
    void kbAdminApi.listKBs().then(setKbs).catch(() => setKbs([]));
  }, [initialFiles]);

  const chooseKB = useCallback((kb: KBListItem) => {
    setPickerOpen(false);
    setUploadKB({ id: kb.id, name: kb.name, files: pendingFiles });
    setPendingFiles([]);
  }, [pendingFiles]);

  return (
    <>
      {/* 全屏拖拽遮罩（WeKnora upload-mask 同构：大插图 + 拖入上传 + 格式说明） */}
      {maskVisible && (
        <div className="fixed inset-0 z-50 flex flex-col items-center justify-center gap-3 bg-black/40 pointer-events-none" data-testid="kb-upload-mask">
          <svg width="120" height="120" viewBox="0 0 120 120" fill="none" aria-hidden="true">
            <rect x="18" y="30" width="84" height="60" rx="8" fill="white" fillOpacity="0.9" />
            <path d="M60 78V46M60 46l-12 12M60 46l12 12" stroke="var(--color-action-primary, #2563eb)" strokeWidth="6" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
          <span className="text-2xl font-bold text-white">{t('knowledge.uploadMaskTitle', { defaultValue: '拖入上传' })}</span>
          <span className="w-56 text-center text-xs text-white/80">
            {t('knowledge.uploadMaskFormats', { defaultValue: '支持 PDF / Word / PPT / Excel / Markdown / 图片 等格式，拖入文件夹可整目录导入' })}
          </span>
        </div>
      )}

      {/* 选目标库弹层（拖入文件落库选择；列表页无固定目标语义） */}
      {pickerOpen && createPortal(
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/40" role="dialog" aria-modal="true" data-testid="kb-upload-picker" onMouseDown={(e) => { if (e.target === e.currentTarget) setPickerOpen(false); }}>
          <div className="flex max-h-[60vh] w-80 flex-col rounded-lg border bg-white p-3 shadow-lg dark:bg-gray-900">
            <span className="mb-2 text-sm font-medium">{t('knowledge.uploadPickKB', { defaultValue: '选择上传目标知识库' })}</span>
            <div className="flex min-h-0 flex-1 flex-col gap-1 overflow-y-auto">
              {(kbs ?? []).map((kb) => (
                <button key={kb.id} type="button" className="flex items-center justify-between rounded border px-2.5 py-1.5 text-left text-sm hover:bg-secondary" data-testid={`kb-upload-picker-${kb.id}`} onClick={() => chooseKB(kb)}>
                  <span className="truncate">{kb.name}</span>
                  <span className="text-xs text-text-secondary">{kb.type === 'graph' ? t('knowledge.typeGraph') : t('knowledge.typeDocument')}</span>
                </button>
              ))}
              {kbs !== null && kbs.length === 0 && (
                <span className="py-6 text-center text-xs text-text-secondary">{t('knowledge.uploadNoKB', { defaultValue: '暂无知识库，请先创建' })}</span>
              )}
            </div>
          </div>
        </div>,
        document.body,
      )}

      {/* 上传确认弹窗（复用 DocUploadFlow；关闭即清上下文） */}
      {uploadKB && (
        <DocUploadFlow
          key={`${uploadKB.id}-${uploadKB.files.map((f) => f.name).join('|')}`}
          kbId={uploadKB.id}
          kbName={uploadKB.name}
          initialFiles={uploadKB.files}
          onUploaded={() => setUploadKB(null)}
          onClose={() => setUploadKB(null)}
        />
      )}
    </>
  );
}
