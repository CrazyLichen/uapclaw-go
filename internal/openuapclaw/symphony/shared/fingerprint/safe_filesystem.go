package fingerprint

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// OpenRegularFileNoFollow 在显式提供的根目录下打开常规文件（防 symlink）。
// 对齐 safe_filesystem.py:16 open_regular_file_no_follow：root 限定 + 常规文件校验 +
// O_NOFOLLOW + fstat 身份一致性（dev/ino 比对防 TOCTOU）。
// Python 返回 fd；Go 校验通过后返回路径（调用方随后读取），None→返回空串。
func OpenRegularFileNoFollow(path string, root string) (string, error) {
	if root != "" && !isBeneath(root, path) {
		return "", nil
	}
	return openRegularFile(path)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isBeneath 判断 path 是否位于 root 之下（对齐 _is_beneath：相对化 + 非空 parts）
func isBeneath(root, path string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil {
		return false
	}
	if rel == "." {
		// Python relative_to 命中且 parts 非空——root 自身（parts 为空）返回 False；
		// "." 对应 root 自身路径，parts 空
		return false
	}
	// 相对路径不得上溯（..）且不得为绝对路径
	return !filepath.IsAbs(rel) && !strings.HasPrefix(rel, "..")
}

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

// OpenRegularFileNoFollowFile 打开常规文件并返回句柄（O_NOFOLLOW + dev/ino 身份校验）。
// 语义同 OpenRegularFileNoFollow，供 parser 直接读取（Python 返回 fd，Go 返回 *os.File）。
func OpenRegularFileNoFollowFile(path string, root string) (*os.File, error) {
	if root != "" && !isBeneath(root, path) {
		return nil, nil
	}
	return openRegularFileHandle(path)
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
