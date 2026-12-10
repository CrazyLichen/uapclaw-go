// DocLocateView 统一原文定位查看器（31.5f 方案A：按扩展名分发到各格式渲染器，
// 消费统一 locator 锚）：
//   pdf → PdfPreview（resolvePdfSource 裁决链）
//   docx → ArtifactsPanel DocxPreview（quote 归一化匹配段落 DOM 高亮）
//   pptx → PresentationPreview（slide 跳页）
//   xlsx → SpreadsheetPreview（sheet + row 定位行高亮）
//   csv/tsv → TextLocateView 行模式；txt/md/markdown 等 → TextLocateView
// 头部工具栏带「片段详情」入口（回 ChunkDetailModal）。
import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { FileText } from 'lucide-react';
import { DocxPreview } from '../../components/ArtifactsPanel/DocxPreview';
import { PresentationPreview } from '../../components/ArtifactsPanel/PresentationPreview';
import { SpreadsheetPreview } from '../../components/ArtifactsPanel/SpreadsheetPreview';
import { PdfPreview } from './PdfPreview';
import { TextLocateView } from './TextLocateView';
import { parseSourceLocators, sourceQuoteText } from '../../utils/sourceLocate/sourceLocator';
import type { KBSourceLocator } from '../../utils/sourceLocate/sourceLocator';

// DocLocateViewProps 入参
interface DocLocateViewProps {
  blobUrl: string;
  fileName: string;
  locators: KBSourceLocator[];
  // scope 被引分块正文（quote 兜底匹配源）
  scope?: string;
  // sentence 支撑句收窄（PDF 裁决链消费）
  sentence?: string;
  // onOpenDetail 片段详情入口（可选；查看器头部按钮）
  onOpenDetail?: () => void;
  onClose: () => void;
}

// LocateKind 定位查看器形态
type LocateKind = 'pdf' | 'docx' | 'pptx' | 'xlsx' | 'csv' | 'text' | 'markdown' | 'unsupported';

// docExt 小写扩展名（无扩展名回空串）
function docExt(name: string): string {
  const dot = name.lastIndexOf('.');
  return dot >= 0 ? name.slice(dot).toLowerCase() : '';
}

// locateKindOf 扩展名 → 查看器形态。
// 双扩展名（.md.txt/.markdown.txt = markdown 内容存成 .txt，Windows 记事本
// 强加后缀的常见产物）识别为 markdown：按纯文本 <pre> 渲染会裸露表格管道符
// 与标题井号（用户实测「整个内容是乱的」）；markdown 渲染后 quote 归一化
// 匹配 + findPartialTextRange 兜底照常生效。
function locateKindOf(name: string): LocateKind {
  const lower = name.toLowerCase();
  if (lower.endsWith('.md.txt') || lower.endsWith('.markdown.txt')) return 'markdown';
  const ext = docExt(name);
  if (ext === '.pdf') return 'pdf';
  if (ext === '.docx') return 'docx';
  if (ext === '.pptx') return 'pptx';
  if (ext === '.xlsx' || ext === '.xlsm') return 'xlsx';
  if (ext === '.csv' || ext === '.tsv') return 'csv';
  if (ext === '.md' || ext === '.markdown') return 'markdown';
  if (ext === '.txt' || ext === '.json' || ext === '.log' || ext === '') return 'text';
  return 'unsupported';
}

// extractPageTextText quote 集合（scope + locators quote，去重）
function quotesOf(scope: string | undefined, locators: KBSourceLocator[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const q of [scope, sourceQuoteText(scope || ''), ...locators.map((l) => l.quote || '')]) {
    if (!q) continue;
    const clean = sourceQuoteText(q);
    if (!clean || seen.has(clean)) continue;
    seen.add(clean);
    out.push(clean);
  }
  return out;
}

export function DocLocateView({ blobUrl, fileName, locators, scope, sentence, onOpenDetail, onClose }: DocLocateViewProps) {
  const { t } = useTranslation();
  const kind = useMemo(() => locateKindOf(fileName), [fileName]);
  const parsed = useMemo(() => parseSourceLocators(locators), [locators]);
  const quotes = useMemo(() => quotesOf(scope, parsed), [scope, parsed]);
  // pdf 一比一走 PdfPreview（自带全屏壳 + 裁决链）
  if (kind === 'pdf') {
    return <PdfPreview blobUrl={blobUrl} locators={parsed} scope={scope} sentence={sentence} onOpenDetail={onOpenDetail} onClose={onClose} />;
  }
  const firstSlide = parsed.find((l) => l.type === 'slide')?.slide ?? 0;
  const sheetLoc = parsed.find((l) => l.type === 'sheet');
  return (
    <div className="doc-locate fixed inset-0 z-50 flex flex-col bg-black/60" data-testid="doc-locate">
      <div className="doc-locate__bar flex items-center gap-2 bg-white px-3 py-1.5 text-xs dark:bg-gray-900">
        <FileText size={14} aria-hidden="true" />
        <span className="truncate font-medium" data-testid="doc-locate-title">{fileName}</span>
        {onOpenDetail && (
          <button type="button" className="rounded border px-2 py-0.5" data-testid="doc-locate-detail" onClick={onOpenDetail}>
            {t('knowledge.chunkDetailTitle')}
          </button>
        )}
        <button type="button" className="ml-auto rounded border px-2 py-0.5" data-testid="doc-locate-close" onClick={onClose}>
          {t('knowledge.close')}
        </button>
      </div>
      {/* flex flex-col：内嵌 TextLocateView 根节点靠 flex-1/min-h-0 收敛高度（父级为块级时
          flex-1 失效 → 内容自然高度撑爆弹层且无处滚动），约束后滚动由子级 overflow-auto 承担 */}
      <div className="doc-locate__body flex min-h-0 flex-1 flex-col bg-white dark:bg-gray-900">
        {kind === 'docx' && (
          <DocxPreview url={blobUrl} title={fileName} locateQuotes={quotes} locateLocators={parsed} />
        )}
        {kind === 'pptx' && (
          <PresentationPreview artifactId={`locate-${fileName}`} url={blobUrl} title={fileName} locateSlide={firstSlide || undefined} />
        )}
        {kind === 'xlsx' && (
          <SpreadsheetPreview
            url={blobUrl} title={fileName}
            locateSheet={sheetLoc?.sheet} locateRow={sheetLoc?.row_start}
          />
        )}
        {(kind === 'csv' || kind === 'text' || kind === 'markdown') && (
          <TextLocateView
            blobUrl={blobUrl} fileName={fileName} locators={parsed}
            scope={scope || quotes[0]}
            markdownMode={kind === 'markdown'}
            csvRowMode={kind === 'csv'}
            embedded
            onClose={onClose}
          />
        )}
        {kind === 'unsupported' && (
          <div className="flex h-full items-center justify-center p-6 text-sm text-text-secondary" data-testid="doc-locate-unsupported">
            {t('knowledge.locateUnsupportedFormat')}
          </div>
        )}
      </div>
    </div>
  );
}
