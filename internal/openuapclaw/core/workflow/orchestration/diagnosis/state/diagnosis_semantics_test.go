package state

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNormalizeText 格式级归一化：TrimSpace+空白折叠+去零宽；不改内容（spec §3 决议）
func TestNormalizeText(t *testing.T) {
	if got := NormalizeText("  消息\u200b发送　失败\n\n多次  "); got != "消息发送 失败 多次" {
		t.Fatalf("归一化错: %q", got)
	}
	if got := NormalizeText(""); got != "" {
		t.Fatalf("空串: %q", got)
	}
	if got := NormalizeText("纯文本"); got != "纯文本" {
		t.Fatalf("无空白原样: %q", got)
	}
}

// TestBuildQueryText 31.8 决议 12 标签版：五节固定序+章节标签，空节跳过，
// 附件元信息段删除（图片内容已入机器池章节）
func TestBuildQueryText(t *testing.T) {
	st := &DiagnosisState{
		Features: DiagnosisFeatures{Symptom: "标题 内容", Component: "推送服务", Extras: []string{"高峰期出现"}},
		MachineFindings: MachineFindings{
			ErrorCodes: []string{"500", "502"}, StackSnippets: []string{"db.getConnection"}, UIState: "红色告警",
		},
	}
	got := BuildQueryText(st)
	want := "表象：标题 内容\n错误码：500 502\n堆栈信息：db.getConnection\n界面状态：红色告警\n补充特征：高峰期出现"
	if got != want {
		t.Fatalf("合成错:\n got=%q\nwant=%q", got, want)
	}
	// 全空机器池/Extras → 只有表象节（空节跳过不产垃圾段）
	got2 := BuildQueryText(&DiagnosisState{Features: DiagnosisFeatures{Symptom: "仅表象"}})
	if got2 != "表象：仅表象" {
		t.Fatalf("空字段跳过错: %q", got2)
	}
	// nil state 安全
	if got := BuildQueryText(nil); got != "" {
		t.Fatalf("nil state: %q", got)
	}
}

// TestIsReady 零 LLM 就绪判定：Symptom+Component 均非空（按通用两条件实现）
func TestIsReady(t *testing.T) {
	if !IsReady(&DiagnosisState{Features: DiagnosisFeatures{Symptom: "s", Component: "c"}}) {
		t.Fatal("全齐应就绪")
	}
	if IsReady(&DiagnosisState{Features: DiagnosisFeatures{Symptom: "s"}}) {
		t.Fatal("缺组件不应就绪")
	}
	if IsReady(&DiagnosisState{Features: DiagnosisFeatures{Component: "c"}}) {
		t.Fatal("缺表象不应就绪")
	}
	if IsReady(&DiagnosisState{}) {
		t.Fatal("全缺不应就绪")
	}
	if IsReady(nil) {
		t.Fatal("nil 不应就绪")
	}
}

// TestShouldRewrite 已删除（2026-12-06 用户拍板 4：ShouldRewrite 无命中改写
// 判别随无命中改写路径一并退役，见 diagnosis_semantics.go 删除登记）

// TestLoadWorkflowConfigRewriteMode 配置加载：query_rewrite 键与默认值
func TestLoadWorkflowConfigRewriteMode(t *testing.T) {
	dir := t.TempDir()
	if cfg := LoadWorkflowConfig(dir); cfg.QueryRewrite != RewriteModeAuto {
		t.Fatalf("缺文件默认 auto: %v", cfg.QueryRewrite)
	}
	os.WriteFile(filepath.Join(dir, "diagnosis_workflow.yaml"), []byte("query_rewrite: off\n"), 0o644)
	if cfg := LoadWorkflowConfig(dir); cfg.QueryRewrite != RewriteModeOff {
		t.Fatalf("off 配置: %v", cfg.QueryRewrite)
	}
}

// TestSectionConstants 章节标签常量契约（spec 31.8 §4：值序固定，查询与沉淀正文共用）
func TestSectionConstants(t *testing.T) {
	pairs := []struct{ got, want string }{
		{SectionSymptom, "表象："}, {SectionErrorCodes, "错误码："},
		{SectionStack, "堆栈信息："}, {SectionUIState, "界面状态："},
		{SectionExtras, "补充特征："}, {SectionTrouble, "排查方法："},
		{SectionRootCause, "根因："}, {SectionSolution, "方案："},
	}
	for _, p := range pairs {
		if p.got != p.want {
			t.Fatalf("标签漂移: got=%q want=%q", p.got, p.want)
		}
	}
}
