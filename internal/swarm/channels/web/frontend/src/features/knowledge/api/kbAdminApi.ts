// kbAdminApi.ts kb_admin 域 WS 方法族封装（全走 webClient.request 通用通道）。
// client 参数默认取真实 webClient，测试注入替身（仅边界替身：webClient 是 WS 协议边界）。
import { webClient } from '../../../services/webClient';
import type { KBListItem } from '../knowledgePresentation';

// WSClientShape webClient.request 的最小结构（注入面）
interface WSClientShape {
  request<T = unknown>(method: string, params?: Record<string, unknown>): Promise<T>;
}

// CreateKBParams kb.kb.create 入参（对齐 handle_kb.go create 分支字段）
export interface CreateKBParams {
  id: string;
  name: string;
  kbType: 'document' | 'graph';
  configJson: string;
  folderPath: string;
}

// CreateKBAdminApi 构造 kb_admin API（测试可注入 fake client）
export function createKBAdminApi(client: WSClientShape = webClient) {
  return {
    // listKBs kb.kb.list → KB 数组
    async listKBs(): Promise<KBListItem[]> {
      const res = await client.request<{ kbs: KBListItem[] }>('kb.kb.list');
      return res.kbs ?? [];
    },
    // getStatistics kb.kb.statistics → 逐 KB 计数
    async getStatistics(): Promise<{ kb_id: string; doc_count: number; chunk_count: number }[]> {
      const res = await client.request<{ statistics: { kb_id: string; doc_count: number; chunk_count: number }[] }>('kb.kb.statistics');
      return res.statistics ?? [];
    },
    // createKB kb.kb.create → 新建 KB
    async createKB(p: CreateKBParams): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.create', {
        id: p.id, name: p.name, type: p.kbType, config_json: p.configJson, folder_path: p.folderPath,
      });
      return res.kb;
    },
    // pinKB kb.kb.pin → 置顶翻转
    async pinKB(id: string, pinned: boolean): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.pin', { id, pinned });
      return res.kb;
    },
    // getKB kb.kb.get → 单库详情（详情占位页标题消费）
    async getKB(id: string): Promise<KBListItem> {
      const res = await client.request<{ kb: KBListItem }>('kb.kb.get', { id });
      return res.kb;
    },
    // previewChunks kb.chunker.preview → 无状态试切（向导第②步 debounce 消费）
    async previewChunks(text: string, chunker: { type: string; chunk_size: number; chunk_overlap: number }): Promise<{ id: string; text: string }[]> {
      const res = await client.request<{ chunks: { id: string; text: string }[] }>('kb.chunker.preview', {
        text,
        chunker_type: chunker.type,
        chunk_size: chunker.chunk_size,
        chunk_overlap: chunker.chunk_overlap,
      });
      return res.chunks ?? [];
    },
  };
}

// kbAdminApi 页面默认单例
export const kbAdminApi = createKBAdminApi();
