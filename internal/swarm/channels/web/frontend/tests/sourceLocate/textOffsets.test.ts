// textOffsets.test.ts 纯文本偏移换算单测：csv 记录切分（空行/引号内换行/
// CRLF）与行首裁剪补偿，对齐后端 ExcelParser row_index / TrimSpace 语义。
import { describe, expect, it } from 'vitest';
import { codePointCount, csvRecordSpans, leadingTrimCodePoints } from '../../src/utils/sourceLocate/textOffsets';

describe('csvRecordSpans 记录切分', () => {
  it('普通行：记录序含表头，区间不含换行符', () => {
    const spans = csvRecordSpans('h1,h2\na,b\nc,d');
    expect(spans).toHaveLength(3);
    expect(spans[0]).toEqual({ start: 0, length: 5 });
    expect(spans[1]).toEqual({ start: 6, length: 3 });
    expect(spans[2]).toEqual({ start: 10, length: 3 });
  });

  it('空行跳过（对齐 Go csv.Reader 与后端 row_index）', () => {
    const spans = csvRecordSpans('h1,h2\n\na,b\n');
    expect(spans).toHaveLength(2);
    expect(spans[1]).toEqual({ start: 7, length: 3 });
  });

  it('引号内换行算单条记录；CRLF 边界', () => {
    const spans = csvRecordSpans('h1,h2\r\n"multi\r\nline",x\r\nc,d');
    expect(spans).toHaveLength(3);
    expect(spans[1]!.length).toBe(15); // "multi\r\nline",x
    expect(spans[2]).toEqual({ start: 24, length: 3 });
  });

  it('增补平面字符按码点计长', () => {
    const spans = csvRecordSpans('h1\n😀,x');
    expect(spans[1]!.length).toBe(3); // 😀(1)+,(1)+x(1) 按码点计
  });
});

describe('leadingTrimCodePoints / codePointCount', () => {
  it('行首空白全集（Go TrimSpace 对齐）按码点计数', () => {
    expect(leadingTrimCodePoints('\r\n\r\n正文')).toBe(4);
    expect(leadingTrimCodePoints('\u00A0正文')).toBe(1);
    expect(leadingTrimCodePoints('正文')).toBe(0);
  });
  it('码点数 ≠ UTF-16 长度', () => {
    expect(codePointCount('😀')).toBe(1);
    expect('😀'.length).toBe(2);
  });
});
