//go:build !windows

package fingerprint

import (
	"os"
	"syscall"
)

// acquireProcessLock 非阻塞获取进程锁（对齐 FileLock.acquire(timeout=0)：flock LOCK_EX|LOCK_NB）
func acquireProcessLock(path string) (*processLock, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &processLock{path: path, file: file}, nil
}

// releaseProcessLock 释放进程锁（flock 语义：仅解锁关闭，不删锁文件）
func releaseProcessLock(lock *processLock) error {
	if lock == nil || lock.file == nil {
		return nil
	}
	_ = syscall.Flock(int(lock.file.Fd()), syscall.LOCK_UN)
	_ = lock.file.Close()
	return nil
}
