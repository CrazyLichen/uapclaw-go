// mdLocateRealDoc.test.tsx 31.5w-fix⑤ 真实链路定位验证（md 形态）：
// 后端真切分产物（locate_dump_test.go dump 的 /tmp/locate-test/md_chunks.json）
// 逐 chunk 过 TextLocateView 同款匹配链——渲染 MarkdownRenderer DOM 后
// parseSourceLocators → findTextRange（quote 归一化唯一命中）。
// fixture 不存在时 skip（CI 无 /tmp/locate-test）。
import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, waitFor } from '@testing-library/react';
import { readFileSync, existsSync } from 'node:fs';
import { MarkdownRenderer } from '../../src/components/MarkdownRenderer/MarkdownRenderer';
import { findTextRange, findPartialTextRange } from '../../src/utils/sourceLocate/sourceLocatorDom';
import { parseSourceLocators, sourceQuoteText } from '../../src/utils/sourceLocate/sourceLocator';

afterEach(cleanup);

interface DumpChunk { index: number; text: string; locators: unknown }

describe('md 真实链路定位（真实切分产物 × 渲染 DOM 匹配）', () => {
  const path = '/tmp/locate-test/md_chunks.json';
  // 两个 fixture 必须齐备（此前只查 chunks.json，sample.md 缺失时 describe 体直接炸 ENOENT）；
  // 缺件时 skipIf 跳过——describe 体无条件执行，readFileSync 必须带守卫，空 suite 也判红
  const mdPath = '/tmp/locate-test/sample.md';
  const hasFixture = existsSync(path) && existsSync(mdPath);

  const chunks: DumpChunk[] = hasFixture ? JSON.parse(readFileSync(path, 'utf-8')) : [];
  const mdText = hasFixture ? readFileSync(mdPath, 'utf-8') : '';

  it.skipIf(!hasFixture)('渲染全文 DOM 后每个 chunk 的 quote 链可唯一命中', async () => {
    const { container } = render(<MarkdownRenderer content={mdText} />);
    // fixture 无关等待：任一标题渲染完成即可（fixture 内容可替换）
    await waitFor(() => {
      expect(container.querySelector('h1,h2')).toBeTruthy();
    });
    const misses: string[] = [];
    for (const c of chunks) {
      const parsed = parseSourceLocators(c.locators);
      const quotes = [c.text, ...parsed.map((l) => l.quote || ''), sourceQuoteText(c.text)].filter(Boolean) as string[];
      let hit = false;
      for (const q of quotes) {
        if (findTextRange(container, q)) { hit = true; break; }
      }
      // 第三级兜底（TextLocateView.applyHighlight 同款）：行级最长连续命中段
      // ——chunk 携带渲染 DOM 不存在的形态差异（HTML 标签字面化、表头重复）时
      // 整段归一化断裂，partial 兜底取最长连续命中行段
      if (!hit) hit = !!findPartialTextRange(container, c.text);
      if (!hit) misses.push(c.text.slice(0, 80));
    }
    expect(misses, `未命中 chunk:\n${misses.join('\n---\n')}`).toHaveLength(0);
  });
});
