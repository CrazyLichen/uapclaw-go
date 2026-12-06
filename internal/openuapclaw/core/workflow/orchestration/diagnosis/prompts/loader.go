package prompts

import (
	"os"
	"path/filepath"
	"strings"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// overrideDirName workspace 覆盖目录相对 AgentWorkspaceDir 的路径段
	// （~/.uapclaw/agent/workspace/prompts/diagnosis/，spec 31.6b §4.1）
	overrideDirName = "prompts/diagnosis"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// Load 返回模板文本：workspace 覆盖目录同名文件优先，embed 兜底。
// 覆盖文件不存在/读失败 → 静默回落 embed（覆盖是可选机制，spec 31.6b §6 不 fail）。
// name 形如 "diagnosis_identity_zh.md"（含后缀，含 _zh 语言段）。
func Load(name string) (string, error) {
	if data, ok := loadFrom(resolveOverrideDir(), name); ok {
		return data, nil
	}
	data, err := templatesFS.ReadFile(name)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// MustLoad 模板加载（embed 兜底保证存在；失败 panic=包内容损坏，启动期暴露）。
func MustLoad(name string) string {
	text, err := Load(name)
	if err != nil {
		panic("diagnosis prompts: load " + name + ": " + err.Error())
	}
	return text
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resolveOverrideDir 解析覆盖目录（不存在返回空串；Stat 开销可忽略，不做缓存）。
func resolveOverrideDir() string {
	return overrideDirRoot(pathutil.AgentWorkspaceDir())
}

// overrideDirRoot 由 workspace 根拼覆盖目录（存在性判定抽出便于测试）。
func overrideDirRoot(workspaceRoot string) string {
	dir := filepath.Join(workspaceRoot, overrideDirName)
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}

// loadFrom 覆盖目录读取（目录空/文件缺失/读失败均回落 embed）。
func loadFrom(dir, name string) (string, bool) {
	if dir == "" {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "", false
	}
	if strings.TrimSpace(string(data)) == "" {
		// 空覆盖文件视为无效覆盖（防手误清空文件导致提示词丢失）
		return "", false
	}
	return string(data), true
}
