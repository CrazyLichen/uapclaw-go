package subagent_runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// TestTurnOutputAggregator_流式聚合 校验 llm_output/answer 聚合语义。
func TestTurnOutputAggregator_流式聚合(t *testing.T) {
	a := NewTurnOutputAggregator()
	a.Consume(stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "he"}})
	a.Consume(&stream.OutputSchema{Type: "llm_reasoning", Payload: map[string]any{"content": "think"}})
	a.Consume(map[string]any{"type": "answer", "payload": map[string]any{"content": "llo"}})
	if got := a.Output(); got != "hello" {
		t.Fatalf("output=%q", got)
	}
	if got := a.ReasoningText(); got != "think" {
		t.Fatalf("reasoning=%q", got)
	}
	if a.IsError() {
		t.Fatal("不应为 error")
	}
	// answer.output 覆盖累积
	a.Consume(stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "final"}})
	if got := a.Output(); got != "final" {
		t.Fatalf("answer.output 应覆盖: %q", got)
	}
	// 非字典 payload 忽略
	a.Consume(stream.OutputSchema{Type: "answer", Payload: "bad"})
	a.Consume(nil)
}

// TestTurnOutputAggregator_错误结果类型 校验 is_error 判定。
func TestTurnOutputAggregator_错误结果类型(t *testing.T) {
	a := NewTurnOutputAggregator()
	a.Consume(stream.OutputSchema{Type: "answer", Payload: map[string]any{"result_type": "error", "output": "boom"}})
	if !a.IsError() || a.Output() != "boom" {
		t.Fatalf("error 语义不对: %v %q", a.IsError(), a.Output())
	}
}

// TestOutputFile_输出路径与写入 校验路径解析、越界拒绝与写入。
func TestOutputFile_输出路径与写入(t *testing.T) {
	root := t.TempDir()
	path, err := ResolveOutputPath(root, "sub1", "task1")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := filepath.Join(root, SubAgentsDir, "sub1", OutputsDir, "task1.md")
	if path != want {
		t.Fatalf("path=%q want=%q", path, want)
	}
	if _, err := ResolveOutputPath(root, "sub1", "../escape"); err == nil {
		t.Fatal("越界 task id 应报错")
	}
	written, err := WriteTurnOutput(root, "sub1", "task1", "content")
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	data, err := os.ReadFile(written)
	if err != nil || string(data) != "content" {
		t.Fatalf("读回失败: %v %q", err, data)
	}
}

// TestOutputFile_工作空间根解析 校验 deep_config/workspace/root_path 反射读取。
func TestOutputFile_工作空间根解析(t *testing.T) {
	if got := ResolveParentWorkspaceRoot(nil); got != absPath(".") {
		t.Fatalf("nil parent: %q", got)
	}
	type ws struct{ RootPath string }
	type cfg struct{ Workspace *ws }
	type agent struct{ DeepConfig func() *cfg }
	root := t.TempDir()
	a := &agent{DeepConfig: func() *cfg { return &cfg{Workspace: &ws{RootPath: root}} }}
	if got := ResolveParentWorkspaceRoot(a); got != root {
		t.Fatalf("root=%q want=%q", got, root)
	}
	// workspace 为字符串的错误形态（应对齐 Python isinstance(workspace, str)）
	type cfgStr struct{ Workspace any }
	type agentStr struct{ DeepConfig func() *cfgStr }
	a2 := &agentStr{DeepConfig: func() *cfgStr { return &cfgStr{Workspace: root} }}
	if got := ResolveParentWorkspaceRoot(a2); got != root {
		t.Fatalf("str workspace=%q", got)
	}
}

// TestOutputFile_反射辅助函数 校验 attrString/attrValue/nilLike 边界。
func TestOutputFile_反射辅助函数(t *testing.T) {
	if attrString("x", "") != "x" || attrString(123, "") != "" {
		t.Fatal("attrString 基础语义不对")
	}
	if !isNilLike(nil) || isNilLike(1) {
		t.Fatal("isNilLike 不对")
	}
	if attrValue(123, "x") != nil {
		t.Fatal("非结构体应返回 nil")
	}
	if !strings.Contains(absPath("."), string(filepath.Separator)) {
		t.Fatal("absPath 应返回绝对路径")
	}
}
