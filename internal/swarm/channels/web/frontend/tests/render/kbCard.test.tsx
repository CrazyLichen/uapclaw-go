// kbCard.test.tsx KBCard 渲染测试（悬浮操作：置顶/编辑派发/stopPropagation；
// 系统库 readonly 禁用置顶/编辑；卡片不提供删除入口）
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { KBCard } from '../../src/features/knowledge/KBCard';
import type { KBListItem } from '../../src/features/knowledge/knowledgePresentation';

afterEach(cleanup);

const kb: KBListItem = { id: 'k1', name: '库', description: 'd', type: 'document', config_json: '{}', folder_path: '', pinned: false, readonly: false, sealed: false, created_at: 1, updated_at: 2 };

function renderCard(overrides: { onOpen?: ReturnType<typeof vi.fn>; onEdit?: ReturnType<typeof vi.fn>; kb?: Partial<KBListItem> } = {}) {
  return render(<KBCard
    kb={{ ...kb, ...overrides.kb }} docCount={1} chunkCount={2}
    onOpen={overrides.onOpen ?? vi.fn()}
    onTogglePin={vi.fn()}
    onEdit={overrides.onEdit ?? vi.fn()}
  />);
}

describe('KBCard 卡片操作', () => {
  it('卡片不提供删除入口（删除收敛到详情页）', () => {
    renderCard();
    expect(screen.queryByTestId('kb-delete-k1')).toBeNull();
    expect(screen.queryByText('删除')).toBeNull();
  });

  it('点编辑回调 onEdit 且不触发 onOpen（stopPropagation）', () => {
    const onOpen = vi.fn();
    const onEdit = vi.fn();
    renderCard({ onOpen, onEdit });
    fireEvent.click(screen.getByTestId('kb-edit-k1'));
    expect(onEdit).toHaveBeenCalledWith('k1');
    expect(onOpen).not.toHaveBeenCalled();
  });

  it('系统库（readonly）置顶/编辑按钮禁用且回调不触发', () => {
    const onEdit = vi.fn();
    const onTogglePin = vi.fn();
    render(<KBCard kb={{ ...kb, readonly: true }} docCount={1} chunkCount={2} onOpen={vi.fn()} onTogglePin={onTogglePin} onEdit={onEdit} />);
    const pin = screen.getByTestId('kb-pin-k1') as HTMLButtonElement;
    const edit = screen.getByTestId('kb-edit-k1') as HTMLButtonElement;
    expect(pin.disabled).toBe(true);
    expect(edit.disabled).toBe(true);
    fireEvent.click(pin);
    fireEvent.click(edit);
    expect(onTogglePin).not.toHaveBeenCalled();
    expect(onEdit).not.toHaveBeenCalled();
  });
});
