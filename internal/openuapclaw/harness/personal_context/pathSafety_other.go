//go:build !windows

// pathSafety 非 Windows 构建：reparse point 恒 false（Python st_file_attributes
// 仅存在于 Windows stat 结果，getattr(..., 0) 在其他平台恒 0 → 恒 False）；
// extended_path 非 Windows 原样返回（Python os.name != "nt" 分支）。
package personal_context

// isReparsePointPlatform 非 Windows 恒 false（对齐 Python 行为）。
func isReparsePointPlatform(_ string) bool {
	return false
}

// extendedPathWindows 非 Windows 原样返回。
func extendedPathWindows(pathStr string) string {
	return pathStr
}
