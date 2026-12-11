// chunkListPanel.test.tsx ChunkListPanel 渲染测试（31.5d：WeKnora 卡片列表形态——
// 卡片内问题面板展开 + 手动生成问题；卡片头「片段 N」/停用灰显回归）。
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

describe('ChunkListPanel WeKnora 卡片形态', () => {
  it('卡片头渲染片段序号/字数/类型中文标签，正文全量展示', async () => {
    render(<ChunkListPanel kbId="k1" docId="d1" />);
    // setup.ts 的 i18n mock 以 key?n=v 透传插值参数，片段序号/字数按此断言；
    // 类型中文标签走本地 tChunkTypeLabel（非 i18n），按渲染值断言
    expect(await screen.findByTestId('chunk-index-c1')).toHaveTextContent('knowledge.chunkSegment?n=1');
    expect(screen.getByTestId('chunk-list')).toHaveTextContent('knowledge.chunkWordCount?n=2');
    expect(screen.getByTestId('chunk-text-c1')).toHaveTextContent('正文');
    expect(screen.getByTestId('chunk-list')).toHaveTextContent('文本');
  });

  it('生成问题面板：展开后调用 generateQuestions 刷新问题列表', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    vi.mocked(kbAdminApi.listQuestions)
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([{ question: 'Q1' }]);
    render(<ChunkListPanel kbId="k1" docId="d1" />);
    fireEvent.click(await screen.findByTestId('chunk-questions-c1'));
    await waitFor(() => expect(screen.getByTestId('chunk-questions-panel-c1')).toBeInTheDocument());
    fireEvent.click(screen.getByTestId('chunk-generate-questions-c1'));
    await waitFor(() => expect(screen.getByTestId('chunk-questions-panel-c1')).toHaveTextContent('Q1'));
    expect(kbAdminApi.generateQuestions).toHaveBeenCalledWith('c1');
    expect(kbAdminApi.listQuestions).toHaveBeenCalledTimes(2);
  });

  it('生成问题失败时错误展示且不丢既有问题列表', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    vi.mocked(kbAdminApi.listQuestions).mockResolvedValue([{ question: '已有问题' }]);
    vi.mocked(kbAdminApi.generateQuestions).mockRejectedValueOnce(new Error('qgen fail'));
    render(<ChunkListPanel kbId="k1" docId="d1" />);
    fireEvent.click(await screen.findByTestId('chunk-questions-c1'));
    await waitFor(() => expect(screen.getByTestId('chunk-questions-panel-c1')).toHaveTextContent('已有问题'));
    fireEvent.click(screen.getByTestId('chunk-generate-questions-c1'));
    await waitFor(() => expect(screen.getByTestId('chunk-list-error')).toHaveTextContent('qgen fail'));
    expect(screen.getByTestId('chunk-questions-panel-c1')).toHaveTextContent('已有问题');
  });

  it('停用分块整卡灰显 + 启停按钮翻转 enabled', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    vi.mocked(kbAdminApi.listChunks).mockResolvedValue({ chunks: [makeChunk({ enabled: false })], total: 1 });
    render(<ChunkListPanel kbId="k1" docId="d1" />);
    const card = await screen.findByTestId('chunk-item-c1');
    expect(card.className).toContain('kb-chunk-card--disabled');
    fireEvent.click(screen.getByTestId('chunk-toggle-c1'));
    await waitFor(() => expect(kbAdminApi.toggleChunk).toHaveBeenCalledWith('k1', 'c1', true, 1));
  });

  it('行内编辑：保存走乐观锁 updateChunk', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    render(<ChunkListPanel kbId="k1" docId="d1" />);
    fireEvent.click(await screen.findByTestId('chunk-edit-c1'));
    fireEvent.change(screen.getByTestId('chunk-edit-text-c1'), { target: { value: '改后正文' } });
    fireEvent.click(screen.getByTestId('chunk-edit-save-c1'));
    await waitFor(() => expect(kbAdminApi.updateChunk).toHaveBeenCalledWith(
      expect.objectContaining({ chunk_id: 'c1', text: '改后正文', revision: 1 }),
    ));
  });

  it('sealed（历史工单库）隐藏编辑/启停/删除/生成问题按钮，问题面板查看保留（2026-12-11 用户拍板）', async () => {
    render(<ChunkListPanel kbId="k1" docId="d1" sealed />);
    await waitFor(() => expect(screen.getByTestId('chunk-questions-c1')).toBeInTheDocument());
    expect(screen.queryByTestId('chunk-edit-c1')).toBeNull();
    expect(screen.queryByTestId('chunk-toggle-c1')).toBeNull();
    expect(screen.queryByTestId('chunk-delete-c1')).toBeNull();
    // 问题面板可展开（只读查看），但手动生成按钮隐藏
    fireEvent.click(screen.getByTestId('chunk-questions-c1'));
    await waitFor(() => expect(screen.getByTestId('chunk-questions-panel-c1')).toBeInTheDocument());
    expect(screen.queryByTestId('chunk-generate-questions-c1')).toBeNull();
    expect(screen.getByTestId('chunk-locate-c1')).toBeInTheDocument();
  });

  it('步骤徽标：steps_json 命中的键渲染 ✓（未标记的步骤不展示，2026-12-11 拍板只标成功）', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    vi.mocked(kbAdminApi.listChunks).mockResolvedValue({
      chunks: [makeChunk({ steps_json: '["embed","gq"]' })],
      total: 1,
    });
    render(<ChunkListPanel kbId="k1" docId="d1" />);
    await waitFor(() => expect(screen.getByTestId('chunk-steps-c1')).toBeInTheDocument());
    expect(screen.getByTestId('chunk-step-embed-c1')).toHaveTextContent('chunkStepEmbed');
    expect(screen.getByTestId('chunk-step-gq-c1')).toHaveTextContent('chunkStepGq');
    expect(screen.queryByTestId('chunk-step-triple-c1')).toBeNull();
  });
});
