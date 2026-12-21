// retrieval_context_processor.go 单元测试（16.6b Task 6）。
package symphony

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// readyPlanResult compose ready 结果载荷。
func readyPlanResult() map[string]any {
	return map[string]any{
		"success": true,
		"planned_graph": map[string]any{
			"graph": map[string]any{
				"type": "planned_graph",
				"metadata": map[string]any{
					"status":         "ready",
					"missing_inputs": []any{},
				},
				"nodes": map[string]any{
					"pdf_extract": map[string]any{"metadata": map[string]any{"type": "skill"}},
				},
				"edges": []any{
					map[string]any{"source": "pdf_extract", "target": "pdf_extract"},
				},
			},
		},
	}
}

// windowWith 组装 ContextWindow（user 轮 + 检索工具 + compose 工具消息）。
func windowWith(composeContent string) iface.ContextWindow {
	toolMsg := func(id, name, content string) *llmschema.ToolMessage {
		msg := llmschema.NewToolMessage(id, content)
		msg.SetName(name)
		return msg
	}
	assistant := llmschema.NewAssistantMessage("")
	assistant.ToolCalls = []*llmschema.ToolCall{
		{ID: "r1", Name: "skill_branch_explore"},
		{ID: "r2", Name: "skill_branch_peek"},
		{ID: "c1", Name: "symphony_compose_graph"},
	}
	return iface.ContextWindow{
		ContextMessages: []llmschema.BaseMessage{
			llmschema.NewUserMessage("提取PDF发飞书"),
			assistant,
			toolMsg("r1", "skill_branch_explore", `{"candidates":["a","b"],"skill_tree":{"candidate_count":2},"detail":"`+strings.Repeat("分支展开描述。", 200)+`"}`),
			toolMsg("r2", "skill_branch_peek", `{"detail":"`+strings.Repeat("节点细节描述。", 200)+`"}`),
			toolMsg("c1", "symphony_compose_graph", composeContent),
		},
	}
}

// TestRetrievalCompactProcessor_Ready后压缩 ready 落地 → 检索结果投影压缩、
// 原文不动、compose 结果不压缩（Python on_get_context_window/_find_replacements）。
func TestRetrievalCompactProcessor_Ready后压缩(t *testing.T) {
	proc := NewSymphonyRetrievalCompactProcessor(nil)
	cw := windowWith(marshalNoEscapeJSONCompact(readyPlanResult()))

	triggered, err := proc.TriggerGetContextWindow(context.Background(), nil, cw)
	if err != nil || !triggered {
		t.Fatalf("ready 后应触发: %v %v", triggered, err)
	}
	event, replaced, err := proc.OnGetContextWindow(context.Background(), nil, cw)
	if err != nil || event == nil {
		t.Fatalf("压缩执行: %v %v", event, err)
	}
	// 检索结果被压缩成 ≤1KB 摘要
	r1 := replaced.ContextMessages[2].(*llmschema.ToolMessage).GetContent().Text()
	if !strings.Contains(r1, "compacted") || len(r1) >= 1024 {
		t.Fatalf("检索结果应压缩: %s", r1)
	}
	var decoded map[string]any
	if err := jsonUnmarshalForTest(r1, &decoded); err != nil {
		t.Fatalf("摘要应为 JSON: %v", err)
	}
	if decoded["reason"] != compactReason {
		t.Fatalf("reason=%v", decoded["reason"])
	}
	ids, _ := decoded["selected_skill_ids"].([]any)
	if len(ids) != 1 || ids[0] != "pdf_extract" {
		t.Fatalf("selected_skill_ids: %v", decoded["selected_skill_ids"])
	}
	if decoded["candidate_count"] != float64(2) {
		t.Fatalf("candidate_count: %v", decoded["candidate_count"])
	}
	// compose 结果与原文窗口不动
	if _, ok := replacementsOf(replaced)[4]; ok {
		t.Fatal("compose 结果不应压缩")
	}
	if cw.ContextMessages[2].GetContent().Text() == r1 {
		t.Fatal("原窗口不应被修改（仅投影）")
	}
	if !strings.Contains(event.CompactSummary, "Compacted 2") {
		t.Fatalf("event 摘要: %s", event.CompactSummary)
	}
}

// TestRetrievalCompactProcessor_未Ready不压缩 needs_input / 非 dict / 节点空
// 分支不压缩（Python _parse_ready_plan 各拒绝分支）。
func TestRetrievalCompactProcessor_未Ready不压缩(t *testing.T) {
	proc := NewSymphonyRetrievalCompactProcessor(nil)
	for name, content := range map[string]string{
		"needs_input":   `{"success":true,"planned_graph":{"graph":{"type":"planned_graph","metadata":{"status":"needs_input"},"nodes":{"a":{"metadata":{"type":"skill"}}},"edges":[]}}}`,
		"missing_input": `{"success":true,"planned_graph":{"graph":{"type":"planned_graph","metadata":{"status":"ready","missing_inputs":["chat_id"]},"nodes":{"a":{"metadata":{"type":"skill"}}},"edges":[]}}}`,
		"no_plan":       `{"success":false,"detail":"no plan"}`,
		"not_json":      `这是普通文本`,
	} {
		cw := windowWith(content)
		triggered, _ := proc.TriggerGetContextWindow(context.Background(), nil, cw)
		if triggered {
			t.Fatalf("%s 不应触发压缩", name)
		}
	}
}

// TestRetrievalCompactProcessor_Compacted幂等 已压缩摘要不二次压缩（:126-128）。
func TestRetrievalCompactProcessor_Compacted幂等(t *testing.T) {
	summary := `{"success":true,"compacted":true,"reason":"retrieval_consumed_by_executable_plan"}`
	cw := windowWith(marshalNoEscapeJSONCompact(readyPlanResult()))
	cw.ContextMessages[2] = llmschema.NewToolMessage("r1", summary)
	replacements := findReplacements(cw.ContextMessages)
	if _, ok := replacements[2]; ok {
		t.Fatal("已压缩结果不得二次压缩")
	}
}

// TestRetrievalCompactProcessor_大小拒绝 摘要超 1024B 或不小于原文时拒绝
// （:141-144）。
func TestRetrievalCompactProcessor_大小拒绝(t *testing.T) {
	// 原文比摘要还短 → 不变小 → 拒绝
	short := windowWith(marshalNoEscapeJSONCompact(readyPlanResult()))
	short.ContextMessages[1] = llmschema.NewToolMessage("r1", `{"a":1}`)
	if got := buildSummary(`{"a":1}`, parseReadyPlan(marshalNoEscapeJSONCompact(readyPlanResult()))); got != "" {
		t.Fatalf("不变小应拒绝: %s", got)
	}
	_ = short
}

// TestRetrievalCompactProcessor_PyLiteral回落 ast.literal_eval 分支：
// 单引号/True/None 的 Python 字面量可解析（:199-206；D-16.6b-8 承载）。
func TestRetrievalCompactProcessor_PyLiteral回落(t *testing.T) {
	payload := parsePayload(`{'success': True, 'planned_graph': {'graph': {'type': 'planned_graph'}}}`)
	dict, ok := payload.(map[string]any)
	if !ok || dict["success"] != true {
		t.Fatalf("Python 字面量应解析: %v", payload)
	}
}

// jsonUnmarshalForTest 测试用 JSON 解析。
func jsonUnmarshalForTest(data string, target any) error {
	return json.Unmarshal([]byte(data), target)
}

// replacementsOf 提取替换点索引集合。
func replacementsOf(cw iface.ContextWindow) map[int]bool {
	out := map[int]bool{}
	for i, msg := range cw.ContextMessages {
		if strings.Contains(msg.GetContent().Text(), "compacted") {
			out[i] = true
		}
	}
	return out
}
