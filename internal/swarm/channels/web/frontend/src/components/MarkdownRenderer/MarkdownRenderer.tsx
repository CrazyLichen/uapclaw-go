import { createContext, useContext, useMemo, type AnchorHTMLAttributes, type HTMLAttributes, type ImgHTMLAttributes } from 'react';
import ReactMarkdown, { defaultUrlTransform } from 'react-markdown';
import remarkBreaks from 'remark-breaks';
import { preprocessKbCitationTags, stripIncompleteCitationTag } from '../../utils/citationMarkdown';
import type { Element as HastElement } from 'hast';
import { unescapeLiteralNewlines } from '../../utils/finalContent';
import { getFencedCodeBlock } from './codeBlocks/fencedCode';
import { getFencedCodeAdapter } from './codeBlocks/registry';
import {
  MARKDOWN_REHYPE_HTML_ONLY_PLUGINS,
  MARKDOWN_REHYPE_PLUGINS,
  MARKDOWN_REMARK_PLUGINS,
} from './markdownPlugins';
import { repairCollapsedGfmTables } from './markdownTransforms';
import './MarkdownRenderer.css';

interface MarkdownRendererProps {
  content: string;
  className?: string;
  testId?: string;
  isStreaming?: boolean;
  mermaidCanvasMinHeight?: number;
  /** 单换行按硬换行渲染（remark-breaks）。默认 false（标准 markdown 软换行折叠）；LLM 自由文本答案（检索测试回答等）开启，避免单 \n 被折叠成空格。 */
  breaks?: boolean;
  /** 拦截非锚点链接点击。返回 true 表示已处理（阻止默认导航/新开标签）。 */
  onLinkClick?: (href: string, event: React.MouseEvent<HTMLAnchorElement>) => boolean | void;
}

const MarkdownContentLinesContext = createContext<string[]>([]);
const MarkdownStreamingContext = createContext(false);
const MermaidCanvasMinHeightContext = createContext<number | undefined>(undefined);
export const MarkdownIncludeMathMLContext = createContext(true);
const MarkdownLinkClickContext = createContext<MarkdownRendererProps['onLinkClick']>(undefined);

function MarkdownLink({ href, children, ...props }: AnchorHTMLAttributes<HTMLAnchorElement>): JSX.Element {
  const isFragmentLink = href?.startsWith('#');
  const isExternalLink = /^https?:/i.test(href ?? '');
  const onLinkClick = useContext(MarkdownLinkClickContext);

  const handleClick = (event: React.MouseEvent<HTMLAnchorElement>) => {
    if (!href || isFragmentLink || isExternalLink || !onLinkClick) {
      props.onClick?.(event);
      return;
    }
    const handled = onLinkClick(href, event);
    if (handled !== false) {
      event.preventDefault();
    }
  };

  // http(s) 链接始终新开标签页（target=_blank），不论是否提供 onLinkClick；
  // 锚点链接不开新页；内部相对链接：提供 onLinkClick 时交给其拦截（不开新页），
  // 未提供时保持新开标签（与历史行为一致，避免相对链接在当前页导航破坏 SPA）。
  const openInNewTab = isExternalLink || (!isFragmentLink && !onLinkClick);

  return (
    <a
      href={href}
      target={openInNewTab ? '_blank' : undefined}
      rel={openInNewTab ? 'noopener noreferrer' : undefined}
      onClick={handleClick}
      {...props}
    >
      {children}
    </a>
  );
}

type MarkdownPreProps = HTMLAttributes<HTMLPreElement> & { node?: HastElement };

function MarkdownPre({ children, node, ...props }: MarkdownPreProps): JSX.Element {
  const contentLines = useContext(MarkdownContentLinesContext);
  const isStreaming = useContext(MarkdownStreamingContext);
  const mermaidCanvasMinHeight = useContext(MermaidCanvasMinHeightContext);
  const codeBlock = getFencedCodeBlock(children, contentLines, node);
  if (codeBlock) {
    const adapter = getFencedCodeAdapter(codeBlock);
    if (adapter) {
      const Renderer = adapter.Renderer;
      return <Renderer code={codeBlock.code} complete={codeBlock.complete} isStreaming={isStreaming} canvasMinHeight={mermaidCanvasMinHeight} />;
    }
  }

  return <pre {...props}>{children}</pre>;
}

function MarkdownTable({ children, ...props }: HTMLAttributes<HTMLTableElement>): JSX.Element {
  return (
    <div className="chat-markdown-table-wrap">
      <table {...props}>{children}</table>
    </div>
  );
}

// kbimgImgSrc kbimg://{文档目录}/images/{文件名} → 网关图片回读端点 URL
// （2026-12-14 批：KB 图片占位符检索语义对齐 WeKnora provider:// 前端改写）
export function kbimgImgSrc(src: string | undefined): string | undefined {
  if (!src?.startsWith('kbimg://')) return src;
  const rel = src.slice('kbimg://'.length);
  return `/api/v1/kb/images?path=${encodeURIComponent(rel)}`;
}

function MarkdownImg({ src, alt, ...props }: ImgHTMLAttributes<HTMLImageElement>): JSX.Element {
  return <img src={kbimgImgSrc(src)} alt={alt} loading="lazy" {...props} />;
}

// kbimgUrlTransform react-markdown 10 的 defaultUrlTransform 会把非安全协议
// （kbimg:// 不在白名单）清空为空串，导致 MarkdownImg 拿不到占位、kbimg://
// 改写永远不执行（裂图且无网络请求）。这里放行 kbimg:// 自定义 scheme，
// 其余 URL 仍交默认消毒。
function kbimgUrlTransform(url: string): string {
  if (url.startsWith('kbimg://')) return url;
  return defaultUrlTransform(url);
}

const MARKDOWN_COMPONENTS = {
  a: MarkdownLink,
  img: MarkdownImg,
  pre: MarkdownPre,
  table: MarkdownTable,
};

export function MarkdownRenderer({ content, className, testId, isStreaming = false, mermaidCanvasMinHeight, breaks = false, onLinkClick }: MarkdownRendererProps): JSX.Element {
  // 2026-12-30 B2 批：KB 引用协议（对齐 WeKnora chatMarkdownRenderer.ts:512-513
  // citationSafeText→preserveCitationTags 预处理位）：①流式半截 <kb/> tag 剥离；
  // ②<kb doc chunk_id/> → kb-cite:// markdown 链接（MarkdownLink 渲染徽标）
  const markdown = useMemo(
    () => preprocessKbCitationTags(stripIncompleteCitationTag(repairCollapsedGfmTables(unescapeLiteralNewlines(content)))),
    [content],
  );
  const contentLines = useMemo(() => markdown.split(/\r\n|\n|\r/), [markdown]);
  const includeMathML = useContext(MarkdownIncludeMathMLContext);

  return (
    <div className={className} data-testid={testId}>
      <MarkdownContentLinesContext.Provider value={contentLines}>
        <MarkdownStreamingContext.Provider value={isStreaming}>
          <MermaidCanvasMinHeightContext.Provider value={mermaidCanvasMinHeight}>
            <MarkdownLinkClickContext.Provider value={onLinkClick}>
              <ReactMarkdown
                remarkPlugins={breaks ? [...MARKDOWN_REMARK_PLUGINS, remarkBreaks] : MARKDOWN_REMARK_PLUGINS}
                rehypePlugins={includeMathML ? MARKDOWN_REHYPE_PLUGINS : MARKDOWN_REHYPE_HTML_ONLY_PLUGINS}
                components={MARKDOWN_COMPONENTS}
                urlTransform={kbimgUrlTransform}
              >
                {markdown}
              </ReactMarkdown>
            </MarkdownLinkClickContext.Provider>
          </MermaidCanvasMinHeightContext.Provider>
        </MarkdownStreamingContext.Provider>
      </MarkdownContentLinesContext.Provider>
    </div>
  );
}
