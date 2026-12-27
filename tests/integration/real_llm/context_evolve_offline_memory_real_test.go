//go:build integration && llm

package real_llm

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	offline "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/offline_memory"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ContextEvolveOfflineMemoryRealSuite 24.4 批3 offline_memory 真实 LLM 集成套件。
type ContextEvolveOfflineMemoryRealSuite struct {
	isuite.RealLLMSuite
}

func TestContextEvolveOfflineMemoryRealSuite(t *testing.T) {
	suite.Run(t, new(ContextEvolveOfflineMemoryRealSuite))
}

// offlineRealMember 实现 RosterMemberLike 的测试成员。
type offlineRealMember struct {
	name  string
	title string
	desc  string
}

func (m offlineRealMember) MemberName() string  { return m.name }
func (m offlineRealMember) DisplayName() string { return m.title }
func (m offlineRealMember) Desc() string        { return m.desc }

// TestOfflineMemory_L2真实LLM 验证 ReflectPair 在真实模型下产出合法 JSON 结构。
func (s *ContextEvolveOfflineMemoryRealSuite) TestOfflineMemory_L2真实LLM() {
	s.SkipIfNoRealLLM()
	model, err := s.NewRealModel()
	s.Require().NoError(err)
	ctx, cancel := context.WithTimeout(s.Ctx, 3*time.Minute)
	defer cancel()

	res, err := offline.ReflectPair(ctx, model, offline.ReflectPairOptions{
		ReflectingRole: "backend_dev",
		PartnerRole:    "tech_lead",
		EvidenceBlock:  "backend_dev: 接口文档已更新\n tech_lead: 请补全错误码说明\n backend_dev: 已补全",
		ExistingNotes:  "",
	})
	s.Require().NoError(err)
	s.NotEmpty(res.CorrelationNotes)
	s.NotNil(res.Profile)
}

// TestOfflineMemory_L3真实LLM 验证 ProposeActions + ApplyActions 真实模型契约。
func (s *ContextEvolveOfflineMemoryRealSuite) TestOfflineMemory_L3真实LLM() {
	s.SkipIfNoRealLLM()
	model, err := s.NewRealModel()
	s.Require().NoError(err)
	ctx, cancel := context.WithTimeout(s.Ctx, 3*time.Minute)
	defer cancel()

	res, err := offline.ProposeActions(ctx, model, "coding", "hierarchical",
		"episode: leader 拆分 2 个子任务，backend 与 reviewer 并行，成本正常",
		"(no active items)", 3)
	s.Require().NoError(err)
	s.NotNil(res.Actions)

	taxonomyPath := filepath.Join(s.T().TempDir(), "role_taxonomy.yaml")
	playbook := map[string]any{"items": map[string]any{}}
	_, counts := offline.ApplyActions(playbook, res.Actions, "sample-1", "coding", &taxonomyPath)
	s.Contains(counts, "reinforced")
	s.Contains(counts, "contradicted")
	s.Contains(counts, "added")
	s.Contains(counts, "skipped")
}

// TestOfflineMemory_RoleNormalizer真实LLM 验证 dynamic mode 真实分类并写 taxonomy。
func (s *ContextEvolveOfflineMemoryRealSuite) TestOfflineMemory_RoleNormalizer真实LLM() {
	s.SkipIfNoRealLLM()
	model, err := s.NewRealModel()
	s.Require().NoError(err)
	ctx, cancel := context.WithTimeout(s.Ctx, 3*time.Minute)
	defer cancel()

	taxonomyPath := filepath.Join(s.T().TempDir(), "role_taxonomy.yaml")
	normalizer, err := offline.NewRoleNormalizer("dynamic", &taxonomyPath,
		offline.WithRoleNormalizerModel(model))
	s.Require().NoError(err)
	s.Require().FileExists(taxonomyPath, "构造时应写入种子 taxonomy")

	role, err := normalizer.Resolve(ctx, offlineRealMember{
		name: "moe-expert", title: "MoE Expert", desc: "researches MoE architectures",
	})
	s.Require().NoError(err)
	s.NotEmpty(role)
	// 二次解析命中缓存，不再调用模型
	cachedRole, cacheErr := normalizer.Resolve(ctx, offlineRealMember{
		name: "moe-expert", title: "MoE Expert", desc: "researches MoE architectures",
	})
	s.Require().NoError(cacheErr, "缓存路径不应报错")
	s.Equal(role, cachedRole)
}
