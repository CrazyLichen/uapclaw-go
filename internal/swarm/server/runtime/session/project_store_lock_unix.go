//go:build !windows

package session

import (
	"os"
	"syscall"
	"time"
)

// projectLockTimeoutMessage 获取文件锁超时的错误文案（对齐 Python Unix 分支）。
const projectLockTimeoutMessage = "timeout acquiring projects.json lock"

// projectLockPollInterval 文件锁轮询间隔（对齐 Python Unix time.sleep(0.05)）。
const projectLockPollInterval = 50 * time.Millisecond

// tryLockProjectFile 尝试非阻塞获取排他文件锁。
func tryLockProjectFile(handle *os.File) (bool, error) {
	err := syscall.Flock(int(handle.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN || err == syscall.EINTR {
		return false, nil
	}
	return false, err
}

// unlockProjectFile 释放文件锁。
func unlockProjectFile(handle *os.File) {
	_ = syscall.Flock(int(handle.Fd()), syscall.LOCK_UN)
}

// fsyncDirectory 对父目录 fsync，确保 rename 目录项落盘。
func fsyncDirectory(dir string) {
	dirFile, err := os.Open(dir)
	if err != nil {
		return
	}
	defer func() { _ = dirFile.Close() }()
	_ = dirFile.Sync()
}
