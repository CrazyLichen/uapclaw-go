// chunkListPanel.test.tsx ChunkListPanel 渲染测试（30.9a：手动生成问题按钮）
// 边界替身仅限模块边界（kbAdminApi），PdfPreview/docDownload 打薄。
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { ChunkListPanel } from '../../src/features/knowledge/ChunkListPanel';
import type { KBChunkItem } from '../../src/features/knowledge/api/kbAdminApi';

afterEach(cleanup);

function makeChunk(over: Partial<KBChunkItem> = {}): KBChunkItem {
  return {
    id: 'c1', doc_id: 'd1', kb_id: 'k1', chunk_type: 'text', enabled: true, revision: 1,
    content_hash: '', locators_json: '[]', questions_json: '[]', text: '正文', ...over,
  } as KBChunkItem;
}

vi.mock('../../src/features/knowledge/api/kbAdminApi', () => ({
  kbAdminApi: {
    listChunks: vi.fn(async () => ({ chunks: [makeChunk()], total: 1 })),
    listQuestions: vi.fn(async () => []),
    generateQuestions: vi.fn(async () => makeChunk({ revision: 2 })),
    getChunk: vi.fn(async () => makeChunk()),
    updateChunk: vi.fn(async () => makeChunk()),
    toggleChunk: vi.fn(async () => makeChunk()),
    deleteChunk: vi.fn(async () => undefined),
    listRevisions: vi.fn(async () => []),
    revertChunk: vi.fn(async () => makeChunk()),
    getDoc: vi.fn(async () => ({ id: 'd1', final_path: '/x' })),
  },
}));
vi.mock('../../src/features/knowledge/docDownload', () => ({
  getDocBlobUrl: vi.fn(async () => 'blob:x'),
  revokeDocBlobUrl: vi.fn(),
}));

describe('ChunkListPanel 手动生成问题', () => {
  it('生成问题按钮：调用 generateQuestions 后刷新问题列表展示', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    vi.mocked(kbAdminApi.listQuestions)
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([{ question: 'Q1' }]);
    render(<ChunkListPanel kbId="k1" docId="d1" />);
    fireEvent.click(await screen.findByTestId('chunk-item-c1'));
    // 打开弹层后编辑条出现，问题区初始为空
    await waitFor(() => expect(screen.getByTestId('chunk-questions')).toBeInTheDocument());
    fireEvent.click(screen.getByTestId('chunk-generate-questions'));
    await waitFor(() => expect(screen.getByTestId('chunk-questions')).toHaveTextContent('Q1'));
    expect(kbAdminApi.generateQuestions).toHaveBeenCalledWith('c1');
    expect(kbAdminApi.listQuestions).toHaveBeenCalledTimes(2);
  });

  it('生成问题失败时错误展示且不丢既有问题列表', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    vi.mocked(kbAdminApi.listQuestions)
      .mockResolvedValueOnce([{ question: '已有问题' }])
      .mockResolvedValueOnce([{ question: '已有问题' }]);
    vi.mocked(kbAdminApi.generateQuestions).mockRejectedValueOnce(new Error('qgen fail'));
    render(<ChunkListPanel kbId="k1" docId="d1" />);
    fireEvent.click(await screen.findByTestId('chunk-item-c1'));
    await waitFor(() => expect(screen.getByTestId('chunk-questions')).toHaveTextContent('已有问题'));
    fireEvent.click(screen.getByTestId('chunk-generate-questions'));
    await waitFor(() => expect(screen.getByTestId('chunk-list-error')).toHaveTextContent('qgen fail'));
    expect(screen.getByTestId('chunk-questions')).toHaveTextContent('已有问题');
  });
});
