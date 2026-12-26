//go:build integration && llm

// Package symphonyflow 16.8a 真模型蒸馏冒烟（spec §四.3）：
// 沿 16.7 e2e 形态——方舟 Coding Plan 真模型跑一轮蒸馏→候选产出断言。
// 结构存在性断言（不断言具体文案）。env 缺 key 时 Skip。
package symphonyflow

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// LLMSmokeSuite 真模型冒烟套件。
type LLMSmokeSuite struct {
	suite.Suite
	root string
	svc  *swarmsymphony.SwarmSymphonyService
}

// TestLLMSmokeSuite 套件入口。
func TestLLMSmokeSuite(t *testing.T) {
	if os.Getenv("LLM_API_KEY") == "" && os.Getenv("ARK_API_KEY") == "" {
		t.Skip("真模型冒烟需 LLM_API_KEY/ARK_API_KEY")
	}
	suite.Run(t, new(LLMSmokeSuite))
}

// TearDownTest 关闭 runtime 的观测 worker，防止 TempDir 清理竞态。
func (s *LLMSmokeSuite) TearDownTest() {
	if s.svc != nil {
		if rt, err := s.svc.RuntimeFor(context.Background()); err == nil && rt != nil {
			_ = rt.Aclose()
		}
	}
}

// SetupTest 装配真模型 service。
func (s *LLMSmokeSuite) SetupTest() {
	s.root = s.T().TempDir()
	apiBase := os.Getenv("LLM_API_BASE")
	if apiBase == "" {
		apiBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	model := os.Getenv("LLM_MODEL")
	if model == "" {
		model = "deepseek-v4.1-flash"
	}
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("ARK_API_KEY")
	}
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"models": map[string]any{"defaults": []any{
			map[string]any{"is_default": true, "model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": apiKey, "api_base": apiBase}, "model_config_obj": map[string]any{"model_name": model}},
		}}, "preferred_language": "zh"}, nil
	})
	config := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"paths": map[string]any{
			"skills_root": s.root + "/skills",
			"graph_dir":   s.root + "/graph",
		},
		"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
	})
	config.Enabled = true
	// 16.10 观测门禁：静态图必须先发布（观察服务 currentStaticIndex 要求）
	store := artifactstore.NewGraphArtifactStore(config.Paths.GraphDir)
	if _, err := store.Publish(map[string]any{
		"schema_version":  "1.0",
		"generated_at":    "2026-08-25T00:00:00+00:00",
		"source_snapshot": map[string]any{"snapshot_id": "1"},
		"capabilities":    []any{},
		"nodes":           []any{},
		"edges":           []any{},
		"lookup":          map[string]any{},
	}, "1"); err != nil {
		s.T().Fatalf("publish static graph: %v", err)
	}
	s.svc = swarmsymphony.NewSwarmSymphonyService()
	s.svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return config, nil }
	// 推送缝直吞（冒烟只验证候选产出，不验证卡片投递）
	s.svc.SetPushTransport(fakePushTransportIT{fn: func(ctx context.Context, msg map[string]any) error {
		return nil
	}})
}

// executionPayload 成功执行图对（同 fake 套件形态）。
func (s *LLMSmokeSuite) executionPayload(traceID string) map[string]any {
	return map[string]any{
		"trace_id": traceID, "query": "做海报加二维码", "outcome": "success",
		"graph_snapshot": map[string]any{"static_revision": "1", "observation_revision": "0"},
		"graph": map[string]any{
			"id": "g-" + traceID, "type": "execution_graph", "directed": true,
			"nodes": map[string]any{
				"skill:docx": map[string]any{"label": "skill", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "文档"}},
				"skill:qr":   map[string]any{"label": "skill", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "二维码"}},
			},
			"edges": []any{
				map[string]any{"source": "skill:docx", "target": "skill:qr", "relation": "can_feed", "metadata": map[string]any{"success": true}},
			},
		},
	}
}

// TestLLM_真模型蒸馏候选 真模型一轮蒸馏→候选非空。
func (s *LLMSmokeSuite) TestLLM_真模型蒸馏候选() {
	for _, traceID := range []string{"t1", "t2", "t3"} {
		require.NoError(s.T(), s.svc.SubmitEvolutionAndNotify(context.Background(), nil, s.executionPayload(traceID), "s1", "agent", "c1"))
	}
	list := s.svc.ListExperienceCandidates(context.Background())
	candidates := list["candidates"].([]map[string]any)
	require.NotEmpty(s.T(), candidates)
	// 结构存在性断言（不断言具体文案——真模型输出不定）
	require.NotEmpty(s.T(), candidates[0]["name"])
	require.NotEmpty(s.T(), candidates[0]["structure"])
	require.NotEmpty(s.T(), candidates[0]["applicability"])
}
