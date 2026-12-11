import { useEffect, useRef, useState } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { findTextRange, highlightRanges, scrollRectIntoContainer } from '../../utils/sourceLocate/sourceLocatorDom';
import { sourceQuoteText } from '../../utils/sourceLocate/sourceLocator';
import type { KBSourceLocator } from '../../utils/sourceLocate/sourceLocator';

type DocxPreviewState = 'loading' | 'ready' | 'error';

const DOCX_PAGE_CLASS = 'docx-artifact-page';

// DocxPreviewProps 入参（31.5f：locateQuotes quote 归一化匹配兜底；
// locateLocators paragraph 段落号主锚——对齐 WeKnora locateDocx：
// 段落号索引渲染块 + quote 块级复核 + 全局 quote 兜底）
export function DocxPreview({ url, title, locateQuotes, locateLocators }: {
  url: string;
  title: string;
  locateQuotes?: string[];
  locateLocators?: KBSourceLocator[];
}) {
  // locateCleanup 引用高亮清理（quote 命中 → CSS Highlight/降级 <mark> + 滚动）
  const locateCleanupRef = useRef<(() => void) | null>(null);
  const { t } = useTranslation();
  const bodyRef = useRef<HTMLDivElement>(null);
  const styleRef = useRef<HTMLDivElement>(null);
  const [state, setState] = useState<DocxPreviewState>('loading');

  useEffect(() => {
    const body = bodyRef.current;
    const styleHost = styleRef.current;
    if (!body || !styleHost) return;

    const abortController = new AbortController();
    let cancelled = false;
    body.replaceChildren();
    styleHost.replaceChildren();
    setState('loading');

    const handleLinkClick = (event: MouseEvent) => {
      if (!(event.target instanceof Element)) return;
      const anchor = event.target.closest('a[href]');
      if (!anchor) return;
      event.preventDefault();
      const href = anchor.getAttribute('href');
      if (!href) return;

      if (href.startsWith('#')) {
        const target = body.querySelector(`[id="${CSS.escape(href.slice(1))}"]`);
        target?.scrollIntoView({ behavior: 'smooth', block: 'start' });
        return;
      }
      if (/^(https?:|mailto:|tel:)/i.test(href)) {
        window.open(href, '_blank', 'noopener,noreferrer');
      }
    };
    body.addEventListener('click', handleLinkClick);

    void fetch(url, { cache: 'no-store', signal: abortController.signal })
      .then(async response => {
        const contentType = (response.headers.get('content-type') ?? '').toLowerCase();
        if (!response.ok || contentType.includes('text/html')) {
          throw new Error(`DOCX request failed with HTTP ${response.status}`);
        }
        return response.arrayBuffer();
      })
      .then(async content => {
        if (cancelled) return;
        const { renderAsync } = await import('docx-preview');
        if (cancelled) return;
        await renderAsync(content, body, styleHost, {
          className: DOCX_PAGE_CLASS,
          inWrapper: true,
          breakPages: true,
          ignoreHeight: false,
          ignoreWidth: false,
          renderHeaders: true,
          renderFooters: true,
          renderFootnotes: true,
          renderEndnotes: true,
          useBase64URL: true,
        });
        // docx-preview 注入的默认样式：wrapper 带 30px padding、灰色背景与 align-items: center，页面带 box-shadow。
        // wrapper 是块级元素，宽度被限制为容器宽度，会带来两个布局问题（均与默认视觉样式无关，予以保留）：
        // 1) 页面是固定像素宽度（如 A4 约 794px），容器更窄时 align-items: center 让页面左右对称溢出，
        //    左侧溢出部分 scrollLeft 永远滚不到而被持续裁剪；safe center 在溢出时回退为起始对齐，
        //    保证全部内容都能横向滚动到达（不支持的浏览器忽略此赋值，维持库默认行为）。
        // 2) 可滚动区域比 wrapper 宽时，padding-right 与灰色背景都到不了滚动区域右缘，
        //    造成“左有 padding 右没有”、底部灰色背景铺不满；min-width: max-content 让 wrapper
        //    完整覆盖内容宽度（页面宽 + 两侧 padding），右侧 padding 与背景随之铺满整个滚动区域。
        const wrapper = body.querySelector<HTMLElement>(`.${DOCX_PAGE_CLASS}-wrapper`);
        if (wrapper) {
          wrapper.style.alignItems = 'safe center';
          wrapper.style.minWidth = 'max-content';
        }
        if (!cancelled) setState('ready');
      })
      .catch(error => {
        if (abortController.signal.aborted || cancelled) return;
        console.error('Failed to render DOCX preview', error);
        setState('error');
      });

    return () => {
      cancelled = true;
      abortController.abort();
      body.removeEventListener('click', handleLinkClick);
      body.replaceChildren();
      styleHost.replaceChildren();
    };
  }, [url]);

  // 31.5f：原文定位——渲染完成后按 locator 落位 + quote 匹配兜底。
  // paragraph 锚主路径（对齐 WeKnora locateDocx）：段落号 → 渲染块（P/TABLE）
  // → quote 块级复核（分页拆分/序号漂移时全局复核），quote 命中才收窄，
  // 无 quote 高亮整块；paragraph 锚全部落空再走 locateQuotes 归一化匹配。
  useEffect(() => {
    const body = bodyRef.current;
    if (!body || state !== 'ready') return;
    locateCleanupRef.current?.();
    locateCleanupRef.current = null;
    // 对齐 WeKnora locateDocx：只消费 mapping==='exact' 的块锚（未精确
    // 对齐的锚退 quote 兜底路径）
    const paraLocs = (locateLocators ?? []).filter(l =>
      l.type === 'docx' && l.mapping === 'exact' && Number.isSafeInteger(l.block) && (l.block ?? 0) >= 1);
    if (paraLocs.length) {
      const blocks = docxBlockElements(body);
      const ranges: Range[] = [];
      for (const loc of paraLocs) {
        const el = blocks[(loc.block ?? 1) - 1];
        const quote = sourceQuoteText(loc.quote || '');
        // 2026-12-12：quote 落空回退整块高亮（对齐 WeKnora locateDocx 的
        // missed→partial 语义：块号锚仍有效时至少整块定位，不因 quote 复核
        // 失败而丢失高亮）。区间求交 locator 的 quote 可能是跨块切片（含
        // markdown 表格文本，与 docx-preview DOM 不匹配），块级与全局复核
        // 都会落空——此时整块兜底是唯一可用定位。
        let region = quote
          ? (el ? findTextRange(el, quote) : null) || findTextRange(body, quote)
          : null;
        if (!region && el) region = wholeBlockRange(el);
        if (region) ranges.push(region);
      }
      if (ranges.length) {
        locateCleanupRef.current = highlightRanges(ranges);
        scrollRectIntoContainer(body, ranges[0].getBoundingClientRect());
        return () => {
          locateCleanupRef.current?.();
          locateCleanupRef.current = null;
        };
      }
    }
    // 兜底：quote 归一化匹配段落 DOM（WeKnora locateQuote 同语义）
    let range: Range | null = null;
    for (const quote of locateQuotes ?? []) {
      range = findTextRange(body, quote);
      if (range) break;
    }
    if (!range) return;
    locateCleanupRef.current = highlightRanges([range]);
    scrollRectIntoContainer(body, range.getBoundingClientRect());
    return () => {
      locateCleanupRef.current?.();
      locateCleanupRef.current = null;
    };
  }, [state, locateQuotes, locateLocators]);

  return (
    <div className="relative flex h-full min-h-0 w-full flex-col" aria-label={title} data-testid="artifact-docx-preview">
      <div ref={styleRef} className="shrink-0" />
      <div ref={bodyRef} className="min-h-0 flex-1 overflow-auto bg-secondary" />
      {state === 'loading' && (
        <div className="absolute inset-0 flex items-center justify-center gap-2 bg-secondary text-sm text-text-muted" data-testid="artifact-docx-preview-overlay" data-variant="loading">
          <LoaderCircle className="animate-spin" size={16} />
          {t('common.loading')}
        </div>
      )}
      {state === 'error' && (
        <div className="absolute inset-0 flex items-center justify-center bg-secondary p-6 text-sm text-danger" role="alert" data-testid="artifact-docx-preview-overlay" data-variant="error">
          {t('artifacts.docxPreviewFailed')}
        </div>
      )}
    </div>
  );
}

// docxBlockElements 渲染块序列（对齐 WeKnora locateDocx：section>article 的
// P/TABLE 子元素按文档序；docx-preview 版本结构差异时回退 body 下全部 P/TABLE）
function docxBlockElements(root: HTMLElement): Element[] {
  const sections = Array.from(root.querySelectorAll('section > article'));
  const blocks = sections.flatMap(article =>
    Array.from(article.children).filter(c => c.tagName === 'P' || c.tagName === 'TABLE'));
  if (blocks.length) return blocks;
  return Array.from(root.querySelectorAll('p, table'));
}

// wholeBlockRange 整块内容 Range（locator 无 quote 时高亮整块）
function wholeBlockRange(el: Element): Range {
  const doc = el.ownerDocument || document;
  const range = doc.createRange();
  range.selectNodeContents(el);
  return range;
}
