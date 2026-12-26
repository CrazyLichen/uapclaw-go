package attribution

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AttributionAgentRuntime 归因 agent 依赖的宿主运行时协议（agent.py:267
// Protocol）。工具层只经此接口访问节点池与台账；宿主可传 NodeBackedRuntime
// 或自带持久化的实现。
// 与 CompletionRuntime 的关系：收口判定所需的只读面由其承担，本协议扩展
// 出写面与检索渲染面。
type AttributionAgentRuntime interface {
	CompletionRuntime

	// Subjects 参与 subagent 身份列表
	Subjects() []*SubjectRef
	// SearchKeyword 全池关键词检索
	SearchKeyword(keyword string) map[string]any
	// RenderTrajectory 按 subagent 渲染轨迹（overview/summary 路由）
	RenderTrajectory(subagent string) map[string]any
	// RenderPartialTrajectory 渲染两端节点之间的片段
	RenderPartialTrajectory(fromID, toID string) map[string]any
	// RenderNodeDetail 单节点详情
	RenderNodeDetail(nodeID string) map[string]any
	// RenderNodeField 节点字段字符窗口
	RenderNodeField(nodeID, fieldName string, start, limit int) map[string]any
	// MarkSignalTopic 给信号标主题（skill/experience），返回 recorded/updated
	MarkSignalTopic(signalID, category string, skillKey *string, relation *string) string
	// MarkSignalInvalid 标记信号无效
	MarkSignalInvalid(signalID string) string
	// RecordRewardFailure 记录 reward 失败归因
	RecordRewardFailure(signalID string, entries []map[string]any) string
	// RecordSkillCause 记录技能成因
	RecordSkillCause(signalID string, entries []map[string]any) string
	// RecordExperienceCause 记录经验成因
	RecordExperienceCause(signalID string, entries []map[string]any) string
	// RecordArtifactImprovement 记录产物改进建议
	RecordArtifactImprovement(md string) string
	// RecordSkillEvolution 记录技能演进提案
	RecordSkillEvolution(key, md string, confidence float64) string
	// RecordExperienceEvolution 记录经验演化判定
	RecordExperienceEvolution(outcome string, suggestions []string) string
	// RecordTrajectorySummary 记录轨迹总结
	RecordTrajectorySummary(summary string) string
	// SkillKeys 本次轨迹使用过的技能键集合
	SkillKeys() map[string]bool
	// SkillUsages 技能使用清单（初始提示的 Skill 清单段）
	SkillUsages() []*SkillUsage
	// OnProgress 进度回调（写入后的宿主通知点）
	OnProgress()
	// SkillEvolutionEnabled 技能演化开关
	SkillEvolutionEnabled() bool
	// TtseAdviceEnabled 经验（TTSE）建议开关
	TtseAdviceEnabled() bool
	// ArtifactImprovementRequired 是否必须提交产物改进建议
	ArtifactImprovementRequired() bool
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// defaultMaxIterations 归因 agent 默认迭代上限（agent.py:40）
	defaultMaxIterations = 80
	// defaultMaxContextMessages 默认上下文消息数上限（agent.py:41）
	defaultMaxContextMessages = 100
	// agentCardID 归因 agent 卡片 id（agent.py:42）
	agentCardID = "attribution-agent"
	// noLimitSeconds 无时限客户端的超时上限（reward/evidence_agent.py:50）
	noLimitSeconds = 30 * 24 * 3600.0
	// contextBudgetRailPriority token 预算 rail 优先级（agent.py:90）
	contextBudgetRailPriority = 950
	// llmStatusRailPriority LLM 状态 rail 优先级（agent.py:155）
	llmStatusRailPriority = 940
)

// skillTools 技能演化开关控制的两件工具（agent.py:355）。
var skillTools = map[string]bool{"submit_skill_evolution": true, "submit_skill_evolution_cause": true}

// experienceTools 经验开关控制的两件工具（agent.py:360）。
var experienceTools = map[string]bool{"submit_experience_evolution": true, "submit_experience_cause": true}

// markTool 两开关全关时一并摘除的标记工具（agent.py:363）。
const markTool = "mark_signal_topic"

// ──────────────────────────── 结构体 ────────────────────────────

// ContextBudgetRail 计量 provider 上报的 token 并在超预算后强制收口
// （agent.py:73；None 预算只计数不收口）。强制收口（非中止）保留工具已
// 写入的台账；宿主读 Exceeded 把运行标为 failed: tokens exceeded。
type ContextBudgetRail struct {
	interfaces.BaseRail
	// budget 预算（nil：只计数）
	budget *int
	// reasonPrefix 收口原因前缀
	reasonPrefix string
	// Spent 已消耗 token 数
	Spent int
	// Exceeded 是否已超限
	Exceeded bool
}

// NewContextBudgetRail 构造（agent.py:84）：budget ≤0 报错。
func NewContextBudgetRail(budgetTokens *int, reasonPrefix string) (*ContextBudgetRail, error) {
	if budgetTokens != nil && *budgetTokens <= 0 {
		return nil, fmt.Errorf("budget_tokens must be greater than zero")
	}
	return &ContextBudgetRail{budget: budgetTokens, reasonPrefix: reasonPrefix}, nil
}

// Priority 优先级 950（agent.py:90）。
func (r *ContextBudgetRail) Priority() int { return contextBudgetRailPriority }

// finishPayload 收口载荷（agent.py:99）。
func (r *ContextBudgetRail) finishPayload(when string) map[string]any {
	return map[string]any{
		"reason": fmt.Sprintf("%s context budget exceeded (%d/%d, %s)", r.reasonPrefix, r.Spent, *r.budget, when),
		"status": "truncated",
	}
}

// BeforeModelCall 已超限时拒绝再调用（agent.py:104）。
func (r *ContextBudgetRail) BeforeModelCall(ctx context.Context, cbc *interfaces.AgentCallbackContext) error {
	if r.Exceeded {
		cbc.RequestForceFinish(r.finishPayload("refused"))
	}
	return nil
}

// AfterModelCall 累计用量并在超限时请求收口（agent.py:109）。
func (r *ContextBudgetRail) AfterModelCall(ctx context.Context, cbc *interfaces.AgentCallbackContext) error {
	modelInputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs)
	if !ok {
		return nil
	}
	tokens := UsageTokens(modelInputs.Response)
	if tokens > 0 {
		r.Spent += tokens
	}
	if r.budget != nil && r.Spent > *r.budget {
		if !r.Exceeded {
			r.Exceeded = true
			logger.Warn(logComponent).
				Str("reason_prefix", r.reasonPrefix).
				Msgf("context budget exceeded (%d/%d); finishing agent", r.Spent, *r.budget)
		}
		cbc.RequestForceFinish(r.finishPayload("exceeded"))
	}
	return nil
}

// LlmStatusRail 向状态汇上报请求级 LLM 状态事件（running → 终态）
// （agent.py:175）。
type LlmStatusRail struct {
	interfaces.BaseRail
	sink            StatusSink
	stage           string
	agentID         string
	model           string
	counter         []int
	lastRequestID   *string
	eventStarted    map[string]int64
	eventIterations map[string]*int
}

// NewLlmStatusRail 构造（agent.py:182）。
func NewLlmStatusRail(sink StatusSink, stage, agentID, model string, counter []int) *LlmStatusRail {
	return &LlmStatusRail{
		sink: sink, stage: stage, agentID: agentID, model: model,
		counter:      counter,
		eventStarted: map[string]int64{}, eventIterations: map[string]*int{},
	}
}

// Priority 优先级 940（agent.py:155）。
func (r *LlmStatusRail) Priority() int { return llmStatusRailPriority }

// requestID 生成请求序号（agent.py:187）。
func (r *LlmStatusRail) requestID() string {
	r.counter[0]++
	return fmt.Sprintf("llm-%d", r.counter[0])
}

// BeforeModelCall 上报 running 事件（agent.py:191）。
func (r *LlmStatusRail) BeforeModelCall(ctx context.Context, cbc *interfaces.AgentCallbackContext) error {
	var iteration *int
	if modelInputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs); ok {
		iteration = &modelInputs.ReactIteration
	}
	now := time.Now().UnixNano()
	event := &LlmRequestEvent{
		RequestID: r.requestID(), Stage: r.stage, CallKind: "agent", Status: "running",
		StartedAtNs: now, AgentID: strPtrOrNil(r.agentID), Iteration: iteration,
		Model: strPtrOrNil(r.model),
	}
	r.lastRequestID = &event.RequestID
	r.eventStarted[event.RequestID] = event.StartedAtNs
	r.eventIterations[event.RequestID] = iteration
	r.reportSafe(event)
	return nil
}

// AfterModelCall 上报 succeeded 终态事件（agent.py:214）。
func (r *LlmStatusRail) AfterModelCall(ctx context.Context, cbc *interfaces.AgentCallbackContext) error {
	requestID := r.lastRequestID
	if requestID == nil {
		return nil
	}
	modelInputs, _ := cbc.Inputs().(*interfaces.ModelCallInputs)
	if modelInputs == nil {
		return nil
	}
	r.lastRequestID = nil
	tokenUsage := map[string]any{}
	if response := modelInputs.Response; response != nil && response.UsageMetadata != nil {
		if response.UsageMetadata.InputTokens > 0 {
			tokenUsage["input_tokens"] = response.UsageMetadata.InputTokens
		}
		if response.UsageMetadata.OutputTokens > 0 {
			tokenUsage["output_tokens"] = response.UsageMetadata.OutputTokens
		}
		if response.UsageMetadata.TotalTokens > 0 {
			tokenUsage["total_tokens"] = response.UsageMetadata.TotalTokens
		}
	}
	endedAt := time.Now().UnixNano()
	preview := truncate(responseText(modelInputs.Response), 100)
	var previewValue *string
	if preview != "" {
		previewValue = &preview
	}
	completed := &LlmRequestEvent{
		RequestID: *requestID, Stage: r.stage, CallKind: "agent", Status: "succeeded",
		StartedAtNs: r.eventStarted[*requestID], EndedAtNs: &endedAt,
		AgentID: strPtrOrNil(r.agentID), Iteration: r.eventIterations[*requestID],
		Model: strPtrOrNil(r.model), ResponsePreview: previewValue,
		ToolCalls: responseToolNames(modelInputs.Response), TokenUsage: tokenUsage,
	}
	delete(r.eventIterations, *requestID)
	r.reportSafe(completed)
	return nil
}

// OnModelException 上报 failed 终态事件（agent.py:249）。
func (r *LlmStatusRail) OnModelException(ctx context.Context, cbc *interfaces.AgentCallbackContext) error {
	requestID := r.lastRequestID
	if requestID == nil {
		return nil
	}
	r.lastRequestID = nil
	errorText := "model call failed"
	if cbc.Exception() != nil {
		errorText = cbc.Exception().Error()
	}
	endedAt := time.Now().UnixNano()
	clipped := truncate(errorText, 200)
	failed := &LlmRequestEvent{
		RequestID: *requestID, Stage: r.stage, CallKind: "agent", Status: "failed",
		StartedAtNs: r.eventStarted[*requestID], EndedAtNs: &endedAt,
		AgentID: strPtrOrNil(r.agentID), Iteration: r.eventIterations[*requestID],
		Model: strPtrOrNil(r.model), Error: &clipped,
	}
	delete(r.eventIterations, *requestID)
	r.reportSafe(failed)
	return nil
}

// reportSafe 状态丢失不得打断运行（各上报点 except 等价）。
func (r *LlmStatusRail) reportSafe(event *LlmRequestEvent) {
	defer func() {
		if _ = recover(); true {
			logger.Debug(logComponent).Str("stage", r.stage).Msg("status sink raised; ignored")
		}
	}()
	r.sink.Report(event)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// WithoutTimeLimits 返回客户端无 HTTP/首块/空闲时限的模型副本
// （agent.py:42；NO_TIME_LIMITS 语义，自带 HTTP 客户端；Go 侧 Model 每实例
// 自建客户端，use_shared_llm_http_client 无对应字段——偏差 D-22.10-9）。
func WithoutTimeLimits(model *llm.Model) *llm.Model {
	if model == nil || model.ClientConfig == nil {
		return model
	}
	clientConfig := *model.ClientConfig
	limit := noLimitSeconds
	clientConfig.Timeout = limit
	clientConfig.StreamFirstChunkTimeout = nil
	clientConfig.StreamIdleTimeout = nil
	return &llm.Model{ModelConfig: model.ModelConfig, ClientConfig: &clientConfig}
}

// UsageTokens 一次模型响应上报的总 token 数（agent.py:57），无上报返回 0。
func UsageTokens(response *llmschema.AssistantMessage) int {
	if response == nil || response.UsageMetadata == nil {
		return 0
	}
	usage := response.UsageMetadata
	if usage.TotalTokens > 0 {
		return usage.TotalTokens
	}
	return usage.InputTokens + usage.OutputTokens
}

// FilterAttributionTools 摘除禁用开关的工具（agent.py:374）；两开关全关时
// 连 mark 工具一并摘除。
func FilterAttributionTools(tools []*AttributionTool, skillEvolution, ttseAdvice bool) []*AttributionTool {
	dropped := map[string]bool{}
	if !skillEvolution {
		for name := range skillTools {
			dropped[name] = true
		}
	}
	if !ttseAdvice {
		for name := range experienceTools {
			dropped[name] = true
		}
	}
	if !skillEvolution && !ttseAdvice {
		dropped[markTool] = true
	}
	result := make([]*AttributionTool, 0, len(tools))
	for _, tool := range tools {
		if !dropped[tool.ToolName] {
			result = append(result, tool)
		}
	}
	return result
}

// FilterSkillEvolutionTool 兼容包装：只按技能开关过滤（agent.py:391）。
func FilterSkillEvolutionTool(tools []*AttributionTool, enabled bool) []*AttributionTool {
	return FilterAttributionTools(tools, enabled, true)
}

// blockPattern 块标记（RE2 无反向引用：双捕获后校验首尾同名，非同名回退原文）。
var blockPattern = regexp.MustCompile(`(?s)<!--\s*(\w+):start\s*-->\n?(.*?)<!--\s*(\w+):end\s*-->\n?`)

// stripNamedBlocks 移除禁用开关的可选 prompt 块（agent.py:396）。
func stripNamedBlocks(prompt string, disabled map[string]bool) string {
	return blockPattern.ReplaceAllStringFunc(prompt, func(match string) string {
		groups := blockPattern.FindStringSubmatch(match)
		if groups == nil || groups[1] != groups[3] {
			return match
		}
		if disabled[groups[1]] {
			return ""
		}
		return groups[2]
	})
}

// renumberGoals 移除可选目标后重排编号（agent.py:405）。
func renumberGoals(prompt string) string {
	lines := strings.Split(prompt, "\n")
	start := -1
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# 目标") || strings.HasPrefix(trimmed, "# Goals") {
			start = index
			break
		}
	}
	if start < 0 {
		return prompt
	}
	numberPattern := regexp.MustCompile(`^\d+\. (.*)$`)
	number := 0
	for index := start + 1; index < len(lines); index++ {
		line := lines[index]
		if strings.HasPrefix(line, "# ") {
			break
		}
		if match := numberPattern.FindStringSubmatch(line); match != nil {
			number++
			lines[index] = fmt.Sprintf("%d. %s", number, match[1])
		}
	}
	return strings.Join(lines, "\n")
}

// BuildAttributionSystemPrompt 组装系统提示词（agent.py:426）；禁用开关
// 丢失其可选块。
func BuildAttributionSystemPrompt(language string, swarmMode, skillEvolution, ttseAdvice bool) (string, error) {
	lang := normalizeLanguage(language)
	prompt, err := LoadPromptFile(lang + ".md")
	if err != nil {
		return "", err
	}
	if swarmMode {
		extra, err2 := LoadPromptFile("swarm_" + lang + ".md")
		if err2 != nil {
			return "", err2
		}
		prompt = prompt + "\n\n" + extra
	}
	disabled := map[string]bool{}
	if !skillEvolution {
		disabled["skill_evolution"] = true
	}
	if !ttseAdvice {
		disabled["experience"] = true
	}
	if len(disabled) > 0 {
		prompt = renumberGoals(stripNamedBlocks(prompt, disabled))
	}
	return prompt + "\n\n" + OutputLanguageDirective(lang), nil
}

// RenderSignalBlock 每条诊断信号一行 JSON，原文未翻译（agent.py:447）；
// premarks 附加规则提示，不产生义务。
func RenderSignalBlock(signals []*DiagnosticSignal, premarks map[string][]string) string {
	rows := make([]string, 0, len(signals))
	for _, signal := range signals {
		data := signal.ToDict()
		if keys, ok := premarks[signal.SignalID]; ok && len(keys) > 0 {
			data["rule_premark"] = keys
		}
		rows = append(rows, sortedJSON(data))
	}
	return strings.Join(rows, "\n")
}

// RenderSubjectsBlock 每个 subagent 一行（agent.py:463）。
func RenderSubjectsBlock(subjects []*SubjectRef) string {
	lines := make([]string, 0, len(subjects))
	for _, subject := range subjects {
		lines = append(lines, fmt.Sprintf("- %s | %s | %s", subject.ID, subject.DisplayName, subject.Kind))
	}
	return strings.Join(lines, "\n")
}

// RenderSkillBlock 每个使用过的技能一行（agent.py:468）。
func RenderSkillBlock(usages []*SkillUsage) string {
	lines := make([]string, 0, len(usages))
	for _, usage := range usages {
		lines = append(lines, fmt.Sprintf("- %s（最早调用节点 %s）", usage.SkillKey, usage.FirstNodeID))
	}
	return strings.Join(lines, "\n")
}

// BuildAttributionInitialPrompt 组装初始用户提示（agent.py:473）：任务、
// reward、信号、主体、Skill 清单。skill_usages（规则检出，可选）追加 Skill
// 清单段与全局建议约束；禁用开关丢失对应分段。
func BuildAttributionInitialPrompt(taskDescription string, rewardOverall *RewardOverall, signals []*DiagnosticSignal, subjects []*SubjectRef, language string, reviewDeliverables, skillEvolution, ttseAdvice bool, skillUsages []*SkillUsage, premarks map[string][]string) string {
	lang := normalizeLanguage(language)
	var usages []*SkillUsage
	if skillEvolution {
		usages = skillUsages
	}
	if lang == "en" {
		rewardBlock := "（本次无 Reward 总评）"
		enReward := "(no reward overall this run)"
		_ = rewardBlock
		if rewardOverall != nil {
			enReward = fmt.Sprintf("- Total score: %d\n- Comment: %s", rewardOverall.TotalScore, rewardOverall.Comment)
		}
		skillSection := ""
		if len(usages) > 0 {
			skillSection = "\n\n## Skills Used by This Trajectory\n" + RenderSkillBlock(usages) + "\n" +
				"`submit_skill_evolution` and `mark_signal_topic(category=\"skill\")` must use a name from this list."
		}
		experienceSection := ""
		if ttseAdvice {
			experienceSection = "\n\n## Experience (TTSE) Hints\n" +
				"- Tool execution failed -> outcome is at least `partial`;\n" +
				"- A user negative-feedback signal exists -> `partial`;\n" +
				"- Fewer than 5 tool calls -> do not submit an experience entry.\n" +
				"Decide first, mark second: call `mark_signal_topic(category=\"experience\")` only when you will distill an experience; if you change your mind, undo the mark with `mark_signal_invalid`."
		}
		marked := skillEvolution || ttseAdvice
		routeExtra := ""
		if marked {
			routeExtra = "- Signal marked skill/experience -> its `submit_*_cause` tool; unmarked rule signals are not submitted (their conclusion goes into `submit_trajectory_summary`).\n"
		}
		order := "Work order: read with `view_*` -> judge and `mark_signal_topic` -> directed cause tools -> global advice tools -> `submit_trajectory_summary` -> `check_attribution_complete` until it returns all_done=true. The mark of a signal must precede its cause; interleaving is fine."
		if !marked {
			order = "Work order: read with `view_*` -> directed cause tools -> `submit_trajectory_summary` -> `check_attribution_complete` until it returns all_done=true."
		}
		scope := ""
		if !reviewDeliverables {
			scope = "\n\n## Scope\nThe selection holds no final version of a deliverable, so no deliverable was reviewed: analyse the process only (tool errors, environment, efficiency, how skills were used) and do not call submit_artifact_improvement; check_attribution_complete does not ask for it."
		}
		signalBlock := RenderSignalBlock(signals, premarks)
		if signalBlock == "" {
			signalBlock = "(none)"
		}
		return "## Task Description\n" + taskDescription + "\n\n" +
			"## Reward Overall\n" + enReward + "\n\n" +
			"## Diagnostic Signals (one JSON per line, verbatim, not translated)\n" + signalBlock + "\n\n" +
			"## Subagent List (subagent_id = subagent_key; display_name is the display name; kind is the type)\n" +
			RenderSubjectsBlock(subjects) + skillSection + experienceSection + "\n\n" +
			"## Routing and order\nRoute every signal exactly as follows:\n" +
			"- Reward-source signal -> `submit_reward_failure` (or `mark_signal_invalid`);\n" +
			routeExtra + order + scope
	}
	rewardText := "（本次无 Reward 总评）"
	if rewardOverall != nil {
		rewardText = fmt.Sprintf("- 总分：%d\n- 总评：%s", rewardOverall.TotalScore, rewardOverall.Comment)
	}
	skillSection := ""
	if len(usages) > 0 {
		skillSection = "\n\n## 本次轨迹使用的 Skill 清单\n" + RenderSkillBlock(usages) + "\n" +
			"`submit_skill_evolution` 的 target 与 `mark_signal_topic(category=\"skill\")` 的 skill_key 必须从本清单选择。"
	}
	experienceSection := ""
	if ttseAdvice {
		experienceSection = "\n\n## 经验判定（TTSE）提示\n" +
			"- 轨迹存在工具执行失败 → outcome 至少 `partial`；\n" +
			"- 存在用户负反馈信号 → `partial`；\n" +
			"- 工具调用次数 < 5 → 本次不产出 experience 条目。\n" +
			"先判定后标记：只有确定会沉淀经验时才调用 `mark_signal_topic(category=\"experience\")`；若标记后推翻判定，用 `mark_signal_invalid` 解除。"
	}
	marked := skillEvolution || ttseAdvice
	routeExtra := ""
	if marked {
		routeExtra = "- 被标 skill/experience 的信号 → 对应的 `submit_*_cause` 工具；未标记的规则信号不提交，结论写进 `submit_trajectory_summary`。\n"
	}
	order := "工作顺序：`view_*` 读轨迹 → 判定并 `mark_signal_topic` → 定向归因工具 → 全局演进工具 → `submit_trajectory_summary` → `check_attribution_complete`，直到返回 all_done=true。每个信号的标记必须先于其定向提交；允许边判边标边提。"
	if !marked {
		order = "工作顺序：`view_*` 读轨迹 → 定向归因工具 → `submit_trajectory_summary` → `check_attribution_complete`，直到返回 all_done=true。"
	}
	scope := ""
	if !reviewDeliverables {
		scope = "\n\n## 本次范围\n框选中没有交付物的最终版本，本次没有评估交付物：只分析过程问题（工具报错、环境、效率、Skill 用法），不要调用 submit_artifact_improvement；check_attribution_complete 不会要求它。"
	}
	signalBlock := RenderSignalBlock(signals, premarks)
	if signalBlock == "" {
		signalBlock = "（无）"
	}
	return "## 任务描述\n" + taskDescription + "\n\n" +
		"## Reward 总评\n" + rewardText + "\n\n" +
		"## 待归因诊断信号（每行一条 JSON，原文未翻译）\n" + signalBlock + "\n\n" +
		"## subagent 列表（subagent_id = subagent_key；display_name 为展示名；kind 为类型）\n" +
		RenderSubjectsBlock(subjects) + skillSection + experienceSection + "\n\n" +
		"## 信号路由与工作顺序\n按以下规则逐条路由：\n" +
		"- reward 源信号 → `submit_reward_failure`（或 `mark_signal_invalid`）；\n" +
		routeExtra + order + scope
}

// BuildWakeText 从收口校验结果组装一次性 wake 用户轮文本（agent.py:621）。
func BuildWakeText(checkJSON map[string]any, language string) string {
	block := sortedJSON(checkJSON)
	if normalizeLanguage(language) == "en" {
		return "The previous run ended naturally, but the completion check did not pass. " +
			"check_attribution_complete returned:\n\n" + block + "\n\n" +
			"Please finish the remaining items:\n" +
			"- pending_reward_signal_ids: submit_reward_failure or mark_signal_invalid;\n" +
			"- pending_skill_cause_signal_ids / pending_experience_cause_signal_ids: submit the matching submit_*_cause tool;\n" +
			"- missing_skill_globals: submit_skill_evolution for each listed skill;\n" +
			"- missing_experience_evolution=true: submit_experience_evolution;\n" +
			"- missing_trajectory_summary=true: submit_trajectory_summary;\n" +
			"- Then call check_attribution_complete again until all_done=true; at the end, echo that JSON verbatim."
	}
	return "上一轮运行已自然结束，但完成度检查未通过。check_attribution_complete 返回：\n\n" +
		block + "\n\n" +
		"请继续完成未汇报项：\n" +
		"- pending_reward_signal_ids：用 submit_reward_failure 完成定位归因，或 mark_signal_invalid 标记无效；\n" +
		"- pending_skill_cause_signal_ids / pending_experience_cause_signal_ids：调用对应的 submit_*_cause 工具；\n" +
		"- missing_skill_globals：为列出的每个 skill 调用 submit_skill_evolution；\n" +
		"- missing_experience_evolution=true：调用 submit_experience_evolution；\n" +
		"- missing_trajectory_summary=true：调用 submit_trajectory_summary；\n" +
		"- 完成后再次调用 check_attribution_complete，直到 all_done=true；结束时原样复述该 JSON。"
}

// BuildTrajectorySummarySystemPrompt 摘要专用 agent 的系统提示词（agent.py:651）。
func BuildTrajectorySummarySystemPrompt(language string) (string, error) {
	lang := normalizeLanguage(language)
	prompt, err := LoadPromptFile("summary_" + lang + ".md")
	if err != nil {
		return "", err
	}
	return prompt + "\n\n" + OutputLanguageDirective(lang), nil
}

// BuildTrajectorySummaryInitialPrompt 摘要专用 agent 的初始用户提示（agent.py:657）。
func BuildTrajectorySummaryInitialPrompt(taskHint string, subjects []*SubjectRef, language string) string {
	lang := normalizeLanguage(language)
	hint := strings.TrimSpace(taskHint)
	if lang == "en" {
		if hint == "" {
			hint = "(none)"
		}
		return "## Task Hint (may be empty or incomplete)\n" + hint + "\n\n" +
			"## Subagent List (subagent_id = subagent_key; display_name is the display name; kind is the type)\n" +
			RenderSubjectsBlock(subjects) + "\n\n" +
			"Read the selected trajectory, then call submit_trajectory_summary with one paragraph of at most 300 characters that contains no concrete node ids."
	}
	if hint == "" {
		hint = "（无）"
	}
	return "## 任务线索（可能为空或不完整）\n" + hint + "\n\n" +
		"## subagent 列表（subagent_id = subagent_key；display_name 为展示名；kind 为类型）\n" +
		RenderSubjectsBlock(subjects) + "\n\n" +
		"请阅读选中范围的轨迹，然后调用 submit_trajectory_summary 提交一段不超过 300 字、不包含具体节点 id 的摘要。"
}

// responseText 响应正文本（agent.py:122）。
func responseText(response *llmschema.AssistantMessage) string {
	if response == nil {
		return ""
	}
	content := response.Content
	if content.IsText() {
		return content.Text()
	}
	var parts []string
	for _, part := range content.Parts() {
		if part.Type == "text" && part.Text != "" {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// responseToolNames 归一响应的工具调用名列表（agent.py:139）。
func responseToolNames(response *llmschema.AssistantMessage) []string {
	var names []string
	if response == nil {
		return names
	}
	for _, call := range response.ToolCalls {
		if call.Name != "" {
			names = append(names, call.Name)
		}
	}
	return names
}
