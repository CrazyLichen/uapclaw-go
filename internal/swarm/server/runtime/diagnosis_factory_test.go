package runtime

// diagnosis_factory 单测（真实链纪律：真 harness 工厂 + stub 模型客户端注册，
// 真实 diagxxx skill fixture 目录——非窄替身）。
// spec: docs/superpowers/specs/2026-12-05-domain31-31.6b-skill-prompt-design.md §7.1。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	commrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"
	teamtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
)

// scriptedFactoryClient 最小脚本客户端（agent_node_test.go scriptedClient 同款方法集）。
type scriptedFactoryClient struct{ text string }

func (c *scriptedFactoryClient) Invoke(context.Context, model_clients.MessagesParam,
	...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	return &llmschema.AssistantMessage{
		DefaultMessage: llmschema.DefaultMessage{Content: llmschema.NewTextContent(c.text)},
	}, nil
}

func (c *scriptedFactoryClient) Stream(context.Context, model_clients.MessagesParam,
	...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, errors.New("不支持")
}

func (c *scriptedFactoryClient) GenerateImage(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, errors.New("不支持")
}

func (c *scriptedFactoryClient) GenerateSpeech(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, errors.New("不支持")
}

func (c *scriptedFactoryClient) GenerateVideo(context.Context, []*llmschema.UserMessage,
	...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, errors.New("不支持")
}

func (c *scriptedFactoryClient) TranscribeAudio(context.Context, string,
	...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, errors.New("不支持")
}

func (c *scriptedFactoryClient) Release(context.Context, ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}

func (c *scriptedFactoryClient) SupportsKVCacheRelease() bool { return false }

func (c *scriptedFactoryClient) SupportsKVCacheAffinity() bool { return false }

func (c *scriptedFactoryClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return map[string]any{}
}

// newFactoryModel stub 模型（agent_node_test.go 同款注册形态）。
func newFactoryModel(t *testing.T, text string) *llm.Model {
	t.Helper()
	provider := fmt.Sprintf("mock_diag_factory_%d", time.Now().UnixNano())
	model_clients.GetClientRegistry().Register(provider, "llm",
		func(*llmschema.ModelRequestConfig, *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
			return &scriptedFactoryClient{text: text}, nil
		})
	model, err := llm.NewModel(
		&llmschema.ModelClientConfig{ClientProvider: provider, ClientID: provider + "_id"},
		&llmschema.ModelRequestConfig{ModelName: "mock-diag-factory-model"},
	)
	if err != nil {
		t.Fatal(err)
	}
	return model
}

// writeDiagSkillFixture 真实 diagxxx skill 目录 fixture（两个最小技能）。
func writeDiagSkillFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"产品A-样例技能", "产品B-样例技能"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		md := "---\nname: " + name + "\ndescription: " + name + " 说明\n---\n\n# " + name + "\n正文"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestCreateDiagnosisDeepAgent_Rail面 工厂注入：SkillRetrievalPromptRail（优先级 94）
// + skill_index 工具注册 + legacy list_skill 不在注册面。
func TestCreateDiagnosisDeepAgent_Rail面(t *testing.T) {
	skillRoot := writeDiagSkillFixture(t)
	agent, err := CreateDiagnosisDeepAgent(context.Background(), DiagnosisAgentParams{
		SystemPrompt:     "测试身份提示词",
		Model:            newFactoryModel(t, "ok"),
		SkillDirectories: []string{skillRoot},
		DisabledSkills:   func() []string { return nil },
		SessionScope:     "test-diagnosis",
		EnableTaskLoop:   true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 断言 1：两个 rail 都注入（JiuClawStreamEventRail + SkillRetrievalPromptRail）
	found := map[string]bool{}
	for _, rt := range []reflect.Type{
		reflect.TypeOf(&commrails.SkillRetrievalPromptRail{}),
		reflect.TypeOf(&commrails.JiuClawStreamEventRail{}),
	} {
		for range agent.FindRailsByType(rt) {
			found[rt.String()] = true
		}
		if !found[rt.String()] {
			t.Errorf("rail 未注入: %s", rt.String())
		}
	}

	// 断言 2：skill_index 工具在能力面
	if agent.AbilityManager().Get("skill_index") == nil {
		t.Fatal("skill_index 工具未注册")
	}

	// 断言 3：legacy list_skill 不在本工厂注册面（rail BeforeInvoke 期隐藏）
	if agent.AbilityManager().Get("list_skill") != nil {
		t.Fatal("legacy list_skill 不应注册")
	}
}

// TestCreateDiagnosisDeepAgent_SkillIndex检索 toolkit 扫描语义真实断言
// （flat 平铺：无 taxonomy，条目=diagxxx 直接子目录技能；与工厂同参构造）。
func TestCreateDiagnosisDeepAgent_SkillIndex检索(t *testing.T) {
	skillRoot := writeDiagSkillFixture(t)
	toolkit, err := teamtools.NewSkillRetrievalToolkit(teamtools.ToolkitOptions{
		SkillDirectories: func() []string { return []string{skillRoot} },
		DisabledSkills:   func() []string { return nil },
		SessionScope:     "test-diagnosis-index",
		ConfigBase: map[string]any{
			"symphony": map[string]any{"skill_retrieval": map[string]any{"enabled": true}},
		},
		AutoBuildIndex: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := toolkit.SkillIndex(map[string]any{"operation": "list"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"产品A-样例技能", "产品B-样例技能"} {
		if !strings.Contains(result.ModelContent, name) {
			t.Errorf("skill_index 列表缺技能 %q: %s", name, result.ModelContent)
		}
	}
}
