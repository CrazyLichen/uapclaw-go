// symphony_toolkits.go 单元测试：coerce/归一化/compact 投影/门控/工具卡（16.6b Task 2）。
package tools

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// TestCoerceComposeInputs_candidateIDsJSON字符串还原 JSON 字符串形式的
// candidate_skill_ids 解码为数组，其余原样（Python _coerce_compose_inputs :32-47）。
func TestCoerceComposeInputs_candidateIDsJSON字符串还原(t *testing.T) {
	in := map[string]any{"candidate_skill_ids": `["a","b"]`}
	out := coerceComposeInputs(in).(map[string]any)
	if got, ok := out["candidate_skill_ids"].([]any); !ok || len(got) != 2 {
		t.Fatalf("应解码为数组: %v", out["candidate_skill_ids"])
	}
	// 非法 JSON 原样
	notJSON := map[string]any{"candidate_skill_ids": "not-json"}
	if got := coerceComposeInputs(notJSON); got.(map[string]any)["candidate_skill_ids"] != "not-json" {
		t.Fatal("非法 JSON 应原样")
	}
	// 非字符串原样
	nonStr := map[string]any{"candidate_skill_ids": []any{"a"}}
	if got := coerceComposeInputs(nonStr); !sameMap(got, nonStr) {
		t.Fatal("非字符串应原样返回同一 dict")
	}
	// 非列表解码结果原样
	notList := map[string]any{"candidate_skill_ids": `"str"`}
	if got := coerceComposeInputs(notList); !sameMap(got, notList) {
		t.Fatal("解码为非列表应原样返回")
	}
	// 非 dict 原样
	if got := coerceComposeInputs("plain"); got != "plain" {
		t.Fatal("非 dict 应原样")
	}
}

// TestNormalizeCandidateSkillIDs 去空去重保序（Python _normalize_candidate_skill_ids :445-458）。
func TestNormalizeCandidateSkillIDs(t *testing.T) {
	if normalizeCandidateSkillIDs(nil) != nil {
		t.Fatal("nil 应得 nil")
	}
	got := normalizeCandidateSkillIDs([]any{"a", "", "b", "a"})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("去空去重保序: %v", got)
	}
	if v := normalizeCandidateSkillIDs("not-a-list"); v == nil || len(v) != 0 {
		t.Fatalf("非列表应空列表: %v", v)
	}
}

// TestCopyCompactFields 空/缺键裁剪（Python _copy_compact_fields :430-442）。
func TestCopyCompactFields(t *testing.T) {
	payload := map[string]any{"a": 1, "b": "", "c": nil, "d": []any{}, "e": map[string]any{}, "f": "x"}
	got := copyCompactFields(payload, []string{"a", "b", "c", "d", "e", "f", "missing"})
	if len(got) != 2 || got["a"] != 1 || got["f"] != "x" {
		t.Fatalf("空值与缺键应裁剪: %v", got)
	}
}

// TestLLMTotalTokens token 汇总数提取（Python _llm_total_tokens :270-280）。
func TestLLMTotalTokens(t *testing.T) {
	if llmTotalTokens(nil) != 0 || llmTotalTokens("x") != 0 {
		t.Fatal("非 dict 应 0")
	}
	if llmTotalTokens(map[string]any{"total": "x"}) != 0 {
		t.Fatal("total 非 dict 应 0")
	}
	if got := llmTotalTokens(map[string]any{"total": map[string]any{"total_tokens": "42"}}); got != 42 {
		t.Fatalf("total_tokens=42, got %v", got)
	}
	if llmTotalTokens(map[string]any{"total": map[string]any{"total_tokens": -5}}) != 0 {
		t.Fatal("负数应钳 0")
	}
}

// TestCompactBuildProgress 进度六键投影（Python _compact_build_progress :282-289）。
func TestCompactBuildProgress(t *testing.T) {
	if v := compactBuildProgress("not-map"); len(v) != 0 {
		t.Fatal("非 dict 应空")
	}
	got := compactBuildProgress(map[string]any{
		"stage": "s", "label": "l", "percent": 50, "status": "running", "current": 1, "total": 2, "extra": "drop",
	})
	if len(got) != 6 {
		t.Fatalf("应保留六键: %v", got)
	}
}

// TestCompactGraphStatus 状态白名单投影（Python _compact_graph_status :219-236）。
func TestCompactGraphStatus(t *testing.T) {
	got := compactGraphStatus(map[string]any{
		"success": true, "exists": true, "stale": false, "skill_count": 3,
		"changed_count": 0, "added_count": 0, "removed_count": 0,
		"resume_available": false, "detail": "graph is fresh", "reason": "", "noise": 1,
	})
	// detail 保留；空串/白名单外裁剪；False 与 0 按 Python `in (None,"",[],{})`
	// 判定保留（False/0 不等价于四类空值）
	if _, ok := got["detail"]; !ok {
		t.Fatalf("detail 应保留: %v", got)
	}
	if _, ok := got["stale"]; !ok {
		t.Fatalf("false 应保留: %v", got)
	}
	if _, ok := got["skill_count"]; !ok {
		t.Fatalf("0 应保留: %v", got)
	}
	if _, ok := got["noise"]; ok {
		t.Fatalf("白名单外应裁剪: %v", got)
	}
}

// TestCompactGraphBuild 构建投影 + rebuilt 缺省 True + progress/tokens 附加（:238-268）。
func TestCompactGraphBuild(t *testing.T) {
	update := map[string]any{
		"rebuilt": true, "success": true, "skill_count": 5,
		"build_progress":  map[string]any{"stage": "s", "percent": 10},
		"llm_token_usage": map[string]any{"total": map[string]any{"total_tokens": 123}},
		"noise":           "drop",
	}
	got := compactGraphBuild(update)
	if got["rebuilt"] != true || got["skill_count"] != 5 {
		t.Fatalf("基础键: %v", got)
	}
	if _, ok := got["build_progress"]; !ok {
		t.Fatal("rebuilt 时应附 progress")
	}
	if got["llm_total_tokens"] != 123 {
		t.Fatalf("应附 llm_total_tokens: %v", got)
	}
	// rebuilt 缺省 True
	got2 := compactGraphBuild(map[string]any{"success": true})
	if got2["rebuilt"] != true {
		t.Fatalf("rebuilt 缺省 True: %v", got2)
	}
}

// TestCompactPlanPayload 成功/失败两分支（Python _compact_plan_payload :177-217）。
func TestCompactPlanPayload(t *testing.T) {
	// 成功：planned_graph 缺失 → 失败 detail
	got := compactPlanPayload(map[string]any{"success": true})
	if got["success"] != false || got["detail"] != "Symphony orchestration returned no planned_graph" {
		t.Fatalf("无 planned_graph 应失败: %v", got)
	}
	// 成功：planned_graph 保留 + graph_build.rebuilt 时附构建投影
	ok := compactPlanPayload(map[string]any{
		"success": true, "planned_graph": map[string]any{"graph": "g"},
		"graph_build": map[string]any{"rebuilt": true, "skill_count": 2},
	})
	if _, ok2 := ok["planned_graph"]; !ok2 {
		t.Fatal("planned_graph 应保留")
	}
	if _, ok2 := ok["graph_build"]; !ok2 {
		t.Fatal("rebuilt 时 graph_build 应保留")
	}
	// 失败：键序裁剪 + 子投影
	fail := compactPlanPayload(map[string]any{
		"success": false, "reason": "graph_build_timeout", "timed_out": true,
		"retryable": false, "operation": "plan", "timeout_s": 3300.0,
		"graph_status": map[string]any{"exists": false, "noise": 1},
		"graph_build":  map[string]any{"rebuilt": false, "skill_count": 0},
	})
	if fail["reason"] != "graph_build_timeout" || fail["operation"] != "plan" {
		t.Fatalf("失败键保留: %v", fail)
	}
	if _, ok2 := fail["graph_status"]; !ok2 {
		t.Fatal("失败时应附 graph_status 投影")
	}
	if _, ok2 := fail["graph_build"]; !ok2 {
		t.Fatal("失败时应附 graph_build 投影")
	}
}

// TestSymphonyDisabledPayload 禁用 payload 形状（Python _disabled_payload :127-134）。
func TestSymphonyDisabledPayload(t *testing.T) {
	got := symphonyDisabledPayload("symphony_read_graph")
	if got["success"] != false || got["disabled"] != true || got["method"] != "symphony_read_graph" {
		t.Fatalf("禁用 payload: %v", got)
	}
	if !strings.Contains(got["detail"].(string), "symphony.enabled=false") {
		t.Fatalf("detail 文案: %v", got["detail"])
	}
}

// TestSymphonyToolkit_IsEnabled 门控（Python is_enabled :320-328）。
func TestSymphonyToolkit_IsEnabled(t *testing.T) {
	tk := &SymphonyToolkit{}
	if tk.isEnabledWith(map[string]any{}) {
		t.Fatal("缺省应禁用")
	}
	if !tk.isEnabledWith(map[string]any{"symphony": map[string]any{"enabled": true}}) {
		t.Fatal("enabled=true 应开启")
	}
}

// TestSymphonyToolkit_GetTools_禁用返回空 未启用不给工具（Python get_tools :330-332）。
func TestSymphonyToolkit_GetTools_禁用返回空(t *testing.T) {
	tk := &SymphonyToolkit{}
	if got := tk.GetTools(context.Background(), map[string]any{}); len(got) != 0 {
		t.Fatalf("禁用应空: %d", len(got))
	}
}

// TestSymphonyToolkit_GetTools_工具卡三件 启用后三工具卡名称对齐
// （Python make_tool :334-355 与三工具定义 :357-427）。
func TestSymphonyToolkit_GetTools_工具卡三件(t *testing.T) {
	tk := &SymphonyToolkit{}
	got := tk.GetTools(context.Background(), map[string]any{"symphony": map[string]any{"enabled": true}})
	if len(got) != 3 {
		t.Fatalf("应三工具: %d", len(got))
	}
	names := map[string]bool{}
	for _, tl := range got {
		names[tl.Card().Name] = true
	}
	for _, want := range []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"} {
		if !names[want] {
			t.Fatalf("缺工具 %s", want)
		}
	}
	// compose 卡：description 逐字含关键指引；refresh/compose 挂 resilience timeout_s=None
	for _, tl := range got {
		switch tl.Card().Name {
		case "symphony_compose_graph":
			desc := tl.Card().Description
			for _, frag := range []string{"candidate_skill_ids", "graph_build_timeout", "manual_graph_build", "SKILL.md"} {
				if !strings.Contains(desc, frag) {
					t.Fatalf("compose 描述缺 %q", frag)
				}
			}
			if tl.Card().Properties["resilience"] == nil {
				t.Fatal("compose 应挂 resilience timeout_s=None")
			}
		case "symphony_refresh_graph":
			if tl.Card().Properties["resilience"] == nil {
				t.Fatal("refresh 应挂 resilience timeout_s=None")
			}
		case "symphony_read_graph":
			if tl.Card().Properties["resilience"] != nil {
				t.Fatal("read 不应挂 resilience")
			}
		}
	}
}

// TestSymphonyToolkit_Plan_禁用直接返回禁用payload（Python plan :297-300）。
func TestSymphonyToolkit_Plan_禁用直接返回禁用payload(t *testing.T) {
	tk := &SymphonyToolkit{}
	got := tk.Plan(context.Background(), "q", "", nil)
	if got["disabled"] != true || got["method"] != "symphony_compose_graph" {
		t.Fatalf("禁用应返回禁用 payload: %v", got)
	}
}

// TestSymphonyToolkit_GraphStatus_禁用（Python graph_status :159-162）。
func TestSymphonyToolkit_GraphStatus_禁用(t *testing.T) {
	tk := &SymphonyToolkit{}
	got := tk.GraphStatus(context.Background())
	if got["disabled"] != true || got["method"] != "symphony_read_graph" {
		t.Fatalf("禁用应返回禁用 payload: %v", got)
	}
}

// TestSymphonyToolkit_RefreshGraph_禁用（Python refresh_graph :164-166）。
func TestSymphonyToolkit_RefreshGraph_禁用(t *testing.T) {
	tk := &SymphonyToolkit{}
	got := tk.RefreshGraph(context.Background())
	if got["disabled"] != true || got["method"] != "symphony_refresh_graph" {
		t.Fatalf("禁用应返回禁用 payload: %v", got)
	}
}

// TestSymphonyToolAdapter_composeCoerce compose 工具 Invoke 入口先 coerce
// （Python _ComposeGraphLocalFunction.invoke :50-52）。
func TestSymphonyToolAdapter_composeCoerce(t *testing.T) {
	tk := &SymphonyToolkit{}
	toolList := tk.GetTools(context.Background(), map[string]any{"symphony": map[string]any{"enabled": true}})
	var composeTool tool.Tool
	for _, tl := range toolList {
		if tl.Card().Name == "symphony_compose_graph" {
			composeTool = tl
		}
	}
	if composeTool == nil {
		t.Fatal("缺 compose 工具")
	}
	// 服务未装配 → callService 报错分支返回 success=false detail；
	// coerce 已先行（JSON 字符串 candidate_skill_ids 不致破坏调用）
	got, err := composeTool.Invoke(context.Background(), map[string]any{
		"query": "q", "candidate_skill_ids": `["a"]`,
	})
	if err != nil {
		t.Fatalf("Invoke 不应报错: %v", err)
	}
	if got["success"] != false || got["detail"] == nil {
		t.Fatalf("服务缺失应失败 detail: %v", got)
	}
}

// sameMap 判两 map 同一实例（指针等价）。
func sameMap(a, b any) bool {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if va.Kind() != reflect.Map || vb.Kind() != reflect.Map {
		return false
	}
	return va.Pointer() == vb.Pointer()
}

// TestGetSetSwarmSymphonyService 进程级单例注入/取回/重置（service.py:1246-1257）。
func TestGetSetSwarmSymphonyService(t *testing.T) {
	svc := swarmsymphony.NewSwarmSymphonyService()
	SetSwarmSymphonyService(svc)
	if GetSwarmSymphonyService() != svc {
		t.Fatal("应取回注入实例")
	}
	SetSwarmSymphonyService(nil)
	if GetSwarmSymphonyService() == svc {
		t.Fatal("重置后应懒建新实例")
	}
}

// TestSymphonyToolkit_GetTools_卡片ID稳定为工具名 Python make_tool 使用
// ToolCard(id=name, name=name)；Go 必须稳定，供冷/热注册按 ID 幂等判重。
func TestSymphonyToolkit_GetTools_卡片ID稳定为工具名(t *testing.T) {
	tk := &SymphonyToolkit{}
	cfg := map[string]any{"symphony": map[string]any{"enabled": true}}
	first := tk.GetTools(context.Background(), cfg)
	second := tk.GetTools(context.Background(), cfg)
	if len(first) != 3 || len(second) != 3 {
		t.Fatalf("应三工具: first=%d second=%d", len(first), len(second))
	}
	for i := range first {
		want := first[i].Card().Name
		if first[i].Card().ID != want || second[i].Card().ID != want {
			t.Fatalf("卡片 ID 应稳定为 %q，实际 first=%q second=%q",
				want, first[i].Card().ID, second[i].Card().ID)
		}
	}
}
