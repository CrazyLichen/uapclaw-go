// locatorsPresentation.ts chunk 原文定位纯逻辑（30.8 spec §3.6/§4.3）。
// 解析 kb_chunk_meta.locators_json（30.3 sourceloc.SourceLocator json tag 对齐）+ 描述文案。
// 对齐 internal/common/sourceloc/sourceloc.go：Type（text/image/docx/char_range）/
// PageNo/LineBBoxes/Block/Mapping/Partial/CharStart/CharEnd/Quote（2026-12-12
// 对齐 WeKnora SourceLocatorDocx：type "docx" + block 字段 + mapping/partial）。

// KBSourceLocator 单条定位（对齐 SourceLocator json tag）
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

// parseLocators 容错解析 locators_json（空/坏 JSON 返回空数组）
export function parseLocators(locatorsJson: string | undefined): KBSourceLocator[] {
  if (!locatorsJson) return [];
  try {
    const raw = JSON.parse(locatorsJson);
    return Array.isArray(raw) ? raw : [];
  } catch {
    return [];
  }
}

// describeLocator 单条定位描述文字（31.5f 扩 slide/sheet：pdf 页码 / docx 段落 /
// pptx 幻灯片 / xlsx 工作表行区间 / txt 字符区间）
export function describeLocator(loc: KBSourceLocator): string {
  if (loc.type === 'slide' && (loc.slide ?? 0) > 0) return `第 ${loc.slide} 页幻灯片`;
  if (loc.type === 'sheet' && (loc.row_start ?? 0) > 0) {
    const sheet = loc.sheet ? `${loc.sheet} ` : '';
    return loc.row_end && loc.row_end !== loc.row_start
      ? `${sheet}第 ${loc.row_start}-${loc.row_end} 行`
      : `${sheet}第 ${loc.row_start} 行`;
  }
  if (loc.page_no && loc.page_no > 0) return `第 ${loc.page_no} 页`;
  if (loc.block && loc.block > 0) return `第 ${loc.block} 块`;
  if (typeof loc.char_start === 'number' && typeof loc.char_end === 'number') {
    return `字符 [${loc.char_start}, ${loc.char_end})`;
  }
  return '';
}

// describeLocators 多条定位聚合描述（去重后顿号连接；全空返回空串）
export function describeLocators(locs: KBSourceLocator[]): string {
  const parts = [...new Set(locs.map(describeLocator).filter(Boolean))];
  return parts.join('、');
}

// pdfPageOf 取 pdf 锚的首页号（无 pdf 锚返回 0）
export function pdfPageOf(locs: KBSourceLocator[]): number {
  for (const loc of locs) {
    if (loc.page_no && loc.page_no > 0) return loc.page_no;
  }
  return 0;
}

// pdfBBoxesOf 取全部 pdf 行级矩形（供高亮层逐条绘制）
export function pdfBBoxesOf(locs: KBSourceLocator[]): number[][] {
  return locs.flatMap((loc) => loc.line_bboxes ?? []);
}

// toViewportRect bbox（PDF points）→ viewport 像素矩形（pdf.js viewport 转换 + 规整化）。
// 走 convertToViewportPoint 两角变换（pdfjs v6 类型已移除 convertToViewportRectangle），
// 规整化为 {left, top, width, height}（非负宽高）。
export function toViewportRect(
  bbox: number[],
  viewport: { convertToViewportPoint: (x: number, y: number) => number[] },
): { left: number; top: number; width: number; height: number } {
  const [x0, y0, x1, y1] = bbox;
  const [ax, ay] = viewport.convertToViewportPoint(x0, y0);
  const [bx, by] = viewport.convertToViewportPoint(x1, y1);
  const left = Math.min(ax, bx);
  const top = Math.min(ay, by);
  return { left, top, width: Math.abs(bx - ax), height: Math.abs(by - ay) };
}
