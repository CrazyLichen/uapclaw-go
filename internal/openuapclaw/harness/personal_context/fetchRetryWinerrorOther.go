//go:build !windows

// fetchRetryWinerrorOther.go —— 非 Windows 平台恒无 winerror。
// 对应 Python 代码：fetch/retry.py:94 getattr(root, "winerror", None) 缺省 None 分支
package personal_context

import "syscall"

// winerrorFileBusy 非 Windows 平台不存在 winerror 属性，恒返回 false（偏差 D-24.3a-7 同款口径）。
func winerrorFileBusy(errno syscall.Errno) bool {
	_ = errno
	return false
}
