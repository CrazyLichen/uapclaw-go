package observation

import (
	"fmt"
	"os"
	"time"
)

// defaultLockTimeout 文件锁默认等待上限（对齐 store.py FileLock timeout=30）。
const defaultLockTimeout = 30 * time.Second

// acquireFileLock 获取指定路径的独占文件锁；返回释放函数。
func acquireFileLock(path string, timeout time.Duration) (func(), error) {
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		lockErr := flockTryNonBlocking(int(file.Fd()))
		if lockErr == nil {
			return func() {
				_ = flockUnlock(int(file.Fd()))
				_ = file.Close()
			}, nil
		}
		if timeout >= 0 && time.Now().After(deadline) {
			_ = file.Close()
			return nil, fmt.Errorf("Timeout while acquiring file lock: %s", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// dirOf 返回路径的父目录（无分隔符时返回当前目录）。
func dirOf(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' || path[i] == '\\' {
			return path[:i]
		}
	}
	return "."
}
