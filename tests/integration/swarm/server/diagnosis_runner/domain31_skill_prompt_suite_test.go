//go:build integration

// 领域 31 · 31.6b 诊断 skill 与提示词集成套件。
//
// 用例面（spec §7.2）：
//  1. 模板加载全量验证——诊断域 7 个嵌入模板经真实 loader 非空且关键节存在
//  2. skill_retrieval 行为验证（真实 skill）——真实 diagxxx fixture 目录 +
//     诊断场景工厂真装配：rail 冻结快照条目=fixture 技能（flat 平铺）、
//     skill_index 在能力面、legacy list_skill 不注册
//  3. AgentNode 循环回归——既有 J 系/K 系套件（本包）全绿不回归（不改）
//
// 跨子系统（双层审计）：openuapclaw/core/workflow（diagnosis/prompts loader）
// + openuapclaw/harness（DeepAgent 装配）+ openuapclaw/symphony/discovery
// + swarm/agents/harness/common（SkillRetrievalToolkit/rail）。
//
// 对应 spec：docs/superpowers/specs/2026-12-05-domain31-31.6b-skill-prompt-design.md §7.2
package diagnosis_runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	diagprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/prompts"
	evolution "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	commrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"
	rt "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SkillPromptSuite 31.6b skill 与提示词集成套件。
type SkillPromptSuite struct {
	isuite.BaseIntegrationSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSkillPromptSuite 套件入口。
func TestSkillPromptSuite(t *testing.T) {
	suite.Run(t, new(SkillPromptSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// skillPromptStubClient 最小脚本客户端（工厂单测同款方法集）。
type skillPromptStubClient struct{ text string }

func (c *skillPromptStubClient) Invoke(context.Context, model_clients.MessagesParam,
	...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	return &llmschema.AssistantMessage{
		DefaultMessage: llmschema.DefaultMessage{Content: llmschema.NewTextContent(c.text)},
	}, nil
}

func (c *skillPromptStubClient) Stream(context.Context, model_clients.MessagesParam,
	...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, fmt.Errorf("不支持")
}

func (c *skillPromptStubClient) GenerateImage(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, fmt.Errorf("不支持")
}

func (c *skillPromptStubClient) GenerateSpeech(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, fmt.Errorf("不支持")
}

func (c *skillPromptStubClient) GenerateVideo(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, fmt.Errorf("不支持")
}

func (c *skillPromptStubClient) TranscribeAudio(context.Context, string,
	...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, fmt.Errorf("不支持")
}

func (c *skillPromptStubClient) Release(context.Context, ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}

func (c *skillPromptStubClient) SupportsKVCacheRelease() bool { return false }

func (c *skillPromptStubClient) SupportsKVCacheAffinity() bool { return false }

func (c *skillPromptStubClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return map[string]any{}
}

// newSkillPromptModel stub 模型。
func newSkillPromptModel(t *testing.T, text string) *llm.Model {
	t.Helper()
	provider := fmt.Sprintf("mock_skill_prompt_%d", time.Now().UnixNano())
	model_clients.GetClientRegistry().Register(provider, "llm",
		func(*llmschema.ModelRequestConfig, *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
			return &skillPromptStubClient{text: text}, nil
		})
	model, err := llm.NewModel(
		&llmschema.ModelClientConfig{ClientProvider: provider, ClientID: provider + "_id"},
		&llmschema.ModelRequestConfig{ModelName: "mock-skill-prompt-model"},
	)
	if err != nil {
		t.Fatal(err)
	}
	return model
}

// writeSkillPromptFixture 真实 diagxxx skill fixture（经 AgentWorkspaceDir
// 真实解析路径——诊断工厂装配读的就是这个根）。
func (s *SkillPromptSuite) writeSkillPromptFixture() string {
	s.T().Helper()
	root := filepath.Join(pathutil.AgentWorkspaceDir(), "skills", "diagxxx")
	for _, name := range []string{"产品A-样例技能", "产品B-样例技能"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			s.T().Fatal(err)
		}
		md := "---\nname: " + name + "\ndescription: " + name + " 排查说明\n---\n\n# " + name + "\n正文"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o644); err != nil {
			s.T().Fatal(err)
		}
	}
	return root
}

// ──────────────────────────── 用例 ────────────────────────────

// TestTemplatesLoadedAll 用例 1：诊断域 7 个嵌入模板经真实 loader 加载
// 非空且关键节存在（workspace 覆盖目录缺省 → embed 兜底路径）。
func (s *SkillPromptSuite) TestTemplatesLoadedAll() {
	cases := []struct {
		name    string
		mustHas []string
	}{
		{"diagnosis_identity_zh.md", []string{"# 角色", "# 工作方法", "# 输出要求", "根因假设"}},
		{"diagnosis_completion_zh.md", []string{"query"}},
		{"vision_extract_zh.md", []string{"error_code", "JSON"}},
		{"settle_extract_zh.md", []string{"symptom_brief", "案例正文"}},
		{"match_symptom_zh.md", []string{"matched", "候选表象"}},
		{"polish_zh.md", []string{"根因", "历史案例"}},
		{"classify_zh.md", []string{"confirmed", "unresolved_supplement"}},
	}
	for _, tc := range cases {
		text, err := diagprompts.Load(tc.name)
		s.Require().NoError(err, tc.name)
		s.Require().NotEmpty(strings.TrimSpace(text), tc.name)
		for _, keyword := range tc.mustHas {
			s.Require().Contains(text, keyword, "%s 缺关键内容 %q", tc.name, keyword)
		}
	}
}

// TestDiagnosisFactorySkillRail 用例 2：真实 skill + 诊断场景工厂真装配——
// rail 冻结快照=fixture 技能（flat 平铺）、skill_index 在能力面、legacy 不注册。
func (s *SkillPromptSuite) TestDiagnosisFactorySkillRail() {
	skillRoot := s.writeSkillPromptFixture()
	agent, err := rt.CreateDiagnosisDeepAgent(context.Background(), rt.DiagnosisAgentParams{
		SystemPrompt:     diagprompts.MustLoad("diagnosis_identity_zh.md"),
		Model:            newSkillPromptModel(s.T(), "ok"),
		SkillDirectories: []string{skillRoot},
		DisabledSkills:   func() []string { return nil },
		SessionScope:     "skill-prompt-suite",
		EnableTaskLoop:   true,
	})
	s.Require().NoError(err)

	// 断言 1：SkillRetrievalPromptRail 注入且冻结快照条目=fixture 技能
	rails := agent.FindRailsByType(reflect.TypeOf(&commrails.SkillRetrievalPromptRail{}))
	s.Require().Len(rails, 1)
	rail := rails[0].(*commrails.SkillRetrievalPromptRail)
	snapshot := rail.FrozenPromptSnapshot()
	names := make([]string, 0, len(snapshot.Entries))
	for _, e := range snapshot.Entries {
		names = append(names, e.WorkerID)
	}
	s.Require().Contains(names, "产品A-样例技能")
	s.Require().Contains(names, "产品B-样例技能")

	// 断言 2：skill_index 在能力面；legacy list_skill 不注册
	s.Require().NotNil(agent.AbilityManager().Get("skill_index"))
	s.Require().Nil(agent.AbilityManager().Get("list_skill"))

	// 断言 3：SkillEvolutionRail 并挂（31.6b 实施拍板——skill 使用回写演进
	// 信号链在诊断 agent 上接通；auto_save 默认开）
	evo := agent.FindRailsByType(reflect.TypeOf(&evolution.SkillEvolutionRail{}))
	s.Require().Len(evo, 1)
	s.Require().True(evo[0].(*evolution.SkillEvolutionRail).AutoSave())
}
