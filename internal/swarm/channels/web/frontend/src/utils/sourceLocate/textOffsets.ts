// textOffsets.ts 纯文本类原文定位的偏移换算（txt char_range / csv 行号锚
// 的前端消费端对齐层）：
// - txt：后端 doc.Text = TrimSpace(解码全文)（txt_md_parser.ParseContent），
//   char_range 码点区间以裁剪后文本为基准；前端渲染原始全文，行首空白会让
//   高亮整体漂移——消费前按行首裁剪量补偿（Go strings.TrimSpace =
//   unicode.White_Space 全集，JS \s 缺 U+0085/NBSP/全角空格等需补）。
// - csv/tsv：后端 row_index = csv 记录序号（1 起含表头；Go csv.Reader 语义
//   ——空行跳过、引号内换行算单条记录）；前端按物理行 split 会错位，这里
//   复刻记录切分（quote 感知 + 空记录跳过）。
// 偏移单位一律 Unicode 码点（rangeForOffsets 契约，31.5w-fix⑤）——字符串
// 长度按 Array.from 计（UTF-16 长度在增补平面字符上会错位）。

// 码点数（UTF-16 长度 ≠ 码点数时以码点为准）
export function codePointCount(text: string): number {
  return Array.from(text).length;
}

// 行首 unicode 空白码点数（镜像 Go strings.TrimSpace 前缀裁剪量）
export function leadingTrimCodePoints(text: string): number {
  const m = /^[\s\u0085\u00A0\u1680\u2000-\u200A\u2028\u2029\u202F\u205F\u3000]+/u.exec(text);
  return m ? Array.from(m[0]).length : 0;
}

// CsvRecordSpan 单条 csv 记录在全文中的码点区间（start 起、length 长，均不含
// 行终止符与行尾 \r）
export interface CsvRecordSpan {
  start: number;
  length: number;
}

// csvRecordSpans 记录切分（quote 感知）：字段内引号包裹的 \r\n|\n|\r 不算
// 记录边界；空记录（整行空，含仅 \r）跳过——对齐 Go csv.Reader（空行跳过）
// 与后端 ExcelParser row_index 语义（enumerate(start=2) 含表头）。
// 返回按记录序（数据行 = 下标 + 2 对齐后端 row_index；下标 0 = 表头）。
export function csvRecordSpans(text: string): CsvRecordSpan[] {
  const chars = Array.from(text);
  const spans: CsvRecordSpan[] = [];
  let fieldQuote = false;
  let recordStart = -1; // 当前记录首字符码点下标（-1 = 未开始）
  let recordEnd = 0; // 当前记录末字符后的下标（裁掉行尾 \r 用）
  const flush = (nextStart: number) => {
    if (recordStart >= 0) {
      const length = recordEnd - recordStart;
      if (length > 0) spans.push({ start: recordStart, length });
    }
    recordStart = nextStart;
    recordEnd = nextStart;
  };
  for (let i = 0; i < chars.length; i++) {
    const ch = chars[i]!;
    if (recordStart < 0) recordStart = i;
    if (fieldQuote) {
      if (ch === '"') fieldQuote = false;
      continue;
    }
    if (ch === '"') {
      fieldQuote = true;
      recordEnd = i + 1;
      continue;
    }
    if (ch === '\n' || ch === '\r') {
      // \r\n 作为单一边界消费
      const isCRLF = ch === '\r' && chars[i + 1] === '\n';
      flush(i + (isCRLF ? 2 : 1));
      if (isCRLF) i++;
      continue;
    }
    recordEnd = i + 1;
  }
  flush(chars.length);
  return spans;
}
