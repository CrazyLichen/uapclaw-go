//go:build integration

package skillpack_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill/skillpack"
)

type SkillPackIntegrationSuite struct {
	suite.Suite
	root string
	sm   *skill.SkillManager
}

func TestSkillPackIntegrationSuite(t *testing.T) {
	suite.Run(t, new(SkillPackIntegrationSuite))
}

func (s *SkillPackIntegrationSuite) SetupSuite() {
	s.root = s.T().TempDir()
	s.sm = skill.NewSkillManager(s.root)
	skillsDir := s.sm.SkillsDir()
	writeIt := func(rel, body string) {
		p := filepath.Join(skillsDir, rel)
		s.Require().NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		s.Require().NoError(os.WriteFile(p, []byte(body), 0o644))
	}
	writeIt("skill-a/SKILL.md", "---\nname: skill-a\ndescription: A\n---\n# skill-a\n")
	writeIt("skill-b/SKILL.md", "---\nname: skill-b\ndescription: B\n---\n# skill-b\n")
	writeIt("demo-pack/SKILL.md", "---\nname: demo-pack\nkind: skillpack\ndescription: Demo pack\nskills:\n  - skill-a\n  - skill-b\n---\n## When to use\nx\n## Do not use\nx\n## Required inputs\nx\n## Side effects and confirmation\nx\n## Included Skills\nx\n## Execution Process\n1. run skill-a\n## Failure handling\nx\n## Final output\nx\n")
	idx := map[string]any{
		"schema_version": 2, "current_version": "1.0.0", "installed_asset_id": "asset-a",
		"versions": []any{map[string]any{
			"version": "1.0.0", "storage_id": "ver-old000000001", "source": "skillhub",
			"created_at": "2026-12-27T00:00:00Z", "updated_at": "2026-12-27T00:00:00Z",
		}},
	}
	raw, err := json.Marshal(idx)
	s.Require().NoError(err)
	writeIt("skill-a/.archive/versions/index.json", string(raw))
	writeIt("skill-a/.archive/versions/content/ver-old000000001/SKILL.md", "---\nname: skill-a\ndescription: A\n---\n# old\n")
	writeIt("skill-a/SKILL.md", "---\nname: skill-a\ndescription: A\n---\n# new\n")
}

func (s *SkillPackIntegrationSuite) Test01_MySkillsFilesVersionsGraphAndRestore() {
	ctx := context.Background()
	list, err := s.sm.HandleSkillsList(ctx, map[string]any{})
	s.Require().NoError(err)
	foundPack := false
	for _, item := range list["skills"].([]map[string]any) {
		if item["name"] == "demo-pack" {
			foundPack = true
			s.Equal("skillpack", item["skill_type"])
			s.Equal(2, item["member_count"])
			s.Equal(false, item["has_evolutions"])
		}
		if item["name"] == "skill-a" {
			s.Equal("1.0.0", item["version"])
			s.Equal("skill", item["skill_type"])
		}
	}
	s.Require().True(foundPack)

	detail, err := s.sm.HandleSkillsGet(ctx, map[string]any{"name": "demo-pack"})
	s.Require().NoError(err)
	s.NotNil(detail["skillpack"])
	packInfo := detail["skillpack"].(map[string]any)
	s.Len(packInfo["members"], 2)
	s.Equal("1. run skill-a", skillpack.ReadSkillpackSection(filepath.Join(s.sm.SkillsDir(), "demo-pack"), "Execution Process"))

	old, err := s.sm.HandleSkillsGet(ctx, map[string]any{"name": "skill-a", "version": "1.0.0"})
	s.Require().NoError(err)
	s.Contains(old["content"], "old")
	versions, err := s.sm.HandleSkillsVersionsList(ctx, map[string]any{"name": "skill-a"})
	s.Require().NoError(err)
	s.Len(versions["versions"], 1)
	s.Equal("1.0.0", versions["default_version"])

	files, err := s.sm.HandleSkillsFilesList(ctx, map[string]any{"name": "demo-pack"})
	s.Require().NoError(err)
	s.NotEmpty(files["files"])
	gotFile, err := s.sm.HandleSkillsFilesGet(ctx, map[string]any{"name": "demo-pack", "path": "SKILL.md"})
	s.Require().NoError(err)
	s.Contains(gotFile["content"], "Execution Process")
	_, err = s.sm.HandleSkillsFilesList(ctx, map[string]any{"name": "demo-pack", "version": "1.0.0"})
	s.Error(err)
	_, err = s.sm.HandleSkillsFilesGet(ctx, map[string]any{"name": "demo-pack", "path": ".archive/versions/index.json"})
	s.Error(err)

	dry, err := s.sm.HandleSkillsToggle(ctx, map[string]any{"name": "skill-a", "enabled": false, "dry_run": true})
	s.Require().NoError(err)
	s.Contains(dry["parent_skillpacks"], "demo-pack")

	un, err := s.sm.HandleSkillsUninstall(ctx, map[string]any{"name": "skill-a"})
	s.Require().NoError(err)
	s.Equal(true, un["restorable"])
	blocked, err := s.sm.HandleSkillsGet(ctx, map[string]any{"name": "demo-pack"})
	s.Require().NoError(err)
	s.NotEmpty(blocked["blocked_members"])
	toggleBlocked, err := s.sm.HandleSkillsToggle(ctx, map[string]any{"name": "demo-pack", "enabled": true})
	s.Require().NoError(err)
	s.Equal(false, toggleBlocked["success"])
	restored, err := s.sm.HandleSkillsPackMemberInstall(ctx, map[string]any{"pack": "demo-pack", "name": "skill-a"})
	s.Require().NoError(err)
	s.Equal(true, restored["success"])

	payload := swarmsymphony.WebGraphPayload(map[string]any{
		"capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "diagnostics": []any{}, "config": map[string]any{},
	}, filepath.Join(s.root, "graph"), 0.5, nil, s.sm.SkillsDir())
	graph := payload["graph"].(map[string]any)
	packNodes := graph["pack_nodes"].([]map[string]any)
	s.NotEmpty(packNodes)
	s.Equal("pack:demo-pack", packNodes[0]["id"])
	s.Equal("skill_pack", packNodes[0]["type"])
	s.NotEmpty(graph["pack_edges"].([]map[string]any))
	s.True(strings.Contains(graph["pack_edges"].([]map[string]any)[0]["source"].(string), "pack:demo-pack"))
}

// deterministicSkillpackReviewAgent 确定性评审替身（仅替代 LLM 终审协议端，静态门禁仍真实执行）。
type deterministicSkillpackReviewAgent struct{}

func (deterministicSkillpackReviewAgent) Review(_ context.Context, _ map[string]any) (string, error) {
	return flow.VerdictApproved, nil
}

// Test02_真实服务与flowStore_审批应答拒绝安装幂等与回执落盘 对齐计划 Task 12：
// 真实 SwarmSymphonyService + 真实 flow store + 真实 DeepAdapter.HandleUserAnswer 链路。
func (s *SkillPackIntegrationSuite) Test02_真实服务与flowStore_审批应答拒绝安装幂等与回执落盘() {
	root := s.T().TempDir()
	skillsRoot := filepath.Join(root, "skills")
	graphDir := filepath.Join(root, "graph")
	flowDir := filepath.Join(root, "flow")
	writeIt := func(rel, body string) {
		p := filepath.Join(skillsRoot, rel)
		s.Require().NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		s.Require().NoError(os.WriteFile(p, []byte(body), 0o644))
	}
	writeIt("skill-a/SKILL.md", "---\nname: skill-a\ndescription: Alpha 技能\n---\n# skill-a\n")
	writeIt("skill-b/SKILL.md", "---\nname: skill-b\ndescription: Beta 技能\n---\n# skill-b\n")
	// 已发布图谱工件（服务启动/刷新所需最小夹具）
	writeFileJSON := func(path string, value any) {
		data, err := json.Marshal(value)
		s.Require().NoError(err)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, data, 0o644))
	}
	writeFileJSON(filepath.Join(graphDir, "versions", "v1", "graph.json"), map[string]any{
		"schema_version": "1.0", "generated_at": "2026-12-27T00:00:00Z", "source_snapshot": map[string]any{"sha256": "det"},
		"capabilities": []any{
			map[string]any{"id": "skill-a", "name": "skill-a", "type": "skill", "inputs": []any{}, "outputs": []any{}},
			map[string]any{"id": "skill-b", "name": "skill-b", "type": "skill", "inputs": []any{}, "outputs": []any{}},
		},
		"nodes": []any{}, "edges": []any{}, "lookup": map[string]any{},
	})
	writeFileJSON(filepath.Join(graphDir, "current.json"), map[string]any{"version": "v1", "schema_version": "1.0"})

	recipeID := "recipe_000000000001"
	recipeVersion := 1
	packName := "det-flow-e2e-pack"
	recipe := &flow.ExperienceRecipe{
		RecipeID: recipeID, Name: packName, Version: recipeVersion,
		Status: flow.RecipeStatusActive, Grade: flow.RecipeGradeVerified,
		Applicability: map[string]any{
			"task_description":   "依次使用 skill-a 与 skill-b 完成综合任务",
			"trigger_conditions": "需要 skill-a 后 skill-b 的任务",
		},
		CombinationStructure: map[string]any{
			"type": "skill_pack", "direction": "directed",
			"nodes": map[string]any{
				"skill-a": map[string]any{"label": "capability", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "Alpha 技能", "inputs": []any{}, "outputs": []any{}}},
				"skill-b": map[string]any{"label": "capability", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "Beta 技能", "inputs": []any{}, "outputs": []any{}}},
			},
			"edges":       []any{map[string]any{"source": "skill-a", "target": "skill-b", "relation": "can_feed"}},
			"loop_guards": []any{},
		},
		ExecutionNarrative: "先 skill-a 后 skill-b。",
		Quality:            map[string]any{"execution_count": 2, "success_count": 2, "pack_success_rate": 1.0, "qualified_edge_count": 1},
		Provenance:         map[string]any{"source": "trajectory_distillation", "sample_queries": []any{"det"}},
		SchemaVersion:      flow.RecipeSchemaVersion,
	}
	_, err := flow.NewFlowStore(flowDir).SaveRecipe(recipe)
	s.Require().NoError(err)

	rawCfg := map[string]any{
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default": true,
			"model_client_config": map[string]any{
				"client_provider": "OpenAI", "model_name": "fake-m",
				"api_key": "mock-key", "api_base": "http://127.0.0.1:1",
			},
			"model_config_obj": map[string]any{"model_name": "fake-m"},
		}}},
	}
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) { return rawCfg, nil })
	s.T().Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(nil) })
	svcCfg := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"enabled":   true,
		"paths":     map[string]any{"skills_root": skillsRoot, "graph_dir": graphDir},
		"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
	})
	svc := swarmsymphony.NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return svcCfg, nil }
	prevSvc := swarmtools.GetSwarmSymphonyService()
	s.T().Cleanup(func() { swarmtools.SetSwarmSymphonyService(prevSvc) })
	swarmtools.SetSwarmSymphonyService(svc)
	s.T().Cleanup(func() { _ = svc.Close() })

	runtime, err := svc.RuntimeFor(context.Background())
	s.Require().NoError(err)
	s.Require().NotNil(runtime.FlowEngine)
	// 确定性评审替身仅替代 LLM 终审；静态检查与打包渲染仍真实执行
	runtime.FlowEngine.Gate = flow.NewPackageReviewGate(deterministicSkillpackReviewAgent{})

	sm := skill.NewSkillManager(root)
	d := adapter.NewDeepAdapter()
	d.MarkAsSessionScoped("sess-det-skillpack")
	d.SetSkillManager(sm)

	callAnswer := func(reqID string, answer map[string]any, extra map[string]any) map[string]any {
		params := map[string]any{
			"request_id": reqID,
			"evolution_meta": map[string]any{
				"recipe_id": recipeID, "recipe_version": recipeVersion,
			},
			"answers": []any{map[string]any{"selected_options": []any{answer["selected"]}}},
		}
		for key, value := range extra {
			params[key] = value
		}
		raw, marshalErr := json.Marshal(params)
		s.Require().NoError(marshalErr)
		req := schema.NewAgentRequest("det-req-"+reqID, "web", schema.ReqMethodChatAnswer, raw,
			schema.WithAgentSessionID("sess-det-skillpack"))
		resp, handleErr := d.HandleUserAnswer(context.Background(), req)
		s.Require().NoError(handleErr)
		s.Require().NotNil(resp)
		return resp.Payload
	}

	// 1) 拒绝/defer 分支：不安装、不落回执
	deferReqID := swarmsymphony.ExperienceRequestID("recipe-det-defer", 1)
	deferPayload := callAnswer(deferReqID, map[string]any{"selected": "暂不创建"}, nil)
	s.Equal(true, deferPayload["accepted"])
	s.Equal(true, deferPayload["resolved"])
	s.Equal(true, deferPayload["deferred"])
	s.Equal(false, deferPayload["installed"])
	_, statErr := os.Stat(filepath.Join(flowDir, "install_receipts", deferReqID+".json"))
	s.True(os.IsNotExist(statErr), "defer 不应生成回执")

	// 2) client_path_rejected 参数保护
	rejectedPayload := callAnswer(swarmsymphony.ExperienceRequestID("recipe-det-bad", 1),
		map[string]any{"selected": "安装"}, map[string]any{"artifact_path": "/tmp/evil"})
	s.Equal(false, rejectedPayload["accepted"])
	s.Equal("client_path_rejected", rejectedPayload["reason"])

	// 3) 安装成功 + 回执落盘
	reqID := swarmsymphony.ExperienceRequestID(recipeID, recipeVersion)
	installed := callAnswer(reqID, map[string]any{"selected": "安装"}, nil)
	s.Equal(true, installed["accepted"])
	s.Equal(true, installed["resolved"])
	s.Equal(true, installed["installed"])
	s.Equal(true, installed["newly_installed"])
	s.Equal(false, installed["replayed"])
	s.NotEmpty(installed["package_id"])
	s.NotEmpty(installed["integrity"])
	skillInfo, ok := installed["skill"].(map[string]any)
	s.Require().True(ok, "skill=%v", installed["skill"])
	s.Equal(packName, skillInfo["name"])
	receiptPath := filepath.Join(flowDir, "install_receipts", reqID+".json")
	receiptBytes, readErr := os.ReadFile(receiptPath)
	s.Require().NoError(readErr)
	var receipt swarmsymphony.InstallReceipt
	s.Require().NoError(json.Unmarshal(receiptBytes, &receipt))
	s.Equal(true, receipt.Installed)
	s.Equal(reqID, receipt.RequestID)
	s.Require().NotNil(receipt.Skill)
	s.Equal(packName, receipt.Skill.Name)

	// 真实 SkillManager 可见已安装包
	list, listErr := sm.HandleSkillsList(context.Background(), map[string]any{})
	s.Require().NoError(listErr)
	found := false
	for _, item := range list["skills"].([]map[string]any) {
		if item["name"] == packName {
			found = true
			s.Equal("skillpack", item["skill_type"])
			s.Equal(2, item["member_count"])
		}
	}
	s.True(found, "skills.list 应包含安装的 SkillPack: %v", list["skills"])

	// 4) 幂等重放
	replayed := callAnswer(reqID, map[string]any{"selected": "安装"}, nil)
	s.Equal(true, replayed["installed"])
	s.Equal(false, replayed["newly_installed"])
	s.Equal(true, replayed["replayed"])
	replayedBytes, readErr := os.ReadFile(receiptPath)
	s.Require().NoError(readErr)
	s.Equal(receiptBytes, replayedBytes, "重放不应改写回执")
}
