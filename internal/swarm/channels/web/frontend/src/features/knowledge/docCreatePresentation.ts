// docCreatePresentation.ts 文档「新建」下拉纯逻辑（URL 校验/手动 Markdown 文件名推断）。
// 独立于 React 以便 node --test 直测（对齐 knowledgePresentation 惯例）。
// 错误映射不在此处：DOC_DUPLICATE 等错误码由组件层按 error_code 分派 i18n 键。

// validateUrl URL 导入校验（空→URL_REQUIRED；非 http(s) 绝对地址→URL_INVALID）
export function validateUrl(url: string): string {
  const u = url.trim();
  if (!u) return 'URL_REQUIRED';
  try {
    const parsed = new URL(u);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:' ? '' : 'URL_INVALID';
  } catch {
    return 'URL_INVALID';
  }
}

// manualFileName 标题推断手动导入文件名（去路径分隔符；空标题回退 manual；统一 .md 后缀）
export function manualFileName(title: string): string {
  const cleaned = title.trim().replace(/[/\\]/g, '');
  return (cleaned || 'manual') + '.md';
}
