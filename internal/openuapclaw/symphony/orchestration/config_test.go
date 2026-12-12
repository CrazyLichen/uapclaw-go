// config.go 单元测试：OrchestrationConfig 与 SymphonyFlowConfig 校验与序列化。
package orchestration

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestDefaultOrchestrationConfig 默认值与序列化
func TestDefaultOrchestrationConfig(t *testing.T) {
	config, err := DefaultOrchestrationConfig()
	if err != nil {
		t.Fatalf("默认配置构造失败: %v", err)
	}
	want := map[string]any{
		"mode":                  "fast",
		"top_k":                 3,
		"max_depth":             4,
		"min_edge_confidence":   0.7,
		"dynamic_graph_enabled": false,
	}
	if diff := cmp.Diff(want, config.ToDict()); diff != "" {
		t.Errorf("ToDict 不一致 (-want +got):\n%s", diff)
	}
}

// TestOrchestrationConfig_非法模式返回错误
func TestOrchestrationConfig_非法模式返回错误(t *testing.T) {
	_, err := NewOrchestrationConfig("greedy", 3, 4, 0.7, false)
	if err == nil || err.Error() != "Unsupported orchestration mode: greedy" {
		t.Errorf("期望模式错误，got: %v", err)
	}
}

// TestOrchestrationConfig_非正深度返回错误
func TestOrchestrationConfig_非正深度返回错误(t *testing.T) {
	if _, err := NewOrchestrationConfig("fast", 0, 4, 0.7, false); err == nil || err.Error() != "top_k and max_depth must be positive." {
		t.Errorf("期望 top_k 错误，got: %v", err)
	}
	if _, err := NewOrchestrationConfig("fast", 3, 0, 0.7, false); err == nil || err.Error() != "top_k and max_depth must be positive." {
		t.Errorf("期望 max_depth 错误，got: %v", err)
	}
}

// TestOrchestrationConfig_置信度越界返回错误
func TestOrchestrationConfig_置信度越界返回错误(t *testing.T) {
	if _, err := NewOrchestrationConfig("fast", 3, 4, 1.1, false); err == nil || err.Error() != "min_edge_confidence must be between 0 and 1." {
		t.Errorf("期望置信度错误，got: %v", err)
	}
	if _, err := NewOrchestrationConfig("fast", 3, 4, -0.1, false); err == nil {
		t.Errorf("负置信度应报错")
	}
}

// TestDefaultSymphonyFlowConfig 默认值与序列化
func TestDefaultSymphonyFlowConfig(t *testing.T) {
	config, err := DefaultSymphonyFlowConfig()
	if err != nil {
		t.Fatalf("默认配置构造失败: %v", err)
	}
	want := map[string]any{
		"enabled":                true,
		"min_successes":          1,
		"min_pack_success_rate":  0.8,
		"max_narrative_examples": 5,
	}
	if diff := cmp.Diff(want, config.ToDict()); diff != "" {
		t.Errorf("ToDict 不一致 (-want +got):\n%s", diff)
	}
}

// TestSymphonyFlowConfig_非法参数返回错误
func TestSymphonyFlowConfig_非法参数返回错误(t *testing.T) {
	if _, err := NewSymphonyFlowConfig(true, 0, 0.8, 5); err == nil || err.Error() != "min_successes must be positive." {
		t.Errorf("期望 min_successes 错误，got: %v", err)
	}
	if _, err := NewSymphonyFlowConfig(true, 1, 0.8, 0); err == nil || err.Error() != "max_narrative_examples must be positive." {
		t.Errorf("期望 max_narrative_examples 错误，got: %v", err)
	}
	if _, err := NewSymphonyFlowConfig(true, 1, 1.1, 5); err == nil || err.Error() != "min_pack_success_rate must be between 0 and 1." {
		t.Errorf("期望成功率错误，got: %v", err)
	}
}
