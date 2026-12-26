//go:build windows

// pathSafety Windows 构建：reparse point 检测与扩展路径。
// Python: path_safety.py:114-121 is_reparse_point（FILE_ATTRIBUTE_REPARSE_POINT）。
package personal_context

import (
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// isReparsePointPlatform 既有 Windows 路径是否为文件系统重解析点。
// Python: path_safety.py:114-121（st_file_attributes & FILE_ATTRIBUTE_REPARSE_POINT=0x400）
func isReparsePointPlatform(pathStr string) bool {
	extended := extendedPathWindows(pathStr)
	// Python: path.lstat().st_file_attributes —— Lstat 语义（不跟随最终段）
	ptr, err := syscall.UTF16PtrFromString(extended)
	if err != nil {
		return false
	}
	attributes, err := windows.GetFileAttributes(ptr)
	if err != nil {
		return false
	}
	return attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// extendedPathWindows 返回 Windows 扩展路径而不解析链接。
// Python: path_safety.py:61-74 _extended_path（ntpath.splitdrive → \\?\ 与 \\?\UNC）。
// filepath.VolumeName 等价 splitdrive：盘符形如 "C:"，UNC 形如 "\\server\\share"。
func extendedPathWindows(pathStr string) string {
	absolute := mustAbsolute(pathStr)
	if strings.HasPrefix(absolute, `\\?\`) {
		return absolute
	}
	volume := filepath.VolumeName(absolute)
	if strings.HasPrefix(volume, `\\`) {
		// UNC：\\server\share\rest → \\?\UNC\server\share\rest
		return `\\?\UNC\` + absolute[2:]
	}
	if volume != "" {
		// 盘符：C:\rest → \\?\C:\rest
		return `\\?\` + absolute
	}
	// 无卷名（相对/裸路径）→ Python splitdrive 返回 ("", path)，
	// namespace_root = "\\\\?\\" + ""，join 结果仍以 \\?\ 开头
	return `\\?\` + strings.TrimLeft(absolute, `\/`)
}
