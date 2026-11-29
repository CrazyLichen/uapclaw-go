// docDownload.ts kb.doc.download 反向分帧聚合（30.8 spec §4.1）：
// 循环拉取 data_base64 帧（offset += limit）直到 eof → 拼接 ArrayBuffer → Blob。
// 单帧失败重拉整段（下载中断前端重拉，方案 §7 WS 中断护栏）。
import { kbAdminApi } from './api/kbAdminApi';

// DOWNLOAD_FRAME_LIMIT 单帧请求字节数
export const DOWNLOAD_FRAME_LIMIT = 256 * 1024;

// DOWNLOAD_MAX_RETRIES 整段重拉上限
const DOWNLOAD_MAX_RETRIES = 2;

// downloadDocBlob 聚合下载为 Blob（retries 次整段重拉）
export async function downloadDocBlob(path: string, api = kbAdminApi, retries = DOWNLOAD_MAX_RETRIES): Promise<Blob> {
  const parts: Uint8Array[] = [];
  let offset = 0;
  try {
    for (;;) {
      const frame = await api.downloadChunk({ path, offset, limit: DOWNLOAD_FRAME_LIMIT });
      const bin = atob(frame.data_base64);
      const bytes = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      parts.push(bytes);
      offset += bin.length;
      if (frame.eof) break;
    }
  } catch (e) {
    if (retries > 0) {
      parts.length = 0;
      return downloadDocBlob(path, api, retries - 1);
    }
    throw e;
  }
  return new Blob(parts as BlobPart[], { type: 'application/octet-stream' });
}

// blobUrlCache 文档详情页会话级 blob URL 缓存（path → URL）
const blobUrlCache = new Map<string, string>();

// getDocBlobUrl 取（或拉取并缓存）文档 blob URL；调用方负责 revokeDocBlobUrl
export async function getDocBlobUrl(path: string): Promise<string> {
  const cached = blobUrlCache.get(path);
  if (cached) return cached;
  const blob = await downloadDocBlob(path);
  const url = URL.createObjectURL(blob);
  blobUrlCache.set(path, url);
  return url;
}

// revokeDocBlobUrl 释放缓存（页面卸载/重解析后调用）
export function revokeDocBlobUrl(path: string): void {
  const url = blobUrlCache.get(path);
  if (url) {
    URL.revokeObjectURL(url);
    blobUrlCache.delete(path);
  }
}
