// txtLocateRealDoc.test.tsx text 模式真实链路定位验证（对照 mdLocateRealDoc）：
// 后端真切分产物（/tmp/locate-test/md_chunks.json）逐 chunk 过 TextLocateView
// 纯文本路径同款消费链——<pre> 原文渲染 → char_range 码点偏移（含 TrimSpace
// 前导补偿）→ quote 兜底。fixture 不存在时 skip（CI 无 /tmp/locate-test）。
import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render } from '@testing-library/react';
import { readFileSync, existsSync } from 'node:fs';
import { rangeForOffsets, findTextRange } from '../../src/utils/sourceLocate/sourceLocatorDom';
import { parseSourceLocators, sourceQuoteText } from '../../src/utils/sourceLocate/sourceLocator';
import { codePointCount, leadingTrimCodePoints } from '../../src/utils/sourceLocate/textOffsets';

afterEach(cleanup);

interface DumpChunk { index: number; text: string; locators: unknown }

describe('text 模式真实链路定位（真实切分产物 × <pre> 原文 DOM 匹配）', () => {
  const path = '/tmp/locate-test/md_chunks.json';
  // 两个 fixture 必须齐备（此前只查 chunks.json，sample.md 缺失时 describe 体直接炸 ENOENT）；
  // 缺件时 skipIf 跳过——describe 体无条件执行，readFileSync 必须带守卫，空 suite 也判红
  const rawPath = '/tmp/locate-test/sample.md';
  const hasFixture = existsSync(path) && existsSync(rawPath);

  const chunks: DumpChunk[] = hasFixture ? JSON.parse(readFileSync(path, 'utf-8')) : [];
  const rawText = hasFixture ? readFileSync(rawPath, 'utf-8') : '';

  it.skipIf(!hasFixture)('渲染全文 <pre> 后每个 chunk 经 char_range/quote 链可命中', () => {
    const { container } = render(
      <div ref={undefined}>
        <div data-testid="body">
          <pre className="whitespace-pre-wrap">{rawText}</pre>
        </div>
      </div>,
    );
    const root = container.querySelector('[data-testid="body"]')!;
    const misses: string[] = [];
    for (const c of chunks) {
      const parsed = parseSourceLocators(c.locators);
      let range: Range | null = null;
      // 路径1：char_range 码点偏移（TextLocateView.applyHighlight 同款）
      const cr = parsed.find((l) => l.type === 'char_range' && typeof l.char_start === 'number');
      if (cr) {
        const delta = leadingTrimCodePoints(rawText);
        const total = codePointCount(rawText);
        const start = cr.char_start! + delta;
        const end = (cr.char_end ?? cr.char_start! + 1) + delta;
        if (start >= 0 && end <= total) {
          range = rangeForOffsets(root, start, end);
        }
      }
      // 路径2：quote 兜底（同 applyHighlight 顺序）
      if (!range) {
        const quotes = [c.text, ...parsed.map((l) => l.quote || ''), sourceQuoteText(c.text)].filter(Boolean) as string[];
        for (const q of quotes) {
          range = findTextRange(root, q);
          if (range) break;
        }
      }
      if (!range) misses.push(`#${c.index} ${c.text.slice(0, 80)}`);
    }
    expect(misses, `未命中 chunk:\n${misses.join('\n---\n')}`).toHaveLength(0);
  });
});
