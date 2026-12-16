//go:build !windows

package orchestration

import (
	"syscall"
)

// flockTryNonBlocking 对已打开文件尝试非阻塞独占锁（flock LOCK_EX|LOCK_NB，成功返回 nil）
func flockTryNonBlocking(fd int) error {
	return syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
}

// flockUnlock 解锁（flock LOCK_UN）
func flockUnlock(fd int) error {
	return syscall.Flock(fd, syscall.LOCK_UN)
}
