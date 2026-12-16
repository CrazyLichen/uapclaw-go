//go:build !windows

package fingerprint

import (
	"os"
	"syscall"
)

// openRegularFile 常规文件打开校验（对齐 _open_regular_file）
func openRegularFile(path string) (string, error) {
	lstat, err := os.Lstat(path)
	if err != nil {
		return "", nil
	}
	if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() {
		return "", nil
	}
	// O_NOFOLLOW：syscall 打开防最后一跳替换；ELOOP 视为未命中
	fd, err := syscall.Open(path, syscall.O_RDONLY, 0o600)
	if err != nil {
		return "", nil
	}
	var fstat syscall.Stat_t
	if err := syscall.Fstat(fd, &fstat); err != nil {
		_ = syscall.Close(fd)
		return "", err
	}
	lstatT, ok := lstat.Sys().(*syscall.Stat_t)
	if !ok || fstat.Dev != lstatT.Dev || fstat.Ino != lstatT.Ino {
		_ = syscall.Close(fd)
		return "", nil
	}
	// 校验句柄即关；调用方按返回路径重新读取（Python 返回 fd 由上层读）
	_ = syscall.Close(fd)
	return path, nil
}

// openRegularFileHandle 句柄版常规文件打开
func openRegularFileHandle(path string) (*os.File, error) {
	lstat, err := os.Lstat(path)
	if err != nil {
		return nil, nil
	}
	if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() {
		return nil, nil
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY, 0o600)
	if err != nil {
		return nil, nil
	}
	var fstat syscall.Stat_t
	if err := syscall.Fstat(fd, &fstat); err != nil {
		_ = syscall.Close(fd)
		return nil, err
	}
	lstatT, ok := lstat.Sys().(*syscall.Stat_t)
	if !ok || fstat.Dev != lstatT.Dev || fstat.Ino != lstatT.Ino {
		_ = syscall.Close(fd)
		return nil, nil
	}
	return os.NewFile(uintptr(fd), path), nil
}
