// docDetailContent.test.tsx DocDetailContent 渲染测试（30.9a：重新生成摘要按钮）
// 边界替身仅限模块边界（kbAdminApi/docDownload），ChunkListPanel 打薄聚焦头部按钮。
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { DocDetailContent } from '../../src/features/knowledge/DocDetailContent';

afterEach(cleanup);

const baseDoc = {
  id: 'd1', kb_id: 'k1', file_name: 'a.md', folder_path: '', parse_status: 'completed',
  stages_json: '', last_activity_at: 0, stall_state: 'normal', error_msg: '', retry_count: 0,
  summary: '旧摘要', tags_json: '[]', summary_state: 'succeeded', tags_state: 'none', questions_state: 'none',
  meta_json: '{}', content_hash: '', created_at: 0, updated_at: 0, final_path: '/x',
};

vi.mock('../../src/features/knowledge/api/kbAdminApi', () => ({
  kbAdminApi: {
    getDoc: vi.fn(async () => ({ ...baseDoc })),
    reparseDoc: vi.fn(async () => ({ id: 't1' })),
    regenerateSummary: vi.fn(async () => ({ ...baseDoc, summary: '新摘要', summary_state: 'succeeded' })),
  },
}));
vi.mock('../../src/features/knowledge/docDownload', () => ({
  getDocBlobUrl: vi.fn(async () => 'blob:x'),
  revokeDocBlobUrl: vi.fn(),
}));
vi.mock('../../src/features/knowledge/ChunkListPanel', () => ({ ChunkListPanel: () => <div data-testid="chunk-panel-stub" /> }));

describe('DocDetailContent 重新生成摘要', () => {
  it('点击重新生成摘要按钮调用 regenerateSummary 并刷新展示新摘要', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    render(<DocDetailContent kbId="k1" docId="d1" onBack={() => undefined} />);
    await waitFor(() => expect(screen.getByTestId('doc-detail-summary')).toHaveTextContent('旧摘要'));
    fireEvent.click(screen.getByTestId('doc-regenerate-summary'));
    await waitFor(() => expect(screen.getByTestId('doc-detail-summary')).toHaveTextContent('新摘要'));
    expect(kbAdminApi.regenerateSummary).toHaveBeenCalledWith('d1');
  });

  it('regenerateSummary 失败时错误区展示且摘要保持旧值', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    vi.mocked(kbAdminApi.regenerateSummary).mockRejectedValueOnce(new Error('boom'));
    render(<DocDetailContent kbId="k1" docId="d1" onBack={() => undefined} />);
    await waitFor(() => expect(screen.getByTestId('doc-detail-summary')).toHaveTextContent('旧摘要'));
    fireEvent.click(screen.getByTestId('doc-regenerate-summary'));
    await waitFor(() => expect(screen.getByTestId('doc-detail-error')).toHaveTextContent('boom'));
    expect(screen.getByTestId('doc-detail-summary')).toHaveTextContent('旧摘要');
    vi.mocked(kbAdminApi.regenerateSummary).mockRejectedValueOnce(undefined as never);
  });
});
