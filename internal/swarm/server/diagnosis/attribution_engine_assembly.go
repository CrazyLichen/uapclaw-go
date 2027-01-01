package diagnosis

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	modelclients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"

	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/attribution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/reward"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/swarm/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	sessionmeta "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// attributionToolAdapter 归因工具的 tool.Tool 适配（tools.py _AttributionTool
// 的 ToolCard/Tool 等价载体）。
type attributionToolAdapter struct {
	tool *attribution.AttributionTool
	card *tool.ToolCard
}

// Card 返回工具卡片（input_params 扁平化：嵌套结构以描述承载，偏差 D-22.10-14）。
// 卡片只建一次并缓存：AbilityManager.AddAbility 会原地改写 card.ID（owner 限定），
// 资源管理器的注册键取自 Card()——每次新建会让限定后的 id 与注册键错位（工具实例
// 未找到，22.10 真链回归）。
func (a *attributionToolAdapter) Card() *tool.ToolCard {
	if a.card != nil {
		return a.card
	}
	params := paramsFromSchema(a.tool.InputSchema)
	card := tool.NewToolCard(a.tool.ToolName, a.tool.Description, params, nil)
	card.ID = a.tool.ToolID
	card.Stateless = false
	a.card = card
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
// _TaskParseAdapter）。
type taskParseLLMAdapter struct {
	model *llm.Model
}

// Invoke 一次调用并归一响应（tool_calls 取 AssistantMessage.ToolCalls）；
// tools 以 WithTools 选项下发（Python completion(tools=...) 等价）。
// temperature=0.0 为 Python 适配器显式参数（attribution_engine.py:289）——
// 22.10a 真链排障实证：缺省温度下 task_parse 判定高随机（系统性 incomplete/
// multiple 误判），补齐。
func (a *taskParseLLMAdapter) Invoke(messages []map[string]any, tools []map[string]any) (attribution.TaskParseResponse, error) {
	params := messagesToParam(messages)
	// WithTools 为替换语义（p.Tools = tools）：全部工具先收进一个切片，一次
	// WithTools 下发——逐工具 append 会只剩最后一个（22.10a 真链排障实证：
	// wire 上只剩 report_task_error，真模型恒判 incomplete_task）。
	// Python _TaskParseAdapter.invoke 显式 temperature=0.0 + timeout=180s
	// （attribution_engine.py:289，_TASK_PARSE_TIMEOUT_S）。
	var options []modelclients.InvokeOption
	options = append(options, modelclients.WithInvokeTemperature(0.0), modelclients.WithInvokeTimeout(180.0))
	toolInfos := make([]schema.ToolInfoInterface, 0, len(tools))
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
		toolInfos = append(toolInfos, schema.NewToolInfo(name, description, parameters))
	}
	options = append(options, modelclients.WithTools(toolInfos...))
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
// 选型点闭合；22.10a：Reward 引擎真身 + agent 工厂接线，D-22.10-10 回收）。
func NewAttributionCoreEngine() *diagnosis.AttributionCoreEngine {
	return diagnosis.NewAttributionCoreEngine(
		buildTaskParseModel,
		defaultWorkspaceResolver,
		buildRunnerFactory(),
		buildRewardEngine(),
		buildRewardAgentFactory(),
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

// defaultWorkspaceResolver 会话 Reward 工作区（attribution_engine.py:292-312
// 一比一：会话元数据 project_dir 优先（expanduser 后须为目录），缺省回落
// per-session 任务交付物目录；D-22.10-15 回收）。
func defaultWorkspaceResolver(sessionID string) string {
	fallback, err := workspace.DefaultProjectSessionWorkspaceDir(sessionID)
	if err != nil {
		return "" // 目录规则失败保持空串（上层按未提供工作区处理）
	}
	metadata := sessionmeta.ReadSessionMetadata(sessionmeta.GetSessionsDir(), sessionID)
	projectDir := ""
	if value, ok := metadata["project_dir"].(string); ok {
		projectDir = strings.TrimSpace(value)
	}
	if projectDir == "" {
		return fallback
	}
	if expanded, err := resolveHomePath(projectDir); err == nil {
		if info, err := os.Stat(expanded); err == nil && info.IsDir() {
			return expanded
		}
	}
	return fallback
}

// resolveHomePath ~ 前缀展开（Python expanduser 等价）。
func resolveHomePath(path string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, path[1:]), nil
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

// ──────────────────────────── Reward 引擎接线（22.10a） ────────────────────────────

// buildRewardEngine Reward 引擎真身装配（D-22.10-10 回收）：取证 DeepAgent 由
// harness 装配（D-22.10a-3），工具面 = reward.EvidenceToolSpecs。
func buildRewardEngine() attribution.RewardEngine {
	return attribution.NewRewardEngine(func(evidenceRoute any) reward.EvidenceRunner {
		return &evidenceDeepAgentRunner{route: evidenceRoute}
	})
}

// evidenceDeepAgentRunner 取证 DeepAgent runner（evidence_agent.py:346-366
// build_agent + 375-421 run_agent 的 harness 装配等价）。
type evidenceDeepAgentRunner struct {
	route any
}

// RunRound 驱动一次取证会话：工具注册 → agent 流式跑至停/收口；失败文本上抛
// （evidence_agent.py:377-411 的 harness 等价）。
func (r *evidenceDeepAgentRunner) RunRound(ctx context.Context, run *reward.EvidenceRun, seed map[string]any, turns int, already []map[string]any, stop <-chan struct{}) string {
	model, err := buildModelFromRoute(r.route)
	if err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	instances := make([]tool.Tool, 0, len(reward.EvidenceToolSpecs(run)))
	for _, spec := range reward.EvidenceToolSpecs(run) {
		instances = append(instances, &evidenceToolAdapter{spec: spec})
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-runCtx.Done():
		}
	}()
	seedJSON, _ := json.Marshal(seed)
	seedText := string(seedJSON)
	agent, err := harness.CreateDeepAgent(runCtx, hconfig.CreateDeepAgentParams{
		Model:         model,
		SystemPrompt:  reward.EvidenceAgentPrompt,
		ToolInstances: instances,
		MaxIterations: turns + 1, // 轮限后留一轮停止回复（evidence_agent.py:178-180）
	})
	if err != nil {
		return fmt.Sprintf("Error: %v", err)
	}
	if _, invokeErr := agent.Invoke(runCtx, map[string]any{"query": seedText}); invokeErr != nil {
		if runCtx.Err() != nil {
			return "" // stop 触发：判定已收集的证据
		}
		return fmt.Sprintf("Error: %v", invokeErr)
	}
	return ""
}

// buildModelFromRoute route 载荷 → 模型客户端（BuildModelFromEntry 入口）。
func buildModelFromRoute(route any) (*llm.Model, error) {
	switch value := route.(type) {
	case map[string]any:
		mcc := map[string]any{
			"model_name":      value["model"],
			"api_base":        value["base_url"],
			"api_key":         value["api_key"],
			"client_provider": value["provider"],
		}
		if provider, ok := mcc["client_provider"]; ok && provider == nil {
			mcc["client_provider"] = "OpenAI"
		}
		mco := map[string]any{}
		if extra, ok := value["extra_body"].(map[string]any); ok {
			for k, v := range extra {
				mco[k] = v
			}
		}
		return adapter.BuildModelFromEntry(mcc, mco)
	case *llm.Model:
		return value, nil
	}
	return nil, fmt.Errorf("unsupported evidence model route")
}

// evidenceToolAdapter 取证工具适配（attributionToolAdapter 同款形态）。
type evidenceToolAdapter struct {
	spec reward.EvidenceToolSpec
	card *tool.ToolCard
}

// Card 工具卡片（input_params 扁平化，偏差 D-22.10-14）。
// 卡片缓存语义同 attributionToolAdapter（AddAbility 原地限定 ID 后再注册资源）。
func (a *evidenceToolAdapter) Card() *tool.ToolCard {
	if a.card != nil {
		return a.card
	}
	params := paramsFromSchema(a.spec.InputParams)
	card := tool.NewToolCard(a.spec.Name, a.spec.Description, params, nil)
	card.ID = "reward." + a.spec.Name
	card.Stateless = false
	a.card = card
	return card
}

// GetCallTimeout 卡片级策略（与 attributionToolAdapter 同款缺省）。
func (a *evidenceToolAdapter) GetCallTimeout(inputs map[string]any, defaultTimeout float64) float64 {
	return defaultTimeout
}

// Invoke 一次性执行（multimodal 载荷入 content，evidence_agent.py:284-292）。
func (a *evidenceToolAdapter) Invoke(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
	result := a.spec.Invoke(inputs)
	if errText, hasErr := result["action_error"]; hasErr {
		return map[string]any{"success": false, "error": errText}, nil
	}
	payload, _ := json.Marshal(result)
	return map[string]any{"success": true, "content": string(payload)}, nil
}

// Stream 不支持流式。
func (a *evidenceToolAdapter) Stream(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.ErrStreamNotSupported
}

// buildRewardAgentFactory Reward deep agent 装配（ATTRIBUTION_REWARD=agent 路径；
// reward_agent.go 三件套：LoadRewardPrompt + SubmitRewardTool + RewardSubmitRail）。
func buildRewardAgentFactory() attribution.RewardAgentRunnerFactory {
	return func(language string, model attribution.RewardModelBuilder, sink attribution.RewardSink, gate *attribution.SubmitGate) (attribution.RewardAgentRunner, error) {
		return &rewardAgentDeepRunner{language: language, sink: sink, gate: gate, model: model}, nil
	}
}

// rewardAgentDeepRunner Reward deep agent runner（prompt + submit 工具 + 收口 rail）。
type rewardAgentDeepRunner struct {
	language string
	sink     attribution.RewardSink
	gate     *attribution.SubmitGate
	model    attribution.RewardModelBuilder
}

// RunTask 以评审任务驱动 reward deep agent 至提交/收口。
func (r *rewardAgentDeepRunner) RunTask(ctx context.Context, task string) error {
	model, err := r.model.Build()
	if err != nil {
		return err
	}
	systemPrompt, err := attribution.LoadRewardPrompt(r.language, loadRewardPromptFile)
	if err != nil {
		return err
	}
	submitTool := attribution.NewSubmitRewardTool(r.sink, r.gate)
	rail := attribution.NewRewardSubmitRail(r.gate)
	instances := []tool.Tool{&rewardSubmitToolAdapter{tool: submitTool}}
	agent, err := harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
		Model:         model,
		SystemPrompt:  systemPrompt,
		ToolInstances: instances,
		Rails:         []interfaces.AgentRail{rail},
		MaxIterations: 10,
	})
	if err != nil {
		return err
	}
	_, err = agent.Invoke(ctx, map[string]any{"query": task})
	return err
}

// rewardSubmitToolAdapter submit_reward 工具适配。
type rewardSubmitToolAdapter struct {
	tool *attribution.SubmitRewardTool
	card *tool.ToolCard
}

// Card 工具卡片。缓存语义同 attributionToolAdapter（AddAbility 原地限定 ID 后再注册资源）。
func (a *rewardSubmitToolAdapter) Card() *tool.ToolCard {
	if a.card != nil {
		return a.card
	}
	params := paramsFromSchema(a.tool.InputSchema)
	card := tool.NewToolCard(a.tool.ToolName, a.tool.Description, params, nil)
	card.ID = "reward.submit_reward"
	card.Stateless = false
	a.card = card
	return card
}

// GetCallTimeout 卡片级策略。
func (a *rewardSubmitToolAdapter) GetCallTimeout(inputs map[string]any, defaultTimeout float64) float64 {
	return defaultTimeout
}

// Invoke 一次性执行。
func (a *rewardSubmitToolAdapter) Invoke(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
	return a.tool.Invoke(inputs), nil
}

// Stream 不支持流式。
func (a *rewardSubmitToolAdapter) Stream(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.ErrStreamNotSupported
}

// loadRewardPromptFile prompt 资源装载（attribution embed 的转发闭包）。
func loadRewardPromptFile(name string) (string, error) {
	return attribution.LoadPromptFile(name)
}
