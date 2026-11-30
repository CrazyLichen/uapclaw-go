package diagnosis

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

// TestBuildQueryText title-boost 序合成，空字段跳过（spec §3 第 6 条）
func TestBuildQueryText(t *testing.T) {
	st := &DiagnosisState{
		Features: DiagnosisFeatures{Symptom: "标题 内容", Component: "推送服务", Extras: []string{"高峰期出现"}},
		MachineFindings: MachineFindings{
			ErrorCodes: []string{"500", "502"}, StackSnippets: []string{"db.getConnection"}, UIState: "红色告警",
		},
	}
	atts := []ProblemAttachment{{Filename: "error.png", MimeType: "image/png"}}
	got := BuildQueryText(st, atts)
	want := "标题 内容\n500 502\ndb.getConnection\n红色告警\n高峰期出现\n附件: error.png(image/png)"
	if got != want {
		t.Fatalf("合成错:\n got=%q\nwant=%q", got, want)
	}
	// 全空机器池/Extras/附件 → 只有 Symptom（不产垃圾段）
	got2 := BuildQueryText(&DiagnosisState{Features: DiagnosisFeatures{Symptom: "仅表象"}}, nil)
	if got2 != "仅表象" {
		t.Fatalf("空字段跳过错: %q", got2)
	}
	// nil state 安全
	if got := BuildQueryText(nil, nil); got != "" {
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

// TestShouldRewrite 改写触发规则矩阵（spec 31.4 §4.1；判据=数据量 Extras 非空，
// rounds 只做总闸不兼职判据——rounds>0 可能来自零补充轮次会误触发）
func TestShouldRewrite(t *testing.T) {
	ready := func(extras []string, rounds int, latched bool) *DiagnosisState {
		return &DiagnosisState{
			Features:       DiagnosisFeatures{Symptom: "s", Component: "c", Extras: extras},
			GuidanceRounds: rounds,
			RewriteLatched: latched,
		}
	}
	limit := 2

	// 单向：永不触发
	if ShouldRewrite(ready(nil, 0, false), DirectionSingle, limit, RewriteModeAuto) {
		t.Fatal("单向不应改写")
	}
	// 无命中 + Extras 空 → skip（纯原始输入无料可融）
	if ShouldRewrite(ready(nil, 0, false), DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("无命中+无补充不应改写")
	}
	// 无命中 + Extras 非空 → 触发
	if !ShouldRewrite(ready([]string{"偶发"}, 0, false), DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("无命中+有补充应改写")
	}
	// 无命中 + rounds>0 但 Extras 空 → 仍 skip（数据量判据，非过程量）
	if ShouldRewrite(ready(nil, 2, false), DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("rounds>0 但 Extras 空不应改写")
	}
	// 多向收敛不动（rounds ≥ 上限-1）→ 触发
	if !ShouldRewrite(ready([]string{"偶发"}, 1, false), DirectionMulti, limit, RewriteModeAuto) {
		t.Fatal("收敛不动应改写")
	}
	// 多向但 rounds 未到 → 不触发（还在引导环内）
	if ShouldRewrite(ready([]string{"偶发"}, 0, false), DirectionMulti, limit, RewriteModeAuto) {
		t.Fatal("引导未到上限不应改写")
	}
	// 闩锁已置 → 除单向恒触发
	if !ShouldRewrite(ready(nil, 0, true), DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("闩锁置位应恒改写")
	}
	// off 全禁 / on 全开（除单向）
	if ShouldRewrite(ready([]string{"偶发"}, 1, false), DirectionNone, limit, RewriteModeOff) {
		t.Fatal("off 全禁")
	}
	if !ShouldRewrite(ready(nil, 0, false), DirectionNone, limit, RewriteModeOn) {
		t.Fatal("on 全开")
	}
	// nil state 防御
	if ShouldRewrite(nil, DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("nil state 不应触发")
	}
}

// TestLatchRewrite 闩锁置位（进图状态随 checkpointer 持久）
func TestLatchRewrite(t *testing.T) {
	st := &DiagnosisState{}
	LatchRewrite(st)
	if !st.RewriteLatched {
		t.Fatal("置位")
	}
	LatchRewrite(nil) // 不 panic
}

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
