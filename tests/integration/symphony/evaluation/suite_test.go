//go:build integration

package symphonyevaluation

import (
	"context"
	"github.com/stretchr/testify/suite"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"strings"
	"sync"
	"testing"
)

// EvaluationChainSuite 16.9 评估包集成套件入口。
type EvaluationChainSuite struct {
	isuite.BaseIntegrationSuite
}

// TestEvaluationChainSuite 套件入口（audit 门禁要求 suite.Run）。
func TestEvaluationChainSuite(t *testing.T) {
	suite.Run(t, new(EvaluationChainSuite))
}

// SetupSuite 初始化基础套件。
func (s *EvaluationChainSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
}

// TearDownSuite 清理基础套件。
func (s *EvaluationChainSuite) TearDownSuite() {
	s.BaseIntegrationSuite.TearDownSuite()
}

// chainProvider 协议边界假能力清单源（固定单技能）
type chainProvider struct {
	descriptors []*models.CapabilityDescriptor
}

// Capabilities 实现 interfaces.CapabilityProvider
func (p *chainProvider) Capabilities(context.Context) ([]*models.CapabilityDescriptor, error) {
	return p.descriptors, nil
}

// SourceSnapshot 实现 interfaces.CapabilityProvider
func (p *chainProvider) SourceSnapshot(context.Context) (*models.SourceSnapshot, error) {
	count := len(p.descriptors)
	snapshot, _ := models.NewSourceSnapshot("snap-eval-chain", "skill-folder", "hash-chain", nil, &count, nil)
	return snapshot, nil
}

// chainLLM 协议边界假模型（脚本化 JSON 判分响应 + 缓存签名）
type chainLLM struct {
	mu        sync.Mutex
	calls     int
	prompts   []string
	response  string
	signature string
}

// chainAssistantMessage 对象形态模型响应（content 承载 JSON 文本）
type chainAssistantMessage struct {
	Content string
}

// Invoke 实现 interfaces.SymphonyLLM
func (l *chainLLM) Invoke(_ context.Context, messages interfaces.SymphonyMessages,
	_ *interfaces.InvokeOptions) (any, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	if len(messages.Items) > 0 {
		if content, ok := messages.Items[0]["content"].(string); ok {
			l.prompts = append(l.prompts, content)
		}
	}
	return &chainAssistantMessage{Content: l.response}, nil
}

// CacheSignature 扩展签名（套件缓存签名输入）
func (l *chainLLM) CacheSignature() string { return l.signature }

// chainCase 构造直接评估轨迹用例（合法 OpenAI 消息形态 + 两次工具调用）
func chainCase() models.EvaluationCase {
	success := true
	ttft := 120.0
	e2e := 900.0
	return models.EvaluationCase{
		CaseID:         "case_chain_1",
		CapabilityID:   "skill_flight",
		CapabilityType: "skill",
		Query:          "订明天去上海的机票",
		Output:         "已为您预订明天上海航班 MU5101",
		Success:        &success,
		Latency:        &models.Latency{TTFT: &ttft, E2E: &e2e},
		Message: []map[string]any{
			{"role": "user", "content": "订明天去上海的机票"},
			{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "tc1", "type": "function",
					"function": map[string]any{"name": "flight_booking", "arguments": "{}"}},
				map[string]any{"id": "tc2", "type": "function",
					"function": map[string]any{"name": "payment", "arguments": "{}"}},
			}},
			{"role": "tool", "tool_call_id": "tc1", "content": "MU5101 余票充足"},
			{"role": "tool", "tool_call_id": "tc2", "content": "支付成功"},
		},
	}
}

// chainDescriptor 构造能力描述符
func chainDescriptor() *models.CapabilityDescriptor {
	return &models.CapabilityDescriptor{
		CapabilityID:   "skill_flight",
		CapabilityType: "skill",
		Name:           "flight_booking",
		Description:    "查询并预订机票，支持指定日期与城市",
		Classification: "travel",
		Tags:           []string{"机票", "出行"},
		ContentHash:    "hash_flight_chain",
		Inputs:         []models.CapabilityIO{{Name: "city", Type: "string"}},
		Outputs:        []models.CapabilityIO{{Name: "ticket", Type: "string"}},
	}
}

// defaultChainService 构造带默认套件注入的真 FingerprintService
func defaultChainService(root string, llm interfaces.SymphonyLLM) (*fingerprint.FingerprintService, error) {
	settings := fingerprint.DefaultFingerprintSettings()
	settings.EnableLLMEvaluation = true
	settings.EnableLLMExtraction = false
	settings.CacheEnabled = true
	return fingerprint.NewFingerprintService(&chainProvider{
		descriptors: []*models.CapabilityDescriptor{chainDescriptor()},
	}, root, llm, settings, nil /* 默认 EvaluationSuite 注入 */, nil)
}

// TestEvaluationChain_DefaultSuiteFullChain 全链：默认套件注入→9 指标→真实 LLM 判分→缓存复用
func (s *EvaluationChainSuite) TestEvaluationChain_DefaultSuiteFullChain() {
	ctx := s.Ctx
	root := s.T().TempDir()
	llm := &chainLLM{response: `{"score":1.0,"reason":"ok"}`, signature: "chain-llm-v1"}
	service, err := defaultChainService(root, llm)
	s.Require().NoError(err)

	artifact, err := service.Build(ctx, false, []models.EvaluationCase{chainCase()}, nil, nil)
	s.Require().NoError(err)
	s.Require().Len(artifact.Fingerprints, 1)
	fp := artifact.Fingerprints[0]
	s.Require().NotNil(fp.Quality)
	s.Equal("skill_flight", fp.Quality.CapabilityID)
	s.Equal("skill", fp.Quality.CapabilityType)
	s.Nil(fp.Quality.Score)
	s.Equal(1, fp.Quality.SampleCount)
	s.Equal(models.QualityConfidenceLow, fp.Quality.Confidence)
	s.Equal("per_metric", fp.Quality.Details["aggregation"])
	s.Equal("not_computed", fp.Quality.Details["composite_score"])

	metrics := map[string]models.MetricResult{}
	for _, metric := range fp.Quality.Metrics {
		metrics[metric.MetricID] = metric
	}
	s.Require().Len(metrics, 9)
	// 静态三分支
	s.Equal(models.MetricStatusPass, metrics["structure_conformance"].Status)
	s.Equal(models.MetricStatusPass, metrics["description_quality"].Status)
	s.Equal(models.MetricStatusPass, metrics["classification_consistency"].Status)
	// 轨迹六分支
	s.Equal(models.MetricStatusPass, metrics["success_rate"].Status)
	s.Equal(models.MetricStatusObserved, metrics["latency"].Status)
	s.Equal(models.MetricStatusPass, metrics["accuracy"].Status)
	s.Equal(models.MetricStatusPass, metrics["completeness"].Status)
	s.Equal(models.MetricStatusPass, metrics["capability_selection"].Status)
	s.Equal(models.MetricStatusPass, metrics["composition_effectiveness"].Status)
	// 无任何 error 降级
	for _, metric := range fp.Quality.Metrics {
		s.NotEqual(models.MetricStatusError, metric.Status, "metric=%s", metric.MetricID)
	}
	// LLM 实际判分：2 静态 + 4 轨迹 = 6 次
	llm.mu.Lock()
	firstCalls := llm.calls
	prompts := append([]string{}, llm.prompts...)
	llm.mu.Unlock()
	s.Equal(6, firstCalls)
	s.Require().Len(prompts, 6)
	joined := strings.Join(prompts, "\n---\n")
	s.Contains(joined, "准确性三值评分标准：")
	s.Contains(joined, "clearly states what the capability does")
	s.Contains(joined, "Evaluation data:")
	s.Contains(joined, `"reference_time_source":"evaluation_time"`)

	// 二次构建：缓存复用（评估签名命中，LLM 不再被调用）
	artifact2, err := service.Build(ctx, false, []models.EvaluationCase{chainCase()}, nil, nil)
	s.Require().NoError(err)
	llm.mu.Lock()
	secondCalls := llm.calls
	llm.mu.Unlock()
	s.Equal(firstCalls, secondCalls)
	s.Require().NotNil(artifact2.Fingerprints[0].Quality)
	s.Equal(len(fp.Quality.Metrics), len(artifact2.Fingerprints[0].Quality.Metrics))
	for index := range fp.Quality.Metrics {
		s.Equal(fp.Quality.Metrics[index].MetricID, artifact2.Fingerprints[0].Quality.Metrics[index].MetricID)
		s.Equal(fp.Quality.Metrics[index].Status, artifact2.Fingerprints[0].Quality.Metrics[index].Status)
	}
}
