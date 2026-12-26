//go:build !windows

// GitCode 工作区校验的 inode 视图（Unix 构建）。
// Python: gitcode.py:278-303 的 st_dev/st_ino/st_nlink。
package personal_context

import (
	"os"
	"syscall"
)

// statNlink 返回文件的硬链接计数。
func statNlink(info os.FileInfo) uint64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat != nil {
		return stat.Nlink
	}
	return 1
}

// statDevIno 返回 (dev, ino, available)；不可用平台返回 (0, 0, false)。
// Python: gitcode.py:294 file_id = (st_dev, st_ino)
func statDevIno(info os.FileInfo) (uint64, uint64, bool) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat != nil {
		return uint64(stat.Dev), uint64(stat.Ino), true
	}
	return 0, 0, false
}
