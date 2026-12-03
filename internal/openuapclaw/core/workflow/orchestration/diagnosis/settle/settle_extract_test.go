package settle

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"

	"context"
	"errors"
	serveradapter "github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

const goodExtractJSON = `以下是抽取结果：
{"symptom_brief":"推送收不到","root_cause_brief":"证书过期","component":"推送服务",
 "steps":["检查证书有效期","查 TLS handshake 日志"],
 "triples":[{"subject":"推送收不到","predicate":"归类","object":"证书过期"},
            {"subject":"证书过期","predicate":"方案","object":"更换证书并轮换"},
            {"subject":"证书过期","predicate":"影响","object":"推送服务"},
            {"subject":"x","predicate":"未知谓词","object":"y"},
            {"subject":"","predicate":"归类","object":"z"}]}`

// TestExtractFive_契约 五项输出 + 谓词白名单外/空实体条目跳过（主 spec §5.3 合法边表）
func TestExtractFive_契约(t *testing.T) {
	rt := NewExtractRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		assert.Contains(t, prompt, "案例正文") // 输入=正文+结论
		assert.Contains(t, prompt, "换证书")  // 结论三段进 prompt
		return goodExtractJSON, nil
	})
	out, err := rt.ExtractFive(context.Background(),
		"表象：推送收不到\n根因：证书过期",
		diagstate.DiagnosisConclusion{RootCause: "证书过期", Solution: "换证书"})
	require.NoError(t, err)
	assert.Equal(t, "推送收不到", out.SymptomBrief)
	assert.Equal(t, "证书过期", out.RootCauseBrief)
	assert.Equal(t, "推送服务", out.Component)
	require.Len(t, out.Steps, 2)
	require.Len(t, out.Triples, 3) // 白名单 3 条保留，未知谓词/空实体 2 条跳过
	assert.Equal(t, "归类", out.Triples[0].Predicate)
	assert.NotNil(t, out.Triples[0].Metadata)
}

// TestExtractFive_LLM失败如实上抛 降级归档由 archive 层处置（spec §5.4）
func TestExtractFive_LLM失败如实上抛(t *testing.T) {
	rt := NewExtractRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return "", errors.New("boom")
	})
	_, err := rt.ExtractFive(context.Background(), "正文", diagstate.DiagnosisConclusion{})
	require.Error(t, err)
}

// TestExtractFive_坏JSON如实上抛 llmjson 修复链仍失败 → error（不静默）
func TestExtractFive_坏JSON如实上抛(t *testing.T) {
	rt := NewExtractRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return "完全不是 JSON 的输出", nil
	})
	_, err := rt.ExtractFive(context.Background(), "正文", diagstate.DiagnosisConclusion{})
	require.Error(t, err)
}

// TestExtractFive_未装配降级 nil 缝 → 恒 error（GuidanceRuntime 同款纪律）
func TestExtractFive_未装配降级(t *testing.T) {
	rt := NewExtractRuntime(nil)
	_, err := rt.ExtractFive(context.Background(), "正文", diagstate.DiagnosisConclusion{})
	require.Error(t, err)
}

// TestNewExtractRuntime_response_format 结构化输出走协议级 response_format
// （2026-12-16 拍板：prompt 格式约束不稳定，协议约束才可靠；llmjson 修复链仅兜底）。
// 真实 Model（BuildModelFromEntry 指向 httptest 端点）断言请求体携带
// response_format=json_object 且五项契约在真调用链下成立。
func TestNewExtractRuntime_response_format(t *testing.T) {
	var reqBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqBody, _ = io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{
				"role": "assistant", "content": goodExtractJSON,
			}}},
		})
	}))
	defer srv.Close()
	mcc := map[string]any{"model_name": "test-json", "client_provider": "OpenAI",
		"api_key": "k", "api_base": srv.URL}
	model, err := serveradapter.BuildModelFromEntry(mcc, nil)
	require.NoError(t, err)
	rt := NewExtractRuntime(model)
	out, err := rt.ExtractFive(context.Background(), "表象：推送收不到",
		diagstate.DiagnosisConclusion{RootCause: "证书过期"})
	require.NoError(t, err)
	require.Equal(t, "推送收不到", out.SymptomBrief)
	require.Contains(t, string(reqBody), `"response_format"`)
	require.Contains(t, string(reqBody), `"json_object"`)
}
