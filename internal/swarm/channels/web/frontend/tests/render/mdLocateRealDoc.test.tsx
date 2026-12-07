// mdLocateRealDoc.test.tsx 31.5w-fix⑤ 真实链路定位验证（md 形态）：
// 后端真切分产物（locate_dump_test.go dump 的 /tmp/locate-test/md_chunks.json）
// 逐 chunk 过 TextLocateView 同款匹配链——渲染 MarkdownRenderer DOM 后
// parseSourceLocators → findTextRange（quote 归一化唯一命中）。
// fixture 不存在时 skip（CI 无 /tmp/locate-test）。
import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, waitFor } from '@testing-library/react';
import { readFileSync, existsSync } from 'node:fs';
import { MarkdownRenderer } from '../../src/components/MarkdownRenderer/MarkdownRenderer';
import { findTextRange } from '../../src/utils/sourceLocate/sourceLocatorDom';
import { parseSourceLocators, sourceQuoteText } from '../../src/utils/sourceLocate/sourceLocator';

afterEach(cleanup);

interface DumpChunk { index: number; text: string; locators: unknown }

describe('md 真实链路定位（真实切分产物 × 渲染 DOM 匹配）', () => {
  const path = '/tmp/locate-test/md_chunks.json';
  if (!existsSync(path)) return;

  const chunks: DumpChunk[] = JSON.parse(readFileSync(path, 'utf-8'));
  const mdText = readFileSync('/tmp/locate-test/sample.md', 'utf-8');

  it('渲染全文 DOM 后每个 chunk 的 quote 链可唯一命中', async () => {
    const { container } = render(<MarkdownRenderer content={mdText} />);
    await waitFor(() => {
      expect(container.textContent).toContain('常见问题');
    });
    const misses: string[] = [];
    for (const c of chunks) {
      const parsed = parseSourceLocators(c.locators);
      const quotes = [c.text, ...parsed.map((l) => l.quote || ''), sourceQuoteText(c.text)].filter(Boolean) as string[];
      let hit = false;
      for (const q of quotes) {
        if (findTextRange(container, q)) { hit = true; break; }
      }
      if (!hit) misses.push(c.text.slice(0, 80));
    }
    expect(misses, `未命中 chunk:\n${misses.join('\n---\n')}`).toHaveLength(0);
  });
});
