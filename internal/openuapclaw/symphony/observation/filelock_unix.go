//go:build !windows

package observation

import "syscall"

// flockTryNonBlocking 尝试非阻塞独占文件锁（flock LOCK_EX|LOCK_NB）。
func flockTryNonBlocking(fd int) error {
	return syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
}

// flockUnlock 释放文件锁（flock LOCK_UN）。
func flockUnlock(fd int) error {
	return syscall.Flock(fd, syscall.LOCK_UN)
}
