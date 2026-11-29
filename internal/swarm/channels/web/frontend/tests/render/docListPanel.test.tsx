// docListPanel.test.tsx DocListPanel 组件渲染测试（30.8 补测：D-30-8-3 收口）
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { DocListPanel } from '../../src/features/knowledge/DocListPanel';
import type { KBDocItem } from '../../src/features/knowledge/api/kbAdminApi';

afterEach(cleanup);

function makeDoc(over: Partial<KBDocItem> = {}): KBDocItem {
  return { id: 'd1', kb_id: 'k1', file_name: 'a.pdf', parse_status: 'completed', folder_path: '', ...over } as KBDocItem;
}

function renderPanel(docs: KBDocItem[], selected = new Set<string>(), extra: Record<string, unknown> = {}) {
  const props = {
    docs,
    statusFilter: '',
    stageFilter: '',
    selected,
    onStatusFilterChange: vi.fn(),
    onStageFilterChange: vi.fn(),
    onToggleSelect: vi.fn(),
    onToggleSelectAll: vi.fn(),
    onOpenDoc: vi.fn(),
    onCancelParse: vi.fn(),
    onReparse: vi.fn(),
    onBatchReparse: vi.fn(),
    onBatchCancel: vi.fn(),
    onBatchDelete: vi.fn(),
    onRename: vi.fn(),
    activeTaskIds: new Map<string, string>(),
    ...extra,
  };
  render(<DocListPanel {...props} />);
  return props;
}

describe('DocListPanel 渲染与交互', () => {
  it('渲染文档条目与文件夹分组标题（根目录空路径归一组）', () => {
    renderPanel([
      makeDoc({ id: 'd1', file_name: 'a.pdf' }),
      makeDoc({ id: 'd2', file_name: 'b.md', folder_path: 'docs' }),
    ]);
    expect(screen.getByTestId('doc-item-d1')).toBeInTheDocument();
    expect(screen.getByTestId('doc-item-d2')).toBeInTheDocument();
    expect(screen.getByText('docs')).toBeInTheDocument();
  });

  it('状态/阶段过滤 tab 点击回调', () => {
    const props = renderPanel([makeDoc()]);
    fireEvent.click(screen.getByTestId('doc-status-failed'));
    expect(props.onStatusFilterChange).toHaveBeenCalledWith('failed');
    fireEvent.click(screen.getByTestId('doc-stage-parsing'));
    expect(props.onStageFilterChange).toHaveBeenCalledWith('parsing');
  });

  it('批量操作栏：选中时浮现，三个按钮携带选中 ids；未选中不渲染', () => {
    const props = renderPanel([makeDoc()]);
    expect(screen.queryByTestId('doc-batch-bar')).toBeNull();
    cleanup();
    const props2 = renderPanel([makeDoc()], new Set(['d1']));
    fireEvent.click(screen.getByTestId('doc-batch-delete'));
    expect(props2.onBatchDelete).toHaveBeenCalledWith(['d1']);
    fireEvent.click(screen.getByTestId('doc-batch-reparse'));
    expect(props2.onBatchReparse).toHaveBeenCalledWith(['d1']);
    // 无活动任务时批量取消收到空数组
    fireEvent.click(screen.getByTestId('doc-batch-cancel'));
    expect(props2.onBatchCancel).toHaveBeenCalledWith([]);
  });

  it('批量取消经 activeTaskIds 映射为 task_id', () => {
    const props = renderPanel([makeDoc({ parse_status: 'pending' })], new Set(['d1']), {
      activeTaskIds: new Map([['d1', 't9']]),
    });
    fireEvent.click(screen.getByTestId('doc-batch-cancel'));
    expect(props.onBatchCancel).toHaveBeenCalledWith(['t9']);
  });

  it('停滞徽标：stall_state 非 normal 渲染；normal/空不渲染', () => {
    renderPanel([makeDoc({ id: 'd1', stall_state: 'stalled' }), makeDoc({ id: 'd2', stall_state: 'normal' })]);
    expect(screen.getByTestId('doc-stall-d1')).toBeInTheDocument();
    expect(screen.queryByTestId('doc-stall-d2')).toBeNull();
  });

  it('取消按钮仅在 pending/processing 且有活动任务时出现；重解析按钮在 failed/completed 出现', () => {
    renderPanel([
      makeDoc({ id: 'd1', parse_status: 'pending' }),
      makeDoc({ id: 'd2', parse_status: 'failed' }),
    ], new Set(), {
      activeTaskIds: new Map([['d1', 't1']]),
      onCancelParse: undefined,
    } as never).onCancelParse;
    expect(screen.getByTestId('doc-cancel-d1')).toBeInTheDocument();
    expect(screen.getByTestId('doc-reparse-d2')).toBeInTheDocument();
    expect(screen.queryByTestId('doc-reparse-d1')).toBeNull();
    expect(screen.queryByTestId('doc-cancel-d2')).toBeNull();
  });

  it('条目点击名称回调 onOpenDoc；勾选回调 onToggleSelect', () => {
    const props = renderPanel([makeDoc()]);
    fireEvent.click(screen.getByText('a.pdf'));
    expect(props.onOpenDoc).toHaveBeenCalledWith('d1');
    fireEvent.click(screen.getByTestId('doc-select-d1'));
    expect(props.onToggleSelect).toHaveBeenCalledWith('d1');
  });

  it('30.9a 行内重命名：打开输入弹层预填原名→改名派发 onRename→取消关闭', () => {
    const props = renderPanel([makeDoc({ id: 'd1', file_name: '旧名.md' })]);
    fireEvent.click(screen.getByTestId('doc-rename-d1'));
    const input = screen.getByTestId('doc-rename-input') as HTMLInputElement;
    expect(input.value).toBe('旧名.md');
    fireEvent.change(input, { target: { value: '新名.md' } });
    fireEvent.click(screen.getByTestId('doc-rename-submit'));
    expect(props.onRename).toHaveBeenCalledWith('d1', '新名.md');
    expect(screen.queryByTestId('doc-rename-input')).toBeNull();
    // 取消关闭不派发
    fireEvent.click(screen.getByTestId('doc-rename-d1'));
    fireEvent.click(screen.getByTestId('doc-rename-cancel'));
    expect(props.onRename).toHaveBeenCalledTimes(1);
  });

  it('30.9a 重命名空值/原名时提交禁用', () => {
    renderPanel([makeDoc({ id: 'd1', file_name: '旧名.md' })]);
    fireEvent.click(screen.getByTestId('doc-rename-d1'));
    const input = screen.getByTestId('doc-rename-input') as HTMLInputElement;
    expect((screen.getByTestId('doc-rename-submit') as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(input, { target: { value: '旧名.md' } });
    expect((screen.getByTestId('doc-rename-submit') as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(input, { target: { value: '新名.md' } });
    expect((screen.getByTestId('doc-rename-submit') as HTMLButtonElement).disabled).toBe(false);
  });
});
