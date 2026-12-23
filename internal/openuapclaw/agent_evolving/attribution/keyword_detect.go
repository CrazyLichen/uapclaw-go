package attribution

import (
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/system_one"
)

// logComponentKeyword 关键词诊断日志组件常量。
const logComponentKeyword = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

const (
	// jevTextLimit JEV 判定的单节点文本上限（keyword_detect.py:40）
	jevTextLimit = 1024
	// jevThreshold JEV 判定阈值（keyword_detect.py:41）
	jevThreshold = 0.8
	// signalTextLimit 信号文本截断（keyword_detect.py:42）
	signalTextLimit = 600
	// maxToolErrors 工具错误信号上限（keyword_detect.py:43）
	maxToolErrors = 10
	// jevConcurrency JEV 判定并发度（keyword_detect.py:199）
	jevConcurrency = 8
)

// dataFetchTools 数据获取工具闭集——内容是取回的资料而非用户反馈，
// 不进入 JEV 判定（keyword_detect.py:24）。
var dataFetchTools = map[string]bool{
	"mcp_fetch_webpage": true, "fetch_webpage": true, "web_fetch": true,
	"search": true, "web_search": true, "google_search": true, "bing_search": true,
	"view_file": true, "read_file": true, "cat_file": true, "list_directory": true,
	"ls": true, "get_url": true, "curl": true, "wget": true, "ttse_consult": true,
}

// toolSchemaPattern 工具模式声明内容特征（keyword_detect.py:39）——
// 疑似把 skill 清单塞进内容的数据行，不进入 JEV 判定。
var toolSchemaPattern = regexp.MustCompile(`\{'content': '---\\nname: [^\n]+\\ndescription:`)

// jevFailureKind JEV 失败种类（Python type(exc).__name__ 的 Go 等价常量，
// 降级元数据 degraded 记录该值；语言层等价，见 spec 对照表）。
const (
	jevFailureHTTPStatus = "http_status_error"
	jevFailureNetwork    = "network_error"
	jevFailureResponse   = "invalid_response"
	jevFailurePanic      = "panic_error"
)

// jevError JEV 判定失败（携带种类名，对应 Python 异常类型名）。
type jevError struct {
	kind    string
	message string
}

// Error 实现 error 接口。
func (e *jevError) Error() string { return e.message }

// ──────────────────────────── 导出函数 ────────────────────────────

// DetectRuleSignals 规则模式信号（keyword_detect.py:119）：只有两处事实性
// 异常——运行时标记失败的工具行（至多十条、首行去重）与用户在首次请求之后
// 追写的消息。文档/提示词/测试输出/团队消息中的错误词不算信号。
func DetectRuleSignals(nodesBySubagent map[string][]*TrajectoryNode, userRequests []*TrajectoryNode) []*DiagnosticSignal {
	return append(toolErrorSignals(nodesBySubagent), userFollowUpSignals(nodesBySubagent, userRequests)...)
}

// DetectJevSignals 逐候选节点问一次 JEV，P≥threshold 出信号
// （keyword_detect.py:143，并发 8）。任一节点判定失败即整腿失败
// （asyncio.gather 异常传播等价）。
func DetectJevSignals(nodesBySubagent map[string][]*TrajectoryNode, client *JevClient, threshold float64, concurrency int) ([]*DiagnosticSignal, error) {
	if threshold <= 0 {
		threshold = jevThreshold
	}
	if concurrency <= 0 {
		concurrency = jevConcurrency
	}
	// 候选节点：tool/user 行，剔除数据获取工具与疑似 schema 数据行
	var flat []*TrajectoryNode
	for _, subagent := range sortedKeys(nodesBySubagent) {
		for _, node := range nodesBySubagent[subagent] {
			if node.Role != "tool" && node.Role != "user" {
				continue
			}
			if node.Role == "tool" {
				if dataFetchTools[strings.ToLower(strings.TrimSpace(derefString(node.Name)))] {
					continue
				}
				if toolSchemaPattern.MatchString(derefString(node.Content)) {
					continue
				}
			}
			flat = append(flat, node)
		}
	}
	semaphore := make(chan struct{}, maxInt(1, concurrency))
	results := make([]*DiagnosticSignal, len(flat))
	errOnce := make([]*jevError, 1)
	var wg sync.WaitGroup
	for index, node := range flat {
		wg.Add(1)
		go func(index int, node *TrajectoryNode) {
			defer wg.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			signal, judgeErr := jevJudgeNode(node, client, threshold)
			if judgeErr != nil {
				// 任一节点失败整腿失败（gather 短路传播等价）
				if errOnce[0] == nil {
					errOnce[0] = judgeErr
				}
				return
			}
			results[index] = signal
		}(index, node)
	}
	wg.Wait()
	if errOnce[0] != nil {
		return nil, errOnce[0]
	}
	signals := make([]*DiagnosticSignal, 0, len(flat))
	for _, signal := range results {
		if signal != nil {
			signals = append(signals, signal)
		}
	}
	return signals, nil
}

// RunKeywordDiagnosis 运行关键词诊断；JEV 失败降级规则模式
// （keyword_detect.py:199）。返回 (信号, run_meta)：mode 记录实际生效模式，
// 降级时 degraded 记录失败种类。
func RunKeywordDiagnosis(nodesBySubagent map[string][]*TrajectoryNode, userRequests []*TrajectoryNode, mode string, jevClient *JevClient, jevThreshold float64, jevConcurrency int) ([]*DiagnosticSignal, map[string]any) {
	if strings.TrimSpace(strings.ToLower(mode)) != KeywordModeJev {
		signals := DetectRuleSignals(nodesBySubagent, userRequests)
		return signals, map[string]any{"mode": KeywordModeRule, "count": len(signals)}
	}
	if jevClient == nil {
		signals := DetectRuleSignals(nodesBySubagent, userRequests)
		return signals, map[string]any{"mode": KeywordModeRule, "count": len(signals), "degraded": "jev_client_missing"}
	}
	signals, err := DetectJevSignals(nodesBySubagent, jevClient, jevThreshold, jevConcurrency)
	if err != nil {
		// 任何 JEV 失败降级为规则模式（keyword_detect.py:226 except 等价）
		var jevFailure *jevError
		kind := jevFailureNetwork
		if errors.As(err, &jevFailure) {
			kind = jevFailure.kind
		}
		logger.Warn(logComponentKeyword).Str("error", err.Error()).Msg("JEV diagnosis degraded to rule mode")
		ruleSignals := DetectRuleSignals(nodesBySubagent, userRequests)
		return ruleSignals, map[string]any{"mode": KeywordModeRule, "count": len(ruleSignals), "degraded": kind}
	}
	return signals, map[string]any{"mode": KeywordModeJev, "count": len(signals)}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// sourceForRole 按行角色给出来源（keyword_detect.py:52）。
func sourceForRole(role string) SignalSource {
	if role == "tool" {
		return SignalSourceKeywordTool
	}
	return SignalSourceKeywordUser
}

// toolErrorSignals 运行时记录失败的工具调用（keyword_detect.py:56）：
// 每个不同首行一条，按主体+时间序，至多十条。
func toolErrorSignals(nodesBySubagent map[string][]*TrajectoryNode) []*DiagnosticSignal {
	seen := make(map[string]bool)
	signals := make([]*DiagnosticSignal, 0)
	for _, subagent := range sortedKeys(nodesBySubagent) {
		for _, node := range nodesBySubagent[subagent] {
			if node.Role != "tool" || !node.Error {
				continue
			}
			content := strings.TrimSpace(derefString(node.Content))
			head := ""
			if content != "" {
				head = firstLine(content)
			}
			if seen[head] {
				continue
			}
			seen[head] = true
			name := strings.TrimSpace(derefString(node.Name))
			text := content
			if name != "" {
				text = name + ": " + content
			}
			signalText := truncate(text, signalTextLimit)
			if signalText == "" {
				signalText = name
			}
			if signalText == "" {
				signalText = "tool error"
			}
			signals = append(signals, DiagnosticSignalCreate(
				signalText, SignalSourceKeywordTool, nil,
				[]string{node.NodeID}, nil, int64Ptr(node.StartTsNs), node.MessageID, nil, nil, nil,
			))
			if len(signals) == maxToolErrors {
				return signals
			}
		}
	}
	return signals
}

// userFollowUpSignals 选区内用户在会话首次请求之后的追写消息
// （keyword_detect.py:85）：每个不同文本一条。首次请求来自切片器记录的
// user_requests（缺失时从全池重算）；是否真属抱怨留给归因判定（可标无效）。
func userFollowUpSignals(nodesBySubagent map[string][]*TrajectoryNode, userRequests []*TrajectoryNode) []*DiagnosticSignal {
	requests := userRequests
	if requests == nil {
		requests = UserRequestNodes(nodesBySubagent, nil)
	}
	seen := make(map[string]bool)
	if len(requests) > 0 {
		if first := UserRequestText(requests[0]); first != nil {
			seen[*first] = true
		}
	}
	var rows []*TrajectoryNode
	for _, nodes := range nodesBySubagent {
		rows = append(rows, nodes...)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].StartTsNs < rows[j].StartTsNs })
	signals := make([]*DiagnosticSignal, 0)
	for _, node := range rows {
		text := UserRequestText(node)
		if text == nil || seen[*text] {
			continue
		}
		seen[*text] = true
		signals = append(signals, DiagnosticSignalCreate(
			truncate(*text, signalTextLimit), SignalSourceKeywordUser, nil,
			[]string{node.NodeID}, nil, int64Ptr(node.StartTsNs), node.MessageID, nil, nil, nil,
		))
	}
	return signals
}

// jevJudgeNode 单节点的 JEV 判定（keyword_detect.py:164 judge）：
// P≥threshold 出信号，tier 按 jev_tier 映射，附节点锚点；失败上抛。
func jevJudgeNode(node *TrajectoryNode, client *JevClient, threshold float64) (*DiagnosticSignal, *jevError) {
	text := nodeTextForJev(node, jevTextLimit)
	if text == "" {
		return nil, nil
	}
	answers, err := client.SystemOne(
		map[string]any{"category": node.Role, "content": text},
		map[string]any{
			"is_diagnostic": map[string]any{
				"type":         "noul",
				"instructions": "该 span 是否包含负反馈、诊断信号或故障信号（错误、纠正、异常等）？",
			},
		},
	)
	if err != nil {
		return nil, jevFailureKindOf(err)
	}
	answer, _ := answers["is_diagnostic"].(map[string]any)
	probability := 0.0
	if answer != nil {
		if value, ok := answer["noul"].(float64); ok {
			probability = value
		}
	}
	if probability < threshold {
		return nil, nil
	}
	confidence := probability
	return DiagnosticSignalCreate(
		derefString(node.Content),
		sourceForRole(node.Role),
		strPtrOrNil(JevTier(probability*100.0)),
		[]string{node.NodeID},
		nil, int64Ptr(node.StartTsNs), node.MessageID, &confidence, nil, nil,
	), nil
}

// nodeTextForJev JEV 判定的节点文本（keyword_detect.py:130）：
// tool 行 "工具名: 内容"，其余 "role: 内容"，无内容仅 role。
func nodeTextForJev(node *TrajectoryNode, limit int) string {
	role := node.Role
	content := derefString(node.Content)
	if role == "tool" {
		name := strings.TrimSpace(derefString(node.Name))
		if name != "" {
			return truncate(name+": "+content, limit)
		}
		return truncate(content, limit)
	}
	if content != "" {
		return truncate(role+": "+content, limit)
	}
	return truncate(role, limit)
}

// firstLine 取文本首行。
func firstLine(text string) string {
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		return text[:index]
	}
	return text
}

// int64Ptr 取值指针。
func int64Ptr(v int64) *int64 { return &v }

// jevFailureKindOf 把底层客户端错误映射为失败种类（Python 异常类型名等价）。
func jevFailureKindOf(err error) *jevError {
	var statusErr *system_one.HTTPStatusError
	if errors.As(err, &statusErr) {
		return &jevError{kind: jevFailureHTTPStatus, message: err.Error()}
	}
	var invalidErr *system_one.InvalidResponseError
	if errors.As(err, &invalidErr) {
		return &jevError{kind: jevFailureResponse, message: err.Error()}
	}
	return &jevError{kind: jevFailureNetwork, message: err.Error()}
}

// sortedKeys 返回节点池主体键的有序列表（Python sorted(nodes_by_subagent) 等价）。
func sortedKeys(nodesBySubagent map[string][]*TrajectoryNode) []string {
	keys := make([]string, 0, len(nodesBySubagent))
	for key := range nodesBySubagent {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
