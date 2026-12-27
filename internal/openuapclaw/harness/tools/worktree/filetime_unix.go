//go:build !windows

package worktree

import (
	"os"
	"reflect"
	"time"
)

// sourceAccessTime 读取文件访问时间（Unix 平台通过 Stat_t 的时间字段提取）。
// 对齐 Python shutil.copy2 保留 atime 行为；无法提取时回退 mtime。
func sourceAccessTime(info os.FileInfo) time.Time {
	if info == nil {
		return time.Time{}
	}
	sys := info.Sys()
	if sys == nil {
		return info.ModTime()
	}
	v := reflect.ValueOf(sys)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return info.ModTime()
	}
	// Linux: Atim；Darwin/BSD: Atimespec；部分平台: Atime
	for _, fieldName := range []string{"Atim", "Atimespec", "Atime"} {
		f := v.FieldByName(fieldName)
		if !f.IsValid() || f.Kind() != reflect.Struct {
			continue
		}
		sec := f.FieldByName("Sec")
		nsec := f.FieldByName("Nsec")
		if sec.IsValid() && sec.CanInt() && nsec.IsValid() && nsec.CanInt() {
			return time.Unix(sec.Int(), nsec.Int())
		}
	}
	return info.ModTime()
}
