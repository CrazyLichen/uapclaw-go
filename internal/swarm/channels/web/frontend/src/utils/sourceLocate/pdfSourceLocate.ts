// pdfSourceLocate.ts PDF 定位裁决（31.5f 一比一移植 WeKnora
// frontend/src/utils/pdfSourceLocate.ts，适配本仓 schema：locator type=text、
// page_no 1 起、line_bboxes 为 PDF points——WeKnora 存比例 bbox，本仓
// points 由 PdfPreview 经 viewport 变换取像素，裁决逻辑不变）。
import type { SourceLocateRequest } from './sourceLocator'
import { findInText, findTextMatches, normalizeForMatch, parseSourceLocators } from './sourceLocator'
import { findTableSource, tableFragmentPages } from './tableSource'
import { findSourceFragments, sourceOverlapLength } from './fragmentedSource'

// PdfTarget 单个高亮目标：bbox（PDF points，block 级）或 quote（文本级，
// 由 pdf.js 文字层逐字形定位）或整页降级
export type PdfTarget = {
  page: number
  quote?: string
  occurrence?: number
  bbox?: number[][]
  granularity: 'text' | 'block' | 'page'
}
// PdfResolution 裁决结果（reason 供 UI 提示：ambiguous=多命中不猜、missing=全文未命中）
export type PdfResolution = { targets: PdfTarget[]; reason?: 'ambiguous' | 'missing' | 'unavailable' | 'cancelled' | 'partial' }

// resolvePdfSource 触碰 DOM 前先裁决证据。绝不选第一个重复命中。
export async function resolvePdfSource(
  request: SourceLocateRequest,
  pageCount: number,
  getText: (page: number) => Promise<string>,
  cancelled: () => boolean = () => false,
): Promise<PdfResolution> {
  if (request.unavailable) return { targets: [], reason: 'unavailable' }
  const locators = parseSourceLocators(request.locators as unknown)
    .filter((l) => l.type === 'text' && (l.page_no ?? 0) <= pageCount)
  const targets: PdfTarget[] = []
  for (const loc of locators) {
    if (cancelled()) return { targets: [], reason: 'cancelled' }
    // 历史记录可能页码错误：quote 全文校验兜底（WeKnora 同款——不信任
    // 未验证页码，整文档重定位）
    const page = loc.page_no!
    const quote = loc.quote || ''
    const sentence = request.sentence && findInText(quote, request.sentence) ? request.sentence : ''
    if (loc.line_bboxes && loc.line_bboxes.length > 0) {
      // 解析器几何直接可用（扫描页无文字层也能框选）；文本精化在此已知区域内做
      targets.push({ page, bbox: loc.line_bboxes, quote: sentence || quote, granularity: 'block' })
      continue
    }
    const text = await getText(page)
    if (cancelled()) return { targets: [], reason: 'cancelled' }
    const scope = quote ? findInText(text, quote) : null
    if (scope) {
      const sub = sentence ? findInText(text.slice(scope.start, scope.end), sentence) : null
      const actual = sub ? text.slice(scope.start + sub.start, scope.start + sub.end) : text.slice(scope.start, scope.end)
      const at = sub ? scope.start + sub.start : scope.start
      const occurrence = findTextMatches(text, actual).findIndex((hit) => hit.start === at)
      targets.push({ page, quote: actual, occurrence, granularity: 'text' })
    } else {
      targets.push({ page, granularity: 'page' })
    }
  }
  // 早退条件：全部锚均已验证（block=解析几何 / text=页内 quote 命中）。
  // 'page' 级降级目标（quote 未在该页命中）视为未验证——走全文档重校验，
  // 防 locator 页码错误（WeKnora legacy 记录重定位同款语义）。
  if (targets.length === locators.length && targets.length && !targets.some((tg) => tg.granularity === 'page')) {
    return { targets }
  }

  // 旧记录页码可能错：拿整块正文在原文全量校验（逐页扫描 + 跨页 excerpt）。
  // 文档级检索必须在宣布唯一命中前检查全部出现位置。
  const pages: string[] = []
  const starts: number[] = []
  let full = ''
  for (let page = 1; page <= pageCount; page++) {
    if (cancelled()) return { targets: [], reason: 'cancelled' }
    const text = await getText(page)
    starts.push(full.length)
    pages.push(text)
    full += text + '\n'
  }
  if (cancelled()) return { targets: [], reason: 'cancelled' }
  // 整块正文消歧重复句；不得用无关开头或更短的模糊锚替换缺失全文
  const candidates = request.scope ? [request.scope] : request.quotes.length ? request.quotes : locators.map((l) => l.quote || '')
  let ambiguous = false
  for (const quote of candidates) {
    if (normalizeForMatch(quote).length < 4) continue
    const matches = findTextMatches(full, quote)
    if (matches.length > 1) { ambiguous = true; continue }
    if (matches.length !== 1) continue
    let { start, end } = matches[0]!
    const sentence = request.sentence ? findInText(full.slice(start, end), request.sentence) : null
    if (sentence) { end = start + sentence.end; start += sentence.start }
    const resolved: PdfTarget[] = []
    for (let i = 0; i < pages.length; i++) {
      const lo = Math.max(start, starts[i]!), hi = Math.min(end, starts[i]! + pages[i]!.length)
      if (hi <= lo) continue
      const actual = full.slice(lo, hi)
      if (normalizeForMatch(actual).length < 2) continue
      const occurrence = findTextMatches(pages[i]!, actual).findIndex((m) => m.start === lo - starts[i]!)
      resolved.push({ page: i + 1, quote: actual, occurrence, granularity: 'text' })
    }
    if (resolved.length) return { targets: resolved }
  }
  if (!ambiguous && request.scope) {
    const table = findTableSource(pages, request.scope)
    // 独立碎片仍须满足同局部序约束；逐条独立校验，未命中文本不进高亮
    const fragments = table.length ? table : findSourceFragments(tableFragmentPages(pages, request.scope), request.scope)
    if (request.sentence) fragments.sort((a, b) => sourceOverlapLength(b.quote, request.sentence!) - sourceOverlapLength(a.quote, request.sentence!))
    if (fragments.length) return { targets: fragments.map((hit) => ({
      page: hit.page, quote: hit.quote, granularity: 'text' as const,
      occurrence: findTextMatches(pages[hit.page - 1]!, hit.quote).findIndex((m) => m.start === hit.start),
    })), reason: 'partial' }
  }
  // 保留已独立校验的区域，但暴露不完整结果
  return { targets, reason: ambiguous ? 'ambiguous' : 'missing' }
}

// SourceRect 视口矩形（比例或像素由调用方定）
export type SourceRect = { left: number; top: number; width: number; height: number }

// mergeSourceRects 只合并相邻字形行；绝不跨栏间隙（WeKnora 同款约束）
export function mergeSourceRects(rects: SourceRect[]): SourceRect[] {
  const lines: SourceRect[] = []
  for (const r of [...rects].sort((a, b) => a.top - b.top || a.left - b.left)) {
    if (r.width < 0.5 || r.height < 0.5) continue
    const line = lines.find((l) => {
      const overlap = Math.min(l.top + l.height, r.top + r.height) - Math.max(l.top, r.top)
      const gap = Math.max(r.left - l.left - l.width, l.left - r.left - r.width)
      return overlap > Math.min(l.height, r.height) * 0.5 && gap <= Math.min(l.height, r.height) * 0.5
    })
    if (line) {
      const right = Math.max(line.left + line.width, r.left + r.width)
      const bottom = Math.max(line.top + line.height, r.top + r.height)
      line.left = Math.min(line.left, r.left); line.top = Math.min(line.top, r.top)
      line.width = right - line.left; line.height = bottom - line.top
    } else lines.push({ left: r.left, top: r.top, width: r.width, height: r.height })
  }
  return lines
}
