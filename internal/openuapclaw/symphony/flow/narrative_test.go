package flow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// fakeNarrativeLLM 固定响应的 SymphonyLLM 替身。
type fakeNarrativeLLM struct {
	// Response 返回文本（string 或对象形态）
	Response any
	// Err 非 nil 时返回错误
	Err error
	// LastUserContent 捕获 user 消息
	LastUserContent string
}

func (f *fakeNarrativeLLM) Invoke(_ context.Context, msgs interfaces.SymphonyMessages, _ *interfaces.InvokeOptions) (any, error) {
	if len(msgs.Items) == 2 {
		f.LastUserContent = stringFromContent(msgs.Items[1]["content"])
	}
	if f.Err != nil {
		return nil, f.Err
	}
	return f.Response, nil
}

func stringFromContent(value any) string {
	text, _ := value.(string)
	return text
}

// narrativeResponse 固定 LLM JSON 响应。
const narrativeResponse = `{"name": "poster-qr-combo", "task_description": "生成带二维码的海报", "trigger_conditions": "用户请求海报且需二维码", "example_requests": ["帮我做一张带二维码的海报"], "execution_narrative": "先由 docx 生成海报内容，再由 qr 转二维码。"}`

// TestDistillTexts_LLM路径 黄金断言（响应字段逐一透传+脱敏）。
func TestDistillTexts_LLM路径(t *testing.T) {
	llm := &fakeNarrativeLLM{Response: narrativeResponse}
	result := DistillTexts(
		[]*RecipeEvidence{{TraceID: "t1", Query: "做一张带二维码的海报", Outcome: OutcomeSuccess}},
		validTestPack(), 5, llm, nil,
	)
	if result["narrative_source"] != NarrativeSourceLLM {
		t.Fatalf("source = %v", result["narrative_source"])
	}
	applicability := result["applicability"].(map[string]any)
	if applicability["task_description"] != "生成带二维码的海报" {
		t.Fatalf("task_description = %v", applicability["task_description"])
	}
	if result["execution_narrative"] != "先由 docx 生成海报内容，再由 qr 转二维码。" {
		t.Fatalf("narrative = %v", result["execution_narrative"])
	}
	examples := applicability["example_requests"].([]any)
	if len(examples) != 1 || examples[0] != "帮我<redacted-request>" {
		t.Fatalf("examples = %v", examples)
	}
	// user 内容包含 queries/steps/members 三键
	if !strings.Contains(llm.LastUserContent, `"queries"`) || !strings.Contains(llm.LastUserContent, `"steps"`) || !strings.Contains(llm.LastUserContent, `"members"`) {
		t.Fatalf("user content 缺键: %s", llm.LastUserContent)
	}
}

// TestDistillTexts_源请求逐字脱敏 example_requests 与源请求相同 → 替换。
func TestDistillTexts_源请求逐字脱敏(t *testing.T) {
	llm := &fakeNarrativeLLM{Response: `{"name": "combo", "task_description": "做海报任务", "trigger_conditions": "", "example_requests": ["做海报"], "execution_narrative": "n"}`}
	result := DistillTexts(
		[]*RecipeEvidence{{TraceID: "t1", Query: "做海报", Outcome: OutcomeSuccess}},
		validTestPack(), 5, llm, nil,
	)
	applicability := result["applicability"].(map[string]any)
	if applicability["task_description"] != "<redacted-request>任务" {
		t.Fatalf("task_description 应脱敏: %v", applicability["task_description"])
	}
}

// TestDistillTexts_空文本报错降级模板 空任务描述触发 ValueError→模板。
func TestDistillTexts_空文本报错降级模板(t *testing.T) {
	llm := &fakeNarrativeLLM{Response: `{"name": "", "task_description": "", "execution_narrative": ""}`}
	result := DistillTexts(nil, validTestPack(), 5, llm, nil)
	if result["narrative_source"] != NarrativeSourceTemplate {
		t.Fatalf("应降级模板: %v", result["narrative_source"])
	}
}

// TestDistillTexts_LLM错误降级模板。
func TestDistillTexts_LLM错误降级模板(t *testing.T) {
	llm := &fakeNarrativeLLM{Err: errors.New("boom")}
	result := DistillTexts(nil, validTestPack(), 5, llm, nil)
	if result["narrative_source"] != NarrativeSourceTemplate {
		t.Fatalf("应降级模板")
	}
}

// TestDistillTexts_nilLLM模板路径 黄金模板文本（对齐 Python _template_texts 实跑形态）。
func TestDistillTexts_nilLLM模板路径(t *testing.T) {
	result := DistillTexts(nil, validTestPack(), 5, nil, nil)
	if result["narrative_source"] != NarrativeSourceTemplate {
		t.Fatalf("source = %v", result["narrative_source"])
	}
	applicability := result["applicability"].(map[string]any)
	if applicability["task_description"] != "基于 2 个能力协作完成的任务（docx → qr）" {
		t.Fatalf("task_description = %v", applicability["task_description"])
	}
	if result["execution_narrative"] != "执行过程：由能力 docx（协作成员能力）接力执行；由能力 qr（协作成员能力）接力执行。" {
		t.Fatalf("narrative = %v", result["execution_narrative"])
	}
	if result["name"] != "qr" {
		t.Fatalf("name 应取拓扑序末位 fallback: %v", result["name"])
	}
}

// TestDistillTexts_能力描述注入 capability_infos 描述进 user members。
func TestDistillTexts_能力描述注入(t *testing.T) {
	llm := &fakeNarrativeLLM{Response: `{"name":"n","task_description":"t","execution_narrative":"n"}`}
	DistillTexts(nil, validTestPack(), 5, llm, map[string]any{
		"docx": map[string]any{"description": "文档生成能力"},
	})
	if !strings.Contains(llm.LastUserContent, "文档生成能力") {
		t.Fatalf("描述未注入: %s", llm.LastUserContent)
	}
}

// TestSkillPackName箭头拒绝 名称含执行箭头 → fallback。
func TestSkillPackName箭头拒绝(t *testing.T) {
	if got := skillPackName("docx -> qr", []string{"docx", "qr"}); got != "qr" {
		t.Fatalf("got %q", got)
	}
}
