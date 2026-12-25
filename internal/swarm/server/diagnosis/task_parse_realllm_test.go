//go:build llm

package diagnosis

import (
	"encoding/json"
	"fmt"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/attribution"
	"github.com/uapclaw/uapclaw-go/internal/swarm/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/diagnosis"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestTaskParseAdapter_真模型判定（llm tag）：用 /tmp/reward_task_parse_debug.json
// 里的真实 digest 走 buildTaskParseModel 适配器，验证真模型判定；api_base 指向
// 捕获代理时同时留痕 wire 请求。无 key Skip。
func TestTaskParseAdapter_真模型判定(t *testing.T) {
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		t.Skip("LLM_API_KEY 未设置")
	}
	apiBase := os.Getenv("LLM_API_BASE")
	if apiBase == "" {
		apiBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	digestPath := "/tmp/reward_task_parse_debug.json"
	if _, err := os.Stat(digestPath); err != nil {
		t.Skip("需要 task_parse 调试 digest（UAPCLAW_REWARD_DEBUG=1 先跑一次 e2e 生成）")
	}
	digestBytes, err := os.ReadFile(digestPath)
	require.NoError(t, err)
	digest := string(digestBytes)
	if idx := indexOf(digest, "=====DIGEST=====\n"); idx >= 0 {
		digest = digest[idx+len("=====DIGEST=====\n"):]
	}
	model := newTestDiagnosisModel(apiBase, apiKey)
	adapter, err := buildTaskParseModel(model)
	require.NoError(t, err)
	response, invokeErr := adapter.Invoke(
		[]map[string]any{
			{"role": "system", "content": ""},
			{"role": "user", "content": digest},
		},
		attribution.TaskParseTools(),
	)
	require.NoError(t, invokeErr, "task_parse 调用应成功")
	for _, call := range response.ToolCalls {
		t.Logf("call: %v %v", call["name"], call["arguments"])
	}
}

// newTestDiagnosisModel 测试用诊断模型（诊断包导出面：resolved 经 Export 读面）。
func newTestDiagnosisModel(apiBase, apiKey string) *diagnosis.ResolvedDiagnosisModel {
	route := common.ResolvedModel{
		ModelID: "real_e2e_model", ModelName: os.Getenv("LLM_MODEL_NAME"),
		Provider: "OpenAI", APIBase: apiBase, APIKey: apiKey,
		ClientOptions: map[string]any{},
	}
	return diagnosis.NewResolvedDiagnosisModelFromSelection(route)
}

// indexOf 子串定位。
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

var _ = json.Marshal
var _ = fmt.Sprintf
