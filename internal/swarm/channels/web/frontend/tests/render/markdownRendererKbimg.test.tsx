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

describe('MarkdownRenderer 单换行（remark-breaks）', () => {
  it('段内单 \n 渲染为 <br> 而非折叠进同一段（检索测试答案模型单换行分段回归）', () => {
    const { container } = render(<MarkdownRenderer content={'结论\n当前检索到的资料中没有具体指标'} />);
    const paragraphs = container.querySelectorAll('p');
    expect(paragraphs.length).toBe(1);
    expect(paragraphs[0].querySelector('br')).not.toBeNull();
    expect(paragraphs[0].textContent).toContain('结论');
    expect(paragraphs[0].textContent).toContain('当前检索到的资料');
  });

  it('空行仍是段落分隔（双 \n\n 不受 remark-breaks 影响）', () => {
    const { container } = render(<MarkdownRenderer content={'第一段\n\n第二段'} />);
    expect(container.querySelectorAll('p').length).toBe(2);
  });
});
