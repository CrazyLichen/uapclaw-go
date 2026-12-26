// docxPreviewLocate.test.tsx DocxPreview docx 块锚定位测试：
// mapping==='exact' 的 docx 块锚（对齐 WeKnora locateDocx，c8e547a43 契约）→
// 渲染块高亮 + quote 块级复核；锚 quote 落空回退整块高亮；无锚回落 quote
// 归一化匹配。
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, waitFor } from '@testing-library/react';
import { DocxPreview } from '../../src/components/ArtifactsPanel/DocxPreview';
import { SOURCE_HIGHLIGHT_NAME } from '../../src/utils/sourceLocate/sourceLocatorDom';

afterEach(cleanup);

// mock docx-preview：按传入 doc 文本产 section>article>P 结构
vi.mock('docx-preview', () => ({
  renderAsync: vi.fn(async (_content: ArrayBuffer, body: HTMLElement) => {
    const article = document.createElement('article');
    for (const text of ['第一段落内容', '第二段落内容', '第三段落内容']) {
      const p = document.createElement('p');
      p.textContent = text;
      article.appendChild(p);
    }
    const section = document.createElement('section');
    section.appendChild(article);
    body.appendChild(section);
  }),
}));

// jsdom fetch 不接受 AbortSignal 实例——桩掉 fetch（DocxPreview 只取 arrayBuffer）
beforeAll(() => {
  vi.stubGlobal('fetch', vi.fn(async () => new Response(new ArrayBuffer(8), {
    status: 200,
    headers: { 'content-type': 'application/octet-stream' },
  })));
  // jsdom Range 无 getBoundingClientRect——桩矩形（组件签名接受 {top,bottom}）
  (Range.prototype as unknown as { getBoundingClientRect: () => { top: number; bottom: number } })
    .getBoundingClientRect = () => ({ top: 0, bottom: 10 });
});

const LOCATORS = [
  { type: 'docx', block: 2, mapping: 'exact', quote: '第二段落内容' },
];

describe('DocxPreview paragraph 锚定位', () => {
  it('docx 块锚命中渲染块并高亮 quote 区域', async () => {
    render(<DocxPreview url="/fake.docx" title="t.docx" locateLocators={LOCATORS as never} />);
    await waitFor(() => expect(screen.queryByText('第二段落内容')).toBeTruthy());
    // jsdom 无 CSS Custom Highlight API → 降级 <mark class="source-locate-mark">
    await waitFor(() => {
      const mark = document.querySelector('mark.source-locate-mark');
      expect(mark?.textContent).toContain('第二段落内容');
    });
  });

  it('docx 块锚 quote 落空时整块高亮兜底（missed→partial 语义）', async () => {
    // quote 与块内容不符（复核落空），块号锚仍有效 → 至少整块定位
    render(<DocxPreview url="/fake.docx" title="t.docx" locateLocators={[
      { type: 'docx', block: 1, mapping: 'exact', quote: '与块内容无关的quote' },
    ] as never} />);
    await waitFor(() => expect(screen.queryByText('第一段落内容')).toBeTruthy());
    await waitFor(() => {
      const mark = document.querySelector('mark.source-locate-mark');
      expect(mark?.textContent).toContain('第一段落内容');
    });
  });

  it('仅 locateQuotes 时维持 quote 归一化匹配兜底', async () => {
    render(<DocxPreview url="/fake.docx" title="t.docx" locateQuotes={['第三段落内容']} />);
    await waitFor(() => expect(screen.queryByText('第三段落内容')).toBeTruthy());
    await waitFor(() => {
      const mark = document.querySelector('mark.source-locate-mark');
      expect(mark?.textContent).toContain('第三段落内容');
    });
  });

  it('CSS Highlight API 存在时走注册表不触碰 DOM', async () => {
    const deleted: unknown[] = [];
    const registry = new Map<string, unknown>();
    (globalThis as unknown as { CSS: { highlights: unknown } }).CSS = {
      highlights: { set: registry.set.bind(registry), delete: (n: string) => { deleted.push(n); registry.delete(n); } },
    };
    (globalThis as unknown as { Highlight?: unknown }).Highlight = class {
      ranges: Range[];
      constructor(...r: Range[]) { this.ranges = r; }
    };
    render(<DocxPreview url="/fake.docx" title="t.docx" locateLocators={LOCATORS as never} />);
    await waitFor(() => expect(screen.queryByText('第二段落内容')).toBeTruthy());
    await waitFor(() => expect(registry.get(SOURCE_HIGHLIGHT_NAME)).toBeTruthy());
    cleanup();
    delete (globalThis as unknown as { CSS?: unknown }).CSS;
    delete (globalThis as unknown as { Highlight?: unknown }).Highlight;
  });
});
