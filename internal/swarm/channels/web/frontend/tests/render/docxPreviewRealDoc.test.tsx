// docxPreviewRealDoc.test.tsx 真实文档界面级定位验证：
// 真实 imgtest.docx（/tmp/dual-test，31.5y 批下载）经真 docx-preview 渲染，
// 后端（dualtest 落盘的 go_loc_imgtest.json）产出的 paragraph 锚 + quote
// 能定位到渲染 DOM 对应段落并高亮。
import { beforeAll, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { cleanup, render, waitFor } from '@testing-library/react';
import { DocxPreview } from '../../src/components/ArtifactsPanel/DocxPreview';
import { SOURCE_HIGHLIGHT_NAME } from '../../src/utils/sourceLocate/sourceLocatorDom';
import type { KBSourceLocator } from '../../src/utils/sourceLocate/sourceLocator';

// 真实文件缺失（环境无 /tmp/dual-test）时跳过
const DOCX_PATH = '/tmp/dual-test/imgtest.docx';
const LOC_PATH = '/tmp/dual-test/go_loc_imgtest.json';
const docxAvailable = (() => {
  try { return readFileSync(LOC_PATH, 'utf8').length > 0; } catch { return false; }
})();

// 真实 fetch：返回真实 docx 字节（jsdom fetch 不接受 AbortSignal——桩掉）
let docxBytes: ArrayBuffer | null = null;
beforeAll(() => {
  vi.stubGlobal('fetch', vi.fn(async () => {
    if (!docxBytes) docxBytes = readFileSync(DOCX_PATH).buffer as ArrayBuffer;
    return new Response(docxBytes, { status: 200, headers: { 'content-type': 'application/octet-stream' } });
  }));
  (Range.prototype as unknown as { getBoundingClientRect: () => { top: number; bottom: number } })
    .getBoundingClientRect = () => ({ top: 0, bottom: 10 });
});

describe.skipIf(!docxAvailable)('DocxPreview 真实文档定位（imgtest.docx）', () => {
  it('后端 paragraph 锚 + quote 命中渲染段落', async () => {
    const sample = JSON.parse(readFileSync(LOC_PATH, 'utf8')) as {
      locators: KBSourceLocator[];
      text: string;
    };
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {});
    render(<DocxPreview url="/tmp/dual-test/imgtest.docx" title="imgtest.docx" locateLocators={sample.locators} />);
    const t0 = Date.now();
    let seen = 'pending';
    for (let i = 0; i < 120; i++) {
      await new Promise(r => setTimeout(r, 1000));
      if (document.querySelector('[data-variant="error"]')) { seen = 'error'; break; }
      const ps = document.querySelectorAll('p');
      if (ps.length > 0) { seen = `ready p=${ps.length}`; break; }
    }
    console.log('RENDER_STATE:', seen, 'elapsed_ms=', Date.now() - t0);
    console.log('CONSOLE_ERRORS:', JSON.stringify(errSpy.mock.calls.map(c => String(c[1] ?? c[0])).slice(0, 3)));
    errSpy.mockRestore();
    // 真渲染完成（docx-preview 产出内容）
    expect(seen).toContain('ready');
    // paragraph 锚 quote 逐条验证落在渲染 DOM 的对应段落（blocks[paragraph-1]）
    const blocks = Array.from(document.querySelectorAll('section > article')).flatMap(a =>
      Array.from(a.children).filter(c => c.tagName === 'P' || c.tagName === 'TABLE'));
    if (blocks.length === 0) {
      // docx-preview 版本无 section>article 结构——组件回退 P/TABLE 全集
      expect(document.querySelectorAll('p, table').length).toBeGreaterThan(0);
    }
    for (const loc of sample.locators) {
      if (loc.type !== 'paragraph' || !loc.quote) continue;
      const el = blocks[(loc.paragraph ?? 1) - 1];
      expect(el, `段落 ${loc.paragraph} 应存在`).toBeTruthy();
      // 归一化匹配：quote 应落在该块文本内（quote 是该段原文）
      const normalized = (s: string) => (s || '').normalize('NFKC').toLowerCase().replace(/[^\p{L}\p{N}]/gu, '');
      expect(normalized(el!.textContent)).toContain(normalized(loc.quote).slice(0, 30));
    }
    // 高亮已注册（CSS Highlight API 桩存在时）或 <mark> 降级
    const registry = (globalThis as unknown as { CSS?: { highlights?: Map<string, unknown> } }).CSS?.highlights;
    if (registry) {
      await waitFor(() => expect(registry.get(SOURCE_HIGHLIGHT_NAME)).toBeTruthy());
    }
    cleanup();
  }, 60000);
});
