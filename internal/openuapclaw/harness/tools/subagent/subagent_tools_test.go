package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	toolspkg "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/tools"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 结构体 ────────────────────────────

// spawnCallRecord 记录一次 Spawn 调用。
type spawnCallRecord struct {
	SubagentType string
	Query        string
	Options      subagent_runtime.SpawnOptions
}

// waitCallRecord 记录一次 Wait 调用。
type waitCallRecord struct {
	SubagentIDs []string
	TimeoutMs   int
}

// sendInputCallRecord 记录一次 SendInput 调用。
type sendInputCallRecord struct {
	SubagentID string
	Query      string
	Interrupt  bool
}

// closeCallRecord 记录一次 Close 调用。
type closeCallRecord struct {
	SubagentID string
	Reason     string
}

// emitCallRecord 记录一次 EmitStatusUpdate 调用。
type emitCallRecord struct {
	SubagentID string
	Session    subagent_runtime.StreamWriter
}

// fakeSubagentToolControl 工具测试用的控制表替身。
type fakeSubagentToolControl struct {
	spawnCalls      []spawnCallRecord
	spawnResult     subagent_runtime.SpawnResult
	spawnErr        error
	waitCalls       []waitCallRecord
	waitResult      subagent_runtime.WaitResult
	listResult      map[string]any
	listCalls       int
	sendInputCalls  []sendInputCallRecord
	sendInputTaskID string
	sendInputErr    error
	statuses        map[string]subagent_runtime.SubagentStatus
	resumeCalls     []string
	resumeResult    subagent_runtime.ResumeResult
	resumeErr       error
	closeCalls      []closeCallRecord
	closeResult     subagent_runtime.SubagentStatus
	closeErr        error
	emitCalls       []emitCallRecord
}

// ──────────────────────────── 测试 ────────────────────────────

// TestSubagentTools_RenderFields 校验键序、分隔符、空值跳过与 JSON 编码。
func TestSubagentTools_RenderFields(t *testing.T) {
	fields := map[string]any{
		"a": "x",
		"b": "",
		"c": nil,
		"d": true,
		"e": map[string]any{"code": "E", "message": "boom"},
		"f": []any{1, "two"},
	}
	got := RenderFields(fields, []string{"c", "b", "a", "d", "e", "f"}, " | ")
	want := `a: x | d: true | e: {"code": "E", "message": "boom"} | f: [1, "two"]`
	if got != want {
		t.Fatalf("RenderFields=%q，期望 %q", got, want)
	}
	// keys 为 nil 时按字典序排序
	sorted := RenderFields(map[string]any{"b": "2", "a": "1"}, nil, "\n")
	if sorted != "a: 1\nb: 2" {
		t.Fatalf("RenderFields(nil keys)=%q", sorted)
	}
	// 全部空值渲染为空串
	if empty := RenderFields(map[string]any{"a": nil, "b": ""}, []string{"a", "b"}, ","); empty != "" {
		t.Fatalf("全空 RenderFields=%q", empty)
	}
}

// TestSubagentTools_BuildSubagentTools 校验 6 工具顺序、卡片描述占位符与 wait 超时。
func TestSubagentTools_BuildSubagentTools(t *testing.T) {
	toolsOut := BuildSubagentTools(nil, "cn", "explore_agent: 研究代理", "agent1", nil)
	if len(toolsOut) != 6 {
		t.Fatalf("工具数量=%d，期望 6", len(toolsOut))
	}
	wantNames := []string{
		"subagent_spawn",
		"subagent_wait",
		"subagent_list",
		"subagent_send_input",
		"subagent_close",
		"subagent_resume",
	}
	for i, wantName := range wantNames {
		card := toolsOut[i].Card()
		if card == nil {
			t.Fatalf("工具 %d 卡片为空", i)
		}
		if card.Name != wantName {
			t.Fatalf("工具顺序[%d]=%q，期望 %q", i, card.Name, wantName)
		}
		if card.ID != wantName+"_agent1" {
			t.Fatalf("工具[%d] ID=%q，期望 %q", i, card.ID, wantName+"_agent1")
		}
		if strings.TrimSpace(card.Description) == "" {
			t.Fatalf("工具 %s 描述为空", wantName)
		}
	}
	spawnDesc := toolsOut[0].Card().Description
	if !strings.Contains(spawnDesc, "explore_agent: 研究代理") {
		t.Fatalf("spawn 描述未填充 available_agents: %s", spawnDesc)
	}
	waitCard := toolsOut[1].Card()
	resilience, ok := waitCard.Properties["resilience"].(map[string]any)
	if !ok {
		t.Fatalf("wait 卡片缺少 resilience 属性: %v", waitCard.Properties)
	}
	timeoutS, ok := resilience["timeout_s"].(float64)
	if !ok || timeoutS != 2400.0 {
		t.Fatalf("wait timeout_s=%v，期望 2400.0", resilience["timeout_s"])
	}

	// 英文卡片描述切换
	enTools := BuildSubagentTools(nil, "en", "explore", "", nil)
	enResilience := enTools[1].Card().Properties["resilience"].(map[string]any)
	if enResilience["timeout_s"] != 2400.0 {
		t.Fatalf("英文 wait timeout_s=%v", enResilience["timeout_s"])
	}
	if !strings.Contains(enTools[0].Card().Description, "Available agent types") {
		t.Fatalf("英文 spawn 描述未切换: %s", enTools[0].Card().Description)
	}
}

// TestSubagentTools_基类方法 校验 Card/Stream/GetCallTimeout 默认行为。
func TestSubagentTools_基类方法(t *testing.T) {
	toolsOut := buildTestSubagentTools(t, "cn", nil)
	streamTool := toolsOut[1]
	if _, err := streamTool.Stream(context.Background(), nil); err == nil {
		t.Fatal("Stream 应返回不支持错误")
	}
	if got := streamTool.GetCallTimeout(nil, 12.5); got != 12.5 {
		t.Fatalf("GetCallTimeout=%v，期望 12.5", got)
	}
	if streamTool.Card().Name != "subagent_wait" {
		t.Fatalf("Card 名称=%q", streamTool.Card().Name)
	}
}

// TestSubagentTools_Spawn_必填校验 校验缺失四必填字段的精确错误串（无 session 也先报必填错）。
func TestSubagentTools_Spawn_必填校验(t *testing.T) {
	fake := &fakeSubagentToolControl{}
	withFakeSubagentToolControl(t, fake)
	spawnTool := buildTestSubagentTools(t, "cn", nil)[0]

	base := map[string]any{
		"subagent_type":    "explore_agent",
		"task_description": "hello",
		"display_name":     "Explorer",
		"role":             "researcher",
	}
	for _, missingField := range spawnRequiredFields {
		t.Run("缺少_"+missingField, func(t *testing.T) {
			payload := make(map[string]any, len(base))
			for key, value := range base {
				if key == missingField {
					continue
				}
				payload[key] = value
			}
			_, err := spawnTool.Invoke(context.Background(), payload)
			assertSubagentToolError(t, err, "'subagent_type', 'task_description', 'display_name', and 'role' are required")
			if len(fake.spawnCalls) != 0 {
				t.Fatalf("校验失败不应调用 spawn，实际 %d 次", len(fake.spawnCalls))
			}
		})
	}
}

// TestSubagentTools_Spawn_允许类型 校验未授权拒绝发生在取控制表之前，并支持 nil/空集合语义。
func TestSubagentTools_Spawn_允许类型(t *testing.T) {
	fake := &fakeSubagentToolControl{
		spawnResult: subagent_runtime.SpawnResult{
			SubagentID: "sub1",
			TaskID:     "task1",
			Status:     subagent_runtime.PendingInitStatus(),
		},
	}
	spawnTool := buildTestSubagentTools(t, "cn", []string{"explore_agent"})[0]

	seamCalls := 0
	original := getToolSubagentControl
	getToolSubagentControl = func(interfaces.DeepAgentInterface, sessioninterfaces.SessionFacade) (subagentToolControl, error) {
		seamCalls++
		return fake, nil
	}
	t.Cleanup(func() { getToolSubagentControl = original })

	payload := map[string]any{
		"subagent_type":    "browser_agent",
		"task_description": "browse",
		"display_name":     "Browser",
		"role":             "operator",
	}
	_, err := spawnTool.Invoke(context.Background(), payload)
	assertSubagentToolError(t, err, "Subagent type 'browser_agent' is not available through subagent_spawn")
	if seamCalls != 0 {
		t.Fatalf("未授权类型不应取控制表，实际调用 %d 次", seamCalls)
	}

	// 空非 nil 集合拒绝一切类型
	spawnTool = buildTestSubagentTools(t, "cn", []string{})[0]
	_, err = spawnTool.Invoke(context.Background(), payload)
	assertSubagentToolError(t, err, "Subagent type 'browser_agent' is not available through subagent_spawn")

	// 动态 setter：nil 解除限制，空切片重新限制
	spawnTool.(*SubagentSpawnTool).SetAllowedSubagentTypes(nil)
	payload["subagent_type"] = " explore_agent "
	if _, err := spawnTool.Invoke(context.Background(), payload, tool.WithToolSession(&fakeHandlerSess{sessionID: "parent_sess"})); err != nil {
		t.Fatalf("nil 允许集合应放行: %v", err)
	}
	spawnTool.(*SubagentSpawnTool).SetAllowedSubagentTypes([]string{"  ", ""})
	_, err = spawnTool.Invoke(context.Background(), payload)
	assertSubagentToolError(t, err, "Subagent type 'explore_agent' is not available through subagent_spawn")
}

// TestSubagentTools_Spawn_会话校验 默认接缝要求 kwargs 内有效会话。
func TestSubagentTools_Spawn_会话校验(t *testing.T) {
	spawnTool := buildTestSubagentTools(t, "cn", nil)[0]
	_, err := spawnTool.Invoke(context.Background(), map[string]any{
		"subagent_type":    "explore_agent",
		"task_description": "hello",
		"display_name":     "Explorer",
		"role":             "researcher",
	})
	assertSubagentToolError(t, err, "subagent tools require a valid session in kwargs")
}

// TestSubagentTools_Spawn_浏览器能力校验与控制表调用 校验参数透传、结果渲染与错误传播。
func TestSubagentTools_Spawn_浏览器能力校验与控制表调用(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_sess"}
	fake := &fakeSubagentToolControl{
		spawnResult: subagent_runtime.SpawnResult{
			SubagentID: "parent_sess_sub_explore_agent_1",
			TaskID:     "task1",
			Status:     subagent_runtime.PendingInitStatus(),
		},
	}
	withFakeSubagentToolControl(t, fake)
	spawnTool := buildTestSubagentTools(t, "cn", nil)[0]

	payload := map[string]any{
		"subagent_type":        " explore_agent ",
		"task_description":     "hello",
		"display_name":         "Explorer",
		"role":                 "researcher",
		"browser_capabilities": []any{"navigate"},
	}
	result, err := spawnTool.Invoke(context.Background(), payload, tool.WithToolSession(session))
	if err != nil {
		t.Fatalf("spawn Invoke 失败: %v", err)
	}
	if len(fake.spawnCalls) != 1 {
		t.Fatalf("spawn 调用次数=%d，期望 1", len(fake.spawnCalls))
	}
	call := fake.spawnCalls[0]
	if call.SubagentType != "explore_agent" || call.Query != "hello" {
		t.Fatalf("spawn 参数类型/描述不对: %+v", call)
	}
	if call.Options.DisplayName == nil || *call.Options.DisplayName != "Explorer" {
		t.Fatalf("display_name=%v", call.Options.DisplayName)
	}
	if call.Options.Role == nil || *call.Options.Role != "researcher" {
		t.Fatalf("role=%v", call.Options.Role)
	}
	if call.Options.BrowserCapabilities != nil {
		t.Fatalf("非 browser_agent 不应传 browser_capabilities: %v", call.Options.BrowserCapabilities)
	}
	if len(fake.emitCalls) != 1 || fake.emitCalls[0].SubagentID != "parent_sess_sub_explore_agent_1" || fake.emitCalls[0].Session != session {
		t.Fatalf("emit 调用=%+v", fake.emitCalls)
	}
	wantData := map[string]any{
		"subagent_id":    "parent_sess_sub_explore_agent_1",
		"sub_session_id": "parent_sess_sub_explore_agent_1",
		"task_id":        "task1",
		"status":         "pending_init",
	}
	if result["success"] != true {
		t.Fatalf("success=%v", result["success"])
	}
	if !reflect.DeepEqual(result["data"], wantData) {
		t.Fatalf("data=%#v，期望 %#v", result["data"], wantData)
	}
	wantMapped := "subagent_id: parent_sess_sub_explore_agent_1\n" +
		"sub_session_id: parent_sess_sub_explore_agent_1\n" +
		"task_id: task1\n" +
		"status: pending_init"
	if result["__mapped_content"] != wantMapped {
		t.Fatalf("mapped=%q，期望 %q", result["__mapped_content"], wantMapped)
	}

	// browser_agent 能力透传与缺省
	fake.spawnCalls = nil
	payload["subagent_type"] = "browser_agent"
	payload["browser_capabilities"] = []any{"navigate", "click"}
	if _, err := spawnTool.Invoke(context.Background(), payload, tool.WithToolSession(session)); err != nil {
		t.Fatalf("browser spawn 失败: %v", err)
	}
	if got := fake.spawnCalls[0].Options.BrowserCapabilities; !reflect.DeepEqual(got, []string{"navigate", "click"}) {
		t.Fatalf("browser_capabilities=%v", got)
	}

	fake.spawnCalls = nil
	delete(payload, "browser_capabilities")
	if _, err := spawnTool.Invoke(context.Background(), payload, tool.WithToolSession(session)); err != nil {
		t.Fatalf("browser 缺省能力 spawn 失败: %v", err)
	}
	got := fake.spawnCalls[0].Options.BrowserCapabilities
	if got == nil || len(got) != 0 {
		t.Fatalf("browser 缺省 capabilities=%v，期望空切片", got)
	}

	// 非法 browser_capabilities
	for _, bad := range []any{[]any{1, 2}, "navigate", []any{"ok", 1}} {
		fake.spawnCalls = nil
		payload["browser_capabilities"] = bad
		_, err := spawnTool.Invoke(context.Background(), payload, tool.WithToolSession(session))
		assertSubagentToolError(t, err, "'browser_capabilities' must be a list of strings")
		if len(fake.spawnCalls) != 0 {
			t.Fatalf("非法 capabilities 不应调用 spawn: %v", fake.spawnCalls)
		}
	}

	// spawn 错误向上透传
	fake.spawnErr = errors.New("boom")
	payload["subagent_type"] = "explore_agent"
	delete(payload, "browser_capabilities")
	fake.emitCalls = nil
	if _, err := spawnTool.Invoke(context.Background(), payload, tool.WithToolSession(session)); err == nil || err.Error() != "boom" {
		t.Fatalf("spawn 错误未透传: %v", err)
	}
	if len(fake.emitCalls) != 0 {
		t.Fatalf("spawn 失败不应 emit: %+v", fake.emitCalls)
	}
}

// TestSubagentTools_Wait_输入归一与超时 校验 subagent_ids 归一、回退、timeout_ms 校验与默认值。
func TestSubagentTools_Wait_输入归一与超时(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_sess"}
	cases := []struct {
		name        string
		payload     map[string]any
		wantIDs     []string
		wantTimeout int
	}{
		{
			name:        "数组字段",
			payload:     map[string]any{"subagent_ids": []any{"sub1", "sub2"}},
			wantIDs:     []string{"sub1", "sub2"},
			wantTimeout: subagent_runtime.WaitTimeoutMsDefault,
		},
		{
			name:        "单串归一",
			payload:     map[string]any{"subagent_ids": "sub1"},
			wantIDs:     []string{"sub1"},
			wantTimeout: subagent_runtime.WaitTimeoutMsDefault,
		},
		{
			name:        "subagent_id 回退",
			payload:     map[string]any{"subagent_id": "sub1"},
			wantIDs:     []string{"sub1"},
			wantTimeout: subagent_runtime.WaitTimeoutMsDefault,
		},
		{
			name:        "元素清洗",
			payload:     map[string]any{"subagent_ids": []any{" sub1 ", "", 3, "sub2"}},
			wantIDs:     []string{"sub1", "sub2"},
			wantTimeout: subagent_runtime.WaitTimeoutMsDefault,
		},
		{
			name:        "自定义整型超时",
			payload:     map[string]any{"subagent_ids": []any{"sub1"}, "timeout_ms": 30000},
			wantIDs:     []string{"sub1"},
			wantTimeout: 30000,
		},
		{
			name:        "JSON浮点整值超时",
			payload:     map[string]any{"subagent_ids": []any{"sub1"}, "timeout_ms": float64(120000)},
			wantIDs:     []string{"sub1"},
			wantTimeout: 120000,
		},
		{
			name:        "JSON Number超时",
			payload:     map[string]any{"subagent_ids": []any{"sub1"}, "timeout_ms": json.Number("180000")},
			wantIDs:     []string{"sub1"},
			wantTimeout: 180000,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeSubagentToolControl{waitResult: subagent_runtime.WaitResult{
				Statuses:    map[string]subagent_runtime.SubagentStatus{},
				Results:     map[string]string{},
				OutputFiles: map[string]string{},
			}}
			withFakeSubagentToolControl(t, fake)
			waitTool := buildTestSubagentTools(t, "cn", nil)[1]
			if _, err := waitTool.Invoke(context.Background(), tt.payload, tool.WithToolSession(session)); err != nil {
				t.Fatalf("wait Invoke 失败: %v", err)
			}
			if len(fake.waitCalls) != 1 {
				t.Fatalf("wait 调用次数=%d", len(fake.waitCalls))
			}
			if !reflect.DeepEqual(fake.waitCalls[0].SubagentIDs, tt.wantIDs) {
				t.Fatalf("wait ids=%v，期望 %v", fake.waitCalls[0].SubagentIDs, tt.wantIDs)
			}
			if fake.waitCalls[0].TimeoutMs != tt.wantTimeout {
				t.Fatalf("timeout_ms=%d，期望 %d", fake.waitCalls[0].TimeoutMs, tt.wantTimeout)
			}
			if len(fake.emitCalls) != len(tt.wantIDs) {
				t.Fatalf("emit 次数=%d，期望 %d", len(fake.emitCalls), len(tt.wantIDs))
			}
			for i, sid := range tt.wantIDs {
				if fake.emitCalls[i].SubagentID != sid || fake.emitCalls[i].Session != session {
					t.Fatalf("emit[%d]=%+v", i, fake.emitCalls[i])
				}
			}
		})
	}

	// 空/缺失 subagent_ids 报错
	for _, payload := range []map[string]any{{}, {"subagent_ids": []any{}}, {"subagent_ids": 3}} {
		fake := &fakeSubagentToolControl{}
		withFakeSubagentToolControl(t, fake)
		waitTool := buildTestSubagentTools(t, "cn", nil)[1]
		_, err := waitTool.Invoke(context.Background(), payload, tool.WithToolSession(session))
		assertSubagentToolError(t, err, "'subagent_ids' must be a non-empty list")
		if len(fake.waitCalls) != 0 {
			t.Fatalf("非法 ids 不应调用 wait")
		}
	}

	// 非整数 timeout_ms 报错
	for _, bad := range []any{"30000", 1.5, true, nil} {
		fake := &fakeSubagentToolControl{}
		withFakeSubagentToolControl(t, fake)
		waitTool := buildTestSubagentTools(t, "cn", nil)[1]
		_, err := waitTool.Invoke(context.Background(), map[string]any{
			"subagent_ids": []any{"sub1"},
			"timeout_ms":   bad,
		}, tool.WithToolSession(session))
		assertSubagentToolError(t, err, "'timeout_ms' must be an integer")
		if len(fake.waitCalls) != 0 {
			t.Fatalf("非法 timeout 不应调用 wait")
		}
	}
}

// TestSubagentTools_Wait_返回数据与渲染 校验聚合数据与逐段渲染（含超时尾句）。
func TestSubagentTools_Wait_返回数据与渲染(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_sess"}
	fake := &fakeSubagentToolControl{
		waitResult: subagent_runtime.WaitResult{
			Statuses: map[string]subagent_runtime.SubagentStatus{
				"sub1": subagent_runtime.CompletedStatus(stringPtr("answer")),
				"sub2": subagent_runtime.RunningStatus(),
			},
			Results:     map[string]string{"sub1": "answer"},
			OutputFiles: map[string]string{"sub1": "/tmp/sub1/output.md"},
			TimedOut:    true,
		},
	}
	withFakeSubagentToolControl(t, fake)
	waitTool := buildTestSubagentTools(t, "cn", nil)[1]

	result, err := waitTool.Invoke(context.Background(), map[string]any{
		"subagent_ids": []any{"sub1", "sub2"},
	}, tool.WithToolSession(session))
	if err != nil {
		t.Fatalf("wait Invoke 失败: %v", err)
	}
	wantData := map[string]any{
		"statuses": map[string]string{
			"sub1": "completed",
			"sub2": "running",
		},
		"results":      map[string]string{"sub1": "answer"},
		"output_files": map[string]string{"sub1": "/tmp/sub1/output.md"},
		"timed_out":    true,
	}
	if !reflect.DeepEqual(result["data"], wantData) {
		t.Fatalf("data=%#v，期望 %#v", result["data"], wantData)
	}
	wantMapped := "subagent_id: sub1\n" +
		"status: completed\n" +
		"output_file: /tmp/sub1/output.md\n" +
		"result:\n" +
		"answer\n\n" +
		"subagent_id: sub2\n" +
		"status: running\n" +
		"result:\n" +
		"(no result)\n\n" +
		"Timed out before every subagent reached a final status."
	if result["__mapped_content"] != wantMapped {
		t.Fatalf("mapped=%q，期望 %q", result["__mapped_content"], wantMapped)
	}

	// 空结果字符串也走 (no result)，不超时不追加尾句
	fake.waitResult = subagent_runtime.WaitResult{
		Statuses: map[string]subagent_runtime.SubagentStatus{
			"sub1": subagent_runtime.CompletedStatus(nil),
		},
		Results:     map[string]string{"sub1": ""},
		OutputFiles: map[string]string{},
		TimedOut:    false,
	}
	result, err = waitTool.Invoke(context.Background(), map[string]any{
		"subagent_ids": []any{"sub1"},
	}, tool.WithToolSession(session))
	if err != nil {
		t.Fatalf("wait Invoke 失败: %v", err)
	}
	wantMapped = "subagent_id: sub1\nstatus: completed\nresult:\n(no result)"
	if result["__mapped_content"] != wantMapped {
		t.Fatalf("mapped=%q，期望 %q", result["__mapped_content"], wantMapped)
	}
}

// TestSubagentTools_List_容量与行渲染 校验容量首行、键序、空节与嵌套错误 JSON。
func TestSubagentTools_List_容量与行渲染(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_sess"}
	fake := &fakeSubagentToolControl{
		listResult: map[string]any{
			"capacity": map[string]int{"used": 1, "max": 10},
			"live_subagents": []map[string]any{
				{
					"subagent_id":      "sub1",
					"display_name":     "API Researcher",
					"subagent_type":    "explore_agent",
					"role":             "researcher",
					"status":           "idle",
					"turn_outcome":     "completed",
					"closed_reason":    "",
					"task_description": "do work",
				},
			},
			"closed_subagents": []map[string]any{
				{
					"subagent_id":      "sub2",
					"display_name":     "Closed Agent",
					"subagent_type":    "explore_agent",
					"status":           "closed",
					"turn_outcome":     nil,
					"closed_reason":    "manual",
					"error":            map[string]any{"code": "E1", "message": "boom"},
					"task_description": "old task",
				},
			},
			"summary": map[string]any{"live_count": 1, "closed_count": 1},
		},
	}
	withFakeSubagentToolControl(t, fake)
	listTool := buildTestSubagentTools(t, "cn", nil)[2]

	result, err := listTool.Invoke(context.Background(), nil, tool.WithToolSession(session))
	if err != nil {
		t.Fatalf("list Invoke 失败: %v", err)
	}
	if fake.listCalls != 1 {
		t.Fatalf("DescribeList 调用次数=%d", fake.listCalls)
	}
	if !reflect.DeepEqual(result["data"], fake.listResult) {
		t.Fatalf("list data 未透传 DescribeList 结果")
	}
	wantMapped := "Capacity: 1/10 subagents in use.\n\n" +
		"Live subagents:\n" +
		"- subagent_id: sub1 | display_name: API Researcher | subagent_type: explore_agent | role: researcher | status: idle | turn_outcome: completed | task_description: do work\n\n" +
		"Closed subagents (resumable):\n" +
		"- subagent_id: sub2 | display_name: Closed Agent | subagent_type: explore_agent | status: closed | closed_reason: manual | error: {\"code\": \"E1\", \"message\": \"boom\"} | task_description: old task"
	if result["__mapped_content"] != wantMapped {
		t.Fatalf("mapped=%q，期望 %q", result["__mapped_content"], wantMapped)
	}

	// 空节与 map[string]any 容量
	fake.listResult = map[string]any{
		"capacity":         map[string]any{"used": 0, "max": 10},
		"live_subagents":   []any{},
		"closed_subagents": []any{},
	}
	result, err = listTool.Invoke(context.Background(), map[string]any{}, tool.WithToolSession(session))
	if err != nil {
		t.Fatalf("list Invoke 失败: %v", err)
	}
	wantMapped = "Capacity: 0/10 subagents in use.\n\n" +
		"Live subagents: none\n\n" +
		"Closed subagents (resumable): none"
	if result["__mapped_content"] != wantMapped {
		t.Fatalf("mapped=%q，期望 %q", result["__mapped_content"], wantMapped)
	}
}

// TestSubagentTools_SendInput_校验与调用 校验入参错误串、interrupt 默认与调用透传。
func TestSubagentTools_SendInput_校验与调用(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_sess"}
	fake := &fakeSubagentToolControl{
		sendInputTaskID: "task-2",
		statuses: map[string]subagent_runtime.SubagentStatus{
			"sub1": subagent_runtime.RunningStatus(),
		},
	}
	withFakeSubagentToolControl(t, fake)
	sendTool := buildTestSubagentTools(t, "cn", nil)[3]

	invalidCases := []struct {
		name    string
		payload map[string]any
		reason  string
	}{
		{"缺 subagent_id", map[string]any{"query": "hello"}, "'subagent_id' is required"},
		{"空 subagent_id", map[string]any{"subagent_id": "", "query": "hello"}, "'subagent_id' is required"},
		{"非字符串 subagent_id", map[string]any{"subagent_id": 3, "query": "hello"}, "'subagent_id' is required"},
		{"缺 query", map[string]any{"subagent_id": "sub1"}, "'query' is required"},
		{"空 query", map[string]any{"subagent_id": "sub1", "query": ""}, "'query' is required"},
		{"空白 query", map[string]any{"subagent_id": "sub1", "query": "   "}, "'query' is required"},
		{"非字符串 query", map[string]any{"subagent_id": "sub1", "query": 3}, "'query' is required"},
		{"非布尔 interrupt", map[string]any{"subagent_id": "sub1", "query": "hello", "interrupt": "yes"}, "'interrupt' must be a boolean"},
		{"nil interrupt", map[string]any{"subagent_id": "sub1", "query": "hello", "interrupt": nil}, "'interrupt' must be a boolean"},
	}
	for _, tt := range invalidCases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := sendTool.Invoke(context.Background(), tt.payload, tool.WithToolSession(session))
			assertSubagentToolError(t, err, tt.reason)
			if len(fake.sendInputCalls) != 0 {
				t.Fatalf("校验失败不应调用 SendInput")
			}
		})
	}

	result, err := sendTool.Invoke(context.Background(), map[string]any{
		"subagent_id": "sub1",
		"query":       "continue",
		"interrupt":   true,
	}, tool.WithToolSession(session))
	if err != nil {
		t.Fatalf("send_input Invoke 失败: %v", err)
	}
	if len(fake.sendInputCalls) != 1 {
		t.Fatalf("SendInput 调用次数=%d", len(fake.sendInputCalls))
	}
	call := fake.sendInputCalls[0]
	if call.SubagentID != "sub1" || call.Query != "continue" || !call.Interrupt {
		t.Fatalf("SendInput 参数=%+v", call)
	}
	if len(fake.emitCalls) != 1 || fake.emitCalls[0].SubagentID != "sub1" || fake.emitCalls[0].Session != session {
		t.Fatalf("emit=%+v", fake.emitCalls)
	}
	wantData := map[string]any{
		"subagent_id": "sub1",
		"task_id":     "task-2",
		"status":      "running",
	}
	if !reflect.DeepEqual(result["data"], wantData) {
		t.Fatalf("data=%#v，期望 %#v", result["data"], wantData)
	}
	if result["__mapped_content"] != "subagent_id: sub1\ntask_id: task-2\nstatus: running" {
		t.Fatalf("mapped=%q", result["__mapped_content"])
	}

	// interrupt 缺省 false
	fake.sendInputCalls = nil
	if _, err := sendTool.Invoke(context.Background(), map[string]any{
		"subagent_id": "sub1",
		"query":       "continue",
	}, tool.WithToolSession(session)); err != nil {
		t.Fatalf("缺省 interrupt 失败: %v", err)
	}
	if fake.sendInputCalls[0].Interrupt {
		t.Fatal("interrupt 缺省应为 false")
	}

	// SendInput 错误透传
	fake.sendInputErr = errors.New("closed")
	if _, err := sendTool.Invoke(context.Background(), map[string]any{
		"subagent_id": "sub1",
		"query":       "continue",
	}, tool.WithToolSession(session)); err == nil || err.Error() != "closed" {
		t.Fatalf("SendInput 错误未透传: %v", err)
	}
}

// TestSubagentTools_Close_校验与调用 校验必填与关闭结果渲染。
func TestSubagentTools_Close_校验与调用(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_sess"}
	fake := &fakeSubagentToolControl{
		closeResult: subagent_runtime.CompletedStatus(stringPtr("done")),
	}
	withFakeSubagentToolControl(t, fake)
	closeTool := buildTestSubagentTools(t, "cn", nil)[4]

	for _, payload := range []map[string]any{{}, {"subagent_id": ""}, {"subagent_id": 3}} {
		_, err := closeTool.Invoke(context.Background(), payload, tool.WithToolSession(session))
		assertSubagentToolError(t, err, "'subagent_id' is required")
	}
	if len(fake.closeCalls) != 0 {
		t.Fatal("校验失败不应调用 Close")
	}

	result, err := closeTool.Invoke(context.Background(), map[string]any{"subagent_id": "sub1"}, tool.WithToolSession(session))
	if err != nil {
		t.Fatalf("close Invoke 失败: %v", err)
	}
	if len(fake.closeCalls) != 1 || fake.closeCalls[0].SubagentID != "sub1" || fake.closeCalls[0].Reason != "manual" {
		t.Fatalf("Close 调用=%+v", fake.closeCalls)
	}
	if len(fake.emitCalls) != 1 || fake.emitCalls[0].SubagentID != "sub1" || fake.emitCalls[0].Session != session {
		t.Fatalf("emit=%+v", fake.emitCalls)
	}
	wantData := map[string]any{
		"subagent_id":     "sub1",
		"previous_status": "completed",
	}
	if !reflect.DeepEqual(result["data"], wantData) {
		t.Fatalf("data=%#v，期望 %#v", result["data"], wantData)
	}
	if result["__mapped_content"] != "subagent_id: sub1\nprevious_status: completed" {
		t.Fatalf("mapped=%q", result["__mapped_content"])
	}

	fake.closeErr = errors.New("running")
	if _, err := closeTool.Invoke(context.Background(), map[string]any{"subagent_id": "sub1"}, tool.WithToolSession(session)); err == nil || err.Error() != "running" {
		t.Fatalf("Close 错误未透传: %v", err)
	}
}

// TestSubagentTools_Resume_校验与调用 校验必填、非 idle 返回字段与 idle 引导文案。
func TestSubagentTools_Resume_校验与调用(t *testing.T) {
	session := &fakeHandlerSess{sessionID: "parent_sess"}
	fake := &fakeSubagentToolControl{
		resumeResult: subagent_runtime.ResumeResult{
			Status:   subagent_runtime.PendingInitStatus(),
			Restored: true,
		},
	}
	withFakeSubagentToolControl(t, fake)
	resumeTool := buildTestSubagentTools(t, "cn", nil)[5]

	for _, payload := range []map[string]any{{}, {"subagent_id": ""}, {"subagent_id": 3}} {
		_, err := resumeTool.Invoke(context.Background(), payload, tool.WithToolSession(session))
		assertSubagentToolError(t, err, "'subagent_id' is required")
	}
	if len(fake.resumeCalls) != 0 {
		t.Fatal("校验失败不应调用 Resume")
	}

	result, err := resumeTool.Invoke(context.Background(), map[string]any{"subagent_id": "sub1"}, tool.WithToolSession(session))
	if err != nil {
		t.Fatalf("resume Invoke 失败: %v", err)
	}
	if len(fake.resumeCalls) != 1 || fake.resumeCalls[0] != "sub1" {
		t.Fatalf("Resume 调用=%v", fake.resumeCalls)
	}
	if len(fake.emitCalls) != 1 || fake.emitCalls[0].SubagentID != "sub1" || fake.emitCalls[0].Session != session {
		t.Fatalf("emit=%+v", fake.emitCalls)
	}
	data, ok := result["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 类型=%T", result["data"])
	}
	if data["status"] != "running" || data["restored"] != true || data["turn_outcome"] != nil {
		t.Fatalf("data=%#v", data)
	}
	if _, exists := data["message"]; exists {
		t.Fatalf("非 idle 且无 message 时不应包含 message 键: %#v", data)
	}
	if result["__mapped_content"] != "subagent_id: sub1\nstatus: running\nrestored: true" {
		t.Fatalf("mapped=%q", result["__mapped_content"])
	}

	// idle 引导文案矩阵
	statuses := []struct {
		name        string
		status      subagent_runtime.SubagentStatus
		turnOutcome string
	}{
		{"completed", subagent_runtime.CompletedStatus(stringPtr("ok")), "completed"},
		{"interrupted", subagent_runtime.InterruptedStatus(), "cancelled"},
		{"errored", subagent_runtime.ErroredStatus("failed", stringPtr("E1")), "failed"},
	}
	languages := []struct {
		language string
		lookup   string
	}{
		{"cn", "cn"},
		{"en", "en"},
		{"unknown", "cn"},
	}
	for _, statusCase := range statuses {
		for _, restored := range []bool{true, false} {
			for _, languageCase := range languages {
				for _, message := range []string{"", "Instance is already live; use subagent_send_input directly."} {
					name := fmt.Sprintf("%s_restored=%v_%s_msg=%v", statusCase.name, restored, languageCase.language, message != "")
					t.Run(name, func(t *testing.T) {
						fake.resumeResult = subagent_runtime.ResumeResult{
							Status:   statusCase.status,
							Restored: restored,
							Message:  optionalStringPtr(message),
						}
						toolOut := buildTestSubagentTools(t, languageCase.language, nil)[5]
						ret, err := toolOut.Invoke(context.Background(), map[string]any{"subagent_id": "sub1"}, tool.WithToolSession(session))
						if err != nil {
							t.Fatalf("resume Invoke 失败: %v", err)
						}
						outData := ret["data"].(map[string]any)
						if outData["status"] != "idle" || outData["turn_outcome"] != statusCase.turnOutcome || outData["restored"] != restored {
							t.Fatalf("data=%#v", outData)
						}
						guidance := toolspkg.SubagentResumeIdleMessage[languageCase.lookup]
						wantMessage := guidance
						if message != "" {
							wantMessage = message + "\n" + guidance
						}
						if outData["message"] != wantMessage {
							t.Fatalf("message=%q，期望 %q", outData["message"], wantMessage)
						}
						rendered, _ := ret["__mapped_content"].(string)
						for _, fragment := range []string{
							"subagent_id: sub1",
							"status: idle",
							"turn_outcome: " + statusCase.turnOutcome,
							fmt.Sprintf("restored: %v", restored),
							wantMessage,
						} {
							if !strings.Contains(rendered, fragment) {
								t.Fatalf("rendered=%q 缺少片段 %q", rendered, fragment)
							}
						}
					})
				}
			}
		}
	}

	// Resume 错误透传
	fake.resumeErr = errors.New("not found")
	if _, err := resumeTool.Invoke(context.Background(), map[string]any{"subagent_id": "ghost"}, tool.WithToolSession(session)); err == nil || err.Error() != "not found" {
		t.Fatalf("Resume 错误未透传: %v", err)
	}
}

// TestSubagentTools_辅助函数边界 覆盖真值判断、整值解析、列表/容量归一与 JSON 回退分支。
func TestSubagentTools_辅助函数边界(t *testing.T) {
	truthyCases := []struct {
		value any
		want  bool
	}{
		{nil, false},
		{"", false},
		{"x", true},
		{false, false},
		{true, true},
		{0, false},
		{1, true},
		{int32(0), false},
		{int32(2), true},
		{int64(0), false},
		{int64(3), true},
		{float64(0), false},
		{float64(1.5), true},
		{[]any{}, false},
		{[]any{1}, true},
		{[]string{}, false},
		{[]string{"a"}, true},
		{map[string]any{}, false},
		{map[string]any{"a": 1}, true},
		{struct{}{}, true},
	}
	for i, tc := range truthyCases {
		if got := isTruthyValue(tc.value); got != tc.want {
			t.Fatalf("case %d: isTruthyValue(%#v)=%v，期望 %v", i, tc.value, got, tc.want)
		}
	}

	if value, ok := intValue(int32(7)); !ok || value != 7 {
		t.Fatalf("intValue(int32)=%d,%v", value, ok)
	}
	if value, ok := intValue(int64(8)); !ok || value != 8 {
		t.Fatalf("intValue(int64)=%d,%v", value, ok)
	}
	if _, ok := intValue(json.Number("1.5")); ok {
		t.Fatal("非整 json.Number 应解析失败")
	}
	if _, ok := intValue("9"); ok {
		t.Fatal("字符串不应解析为整数")
	}

	if got := parseSubagentIDs(map[string]any{"subagent_ids": []string{" a ", ""}}); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("parseSubagentIDs([]string)=%v", got)
	}
	if got := parseSubagentIDs(map[string]any{"subagent_ids": 5}); len(got) != 0 {
		t.Fatalf("parseSubagentIDs(5)=%v", got)
	}

	if got := asRowList([]any{map[string]any{"a": 1}, "skip"}); len(got) != 1 || got[0]["a"] != 1 {
		t.Fatalf("asRowList([]any)=%v", got)
	}
	if got := asRowList("bad"); got != nil {
		t.Fatalf("asRowList(string)=%v", got)
	}

	if got := capacityField(map[string]any{"used": 2}, "used"); got != 2 {
		t.Fatalf("capacityField(any)=%v", got)
	}
	if got := capacityField(map[string]int{"used": 3}, "max"); got != nil {
		t.Fatalf("capacityField 缺失键=%v", got)
	}
	if got := capacityField("bad", "used"); got != nil {
		t.Fatalf("capacityField 非法类型=%v", got)
	}
	if got := renderScalar(nil); got != "" {
		t.Fatalf("renderScalar(nil)=%q", got)
	}
	if got := renderScalar("x"); got != "x" {
		t.Fatalf("renderScalar(string)=%q", got)
	}
	if got := renderScalar(4); got != "4" {
		t.Fatalf("renderScalar(int)=%q", got)
	}

	// JSON 编码失败走 fmt.Sprintf 回退
	if got := marshalJSONLikePython(make(chan int)); got == "" {
		t.Fatal("不可编码值应兜底非空文本")
	}
	// normalizePayload(nil) 返回空 map
	if got := normalizePayload(nil); len(got) != 0 {
		t.Fatalf("normalizePayload(nil)=%v", got)
	}
	// attachCallTimeout nil 卡片安全
	if attachCallTimeout(nil, 1.0) != nil {
		t.Fatal("attachCallTimeout(nil) 应返回 nil")
	}
	// 字符串化非字符串
	if got := stringifyValue(42); got != "42" {
		t.Fatalf("stringifyValue(42)=%q", got)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildTestSubagentTools 构造测试用 6 工具集（父代理可忽略，控制表经接缝注入）。
func buildTestSubagentTools(t *testing.T, language string, allowed []string) []tool.Tool {
	t.Helper()
	toolsOut := BuildSubagentTools(nil, language, "explore_agent: desc", "agent1", allowed)
	if len(toolsOut) != 6 {
		t.Fatalf("BuildSubagentTools 返回 %d 个工具，期望 6", len(toolsOut))
	}
	return toolsOut
}

// withFakeSubagentToolControl 将工具取控制表接缝指向测试替身并在用例结束恢复。
func withFakeSubagentToolControl(t *testing.T, fake *fakeSubagentToolControl) {
	t.Helper()
	original := getToolSubagentControl
	getToolSubagentControl = func(
		interfaces.DeepAgentInterface,
		sessioninterfaces.SessionFacade,
	) (subagentToolControl, error) {
		return fake, nil
	}
	t.Cleanup(func() { getToolSubagentControl = original })
}

// assertSubagentToolError 断言错误状态码与 reason 精确匹配。
func assertSubagentToolError(t *testing.T, err error, wantReason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望错误 %q，实际 nil", wantReason)
	}
	var baseErr *exception.BaseError
	if !errors.As(err, &baseErr) {
		t.Fatalf("错误类型=%T，期望 *exception.BaseError", err)
	}
	if baseErr.Status() != exception.StatusToolSessionToolInvoked {
		t.Fatalf("状态码=%v，期望 %v", baseErr.Status(), exception.StatusToolSessionToolInvoked)
	}
	if got, _ := baseErr.Params()["reason"].(string); got != wantReason {
		t.Fatalf("reason=%q，期望 %q", got, wantReason)
	}
}

// stringPtr 构造字符串指针（测试辅助）。
func stringPtr(value string) *string { return &value }

// optionalStringPtr 空串返回 nil，否则返回字符串指针（对齐 Python falsy 消息）。
func optionalStringPtr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// ──────────────────────────── 接口实现 ────────────────────────────

func (f *fakeSubagentToolControl) Spawn(
	_ context.Context,
	subagentType, query string,
	options subagent_runtime.SpawnOptions,
) (subagent_runtime.SpawnResult, error) {
	f.spawnCalls = append(f.spawnCalls, spawnCallRecord{
		SubagentType: subagentType,
		Query:        query,
		Options:      options,
	})
	return f.spawnResult, f.spawnErr
}

func (f *fakeSubagentToolControl) Wait(
	_ context.Context,
	subagentIDs []string,
	timeoutMs int,
) subagent_runtime.WaitResult {
	ids := make([]string, len(subagentIDs))
	copy(ids, subagentIDs)
	f.waitCalls = append(f.waitCalls, waitCallRecord{SubagentIDs: ids, TimeoutMs: timeoutMs})
	return f.waitResult
}

func (f *fakeSubagentToolControl) DescribeList() map[string]any {
	f.listCalls++
	return f.listResult
}

func (f *fakeSubagentToolControl) SendInput(
	_ context.Context,
	subagentID, query string,
	interrupt bool,
) (string, error) {
	f.sendInputCalls = append(f.sendInputCalls, sendInputCallRecord{
		SubagentID: subagentID,
		Query:      query,
		Interrupt:  interrupt,
	})
	return f.sendInputTaskID, f.sendInputErr
}

func (f *fakeSubagentToolControl) GetStatus(subagentID string) subagent_runtime.SubagentStatus {
	if status, ok := f.statuses[subagentID]; ok {
		return status
	}
	return subagent_runtime.NotFoundStatus()
}

func (f *fakeSubagentToolControl) Resume(
	_ context.Context,
	subagentID string,
) (subagent_runtime.ResumeResult, error) {
	f.resumeCalls = append(f.resumeCalls, subagentID)
	return f.resumeResult, f.resumeErr
}

func (f *fakeSubagentToolControl) Close(
	_ context.Context,
	subagentID, reason string,
) (subagent_runtime.SubagentStatus, error) {
	f.closeCalls = append(f.closeCalls, closeCallRecord{SubagentID: subagentID, Reason: reason})
	return f.closeResult, f.closeErr
}

func (f *fakeSubagentToolControl) EmitStatusUpdate(_ context.Context, subagentID string, session subagent_runtime.StreamWriter) {
	f.emitCalls = append(f.emitCalls, emitCallRecord{SubagentID: subagentID, Session: session})
}

// 编译期接口与 Tool 断言
var (
	_ subagentToolControl = (*fakeSubagentToolControl)(nil)
	_ tool.Tool           = (*SubagentSpawnTool)(nil)
	_ tool.Tool           = (*SubagentWaitTool)(nil)
	_ tool.Tool           = (*SubagentListTool)(nil)
	_ tool.Tool           = (*SubagentSendInputTool)(nil)
	_ tool.Tool           = (*SubagentCloseTool)(nil)
	_ tool.Tool           = (*SubagentResumeTool)(nil)
)
