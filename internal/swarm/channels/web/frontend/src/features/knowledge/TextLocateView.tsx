// TextLocateView 文本类原文定位视图（31.5f 复刻 WeKnora「渲染原文 + 划词高亮」）：
// 纯文本模式（txt/csv/json/py 等可精确 char_range 偏移）与 Markdown 模式
// （渲染后 DOM 按 quote 归一化匹配，WeKnora sourceLocatorDom 同款 CSS Custom
// Highlight API 优先、降级 <mark>）。
import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { MarkdownRenderer } from '../../components/MarkdownRenderer/MarkdownRenderer';
import {
  findPartialTextRange, findTextRange, highlightRanges, rangeForOffsets, scrollRectIntoContainer,
} from '../../utils/sourceLocate/sourceLocatorDom';
import { parseSourceLocators, sourceQuoteText } from '../../utils/sourceLocate/sourceLocator';
import type { KBSourceLocator } from '../../utils/sourceLocate/sourceLocator';
import { codePointCount, csvRecordSpans, leadingTrimCodePoints } from '../../utils/sourceLocate/textOffsets';
import { decodeBlobText } from '../../utils/textDecode';

// TextLocateViewProps 入参
interface TextLocateViewProps {
  blobUrl: string;
  fileName: string;
  // locators 原文定位锚（char_range / quote）
  locators: KBSourceLocator[];
  // scope 被引分块正文（quote 兜底匹配源）
  scope?: string;
  // markdownMode md 走渲染 DOM + quote 匹配；纯文本走 char_range 偏移
  markdownMode?: boolean;
  // csvRowMode csv/tsv：sheet 行号锚 → 行高亮（row_index 1 起，表头第 1 行）
  csvRowMode?: boolean;
  // embedded 内嵌于 DocLocateView：宿主头部已有文件名与关闭按钮，
  // 自带工具栏（文件名行 + 关闭）不再渲染，否则出现两个「关闭」
  embedded?: boolean;
  onClose: () => void;
}

export function TextLocateView({ blobUrl, fileName, locators, scope, markdownMode, csvRowMode, embedded, onClose }: TextLocateViewProps) {
  const { t } = useTranslation();
  const containerRef = useRef<HTMLDivElement>(null);
  const cleanupRef = useRef<(() => void) | null>(null);
  const [status, setStatus] = useState<'loading' | 'ready' | 'error'>('loading');
  const [text, setText] = useState('');
  const [locateMissed, setLocateMissed] = useState(false);

  useEffect(() => {
    let cancelled = false;
    setStatus('loading');
    fetch(blobUrl)
      .then((r) => { if (!r.ok) throw new Error(`HTTP ${r.status}`); return r.blob(); })
      .then((blob) => decodeBlobText(blob))
      .then((content) => { if (!cancelled) { setText(content); setStatus('ready'); } })
      .catch(() => { if (!cancelled) setStatus('error'); });
    return () => { cancelled = true; };
  }, [blobUrl]);

  // applyHighlight 定位锚 → DOM 高亮 + 滚动（ready 后一次执行）
  const applyHighlight = useCallback(() => {
    const root = containerRef.current;
    if (!root) return;
    cleanupRef.current?.();
    cleanupRef.current = null;
    setLocateMissed(false);
    const parsed = parseSourceLocators(locators);
    let range: Range | null = null;
    if (!markdownMode) {
      // 纯文本：char_start/char_end 即渲染文本偏移（单文本节点精确对齐）。
      // 后端偏移基准 = TrimSpace 后全文（txt_md_parser），行首空白需等量
      // 补偿；区间超出当前文本（文档已变更）报 miss 而非钳到文末误高亮
      const cr = parsed.find((l) => l.type === 'char_range' && typeof l.char_start === 'number');
      if (cr) {
        const delta = leadingTrimCodePoints(text);
        const total = codePointCount(text);
        const start = cr.char_start! + delta;
        const end = (cr.char_end ?? cr.char_start! + 1) + delta;
        if (start >= 0 && end <= total) {
          range = rangeForOffsets(root, start, end);
        }
      }
    }
    if (!range) {
      // quote 兜底（WeKnora 同款：解析器改写/渲染差异由归一化吸收）
      const quotes = [scope, ...parsed.map((l) => l.quote || ''), sourceQuoteText(scope || '')].filter(Boolean) as string[];
      for (const q of quotes) {
        range = findTextRange(root, q);
        if (range) break;
      }
      // 按行部分命中兜底：分块携带渲染 DOM 不存在的行（切分器跨块重复表头
      // 行）时整段归一化匹配断裂——取最长连续命中行段高亮，优于直接报 miss
      if (!range && markdownMode && scope) {
        range = findPartialTextRange(root, scope);
      }
    }
    if (!range) { setLocateMissed(true); return; }
    cleanupRef.current = highlightRanges([range]);
    const rect = range.getBoundingClientRect();
    if (rect) scrollRectIntoContainer(root, rect);
  }, [locators, scope, markdownMode, text]);

  // csv 行模式：sheet 行号 → 第 N 条记录高亮。行号语义 = 后端 ExcelParser
  // row_index（1 起含表头；Go csv.Reader 记录序——空行跳过、引号内换行
  // 算单条记录），须按记录切分而非物理行 split（否则空行/多行字段全错位）
  const applyCsvRow = useCallback(() => {
    const root = containerRef.current;
    if (!root) return;
    const parsed = parseSourceLocators(locators);
    const sheetLoc = parsed.find((l) => l.type === 'sheet' && (l.row_start ?? 0) > 0);
    if (!sheetLoc) { setLocateMissed(true); return; }
    const spans = csvRecordSpans(text);
    const idx = Math.min(Math.max(1, sheetLoc.row_start!), spans.length) - 1;
    const span = spans[idx];
    if (!span) { setLocateMissed(true); return; }
    const range = rangeForOffsets(root, span.start, span.start + span.length);
    if (!range) { setLocateMissed(true); return; }
    cleanupRef.current?.();
    cleanupRef.current = highlightRanges([range]);
    scrollRectIntoContainer(root, range.getBoundingClientRect());
  }, [locators, text]);

  useEffect(() => {
    if (status !== 'ready') return;
    // 渲染稳定后一帧再定位（markdown 渲染为异步子组件时由 locateRetryKey 触发）
    const id = window.setTimeout(() => {
      if (csvRowMode) applyCsvRow();
      else applyHighlight();
    }, 50);
    return () => window.clearTimeout(id);
  }, [status, applyHighlight, applyCsvRow, csvRowMode]);

  useEffect(() => () => { cleanupRef.current?.(); }, []);

  return (
    <div className="text-locate flex min-h-0 flex-1 flex-col" data-testid="text-locate">
      {/* 自带工具栏仅在独立使用（DocContentPanel）时渲染；内嵌时宿主头部已有关闭 */}
      {!embedded && (
        <div className="text-locate__bar flex items-center gap-2 bg-white px-3 py-1.5 text-xs dark:bg-gray-900">
          <span className="truncate font-medium" data-testid="text-locate-title">{fileName}</span>
          {locateMissed && <span className="rounded bg-orange-100 px-1.5 py-0.5 text-orange-700" data-testid="text-locate-missed">{t('knowledge.locateMissing')}</span>}
          <button type="button" className="ml-auto rounded border px-2 py-0.5" data-testid="text-locate-close" onClick={onClose}>
            {t('knowledge.close')}
          </button>
        </div>
      )}
      <div ref={containerRef} className="text-locate__body relative min-h-0 flex-1 overflow-auto p-4" data-testid="text-locate-body">
        {embedded && locateMissed && (
          <div className="absolute right-4 top-2 z-10 rounded bg-orange-100 px-1.5 py-0.5 text-xs text-orange-700" data-testid="text-locate-missed">
            {t('knowledge.locateMissing')}
          </div>
        )}
        {status === 'loading' && <div className="text-sm text-text-secondary">{t('common.loading')}</div>}
        {status === 'error' && <div className="text-sm text-red-500">{t('agentManagement.files.readError')}</div>}
        {status === 'ready' && (markdownMode
          ? <MarkdownRenderer content={text} />
          : <pre className="whitespace-pre-wrap break-words font-sans text-sm">{text}</pre>)}
      </div>
    </div>
  );
}
