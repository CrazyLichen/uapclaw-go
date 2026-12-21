// markdownRendererKbimg.test.tsx MarkdownRenderer kbimg:// 占位渲染回归测试。
// 回归背景：react-markdown 10 的 defaultUrlTransform 会把 kbimg:// 自定义
// scheme 清空为空串（非安全协议白名单外），导致 MarkdownImg 拿不到占位、
// kbimg://→/api/v1/kb/images 改写永不执行（裂图且无网络请求）。修复为
// kbimgUrlTransform 放行 kbimg://，其余 URL 仍走默认消毒。
import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, screen } from '@testing-library/react';
import { MarkdownRenderer } from '../../src/components/MarkdownRenderer/MarkdownRenderer';

afterEach(cleanup);

describe('MarkdownRenderer kbimg:// 占位', () => {
  it('kbimg:// 图片占位改写为网关回读端点 URL（不被 urlTransform 清空）', () => {
    render(<MarkdownRenderer content={'![故障图](kbimg://doc1/images/a.png)'} />);
    const img = screen.getByRole('img', { name: '故障图' }) as HTMLImageElement;
    expect(img.getAttribute('src')).toBe('/api/v1/kb/images?path=' + encodeURIComponent('doc1/images/a.png'));
  });

  it('非 kbimg URL 仍走默认消毒（javascript: 被清空）', () => {
    render(<MarkdownRenderer content={'![x](javascript:alert(1))'} />);
    const img = screen.getByRole('img') as HTMLImageElement;
    expect(img.getAttribute('src')).toBe('');
  });

  it('kbimg:// 链接（非图片语法）也放行不被清空', () => {
    render(<MarkdownRenderer content={'[查看原图](kbimg://doc1/images/a.png)'} />);
    const link = screen.getByRole('link', { name: '查看原图' }) as HTMLAnchorElement;
    expect(link.getAttribute('href')).toBe('kbimg://doc1/images/a.png');
  });
});
