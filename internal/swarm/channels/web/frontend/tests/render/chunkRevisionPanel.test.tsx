// chunkRevisionPanel.test.tsx ChunkRevisionPanel 渲染测试（diff ins/del 渲染/版本切换/回滚回调）
import { describe, expect, it, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';

vi.mock('../../src/features/knowledge/api/kbAdminApi', () => ({
  kbAdminApi: {
    listRevisions: vi.fn(),
    revertChunk: vi.fn(),
  },
}));

import { ChunkRevisionPanel } from '../../src/features/knowledge/ChunkRevisionPanel';
import { kbAdminApi } from '../../src/features/knowledge/api/kbAdminApi';

const mocked = vi.mocked(kbAdminApi, true);
afterEach(() => { cleanup(); vi.clearAllMocks(); });

const chunk = { id: 'c1', doc_id: 'd1', kb_id: 'k1', text: '', chunk_type: 'text', revision: 2, enabled: true } as never;

const revisions = [
  { revision: 1, content_json: JSON.stringify({ text: '旧版正文' }) },
  { revision: 2, content_json: JSON.stringify({ text: '新版正文' }) },
];

describe('ChunkRevisionPanel 渲染', () => {
  it('版本不足两个渲染 empty 文案', async () => {
    mocked.listRevisions.mockResolvedValue([revisions[0]] as never);
    render(<ChunkRevisionPanel chunk={chunk} onReverted={() => undefined} />);
    await waitFor(() => expect(screen.getByTestId('chunk-rev-empty')).toBeInTheDocument());
  });

  it('词级 diff 渲染 ins/del；版本按钮切换对照基线；回滚按钮回调', async () => {
    mocked.listRevisions.mockResolvedValue(revisions as never);
    mocked.revertChunk.mockResolvedValue({ ...chunk, revision: 3, text: '旧版正文' } as never);
    const onReverted = vi.fn();
    render(<ChunkRevisionPanel chunk={chunk} onReverted={onReverted} />);
    await waitFor(() => expect(screen.getByTestId('chunk-rev-diff')).toBeInTheDocument());
    // 旧版(1)→新版(2)：删"旧版" 增"新版"
    expect(screen.getByTestId('chunk-rev-diff').querySelector('del')).toHaveTextContent('旧');
    expect(screen.getByTestId('chunk-rev-diff').querySelector('ins')).toHaveTextContent('新');
    // 回滚到 rev1
    await waitFor(() => expect(screen.getByTestId('chunk-rev-revert')).not.toBeDisabled());
    fireEvent.click(screen.getByTestId('chunk-rev-revert'));
    await waitFor(() => expect(mocked.revertChunk).toHaveBeenCalledWith('c1', 1));
    await waitFor(() => expect(onReverted).toHaveBeenCalledTimes(1));

    // 切换基线为 rev2 后回滚按钮禁用（对照自身）
    fireEvent.click(screen.getByTestId('chunk-rev-2'));
    expect(screen.getByTestId('chunk-rev-revert')).toBeDisabled();
  });

  it('加载失败渲染错误文案', async () => {
    mocked.listRevisions.mockRejectedValue(new Error('查询失败'));
    render(<ChunkRevisionPanel chunk={chunk} onReverted={() => undefined} />);
    await waitFor(() => expect(screen.getByTestId('chunk-rev-loading')).toHaveTextContent('Error: 查询失败'));
  });
});
