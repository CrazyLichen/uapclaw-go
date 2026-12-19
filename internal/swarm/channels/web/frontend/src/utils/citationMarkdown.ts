/**
 * citationMarkdown —— KB 引用标签的 markdown 预处理。
 * 移植 Tencent/WeKnora frontend/src/utils/citationMarkdown.ts 子集
 * （MIT License；2026-12-30 抓取）：stripIncompleteCitationTag 逐字 +
 * preprocessCitationTags 的 <kb> 分支（<web>/[[wiki]] 分支本仓无消费源，
 * 偏差 D-KB-T-4 不移植）。输出形态差异：WK 产 HTML citation span（其渲染
 * 管线吃 raw HTML），本仓 MarkdownRenderer 无 rehype-raw，改为 markdown
 * 链接 `kb-cite://` 形态，由 MarkdownLink 组件渲染引用徽标——语义等价
 * （doc 文案 + data-chunk-id/kb-id 供溯源点击）。
 */

/** Self-closing or unclosed `<kb/>` / `<web/>` tags from model output. */
export const KB_WEB_TAG_RE = /<(?:kb|web)\b[^>]*?\s*\/?>/g;
const KB_TAG_ATTR_RE = /<kb\b([^>]*?)\s*\/?>/g;

const ATTRIBUTE_REGEX = /([\w-]+)\s*=\s*"([^"]*)"/g;

/**
 * Hide a citation tag while the typewriter has only emitted part of it.
 *
 * Without this guard, Markdown renders the leading `<` as ordinary text until
 * the closing `>` arrives. Only the unfinished tail is removed; a complete tag
 * continues through the normal citation pipeline.
 */
export function stripIncompleteCitationTag(content: string): string {
  if (!content) return content;

  const start = content.lastIndexOf('<');
  if (start < 0) return content;

  const tail = content.slice(start);
  if (tail.includes('>')) return content;

  const isCitationPrefix = tail === '<'
    || /^<k(?:b(?:\s[\s\S]*)?)?$/i.test(tail)
    || /^<w(?:e(?:b(?:\s[\s\S]*)?)?)?$/i.test(tail);

  return isCitationPrefix ? content.slice(0, start) : content;
}

function parseTagAttributes(attrString: string): Record<string, string> {
  const attributes: Record<string, string> = {};
  if (!attrString) return attributes;
  ATTRIBUTE_REGEX.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = ATTRIBUTE_REGEX.exec(attrString)) !== null) {
    attributes[match[1]] = match[2].replace(/&(amp|quot|apos|lt|gt|#39|#34);/g, (_, entity: string) =>
      ({ amp: '&', quot: '"', apos: "'", lt: '<', gt: '>', '#39': "'", '#34': '"' })[entity] || _);
  }
  return attributes;
}

function escapeMarkdownText(text: string): string {
  return String(text)
    .replace(/\\/g, '\\\\')
    .replace(/\[/g, '\\[')
    .replace(/\]/g, '\\]');
}

/** kb-cite:// 链接 scheme（chunk_id 载荷；kb_id/doc 作 query 供徽标渲染） */
export const KB_CITE_SCHEME = 'kb-cite://';

export function parseKbCiteHref(href: string | undefined): { chunkId: string; kbId: string; doc: string } | undefined {
  if (!href?.startsWith(KB_CITE_SCHEME)) return undefined;
  const rest = href.slice(KB_CITE_SCHEME.length);
  const qIdx = rest.indexOf('?');
  const chunkId = qIdx >= 0 ? rest.slice(0, qIdx) : rest;
  if (!chunkId) return undefined;
  const attrs = new URLSearchParams(qIdx >= 0 ? rest.slice(qIdx + 1) : '');
  return { chunkId, kbId: attrs.get('kb_id') ?? '', doc: attrs.get('doc') ?? '' };
}

/**
 * Convert <kb/> tags into kb-cite:// markdown links（WK preprocessCitationTags
 * 的 <kb> 分支：doc/chunk_id 必填，缺失丢弃；html 实体解码对齐）。
 */
export function preprocessKbCitationTags(contentStr: string): string {
  if (!contentStr?.trim()) return '';

  return contentStr.replace(KB_TAG_ATTR_RE, (_m, attrString: string) => {
    const attrs = parseTagAttributes(attrString);
    const doc = attrs.doc || '';
    const rawChunkId = attrs.chunk_id || attrs.chunkId || '';
    const kbId = attrs.kb_id || attrs.kbId || '';
    if (!doc || !rawChunkId) return '';

    const safeDoc = escapeMarkdownText(doc);
    const query = `kb_id=${encodeURIComponent(kbId)}&doc=${encodeURIComponent(doc)}`;
    return `[${safeDoc}](${KB_CITE_SCHEME}${encodeURIComponent(rawChunkId)}?${query})`;
  });
}
