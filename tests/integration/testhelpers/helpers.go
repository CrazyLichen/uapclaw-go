package testhelpers

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sessioninteraction "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/modalityprobe"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// MockModelAPIBase MockLLM 配置模板使用的占位端点（模态探测缓存键同源）
	MockModelAPIBase = "http://127.0.0.1:1"
	// MockModelName MockLLM 配置模板使用的占位模型名（模态探测缓存键同源）
	MockModelName = "mock-model"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// SetupMockModalityProbeIsolation 预填图像模态探测缓存（不支持），隔离后台探测对 MockLLM 队列的干扰。
//
// 建 DeepAgent 时后台模态探测会真实发起 Invoke，消费 MockLLM 的排队响应，
// 打乱用例的响应队列设计（TodoPanel 实证：首个 todo_create 剧本被探测吃掉）。
// apiBase/modelName 应与写入 config.yaml 的模型键一致，可由 MockModelAPIBase /
// MockModelName 传入；用例专门测试模态探测时另行清空缓存。
func SetupMockModalityProbeIsolation(apiBase, modelName string) {
	modalityprobe.ResetImageSupportCache()
	modalityprobe.SetCachedImageSupport(modalityprobe.ProbeCacheKey{
		APIBase:   apiBase,
		ModelName: modelName,
	}, false)
}

// AssertInterruptResult 验证 result_type=="interrupt" 并提取中断信息。
// 对齐 Python assert_interrupt_result(result, expected_count)。
// expectedCount < 0 时跳过数量断言（并发工具数量不确定的场景）。
func AssertInterruptResult(t testing.TB, result map[string]any, expectedCount int) (interruptIDs []string, stateList []any) {
	t.Helper()
	require.NotNil(t, result, "结果不应为 nil")

	resultType, ok := result["result_type"].(string)
	require.True(t, ok, "应包含 result_type 字段")
	assert.Equal(t, "interrupt", resultType, "result_type 应为 interrupt")

	ids, ok := result["interrupt_ids"]
	if ok && ids != nil {
		// 生产侧 BuildInterruptResult 产出 []any（对齐 Python 通用 list），
		// 兼容历史 []string 形态，避免静默得到空切片。
		switch v := ids.(type) {
		case []any:
			for _, e := range v {
				if s, ok := e.(string); ok {
					interruptIDs = append(interruptIDs, s)
				}
			}
		case []string:
			interruptIDs = v
		}
	}
	if expectedCount >= 0 {
		assert.Equal(t, expectedCount, len(interruptIDs), "interrupt_ids 数量")
	}

	state, ok := result["state"]
	if ok && state != nil {
		stateList, _ = state.([]any)
	}
	if expectedCount >= 0 {
		assert.Equal(t, expectedCount, len(stateList), "state 列表数量")
	}

	return interruptIDs, stateList
}

// AssertAnswerResult 验证 result_type=="answer"。
// 对齐 Python assert_answer_result(result)。
func AssertAnswerResult(t testing.TB, result map[string]any) {
	t.Helper()
	require.NotNil(t, result, "结果不应为 nil")

	resultType, ok := result["result_type"].(string)
	require.True(t, ok, "应包含 result_type 字段")
	assert.Equal(t, "answer", resultType, "result_type 应为 answer")
}

// ConfirmInterrupt 构造确认中断的 InteractiveInput。
// 对齐 Python confirm_interrupt(tool_call_id, auto_confirm=False)。
func ConfirmInterrupt(toolCallID string, autoConfirm bool) *sessioninteraction.InteractiveInput {
	return &sessioninteraction.InteractiveInput{
		UserInputs: map[string]any{
			toolCallID: map[string]any{
				"approved":     true,
				"feedback":     "Confirm",
				"auto_confirm": autoConfirm,
			},
		},
	}
}

// RejectInterrupt 构造拒绝中断的 InteractiveInput。
// 对齐 Python reject_interrupt(tool_call_id, feedback="Reject")。
func RejectInterrupt(toolCallID string, feedback string) *sessioninteraction.InteractiveInput {
	if feedback == "" {
		feedback = "Reject"
	}
	return &sessioninteraction.InteractiveInput{
		UserInputs: map[string]any{
			toolCallID: map[string]any{
				"approved": false,
				"feedback": feedback,
			},
		},
	}
}

// GetToolNameFromState 从 state payload 提取 tool_name。
// 对齐 Python get_tool_name_from_state(state_item)。
func GetToolNameFromState(stateItem any) string {
	if stateItem == nil {
		return ""
	}
	// 尝试 OutputSchema 格式
	if schema, ok := stateItem.(interface{ GetPayload() any }); ok {
		payload := schema.GetPayload()
		return extractToolNameFromPayload(payload)
	}
	// 尝试 map 格式
	if m, ok := stateItem.(map[string]any); ok {
		if payload, ok := m["payload"]; ok {
			return extractToolNameFromPayload(payload)
		}
	}
	return ""
}

// GetFilePathFromState 从 state payload 提取 filepath。
// 对齐 Python get_filepath_from_state(state_item)。
func GetFilePathFromState(stateItem any) string {
	if stateItem == nil {
		return ""
	}
	var payload any
	if schema, ok := stateItem.(interface{ GetPayload() any }); ok {
		payload = schema.GetPayload()
	} else if m, ok := stateItem.(map[string]any); ok {
		payload = m["payload"]
	}
	if payload == nil {
		return ""
	}
	return extractFilePathFromPayload(payload)
}

// InterruptIDsOf 从 Invoke 结果中取出 interrupt_ids 字符串切片。
// 生产侧 BuildInterruptResult 产出 []any（对齐 Python 通用 list），
// 兼容历史 []string 形态；不存在或形态不符时返回 nil。
func InterruptIDsOf(result map[string]any) []string {
	ids, ok := result["interrupt_ids"]
	if !ok || ids == nil {
		return nil
	}
	switch v := ids.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return v
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// extractToolNameFromPayload 从 payload 中提取 tool_name。
func extractToolNameFromPayload(payload any) string {
	if payload == nil {
		return ""
	}
	// 尝试 InteractionOutput 格式
	if output, ok := payload.(*sessioninteraction.InteractionOutput); ok {
		if output.Value != nil {
			if m, ok := output.Value.(map[string]any); ok {
				if name, ok := m["tool_name"].(string); ok {
					return name
				}
			}
		}
	}
	// 尝试 map 格式
	if m, ok := payload.(map[string]any); ok {
		if v, ok := m["tool_name"]; ok {
			if name, ok := v.(string); ok {
				return name
			}
		}
		// 嵌套 value
		if v, ok := m["value"]; ok {
			return extractToolNameFromPayload(v)
		}
	}
	return ""
}

// extractFilePathFromPayload 从 payload 中提取 filepath。
func extractFilePathFromPayload(payload any) string {
	if payload == nil {
		return ""
	}
	if m, ok := payload.(map[string]any); ok {
		if v, ok := m["tool_args"]; ok {
			if args, ok := v.(map[string]any); ok {
				if fp, ok := args["filepath"].(string); ok {
					return fp
				}
			}
		}
		if v, ok := m["value"]; ok {
			return extractFilePathFromPayload(v)
		}
	}
	return ""
}
