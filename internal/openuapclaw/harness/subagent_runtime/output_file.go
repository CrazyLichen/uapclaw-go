package subagent_runtime

import (
	"fmt"
	"os"
	"path/filepath"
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
// workspaceRoot 为空或空白时回退当前目录。
// Python: resolve_parent_workspace_root (output_file.py:16)
func ResolveParentWorkspaceRoot(workspaceRoot string) string {
	trimmed := strings.TrimSpace(workspaceRoot)
	if trimmed == "" {
		return absPath(".")
	}
	return absPath(trimmed)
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
