// searchTestPanel.test.tsx SearchTestPanel 渲染测试（参数组装/来源徽标/命中→chunk 弹层）
import { afterEach, describe, expect, it, vi, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

vi.mock('../../src/features/knowledge/api/kbAdminApi', () => ({
  kbAdminApi: {
    searchTest: vi.fn(),
    getChunk: vi.fn(),
    getDoc: vi.fn(),
  },
}));
vi.mock('../../src/features/knowledge/docDownload', () => ({
  getDocBlobUrl: vi.fn(async () => 'blob:x'),
  revokeDocBlobUrl: vi.fn(),
}));

import { SearchTestPanel } from '../../src/features/knowledge/SearchTestPanel';
import { kbAdminApi } from '../../src/features/knowledge/api/kbAdminApi';

const mocked = vi.mocked(kbAdminApi, true);
afterEach(() => { cleanup(); vi.clearAllMocks(); });

describe('SearchTestPanel 渲染与交互', () => {
  it('检索参数组装（topK 默认 30；三态开关显式拨动才下发；rerank_enabled 显式关闭）', async () => {
    mocked.searchTest.mockResolvedValue({ hits: [] });
    render(<SearchTestPanel kbId="k1" />);
    const user = userEvent.setup();
    await user.type(screen.getByTestId('search-query'), '你好');
    await user.type(screen.getByTestId('search-threshold'), '0.5');
    // 2026-12-05 spec §2.1：三态 select——default 不下发，显式拨动才传值
    await user.selectOptions(screen.getByTestId('search-ugq'), 'on');
    await user.selectOptions(screen.getByTestId('search-rerank-toggle'), 'off');
    await user.click(screen.getByTestId('search-run'));
    await waitFor(() => expect(mocked.searchTest).toHaveBeenCalledTimes(1));
    expect(mocked.searchTest).toHaveBeenCalledWith({
      kb_id: 'k1', query: '你好', top_k: 30,
      score_threshold: 0.5, use_generated_questions: true,
      rerank_enabled: false, with_answer: true,
    });
    // 跟随默认态：两开关均不下发
    cleanup();
    vi.clearAllMocks();
    mocked.searchTest.mockResolvedValue({ hits: [] });
    render(<SearchTestPanel kbId="k1" />);
    await user.type(screen.getByTestId('search-query'), 'q');
    await user.click(screen.getByTestId('search-run'));
    await waitFor(() => expect(mocked.searchTest).toHaveBeenCalledTimes(1));
    expect(mocked.searchTest).toHaveBeenCalledWith({
      kb_id: 'k1', query: 'q', top_k: 30,
      score_threshold: undefined, use_generated_questions: undefined,
      rerank_enabled: undefined, with_answer: true,
    });
  });

  it('空 query 不触发检索', async () => {
    render(<SearchTestPanel kbId="k1" />);
    await userEvent.setup().click(screen.getByTestId('search-run'));
    expect(mocked.searchTest).not.toHaveBeenCalled();
  });

  it('命中渲染相似度与召回来源徽标；未知 source 不渲染徽标', async () => {
    mocked.searchTest.mockResolvedValue({ hits: [
      { chunk_id: 'c1', doc_id: 'd1', text: '命中一', score: 0.9123, source: 'vector' },
      { chunk_id: 'c2', doc_id: 'd1', text: '命中二', score: 0.5, source: 'unknown_src' },
    ] } as never);
    render(<SearchTestPanel kbId="k1" />);
    await userEvent.setup().type(screen.getByTestId('search-query'), 'q');
    await userEvent.setup().click(screen.getByTestId('search-run'));
    await waitFor(() => expect(screen.getByTestId('search-hit-0')).toBeInTheDocument());
    // 2026-12-05 spec §2.2：摘要行对齐 WeKnora（「query」匹配 N 条）
    expect(screen.getByTestId('search-results-header')).toHaveTextContent('q');
    expect(screen.getByTestId('search-hit-source-0')).toBeInTheDocument();
    expect(screen.queryByTestId('search-hit-source-1')).toBeNull();
    expect(screen.getByText('命中一')).toBeInTheDocument();
  });

  it('空结果渲染 empty 文案（附诊断提示）', async () => {
    mocked.searchTest.mockResolvedValue({ hits: [] });
    render(<SearchTestPanel kbId="k1" />);
    await userEvent.setup().type(screen.getByTestId('search-query'), 'q');
    await userEvent.setup().click(screen.getByTestId('search-run'));
    await waitFor(() => expect(screen.getByTestId('search-empty')).toBeInTheDocument());
  });

  it('点击命中 → getDoc/blob → DocLocateView；查看器片段详情 → ChunkDetailModal；检索失败展示错误', async () => {
    mocked.searchTest.mockResolvedValue({ hits: [
      { chunk_id: 'c1', doc_id: 'd1', text: '命中一', score: 0.9, source: 'vector' },
    ] } as never);
    mocked.getDoc.mockResolvedValue({ id: 'd1', file_name: '样例.pdf', final_path: '/x/样例.pdf' } as never);
    mocked.getChunk.mockResolvedValue({
      id: 'c1', doc_id: 'd1', kb_id: 'k1', text: '正文X', chunk_type: 'text', revision: 1, enabled: true,
    } as never);
    render(<SearchTestPanel kbId="k1" />);
    await userEvent.setup().type(screen.getByTestId('search-query'), 'q');
    await userEvent.setup().click(screen.getByTestId('search-run'));
    await waitFor(() => expect(screen.getByTestId('search-hit-0')).toBeInTheDocument());
    fireEvent.click(screen.getByTestId('search-hit-0'));
    // 31.5f 方案A：命中直达原文定位查看器（pdf → PdfPreview 壳）
    await waitFor(() => expect(screen.getByTestId('pdf-preview')).toBeInTheDocument());
    // 查看器头部「片段详情」→ ChunkDetailModal
    fireEvent.click(screen.getByTestId('pdf-close'));
    await waitFor(() => expect(screen.queryByTestId('pdf-preview')).toBeNull());
    // 31.5f：DocLocateView 统一入口（详情经查看器头部按钮）——这里直接验证
    // getChunk 链路经 handleOpenChunkFromViewer：通过再次渲染 + locate 关闭后回退弹层
    fireEvent.click(screen.getByTestId('search-hit-0'));
    await waitFor(() => expect(screen.getByTestId('pdf-preview')).toBeInTheDocument());
    // 查看器头部「片段详情」→ getChunk → ChunkDetailModal
    fireEvent.click(screen.getByTestId('doc-locate-detail'));
    await waitFor(() => expect(screen.getByTestId('chunk-modal')).toBeInTheDocument());
    expect(mocked.getChunk).toHaveBeenCalledWith('k1', 'd1', 'c1');

    // 失败路径
    cleanup();
    mocked.searchTest.mockRejectedValue(new Error('检索失败'));
    render(<SearchTestPanel kbId="k1" />);
    await userEvent.setup().type(screen.getByTestId('search-query'), 'q');
    await userEvent.setup().click(screen.getByTestId('search-run'));
    await waitFor(() => expect(screen.getByTestId('search-error')).toHaveTextContent('检索失败'));
  });

  it('答案区：answer 渲染 + 引用徽标点击高亮对应 chunk 卡片', async () => {
    mocked.searchTest.mockResolvedValue({
      hits: [
        { chunk_id: 'c1', doc_id: 'd1', text: '命中一', score: 0.9, source: 'vector' },
        { chunk_id: 'c2', doc_id: 'd1', text: '命中二', score: 0.8, source: 'vector' },
      ],
      answer: '根据资料回答',
      answer_refs: [{ ref: 1, chunk_id: 'c1', doc_id: 'd1' }, { ref: 2, chunk_id: 'c2', doc_id: 'd1' }],
    } as never);
    render(<SearchTestPanel kbId="k1" />);
    await userEvent.setup().type(screen.getByTestId('search-query'), 'q');
    await userEvent.setup().click(screen.getByTestId('search-run'));
    await waitFor(() => expect(screen.getByTestId('search-answer')).toBeInTheDocument());
    expect(screen.getByTestId('search-answer')).toHaveTextContent('根据资料回答');
    expect(screen.getByTestId('search-answer-ref-1')).toHaveTextContent('[ref-1]');
    // 点击引用徽标 → 对应卡片高亮
    await userEvent.setup().click(screen.getByTestId('search-answer-ref-2'));
    expect(screen.getByTestId('search-hit-1').className).toContain('search-hit--highlighted');
    expect(screen.getByTestId('search-hit-0').className).not.toContain('search-hit--highlighted');
  });
});
