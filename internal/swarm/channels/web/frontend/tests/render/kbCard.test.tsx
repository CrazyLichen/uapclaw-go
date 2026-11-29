// kbCard.test.tsx KBCard 渲染测试（菜单展开/编辑删除派发/stopPropagation）
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { KBCard } from '../../src/features/knowledge/KBCard';

afterEach(cleanup);

const kb = { id: 'k1', name: '库', description: 'd', type: 'document', config_json: '{}', folder_path: '', pinned: false, created_at: 1, updated_at: 2 };

function renderCard(overrides: { onOpen?: ReturnType<typeof vi.fn>; onEdit?: ReturnType<typeof vi.fn>; onDelete?: ReturnType<typeof vi.fn> } = {}) {
  return render(<KBCard
    kb={kb} docCount={1} chunkCount={2}
    onOpen={overrides.onOpen ?? vi.fn()}
    onTogglePin={vi.fn()}
    onEdit={overrides.onEdit ?? vi.fn()}
    onDelete={overrides.onDelete ?? vi.fn()}
  />);
}

describe('KBCard 菜单', () => {
  it('菜单未展开时编辑/删除项不可见', () => {
    renderCard();
    expect(screen.queryByTestId('kb-edit-k1')).toBeNull();
    expect(screen.queryByTestId('kb-delete-k1')).toBeNull();
  });

  it('点击菜单展开编辑/删除项；点编辑回调 onEdit 且不触发 onOpen', () => {
    const onOpen = vi.fn();
    const onEdit = vi.fn();
    renderCard({ onOpen, onEdit });
    fireEvent.click(screen.getByTestId('kb-menu-k1'));
    expect(onOpen).not.toHaveBeenCalled();
    fireEvent.click(screen.getByTestId('kb-edit-k1'));
    expect(onEdit).toHaveBeenCalledWith('k1');
    expect(onOpen).not.toHaveBeenCalled();
  });

  it('点删除回调 onDelete', () => {
    const onDelete = vi.fn();
    renderCard({ onDelete });
    fireEvent.click(screen.getByTestId('kb-menu-k1'));
    fireEvent.click(screen.getByTestId('kb-delete-k1'));
    expect(onDelete).toHaveBeenCalledWith('k1');
  });
});
