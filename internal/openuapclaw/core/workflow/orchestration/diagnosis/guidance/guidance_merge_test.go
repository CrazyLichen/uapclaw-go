package guidance

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis"
)

// cardFixture 判别卡（ClampQuestions 同款产出形态）
func cardFixture() []map[string]any {
	return []map[string]any{{
		"question": "是偶发还是必现？",
		"options":  []map[string]any{{"label": "偶发", "value": "transient"}, {"label": "必现", "value": "always"}},
		"header":   "现象特征",
	}}
}

// TestMergeGuidanceAnswers 引导版归并：options 按问绑定入 Extras；freetext 直入；
// 失配（question 不在当前卡）丢弃不产出；全失配 = 未消费（调用方 rounds 不计数）
func TestMergeGuidanceAnswers(t *testing.T) {
	card := cardFixture()

	// 选项应答（value）→ "header: label" 段
	st := &diagnosis.DiagnosisState{}
	appended, ok := MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现？": "transient"})
	if !ok || len(appended) != 1 || appended[0] != "现象特征: 偶发" {
		t.Fatalf("选项应答: %v %v", appended, ok)
	}
	if len(st.Features.Extras) != 1 || st.Features.Extras[0] != "现象特征: 偶发" {
		t.Fatalf("Extras 并入: %+v", st.Features)
	}

	// 选项应答（label 直传）→ 同段
	st = &diagnosis.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现？": "偶发"})
	if !ok || st.Features.Extras[0] != "现象特征: 偶发" {
		t.Fatalf("label 应答: %+v", st.Features)
	}

	// 列表应答（multi_select）→ 逗号拼接一段
	st = &diagnosis.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现？": []any{"偶发", "必现"}})
	if !ok || st.Features.Extras[0] != "现象特征: 偶发, 必现" {
		t.Fatalf("多选: %+v", st.Features)
	}

	// 自由文本（question 绑定但答案非选项值）→ 原文直入（保留 header 溯源前缀）
	st = &diagnosis.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现？": "高峰期必现"})
	if !ok || st.Features.Extras[0] != "现象特征: 高峰期必现" {
		t.Fatalf("freetext: %+v", st.Features)
	}

	// 失配：question 不在当前卡 → 丢弃不产出
	st = &diagnosis.DiagnosisState{}
	appended, ok = MergeGuidanceAnswers(st, card, map[string]any{"别的问题": "答案"})
	if ok || len(appended) != 0 || len(st.Features.Extras) != 0 {
		t.Fatalf("失配应丢弃: %v %v %+v", appended, ok, st.Features)
	}

	// 前缀匹配（前端截断展示容错）→ 采信
	st = &diagnosis.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现": "偶发"})
	if !ok {
		t.Fatalf("前缀匹配应采信: %v", ok)
	}

	// 空 answers / nil state 防御
	if _, ok := MergeGuidanceAnswers(nil, card, map[string]any{"q": "a"}); ok {
		t.Fatal("nil state 不应消费")
	}
	if _, ok := MergeGuidanceAnswers(&diagnosis.DiagnosisState{}, card, nil); ok {
		t.Fatal("空 answers 不应消费")
	}
}
