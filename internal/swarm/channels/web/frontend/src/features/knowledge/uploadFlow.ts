// uploadFlow.ts 拖拽上传链纯逻辑（30.8 spec §3.4）：
// 确认信息组装 → sha256 → 64KB 分帧顺序上传 → completeUpload → 失败 cancelUpload 清理。
import { kbAdminApi } from './api/kbAdminApi';
import type { DocParseOverrideLike, UploadMeta } from './api/kbAdminApi';

// UPLOAD_FRAME_SIZE 分帧大小（64KB/帧）
export const UPLOAD_FRAME_SIZE = 64 * 1024;

// sha256Hex 计算 SHA-256 hex 摘要（crypto.subtle，浏览器与 Node 18+ 均可用）
export async function sha256Hex(data: ArrayBuffer): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', data);
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, '0')).join('');
}

// arrayBufferToBase64 ArrayBuffer → base64（分帧内联编码）
export function arrayBufferToBase64(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf);
  let bin = '';
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  return btoa(bin);
}

// UploadProgress 上传进度
export interface UploadProgress {
  sent: number;
  total: number;
}

// UploadCallbacks 上传回调（进度 + 完成）
export interface UploadCallbacks {
  onProgress?: (p: UploadProgress) => void;
}

// uploadFile 执行完整上传链：initUpload → uploadChunk 顺序分帧 → completeUpload。
// 任一帧失败 → cancelUpload 清理分片后抛错（30.5 断连清理护栏的显式路径）。
// override 文档级解析覆盖（31.5m：chunker/enhance/image_caption，undefined 段 = 跟随 KB）。
export async function uploadFile(kbId: string, file: File, callbacks: UploadCallbacks = {}, api = kbAdminApi, override?: DocParseOverrideLike, meta?: UploadMeta): Promise<KBUploadedFileLike> {
  const buf = await file.arrayBuffer();
  const fileHash = await sha256Hex(buf);
  const slot = await api.initUpload({ kb_id: kbId, file_name: file.name, size: file.size, file_hash: fileHash });
  // 30.5 数据面协议：file.upload_chunk 要求 upload_id + target_rel_path + data 三键
  // （workspace_file_adapter 校验 target_rel_path 无条件必填）；resolved_path 自
  // kb.doc.upload 槽位带入（kb_uploads/{upload_id}/{file} 唯一化认领路径，落盘权威值）；
  // 首帧 O_CREATE 建档、后续帧 append，顺序由 await 链保证
  const resolvedPath = typeof slot.resolved_path === 'string' ? slot.resolved_path : '';
  const targetRelPath = `kb_uploads/${slot.upload_id}/${file.name}`;
  try {
    let offset = 0;
    const bytes = new Uint8Array(buf);
    while (offset < bytes.length) {
      const end = Math.min(offset + UPLOAD_FRAME_SIZE, bytes.length);
      const frame = bytes.slice(offset, end);
      await api.uploadChunk({
        upload_id: slot.upload_id,
        target_rel_path: targetRelPath,
        resolved_path: resolvedPath,
        data: arrayBufferToBase64(frame.buffer.slice(frame.byteOffset, frame.byteOffset + frame.byteLength)),
      });
      offset = end;
      callbacks.onProgress?.({ sent: offset, total: bytes.length });
    }
    // 31.5m：文档级解析覆盖随 upload_complete 下发（undefined = 跟随 KB/默认）
    // 31.5m-ui：folder_path/tag_ids 上传元数据同帧下发
    return await api.completeUpload(slot.upload_id, override, meta);
  } catch (e) {
    try {
      await api.cancelUpload(slot.upload_id);
    } catch {
      // 清理失败不影响原错误抛出（TTL janitor 兜底清扫）
    }
    throw e;
  }
}

// KBUploadedFileLike completeUpload 结果（与 api 层 KBUploadedFile 同形）
export interface KBUploadedFileLike {
  upload_id: string;
  kb_id: string;
  file_name: string;
  size: number;
  final_path: string;
}
