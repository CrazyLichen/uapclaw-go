//go:build !windows

// fileIdentity 平台实现：Unix 取 syscall.Stat_t 的 Dev/Ino。
package session

import (
	"os"
	"syscall"
)

// fileIdentityOf 返回文件设备号与 inode。
func fileIdentityOf(info os.FileInfo) (uint64, uint64) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev), uint64(st.Ino)
	}
	return 0, 0
}
