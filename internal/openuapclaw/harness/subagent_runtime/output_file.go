package subagent_runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SubAgentsDir 子代理输出根目录名
	// Python: SUB_AGENTS_DIR (output_file.py:12)
	SubAgentsDir = "sub_agents"
	// OutputsDir 轮次输出子目录名
	// Python: OUTPUTS_DIR (output_file.py:13)
	OutputsDir = "outputs"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveParentWorkspaceRoot 返回父代理工作空间根目录（绝对路径）。
// Python: resolve_parent_workspace_root (output_file.py:16)
func ResolveParentWorkspaceRoot(parentAgent any) string {
	deepConfig := attrValue(parentAgent, "deep_config")
	if isNilLike(deepConfig) {
		return absPath(".")
	}
	workspace := attrValue(deepConfig, "workspace")
	if isNilLike(workspace) {
		return absPath(".")
	}
	if text, ok := workspace.(string); ok {
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			return absPath(".")
		}
		return absPath(trimmed)
	}
	rootPath := attrValue(workspace, "root_path")
	if isNilLike(rootPath) || strings.TrimSpace(attrString(rootPath, "")) == "" {
		return absPath(".")
	}
	return absPath(strings.TrimSpace(attrString(rootPath, "")))
}

// ResolveOutputPath 返回单轮子代理输出文件的绝对路径。
// Python: resolve_output_path (output_file.py:31)
func ResolveOutputPath(parentWorkspaceRoot, subagentID, taskID string) (string, error) {
	base, err := filepath.Abs(filepath.Join(parentWorkspaceRoot, SubAgentsDir, subagentID, OutputsDir))
	if err != nil {
		return "", err
	}
	path, err := filepath.Abs(filepath.Join(base, taskID+".md"))
	if err != nil {
		return "", err
	}
	rel, relErr := filepath.Rel(base, path)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("unsafe subagent output path for %q", subagentID)
	}
	return path, nil
}

// WriteOutput 写入轮次输出内容并返回绝对路径。
// Python: write_output (output_file.py:44)
func WriteOutput(path, content string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// WriteTurnOutput 解析父工作空间下的轮次输出路径并写入内容。
// Python: write_turn_output (output_file.py:52)
func WriteTurnOutput(parentWorkspaceRoot, subagentID, taskID, content string) (string, error) {
	path, err := ResolveOutputPath(parentWorkspaceRoot, subagentID, taskID)
	if err != nil {
		return "", err
	}
	return WriteOutput(path, content)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// absPath 返回绝对路径，失败时返回原值。
func absPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// isNilLike 判断值是否为 nil 或 nil 指针/接口。
func isNilLike(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// attrValue 按名称读取对象字段或零参方法返回值（对应 Python getattr）。
func attrValue(obj any, name string) any {
	if isNilLike(obj) {
		return nil
	}
	v := reflect.ValueOf(obj)
	// 方法优先（如 DeepAgent.DeepConfig()）
	methodName := capitalizeFirst(name)
	if m := v.MethodByName(methodName); m.IsValid() && m.Type().NumIn() == 0 && m.Type().NumOut() >= 1 {
		out := m.Call(nil)
		if len(out) > 0 {
			return out[0].Interface()
		}
	}
	for cur := v; cur.IsValid(); {
		if cur.Kind() == reflect.Ptr || cur.Kind() == reflect.Interface {
			if cur.IsNil() {
				return nil
			}
			cur = cur.Elem()
			continue
		}
		if cur.Kind() != reflect.Struct {
			return nil
		}
		if f := cur.FieldByName(methodName); f.IsValid() && f.CanInterface() {
			if f.Kind() == reflect.Func && f.Type().NumIn() == 0 && f.Type().NumOut() >= 1 {
				out := f.Call(nil)
				if len(out) > 0 {
					return out[0].Interface()
				}
				return nil
			}
			return f.Interface()
		}
		// 嵌入字段里也查找
		if f := cur.FieldByName(name); f.IsValid() && f.CanInterface() {
			return f.Interface()
		}
		break
	}
	return nil
}

// attrString 读取对象字符串字段/方法返回值；name 为空时直接断言 obj 为字符串。
func attrString(obj any, name string) string {
	value := obj
	if name != "" {
		value = attrValue(obj, name)
	}
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

// capitalizeFirst 将 snake_case 名称转为 Go 导出名（deep_config → DeepConfig）。
func capitalizeFirst(name string) string {
	if name == "" {
		return name
	}
	parts := strings.Split(name, "_")
	var b strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}
