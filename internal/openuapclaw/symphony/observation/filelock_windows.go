//go:build windows

package observation

import "golang.org/x/sys/windows"

// flockTryNonBlocking 尝试非阻塞独占文件锁（LockFileEx 首字节独占立即失败）。
func flockTryNonBlocking(fd int) error {
	var overlapped windows.Overlapped
	return windows.LockFileEx(windows.Handle(fd),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
}

// flockUnlock 释放文件锁（UnlockFileEx）。
func flockUnlock(fd int) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(fd), 0, 1, 0, &overlapped)
}
