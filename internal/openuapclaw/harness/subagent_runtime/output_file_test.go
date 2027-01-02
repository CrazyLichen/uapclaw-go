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

// TestOutputFile_工作空间根解析 校验工作空间根字符串归一化与空值回退。
func TestOutputFile_工作空间根解析(t *testing.T) {
	if got := ResolveParentWorkspaceRoot(""); got != absPath(".") {
		t.Fatalf("空工作空间: %q", got)
	}
	if got := ResolveParentWorkspaceRoot("   "); got != absPath(".") {
		t.Fatalf("空白工作空间: %q", got)
	}
	root := t.TempDir()
	if got := ResolveParentWorkspaceRoot("  " + root + "  "); got != root {
		t.Fatalf("root=%q want=%q", got, root)
	}
	if !strings.Contains(absPath("."), string(filepath.Separator)) {
		t.Fatal("absPath 应返回绝对路径")
	}
}
