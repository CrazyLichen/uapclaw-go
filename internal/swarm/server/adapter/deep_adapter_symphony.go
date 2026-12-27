package adapter

// deep_adapter_symphony.go Symphony 单 Agent 工具暴露/rail/请求模型接线
// （对齐 jiuwenswarm/server/runtime/agent_adapter/interface_deep.py:7897,
// 11283,11298,12635；interface_code.py:529-531,1182,1789）。

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	symphonyrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// createSymphonyTools 构造 Symphony 三工具并标记 Stateless
// （Python: _register_shared_tool 内 mark_stateless，:12471-12492）。
func (d *DeepAdapter) createSymphonyTools(configBase map[string]any) []tool.Tool {
	tools := swarmtools.NewSymphonyToolkit(nil, nil).GetTools(context.Background(), configBase)
	for _, t := range tools {
		if card := t.Card(); card != nil {
			card.Stateless = true
		}
	}
	return tools
}

// syncSymphonyToolsForRuntime 热同步 Symphony 工具注册/注销
// （Python: _sync_symphony_tools_for_runtime，interface_deep.py:7897-7914）。
func (d *DeepAdapter) syncSymphonyToolsForRuntime(configBase map[string]any) {
	enabled := false
	cfg, err := swarmcommon.LoadSymphonyConfig(configBase)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("symphony config reload failed")
	} else if cfg != nil {
		enabled = cfg.Enabled
	}
	d.symphonyTools, d.symphonyToolsRegistered = d.syncToolGroup(
		d.symphonyTools,
		d.symphonyToolsRegistered,
		enabled,
		func() []tool.Tool { return d.createSymphonyTools(configBase) },
		"symphony tools",
	)
}

// buildSymphonyOrchestrationRail 构建 Symphony 编排 rail
// （Python: _build_symphony_orchestration_rail，interface_deep.py:11283-11296）。
func (d *DeepAdapter) buildSymphonyOrchestrationRail(configBase map[string]any) *symphonyrails.SymphonyOrchestrationRail {
	return symphonyrails.NewSymphonyOrchestrationRail(configBase, d.configBaseSnapshot)
}

// buildSymphonyGraphEvolutionRail 构建单 Agent 执行图演进 rail
// （Python: _build_symphony_graph_evolution_rail，interface_deep.py:11298-11318）。
func (d *DeepAdapter) buildSymphonyGraphEvolutionRail() *evolution.SymphonyGraphEvolutionRail {
	cfg, err := swarmcommon.LoadSymphonyConfig(d.configBaseSnapshot())
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("SymphonyGraphEvolutionRail config load failed")
		return nil
	}
	if cfg == nil || !cfg.Enabled || !cfg.Evolution.Flow.Enabled {
		return nil
	}
	rail, buildErr := swarmsymphony.BuildGraphEvolutionRail(context.Background(), swarmsymphony.GraphEvolutionRailParams{
		Service:     swarmtools.GetSwarmSymphonyService(),
		GraphDir:    cfg.Paths.GraphDir,
		CaptureMode: "agent",
		Model:       d.modelSnapshot(),
		ChannelID:   func() string { return d.channelID },
	})
	if buildErr != nil {
		logger.Warn(logComponent).Err(buildErr).Msg("SymphonyGraphEvolutionRail create failed")
		return nil
	}
	return rail
}

// withSymphonyRequestModel 把当前请求模型非密引用写入 run.context.extra
// （Python: _with_symphony_request_model，interface_deep.py:8808-8832）。
func (d *DeepAdapter) withSymphonyRequestModel(inputs map[string]any, model *corellm.Model) map[string]any {
	if model == nil {
		return inputs
	}
	if inputs == nil {
		inputs = map[string]any{}
	}
	updated := make(map[string]any, len(inputs)+1)
	for k, v := range inputs {
		updated[k] = v
	}
	rawRun, _ := updated["run"].(map[string]any)
	run := make(map[string]any, len(rawRun)+1)
	for k, v := range rawRun {
		run[k] = v
	}
	rawContext, _ := run["context"].(map[string]any)
	contextMap := make(map[string]any, len(rawContext)+1)
	for k, v := range rawContext {
		contextMap[k] = v
	}
	rawExtra, _ := contextMap["extra"].(map[string]any)
	extra := make(map[string]any, len(rawExtra)+1)
	for k, v := range rawExtra {
		extra[k] = v
	}
	extra[swarmtools.SymphonyRequestLLMRefExtraKey] = swarmsymphony.RegisterRequestModel(model)
	contextMap["extra"] = extra
	run["context"] = contextMap
	if _, exists := run["kind"]; !exists {
		run["kind"] = "normal"
	}
	updated["run"] = run
	return updated
}
