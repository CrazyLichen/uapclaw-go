package prompts

import "embed"

// templatesFS 内置模板（embed 兜底保证存在；workspace 覆盖目录同名文件优先）。
//
//go:embed *.md
var templatesFS embed.FS
