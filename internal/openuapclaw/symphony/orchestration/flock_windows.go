//go:build windows

package orchestration

import (
	"golang.org/x/sys/windows"
)

// flockTryNonBlocking 对已打开文件尝试非阻塞独占锁（Windows 等价实现：LockFileEx 首字节独占 + 立即失败）。
// 已知偏差（平台差异）：Windows 无 flock，语义等价（非阻塞独占，进程崩溃内核自动释放）。
func flockTryNonBlocking(fd int) error {
	var overlapped windows.Overlapped
	return windows.LockFileEx(windows.Handle(fd),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
}

// flockUnlock 解锁（UnlockFileEx，与加锁同偏移同长度）
func flockUnlock(fd int) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(fd), 0, 1, 0, &overlapped)
}
