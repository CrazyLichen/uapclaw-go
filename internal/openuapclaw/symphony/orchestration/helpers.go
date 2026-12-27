package orchestration

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// helpers.go 编排包与 artifacts 子包共享的轻量助手本地副本：
// 原同包私有函数随 artifacts.go 迁入子包，Go 包边界下按原语义保留。

// strOrEmpty any 转 string，nil/非串为空（对齐 Python str(...) 宽松语义的安全子集）
func strOrEmpty(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

// mapEqual 两 map 键值全等（浅层，对齐 Python dict ==）
func mapEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || fmt.Sprint(v) != fmt.Sprint(bv) {
			return false
		}
	}
	return true
}

// withCause 异常选项适配
func withCause(err error) exception.ErrorOption {
	return exception.WithCause(err)
}

// raiseError 统一 Symphony 异常构造（对齐 errors.raise_error / raise_error：
// Go 采用返回 error 约定，调用点直接 return；details 摊平为 WithDetails）
func raiseError(status exception.StatusCode, reason string, details map[string]any, opts ...exception.ErrorOption) error {
	allOpts := make([]exception.ErrorOption, 0, len(opts)+2)
	allOpts = append(allOpts, exception.WithMsg(reason))
	if details != nil {
		allOpts = append(allOpts, exception.WithDetails(details))
	}
	allOpts = append(allOpts, opts...)
	return exception.BuildError(status, allOpts...)
}

// isFile 路径存在且为普通文件
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// readJSON 读取 JSON 对象文件（对齐 artifacts.py:353）
func readJSON(path string) (map[string]any, error) {
	if !isFile(path) {
		return nil, fmt.Errorf("Missing Symphony graph artifact: %s %w", path, fs.ErrNotExist)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("Symphony graph artifact must be an object: %s", path)
	}
	if payload == nil {
		return nil, fmt.Errorf("Symphony graph artifact must be an object: %s", path)
	}
	return payload, nil
}
