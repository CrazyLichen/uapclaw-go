// sourceLocator.ts 原文定位匹配核心（31.5f 一比一移植 WeKnora
// frontend/src/utils/sourceLocator.ts，适配本仓 locator schema：
// pdf 锚为 page_no + line_bboxes（PDF points），txt/md 为 char_start/end，
// docx 为 block（2026-12-12 对齐 WeKnora SourceLocatorDocx：type "docx" +
// block 字段 + mapping/partial），pptx 为 slide，xlsx/csv 为 sheet + row_start/row_end）。
//
// 归一化口径与 WeKnora 后端对齐器一致：保留字母/数字/数值符号，NFKC 折叠
// 大小写与全半角——Markdown 语法、空白与标点差异不破坏匹配。

// KBSourceLocator 单条定位（对齐 internal/common/sourceloc json tag）
export interface KBSourceLocator {
  type: string;
  page_no?: number;
  line_bboxes?: number[][]; // [x0, y0, x1, y1] PDF points（左上原点，y 向下）
  block?: number;
  mapping?: string;
  partial?: boolean;
  char_start?: number;
  char_end?: number;
  slide?: number;
  sheet?: string;
  row_start?: number;
  row_end?: number;
  quote?: string;
}

// SourceLocateRequest 定位裁决请求（对齐 WeKnora SourceLocateRequest 子集：
// locators 待呈现锚（最相关在前）；quotes 无锚时的匹配文本；sentence 支撑句
// 收窄粗锚；scope 被引分块正文（限定收窄匹配范围）；unavailable=查看器不可用）
export type SourceLocateRequest = {
  locators: KBSourceLocator[];
  quotes: string[];
  token?: number;
  sentence?: string;
  scope?: string;
  unavailable?: boolean;
}

// ──────────────────────────── 归一化 ────────────────────────────

const LETTER_OR_DIGIT = /[\p{L}\p{N}]/u;
const GRAPHEMES = typeof Intl.Segmenter === 'function'
  ? new Intl.Segmenter(undefined, { granularity: 'grapheme' })
  : undefined;

// normalizationSpans 字素级归一化跨度（NFC 组合字符保持与基字符合并）
function* normalizationSpans(raw: string): Iterable<{ segment: string; index: number }> {
  if (GRAPHEMES) {
    yield* GRAPHEMES.segment(raw);
    return;
  }
  let segment = '', index = 0;
  for (const ch of raw) {
    if (segment && !/\p{M}/u.test(ch)) {
      const boundary = segment.normalize('NFC') + ch.normalize('NFC');
      if (boundary.normalize('NFC') === boundary) {
        yield { segment, index };
        index += segment.length;
        segment = '';
      }
    }
    segment += ch;
  }
  if (segment) yield { segment, index };
}

// foldChar 非字母数字折叠为空（分隔符），字母数字 NFKC 小写
export function foldChar(ch: string): string {
  if (!LETTER_OR_DIGIT.test(ch)) return '';
  return ch.normalize('NFKC').toLowerCase();
}

// normalizeForMatch 布局差异归一化（保留数字与比较符）
export function normalizeForMatch(text: string): string {
  return normalizeWithPositions(text).norm;
}

// normalizeWithPositions 归一化 + 原文 UTF-16 位置映射
export function normalizeWithPositions(text: string): { norm: string; pos: number[]; endPos: number[] } {
  const raw = String(text || '');
  const canonical = raw.normalize('NFC');
  const chars = Array.from(canonical);
  const starts: number[] = [], ends: number[] = [];
  if (canonical !== raw || /\p{M}/u.test(raw)) {
    for (const { segment, index } of normalizationSpans(raw)) {
      const length = Array.from(segment.normalize('NFC')).length;
      for (let j = 0; j < length; j++) {
        starts.push(index);
        ends.push(index + segment.length);
      }
    }
  }
  let norm = '';
  const pos: number[] = [], endPos: number[] = [];
  let offset = 0;
  for (let i = 0; i < chars.length; i++) {
    const ch = chars[i]!;
    const value = ch.normalize('NFKC');
    const digit = (v: string | undefined) => !!v && /^\p{N}$/u.test(v.normalize('NFKC'));
    let folded = foldChar(ch);
    // 数值上下文中的符号保留（1,000 / 3.14 / -5 / 50% / a>=b），其余折叠
    if (/^[.,/:+−%‰<>=≤≥≠-]$/u.test(value)) {
      let before = i - 1, after = i + 1;
      while (before >= 0 && /^[ \t]$/.test(chars[before]!)) before--;
      while (after < chars.length && /^[ \t]$/.test(chars[after]!)) after++;
      const prev = digit(chars[before]), next = digit(chars[after]);
      const symbol = (/[.,/:]/.test(value) && prev && next) ||
        (/^[+−-]$/.test(value) && next) || (/^[%‰]$/.test(value) && prev) || /^[<>=≤≥≠]$/.test(value);
      if (symbol) folded = value.replace('−', '-');
    }
    norm += folded;
    // 偏移量全程 UTF-16（含增补平面字符）
    for (let j = 0; j < folded.length; j++) {
      pos.push(starts[i] ?? offset);
      endPos.push(ends[i] ?? offset + ch.length);
    }
    offset += ch.length;
  }
  return { norm, pos, endPos };
}

// ──────────────────────────── 匹配 ────────────────────────────

// NormalizedMatch 归一化域匹配（UTF-16 偏移经 pos/endPos 映射回原文）
export type NormalizedMatch = { start: number; end: number; score: number };
export type TextMatch = { start: number; end: number };

// findNormalizedMatches 全部精确候选（调用方必须先消歧再选取；引用数字
// 不得作为其他数字的前后缀命中）
export function findNormalizedMatches(haystack: string, quote: string): NormalizedMatch[] {
  let needle = normalizeForMatch(quote);
  if (needle.length < 2 || !haystack) return [];
  const search = (key: string) => {
    const matches: NormalizedMatch[] = [];
    const first = Array.from(key)[0]!, last = Array.from(key).at(-1)!;
    for (let from = 0; from <= haystack.length - key.length;) {
      const at = haystack.indexOf(key, from);
      if (at < 0) break;
      const end = at + key.length;
      const before = haystack.slice(Math.max(0, at - 2), at), after = haystack.slice(end, end + 2);
      const startsInsideNumber = /\p{N}/u.test(first) && /[\p{N}.,:/+−-]$/u.test(before);
      const endsInsideNumber = /\p{N}/u.test(last) && /^[\p{N}.,:/%‰]/u.test(after);
      if (!startsInsideNumber && !endsInsideNumber) matches.push({ start: at, end, score: 1 });
      from = at + 1;
    }
    return matches;
  };
  const exact = search(needle);
  if (exact.length) return exact;
  // 渲染器可能丢列表序号标签——唯一容忍的前缀差异；绝不延长短模糊锚
  const withoutLabel = quote.replace(/^\s*[（(][一二三四五六七八九十百\d]+[)）]\s*/u, '');
  if (withoutLabel === quote) return [];
  needle = normalizeForMatch(withoutLabel);
  return needle.length >= 8 ? search(needle) : [];
}

// findNormalized 唯一命中才返回（多命中=歧义，交调用方裁决）
export function findNormalized(haystack: string, quote: string): NormalizedMatch | null {
  const matches = findNormalizedMatches(haystack, quote);
  return matches.length === 1 ? matches[0]! : null;
}

// findTextMatches 原文域全匹配（映射回 UTF-16 偏移）
export function findTextMatches(text: string, quote: string): TextMatch[] {
  const { norm, pos, endPos } = normalizeWithPositions(text);
  return findNormalizedMatches(norm, quote).map((m) => ({
    start: pos[m.start]!,
    end: endPos[m.end - 1]!,
  }));
}

// findInText 唯一命中定位（UTF-16 偏移；多命中/无命中返回 null）
export function findInText(text: string, quote: string): { start: number; end: number } | null {
  const hits = findTextMatches(text, quote);
  return hits.length === 1 ? hits[0]! : null;
}

// ──────────────────────────── locator 解析 ────────────────────────────

// parseSourceLocators 容错解析 locators_json，丢弃畸形条目
export function parseSourceLocators(raw: unknown): KBSourceLocator[] {
  if (typeof raw === 'string') {
    try { raw = JSON.parse(raw); } catch { return []; }
  }
  if (!Array.isArray(raw)) return [];
  return raw.filter((item): item is KBSourceLocator => {
    if (!item || typeof item !== 'object' || typeof item.type !== 'string') return false;
    if (item.type === 'text' && (!Number.isSafeInteger(item.page_no) || (item.page_no ?? 0) < 1)) return false;
    return true;
  }).map((loc) => {
    if (loc.line_bboxes && !validSourceBoxes(loc.line_bboxes)) {
      const { line_bboxes: _drop, ...rest } = loc;
      return rest as KBSourceLocator;
    }
    return loc;
  });
}

// locatorPages pdf 锚目标页号（首见序去重）
export function locatorPages(locators: KBSourceLocator[]): number[] {
  const pages: number[] = [];
  for (const loc of locators) {
    if (loc.type === 'text' && loc.page_no && !pages.includes(loc.page_no)) pages.push(loc.page_no);
  }
  return pages;
}

// validSourceBoxes 行级矩形校验（PDF points：有限值、非负、x0<x2 / y0<y2）
export function validSourceBoxes(boxes: unknown): boxes is number[][] {
  return Array.isArray(boxes) && boxes.length > 0 && boxes.every((b) =>
    Array.isArray(b) && b.length === 4 &&
    b.every((n) => typeof n === 'number' && Number.isFinite(n) && n >= 0) &&
    b[0]! < b[2]! && b[1]! < b[3]!);
}

// sourceQuoteText 来源文本：剥离 Markdown 呈现语法（链接目的地/HTML 标签/
// 围栏语言标记）。围栏行（```json / ~~~ts 等）的语言标记在渲染 DOM 中不出现
// ——chunk 正文含代码块时 quote 归一化残留 lang token 致整段匹配断裂
// （31.5w-fix⑤ 实测：md 代码块 chunk 定位恒 miss）。
// 行首有序列表 marker（"1. " / "2、 "）同样剥离：渲染 DOM 中 <ol> 序号是
// CSS marker 不产出文本节点，quote 残留的 "1""2" 数字会让归一化整段断裂
// （md 渲染 DOM 匹配实测：文档流转说明块定位恒 miss）。标题行内的编号
// （"### 2.4 需求范围"）行首是 # 不是数字，不受影响。
export function sourceQuoteText(content: string): string {
  return String(content || '').replace(/^[ \t]*(```+|~~~+)[a-zA-Z0-9_+#.-]*[ \t]*$/gm, ' ')
    .replace(/^[ \t]*\d{1,3}[.、)）][ \t]*/gm, ' ')
    // markdown 引用块标记行首剥离：归一化对 `>…≤≥≠` 数值符号无条件保留
    // （WeKnora 原版口径），chunk 原文携带 "> **说明**" 引用标记时该字符
    // 在 quote 侧存活、渲染 DOM 无 `>`（blockquote 语法不产出文本）→
    // 归一化整段断裂（需求模板真文件实测 chunk 0 恒 miss）。
    // 仅行首剥离（行中 `a >= b` 不受影响），替换为空白对齐其余行规则。
    .replace(/^[ \t]*>{1,3}[ \t]?/gm, ' ')
    .replace(/!\[[^\]\n]*\]\([^\n)]*\)/g, ' ')
    .replace(/\[([^\]\n]+)\]\([^\n)]*\)/g, '$1')
    .replace(/<\/?[a-zA-Z][^>\n]*>/g, ' ')
    .replace(/&(#x[\da-f]+|#\d+|nbsp|amp|lt|gt|quot|apos);/gi, (raw, entity: string) => {
      const named: Record<string, string> = { nbsp: ' ', amp: '&', lt: '<', gt: '>', quot: '"', apos: "'" };
      if (!entity.startsWith('#')) return named[entity.toLowerCase()] || raw;
      const hex = entity[1]?.toLowerCase() === 'x';
      const point = Number.parseInt(entity.slice(hex ? 2 : 1), hex ? 16 : 10);
      return Number.isFinite(point) && point > 0 && point <= 0x10ffff ? String.fromCodePoint(point) : raw;
    })
    .trim();
}
