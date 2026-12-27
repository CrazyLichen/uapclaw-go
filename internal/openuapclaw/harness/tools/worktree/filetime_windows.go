//go:build windows

package worktree

import (
	"os"
	"syscall"
	"time"
)

// sourceAccessTime 读取文件访问时间（Windows 通过 Win32FileAttributeData 提取）。
func sourceAccessTime(info os.FileInfo) time.Time {
	if info == nil {
		return time.Time{}
	}
	if sys, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && sys != nil {
		return time.Unix(0, sys.LastAccessTime.Nanoseconds())
	}
	return info.ModTime()
}
