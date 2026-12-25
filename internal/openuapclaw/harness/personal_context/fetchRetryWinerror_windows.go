// fetchRetryWinerror.go —— Windows 共享冲突 errno 判定。
// 对应 Python 代码：fetch/retry.py:94 getattr(root, "winerror", None) in {32, 33}
package personal_context

import "syscall"

// winerrorFileBusy 判定 errno 是否为 Windows 共享冲突（ERROR_SHARING_VIOLATION=32 / ERROR_LOCK_VIOLATION=33）。
func winerrorFileBusy(errno syscall.Errno) bool {
	return errno == 32 || errno == 33
}
