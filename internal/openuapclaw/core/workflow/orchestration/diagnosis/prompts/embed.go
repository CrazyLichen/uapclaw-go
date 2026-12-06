package prompts

import "embed"

// ──────────────────────────── 全局变量 ────────────────────────────

// templatesFS 编译时嵌入的诊断域提示词模板。
// query_rewriter embed.go 同款形态（go:embed 确保二进制自带模板）。
//
//go:embed *.md
var templatesFS embed.FS
