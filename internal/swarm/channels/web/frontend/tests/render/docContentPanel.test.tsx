// docContentPanel.test.tsx DocContentPanel 渲染测试（31.5g WeKnora doc-content 形态）：
// 三视图切换 / 元信息区 / 可预览判定 / 定位上抛切预览。
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { DocContentPanel, canPreviewOf } from '../../src/features/knowledge/DocContentPanel';
import type { KBDocItem, KBTaskItem } from '../../src/features/knowledge/api/kbAdminApi';

afterEach(cleanup);

function makeDoc(over: Partial<KBDocItem> = {}): KBDocItem {
  return {
    id: 'd1', kb_id: 'k1', file_name: '样例.txt', folder_path: '', parse_status: 'completed',
    stages_json: '', last_activity_at: 0, stall_state: '', error_msg: '', retry_count: 0,
    summary: '文档摘要内容', tags_json: '["标签A","标签B"]',
    summary_state: 'succeeded', tags_state: 'succeeded', questions_state: 'none',
    meta_json: '', content_hash: '', created_at: 0, updated_at: 0,
    ...over,
  } as KBDocItem;
}

vi.mock('../../src/features/knowledge/api/kbAdminApi', () => ({
  kbAdminApi: {
    listChunks: vi.fn(async () => ({ chunks: [
      { id: 'c1', text: '分块一', enabled: true, revision: 1, chunk_type: 'text', locators_json: '[]' },
      { id: 'c2', text: '分块二', enabled: true, revision: 1, chunk_type: 'text', locators_json: '[]' },
    ], total: 2 })),
    listTags: vi.fn(async () => []),
    listDocs: vi.fn(async () => []),
    getKB: vi.fn(async () => ({ id: 'k1', name: '库', config_json: '{}' })),
    reparseDoc: vi.fn(async () => ({})),
    regenerateSummary: vi.fn(async () => ({})),
    listQuestions: vi.fn(async () => []),
  },
}));
vi.mock('../../src/features/knowledge/docDownload', () => ({
  getDocBlobUrl: vi.fn(async () => 'blob:x'),
  revokeDocBlobUrl: vi.fn(),
}));
// FilePreviewContent 打薄（文本分支由其渲染，本测试聚焦视图切换逻辑）
vi.mock('../../components/ui', async (importOriginal) => {
  const mod = await importOriginal<typeof import('../../src/components/ui')>();
  return { ...mod, FilePreviewContent: () => <div data-testid="file-preview-content" /> };
});

describe('canPreviewOf 预览判定', () => {
  it('docx/xlsx/pptx/pdf/文本/图片可预览；其余不可', () => {
    expect(canPreviewOf('a.docx')).toBe(true);
    expect(canPreviewOf('b.xlsx')).toBe(true);
    expect(canPreviewOf('c.pptx')).toBe(true);
    expect(canPreviewOf('d.pdf')).toBe(true);
    expect(canPreviewOf('e.txt')).toBe(true);
    expect(canPreviewOf('f.png')).toBe(true);
    expect(canPreviewOf('g.exe')).toBe(false);
    expect(canPreviewOf('h.htm')).toBe(true);
  });
});

describe('DocContentPanel 三视图', () => {
  it('可预览格式默认 preview；不可预览格式默认 merged（WeKnora 同语义）', () => {
    render(<DocContentPanel kbId="k1" doc={makeDoc()} />);
    expect(screen.getByTestId('doc-panel-view-preview')).toHaveClass('bg-blue-500');
    cleanup();
    render(<DocContentPanel kbId="k1" doc={makeDoc({ file_name: '归档.zip' })} />);
    expect(screen.getByTestId('doc-panel-view-merged')).toHaveClass('bg-blue-500');
  });

  it('元信息区渲染摘要/标签 + 处理配置开关（三态废弃改配置展示，2026-12-11 拍板）', () => {
    render(<DocContentPanel kbId="k1" doc={makeDoc()} kbConfigJson='{"enhance":{"enabled":true,"question_count":3},"chunker":{"enable_parent_child":true}}' kbType="graph" />);
    expect(screen.getByTestId('doc-panel-summary')).toHaveTextContent('文档摘要内容');
    expect(screen.getByTestId('doc-panel-tags')).toHaveTextContent('标签A');
    // 配置开关：gq 开（enhance.enabled+question_count）/三元组开（graph 库）/父子分块开
    expect(screen.getByTestId('doc-flag-gq')).toHaveTextContent('✓');
    expect(screen.getByTestId('doc-flag-triple')).toHaveTextContent('✓');
    expect(screen.getByTestId('doc-flag-parent-child')).toHaveTextContent('✓');
  });

  it('配置开关关闭态展示（默认 config 关闭三项）', () => {
    render(<DocContentPanel kbId="k1" doc={makeDoc()} />);
    expect(screen.getByTestId('doc-flag-gq')).toHaveTextContent('—');
    expect(screen.getByTestId('doc-flag-triple')).toHaveTextContent('—');
    expect(screen.getByTestId('doc-flag-parent-child')).toHaveTextContent('—');
  });

  it('切到分块视图内联 ChunkListPanel（WeKnora 查看分块同位）；定位上抛切回预览', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    vi.mocked(kbAdminApi.listChunks).mockResolvedValue({ chunks: [
      { id: 'c1', text: '分块一', enabled: true, revision: 1, chunk_type: 'text', doc_id: 'd1', kb_id: 'k1', content_hash: '', questions_json: '[]', locators_json: JSON.stringify([{ type: 'char_range', char_start: 0, char_end: 3, quote: '分块一' }]) } as never,
    ], total: 1 });
    render(<DocContentPanel kbId="k1" doc={makeDoc()} />);
    fireEvent.click(screen.getByTestId('doc-panel-view-chunks'));
    await waitFor(() => expect(screen.getByTestId('chunk-list')).toBeInTheDocument());
    // 定位（txt 有 char_range 锚 → 上抛切预览视图原地高亮）
    fireEvent.click(screen.getByTestId('chunk-locate-c1'));
    await waitFor(() => expect(screen.getByTestId('doc-panel-view-preview')).toHaveClass('bg-blue-500'));
  });

  it('重解析弹窗（31.5m-ui reparse 模式）确认后带覆盖重解析并触发 onChanged；摘要回调直达', async () => {
    const { kbAdminApi } = await import('../../src/features/knowledge/api/kbAdminApi');
    const onChanged = vi.fn();
    render(<DocContentPanel kbId="k1" doc={makeDoc()} onChanged={onChanged} />);
    // 点击重解析 → 打开确认弹窗（WeKnora reparse 模式）
    fireEvent.click(screen.getByTestId('doc-panel-reparse'));
    await waitFor(() => expect(screen.getByTestId('doc-upload-reparse-source')).toBeInTheDocument());
    fireEvent.click(screen.getByTestId('doc-upload-confirm-btn'));
    await waitFor(() => expect(kbAdminApi.reparseDoc).toHaveBeenCalledWith('d1', expect.objectContaining({ chunker: expect.anything() })));
    await waitFor(() => expect(onChanged).toHaveBeenCalled());
    fireEvent.click(screen.getByTestId('doc-panel-regenerate-summary'));
    await waitFor(() => expect(kbAdminApi.regenerateSummary).toHaveBeenCalledWith('d1'));
  });

  it('解析进度徽标渲染（活动任务 ⟳ N%）', () => {
    const task = { id: 't1', doc_id: 'd1', kb_id: 'k1', status: 'processing', progress: 42, stage_desc: '', cancel_reason: '', created_at: 0 } as KBTaskItem;
    render(<DocContentPanel kbId="k1" doc={makeDoc({ parse_status: 'processing' })} task={task} />);
    expect(screen.getByTestId('doc-panel-status')).toHaveTextContent('⟳ 42%');
  });

  it('sealed（历史工单库）隐藏重解析/摘要/删除按钮，下载保留（2026-12-11 用户拍板）', () => {
    render(<DocContentPanel kbId="k1" doc={makeDoc()} sealed onDeleteDoc={vi.fn()} />);
    expect(screen.getByTestId('doc-panel-download')).toBeInTheDocument();
    expect(screen.queryByTestId('doc-panel-reparse')).toBeNull();
    expect(screen.queryByTestId('doc-panel-regenerate-summary')).toBeNull();
    expect(screen.queryByTestId('doc-panel-delete')).toBeNull();
  });
});
