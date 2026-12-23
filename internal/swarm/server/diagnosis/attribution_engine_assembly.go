package diagnosis

import (
	"context"

	commonschema "github.com/uapclaw/uapclaw-go/internal/common/schema"

	modelclients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"

	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/attribution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/swarm/diagnosis"
)

// ──────────────────────────── 结构体 ────────────────────────────

// attributionToolAdapter 归因工具的 tool.Tool 适配（tools.py _AttributionTool
// 的 ToolCard/Tool 等价载体）。
type attributionToolAdapter struct {
	tool *attribution.AttributionTool
}

// Card 返回工具卡片（input_params 扁平化：嵌套结构以描述承载，偏差 D-22.10-14）。
func (a *attributionToolAdapter) Card() *tool.ToolCard {
	params := paramsFromSchema(a.tool.InputSchema)
	card := tool.NewToolCard(a.tool.ToolName, a.tool.Description, params, nil)
	card.ID = a.tool.ToolID
	card.Stateless = false
	return card
}

// Invoke 一次性执行（tools.py invoke 等价）。
func (a *attributionToolAdapter) Invoke(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
	output := a.tool.Invoke(inputs)
	if !output.Success {
		return map[string]any{"success": false, "error": output.Error}, nil
	}
	return map[string]any{"success": true, "content": output.Content}, nil
}

// Stream 不支持流式。
func (a *attributionToolAdapter) Stream(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.ErrStreamNotSupported
}

// GetCallTimeout 沿用默认预算。
func (a *attributionToolAdapter) GetCallTimeout(inputs map[string]any, defaultTimeout float64) float64 {
	return defaultTimeout
}

// budgetRunner CreateDeepAgent 归因/摘要 runner（build_attribution_agent /
// build_trajectory_summary_agent 的 harness 装配等价；D-22.10-9 接线点）。
type budgetRunner struct {
	agent *harness.DeepAgent
	rail  *attribution.ContextBudgetRail
}

// RunRound 驱动一轮（run.py:932 run_agent 等价：invoke 提交，步限到达由
// MaxIterations 收口不算失败）。
func (r *budgetRunner) RunRound(ctx context.Context, prompt string) error {
	_, err := r.agent.Invoke(ctx, map[string]any{"query": prompt})
	return err
}

// Spent 已消耗 token（rail.spent）。
func (r *budgetRunner) Spent() int { return r.rail.Spent }

// Exceeded 是否超限（rail.exceeded）。
func (r *budgetRunner) Exceeded() bool { return r.rail.Exceeded }

// taskParseLLMAdapter 任务解析伪 agent 的模型适配（attribution_engine.py:287
// _TaskParseAdapter；temperature 0 + 180s 超时由调用面缺省承载）。
type taskParseLLMAdapter struct {
	model *llm.Model
}

// Invoke 一次调用并归一响应（tool_calls 取 AssistantMessage.ToolCalls）；
// tools 以 WithTools 选项下发（Python completion(tools=...) 等价）。
func (a *taskParseLLMAdapter) Invoke(messages []map[string]any, tools []map[string]any) (attribution.TaskParseResponse, error) {
	params := messagesToParam(messages)
	var options []modelclients.InvokeOption
	for _, toolMap := range tools {
		// 归一两种形状：{"type":"function","function":{name,description,parameters}}
		// 与扁平 {name,description,parameters}（OpenAI wire 形态与 Python dict 形态）。
		function, _ := toolMap["function"].(map[string]any)
		if function == nil {
			function = toolMap
		}
		name, _ := function["name"].(string)
		if name == "" {
			name, _ = toolMap["name"].(string)
		}
		description, _ := function["description"].(string)
		parameters, _ := function["parameters"].(map[string]any)
		if name == "" {
			continue
		}
		options = append(options, modelclients.WithTools(commonschema.NewToolInfo(name, description, parameters)))
	}
	response, err := a.model.Invoke(context.Background(), params, options...)
	if err != nil {
		return attribution.TaskParseResponse{}, err
	}
	var content *string
	if text := response.Content.Text(); text != "" {
		content = &text
	}
	calls := make([]map[string]any, 0, len(response.ToolCalls))
	for _, call := range response.ToolCalls {
		calls = append(calls, map[string]any{"name": call.Name, "arguments": call.Arguments})
	}
	return attribution.TaskParseResponse{Content: content, ToolCalls: calls}, nil
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewAttributionCoreEngine 装配正式引擎（host.py:36 build_diagnosis_engine
// 选型点闭合）。
func NewAttributionCoreEngine() *diagnosis.AttributionCoreEngine {
	return diagnosis.NewAttributionCoreEngine(
		buildTaskParseModel,
		defaultWorkspaceResolver,
		buildRunnerFactory(),
	)
}

// buildTaskParseModel 任务解析模型工厂。
func buildTaskParseModel(model *diagnosis.ResolvedDiagnosisModel) (attribution.TaskParseLLM, error) {
	built, err := model.Build()
	if err != nil {
		return nil, err
	}
	return &taskParseLLMAdapter{model: built}, nil
}

// defaultWorkspaceResolver 会话 Reward 工作区（attribution_engine.py:303；
// 会话 project_dir 优先，缺省回落 per-session 目录）。
func defaultWorkspaceResolver(sessionID string) string {
	return sessionWorkspaceDir(sessionID)
}

// buildRunnerFactory 归因/摘要 runner 工厂（D-22.10-9 接线）。
func buildRunnerFactory() func(*diagnosis.EngineInputs, string, []*attribution.AttributionTool, bool) (attribution.AttributionAgentRunner, error) {
	return func(inputs *diagnosis.EngineInputs, prompt string, tools []*attribution.AttributionTool, summaryOnly bool) (attribution.AttributionAgentRunner, error) {
		model, err := inputs.Model.Build()
		if err != nil {
			return nil, err
		}
		var systemPrompt string
		if summaryOnly {
			systemPrompt, err = attribution.BuildTrajectorySummarySystemPrompt(inputs.Locale)
		} else {
			systemPrompt, err = attribution.BuildAttributionSystemPrompt(
				inputs.Locale, inputs.ModeProfile == diagnosis.ModeProfileTeam,
				inputs.SkillEvolution, inputs.TtseAdvice)
		}
		if err != nil {
			return nil, err
		}
		instances := make([]tool.Tool, 0, len(tools))
		for _, attributionTool := range tools {
			instances = append(instances, &attributionToolAdapter{tool: attributionTool})
		}
		rail, err := attribution.NewContextBudgetRail(nil, "attribution")
		if err != nil {
			return nil, err
		}
		agent, err := harness.CreateDeepAgent(context.Background(), hconfig.CreateDeepAgentParams{
			Model:         model,
			SystemPrompt:  systemPrompt,
			ToolInstances: instances,
			Rails:         []interfaces.AgentRail{rail},
			MaxIterations: 80,
		})
		if err != nil {
			return nil, err
		}
		return &budgetRunner{agent: agent, rail: rail}, nil
	}
}

// paramsFromSchema 入参 schema → 扁平 Param 列表（嵌套结构以描述承载，
// 偏差 D-22.10-14）。
func paramsFromSchema(inputSchema map[string]any) []*schema.Param {
	properties, _ := inputSchema["properties"].(map[string]any)
	required := map[string]bool{}
	if list, ok := inputSchema["required"].([]string); ok {
		for _, name := range list {
			required[name] = true
		}
	}
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	sortStrings(names)
	params := make([]*schema.Param, 0, len(names))
	for _, name := range names {
		prop, _ := properties[name].(map[string]any)
		description, _ := prop["description"].(string)
		paramType := schema.ParamTypeString
		switch prop["type"] {
		case "integer":
			paramType = schema.ParamTypeInteger
		case "number":
			paramType = schema.ParamTypeNumber
		}
		params = append(params, &schema.Param{
			Name: name, Description: description, Type: paramType,
			Required: required[name],
		})
	}
	return params
}

// sortStrings 排序。
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// messagesToParam 消息列表 → MessagesParam（llm.Invoke 入参形态；dict 直传）。
func messagesToParam(messages []map[string]any) modelclients.MessagesParam {
	return modelclients.NewDictsMessagesParam(messages)
}

// sessionWorkspaceDir 会话工作区目录（占位：per-session 目录规则随 22.10a
// 引擎批接线，偏差 D-22.10-15）。
func sessionWorkspaceDir(sessionID string) string { return "" }
