package attribution

import (
	"context"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// LoadRewardPrompt 读取 Reward agent prompt（reward_agent.py:40）：
// zh/cn 归一，附输出语言指令。prompt 资源在 attribution 包 embed 内。
func LoadRewardPrompt(language string, loadFile func(name string) (string, error)) (string, error) {
	lang := "zh"
	normalized := strings.ToLower(strings.TrimSpace(language))
	if normalized != "zh" && normalized != "cn" {
		lang = "en"
	}
	text, err := loadFile("reward_" + lang + ".md")
	if err != nil {
		return "", err
	}
	return text + "\n\n" + OutputLanguageDirective(lang), nil
}

// RewardSink 宿主提供的一次校验通过提交的持久化面（reward_agent.py:47）。
type RewardSink interface {
	// Submit 记录载荷；返回 recorded 或 updated。
	Submit(payload map[string]any) string
}

// SubmitGate submit 工具与收口 rail 的共享状态（reward_agent.py:54）。
type SubmitGate struct {
	// submitted 是否已提交
	submitted bool
}

// NewSubmitGate 构造。
func NewSubmitGate() *SubmitGate { return &SubmitGate{} }

// Mark 标记已提交。
func (g *SubmitGate) Mark() { g.submitted = true }

// Submitted 是否已提交。
func (g *SubmitGate) Submitted() bool { return g.submitted }

// RewardSubmitRail 一次有效提交记录后强制收口（reward_agent.py:64）。
type RewardSubmitRail struct {
	interfaces.BaseRail
	// gate 共享门
	gate *SubmitGate
}

// NewRewardSubmitRail 构造。
func NewRewardSubmitRail(gate *SubmitGate) *RewardSubmitRail {
	return &RewardSubmitRail{gate: gate}
}

// Priority 优先级 900（reward_agent.py:67）。
func (r *RewardSubmitRail) Priority() int { return 900 }

// AfterToolCall 已提交时请求收口（reward_agent.py:74）。
func (r *RewardSubmitRail) AfterToolCall(ctx context.Context, cbc *interfaces.AgentCallbackContext) error {
	if r.gate.submitted {
		cbc.RequestForceFinish(map[string]any{"reason": "reward submitted", "status": "submitted"})
	}
	return nil
}

// SubmitRewardTool 校验并记录一次 Reward 提交；有效载荷收口运行
// （reward_agent.py:109）。
type SubmitRewardTool struct {
	// ToolName 工具名
	ToolName string
	// Description 描述
	Description string
	// InputSchema 入参 schema
	InputSchema map[string]any
	// sink 持久化面（可空）
	sink RewardSink
	// gate 提交门
	gate *SubmitGate
}

// NewSubmitRewardTool 构造（reward_agent.py:150）。
func NewSubmitRewardTool(sink RewardSink, gate *SubmitGate) *SubmitRewardTool {
	return &SubmitRewardTool{
		ToolName:    "submit_reward",
		Description: "提交任务执行 Reward 最终结果（schema attribution.reward.v1）。overall 与 dimensions 必填，categories 可选；校验失败会返回错误原因，请修正后整条重新提交（以最后一次提交为准）。/ Submit the final task-execution reward result (schema attribution.reward.v1). overall and dimensions are required; categories is optional; on validation failure an error reason is returned — fix it and resubmit the whole payload (the last submission wins).",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"payload": payloadProp()}, "required": []string{"payload"}},
		sink:        sink,
		gate:        gate,
	}
}

// Invoke 校验载荷并记录（reward_agent.py:131 invoke）。
// 校验失败返回错误原因；成功记录后标记门并返回 recorded/updated。
func (t *SubmitRewardTool) Invoke(inputs map[string]any) map[string]any {
	payload := inputs["payload"]
	if errors := ValidateRewardPayload(payload); len(errors) > 0 {
		return map[string]any{"status": "error", "error": (&RewardSchemaError{Errors: errors}).Error()}
	}
	if t.sink == nil {
		return map[string]any{"status": "error", "error": "no reward sink configured"}
	}
	status := t.sink.Submit(payload.(map[string]any))
	t.gate.Mark()
	return map[string]any{"status": status}
}

// payloadProp payload 参数 schema（reward_agent.py:83）。
func payloadProp() map[string]any {
	return map[string]any{
		"type": "object",
		"description": fmt.Sprintf("归因 Reward 结果对象（schema %s）：{overall, categories?, dimensions}；"+
			"overall={comment: str, total_score: 0–100 数字}；categories 每项 {name: str, comment?: str, score?: 数字}；"+
			"dimensions 每项 {category: str, requirement: str, comment: str, score: 0–100 数字, related_signal_ids?: list}。/"+
			" Reward result object (schema %s): {overall, categories?, dimensions}; overall={comment: str, "+
			"total_score: number 0-100}; each category is {name: str, comment?: str, score?: number}; each dimension "+
			"is {category: str, requirement: str, comment: str, score: number 0-100, related_signal_ids?: list}.",
			SchemaVersion, SchemaVersion),
		"properties": map[string]any{
			"schema_version": map[string]any{"type": "string"},
			"overall":        map[string]any{"type": "object"},
			"categories":     map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			"dimensions":     map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
		},
		"required": []string{"schema_version", "overall", "dimensions"},
	}
}

// Payload 已提交载荷读面（22.10a agent 路径消费）。
func (m *memoryRewardSink) Payload() map[string]any { return m.payload }

// memoryRewardSink 内存提交汇（run.py:203 _MemoryRewardSink 的子包等价）。
type memoryRewardSink struct {
	payload map[string]any
}

// Submit 记录载荷（run.py:206）。
func (m *memoryRewardSink) Submit(payload map[string]any) string {
	status := "recorded"
	if m.payload != nil {
		status = "updated"
	}
	m.payload = payload
	return status
}
