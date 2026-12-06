// textDecode.ts 文本字节解码兜底（对齐 WeKnora document-preview.vue decodeCSVBlob
// + filePreview.ts isValidUTF8 口径）：BOM/严格 UTF-8 校验通过按 UTF-8 解，
// 否则回落 GBK——Windows 记事本等编辑器产出的中文文本常为 GBK/ANSI 编码，
// 前端一律按 UTF-8 解会得到乱码（检索测试/原文定位/预览共用的同一口径）。

// isValidUTF8 严格校验字节流为合法 UTF-8（拒绝坏字节；流式容忍截断尾序列）
export function isValidUTF8(bytes: Uint8Array, allowTruncatedEnd = false): boolean {
  try {
    new TextDecoder('utf-8', { fatal: true }).decode(bytes, { stream: allowTruncatedEnd });
    return true;
  } catch {
    return false;
  }
}

// decodeTextBytes 字节 → 文本（BOM → 严格 UTF-8 → GBK → 非严格 UTF-8 兜底）。
// TextDecoder('gbk') 在全部主流浏览器可用（Chrome 107+ 含）。
export function decodeTextBytes(bytes: Uint8Array): string {
  if (bytes.length >= 3 && bytes[0] === 0xef && bytes[1] === 0xbb && bytes[2] === 0xbf) {
    return new TextDecoder('utf-8').decode(bytes.subarray(3));
  }
  if (isValidUTF8(bytes)) return new TextDecoder('utf-8').decode(bytes);
  try {
    return new TextDecoder('gbk').decode(bytes);
  } catch {
    // 环境无 GBK 解码表时退回非严格 UTF-8（出现替换符但至少不抛错）
    return new TextDecoder('utf-8').decode(bytes);
  }
}

// decodeBlobText blob → 文本（decodeTextBytes 的 Blob 入口封装）
export async function decodeBlobText(blob: Blob): Promise<string> {
  return decodeTextBytes(new Uint8Array(await blob.arrayBuffer()));
}
