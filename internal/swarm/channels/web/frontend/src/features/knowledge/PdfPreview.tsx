// PdfPreview pdf.js 自定义渲染层（31.5f 升级为 WeKnora 同款定位裁决链）：
// blob URL 加载 → resolvePdfSource 裁决（bbox block 级 / quote 文本级 / 整页降级 /
// 全文重校验防错页 / ambiguous 提示）→ 高亮层渲染 + 文字层逐字形定位。
import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { PDFDocumentProxy } from 'pdfjs-dist';
import { toViewportRect } from './locatorsPresentation';
import { resolvePdfSource, mergeSourceRects } from '../../utils/sourceLocate/pdfSourceLocate';
import { findTextMatches } from '../../utils/sourceLocate/sourceLocator';
import type { PdfResolution, SourceRect } from '../../utils/sourceLocate/pdfSourceLocate';
import { parseSourceLocators } from '../../utils/sourceLocate/sourceLocator';
import type { SourceLocateRequest } from '../../utils/sourceLocate/sourceLocator';
import type { KBSourceLocator } from './locatorsPresentation';

// PdfPreviewProps 预览入参
interface PdfPreviewProps {
  blobUrl: string;
  locators: KBSourceLocator[];
  // scope 被引分块正文（quote 校验兜底用；缺省用 locators 的 quote）
  scope?: string;
  // sentence 答案句收窄（WeKnora SourceLocateRequest.sentence 对应物）
  sentence?: string;
  // onOpenDetail 片段详情入口（DocLocateView 头部「片段详情」按钮）
  onOpenDetail?: () => void;
  // embedded 内嵌模式（31.5g DocContentPanel 预览视图）：去全屏壳，填满父容器
  embedded?: boolean;
  onClose: () => void;
}

// PdfHighlightRect 高亮矩形（viewport 像素坐标）
export interface PdfHighlightRect {
  left: number;
  top: number;
  width: number;
  height: number;
}

// computeHighlights bbox → viewport 矩形（纯函数，单测覆盖）
export function computeHighlights(
  bboxes: number[][],
  viewport: { convertToViewportPoint: (x: number, y: number) => number[] },
): PdfHighlightRect[] {
  return bboxes.map((b) => toViewportRect(b, viewport));
}

// PageGlyph 页文字层字形条目（文本级高亮矩形源）
type PageGlyph = { text: string; rect: SourceRect };

// extractPageText pdf.js 文字层 → 页文本 + 字形矩形（文本级 quote 定位消费）
async function extractPageText(page: { getTextContent: () => Promise<{ items: unknown[] }>; getViewport?: (o: { scale: number }) => { width: number; height: number } }): Promise<{ text: string; glyphs: PageGlyph[] }> {
  const content = await page.getTextContent();
  let text = '';
  const glyphs: PageGlyph[] = [];
  for (const item of content.items as Array<{ str?: string; transform?: number[]; width?: number; height?: number }>) {
    if (!item.str || !item.transform) continue;
    const [, , , d, e, f] = item.transform;
    const w = item.width ?? 0;
    const h = Math.abs(d) || 10;
    // 字形矩形（PDF points，左上原点 y 向下）：transform 是基线原点，上移字高
    const rect: SourceRect = { left: e, top: f - h * 0.85, width: w, height: h * 1.15 };
    glyphs.push({ text: item.str, rect });
    text += item.str;
    // 文本项之间补空格分隔（与 textHitsInGlyphs 的游标推进一致）
    if (!item.str.endsWith(' ')) text += ' ';
  }
  return { text: text.replace(/\s+$/, ''), glyphs };
}

// textHitsInGlyphs quote 在字形序列的矩形切片：quote 经归一化匹配定位到页
// 文本区间（与 extractPageText 拼接口径一致），覆盖区间内的字形矩形收集后
// 行级合并（occurrence 指定第 N 次出现，防重复句取首个）
function textHitsInGlyphs(info: { text: string; glyphs: PageGlyph[] }, quote: string, occurrence: number): SourceRect[] {
  const hits = findTextMatches(info.text, quote);
  const hit = hits[occurrence] ?? hits[0];
  if (!hit) return [];
  const rects: SourceRect[] = [];
  let cursor = 0;
  for (const g of info.glyphs) {
    const gs = cursor;
    const ge = cursor + g.text.length;
    cursor = ge + 1; // 分隔空格与 extractPageText 一致
    if (ge <= hit.start || gs >= hit.end) continue;
    rects.push(g.rect);
  }
  return rects;
}

export function PdfPreview({ blobUrl, locators, scope, sentence, onOpenDetail, embedded, onClose }: PdfPreviewProps) {
  const { t } = useTranslation();
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const [pageNo, setPageNo] = useState(1);
  const [numPages, setNumPages] = useState(0);
  const [highlights, setHighlights] = useState<PdfHighlightRect[]>([]);
  const [resolution, setResolution] = useState<PdfResolution | null>(null);
  const [error, setError] = useState('');
  // docRef 承载 pdfjs PDFDocumentProxy（运行时对象来自懒加载的 pdfjs-dist）
  const docRef = useRef<PDFDocumentProxy | null>(null);
  // glyphCache 页文字层缓存（页号 → 文本+字形矩形）
  const glyphCache = useRef<Map<number, { text: string; glyphs: PageGlyph[] }>>(new Map());
  // getText 页文本提取（缓存）
  const getText = useCallback(async (page: number): Promise<string> => {
    const doc = docRef.current;
    if (!doc) return '';
    const cached = glyphCache.current.get(page);
    if (cached) return cached.text;
    const p = await doc.getPage(page);
    const info = await extractPageText(p);
    glyphCache.current.set(page, info);
    return info.text;
  }, []);

  // resolve 定位裁决：doc 加载后一次执行（WeKnora resolvePdfSource 语义）
  const resolve = useCallback(async (doc: PDFDocumentProxy) => {
    const request: SourceLocateRequest = {
      locators: parseSourceLocators(locators),
      quotes: locators.map((l) => l.quote || '').filter(Boolean),
      scope: scope || locators.map((l) => l.quote || '').join('\n') || undefined,
      sentence,
    };
    const res = await resolvePdfSource(request, doc.numPages, getText);
    if (res.reason === 'cancelled' || res.reason === 'unavailable') {
      setResolution(res);
      return;
    }
    setResolution(res);
    const first = res.targets[0];
    if (first) setPageNo(first.page);
  }, [locators, scope, sentence, getText]);

  // loadPage 渲染当前页 + 高亮
  const loadPage = useCallback(async () => {
    const canvas = canvasRef.current;
    const doc = docRef.current;
    if (!canvas || !doc) return;
    try {
      const page = await doc.getPage(pageNo);
      const scale = 1.5;
      const viewport = page.getViewport({ scale });
      canvas.width = viewport.width;
      canvas.height = viewport.height;
      const canvasContext = canvas.getContext('2d');
      if (!canvasContext) throw new Error('canvas 2d context 不可用');
      await page.render({ canvasContext, viewport, canvas }).promise;
      // block 级：bbox → viewport 矩形；text 级：quote 在字形层定位 → 行合并
      const rects: PdfHighlightRect[] = [];
      for (const target of resolution?.targets ?? []) {
        if (target.page !== pageNo) continue;
        if (target.granularity === 'block' && target.bbox) {
          rects.push(...computeHighlights(target.bbox, viewport));
        } else if (target.granularity === 'text' && target.quote) {
          const info = glyphCache.current.get(pageNo) ?? await extractPageText(page);
          glyphCache.current.set(pageNo, info);
          const hits = textHitsInGlyphs(info, target.quote, target.occurrence ?? 0);
          const viewportRects = hits.map((r) => ({
            left: r.left * scale,
            top: r.top * scale,
            width: r.width * scale,
            height: r.height * scale,
          }));
          rects.push(...mergeSourceRects(viewportRects).map((r) => ({ left: r.left, top: r.top, width: r.width, height: r.height })));
        }
      }
      setHighlights(rects);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [pageNo, resolution]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const pdfjs = await import('pdfjs-dist');
        pdfjs.GlobalWorkerOptions.workerSrc = new URL('pdfjs-dist/build/pdf.worker.min.mjs', import.meta.url).toString();
        const doc = await pdfjs.getDocument({ url: blobUrl }).promise;
        if (cancelled) return;
        docRef.current = doc;
        setNumPages(doc.numPages);
        await resolve(doc);
      } catch (e) {
        if (!cancelled) setError(e instanceof Error ? e.message : String(e));
      }
    })();
    return () => { cancelled = true; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [blobUrl]);

  useEffect(() => {
    if (docRef.current) void loadPage();
  }, [docRef.current, loadPage]);

  const reasonLabel = resolution?.reason === 'ambiguous'
    ? t('knowledge.locateAmbiguous')
    : resolution?.reason === 'missing'
      ? t('knowledge.locateMissing')
      : resolution?.reason === 'partial'
        ? t('knowledge.locatePartial')
        : '';

  return (
    <div
      className={embedded ? 'pdf-preview flex min-h-0 flex-1 flex-col' : 'pdf-preview fixed inset-0 z-50 flex flex-col bg-black/60'}
      data-testid="pdf-preview"
      data-embedded={embedded || undefined}
    >
      <div className="pdf-preview__bar flex items-center gap-2 border-b bg-white px-3 py-1.5 text-xs dark:bg-gray-900">
        <button type="button" className="rounded border px-2 py-0.5" data-testid="pdf-prev-page" disabled={pageNo <= 1} onClick={() => setPageNo(pageNo - 1)}>
          {t('knowledge.prev')}
        </button>
        <span data-testid="pdf-page-indicator">{pageNo} / {numPages}</span>
        <button type="button" className="rounded border px-2 py-0.5" data-testid="pdf-next-page" disabled={pageNo >= numPages} onClick={() => setPageNo(pageNo + 1)}>
          {t('knowledge.next')}
        </button>
        {reasonLabel && <span className="rounded bg-orange-100 px-1.5 py-0.5 text-orange-700" data-testid="pdf-locate-reason">{reasonLabel}</span>}
        {onOpenDetail && (
          <button type="button" className="rounded border px-2 py-0.5" data-testid="doc-locate-detail" onClick={onOpenDetail}>
            {t('knowledge.chunkDetailTitle')}
          </button>
        )}
        <button type="button" className="ml-auto rounded border px-2 py-0.5" data-testid="pdf-close" onClick={onClose}>
          {t('knowledge.close')}
        </button>
      </div>
      {error && <div className="pdf-preview__error bg-white px-3 py-1 text-xs text-red-500" data-testid="pdf-preview-error">{error}</div>}
      <div className="pdf-preview__body flex-1 overflow-auto p-3">
        <div className="pdf-preview__canvas relative mx-auto" data-testid="pdf-canvas-wrap">
          <canvas ref={canvasRef} data-testid="pdf-canvas" />
          {highlights.map((h, i) => (
            <div
              key={i} className="pdf-preview__highlight absolute bg-yellow-300/40 border border-yellow-500"
              data-testid={`pdf-highlight-${i}`}
              style={{ left: h.left, top: h.top, width: h.width, height: h.height }}
            />
          ))}
        </div>
      </div>
    </div>
  );
}
