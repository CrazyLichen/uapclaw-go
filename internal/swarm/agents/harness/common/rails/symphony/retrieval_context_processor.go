// retrieval_context_processor.go —— compose 消费检索结果的上下文压缩处理器（16.6b）。
// 一比一对齐 jiuwenswarm/agents/harness/common/rails/symphony/retrieval_context_processor.py（240 行）：
// ready plan 落地后把消费过的检索工具结果仅在 ContextWindow 投影层压成 ≤1KB 摘要
// （compacted=true），canonical ModelContext 与持久化历史保留原文。
// 对应 Python 代码：jiuwenswarm/agents/harness/common/rails/symphony/retrieval_context_processor.py
package symphony

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	context_engine "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	processor "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/processor"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SymphonyRetrievalCompactProcessorConfig 常驻 Symphony 投影的配置占位。
// Python: SymphonyRetrievalCompactProcessorConfig(BaseModel) (:26-28)
type SymphonyRetrievalCompactProcessorConfig struct{}

// Validate 校验配置（ProcessorConfig 接口；占位配置恒 nil）。
func (c *SymphonyRetrievalCompactProcessorConfig) Validate() error { return nil }

// SetModelDefaults 无模型字段 → 空实现。
func (c *SymphonyRetrievalCompactProcessorConfig) SetModelDefaults(_ *llmschema.ModelRequestConfig, _ *llmschema.ModelClientConfig) {
}

// GetModel 无模型字段 → nil。
func (c *SymphonyRetrievalCompactProcessorConfig) GetModel() *llmschema.ModelRequestConfig {
	return nil
}

// readyPlan 一次成型的计划（Python _ReadyPlan :30-33）。
type readyPlan struct {
	selectedSkillIDs []string
}

// SymphonyRetrievalCompactProcessor 有效可执行计划返回后压缩检索工具结果。
// Python: SymphonyRetrievalCompactProcessor(ContextProcessor) (:35-41)
type SymphonyRetrievalCompactProcessor struct {
	config *SymphonyRetrievalCompactProcessorConfig
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// retrievalToolNames 检索工具名集合（:20-21）
	retrievalToolNames = "skill_branch_explore\x00skill_branch_peek"
	// composeToolNameProcessor compose 工具名（:21）
	composeToolNameProcessor = "symphony_compose_graph"
	// compactReason 压缩原因（:22）
	compactReason = "retrieval_consumed_by_executable_plan"
	// maxSummaryBytes 摘要字节上限（:23）
	maxSummaryBytes = 1024
)

// processorTypeSymphony 处理器类型标识（Go 结构体名，对齐 Python processor_type）。
const processorTypeSymphony = "SymphonyRetrievalCompactProcessor"

// ──────────────────────────── 全局变量 ────────────────────────────

// 编译期验证满足 ContextProcessor 接口。
var _ iface.ContextProcessor = (*SymphonyRetrievalCompactProcessor)(nil)

// init 自动注册到 context_engine 注册表（Python @ContextEngine.register_processor()
// 装饰器 :35；挂载链探针拍板 α 结论：RegisterProcessorFactory 即等价物，无需新缝）。
func init() {
	context_engine.RegisterProcessorFactory(processorTypeSymphony,
		func(config iface.ProcessorConfig) (iface.ContextProcessor, error) {
			cfg, ok := config.(*SymphonyRetrievalCompactProcessorConfig)
			if !ok {
				return nil, fmt.Errorf("SymphonyRetrievalCompactProcessor: 配置类型不匹配，期望 *SymphonyRetrievalCompactProcessorConfig，实际 %T", config)
			}
			return NewSymphonyRetrievalCompactProcessor(cfg), nil
		},
	)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyRetrievalCompactProcessor 构造处理器。
func NewSymphonyRetrievalCompactProcessor(cfg *SymphonyRetrievalCompactProcessorConfig) *SymphonyRetrievalCompactProcessor {
	if cfg == nil {
		cfg = &SymphonyRetrievalCompactProcessorConfig{}
	}
	return &SymphonyRetrievalCompactProcessor{config: cfg}
}

// Config 返回配置（Python config property :43-45）。
func (p *SymphonyRetrievalCompactProcessor) Config() *SymphonyRetrievalCompactProcessorConfig {
	return p.config
}

// TriggerGetContextWindow 是否需要介入窗口获取（Python trigger_get_context_window
// :47-54：存在替换点即介入）。
func (p *SymphonyRetrievalCompactProcessor) TriggerGetContextWindow(_ context.Context, _ iface.ModelContext, cw iface.ContextWindow, _ ...iface.Option) (bool, error) {
	return len(findReplacements(cw.ContextMessages)) > 0, nil
}

// OnGetContextWindow 执行投影压缩（Python on_get_context_window :56-79）：
// 仅替换 ToolMessage 内容并回传窗口 + ContextEvent。
func (p *SymphonyRetrievalCompactProcessor) OnGetContextWindow(_ context.Context, _ iface.ModelContext, cw iface.ContextWindow, _ ...iface.Option) (*iface.ContextEvent, iface.ContextWindow, error) {
	replacements := findReplacements(cw.ContextMessages)
	if len(replacements) == 0 {
		return nil, cw, nil
	}

	messages := make([]llmschema.BaseMessage, len(cw.ContextMessages))
	copy(messages, cw.ContextMessages)
	indices := make([]int, 0, len(replacements))
	for index, content := range replacements {
		indices = append(indices, index)
		if toolMsg, ok := messages[index].(*llmschema.ToolMessage); ok {
			replaced := *toolMsg
			replaced.SetContent(llmschema.NewTextContent(content))
			messages[index] = &replaced
		}
	}
	window := cw
	window.ContextMessages = messages
	event := &iface.ContextEvent{
		EventType:        p.ProcessorType(),
		MessagesToModify: indices,
		CompactSummary: fmt.Sprintf("Compacted %d consumed Symphony retrieval result(s)",
			len(replacements)),
	}
	return event, window, nil
}

// ProcessorType 处理器类型标识。
func (p *SymphonyRetrievalCompactProcessor) ProcessorType() string {
	return processorTypeSymphony
}

// SaveState 无内部状态（Python 无状态处理器）。
func (p *SymphonyRetrievalCompactProcessor) SaveState() map[string]any { return nil }

// LoadState 无内部状态。
func (p *SymphonyRetrievalCompactProcessor) LoadState(_ map[string]any) {}

// OnAddMessages 不介入消息添加（Python 未定义 trigger_add_messages → 不触发）。
func (p *SymphonyRetrievalCompactProcessor) OnAddMessages(_ context.Context, _ iface.ModelContext, messages []llmschema.BaseMessage, _ ...iface.Option) (*iface.ContextEvent, []llmschema.BaseMessage, error) {
	return nil, messages, nil
}

// TriggerAddMessages 不介入消息添加。
func (p *SymphonyRetrievalCompactProcessor) TriggerAddMessages(_ context.Context, _ iface.ModelContext, _ []llmschema.BaseMessage, _ ...iface.Option) (bool, error) {
	return false, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// findReplacements 扫描消息定位投影替换点（Python _find_replacements :82-115）。
func findReplacements(messages []llmschema.BaseMessage) map[int]string {
	pendingRetrievals := []int{}
	replacements := map[int]string{}
	inUserRound := false

	for index, message := range messages {
		if message.GetRole() == llmschema.RoleTypeUser {
			pendingRetrievals = pendingRetrievals[:0]
			inUserRound = true
			continue
		}
		if !inUserRound || message.GetRole() != llmschema.RoleTypeTool {
			continue
		}

		toolName := processor.ResolveToolNameFromMessage(message, messages)
		if strings.Contains("\x00"+retrievalToolNames+"\x00", "\x00"+toolName+"\x00") {
			pendingRetrievals = append(pendingRetrievals, index)
			continue
		}
		if toolName != composeToolNameProcessor {
			continue
		}

		readyPlan := parseReadyPlan(message.GetContent().Text())
		if readyPlan == nil {
			continue
		}

		for _, retrievalIndex := range pendingRetrievals {
			summary := buildSummary(messages[retrievalIndex].GetContent().Text(), readyPlan)
			if summary != "" {
				replacements[retrievalIndex] = summary
			}
		}
		pendingRetrievals = pendingRetrievals[:0]
	}

	return replacements
}

// buildSummary 构建摘要（Python _build_summary :118-145）；返回空串表示不替换。
func buildSummary(content string, plan *readyPlan) string {
	payload := parsePayload(content)
	if payloadDict, ok := payload.(map[string]any); ok && payloadDict["compacted"] == true {
		return ""
	}

	summary := map[string]any{
		"success":            true,
		"compacted":          true,
		"reason":             compactReason,
		"selected_skill_ids": plan.selectedSkillIDs,
	}
	if candidateCount := candidateCountOf(payload); candidateCount != nil {
		summary["candidate_count"] = *candidateCount
	}

	compacted := marshalNoEscapeJSONCompact(summary)
	compactedBytes := len(compacted)
	if compactedBytes > maxSummaryBytes {
		return ""
	}
	if compactedBytes >= len(content) {
		return ""
	}
	return compacted
}

// parseReadyPlan compose 结果 → ready plan（Python _parse_ready_plan :148-187）。
func parseReadyPlan(content string) *readyPlan {
	payload := parsePayload(content)
	payloadDict, ok := payload.(map[string]any)
	if !ok || payloadDict["success"] != true {
		return nil
	}

	plannedGraph, ok := payloadDict["planned_graph"].(map[string]any)
	if !ok {
		return nil
	}
	graph, ok := plannedGraph["graph"].(map[string]any)
	if !ok || graph["type"] != "planned_graph" {
		return nil
	}
	metadata, ok := graph["metadata"].(map[string]any)
	if !ok || metadata["status"] != "ready" {
		return nil
	}
	if truthy(metadata["missing_inputs"]) {
		return nil
	}

	nodes, ok := graph["nodes"].(map[string]any)
	if !ok || len(nodes) == 0 {
		return nil
	}
	edges, ok := graph["edges"].([]any)
	if !ok {
		return nil
	}

	selectedSkillIDs := []string{}
	for nodeID, nodeAny := range nodes {
		if nodeID == "" {
			return nil
		}
		node, ok := nodeAny.(map[string]any)
		if !ok {
			return nil
		}
		nodeMetadata, ok := node["metadata"].(map[string]any)
		if !ok {
			return nil
		}
		if nodeMetadata["type"] == "skill" {
			selectedSkillIDs = append(selectedSkillIDs, nodeID)
		}
	}

	if len(selectedSkillIDs) == 0 {
		return nil
	}

	for _, edgeAny := range edges {
		edge, ok := edgeAny.(map[string]any)
		if !ok {
			return nil
		}
		if _, sourceOK := nodes[pythonStrOrEmpty(edge["source"])]; !sourceOK {
			return nil
		}
		if _, targetOK := nodes[pythonStrOrEmpty(edge["target"])]; !targetOK {
			return nil
		}
	}

	return &readyPlan{selectedSkillIDs: selectedSkillIDs}
}

// parsePayload 内容 → dict（Python _parse_payload :190-206：json →
// ast.literal_eval 双解析）。ast 分支以 Python 字面量归一后 json 承载
// （偏差 D-16.6b-8：ast.literal_eval → 归一化转换，回收条件为
// pythonsem 全量对齐时统一落 PyLiteralEval 共享助手）。
func parsePayload(content string) any {
	if content == "" {
		return nil
	}
	text := strings.TrimSpace(content)
	if text == "" {
		return nil
	}

	// ① json.loads
	var decoded any
	if err := json.Unmarshal([]byte(text), &decoded); err == nil {
		return decoded
	}
	// ② ast.literal_eval：单引号 → 双引号、True/False/None → JSON 字面量
	normalized := normalizePythonLiteral(text)
	if normalized == text {
		return nil
	}
	if err := json.Unmarshal([]byte(normalized), &decoded); err == nil {
		return decoded
	}
	return nil
}

// normalizePythonLiteral Python 字面量 → JSON 兼容文本（保守逐字符转换）。
func normalizePythonLiteral(text string) string {
	var builder strings.Builder
	builder.Grow(len(text))
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch ch {
		case '\'':
			builder.WriteByte('"')
		case 'T':
			if strings.HasPrefix(text[i:], "True") {
				builder.WriteString("true")
				i += 3
			} else {
				builder.WriteByte(ch)
			}
		case 'F':
			if strings.HasPrefix(text[i:], "False") {
				builder.WriteString("false")
				i += 4
			} else {
				builder.WriteByte(ch)
			}
		case 'N':
			if strings.HasPrefix(text[i:], "None") {
				builder.WriteString("null")
				i += 3
			} else {
				builder.WriteByte(ch)
			}
		default:
			builder.WriteByte(ch)
		}
	}
	return builder.String()
}

// candidateCountOf 检索候选计数（Python _candidate_count :209-221）。
func candidateCountOf(payload any) *int {
	payloadDict, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	skillTree, ok := payloadDict["skill_tree"].(map[string]any)
	if !ok {
		return nil
	}
	if explicit, ok := skillTree["candidate_count"].(int); ok && explicit >= 0 {
		return &explicit
	}
	if explicit, ok := skillTree["candidate_count"].(float64); ok && explicit >= 0 && explicit == float64(int(explicit)) {
		v := int(explicit)
		return &v
	}
	if candidates, ok := skillTree["candidates"].([]any); ok {
		v := len(candidates)
		return &v
	}
	if candidates, ok := skillTree["candidates"].(map[string]any); ok {
		v := len(candidates)
		return &v
	}
	return nil
}

// truthy Python 真值判定（空容器/None/False 均 falsy）。
func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case int:
		return v != 0
	case float64:
		return v != 0
	default:
		return true
	}
}
