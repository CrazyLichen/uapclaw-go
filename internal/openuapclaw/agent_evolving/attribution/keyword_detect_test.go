package attribution

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jevAnswerHandler 构造按内容返回固定 noul 的假决策服务。
// record 由 HTTP 服务 goroutine 并发追加，须持锁（-race 实证）。
func jevAnswerHandler(probability float64, record *[]string) http.HandlerFunc {
	var mu sync.Mutex
	return func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		_ = json.NewDecoder(r.Body).Decode(&request)
		if record != nil {
			if state, ok := request["state"].(map[string]any); ok {
				mu.Lock()
				*record = append(*record, fmt.Sprint(state["category"], ":", state["content"]))
				mu.Unlock()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model": "kev-latest", "answers": {"is_diagnostic": {"type": "noul", "noul": %.4f}}, "usage": {"input_tokens": 10, "output_tokens": 1}}`, probability)
	}
}

// TestDetectRuleSignals_工具错误与用户追问 测试两腿规则信号（keyword_detect.py:56/:85）。
func TestDetectRuleSignals_工具错误与用户追问(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "t1", Role: "tool", Name: strPtr("bash"), Content: strPtr("cat /data\nPermission denied"), Error: true, StartTsNs: 10, MessageID: strPtr("m1")},
			{NodeID: "t2", Role: "tool", Name: strPtr("bash"), Content: strPtr("cat /data\n第二次"), Error: true, StartTsNs: 11}, // 同首行去重
			{NodeID: "t3", Role: "tool", Content: strPtr("正常输出"), StartTsNs: 12},
		},
		"writer": {
			{NodeID: "u1", Role: "user", Kind: "main_agent", Content: strPtr("首次请求"), StartTsNs: 1},
			{NodeID: "u2", Role: "user", Kind: "main_agent", Content: strPtr("图表怎么是空的？"), StartTsNs: 20},
			{NodeID: "u3", Role: "user", Kind: "main_agent", Content: strPtr("图表怎么是空的？"), StartTsNs: 21}, // 同文本去重
		},
	}
	signals := DetectRuleSignals(pool, nil)
	require.Len(t, signals, 2)
	// 工具错误信号：文本=工具名: 内容（截断 600），来源 keyword_tool
	assert.Equal(t, SignalSourceKeywordTool, signals[0].Source)
	assert.Equal(t, "bash: cat /data\nPermission denied", signals[0].Text)
	assert.Equal(t, []string{"t1"}, signals[0].NodeIDs)
	assert.Equal(t, TierUncertain, signals[0].Tier)
	// 用户追问信号：来源 keyword_user，首请求不重复
	assert.Equal(t, SignalSourceKeywordUser, signals[1].Source)
	assert.Equal(t, "图表怎么是空的？", signals[1].Text)
	assert.Equal(t, []string{"u2"}, signals[1].NodeIDs)
}

// TestDetectRuleSignals_十条封顶 测试工具错误信号至上限即返回（keyword_detect.py:80）。
func TestDetectRuleSignals_十条封顶(t *testing.T) {
	pool := map[string][]*TrajectoryNode{"s": {}}
	for i := 0; i < 15; i++ {
		pool["s"] = append(pool["s"], &TrajectoryNode{
			NodeID: fmt.Sprintf("t%d", i), Role: "tool", Content: strPtr(fmt.Sprintf("错误%d", i)), Error: true,
		})
	}
	signals := DetectRuleSignals(pool, nil)
	assert.Len(t, signals, 10)
}

// TestDetectJevSignals_过滤与阈值 测试候选过滤/阈值/锚点（keyword_detect.py:143）。
func TestDetectJevSignals_过滤与阈值(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "t1", Role: "tool", Name: strPtr("read_file"), Content: strPtr("文件内容")},                                    // 数据获取工具 → 跳过
			{NodeID: "t2", Role: "tool", Name: strPtr("bash"), Content: strPtr("执行失败")},                                         // 候选
			{NodeID: "t3", Role: "tool", Name: strPtr("bash"), Content: strPtr("{'content': '---\\nname: x\\ndescription: y'")}, // schema 数据行 → 跳过
			{NodeID: "u1", Role: "user", Content: strPtr("追问内容")},                                                               // 候选
			{NodeID: "a1", Role: "assistant", Content: strPtr("回答")},                                                            // 非候选
		},
	}
	// 服务端高概率：两个候选都出信号
	var seen []string
	server := httptest.NewServer(jevAnswerHandler(0.95, &seen))
	defer server.Close()
	client := NewJevClient(server.URL, "kev-latest", "", 5)
	signals, err := DetectJevSignals(pool, client, 0.8, 8)
	require.NoError(t, err)
	assert.Len(t, signals, 2)
	require.Len(t, seen, 2, "read_file 与 schema 行不进判定")
	// tier 按 jev_tier(95) = weak
	assert.Equal(t, TierWeak, signals[0].Tier)
	assert.NotNil(t, signals[0].Confidence)

	// 低概率：无信号
	low := httptest.NewServer(jevAnswerHandler(0.3, nil))
	defer low.Close()
	lowClient := NewJevClient(low.URL, "kev-latest", "", 5)
	signals, err = DetectJevSignals(pool, lowClient, 0.8, 8)
	require.NoError(t, err)
	assert.Empty(t, signals)
}

// TestRunKeywordDiagnosis_降级矩阵 测试四种模式分支（keyword_detect.py:199）。
func TestRunKeywordDiagnosis_降级矩阵(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"s": {{NodeID: "t1", Role: "tool", Content: strPtr("失败"), Error: true}},
	}
	// rule 模式
	signals, meta := RunKeywordDiagnosis(pool, nil, "rule", nil, 0.8, 8)
	assert.Equal(t, KeywordModeRule, meta["mode"])
	assert.Equal(t, 1, meta["count"])
	assert.Len(t, signals, 1)
	// jev_client 缺失 → 降级
	_, meta = RunKeywordDiagnosis(pool, nil, "jev", nil, 0.8, 8)
	assert.Equal(t, KeywordModeRule, meta["mode"])
	assert.Equal(t, "jev_client_missing", meta["degraded"])
	// 端点 500 → 降级，degraded=http_status_error
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()
	_, meta = RunKeywordDiagnosis(pool, nil, "jev", NewJevClient(broken.URL, "kev-latest", "", 5), 0.8, 8)
	assert.Equal(t, KeywordModeRule, meta["mode"])
	assert.Equal(t, jevFailureHTTPStatus, meta["degraded"])
	// jev 成功
	good := httptest.NewServer(jevAnswerHandler(0.95, nil))
	defer good.Close()
	signals, meta = RunKeywordDiagnosis(pool, nil, "jev", NewJevClient(good.URL, "kev-latest", "", 5), 0.8, 8)
	assert.Equal(t, KeywordModeJev, meta["mode"])
	assert.Equal(t, 1, meta["count"])
	require.Len(t, signals, 1)
}

// TestNodeTextForJev_形状 测试三种行形态（keyword_detect.py:130）。
func TestNodeTextForJev_形状(t *testing.T) {
	assert.Equal(t, "bash: 失败", nodeTextForJev(&TrajectoryNode{Role: "tool", Name: strPtr("bash"), Content: strPtr("失败")}, 100))
	assert.Equal(t, "user: 内容", nodeTextForJev(&TrajectoryNode{Role: "user", Content: strPtr("内容")}, 100))
	assert.Equal(t, "assistant", nodeTextForJev(&TrajectoryNode{Role: "assistant"}, 100))
	assert.Len(t, []rune(nodeTextForJev(&TrajectoryNode{Role: "tool", Content: strPtr(strings.Repeat("字", 2000))}, 1024)), 1024)
}
