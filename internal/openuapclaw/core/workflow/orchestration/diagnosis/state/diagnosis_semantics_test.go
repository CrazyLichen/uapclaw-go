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

// TestShouldRewrite 改写触发规则矩阵（spec 31.4 §4.1；31.8 修订：闩锁入参化——
// 迁 kbsearch comp state；判据=数据量 Extras 非空，rounds 只做总闸不兼职判据）
func TestShouldRewrite(t *testing.T) {
	ready := func(extras []string, rounds int) *DiagnosisState {
		return &DiagnosisState{
			Features:       DiagnosisFeatures{Symptom: "s", Component: "c", Extras: extras},
			GuidanceRounds: rounds,
		}
	}
	limit := 2

	// 单向：永不触发
	if ShouldRewrite(ready(nil, 0), false, DirectionSingle, limit, RewriteModeAuto) {
		t.Fatal("单向不应改写")
	}
	// 无命中 + Extras 空 → skip（纯原始输入无料可融）
	if ShouldRewrite(ready(nil, 0), false, DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("无命中+无补充不应改写")
	}
	// 无命中 + Extras 非空 → 触发
	if !ShouldRewrite(ready([]string{"偶发"}, 0), false, DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("无命中+有补充应改写")
	}
	// 无命中 + rounds>0 但 Extras 空 → 仍 skip（数据量判据，非过程量）
	if ShouldRewrite(ready(nil, 2), false, DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("rounds>0 但 Extras 空不应改写")
	}
	// 多向收敛不动（rounds ≥ 上限-1）→ 触发
	if !ShouldRewrite(ready([]string{"偶发"}, 1), false, DirectionMulti, limit, RewriteModeAuto) {
		t.Fatal("收敛不动应改写")
	}
	// 多向但 rounds 未到 → 不触发（还在引导环内）
	if ShouldRewrite(ready([]string{"偶发"}, 0), false, DirectionMulti, limit, RewriteModeAuto) {
		t.Fatal("引导未到上限不应改写")
	}
	// 闩锁已置 → 除单向恒触发
	if !ShouldRewrite(ready(nil, 0), true, DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("闩锁置位应恒改写")
	}
	// off 全禁 / on 全开（除单向）
	if ShouldRewrite(ready([]string{"偶发"}, 1), false, DirectionNone, limit, RewriteModeOff) {
		t.Fatal("off 全禁")
	}
	if !ShouldRewrite(ready(nil, 0), false, DirectionNone, limit, RewriteModeOn) {
		t.Fatal("on 全开")
	}
	// nil state 防御
	if ShouldRewrite(nil, false, DirectionNone, limit, RewriteModeAuto) {
		t.Fatal("nil state 不应触发")
	}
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
