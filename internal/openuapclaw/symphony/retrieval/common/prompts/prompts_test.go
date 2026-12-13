package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLoadPromptYaml_内置资源 默认目录加载内置 yaml
func TestLoadPromptYaml_内置资源(t *testing.T) {
	data, err := LoadPromptYaml(IndexingYAML)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if _, ok := data["group_discovery"]; !ok {
		t.Fatalf("indexing.yaml missing group_discovery key, keys=%v", len(data))
	}
}

// TestLoadPromptYaml_文件名校验 空名/带路径名拒绝
func TestLoadPromptYaml_文件名校验(t *testing.T) {
	for _, name := range []string{"", "a/b.yaml", "../x.yaml"} {
		if _, err := LoadPromptYaml(name); err == nil {
			t.Fatalf("filename %q should be rejected", name)
		}
	}
}

// TestLoadPromptYaml_未找到 三级查找全失败报错
func TestLoadPromptYaml_未找到(t *testing.T) {
	t.Setenv("SYMPHONY_PROMPT_DIR", t.TempDir())
	if _, err := LoadPromptYaml("missing.yaml"); err == nil {
		t.Fatal("expected error for missing file")
	}
}

// TestLoadPromptYaml_覆盖目录优先 env 覆盖目录存在同名文件时优先
func TestLoadPromptYaml_覆盖目录优先(t *testing.T) {
	dir := t.TempDir()
	content := "custom_key: 覆盖值\n"
	if err := os.WriteFile(filepath.Join(dir, IndexingYAML), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SYMPHONY_PROMPT_DIR", dir)
	ClearCache()
	data, err := LoadPromptYaml(IndexingYAML)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if _, ok := data["custom_key"]; !ok {
		t.Fatalf("override dir not used, keys=%v", data)
	}
}

// TestGetPrompt_Key导航与占位保留 key 链导航 + {variable} 占位保留 + 字面花括号加倍
func TestGetPrompt_Key导航与占位保留(t *testing.T) {
	raw := "hello {name} {\"literal\": 1}\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, IndexingYAML),
		[]byte("group_discovery: |\n  "+strings.ReplaceAll(raw, "\n", "\n  ")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SYMPHONY_PROMPT_DIR", dir)
	ClearCache()
	got, err := GetPrompt(IndexingYAML, "group_discovery")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	want := "hello {name} {{\"literal\": 1}}"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// TestGetPrompt_缺Key 缺 key 报错
func TestGetPrompt_缺Key(t *testing.T) {
	if _, err := GetPrompt(IndexingYAML, "no_such_key"); err == nil {
		t.Fatal("expected missing key error")
	}
}

// TestGetPrompt_空提示词 值为空串报错
func TestGetPrompt_空提示词(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, IndexingYAML), []byte("empty_key: \"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SYMPHONY_PROMPT_DIR", dir)
	ClearCache()
	if _, err := GetPrompt(IndexingYAML, "empty_key"); err == nil {
		t.Fatal("expected empty prompt error")
	}
}

// TestGetPromptDir 无 env 返回内置标记，有 env 返回覆盖目录
func TestGetPromptDir(t *testing.T) {
	if got := GetPromptDir(); got != "<builtin>" {
		t.Fatalf("got %q want <builtin>", got)
	}
	dir := t.TempDir()
	t.Setenv("SYMPHONY_PROMPT_DIR", dir)
	if got := GetPromptDir(); got != dir {
		t.Fatalf("got %q want %q", got, dir)
	}
}

// TestClearCache 缓存清空后重读覆盖目录生效
func TestClearCache(t *testing.T) {
	ClearCache()
	if _, err := LoadPromptYaml(AgenticRetrievalYAML); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	ClearCache()
	yamlCacheMu.RLock()
	_, ok := yamlCache[AgenticRetrievalYAML]
	yamlCacheMu.RUnlock()
	if ok {
		t.Fatal("cache should be empty after ClearCache")
	}
}
