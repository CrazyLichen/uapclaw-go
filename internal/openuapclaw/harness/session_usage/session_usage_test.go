//go:build !integration

package session_usage

import (
	"context"
	"strings"
	"sync"
	"testing"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	sainterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// usageLedgerCall 一次台账调用记录。
type usageLedgerCall struct {
	sessionID   string
	requestID   string
	category    string
	inputTokens *int
}

// installUsageRecorder 替换台账入口为内存记录器。
func installUsageRecorder(t *testing.T) (calls *[]usageLedgerCall) {
	t.Helper()
	mu := sync.Mutex{}
	recorded := &[]usageLedgerCall{}
	original := recordSessionTokenUsageFn
	recordSessionTokenUsageFn = func(sessionID, requestID string, attribution map[string]any, inputTokens, outputTokens *int, fallbackRole string) error {
		mu.Lock()
		defer mu.Unlock()
		category := "main"
		if v, ok := attribution["role"].(string); ok && strings.EqualFold(v, "teammate") {
			category = "others"
		}
		*recorded = append(*recorded, usageLedgerCall{sessionID, requestID, category, inputTokens})
		return nil
	}
	t.Cleanup(func() { recordSessionTokenUsageFn = original })
	return recorded
}

// newUsageCBC 构造带响应与归属的回调上下文。
func newUsageCBC(t *testing.T, response *llmschema.AssistantMessage, attribution map[string]any) *sainterfaces.AgentCallbackContext {
	t.Helper()
	inputs := &sainterfaces.ModelCallInputs{Response: response, ContextUsageAttribution: attribution}
	return sainterfaces.NewAgentCallbackContext(nil, inputs, nil)
}

// ──────────────────────────── 用例 ────────────────────────────

// TestRecordModelTokenUsage_Basic 记账一次：request_id/attribution/用量透传
func TestRecordModelTokenUsage_Basic(t *testing.T) {
	recorded := installUsageRecorder(t)
	in := 120
	resp := &llmschema.AssistantMessage{}
	resp.UsageMetadata = &llmschema.UsageMetadata{InputTokens: in}
	cbc := newUsageCBC(t, resp, map[string]any{"product_session_id": "p1"})
	inputs := cbc.Inputs().(*sainterfaces.ModelCallInputs)
	inputs.ContextUsageRequestID = "req-1"

	RecordModelTokenUsage(cbc, RecordTokenUsageOptions{})
	if len(*recorded) != 1 {
		t.Fatalf("期望记账 1 次，得 %d", len(*recorded))
	}
	call := (*recorded)[0]
	if call.sessionID != "p1" || call.requestID != "req-1" || call.category != "main" || call.inputTokens == nil || *call.inputTokens != 120 {
		t.Fatalf("记账参数不符: %+v", call)
	}
}

// TestRecordModelTokenUsage_MarkerIdempotent 同 request_id 二次调用被标记挡住
func TestRecordModelTokenUsage_MarkerIdempotent(t *testing.T) {
	recorded := installUsageRecorder(t)
	resp := &llmschema.AssistantMessage{}
	resp.UsageMetadata = &llmschema.UsageMetadata{InputTokens: 10}
	cbc := newUsageCBC(t, resp, map[string]any{"product_session_id": "p1"})
	inputs := cbc.Inputs().(*sainterfaces.ModelCallInputs)
	inputs.ContextUsageRequestID = "req-1"

	RecordModelTokenUsage(cbc, RecordTokenUsageOptions{})
	RecordModelTokenUsage(cbc, RecordTokenUsageOptions{})
	if len(*recorded) != 1 {
		t.Fatalf("标记幂等失败: %d 次", len(*recorded))
	}
}

// TestRecordModelTokenUsage_SessionIDFallback 会话标识五级回退链
func TestRecordModelTokenUsage_SessionIDFallback(t *testing.T) {
	cases := []struct {
		name        string
		attribution map[string]any
		optProduct  string
		want        string
	}{
		{"opt_product", map[string]any{}, "opt-1", "opt-1"},
		{"attribution_product", map[string]any{"product_session_id": "ap"}, "", "ap"},
		{"parent_session", map[string]any{"parent_session_id": "ps"}, "", "ps"},
		{"none", map[string]any{}, "", ""},
	}
	for _, tc := range cases {
		recorded := installUsageRecorder(t)
		resp := &llmschema.AssistantMessage{}
		resp.UsageMetadata = &llmschema.UsageMetadata{InputTokens: 1}
		cbc := newUsageCBC(t, resp, tc.attribution)
		inputs := cbc.Inputs().(*sainterfaces.ModelCallInputs)
		inputs.ContextUsageRequestID = "r"
		RecordModelTokenUsage(cbc, RecordTokenUsageOptions{ProductSessionID: tc.optProduct})
		if tc.want == "" {
			if len(*recorded) != 0 {
				t.Fatalf("%s: 无会话标识应静默早退", tc.name)
			}
			continue
		}
		if len(*recorded) != 1 || (*recorded)[0].sessionID != tc.want {
			t.Fatalf("%s: sessionID = %+v", tc.name, *recorded)
		}
	}
}

// TestRecordModelTokenUsage_NoResponse 无响应早退
func TestRecordModelTokenUsage_NoResponse(t *testing.T) {
	recorded := installUsageRecorder(t)
	cbc := newUsageCBC(t, nil, nil)
	RecordModelTokenUsage(cbc, RecordTokenUsageOptions{})
	if len(*recorded) != 0 {
		t.Fatalf("无 response 不应记账")
	}
}

// TestSessionTokenUsageRail_SubagentTeammate 子代理 rail 强制 teammate 归类 others
func TestSessionTokenUsageRail_SubagentTeammate(t *testing.T) {
	recorded := installUsageRecorder(t)
	rail := NewSessionTokenUsageRail()
	rail.SessionProducts["exec-1"] = "product-1"
	resp := &llmschema.AssistantMessage{}
	resp.UsageMetadata = &llmschema.UsageMetadata{InputTokens: 30}
	cbc := newUsageCBC(t, resp, map[string]any{
		"execution_session_id": "exec-1", "invocation_id": "inv-1", "role": "leader"})
	inputs := cbc.Inputs().(*sainterfaces.ModelCallInputs)
	inputs.ContextUsageRequestID = "r1"

	if err := rail.AfterModelCall(context.TODO(), cbc); err != nil {
		t.Fatal(err)
	}
	if len(*recorded) != 1 {
		t.Fatalf("子代理记账缺失")
	}
	if (*recorded)[0].category != "others" || (*recorded)[0].sessionID != "product-1" {
		t.Fatalf("归类/归属不符: %+v", (*recorded)[0])
	}
	if _, ok := rail.InvocationProducts["inv-1"]; !ok {
		t.Fatalf("invocation 映射未记录")
	}
}

// TestSessionTokenUsageRail_AfterInvokeCleanup after_invoke 清理映射
func TestSessionTokenUsageRail_AfterInvokeCleanup(t *testing.T) {
	rail := NewSessionTokenUsageRail()
	rail.InvocationProducts["inv-1"] = usageProductRef{ProductID: "p", SessionID: "c1"}
	inputs := &sainterfaces.InvokeInputs{ConversationID: "c1"}
	cbc := sainterfaces.NewAgentCallbackContext(nil, inputs, nil)
	_ = rail.AfterInvoke(context.TODO(), cbc)
	if _, ok := rail.InvocationProducts["inv-1"]; ok {
		t.Fatalf("映射未清理")
	}
}
