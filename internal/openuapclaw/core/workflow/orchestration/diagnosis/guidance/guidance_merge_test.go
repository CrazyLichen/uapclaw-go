package guidance

import (
	"testing"

	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// cardFixture 判别卡（ask_user 卡载荷形态——31.4 判别卡生成链已退役，
// 本 fixture 仅供 MergeGuidanceAnswers 归并语义测试）
func cardFixture() []map[string]any {
	return []map[string]any{{
		"question": "是偶发还是必现？",
		"options":  []map[string]any{{"label": "偶发", "value": "transient"}, {"label": "必现", "value": "always"}},
		"header":   "现象特征",
	}}
}

// TestMergeGuidanceAnswers 引导版归并（2026-11-30 审查定稿）：段去 header 裸文本
// 入 Extras（与 IntentNode 兜底段形态一致——Extras 是自然语言袋不造结构）；溯源
// 溯源入 History（31.6：user 事件存归一 label）；options 按问绑定；失配丢弃不产出；
// free_text 形态（裸 string / __free_text__ 键）本批实现。
func TestMergeGuidanceAnswers(t *testing.T) {
	card := cardFixture()

	// 选项应答（value）→ 裸 label 入 Extras；History 带溯源
	st := &diagstate.DiagnosisState{}
	appended, ok := MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现？": "transient"})
	if !ok || len(appended) != 1 || appended[0] != "偶发" {
		t.Fatalf("选项应答: %v %v", appended, ok)
	}
	if len(st.Features.Extras) != 1 || st.Features.Extras[0] != "偶发" {
		t.Fatalf("Extras 裸文本: %+v", st.Features)
	}
	if len(st.History) != 1 || st.History[0].Role != "user" || st.History[0].Stage != "guidance" ||
		st.History[0].Text != "偶发" {
		t.Fatalf("History 溯源: %+v", st.History)
	}

	// 选项应答（label 直传）→ 同段
	st = &diagstate.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现？": "偶发"})
	if !ok || st.Features.Extras[0] != "偶发" {
		t.Fatalf("label 应答: %+v", st.Features)
	}

	// 列表应答（multi_select）→ 逗号拼接一段
	st = &diagstate.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现？": []any{"偶发", "必现"}})
	if !ok || st.Features.Extras[0] != "偶发, 必现" {
		t.Fatalf("多选: %+v", st.Features)
	}

	// 自由文本（question 绑定但答案非选项值）→ 原文直入
	st = &diagstate.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现？": "高峰期必现"})
	if !ok || st.Features.Extras[0] != "高峰期必现" {
		t.Fatalf("freetext: %+v", st.Features)
	}

	// 形态②（2026-11-30 审查拍板：free_text 本批就做）——裸 string 直入 Extras
	st = &diagstate.DiagnosisState{}
	appended, ok = MergeGuidanceAnswers(st, card, "偶发但仅限高峰期")
	if !ok || appended[0] != "偶发但仅限高峰期" || st.Features.Extras[0] != "偶发但仅限高峰期" {
		t.Fatalf("裸 string: %v %v %+v", appended, ok, st.Features)
	}
	if st.History[0].Text != "偶发但仅限高峰期" {
		t.Fatalf("裸 string History: %+v", st.History)
	}

	// __free_text__ 键（runtime 侧 StructuredAskUserPayload 契约）→ 同裸 string
	st = &diagstate.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"__free_text__": "仅高峰期"})
	if !ok || st.Features.Extras[0] != "仅高峰期" || st.History[0].Text != "仅高峰期" {
		t.Fatalf("__free_text__ 键: %+v %+v", st.Features, st.History)
	}

	// 失配：question 不在当前卡 → 丢弃不产出（宁弃勿混）
	st = &diagstate.DiagnosisState{}
	appended, ok = MergeGuidanceAnswers(st, card, map[string]any{"别的问题": "答案"})
	if ok || len(appended) != 0 || len(st.Features.Extras) != 0 {
		t.Fatalf("失配应丢弃: %v %v %+v", appended, ok, st.Features)
	}

	// 前缀匹配（前端截断展示容错）→ 采信
	st = &diagstate.DiagnosisState{}
	_, ok = MergeGuidanceAnswers(st, card, map[string]any{"是偶发还是必现": "偶发"})
	if !ok {
		t.Fatalf("前缀匹配应采信: %v", ok)
	}

	// 防御：nil state / nil answers / 未知形态
	if _, ok := MergeGuidanceAnswers(nil, card, map[string]any{"q": "a"}); ok {
		t.Fatal("nil state 不应消费")
	}
	if _, ok := MergeGuidanceAnswers(&diagstate.DiagnosisState{}, card, nil); ok {
		t.Fatal("nil answers 不应消费")
	}
	if _, ok := MergeGuidanceAnswers(&diagstate.DiagnosisState{}, card, 42); ok {
		t.Fatal("未知形态不应消费")
	}
}
