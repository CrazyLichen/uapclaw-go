//go:build windows

package session

import (
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// projectLockTimeoutMessage 获取文件锁超时的错误文案（对齐 Python Windows 分支）。
const projectLockTimeoutMessage = "timeout acquiring resource file lock"

// projectLockPollInterval 文件锁轮询间隔（对齐 Python Windows time.sleep(min(0.005, remaining))）。
const projectLockPollInterval = 5 * time.Millisecond

// tryLockProjectFile 尝试非阻塞获取排他文件锁。
func tryLockProjectFile(handle *os.File) (bool, error) {
	var overlapped windows.Overlapped
	err := windows.LockFileEx(windows.Handle(handle.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &overlapped)
	if err == nil {
		return true, nil
	}
	if err == windows.ERROR_LOCK_VIOLATION || err == windows.ERROR_IO_PENDING {
		return false, nil
	}
	return false, err
}

// unlockProjectFile 释放文件锁。
func unlockProjectFile(handle *os.File) {
	var overlapped windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(handle.Fd()), 0, 1, 0, &overlapped)
}

// fsyncDirectory Windows 无法对目录 fsync，跳过（对齐 Python _fsync_dir）。
func fsyncDirectory(string) {}
