//go:build windows

// fileIdentity 平台实现：Windows 无标准 dev/ino → 恒 0，
// 快照校验退化为 size 比对（偏差：见 spec web-history-cursor）。
package session

import "os"

// fileIdentityOf 返回占位设备号与 inode。
func fileIdentityOf(info os.FileInfo) (uint64, uint64) { return 0, 0 }
