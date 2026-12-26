package evolution

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// ──────────────────────────── 非导出函数（测试助手） ────────────────────────────

// spanSpec 测试 span 规格。
type spanSpec struct {
	name      string
	spanID    string
	parent    string
	startTime int64
	endTime   int64
	attrs     map[string]any
}

// makeContinuity 构造单段真实 Trajectory（builder 真链，禁替身）。
func makeContinuity(t *testing.T, index int, traceID string, spans []spanSpec) SymphonyContinuity {
	t.Helper()
	trajectoryID := "traj-1"
	builder, err := trajectory.NewTrajectoryBuilder("sess-1", "test", nil, nil, nil, nil, 0, &trajectoryID, &traceID)
	if err != nil {
		t.Fatalf("构造 builder: %v", err)
	}
	for _, spec := range spans {
		span := map[string]any{
			"name":              spec.name,
			"traceId":           traceID,
			"spanId":            spec.spanID,
			"startTimeUnixNano": spec.startTime,
			"endTimeUnixNano":   spec.endTime,
		}
		if spec.parent != "" {
			span["parentSpanId"] = spec.parent
		}
		if spec.attrs != nil {
			attributes := map[string]any{}
			for key, value := range spec.attrs {
				attributes[key] = value
			}
			span["attributes"] = attributes
		}
		if err := builder.RecordSpan(span); err != nil {
			t.Fatalf("RecordSpan(%s): %v", spec.spanID, err)
		}
	}
	traj, err := builder.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return SymphonyContinuity{Index: index, Trajectory: traj}
}

// skillSpanSpec skill_tool 成功调用 span 规格。
func skillSpanSpec(spanID, parent, skillName string, start int64) spanSpec {
	return spanSpec{
		name: "tool.skill", spanID: spanID, parent: parent,
		startTime: start, endTime: start + 100,
		attrs: map[string]any{
			obs.GenAIToolName:          "skill_tool",
			obs.GenAIToolCallID:        "call-" + spanID,
			obs.GenAIToolCallArguments: `[[{"skill_name": "` + skillName + `"}], {}]`,
			obs.GenAIToolCallResult:    `{"success": true}`,
		},
	}
}

// skillFragmentsOf 过滤出 skill 片段。
func skillFragmentsOf(fragments []SymphonyExecutionFragment) []SymphonyExecutionFragment {
	result := []SymphonyExecutionFragment{}
	for _, fragment := range fragments {
		if fragment.CapabilityType == "skill" {
			result = append(result, fragment)
		}
	}
	return result
}

// ──────────────────────────── 测试 ────────────────────────────

// TestProjectSymphonyExecutionFragments_Skill片段投影 单个成功 skill 调用 → 1 片段。
func TestProjectSymphonyExecutionFragments_Skill片段投影(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-1", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 1000},
		skillSpanSpec("skill-1", "root", "excel分析", 100),
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	skillFragments := skillFragmentsOf(fragments)
	if len(skillFragments) != 1 {
		t.Fatalf("want 1 skill fragment, got %d: %+v", len(skillFragments), fragments)
	}
	fragment := skillFragments[0]
	if fragment.CapabilityName != "excel分析" {
		t.Fatalf("skill name: %s", fragment.CapabilityName)
	}
	if fragment.AnchorSpanID != "skill-1" || fragment.ContinuityIndex != 0 {
		t.Fatalf("anchor/continuity: %+v", fragment)
	}
	if fragment.FragmentID != "trace-1:0:skill:skill-1" {
		t.Fatalf("fragment_id: %s", fragment.FragmentID)
	}
	if len(fragment.SpanIDs) == 0 {
		t.Fatalf("span_ids 空")
	}
}

// TestProjectSymphonyExecutionFragments_父环整段拒收 父环 → 返回空。
func TestProjectSymphonyExecutionFragments_父环整段拒收(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-cyc", []spanSpec{
		{name: "agent.root", spanID: "a", parent: "b", startTime: 0, endTime: 10},
		{name: "agent.root", spanID: "b", parent: "a", startTime: 0, endTime: 10},
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	if len(fragments) != 0 {
		t.Fatalf("父环应整段拒收，got %+v", fragments)
	}
}

// TestProjectSymphonyExecutionFragments_工具片段 普通工具 → tool 片段。
func TestProjectSymphonyExecutionFragments_工具片段(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-tool", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 1000},
		{
			name: "tool.shell", spanID: "tool-1", parent: "root",
			startTime: 100, endTime: 200,
			attrs: map[string]any{
				obs.GenAIToolName:          "run_command",
				obs.GenAIToolCallID:        "call-1",
				obs.GenAIToolCallArguments: `{"command": "ls"}`,
			},
		},
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	if len(fragments) != 1 {
		t.Fatalf("want 1 tool fragment, got %+v", fragments)
	}
	if fragments[0].CapabilityType != "tool" || fragments[0].CapabilityName != "run_command" {
		t.Fatalf("tool fragment: %+v", fragments[0])
	}
	if len(fragments[0].SpanIDs) != 1 || fragments[0].SpanIDs[0] != "tool-1" {
		t.Fatalf("tool span_ids: %+v", fragments[0])
	}
}

// TestProjectSymphonyExecutionFragments_Compose工具排除 compose/skill 工具不产 tool 片段。
func TestProjectSymphonyExecutionFragments_Compose工具排除(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-exclude", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 1000},
		{
			name: "tool.compose", spanID: "compose-1", parent: "root",
			startTime: 100, endTime: 200,
			attrs: map[string]any{
				obs.GenAIToolName:          "symphony_compose_graph",
				obs.GenAIToolCallArguments: `{}`,
			},
		},
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	for _, fragment := range fragments {
		if fragment.CapabilityType == "tool" && fragment.AnchorSpanID == "compose-1" {
			t.Fatalf("compose 工具不应产片段: %+v", fragments)
		}
	}
}

// TestProjectSymphonyExecutionFragments_连续同名技能去重 连续两次同名 skill 调用只留首个锚。
func TestProjectSymphonyExecutionFragments_连续同名技能去重(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-dup", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 2000},
		skillSpanSpec("skill-1", "root", "excel分析", 100),
		skillSpanSpec("skill-2", "root", "excel分析", 400),
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	skillFragments := skillFragmentsOf(fragments)
	if len(skillFragments) != 1 {
		t.Fatalf("连续同名调用应去重为 1 片段, got %d", len(skillFragments))
	}
	if skillFragments[0].AnchorSpanID != "skill-1" {
		t.Fatalf("应保留首个锚: %+v", skillFragments[0])
	}
}

// TestProjectSymphonyExecutionFragments_多段续跑 两段 continuity 各自独立投影。
func TestProjectSymphonyExecutionFragments_多段续跑(t *testing.T) {
	first := makeContinuity(t, 0, "trace-r1", []spanSpec{
		{name: "agent.root", spanID: "r1-root", startTime: 0, endTime: 1000},
		skillSpanSpec("r1-skill", "r1-root", "excel分析", 100),
	})
	second := makeContinuity(t, 1, "trace-r2", []spanSpec{
		{name: "agent.root", spanID: "r2-root", startTime: 2000, endTime: 3000},
		skillSpanSpec("r2-skill", "r2-root", "图表生成", 2100),
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{first, second}, false)
	skillFragments := skillFragmentsOf(fragments)
	if len(skillFragments) != 2 {
		t.Fatalf("两段各 1 片段, got %d", len(skillFragments))
	}
	if skillFragments[0].ContinuityIndex != 0 || skillFragments[1].ContinuityIndex != 1 {
		t.Fatalf("continuity index: %+v", skillFragments)
	}
}

// TestProjectSymphonyExecutionFragments_成员投影 team_members_only 只投影成员 agent。
func TestProjectSymphonyExecutionFragments_成员投影(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-team", []spanSpec{
		{name: "agent.leader", spanID: "leader", startTime: 0, endTime: 1000},
		{
			name: "agent.worker", spanID: "member-1", parent: "leader",
			startTime: 100, endTime: 500,
			attrs: map[string]any{obs.ATMemberName: "worker"},
		},
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, true)
	if len(fragments) != 1 {
		t.Fatalf("want 1 member fragment, got %+v", fragments)
	}
	if fragments[0].CapabilityType != "subagent" || fragments[0].CapabilityName != "worker" {
		t.Fatalf("member fragment: %+v", fragments[0])
	}
}

// TestShellCommandSegments 引号感知切分。
func TestShellCommandSegments(t *testing.T) {
	value := `cd /a && echo "x && y" ; ls || cd 'b' && ./scripts/run.sh`
	segments := shellCommandSegments(value)
	if len(segments) != 5 {
		t.Fatalf("want 5 segments, got %d: %+v", len(segments), segments)
	}
	if segments[1].command != `echo "x && y"` {
		t.Fatalf("引号内边界不应切分: %q", segments[1].command)
	}
	if segments[0].operator != nil {
		t.Fatalf("首段无算子: %+v", segments[0])
	}
	if segments[3].operator == nil || *segments[3].operator != "||" {
		t.Fatalf("第4段算子应为 ||: %+v", segments[3])
	}
}

// TestShellCDDirectory cd 解析变体。
func TestShellCDDirectory(t *testing.T) {
	cases := []struct {
		command string
		want    string
	}{
		{"cd /tmp/x", "/tmp/x"},
		{"cd -- /tmp/x", "/tmp/x"},
		{`cd "/a b"`, "/a b"},
		{"cd 'b'", "b"},
		{"echo cd /tmp/x", ""},
	}
	for _, item := range cases {
		got := shellCDDirectory(item.command)
		if item.want == "" {
			if got != nil {
				t.Fatalf("%s: 应为 nil, got %v", item.command, *got)
			}
			continue
		}
		if got == nil || *got != item.want {
			t.Fatalf("%s: want %s, got %v", item.command, item.want, got)
		}
	}
}

// TestReferencesRelativeSkillScript_ShellCd作用域 相对脚本经 cd 目录归属技能。
func TestReferencesRelativeSkillScript_ShellCd作用域(t *testing.T) {
	value := `cd /skills/excel分析 && bash scripts/run.sh`
	if !referencesRelativeSkillScript(value, "excel分析") {
		t.Fatalf("cd 作用域下相对脚本应归属技能")
	}
	if referencesRelativeSkillScript(value, "其他技能") {
		t.Fatalf("不相关技能不应命中")
	}
}

// TestReferencesSkillScriptPath_绝对路径 绝对引用与禁止前缀。
func TestReferencesSkillScriptPath_绝对路径(t *testing.T) {
	if !referencesSkillScriptPath("cat /x/excel分析/scripts/run.sh", "excel分析") {
		t.Fatalf("绝对脚本引用应命中")
	}
	if referencesSkillScriptPath("cat my-excel分析/scripts/run.sh", "excel分析") {
		t.Fatalf("前缀字符应排除")
	}
}

// TestExplicitSuccess 结构化与文本两形态。
func TestExplicitSuccess(t *testing.T) {
	if !explicitSuccess(map[string]any{"success": true, "error": nil}) {
		t.Fatalf("结构化成功应真")
	}
	if explicitSuccess(map[string]any{"success": true, "error": "boom"}) {
		t.Fatalf("带 error 应假")
	}
	if !explicitSuccess(`{"success": true}`) {
		t.Fatalf("JSON 文本成功应真")
	}
	if !explicitSuccess("status ok, success = true") {
		t.Fatalf("文本 success=true 应真")
	}
	if explicitSuccess("success = false") {
		t.Fatalf("false 应假")
	}
}

// TestToolInputMapping 二元信封与直接映射。
func TestToolInputMapping(t *testing.T) {
	if inputs := toolInputMapping(`[[{"skill_name": "a"}], {}]`, "skill_name"); inputs == nil || inputs["skill_name"] != "a" {
		t.Fatalf("位置参数信封: %+v", inputs)
	}
	if inputs := toolInputMapping(`[[], {"skill_name": "b"}]`, "skill_name"); inputs == nil || inputs["skill_name"] != "b" {
		t.Fatalf("kwargs 信封: %+v", inputs)
	}
	if inputs := toolInputMapping(`{"skill_name": "c"}`, "skill_name"); inputs == nil {
		t.Fatalf("直接映射: %+v", inputs)
	}
	if toolInputMapping(`[["x"], {}]`, "skill_name") != nil {
		t.Fatalf("无名位置参数不冒充具名入参")
	}
}

// TestAuthoritativeTruncatedSuccess 权威截断前缀信任。
func TestAuthoritativeTruncatedSuccess(t *testing.T) {
	span := map[string]any{
		"status": map[string]any{"code": "1"},
		"attributes": map[string]any{
			obs.UCToolAuthoritative: true,
		},
	}
	value := `{"success": true, "data": ...<truncated 10 chars>`
	if !authoritativeTruncatedSuccess(span, value) {
		t.Fatalf("权威 OK span 截断前缀应真")
	}
	if authoritativeTruncatedSuccess(map[string]any{}, value) {
		t.Fatalf("无权威标记应假")
	}
}

// TestCanonicalToolName 规范化变体。
func TestCanonicalToolName(t *testing.T) {
	if got := canonicalToolName("Tool.Run-Command"); got != "run_command" {
		t.Fatalf("got %s", got)
	}
	if got := canonicalToolName(nil); got != "" {
		t.Fatalf("nil → 空, got %s", got)
	}
}

// TestProjectSymphonyExecutionFragments_显式脚本归属 命令点名技能脚本 → 显式窗口路径。
func TestProjectSymphonyExecutionFragments_显式脚本归属(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-explicit", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 3000},
		skillSpanSpec("skill-a", "root", "技能甲", 100),
		skillSpanSpec("skill-b", "root", "技能乙", 400),
		{
			name: "tool.shell", spanID: "cmd-1", parent: "root",
			startTime: 700, endTime: 800,
			attrs: map[string]any{
				obs.GenAIToolName:          "run_command",
				obs.GenAIToolCallArguments: `{"command": "cat /skills/技能甲/scripts/run.sh"}`,
			},
		},
	})
	fragments := ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false)
	skillFragments := skillFragmentsOf(fragments)
	if len(skillFragments) != 2 {
		t.Fatalf("want 2 skill fragments, got %+v", skillFragments)
	}
	// 技能甲的窗口应包含 cmd-1（显式脚本归属）；技能乙的窗口不应包含。
	byName := map[string]SymphonyExecutionFragment{}
	for _, fragment := range skillFragments {
		byName[fragment.CapabilityName] = fragment
	}
	aWindow, bWindow := byName["技能甲"].SpanIDs, byName["技能乙"].SpanIDs
	hasCmd := func(ids []string) bool {
		for _, id := range ids {
			if id == "cmd-1" {
				return true
			}
		}
		return false
	}
	if !hasCmd(aWindow) {
		t.Fatalf("技能甲窗口应含显式脚本命令: %v", aWindow)
	}
	if hasCmd(bWindow) {
		t.Fatalf("技能乙窗口不应含他人脚本命令: %v", bWindow)
	}
}

// TestTraceTextValues 文本叶值提取。
func TestTraceTextValues(t *testing.T) {
	if values := traceTextValues(`{"a": "x", "b": ["y", {"c": "z"}]}`); len(values) != 3 {
		t.Fatalf("want 3 leaves, got %v", values)
	}
	if values := traceTextValues("plain"); len(values) != 1 || values[0] != "plain" {
		t.Fatalf("纯文本: %v", values)
	}
	if values := traceTextValues(42); len(values) != 0 {
		t.Fatalf("非文本应空: %v", values)
	}
}

// TestMatchObservabilityTruncatedSuffix 截断后缀匹配。
func TestMatchObservabilityTruncatedSuffix(t *testing.T) {
	if !matchObservabilityTruncatedSuffix("data...<truncated 10 chars>") {
		t.Fatalf("标准截断后缀应命中")
	}
	if matchObservabilityTruncatedSuffix("data...<truncated 0 chars>") {
		t.Fatalf("零计数应不命中")
	}
	if matchObservabilityTruncatedSuffix("plain") {
		t.Fatalf("无后缀应不命中")
	}
}
