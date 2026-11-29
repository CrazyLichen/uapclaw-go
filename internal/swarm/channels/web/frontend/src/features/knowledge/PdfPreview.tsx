// PdfPreview pdf.js 自定义渲染层（30.8 spec §4.3）：
// blob URL 加载 → 指定页 canvas 渲染 → locators 行级 bbox 经 viewport 转换画半透明高亮。
// pdfjs-dist 路由级懒加载（React.lazy 由调用方承担）。
import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { PDFDocumentProxy } from 'pdfjs-dist';
import { pdfPageOf, pdfBBoxesOf, toViewportRect } from './locatorsPresentation';
import type { KBSourceLocator } from './locatorsPresentation';

// PdfPreviewProps 预览入参
interface PdfPreviewProps {
  blobUrl: string;
  locators: KBSourceLocator[];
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

export function PdfPreview({ blobUrl, locators, onClose }: PdfPreviewProps) {
  const { t } = useTranslation();
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const [pageNo, setPageNo] = useState(() => Math.max(1, pdfPageOf(locators)));
  const [numPages, setNumPages] = useState(0);
  const [highlights, setHighlights] = useState<PdfHighlightRect[]>([]);
  const [error, setError] = useState('');
  // docRef 承载 pdfjs PDFDocumentProxy（运行时对象来自懒加载的 pdfjs-dist）
  const docRef = useRef<PDFDocumentProxy | null>(null);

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
      setHighlights(computeHighlights(pdfBBoxesOf(locators.filter((l) => l.page_no === pageNo)), viewport));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [pageNo, locators]);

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
      } catch (e) {
        if (!cancelled) setError(e instanceof Error ? e.message : String(e));
      }
    })();
    return () => { cancelled = true; };
  }, [blobUrl]);

  useEffect(() => {
    if (docRef.current) void loadPage();
  }, [docRef.current, loadPage]);

  return (
    <div className="pdf-preview fixed inset-0 z-50 flex flex-col bg-black/60" data-testid="pdf-preview">
      <div className="pdf-preview__bar flex items-center gap-2 bg-white px-3 py-1.5 text-xs dark:bg-gray-900">
        <button type="button" className="rounded border px-2 py-0.5" data-testid="pdf-prev-page" disabled={pageNo <= 1} onClick={() => setPageNo(pageNo - 1)}>
          {t('knowledge.prev')}
        </button>
        <span data-testid="pdf-page-indicator">{pageNo} / {numPages}</span>
        <button type="button" className="rounded border px-2 py-0.5" data-testid="pdf-next-page" disabled={pageNo >= numPages} onClick={() => setPageNo(pageNo + 1)}>
          {t('knowledge.next')}
        </button>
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
