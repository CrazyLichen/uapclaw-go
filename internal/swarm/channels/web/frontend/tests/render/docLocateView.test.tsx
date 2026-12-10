// docLocateView.test.tsx DocLocateView 渲染回归：
// ①内嵌 TextLocateView 时不得出现两个「关闭」（宿主头部 + 内嵌工具栏重复）；
// ②双扩展名 .md.txt 按 markdown 渲染（不再裸露表格管道符/标题井号）。
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, waitFor } from '@testing-library/react';
import { DocLocateView } from '../../src/features/knowledge/DocLocateView';

afterEach(cleanup);

// fetch mock：返回 markdown 全文（含表格与标题）
const mdContent = '# 标题\n\n| 列A | 列B |\n|-----|-----|\n| a | b |';
vi.stubGlobal('fetch', vi.fn(async () => ({
  ok: true,
  status: 200,
  // jsdom Blob 无 arrayBuffer 实现——直接供字节（decodeBlobText 消费面）
  blob: async () => ({ arrayBuffer: async () => new TextEncoder().encode(mdContent).buffer }),
})));

describe('DocLocateView', () => {
  const base = {
    blobUrl: 'blob:test',
    locators: [],
    scope: '',
    onClose: () => {},
  };

  it('内嵌 TextLocateView 时只有一个关闭按钮（text 形态）', async () => {
    const { container } = render(<DocLocateView {...base} fileName="notes.txt" />);
    await waitFor(() => expect(container.querySelector('[data-testid="text-locate-body"]')).toBeTruthy());
    expect(container.querySelectorAll('[data-testid="doc-locate-close"]')).toHaveLength(1);
    expect(container.querySelectorAll('[data-testid="text-locate-close"]')).toHaveLength(0);
  });

  it('.md.txt 双扩展名按 markdown 渲染（标题/表格不再裸露原文标记）', async () => {
    const { container } = render(<DocLocateView {...base} fileName="需求使用模板.md.txt" />);
    await waitFor(() => expect(container.querySelector('[data-testid="text-locate-body"]')?.textContent).toContain('标题'));
    // markdown 渲染后标题成为 <h1>，井号不作为文本出现
    expect(container.querySelector('h1')).toBeTruthy();
    expect(container.querySelector('[data-testid="text-locate-body"]')?.textContent).not.toContain('# 标题');
  });
});
