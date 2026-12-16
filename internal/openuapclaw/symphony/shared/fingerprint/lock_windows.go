//go:build windows

package fingerprint

import (
	"os"

	"golang.org/x/sys/windows"
)

// acquireProcessLock 非阻塞获取进程锁（Windows 等价实现：LockFileEx 独占 + 立即失败）。
// 已知偏差（平台差异）：Windows 无 flock，改用 LockFileEx LOCKFILE_EXCLUSIVE_LOCK|FAIL_IMMEDIATELY，
// 语义等价（非阻塞独占锁，进程崩溃由内核自动释放）；锁文件残留同样无害。
func acquireProcessLock(path string) (*processLock, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	var overlapped windows.Overlapped
	if err := lockFileExclusive(windows.Handle(file.Fd()), &overlapped); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &processLock{path: path, file: file}, nil
}

// releaseProcessLock 释放进程锁（仅解锁关闭，不删锁文件，对齐 flock 语义）
func releaseProcessLock(lock *processLock) error {
	if lock == nil || lock.file == nil {
		return nil
	}
	var overlapped windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(lock.file.Fd()), 0, 1, 0, &overlapped)
	_ = lock.file.Close()
	return nil
}

// lockFileExclusive 对首字节加非阻塞独占锁
func lockFileExclusive(handle windows.Handle, overlapped *windows.Overlapped) error {
	return windows.LockFileEx(handle,
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped)
}
