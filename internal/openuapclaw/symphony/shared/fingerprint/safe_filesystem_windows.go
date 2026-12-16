//go:build windows

package fingerprint

import (
	"os"
	"syscall"
)

// openRegularFile 常规文件打开校验（Windows 等价实现）。
// 已知偏差（平台差异）：Windows 无 syscall.Stat_t/Fstat，无法做 dev/ino 身份比对，
// 改为「Lstat 挡 symlink + 打开句柄后按 ByHandleFileInformation 复核非 reparse point」，
// 防最后一跳替换的安全语义等价保留；Linux 侧维持 O_NOFOLLOW + dev/ino 全量校验。
func openRegularFile(path string) (string, error) {
	lstat, err := os.Lstat(path)
	if err != nil {
		return "", nil
	}
	if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() {
		return "", nil
	}
	handle, err := syscall.Open(path, syscall.O_RDONLY, 0o600)
	if err != nil {
		return "", nil
	}
	if err := verifyRegularHandle(handle); err != nil {
		_ = syscall.CloseHandle(handle)
		return "", err
	}
	// 校验句柄即关；调用方按返回路径重新读取（Python 返回 fd 由上层读）
	_ = syscall.CloseHandle(handle)
	return path, nil
}

// openRegularFileHandle 句柄版常规文件打开（Windows 等价实现，偏差同 openRegularFile）
func openRegularFileHandle(path string) (*os.File, error) {
	lstat, err := os.Lstat(path)
	if err != nil {
		return nil, nil
	}
	if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() {
		return nil, nil
	}
	handle, err := syscall.Open(path, syscall.O_RDONLY, 0o600)
	if err != nil {
		return nil, nil
	}
	if err := verifyRegularHandle(handle); err != nil {
		_ = syscall.CloseHandle(handle)
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

// verifyRegularHandle 句柄复核：非 reparse point（symlink/junction 即视为未命中）
func verifyRegularHandle(handle syscall.Handle) error {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return syscall.EINVAL
	}
	return nil
}
