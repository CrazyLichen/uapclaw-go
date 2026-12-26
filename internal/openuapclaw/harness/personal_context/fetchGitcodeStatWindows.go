//go:build windows

// GitCode 工作区校验的 inode 视图（Windows 构建：无 POSIX dev/ino/nlink）。
// Python: gitcode.py:283-303 注释即指出 Windows Python 构建存在零值文件 ID，
// 此处按 nlink=1 兜底；reparse point 守卫随批3 平台批裁决（spec ⑦）。
package personal_context

import "os"

// statNlink 返回文件的硬链接计数（Windows 构建恒 1）。
func statNlink(info os.FileInfo) uint64 {
	return 1
}

// statDevIno 返回 (dev, ino, available)；Windows 构建恒不可用。
func statDevIno(info os.FileInfo) (uint64, uint64, bool) {
	return 0, 0, false
}
