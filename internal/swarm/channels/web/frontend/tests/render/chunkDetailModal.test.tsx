// chunkDetailModal.test.tsx ChunkDetailModal 渲染测试（定位描述/操作插槽/关闭）
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { ChunkDetailModal } from '../../src/features/knowledge/ChunkDetailModal';

afterEach(cleanup);

const baseChunk = {
  id: 'c1', doc_id: 'd1', kb_id: 'k1', text: 'chunk 正文', chunk_type: 'text',
  revision: 3, enabled: true,
};

describe('ChunkDetailModal 渲染', () => {
  it('正文/chunk 类型/revision/启停态渲染；关闭按钮回调', () => {
    const onClose = vi.fn();
    render(<ChunkDetailModal chunk={baseChunk} onClose={onClose} />);
    expect(screen.getByTestId('chunk-modal-text')).toHaveTextContent('chunk 正文');
    expect(screen.getByText('\u6587\u672c')).toBeInTheDocument();
    expect(screen.getByText('rev 3')).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('chunk-modal-close'));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('禁用态与禁用文案；操作插槽渲染', () => {
    render(
      <ChunkDetailModal
        chunk={{ ...baseChunk, enabled: false }}
        onClose={() => undefined}
        actions={<button type="button" data-testid="slot-btn">编辑</button>}
      />,
    );
    expect(screen.getByText('knowledge.chunkDisabled')).toBeInTheDocument();
    expect(screen.getByTestId('slot-btn')).toBeInTheDocument();
  });

  it('pdf locator（page_no）渲染定位描述；无 locators 不渲染定位区', () => {
    const withLoc = {
      ...baseChunk,
      locators_json: JSON.stringify([{ type: 'pdf', page_no: 3, line_bboxes: [[72, 72, 300, 90]] }]),
    };
    render(<ChunkDetailModal chunk={withLoc} onClose={() => undefined} />);
    expect(screen.getByTestId('chunk-modal-locator')).toBeInTheDocument();

    cleanup();
    render(<ChunkDetailModal chunk={baseChunk} onClose={() => undefined} />);
    expect(screen.queryByTestId('chunk-modal-locator')).toBeNull();
  });

  it('遮罩点击回调 onClose；面板内部点击不关闭', () => {
    const onClose = vi.fn();
    render(<ChunkDetailModal chunk={baseChunk} onClose={onClose} />);
    fireEvent.click(screen.getByTestId('chunk-modal-text'));
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.click(screen.getByTestId('chunk-modal-overlay'));
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
