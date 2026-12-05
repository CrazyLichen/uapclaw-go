package kbadmin

import (
	"strings"
	"testing"
)

// TestRenderSummaryPrompt_占位替换 30.4：{{language}} 替换 + 正文附加
func TestRenderSummaryPrompt_占位替换(t *testing.T) {
	out := RenderSummaryPrompt("中文", "这是正文")
	if !strings.Contains(out, "中文") || !strings.Contains(out, "这是正文") ||
		strings.Contains(out, "{{language}}") {
		t.Fatalf("summary prompt 占位符未正确替换")
	}
}

// TestRenderQuestionsPrompt_占位替换 30.4：五占位符全替换
func TestRenderQuestionsPrompt_占位替换(t *testing.T) {
	out := RenderQuestionsPrompt(3, "中文", "doc.txt", "chunk 正文", "", "")
	if !strings.Contains(out, "3") || !strings.Contains(out, "chunk 正文") ||
		!strings.Contains(out, "doc.txt") || strings.Contains(out, "{{") {
		t.Fatalf("questions prompt 占位符未正确替换")
	}
	// 语境非空传入也应替换
	out2 := RenderQuestionsPrompt(3, "中文", "d", "c", "上文", "")
	if strings.Contains(out2, "{{context}}") || !strings.Contains(out2, "上文") {
		t.Fatalf("context 占位符未正确替换")
	}
}

// TestWKPrompts_原文完整性 30.4：提示词含 WK 原文标志段（防搬运时丢失内容）
func TestWKPrompts_原文完整性(t *testing.T) {
	for _, marker := range []string{"document profiling expert", "typical_question",
		"No textual content was extractable"} {
		if !strings.Contains(wkSummaryPrompt, marker) {
			t.Fatalf("summary prompt 缺原文标志段: %s", marker)
		}
	}
	for _, marker := range []string{"question generation assistant", "<main_content>",
		"Generate {{question_count}} questions", "CRITICAL: Language Rule"} {
		if !strings.Contains(wkQuestionsPrompt, marker) {
			t.Fatalf("questions prompt 缺原文标志段: %s", marker)
		}
	}
}
