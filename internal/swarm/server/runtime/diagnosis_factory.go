// diagnosis_factory.go 诊断场景 DeepAgent 工厂（31.6b）。
// 先例：browser_agent_factory.go / code_agent_factory.go 两段式——本工厂组装
// skill 检索面（SkillRetrievalToolkit + SkillRetrievalPromptRail + skill_index
// 工具实例）后转调 harness.CreateDeepAgent。
// spec: docs/superpowers/specs/2026-12-05-domain31-31.6b-skill-prompt-design.md §3.2。
//
// 落点勘误（实施期登记，spec §3.2）：原设计 harness/diagnosis_agent_factory.go
// 存在 import 环（swarm/agents/harness/common/tools → openuapclaw/harness root），
// 按计划预案移至 swarm/server/runtime（diagnosis_assembly 同包，消费侧零变化）。
//
// 对应 Python 代码：无（Go 侧 31.6b 新增域件）。
package runtime

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	sysop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	evolution "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	hworkspace "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
	commrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"
	teamtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
)

// DiagnosisAgentParams 诊断场景工厂参数（browser 工厂"用户可覆盖"哲学：
// rail 面由本工厂固定组装，不外泄）。
type DiagnosisAgentParams struct {
	// SystemPrompt 诊断身份提示词（调用方经 diagnosis/prompts loader 加载后
	// 传入）
	SystemPrompt string
	// Model 预构造模型实例
	Model *llm.Model
	// SkillDirectories skill 检索扫描根（如 ["~/.uapclaw/agent/workspace/skills/diagxxx"]）
	SkillDirectories []string
	// DisabledSkills live 禁用名单 provider（调用方传 LoadGlobalDisabledSkills
	// 同源——界面启停对诊断生效）
	DisabledSkills func() []string
	// SessionScope 会话标识（rail/toolkit 增量通知游标隔离键）
	SessionScope string
	// ModelName 模型名（SkillEvolutionRail 演进信号归因用；空回落 "gpt-4" 兜底）
	ModelName string
	// Workspace 工作空间（诊断恒显式传入——相对路径基准与初始化锚点）
	Workspace *hworkspace.Workspace
	// SysOperation 系统操作
	SysOperation sysop.SysOperation
	// EnableTaskLoop task loop 模式（诊断恒 true——tool_call/reasoning 帧产出面）
	EnableTaskLoop bool
}

// CreateDiagnosisDeepAgent 构造诊断场景 DeepAgent。
// rail 面固定：JiuClawStreamEventRail（流事件发射）+ SkillRetrievalPromptRail
// （skill_index 渐进式检索——flat 起步，taxonomy ⤴️16.5）。
func CreateDiagnosisDeepAgent(ctx context.Context, params DiagnosisAgentParams) (*harness.DeepAgent, error) {
	// 步骤 1：symphony skill_retrieval 启用配置（rail sessionEnabled 依据——
	// IsSkillRetrievalEnabled 读 symphony.skill_retrieval.enabled）
	configBase := map[string]any{
		"symphony": map[string]any{
			"skill_retrieval": map[string]any{"enabled": true},
		},
	}

	// 步骤 2：toolkit（flat 起步——无 taxonomy 发布链，IndexState=missing；
	// 预算内技能全量条目进附录，超预算落 Examples+skill_index 检索指令兜底）
	toolkit, err := teamtools.NewSkillRetrievalToolkit(teamtools.ToolkitOptions{
		SkillDirectories: func() []string { return params.SkillDirectories },
		DisabledSkills:   params.DisabledSkills,
		SessionScope:     params.SessionScope,
		ConfigBase:       configBase,
		AutoBuildIndex:   true,
	})
	if err != nil {
		logger.Error(logComponentDiagnosisAssembly).Err(err).
			Str("event_type", "DIAGNOSIS_TOOLKIT_CREATE_ERROR").
			Str("session_scope", params.SessionScope).
			Msg("diagnosis skill retrieval toolkit create failed")
		return nil, err
	}

	// 步骤 3：rail 面（JiuClawStreamEventRail 在前——诊断既有流事件发射；
	// SkillRetrievalPromptRail 优先级 94，接管技能发现面）
	rails := []agentinterfaces.AgentRail{
		commrails.NewJiuClawStreamEventRail(),
	}
	rail, err := commrails.NewSkillRetrievalPromptRail(commrails.RailOptions{
		Toolkit:      toolkit,
		SessionScope: params.SessionScope,
		ConfigBase:   configBase,
	})
	if err != nil {
		logger.Error(logComponentDiagnosisAssembly).Err(err).
			Str("event_type", "DIAGNOSIS_SKILL_RAIL_CREATE_ERROR").
			Str("session_scope", params.SessionScope).
			Msg("SkillRetrievalPromptRail create failed")
		return nil, err
	}
	rails = append(rails, rail)

	// 步骤 3.5：SkillEvolutionRail（31.6b 实施拍板补挂——31.6 spec 写
	// enabled+auto_save，诊断 agent 的 skill 使用回写演进信号；与
	// skill_retrieval 并挂：本 rail 只挂 EvolutionSignal 观察面，不碰提示词）
	if params.Model != nil {
		rails = append(rails, evolution.NewSkillEvolutionRail(
			params.SkillDirectories,
			params.Model,
			params.ModelName,
			"zh",
			evolution.WithSignalTrigger(false),
			evolution.WithAutoSave(true),
			evolution.WithReviewTrigger(true),
		))
	}

	// 步骤 4：skill_index 工具实例（teamtools 共享适配，Task 4 下沉件）
	toolInstances := teamtools.ToolkitTools(toolkit)

	// 步骤 5：转调通用工厂（browser/code 同款两段式）
	return harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
		SystemPrompt:   params.SystemPrompt,
		Model:          params.Model,
		ToolInstances:  toolInstances,
		Rails:          rails,
		EnableTaskLoop: params.EnableTaskLoop,
		Workspace:      params.Workspace,
		SysOperation:   params.SysOperation,
	})
}
