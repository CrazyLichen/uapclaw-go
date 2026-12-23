package attribution

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// strPtr 测试助手：字符串转指针。
func strPtr(s string) *string { return &s }

// TestDetectLanguage_占比阈值 测试 CJK 占比 ≥5% 判中文（nodes.py:124）。
func TestDetectLanguage_占比阈值(t *testing.T) {
	assert.Equal(t, "zh", DetectLanguage("你好世界 hello"))
	assert.Equal(t, "en", DetectLanguage("hello world hello world 你"))
	assert.Equal(t, "en", DetectLanguage(""))
}

// TestFieldLimit_按语言 测试摘要档字段上限语言分支（zh 50 / en 100）。
func TestFieldLimit_按语言(t *testing.T) {
	zh := RenderSummary(nil, "zh")
	assert.Equal(t, 50, fieldLimit("zh"))
	assert.Equal(t, 100, fieldLimit("en"))
	assert.Equal(t, "summary", zh["level"])
}

// TestTruncate_字符截断 测试按 rune 截断不切半个字符。
func TestTruncate_字符截断(t *testing.T) {
	text := "一二三四五abcde"
	assert.Len(t, []rune(truncate(text, 5)), 5)
	assert.Equal(t, "一二三四五", truncate(text, 5))
	assert.Equal(t, text, truncate(text, 100))
}

// TestIsErrorNode_规则 测试错误位直通与工具行模式匹配（nodes.py:201）。
func TestIsErrorNode_规则(t *testing.T) {
	errored := &TrajectoryNode{Role: "assistant", Error: true}
	assert.True(t, IsErrorNode(errored))
	toolErr := &TrajectoryNode{Role: "tool", Content: strPtr("cat: Permission denied\nTraceback (most recent call last)")}
	assert.True(t, IsErrorNode(toolErr))
	toolCN := &TrajectoryNode{Role: "tool", Content: strPtr("任务失败：无法读取")}
	assert.True(t, IsErrorNode(toolCN))
	toolOK := &TrajectoryNode{Role: "tool", Content: strPtr("读取成功，共 10 行")}
	assert.False(t, IsErrorNode(toolOK))
	assistantErr := &TrajectoryNode{Role: "assistant", Content: strPtr("Traceback")}
	assert.False(t, IsErrorNode(assistantErr))
}

// TestRenderNodeField_游标窗口 测试游标语义：start/limit/has_more/末尾空窗（nodes.py:375）。
func TestRenderNodeField_游标窗口(t *testing.T) {
	node := &TrajectoryNode{Content: strPtr("0123456789")}
	// 正常窗口
	first := RenderNodeField(node, "content", 0, 4)
	assert.Equal(t, "0123", first["text"])
	assert.Equal(t, 4, first["end"])
	assert.Equal(t, true, first["has_more"])
	assert.Equal(t, 10, first["total_chars"])
	// 续读以 end 为 start
	second := RenderNodeField(node, "content", 4, 4)
	assert.Equal(t, "4567", second["text"])
	// 越界 start：空窗且无后续
	over := RenderNodeField(node, "content", 10, 4)
	assert.Equal(t, "", over["text"])
	assert.Equal(t, false, over["has_more"])
	// 未知字段：content 缺省即空
	empty := RenderNodeField(&TrajectoryNode{}, "content", 0, 10)
	assert.Equal(t, 0, empty["total_chars"])
}

// TestRenderNodeField_ToolCalls窗口 测试 tool_calls 字段与详情档同源 JSON。
func TestRenderNodeField_ToolCalls窗口(t *testing.T) {
	node := &TrajectoryNode{ToolCalls: []map[string]any{{"name": "read_file", "arguments": map[string]any{"file_path": "/a"}}}}
	window := RenderNodeField(node, "tool_calls", 0, FieldWindowLimit)
	text := window["text"].(string)
	assert.Contains(t, text, "read_file")
	assert.NotContains(t, text, "\\u003c") // ensure_ascii=False 且不转义 HTML
}

// TestRenderSummary_截断与豁免 测试摘要档截断与文件参数豁免（nodes.py:214）。
func TestRenderSummary_截断与豁免(t *testing.T) {
	long := strings.Repeat("字", 120)
	node := &TrajectoryNode{
		NodeID: "n1", Role: "assistant", Content: strPtr(long),
		ToolCalls: []map[string]any{{
			"name": "write_file",
			"function": map[string]any{
				"name":      "write_file",
				"arguments": `{"file_path": "/tmp/报告.md", "note": "` + long + `"}`,
			},
		}},
		Name: strPtr("write_file"), ToolCallID: strPtr("c1"), MessageID: strPtr("m1"),
	}
	result := RenderSummary([]*TrajectoryNode{node}, "zh")
	assert.Equal(t, 1, result["node_count"])
	rows := result["nodes"].([]map[string]any)
	row := rows[0]
	assert.Len(t, []rune(row["content"].(string)), 50)             // 中文 50 上限
	assert.Len(t, []rune(row["name"].(string)), len("write_file")) // name 不截断
	assert.Equal(t, "m1", row["message_id"])
	// 工具调用参数：file_path 原样，note 截断到 50
	calls := row["tool_calls"].([]map[string]any)
	fn := calls[0]["function"].(map[string]any)
	args := fn["arguments"].(map[string]any)
	assert.Equal(t, "/tmp/报告.md", args["file_path"])
	assert.Len(t, []rune(args["note"].(string)), 50)
}

// TestRenderOverview_分块与标记 测试 >50 行分块、标记封顶与错误行截断（nodes.py:243）。
func TestRenderOverview_分块与标记(t *testing.T) {
	nodes := make([]*TrajectoryNode, 0, 120)
	for i := 0; i < 120; i++ {
		role := "assistant"
		if i%10 == 0 {
			role = "user"
		}
		nodes = append(nodes, &TrajectoryNode{NodeID: string(rune('a'+i/26)) + string(rune('a'+i%26)), Role: role, StartTsNs: int64(i), EndTsNs: int64(i + 1)})
	}
	// 30 个出错工具行（超过 20 封顶）
	for i := 0; i < 30; i++ {
		nodes[i] = &TrajectoryNode{NodeID: nodes[i].NodeID, Role: "tool", Content: strPtr("Exception occurred"), StartTsNs: int64(i), EndTsNs: int64(i + 1)}
	}
	result := RenderOverview(nodes)
	assert.Equal(t, 120, result["node_count"])
	assert.Len(t, result["error_node_ids"].([]string), 20)
	assert.Contains(t, result["note"], "出错行共 30 个")
	chunks := result["chunks"].([]map[string]any)
	assert.Len(t, chunks, 3) // 120/50 → 3 块
	first := chunks[0]
	assert.Equal(t, []string{nodes[0].NodeID, nodes[49].NodeID}, first["node_range"])
	markers := first["markers"].([]map[string]any)
	require.NotEmpty(t, markers)
	assert.Contains(t, []string{"user", "tool_call", "error"}, markers[0]["kind"])
}

// TestRenderNodeDetail_截断与FieldLengths 测试详情档 1000 上限与字段长度表（nodes.py:393）。
func TestRenderNodeDetail_截断与FieldLengths(t *testing.T) {
	long := strings.Repeat("字", 1200)
	node := &TrajectoryNode{
		NodeID: "n1", Role: "tool", SubagentKey: "coder", DisplayName: "编码员", Kind: "member",
		Content: strPtr(long), SourceKind: "msg",
		ToolCalls: []map[string]any{{"name": "x"}},
		StartTsNs: 1, EndTsNs: 2,
	}
	detail := RenderNodeDetail(node)
	content := detail["content"].(string)
	assert.Len(t, []rune(content), detailFieldLimit+len("[truncated]"))
	assert.True(t, len([]rune(content)) < 1200)
	lengths := detail["field_lengths"].(map[string]int)
	assert.Equal(t, 1200, lengths["content"])
	assert.Greater(t, lengths["tool_calls"], 0)
	sub := detail["subagent"].(map[string]any)
	assert.Equal(t, "coder", sub["id"])
	assert.Equal(t, "msg", detail["origin"])
}

// TestUserRequestText_信封与普通行 测试信封解包、白名单来源与排除规则（nodes.py:463）。
func TestUserRequestText_信封与普通行(t *testing.T) {
	// 信封 user input
	envelope := &TrajectoryNode{Role: "user", Content: strPtr(`{"type": "user input", "content": "帮我整理数据"}`)}
	assert.Equal(t, "帮我整理数据", *UserRequestText(envelope))
	// 信封 external_user_authored
	authored := &TrajectoryNode{Role: "user", Content: strPtr(`{"origin_kind": "external_user_authored", "content": "  继续吧  "}`)}
	assert.Equal(t, "继续吧", *UserRequestText(authored))
	// 信封但非用户来源
	other := &TrajectoryNode{Role: "user", Content: strPtr(`{"type": "tool result", "content": "x"}`)}
	assert.Nil(t, UserRequestText(other))
	// 团队成员行排除
	member := &TrajectoryNode{Role: "user", Kind: "team_member", Content: strPtr("普通文本")}
	assert.Nil(t, UserRequestText(member))
	// 主 agent 普通行
	main := &TrajectoryNode{Role: "user", Kind: "main_agent", Content: strPtr("整理季度数据")}
	assert.Equal(t, "整理季度数据", *UserRequestText(main))
	// 主 agent 行但以 JSON 开头（非信封内容）排除
	jsonish := &TrajectoryNode{Role: "user", Kind: "main_agent", Content: strPtr("{不是信封}")}
	assert.Nil(t, UserRequestText(jsonish))
	// 空内容
	empty := &TrajectoryNode{Role: "user", Content: strPtr("")}
	assert.Nil(t, UserRequestText(empty))
}

// TestUserRequestNodes_去重与UntilNs 测试时间序去重与截止时间（nodes.py:492）。
func TestUserRequestNodes_去重与UntilNs(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"a": {
			{Role: "user", Kind: "main_agent", Content: strPtr("任务A"), StartTsNs: 10},
			{Role: "user", Kind: "main_agent", Content: strPtr("任务B"), StartTsNs: 30},
		},
		"b": {
			{Role: "user", Kind: "main_agent", Content: strPtr("任务A"), StartTsNs: 20}, // 同文本去重
		},
	}
	until := int64(25)
	found := UserRequestNodes(pool, &until)
	require.Len(t, found, 1)
	assert.Equal(t, "任务A", *UserRequestText(found[0]))
	all := UserRequestNodes(pool, nil)
	require.Len(t, all, 2)
}

// TestSearchKeyword_详情与计数 测试正则命中上下文与 ≥30 计数形态（nodes.py:517）。
func TestSearchKeyword_详情与计数(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "n1", Role: "tool", Name: strPtr("bash"), Content: strPtr("Permission denied on /data")},
		},
	}
	result := SearchKeyword(pool, "permission")
	require.Nil(t, result["error"])
	assert.Equal(t, 1, result["total"])
	results := result["results"].(map[string][]map[string]any)
	hits := results["coder"]
	require.Len(t, hits, 1)
	assert.Equal(t, "n1", hits[0]["node_id"])
	assert.Equal(t, "bash", *hits[0]["tool_name"].(*string))
	assert.Contains(t, hits[0]["context"].(string), "Permission denied")

	// 非法正则
	bad := SearchKeyword(pool, "([")
	assert.Contains(t, bad["error"], "invalid regular expression")

	// 30 条命中切计数形态
	many := map[string][]*TrajectoryNode{"s": {}}
	for i := 0; i < 30; i++ {
		many["s"] = append(many["s"], &TrajectoryNode{NodeID: string(rune('a' + i)), Role: "tool", Content: strPtr("报错了")})
	}
	counted := SearchKeyword(many, "报错")
	require.Nil(t, counted["results"])
	counts := counted["counts"].([]map[string]any)
	assert.Equal(t, 30, counted["total"])
	assert.Equal(t, "s", counts[0]["subagent_id"])
}

// TestSearchKeyword_多字节偏移 测试命中偏移按字符计（Python re 语义）。
func TestSearchKeyword_多字节偏移(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"s": {{NodeID: "n", Role: "tool", Content: strPtr("前文一二三四Permission denied后文")}},
	}
	result := SearchKeyword(pool, "denied")
	hits := result["results"].(map[string][]map[string]any)["s"]
	require.Len(t, hits, 1)
	context := hits[0]["context"].(string)
	assert.Contains(t, context, "Permission denied")
	assert.Contains(t, context, "前文")
}

// TestWithNodeID_深拷贝 测试副本的 tool_calls 深拷贝。
func TestWithNodeID_深拷贝(t *testing.T) {
	original := &TrajectoryNode{NodeID: "old", ToolCalls: []map[string]any{{"name": "x"}}}
	copied := original.WithNodeID("new")
	copied.ToolCalls[0]["name"] = "y"
	assert.Equal(t, "x", original.ToolCalls[0]["name"])
	assert.Equal(t, "new", copied.NodeID)
}

// TestDumpsNoEscape_无HTML转义 测试序列化与 json.dumps(ensure_ascii=False) 一致。
func TestDumpsNoEscape_无HTML转义(t *testing.T) {
	value := []map[string]any{{"name": "a<b>&c"}}
	rendered := dumpsNoEscape(value)
	assert.Contains(t, rendered, "a<b>&c")
	var back any
	require.NoError(t, json.Unmarshal([]byte(rendered), &back))
}
