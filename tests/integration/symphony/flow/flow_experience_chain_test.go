//go:build integration

// Package symphonyflow 16.8a fake 全链集成套件
// （spec docs/superpowers/specs/2026-12-24-symphony-16.8a-flow-online-design.md §四）。
// 真实跨子系统链路（≥3）：swarm/runtime/symphony（SwarmSymphonyService 提交缝
// + notify 链）→ symphony（SymphonyRuntime SubmitEvolution 真身 + orchestration
// graph_engine 受理降级）→ symphony/flow（蒸馏/评审/打包/原子发布）。
// mock 仅限 LLM 协议端（坏端点驱动叙事降级）与推送缝（宿主缝）。
package symphonyflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// ──────────────────────────── 结构体 ────────────────────────────

// FlowChainSuite fake 全链套件。
type FlowChainSuite struct {
	suite.Suite
	root     string
	svc      *swarmsymphony.SwarmSymphonyService
	pushed   []map[string]any
	pushReqs []string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestFlowChainSuite 套件入口。
func TestFlowChainSuite(t *testing.T) {
	suite.Run(t, new(FlowChainSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// TearDownTest 关闭 runtime 的观测 worker，防止 TempDir 清理竞态。
func (s *FlowChainSuite) TearDownTest() {
	if s.svc != nil {
		if rt, err := s.svc.RuntimeFor(context.Background()); err == nil && rt != nil {
			_ = rt.Aclose()
		}
	}
}

// SetupTest 每用例重建 service + 注入缝。
func (s *FlowChainSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.pushed = nil
	s.pushReqs = nil
	// 全局模型 loader 缝：坏端点（叙事蒸馏走降级路径，不依赖网络返回）
	// Go 无读回缝——用例内不恢复（进程级缝，套件隔离由子进程测试承载）
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"models": map[string]any{"defaults": []any{
			map[string]any{"is_default": true, "model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://127.0.0.1:1"}, "model_config_obj": map[string]any{"model_name": "fake-m"}},
		}}, "preferred_language": "zh"}, nil
	})
	config := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"paths": map[string]any{
			"skills_root": filepath.Join(s.root, "skills"),
			"graph_dir":   filepath.Join(s.root, "graph"),
		},
		"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
	})
	config.Enabled = true
	// 16.10 起观测真身要求先发布静态图（原 16.8a stub 不校验）；seed 匹配 skill:docx/qr 的静态工件。
	publishFlowStaticFixture(s.T(), filepath.Join(s.root, "graph"))
	s.svc = swarmsymphony.NewSwarmSymphonyService()
	s.svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return config, nil }
	// 推送缝：捕获审批卡（宿主缝 mock，边界允许）——transport 收 server_push 信封
	s.svc.SetPushTransport(fakePushTransportIT{fn: func(ctx context.Context, msg map[string]any) error {
		s.pushReqs = append(s.pushReqs, msg["request_id"].(string))
		s.pushed = append(s.pushed, msg)
		return nil
	}})
}

// fakePushTransportIT 推送传输替身（捕获 server_push 信封）。
type fakePushTransportIT struct {
	// fn SendPush 行为
	fn func(ctx context.Context, msg map[string]any) error
}

// SendPush 实现 EvolutionPushTransport。
func (f fakePushTransportIT) SendPush(ctx context.Context, msg map[string]any) error {
	return f.fn(ctx, msg)
}

// fakeApproveAgent 恒 approved 的评审 agent（LLM 协议端 mock）。
type fakeApproveAgent struct{}

// Review 恒返回 approved。
func (fakeApproveAgent) Review(_ context.Context, _ map[string]any) (string, error) {
	return "approved", nil
}

// executionPayload 成功执行图对（16.7 捕获链产物形态）。
func (s *FlowChainSuite) executionPayload(traceID string) map[string]any {
	return map[string]any{
		"trace_id": traceID, "query": "做海报加二维码", "outcome": "success",
		// rail invoke-start 注入的图谱快照（16.7 装配形态：CurrentArtifact 版本锚定）
		"graph_snapshot": map[string]string{"static_revision": "1", "observation_revision": "0"},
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

// TestFake全链_提交到审批卡 端到端：提交→受理降级→蒸馏→候选→推送卡。
func (s *FlowChainSuite) TestFake全链_提交到审批卡() {
	// Host 缺省 min_successes=3（symphony_config.py:71 对齐）——喂三条成功证据达判级
	for _, traceID := range []string{"t1a", "t1b", "t1c"} {
		require.NoError(s.T(), s.svc.SubmitEvolutionAndNotify(context.Background(), nil, s.executionPayload(traceID), "s1", "agent", "c1"))
	}
	// 审批卡已推送（对称降级 receipt + flow 候选）
	require.Len(s.T(), s.pushReqs, 1)
	require.Len(s.T(), s.pushed, 1)
	card := s.pushed[0]["payload"].(map[string]any)
	assert.Equal(s.T(), "chat.ask_user_question", card["event_type"])
	assert.Equal(s.T(), s.pushReqs[0], card["request_id"])
	meta := card["evolution_meta"].(map[string]any)
	assert.Equal(s.T(), "approval", meta["event_kind"])
	assert.Equal(s.T(), "symphony_experience", meta["rail_kind"])
	assert.Equal(s.T(), "install", meta["approval_kind"])
	// 幂等：同候选不重推
	require.NoError(s.T(), s.svc.SubmitEvolutionAndNotify(context.Background(), nil, s.executionPayload("t1"), "s1", "agent", "c1"))
	assert.Len(s.T(), s.pushed, 1)
}

// TestFake全链_候选清单与发布 候选数据源→显式评审→原子发布产物。
func (s *FlowChainSuite) TestFake全链_候选清单与发布() {
	for _, traceID := range []string{"t2a", "t2b", "t2c"} {
		require.NoError(s.T(), s.svc.SubmitEvolutionAndNotify(context.Background(), nil, s.executionPayload(traceID), "s1", "agent", "c1"))
	}
	// 候选清单真数据源（service_candidates.go → flow.ListCandidates）
	list := s.svc.ListExperienceCandidates(context.Background())
	assert.Equal(s.T(), true, list["enabled"])
	candidates := list["candidates"].([]map[string]any)
	require.Len(s.T(), candidates, 1)
	recipeID := candidates[0]["recipe_id"].(string)
	require.NotEmpty(s.T(), recipeID)
	assert.Equal(s.T(), 1, candidates[0]["recipe_version"])

	// runtime→flow：换确定性评审 agent（LLM 协议端 mock，边界允许——
	// Python Gate 无 agent → needs_human_review，review.py:116 对齐）
	runtime, err := s.svc.RuntimeFor(context.Background())
	require.NoError(s.T(), err)
	require.NotNil(s.T(), runtime.FlowEngine)
	runtime.FlowEngine.Gate = flow.NewPackageReviewGate(fakeApproveAgent{})

	prep := runtime.FlowEngine.ReviewAndPrepareInstall(recipeID, 1, "skill")
	require.NotNil(s.T(), prep)
	require.Equal(s.T(), flow.VerdictApproved, prep.Verdict, "reasons=%v", prep.Reasons)
	require.NotEmpty(s.T(), prep.ArtifactDir)
	// 产物断言：SkillPackAdapter v1 仅渲染 SKILL.md（render.go:300 对齐 render.py），
	// swarmflow/run.py + dependencies.yaml 属默认 SkillAdapter 形态
	for _, rel := range []string{"SKILL.md"} {
		_, statErr := os.Stat(filepath.Join(prep.ArtifactDir, rel))
		assert.NoError(s.T(), statErr, "missing %s", rel)
	}
	// acknowledge 后未确认候选清空（重推不再发生）
	assert.True(s.T(), runtime.FlowEngine.AcknowledgeCandidate(recipeID, 1))
}

// TestFake全链_defer重推 defer 释放守卫 → 后续成功任务重推。
func (s *FlowChainSuite) TestFake全链_defer重推() {
	for _, traceID := range []string{"t3a", "t3b", "t3c"} {
		require.NoError(s.T(), s.svc.SubmitEvolutionAndNotify(context.Background(), nil, s.executionPayload(traceID), "s1", "agent", "c1"))
	}
	require.Len(s.T(), s.pushed, 1)
	meta := s.pushed[0]["payload"].(map[string]any)["evolution_meta"].(map[string]any)
	recipeID := meta["recipe_id"].(string)
	// defer：清守卫 + release 候选（service.py:944 defer_candidate）
	s.svc.DeferCandidate(recipeID, 1)
	// Python 语义：released 候选经下一次成功任务的未确认候选重发通道再次提供
	// （engine.py:108 submit 未插入分支 → unacknowledged candidates → notify）
	require.NoError(s.T(), s.svc.SubmitEvolutionAndNotify(context.Background(), nil, s.executionPayload("t3d"), "s2", "agent", "c2"))
	assert.Len(s.T(), s.pushed, 2)
	// 手动重发路径（skills.experience.request）：v1 快照在 min_successes 判级前保存、
	// status 未 active——真实语义下 GetCandidate(v1)=nil → not found（Python read_recipe
	// 同款：version>0 只读 versions/v{N}.json 历史快照，store.py:174）
	resp := s.svc.RequestExperienceCandidate(context.Background(), recipeID, 1, "s2", "c2")
	assert.Equal(s.T(), false, resp["success"])
	assert.Equal(s.T(), "candidate_not_found", resp["reason"])
}

// publishFlowStaticFixture 发布 16.8a flow 夹具引用的静态图（版本 1，节点 skill:docx / skill:qr）。
func publishFlowStaticFixture(t *testing.T, graphDir string) {
	t.Helper()
	payload := map[string]any{
		"schema_version":  "1.0",
		"generated_at":    "2026-08-25T00:00:00+00:00",
		"source_snapshot": map[string]any{"snapshot_id": "1"},
		"capabilities": []any{
			map[string]any{"capability_id": "docx", "capability_type": "skill", "name": "docx", "inputs": []any{}, "outputs": []any{}},
			map[string]any{"capability_id": "qr", "capability_type": "skill", "name": "qr", "inputs": []any{}, "outputs": []any{}},
		},
		"nodes": []any{
			map[string]any{"id": "skill:docx", "type": "skill"},
			map[string]any{"id": "skill:qr", "type": "skill"},
		},
		"edges": []any{
			map[string]any{"source": "skill:docx", "target": "skill:qr", "type": "can_feed", "confidence": 0.8},
		},
		"lookup":                map[string]any{},
		"capability_hashes":     map[string]any{"skill:docx": "content-docx", "skill:qr": "content-qr"},
		"graph_identity_hashes": map[string]any{"skill:docx": "graph-docx", "skill:qr": "graph-qr"},
		"build_protocol_hash":   "protocol-v1",
	}
	if _, err := artifactstore.NewGraphArtifactStore(graphDir).Publish(payload, "1"); err != nil {
		t.Fatalf("publish flow static graph: %v", err)
	}
}
