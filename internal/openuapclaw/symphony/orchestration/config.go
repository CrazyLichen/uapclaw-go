// Package orchestration 的运行时配置。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/config.py（一比一）。
package orchestration

import "fmt"

// ──────────────────────────── 常量 ────────────────────────────

// OrchestrationConfig 能力编排运行时配置（对齐 config.py:13 OrchestrationConfig）。
type OrchestrationConfig struct {
	// Mode 编排模式：fast 或 beam
	Mode string
	// TopK 束搜索宽度
	TopK int
	// MaxDepth 计划最大深度
	MaxDepth int
	// MinEdgeConfidence 边置信度阈值
	MinEdgeConfidence float64
	// DynamicGraphEnabled 动态图开关
	DynamicGraphEnabled bool
}

// SymphonyFlowConfig 经验沉淀与能力包运行参数（对齐 config.py:40 SymphonyFlowConfig）。
//
// 分组与判级只看 pack 级统计（min_successes / min_pack_success_rate）：
// 分组签名 = 轨迹自身的全部成功边，确定性且不随全局统计漂移，不再需要
// 边级资格阈值（min_edge_support / min_edge_success_rate）与 candidate
// 中间态（candidate 判级没有独立消费方）。
type SymphonyFlowConfig struct {
	// Enabled 经验沉淀开关
	Enabled bool
	// MinSuccesses 判级所需最少成功次数
	MinSuccesses int
	// MinPackSuccessRate 能力包判级成功率阈值
	MinPackSuccessRate float64
	// MaxNarrativeExamples 叙述示例数上限
	MaxNarrativeExamples int
}

// ──────────────────────────── 常量 ────────────────────────────
// DefaultFlowEnabled 经验沉淀开关默认值
const DefaultFlowEnabled = true

// DefaultFlowMinSuccesses 判级所需最少成功次数默认值
const DefaultFlowMinSuccesses = 1

// DefaultFlowMinPackSuccessRate 能力包判级成功率阈值默认值
const DefaultFlowMinPackSuccessRate = 0.8

// DefaultFlowMaxNarrativeExamples 叙述示例数上限默认值
const DefaultFlowMaxNarrativeExamples = 5

// ──────────────────────────── 导出函数 ────────────────────────────
// NewOrchestrationConfig 构造并校验（对齐 __post_init__）。
func NewOrchestrationConfig(mode string, topK, maxDepth int, minEdgeConfidence float64, dynamicGraphEnabled bool) (*OrchestrationConfig, error) {
	config := &OrchestrationConfig{
		Mode:                mode,
		TopK:                topK,
		MaxDepth:            maxDepth,
		MinEdgeConfidence:   minEdgeConfidence,
		DynamicGraphEnabled: dynamicGraphEnabled,
	}
	if err := config.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// DefaultOrchestrationConfig 默认配置（对齐 dataclass 默认值）。
func DefaultOrchestrationConfig() (*OrchestrationConfig, error) {
	return NewOrchestrationConfig("fast", 3, 4, 0.7, false)
}

// validate 校验（对齐 config.py:21 __post_init__，步骤顺序不变）。
func (c *OrchestrationConfig) validate() error {
	if c.Mode != "fast" && c.Mode != "beam" {
		return fmt.Errorf("Unsupported orchestration mode: %s", c.Mode)
	}
	if c.TopK < 1 || c.MaxDepth < 1 {
		return fmt.Errorf("top_k and max_depth must be positive.")
	}
	if !(0 <= c.MinEdgeConfidence && c.MinEdgeConfidence <= 1) {
		return fmt.Errorf("min_edge_confidence must be between 0 and 1.")
	}
	return nil
}

// ToDict 序列化（对齐 config.py:29 to_dict，键与顺序逐字）。
func (c *OrchestrationConfig) ToDict() map[string]any {
	return map[string]any{
		"mode":                  c.Mode,
		"top_k":                 c.TopK,
		"max_depth":             c.MaxDepth,
		"min_edge_confidence":   c.MinEdgeConfidence,
		"dynamic_graph_enabled": c.DynamicGraphEnabled,
	}
}

// NewSymphonyFlowConfig 构造并校验（对齐 __post_init__）。
func NewSymphonyFlowConfig(enabled bool, minSuccesses int, minPackSuccessRate float64, maxNarrativeExamples int) (*SymphonyFlowConfig, error) {
	config := &SymphonyFlowConfig{
		Enabled:              enabled,
		MinSuccesses:         minSuccesses,
		MinPackSuccessRate:   minPackSuccessRate,
		MaxNarrativeExamples: maxNarrativeExamples,
	}
	if err := config.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// DefaultSymphonyFlowConfig 默认配置（对齐 dataclass 默认值）。
func DefaultSymphonyFlowConfig() (*SymphonyFlowConfig, error) {
	return NewSymphonyFlowConfig(DefaultFlowEnabled, DefaultFlowMinSuccesses, DefaultFlowMinPackSuccessRate, DefaultFlowMaxNarrativeExamples)
}

// validate 校验（对齐 config.py:54 __post_init__，步骤顺序不变）。
func (c *SymphonyFlowConfig) validate() error {
	if c.MinSuccesses < 1 {
		return fmt.Errorf("min_successes must be positive.")
	}
	if c.MaxNarrativeExamples < 1 {
		return fmt.Errorf("max_narrative_examples must be positive.")
	}
	if !(0 <= c.MinPackSuccessRate && c.MinPackSuccessRate <= 1) {
		return fmt.Errorf("min_pack_success_rate must be between 0 and 1.")
	}
	return nil
}

// ToDict 序列化（对齐 config.py:62 to_dict，键与顺序逐字）。
func (c *SymphonyFlowConfig) ToDict() map[string]any {
	return map[string]any{
		"enabled":                c.Enabled,
		"min_successes":          c.MinSuccesses,
		"min_pack_success_rate":  c.MinPackSuccessRate,
		"max_narrative_examples": c.MaxNarrativeExamples,
	}
}
