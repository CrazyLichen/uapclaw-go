// sourceLocator.test.ts 原文定位匹配核心单测（31.5f 移植 WeKnora 用例口径）：
// 归一化折叠 / 数值边界 / locator 解析容错 / PDF 裁决链（block/全文重定位/ambiguous）。
import { describe, expect, it } from 'vitest';
import {
  findTextMatches, findInText, normalizeForMatch, parseSourceLocators, sourceQuoteText,
} from '../../src/utils/sourceLocate/sourceLocator';
import { findPartialTextRange } from '../../src/utils/sourceLocate/sourceLocatorDom';
import { resolvePdfSource } from '../../src/utils/sourceLocate/pdfSourceLocate';

describe('normalizeForMatch 归一化', () => {
  it('全半角/大小写/空白/Markdown 语法差异折叠', () => {
    expect(normalizeForMatch('ＡｂＣ １２３')).toBe(normalizeForMatch('abc 123'));
    expect(normalizeForMatch('[链接](http://x) 文本')).toContain(normalizeForMatch('文本'));
    expect(normalizeForMatch('第一、二条')).toBe(normalizeForMatch('第一二条'));
  });

  it('数值上下文符号保留（全角折叠；逗号小数点在数值间保留）', () => {
    expect(normalizeForMatch('１０００')).toBe('1000');
    expect(normalizeForMatch('1,000')).toBe('1,000');
    expect(normalizeForMatch('50％')).toBe('50%');
  });
});

describe('findTextMatches 匹配', () => {
  it('唯一命中定位；多命中全部返回', () => {
    const text = '_alpha_ **beta**  alpha';
    expect(findTextMatches(text, 'alpha')).toHaveLength(2);
    const hit = findInText(text, 'beta');
    expect(hit).toEqual({ start: 10, end: 14 });
  });

  it('引用数字不得作为其他数字的前后缀命中', () => {
    expect(findTextMatches('v12 v123', '123')).toHaveLength(1);
  });
});

describe('parseSourceLocators 容错', () => {
  it('丢弃畸形条目与非法 bbox；合法保留', () => {
    const parsed = parseSourceLocators([
      { type: 'text', page_no: 2, line_bboxes: [[10, 10, 60, 20]] },
      { type: 'text' }, // 缺页号
      { type: 'text', page_no: 1, line_bboxes: [[60, 10, 10, 20]] }, // 退化矩形
      'junk',
    ]);
    // 缺页号条目丢弃；退化 bbox 条目保留 locator 但剥离 line_bboxes（WeKnora 同款）
    expect(parsed).toHaveLength(2);
    expect(parsed[0]!.page_no).toBe(2);
    expect(parsed[1]!.line_bboxes).toBeUndefined();
  });
});

describe('sourceQuoteText', () => {
  it('剥离 Markdown 链接与 HTML 标签', () => {
    expect(sourceQuoteText('[文字](http://x) <b>粗体</b>').trim()).toBe('文字'.padEnd(4) + '粗体'.trimStart());
  });

  it('剥离行首有序列表 marker（ol 序号在渲染 DOM 中不产出文本）', () => {
    // 序号剥离后归一化域与无序号文本一致（1./2、/3) 三种 marker）
    expect(normalizeForMatch(sourceQuoteText('1. 第一项\n2、第二项\n3) 第三项'))).toBe(normalizeForMatch('第一项第二项第三项'));
    // 标题行内编号不受影响（行首是 # 不是数字）
    expect(sourceQuoteText('### 2.4 需求范围').trim()).toBe('### 2.4 需求范围');
    // 正文数字非行首 marker 不剥离
    expect(sourceQuoteText('值 VM5.0-B3359P30H500')).toContain('VM5.0');
  });
});

describe('resolvePdfSource 裁决链', () => {
  const pageTextOf = (pages: string[]) => async (page: number) => pages[page - 1] ?? '';

  it('bbox 存在 → block 级目标，页码即锚页', async () => {
    const res = await resolvePdfSource({
      locators: [{ type: 'text', page_no: 2, line_bboxes: [[10, 10, 60, 20]], quote: '第二页内容' }],
      quotes: ['第二页内容'],
    }, 3, pageTextOf(['一', '第二页内容', '三']));
    expect(res.targets).toHaveLength(1);
    expect(res.targets[0]).toMatchObject({ page: 2, granularity: 'block' });
  });

  it('页码错误（quote 不在该页）→ 全文重校验定位到真实页', async () => {
    const res = await resolvePdfSource({
      locators: [{ type: 'text', page_no: 1, quote: '独一句的内容' }],
      quotes: ['独一句的内容'],
      scope: '独一句的内容',
    }, 3, pageTextOf(['无关', '无关', '前言 独一句的内容 后记']));
    expect(res.reason).toBeUndefined();
    expect(res.targets[0]).toMatchObject({ page: 3, granularity: 'text' });
  });

  it('锚页无命中且全文多处出现 → ambiguous，不猜', async () => {
    const res = await resolvePdfSource({
      locators: [{ type: 'text', page_no: 1, quote: '重复句子' }],
      quotes: ['重复句子'],
      scope: '重复句子',
    }, 2, pageTextOf(['无关内容', '重复句子 x', '重复句子 y'].slice(0, 2)));
    // 3 页：页1 无关、页2/3 各一处 → 全文匹配 2 处 → ambiguous
    const res3 = await resolvePdfSource({
      locators: [{ type: 'text', page_no: 1, quote: '重复句子' }],
      quotes: ['重复句子'],
      scope: '重复句子',
    }, 3, pageTextOf(['无关内容', '重复句子 x', '重复句子 y']));
    expect(res3.reason).toBe('ambiguous');
    // WeKnora 同款：保留未验证的页级目标但标注 ambiguous（不猜唯一命中）
    expect(res3.targets).toEqual([{ page: 1, granularity: 'page' }]);
    // 对照组：全文仅一处命中时正常重定位（2 页场景）
    expect(res.targets[0]).toMatchObject({ page: 2, granularity: 'text' });
  });
});

describe('findPartialTextRange 按行部分命中', () => {
  function container(children: string[]): HTMLElement {
    const root = document.createElement('div');
    for (const text of children) {
      const p = document.createElement('p');
      p.textContent = text;
      root.appendChild(p);
    }
    document.body.appendChild(root);
    return root;
  }

  it('quote 携带 DOM 不存在的行（切分器重复表头）时取最长连续行段', () => {
    const root = container(['表头A 表头B', '行一内容', '行二内容', '行三内容']);
    // 分块正文 = 重复表头 + 后续行——整段匹配断裂，部分命中应覆盖 3 行正文
    const quote = '| 表头A | 表头B |\n行一内容\n行二内容\n行三内容';
    const range = findPartialTextRange(root, quote);
    expect(range).not.toBeNull();
    expect(range!.toString()).toContain('行二内容');
    root.remove();
  });

  it('整段可直接命中时与 findTextRange 等价', () => {
    const root = container(['前文', '目标段落内容', '后文']);
    const range = findPartialTextRange(root, '前文\n目标段落内容\n后文');
    expect(range!.toString()).toContain('目标段落内容');
    root.remove();
  });

  it('单行重复表头自身不构成命中（至少 2 行防误高亮）', () => {
    const root = container(['表头A 表头B', '无关正文一', '无关正文二']);
    const range = findPartialTextRange(root, '| 表头A | 表头B |');
    expect(range).toBeNull();
    root.remove();
  });
});
