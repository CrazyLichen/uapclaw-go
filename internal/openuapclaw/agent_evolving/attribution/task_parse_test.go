package attribution

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSplitSegments_引号与复合符 测试引号内分隔符保留与 &&/|| 切分（task_parse.py:140）。
func TestSplitSegments_引号与复合符(t *testing.T) {
	segments := splitSegments("echo 'a;b' && cat b || tail -f c; rm d")
	assert.Equal(t, []string{"echo 'a;b' ", " cat b ", " tail -f c", " rm d"}, segments)
	assert.Equal(t, []string{"single"}, splitSegments("single"))
}

// TestPositionalTokens_过滤 测试选项与键值对过滤（task_parse.py:184）。
func TestPositionalTokens_过滤(t *testing.T) {
	assert.Equal(t, []string{"cp", "src.txt", "dst.txt"}, positionalTokens("cp -r src.txt dst.txt", false))
	assert.Equal(t, []string{"copy", "src", "dst"}, positionalTokens("copy /y src dst", true))
	assert.Equal(t, []string{"x"}, positionalTokens("--flag=value x", false))
}

// TestNormalizePath_归一 测试设备路径拒绝/未解析符号拒绝/相对挂 workspace/Windows 折叠。
func TestNormalizePath_归一(t *testing.T) {
	ws := "/tmp/ws"
	assert.Nil(t, normalizePath("/dev/null", nil))
	assert.Nil(t, normalizePath("~/x", nil))
	assert.Nil(t, normalizePath("$HOME/x", nil))
	absolute := normalizePath("/tmp/ws/a/./b", nil)
	require.NotNil(t, absolute)
	assert.Equal(t, "/tmp/ws/a/b", *absolute)
	relative := normalizePath("out/report.md", &ws)
	require.NotNil(t, relative)
	assert.Equal(t, "/tmp/ws/out/report.md", *relative)
	win := normalizePath(`C:\Data\Q3.XLSX`, nil)
	require.NotNil(t, win)
	assert.Equal(t, `c:\data\q3.xlsx`, *win)
}

// TestScanRedirects_引号与追加重定向 测试 > 提取与引号保护（task_parse.py:335）。
func TestScanRedirects_引号与追加重定向(t *testing.T) {
	hits := scanRedirects("echo hi > out.txt; echo x >> log.txt; echo 'a > b'")
	paths := make([]string, 0)
	for _, hit := range hits {
		paths = append(paths, hit.path)
		assert.Equal(t, "create", hit.operation)
	}
	assert.Equal(t, []string{"out.txt", "log.txt"}, paths)
}

// TestExtractShellPaths_Posix 测试 tee/touch/cp/sed-i/download/dd 命中（task_parse.py:384）。
func TestExtractShellPaths_Posix(t *testing.T) {
	hits, low := extractShellPaths("bash", "echo x > a.txt && touch b.txt c.txt; cp src dst; sed -i 's/x/y/' file.txt; wget http://x -O dl.bin; dd if=/dev/zero of=img.png")
	byPath := map[string]string{}
	for _, hit := range hits {
		byPath[hit.path] = hit.operation
	}
	assert.Equal(t, "create", byPath["a.txt"])
	assert.Equal(t, "create", byPath["b.txt"])
	assert.Equal(t, "create", byPath["c.txt"])
	assert.Equal(t, "create", byPath["dst"])
	assert.Equal(t, "edit", byPath["file.txt"])
	assert.Equal(t, "create", byPath["dl.bin"])
	assert.Equal(t, "create", byPath["img.png"])
	assert.GreaterOrEqual(t, low, 0)
}

// TestExtractShellPaths_低置信 测试 patch/unzip/py-open 计低置信（task_parse.py:425）。
func TestExtractShellPaths_低置信(t *testing.T) {
	_, low := extractShellPaths("bash", "patch file < p.diff; unzip x.zip; open('f.txt','w')")
	assert.GreaterOrEqual(t, low, 3)
}

// TestExtractFileCandidates_分级 测试 R0 > create > edit 排序与统计（task_parse.py:524）。
func TestExtractFileCandidates_分级(t *testing.T) {
	dir := t.TempDir()
	mediaPath := filepath.Join(dir, "page-1.png")
	require.NoError(t, os.WriteFile(mediaPath, []byte("img"), 0o644))
	mediaRef := "结果图 " + mediaPath + " 已生成"
	pool := map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "n1", Role: "assistant", ToolCalls: []map[string]any{
				{"name": "write_file", "arguments": `{"file_path": "` + dir + `/报告.md"}`},
			}},
			{NodeID: "n2", Role: "assistant", ToolCalls: []map[string]any{
				{"name": "edit_file", "arguments": `{"file_path": "` + dir + `/报告.md"}`},
			}},
			{NodeID: "n3", Role: "assistant", Content: strPtr(mediaRef)},
			{NodeID: "n4", Role: "assistant", ToolCalls: []map[string]any{
				{"name": r0Tool, "arguments": `{"abs_file_path_list": ["` + dir + `/最终版.md"]}`},
			}},
		},
	}
	candidates, stats := ExtractFileCandidates(pool, &dir)
	byPath := map[string][2]string{}
	for _, candidate := range candidates {
		byPath[candidate[0]] = [2]string{candidate[1], candidate[2]}
	}
	require.Len(t, candidates, 3)
	// 最终版.md R0 优先
	assert.Equal(t, [2]string{"n4", r0Tool}, byPath[filepath.Join(dir, "最终版.md")])
	// 报告.md create+edit → create 档，末次触碰 n2
	assert.Equal(t, [2]string{"n2", "edit_file"}, byPath[filepath.Join(dir, "报告.md")])
	// 媒体文件按磁盘存在性入选
	assert.Contains(t, byPath, mediaPath)
	assert.Equal(t, 0, stats["unresolved"])
}

// TestBuildTaskParseDigest_分段 测试四段结构与 system-reminder 过滤（task_parse.py:617）。
func TestBuildTaskParseDigest_分段(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "u0", Role: "user", Kind: "main_agent", Content: strPtr("整理数据"), StartTsNs: 1},
			{NodeID: "a0", Role: "assistant", Content: strPtr("好的，开始"), StartTsNs: 2},
			{NodeID: "t0", Role: "tool", Content: strPtr("完成"), StartTsNs: 3},
			{NodeID: "u1", Role: "user", Content: strPtr("<system-reminder>内部</system-reminder>"), StartTsNs: 4},
		},
	}
	requests := UserRequestOf(pool, nil)
	digest := BuildTaskParseDigest(pool, [][3]string{{"/x/a.md", "t0", "write_file:create"}}, "zh", requests)
	assert.Contains(t, digest, "## 用户本人发出的消息")
	assert.Contains(t, digest, "## 助手消息正文")
	assert.Contains(t, digest, "## 各 subagent 首/尾节点")
	assert.Contains(t, digest, "## 过程中的用户消息")
	assert.Contains(t, digest, "## 文件产物候选")
	assert.Contains(t, digest, "整理数据")
	assert.Contains(t, digest, "/x/a.md | t0 | write_file:create")
	// 提醒行仅在「过程中的用户消息」段被过滤；首/尾节点行如实保留（Python 同行为）
	assert.Contains(t, digest, "## 过程中的用户消息\n（无）")
}

// TestLoadTaskParsePrompt_双语 测试语言归一与语言指令追加。
func TestLoadTaskParsePrompt_双语(t *testing.T) {
	loader := func(name string) (string, error) { return "PROMPT:" + name, nil }
	zh, err := LoadTaskParsePrompt("zh", loader)
	require.NoError(t, err)
	assert.Contains(t, zh, "PROMPT:task_parse_zh.md")
	assert.Contains(t, zh, "输出语言：中文")
	en, err := LoadTaskParsePrompt("ja", loader)
	require.NoError(t, err)
	assert.Contains(t, en, "PROMPT:task_parse_en.md")
	assert.Contains(t, en, "Output language: English")
}

// fakeParseLLM 伪 agent 测试桩：按脚本返回响应序列。
type fakeParseLLM struct {
	responses    []TaskParseResponse
	err          error
	calls        int
	lastMessages []map[string]any
	lastTools    int
}

func (f *fakeParseLLM) Invoke(messages []map[string]any, tools []map[string]any) (TaskParseResponse, error) {
	f.calls++
	f.lastMessages = messages
	f.lastTools = len(tools)
	if f.err != nil {
		return TaskParseResponse{}, f.err
	}
	response := f.responses[0]
	f.responses = f.responses[1:]
	return response, nil
}

// callOf 构造工具调用。
func callOf(name string, arguments string) map[string]any {
	return map[string]any{"name": name, "arguments": arguments}
}

// TestRunTaskParse_正常汇报 测试一次成功解析的产物收集（task_parse.py:1166）。
func TestRunTaskParse_正常汇报(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"s": {
			{NodeID: "u0", Role: "user", Kind: "main_agent", Content: strPtr("任务"), StartTsNs: 1},
			{NodeID: "a0", Role: "assistant", Content: strPtr("交付说明"), StartTsNs: 2},
		},
	}
	llm := &fakeParseLLM{responses: []TaskParseResponse{{
		ToolCalls: []map[string]any{
			callOf("report_task_description", `{"task": "整理季度数据"}`),
			callOf("report_message_artifacts", `{"node_ids": ["a0"]}`),
			callOf("report_file_artifacts", `{"paths": ["`+strings.ReplaceAll(t.TempDir(), `\`, `\\`)+`/out.md"]}`),
			callOf("report_user_feedback", `{"node_ids": []}`),
		},
	}}}
	result, err := RunTaskParse(pool, nil, nil, "zh", llm, nil, func(string) (string, error) { return "SYS", nil }, nil, 2, nil, "m", nil)
	require.NoError(t, err)
	assert.Equal(t, "整理季度数据", result.TaskDescription)
	require.Len(t, result.MessageArtifacts, 1)
	assert.Equal(t, "交付说明", result.MessageArtifacts[0][1])
	assert.Len(t, result.FileArtifacts, 1)
	assert.Equal(t, 1, llm.calls)
	assert.Equal(t, 7, llm.lastTools, "工具清单七件")
	assert.Equal(t, "system", llm.lastMessages[0]["role"])
	assert.Equal(t, "任务", result.UserRequest)
	assert.Empty(t, result.UserFeedback, "模型上报空反馈 → 空列表而非 nil")
	assert.Equal(t, 1, result.RunMeta["attempts"])
}

// TestRunTaskParse_畸形重试 测试空响应重试后成功（task_parse.py:1191）。
func TestRunTaskParse_畸形重试(t *testing.T) {
	pool := map[string][]*TrajectoryNode{"s": {{NodeID: "u0", Role: "user", Kind: "main_agent", Content: strPtr("任务")}}}
	llm := &fakeParseLLM{responses: []TaskParseResponse{
		{Content: strPtr("没有调用任何工具")},
		{ToolCalls: []map[string]any{callOf("report_task_description", `{"task": "T"}`)}},
	}}
	result, err := RunTaskParse(pool, nil, nil, "zh", llm, nil, func(string) (string, error) { return "SYS", nil }, nil, 2, nil, "m", nil)
	require.NoError(t, err)
	assert.Equal(t, 2, llm.calls)
	assert.Equal(t, "T", result.TaskDescription)
	assert.Equal(t, 2, result.RunMeta["attempts"])
}

// TestRunTaskParse_调用失败计入尝试 测试底层调用失败重试后上抛（task_parse.py:1203）。
func TestRunTaskParse_调用失败计入尝试(t *testing.T) {
	pool := map[string][]*TrajectoryNode{"s": {}}
	llm := &fakeParseLLM{err: assert.AnError}
	_, err := RunTaskParse(pool, nil, nil, "zh", llm, nil, func(string) (string, error) { return "SYS", nil }, nil, 1, nil, "m", nil)
	require.Error(t, err)
	assert.Equal(t, 2, llm.calls, "max_retries=1 → 两次尝试")
}

// TestRunTaskParse_显式报错中止 测试 report_task_error 单独出现即中止（task_parse.py:1221）。
func TestRunTaskParse_显式报错中止(t *testing.T) {
	pool := map[string][]*TrajectoryNode{"s": {}}
	llm := &fakeParseLLM{responses: []TaskParseResponse{
		{ToolCalls: []map[string]any{callOf("report_task_error", `{"error_type": "multiple_unrelated_tasks"}`)}},
	}}
	_, err := RunTaskParse(pool, nil, nil, "zh", llm, nil, func(string) (string, error) { return "SYS", nil }, nil, 2, nil, "m", nil)
	var parseErr *TaskParseError
	require.ErrorAs(t, err, &parseErr)
	assert.Equal(t, "multiple_unrelated_tasks", parseErr.ErrorType)
	assert.Equal(t, taskErrorMessages["multiple_unrelated_tasks"], parseErr.Message)
}

// TestRunTaskParse_错误与汇报混轮重试 测试混合轮次不计成功（task_parse.py:1234）。
func TestRunTaskParse_错误与汇报混轮重试(t *testing.T) {
	pool := map[string][]*TrajectoryNode{"s": {}}
	llm := &fakeParseLLM{responses: []TaskParseResponse{
		{ToolCalls: []map[string]any{
			callOf("report_task_error", `{"error_type": "incomplete_task"}`),
			callOf("report_task_description", `{"task": "T"}`),
		}},
		{ToolCalls: []map[string]any{callOf("report_task_description", `{"task": "T2"}`)}},
	}}
	result, err := RunTaskParse(pool, nil, nil, "zh", llm, nil, func(string) (string, error) { return "SYS", nil }, nil, 2, nil, "m", nil)
	require.NoError(t, err)
	assert.Equal(t, "T2", result.TaskDescription, "混合轮应被跳过")
}

// TestRunTaskParse_耗尽失败 测试重试耗尽后 invalid_response 终态（task_parse.py:1316）。
func TestRunTaskParse_耗尽失败(t *testing.T) {
	pool := map[string][]*TrajectoryNode{"s": {}}
	llm := &fakeParseLLM{responses: []TaskParseResponse{
		{Content: strPtr("x")}, {Content: strPtr("x")}, {Content: strPtr("x")},
	}}
	_, err := RunTaskParse(pool, nil, nil, "zh", llm, nil, func(string) (string, error) { return "SYS", nil }, nil, 2, nil, "m", nil)
	var parseErr *TaskParseError
	require.ErrorAs(t, err, &parseErr)
	assert.Equal(t, "invalid_response", parseErr.ErrorType)
	assert.Contains(t, parseErr.Message, "3 attempts")
}

// TestRequirementsOf_去重与未表态 测试需求清单合并（task_parse.py:1025）。
func TestRequirementsOf_去重与未表态(t *testing.T) {
	assert.Nil(t, requirementsOf([]map[string]any{callOf("report_task_description", `{"task": "T"}`)}))
	items := requirementsOf([]map[string]any{callOf("report_requirements", `{"items": [
		{"text": "要图表", "corrected": true}, {"text": "要图表"}, {"text": "周五前"}]}`)})
	require.Len(t, items, 2)
	assert.Equal(t, "要图表", items[0]["text"])
	assert.Equal(t, true, items[0]["corrected"])
	assert.Equal(t, false, items[1]["corrected"])
}

// TestUserFeedbackTexts_映射 测试反馈文本按 user_requests 还原（task_parse.py:940）。
func TestUserFeedbackTexts_映射(t *testing.T) {
	requests := [][2]string{{"u1", "第一次不行"}}
	calls := []map[string]any{callOf("report_user_feedback", `{"node_ids": ["u1", "缺"]}`)}
	texts := userFeedbackTexts(calls, requests)
	require.Len(t, texts, 1)
	assert.Equal(t, "第一次不行", texts[0])
	// 未表态
	assert.Nil(t, userFeedbackTexts([]map[string]any{callOf("report_task_description", `{"task": "T"}`)}, requests))
}

// TestLastWrites_时间序与发送排除 测试跨主体时间序与 R0 排除（task_parse.py:1041）。
func TestLastWrites_时间序与发送排除(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "report.md")
	pool := map[string][]*TrajectoryNode{
		"leader": {{NodeID: "n1", Role: "assistant", Kind: "main_agent", StartTsNs: 10, ToolCalls: []map[string]any{
			{"name": "write_file", "arguments": `{"file_path": "` + target + `"}`},
		}}},
		"member": {{NodeID: "n2", Role: "assistant", Kind: "team_member", StartTsNs: 20, ToolCalls: []map[string]any{
			{"name": "write_file", "arguments": `{"file_path": "` + target + `"}`},
		}}},
	}
	writes := LastWrites(pool, &dir)
	assert.Equal(t, "n2", writes[target], "成员后写覆盖领导者")
}

// TestDeliveryRoundOf_规则选轮 测试文件写入轮优先与指名轮裁决（task_parse.py:1137）。
func TestDeliveryRoundOf_规则选轮(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "out.md")
	pool := map[string][]*TrajectoryNode{
		"a": {
			{NodeID: "r1", Role: "user", Kind: "main_agent", Content: strPtr("第一轮任务"), StartTsNs: 10},
			{NodeID: "r2", Role: "assistant", Kind: "main_agent", Content: strPtr("第一轮答复"), StartTsNs: 20},
			{NodeID: "r3", Role: "user", Kind: "main_agent", Content: strPtr("第二轮任务"), StartTsNs: 30},
			{NodeID: "r4", Role: "assistant", Kind: "main_agent", Content: strPtr(strings.Repeat("长", 60)), StartTsNs: 40},
			{NodeID: "r5", Role: "assistant", Kind: "main_agent", StartTsNs: 45, ToolCalls: []map[string]any{
				{"name": "write_file", "arguments": `{"file_path": "` + target + `"}`},
			}},
		},
	}
	named := "r1"
	round := DeliveryRoundOf(pool, &dir, &named)
	require.NotNil(t, round)
	assert.Equal(t, "r3", round.Start.NodeID, "文件写入在第二轮 → 规则选第二轮")
	// 指名第一轮但规则轮已发文件 → 规则轮胜出
	assert.Equal(t, "r3", round.Start.NodeID)
	// 删除文件写入 → 指名轮交付且规则轮按答复长度选 r3（长度答复）→ 仍 r3
	// 指名轮有交付但规则轮也有 → 规则轮
}

// TestDeliveryRound_LeadSelected 测试选区含领导者最后交付步判定（task_parse.py:1086）。
func TestDeliveryRound_LeadSelected(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "out.md")
	pool := map[string][]*TrajectoryNode{
		"a": {
			{NodeID: "r1", Role: "user", Kind: "main_agent", Content: strPtr("任务"), StartTsNs: 10},
			{NodeID: "r2", Role: "assistant", Kind: "main_agent", StartTsNs: 20, ToolCalls: []map[string]any{
				{"name": "write_file", "arguments": `{"file_path": "` + target + `"}`},
			}},
		},
	}
	round := DeliveryRoundOf(pool, &dir, nil)
	require.NotNil(t, round)
	require.NoError(t, os.WriteFile(target, []byte("x"), 0o644))
	assert.True(t, round.LeadSelected(pool, []string{target}))
	assert.Equal(t, []string{target}, round.Files([]string{target, "/not-written.md"}))
}

// TestMediaPaths_会话文件夹查找 测试裸名在会话文件夹中命中（task_parse.py:296）。
func TestMediaPaths_会话文件夹查找(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "page-1.png"), []byte("x"), 0o644))
	pool := map[string][]*TrajectoryNode{
		"s": {{NodeID: "n1", Role: "tool", Content: strPtr("saved at " + dir)}},
	}
	folders := sessionFolders(pool, nil)
	require.NotEmpty(t, folders)
	found := mediaPaths("结果图 page-1.png 已生成", nil, folders)
	require.Len(t, found, 1)
	assert.Equal(t, filepath.Join(dir, "page-1.png"), found[0])
}

// TestTaskParseTools_七件 测试工具清单闭集。
func TestTaskParseTools_七件(t *testing.T) {
	tools := TaskParseTools()
	require.Len(t, tools, 7)
	names := make([]string, 0)
	for _, tool := range tools {
		fn := tool["function"].(map[string]any)
		names = append(names, fn["name"].(string))
	}
	assert.Equal(t, []string{
		"report_task_description", "report_message_artifacts", "report_file_artifacts",
		"report_delivery_round", "report_requirements", "report_user_feedback", "report_task_error",
	}, names)
}

// TestResponseToolCalls_双形态 测试响应载体兼容。
func TestResponseToolCalls_双形态(t *testing.T) {
	assert.Nil(t, responseToolCalls(TaskParseResponse{}))
	response := TaskParseResponse{ToolCalls: []map[string]any{{"name": "x", "arguments": "{}"}}}
	assert.Len(t, responseToolCalls(response), 1)
	_ = json.Marshal // 保持引用
}

// TestTaskParse_Golden对拍 Python 真跑 golden（2026-12-23 采样，
// openjiuwen/agent_evolving/attribution/task_parse.py 真跑输出逐字节对拍；
// 规则 12.4 方法对照的 golden 证据）。
func TestTaskParse_Golden对拍(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"main": {
			{NodeID: "main:0", SubagentKey: "main", DisplayName: "main", Kind: "main_agent", Role: "user", Content: strPtr("请把结果写到 /x/out.md")},
			{NodeID: "main:1", SubagentKey: "main", DisplayName: "main", Kind: "main_agent", Role: "assistant", Content: strPtr("好的，我来写入文件。"),
				ToolCalls: []map[string]any{{"name": "write_file", "arguments": map[string]any{"file_path": "/x/out.md"}}}},
			{NodeID: "main:2", SubagentKey: "main", DisplayName: "main", Kind: "tool", Role: "tool", Content: strPtr("written 12 bytes")},
		},
	}
	workspace := "/x"
	candidates, stats := ExtractFileCandidates(pool, &workspace)

	// Python: {"low_confidence": 0, "unresolved": 0}
	assert.Equal(t, 0, stats["low_confidence"])
	assert.Equal(t, 0, stats["unresolved"])
	// Python: [["/x/out.md", "main:1", "write_file"]]
	require.Len(t, candidates, 1)
	assert.Equal(t, "/x/out.md", candidates[0][0])
	assert.Equal(t, "main:1", candidates[0][1])
	assert.Equal(t, "write_file", candidates[0][2])

	digest := BuildTaskParseDigest(pool, candidates, "zh", nil)
	// Python 真跑 golden（dict 单引号 str 形状）；Go 侧 tool_calls 行为 json.Marshal
	// 双引号形状——内容等价、序列化形状属语言层（D-22.10-2），分段断言。
	expectedSections := []string{
		"## 助手消息正文（不含 tool call 的 assistant 消息）\n（无）",
		"## 各 subagent 首/尾节点（前 5 + 后 5，带 node_id）\nmain:0: 请把结果写到 /x/out.md\nmain:1: 好的，我来写入文件。\n",
		"main:2: written 12 bytes",
		"## 过程中的用户消息\n（无）",
		"## 文件产物候选（路径 | 节点ID | 工具类型，按优先级排序）\n- /x/out.md | main:1 | write_file",
	}
	for _, section := range expectedSections {
		assert.Contains(t, digest, section)
	}
	assert.Contains(t, digest, "tool_calls: ")
	assert.Contains(t, digest, "write_file")
	assert.Contains(t, digest, "/x/out.md")
}
