package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLoad_嵌入兜底 无覆盖目录时返回 embed 内容（四模板非空 + 关键节存在）。
func TestLoad_嵌入兜底(t *testing.T) {
	cases := []struct {
		name    string
		mustHas []string
	}{
		{"polish_zh.md", []string{"{question}", "工单排查助手", "历史案例"}},
		{"classify_zh.md", []string{"confirmed", "用户回应"}},
		{"match_symptom_zh.md", []string{"{symptoms}", "{response}", "matched"}},
		{"diagnosis_completion_zh.md", []string{"standalone_query", "改写"}},
		{"diagnosis_identity_zh.md", []string{"# 角色", "# 工作方法", "# 输出要求"}},
		{"vision_extract_zh.md", []string{"error_code", "JSON"}},
		{"settle_extract_zh.md", []string{"symptom_brief", "案例正文"}},
		{"match_symptom_zh.md", []string{"{symptoms}", "{response}", "matched"}},
	}
	for _, tc := range cases {
		text, err := Load(tc.name)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if strings.TrimSpace(text) == "" {
			t.Errorf("%s: 模板为空", tc.name)
		}
		for _, keyword := range tc.mustHas {
			if !strings.Contains(text, keyword) {
				t.Errorf("%s: 缺关键内容 %q", tc.name, keyword)
			}
		}
	}
}

// TestLoad_覆盖优先 overrideDirRoot + loadFrom 真实分支：覆盖文件优先于 embed。
func TestLoad_覆盖优先(t *testing.T) {
	dir := t.TempDir()
	overridePath := filepath.Join(dir, "agent", "workspace", "prompts", "diagnosis")
	if err := os.MkdirAll(overridePath, 0o755); err != nil {
		t.Fatal(err)
	}
	// overrideDirRoot 以 agent/workspace 为根（AgentWorkspaceDir 语义）
	wsRoot := filepath.Join(dir, "agent", "workspace")
	if got := overrideDirRoot(wsRoot); got != overridePath {
		t.Fatalf("overrideDirRoot 解析错误: %s", got)
	}
	marker := "# 覆盖版本标记"
	if err := os.WriteFile(filepath.Join(overridePath, "polish_zh.md"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	data, ok := loadFrom(overridePath, "polish_zh.md")
	if !ok || data != marker {
		t.Fatalf("覆盖读取失败: ok=%v text=%q", ok, data)
	}
}

// TestLoad_覆盖缺失回落 loadFrom 目录空/文件缺失/空文件三分支回落 embed。
func TestLoad_覆盖缺失回落(t *testing.T) {
	dir := t.TempDir()
	if got := overrideDirRoot(dir); got != "" {
		t.Fatalf("不存在目录应返回空串: %s", got)
	}
	if _, ok := loadFrom("", "polish_zh.md"); ok {
		t.Fatal("空目录应回落 embed")
	}
	overridePath := filepath.Join(dir, "agent", "workspace", "prompts", "diagnosis")
	if err := os.MkdirAll(overridePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadFrom(overridePath, "missing_zh.md"); ok {
		t.Fatal("文件缺失应回落 embed")
	}
	if err := os.WriteFile(filepath.Join(overridePath, "blank_zh.md"), []byte("  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadFrom(overridePath, "blank_zh.md"); ok {
		t.Fatal("空覆盖文件应视为无效回落 embed")
	}
	// 回落后 embed 原文可达
	text, err := Load("vision_extract_zh.md")
	if err != nil || !strings.Contains(text, "error_code") {
		t.Fatalf("回落 embed 失败: %v %q", err, text)
	}
}

// TestMustLoad_Panic分支 不存在的模板名 → MustLoad panic（包内容损坏暴露）。
func TestMustLoad_Panic分支(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("MustLoad 对缺失模板应 panic")
		}
	}()
	MustLoad("不存在的模板_zh.md")
}
