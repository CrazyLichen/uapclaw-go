package evolution

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	saconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/config"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
	ceservice "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/service"
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MergedMemoryItem _merge_memories 归一化后的单条记忆。
// Python: team_context_evolution_rail.py:34 MergedMemoryItem
type MergedMemoryItem struct {
	// Content 记忆正文
	Content string
	// Source 来源（"personal" | "shared"）
	Source string
	// Namespace 命名空间
	Namespace string
	// Title 标题
	Title string
	// Section 分类
	Section string
	// WhenToUse 使用条件
	WhenToUse string
	// Query 查询
	Query string
	// Experience 经验列表
	Experience []string
}

// MergedRetrieveResult _merge_memories 的输出，传给 prompt 格式化器。
// Python: team_context_evolution_rail.py:47 MergedRetrieveResult
type MergedRetrieveResult struct {
	// MemoryString 合并后的记忆文本（注入上下文块的正文）
	MemoryString string
	// PersonalItems 个人库记忆项
	PersonalItems []MergedMemoryItem
	// SharedItems 共享库记忆项
	SharedItems []MergedMemoryItem
	// PersonalNamespace 个人库命名空间
	PersonalNamespace string
	// SharedNamespace 共享库命名空间
	SharedNamespace string
	// RetrievedAt 检索时间（UTC）
	RetrievedAt string
}

// TeamInsightEntry 一条带出处的成员经验（供团队 leader 合成）。
// Python: team_context_evolution_rail.py:62 TeamInsightEntry
type TeamInsightEntry struct {
	// Role 成员角色
	Role string
	// Query 任务查询
	Query string
	// Content 可执行经验文本
	Content string
	// TaskStatus 任务状态（resolved/failed/unknown）
	TaskStatus string
}

// TeamInsightBuffer 团队内存在途经验交接缓冲（所有 rail 共享引用）。
// Python: team_context_evolution_rail.py:77 TeamInsightBuffer
// Go 偏差：Python 单线程直接 append 列表；Go 回调可能来自多个 goroutine，
// 用 sync.Mutex 保护共享切片（同语义）。
type TeamInsightBuffer struct {
	// mu 保护 insights 并发读写
	mu sync.Mutex
	// insights 待 leader 合成的经验条目
	insights []TeamInsightEntry
}

// TeamContextEvolutionRail 团队双层（个人+共享）上下文演化轨道。
// 嵌入 rails.DeepAgentRail（不嵌入 ContextEvolutionRail，偏差 D-24.4-5）。
// Priority=50，在 BeforeTaskIteration 并发检索个人/共享库并合并注入系统提示词，
// 在 AfterTaskIteration 恢复提示词、写回 memories_used、个人库写轨迹并交接经验给团队缓冲；
// 仅 leader 在 resolved/failed 时 drain 缓冲并合成写入共享库。
//
// Python: openjiuwen/harness/rails/evolution/team_context_evolution_rail.py:105 TeamContextEvolutionRail
type TeamContextEvolutionRail struct {
	rails.DeepAgentRail

	// teamID 团队标识
	teamID string
	// agentRole 成员角色
	agentRole string
	// personalNS 个人库命名空间（teamID:agentRole）
	personalNS string
	// sharedNS 共享库命名空间（teamID）
	sharedNS string
	// personalService 个人库记忆服务
	personalService taskMemoryServicer
	// sharedService 共享库记忆服务
	sharedService taskMemoryServicer
	// isTeamLeader 是否团队 leader（共享库唯一写入者）
	isTeamLeader bool
	// insightBuffer 团队经验交接缓冲（可为 nil）
	insightBuffer *TeamInsightBuffer
	// injectMemoriesInContext 是否将合并记忆注入系统提示词
	injectMemoriesInContext bool
	// autoSummarize 是否自动总结轨迹
	autoSummarize bool
	// teamMemoryDir 自建服务使用的记忆根目录
	teamMemoryDir string
	// personalAlgo 自建个人库使用的算法
	personalAlgo string
	// sharedAlgo 自建共享库使用的算法
	sharedAlgo string

	// currentQuery 当前迭代的查询
	currentQuery string
	// agent Agent 引用（首次 beforeTaskIteration 时捕获）
	agent agentinterfaces.BaseAgent
	// memoriesUsed 当前迭代使用的记忆数量
	memoriesUsed int
	// originalPromptTemplate 注入记忆前的原始提示词模板（用于恢复）
	originalPromptTemplate []map[string]any
	// nextTaskStatus 预置的下一次任务状态（SetTaskStatus 设置，使用后清空）
	nextTaskStatus *string
}

// TeamContextEvolutionRailOption 团队上下文演化轨道构造选项。
type TeamContextEvolutionRailOption func(*TeamContextEvolutionRail)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// teamContextEvolutionPriority 团队上下文演化轨道优先级。
	// Python: TeamContextEvolutionRail.priority = 50
	teamContextEvolutionPriority = 50

	// teamMemoryContextHeader 合并记忆注入块头部。
	// Python: "[MEMORY CONTEXT]"
	teamMemoryContextHeader = "[MEMORY CONTEXT]"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTeamInsightBuffer 创建空的团队经验缓冲。
func NewTeamInsightBuffer() *TeamInsightBuffer {
	return &TeamInsightBuffer{}
}

// Add 追加一条经验到缓冲。
// Python: TeamInsightBuffer.add(entry)
func (b *TeamInsightBuffer) Add(entry TeamInsightEntry) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.insights = append(b.insights, entry)
}

// Drain 取出并清空缓冲内的全部经验。
// Python: TeamInsightBuffer.drain()
func (b *TeamInsightBuffer) Drain() []TeamInsightEntry {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	items := b.insights
	b.insights = []TeamInsightEntry{}
	return items
}

// NewTeamContextEvolutionRail 创建团队双层记忆轨道。
// personalService/sharedService 为 nil 时按 Python 约定自建 JSON 持久化 TaskMemoryService。
// Python: team_context_evolution_rail.py:114 TeamContextEvolutionRail.__init__
// 校验/构造错误在 Go 侧以 error 返回（Python 抛异常）。
func NewTeamContextEvolutionRail(
	teamID string,
	agentRole string,
	personalService taskMemoryServicer,
	sharedService taskMemoryServicer,
	opts ...TeamContextEvolutionRailOption,
) (*TeamContextEvolutionRail, error) {
	r := &TeamContextEvolutionRail{
		teamID:                  teamID,
		agentRole:               agentRole,
		personalNS:              fmt.Sprintf("%s:%s", teamID, agentRole),
		sharedNS:                teamID,
		injectMemoriesInContext: true,
		autoSummarize:           true,
		teamMemoryDir:           "./memories",
		personalAlgo:            "ace",
		sharedAlgo:              "cognition",
	}
	for _, opt := range opts {
		opt(r)
	}

	// 自建缺失的服务（对齐 Python 默认 persist_type="json" 的路径约定）
	memoryDir := r.teamMemoryDir
	if memoryDir == "" {
		memoryDir = "./memories"
	}
	if personalService == nil {
		svc, err := ceservice.NewTaskMemoryService(
			ceservice.WithPersistType("json"),
			ceservice.WithPersistPath(fmt.Sprintf("%s/%s/%s.json", memoryDir, r.teamID, r.agentRole)),
			ceservice.WithRetrievalAlgo(r.personalAlgo),
			ceservice.WithSummaryAlgo(r.personalAlgo),
		)
		if err != nil {
			return nil, fmt.Errorf("create personal TaskMemoryService: %w", err)
		}
		personalService = svc
	}
	if sharedService == nil {
		svc, err := ceservice.NewTaskMemoryService(
			ceservice.WithPersistType("json"),
			ceservice.WithPersistPath(fmt.Sprintf("%s/%s/shared.json", memoryDir, r.teamID)),
			ceservice.WithRetrievalAlgo(r.sharedAlgo),
			ceservice.WithSummaryAlgo(r.sharedAlgo),
		)
		if err != nil {
			return nil, fmt.Errorf("create shared TaskMemoryService: %w", err)
		}
		sharedService = svc
	}
	r.personalService = personalService
	r.sharedService = sharedService

	// 加载两个命名空间已持久化的记忆
	if err := r.personalService.LoadMemories(context.Background(), r.personalNS); err != nil {
		logger.Warn(logComponent).Err(err).
			Str("personal_ns", r.personalNS).
			Msg("TeamContextEvolutionRail load personal memories failed")
	}
	if err := r.sharedService.LoadMemories(context.Background(), r.sharedNS); err != nil {
		logger.Warn(logComponent).Err(err).
			Str("shared_ns", r.sharedNS).
			Msg("TeamContextEvolutionRail load shared memories failed")
	}

	logger.Info(logComponent).
		Str("personal_ns", r.personalNS).
		Str("shared_ns", r.sharedNS).
		Msg("TeamContextEvolutionRail initialised")

	return r, nil
}

// WithTeamMemoryDir 设置自建服务使用的记忆根目录（默认 ./memories）。
func WithTeamMemoryDir(dir string) TeamContextEvolutionRailOption {
	return func(r *TeamContextEvolutionRail) { r.teamMemoryDir = dir }
}

// WithTeamPersonalAlgo 设置个人库算法（默认 ace）。
func WithTeamPersonalAlgo(algo string) TeamContextEvolutionRailOption {
	return func(r *TeamContextEvolutionRail) { r.personalAlgo = algo }
}

// WithTeamSharedAlgo 设置共享库算法（默认 cognition）。
func WithTeamSharedAlgo(algo string) TeamContextEvolutionRailOption {
	return func(r *TeamContextEvolutionRail) { r.sharedAlgo = algo }
}

// WithTeamLeader 设置是否团队 leader。
func WithTeamLeader(isLeader bool) TeamContextEvolutionRailOption {
	return func(r *TeamContextEvolutionRail) { r.isTeamLeader = isLeader }
}

// WithTeamInsightBuffer 设置团队经验交接缓冲。
func WithTeamInsightBuffer(buffer *TeamInsightBuffer) TeamContextEvolutionRailOption {
	return func(r *TeamContextEvolutionRail) { r.insightBuffer = buffer }
}

// WithTeamInjectMemoriesInContext 设置是否将记忆注入系统提示词。
func WithTeamInjectMemoriesInContext(v bool) TeamContextEvolutionRailOption {
	return func(r *TeamContextEvolutionRail) { r.injectMemoriesInContext = v }
}

// WithTeamAutoSummarize 设置是否自动总结轨迹。
func WithTeamAutoSummarize(v bool) TeamContextEvolutionRailOption {
	return func(r *TeamContextEvolutionRail) { r.autoSummarize = v }
}

// Priority 返回轨道优先级（50）。
func (r *TeamContextEvolutionRail) Priority() int { return teamContextEvolutionPriority }

// MemoriesUsed 返回当前迭代使用的记忆数量。
func (r *TeamContextEvolutionRail) MemoriesUsed() int { return r.memoriesUsed }

// CurrentQuery 返回当前迭代的查询。
func (r *TeamContextEvolutionRail) CurrentQuery() string { return r.currentQuery }

// PersonalNamespace 返回个人库命名空间。
func (r *TeamContextEvolutionRail) PersonalNamespace() string { return r.personalNS }

// SharedNamespace 返回共享库命名空间。
func (r *TeamContextEvolutionRail) SharedNamespace() string { return r.sharedNS }

// SetTaskStatus 预置下一次 after_task_iteration 使用的任务状态。
// status: "resolved" | "failed" | "unknown"
// Python: team_context_evolution_rail.py:184 set_task_status
func (r *TeamContextEvolutionRail) SetTaskStatus(status string) {
	r.nextTaskStatus = &status
}

// GetCallbacks 注册 BeforeTaskIteration / AfterTaskIteration 回调。
// 合并 DeepAgentRail 默认回调后覆盖为 Team rail 的实现。
func (r *TeamContextEvolutionRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.DeepAgentRail.GetCallbacks()
	callbacks[agentinterfaces.CallbackBeforeTaskIteration] = func(ctx context.Context, railCtx any) error {
		cbc, ok := railCtx.(*agentinterfaces.AgentCallbackContext)
		if !ok || cbc == nil {
			return nil
		}
		return r.BeforeTaskIteration(ctx, cbc)
	}
	callbacks[agentinterfaces.CallbackAfterTaskIteration] = func(ctx context.Context, railCtx any) error {
		cbc, ok := railCtx.(*agentinterfaces.AgentCallbackContext)
		if !ok || cbc == nil {
			return nil
		}
		return r.AfterTaskIteration(ctx, cbc)
	}
	return callbacks
}

// BeforeTaskIteration 每次任务迭代前并行检索个人/共享记忆、合并并注入系统提示词。
// Python: team_context_evolution_rail.py:194 before_task_iteration
func (r *TeamContextEvolutionRail) BeforeTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if cbc == nil {
		return nil
	}

	// 重置每次迭代状态
	r.memoriesUsed = 0
	r.originalPromptTemplate = nil

	// 捕获 agent 引用（只在首次为 nil 时赋值）
	if r.agent == nil {
		r.agent = cbc.Agent()
	}

	// 从 TaskIterationInputs 取 query；空查询不检索
	query := ""
	if inputs := cbc.Inputs(); inputs != nil {
		if taskInputs, ok := inputs.(*agentinterfaces.TaskIterationInputs); ok && taskInputs != nil {
			query = taskInputs.Query
		}
	}
	if query == "" {
		return nil
	}
	r.currentQuery = query

	// 并发检索两个库（对齐 Python asyncio.gather）
	type retrieveOutcome struct {
		result *ceservice.RetrieveResult
		err    error
	}
	personalCh := make(chan retrieveOutcome, 1)
	sharedCh := make(chan retrieveOutcome, 1)
	go func() {
		if r.personalService == nil {
			personalCh <- retrieveOutcome{err: fmt.Errorf("personal service is nil")}
			return
		}
		res, err := r.personalService.Retrieve(ctx, r.personalNS, query)
		personalCh <- retrieveOutcome{result: res, err: err}
	}()
	go func() {
		if r.sharedService == nil {
			sharedCh <- retrieveOutcome{err: fmt.Errorf("shared service is nil")}
			return
		}
		res, err := r.sharedService.Retrieve(ctx, r.sharedNS, query)
		sharedCh <- retrieveOutcome{result: res, err: err}
	}()
	personalOutcome := <-personalCh
	sharedOutcome := <-sharedCh
	if personalOutcome.err != nil || sharedOutcome.err != nil {
		err := personalOutcome.err
		if err == nil {
			err = sharedOutcome.err
		}
		logger.Error(logComponent).Err(err).Msg("TeamContextEvolutionRail: dual retrieval failed")
		return nil
	}

	mergeResult := r.mergeMemories(personalOutcome.result, sharedOutcome.result)
	r.memoriesUsed = len(mergeResult.PersonalItems) + len(mergeResult.SharedItems)

	if mergeResult.MemoryString == "" || !r.injectMemoriesInContext {
		return nil
	}

	// 注入合并块到旧式 system prompt 模板
	deepAgent, ok := cbc.Agent().(hinterfaces.DeepAgentInterface)
	if !ok || deepAgent == nil {
		logger.Warn(logComponent).Msg("TeamContextEvolutionRail: agent has no config.prompt_template — skipping injection")
		return nil
	}
	reactAgent := deepAgent.ReactAgent()
	if reactAgent == nil {
		logger.Warn(logComponent).Msg("TeamContextEvolutionRail: agent has no config.prompt_template — skipping injection")
		return nil
	}
	reactCfg, ok := reactAgent.Config().(*saconfig.ReActAgentConfig)
	if !ok || reactCfg == nil {
		logger.Warn(logComponent).Msg("TeamContextEvolutionRail: agent has no config.prompt_template — skipping injection")
		return nil
	}

	// 深拷贝原始模板用于 after_task_iteration 恢复
	r.originalPromptTemplate = deepCopyPromptTemplate(reactCfg.PromptTemplate)

	memoryBlock := fmt.Sprintf("%s\n\n%s\n", teamMemoryContextHeader, mergeResult.MemoryString)
	newTemplate := make([]map[string]any, len(reactCfg.PromptTemplate))
	for i, msg := range reactCfg.PromptTemplate {
		newMsg := make(map[string]any, len(msg))
		for k, v := range msg {
			newMsg[k] = v
		}
		if role, _ := msg["role"].(string); role == "system" {
			content, _ := msg["content"].(string)
			newMsg["content"] = strings.TrimSpace(content + "\n\n" + memoryBlock)
		}
		newTemplate[i] = newMsg
	}

	newReactCfg := *reactCfg
	newReactCfg.PromptTemplate = newTemplate
	if err := reactAgent.Configure(ctx, &newReactCfg); err != nil {
		logger.Error(logComponent).Err(err).Msg("TeamContextEvolutionRail: failed to inject memories into PromptTemplate")
		r.originalPromptTemplate = nil
		return nil
	}

	logger.Debug(logComponent).
		Int("personal_items", len(mergeResult.PersonalItems)).
		Int("shared_items", len(mergeResult.SharedItems)).
		Msg("TeamContextEvolutionRail: injected merged block")
	return nil
}

// AfterTaskIteration 每次任务迭代后恢复提示词、写回 memories_used、写个人库并交接经验；
// leader 额外合成共享库。
// Python: team_context_evolution_rail.py:274 after_task_iteration
func (r *TeamContextEvolutionRail) AfterTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if cbc == nil {
		return nil
	}

	// 恢复原始提示词模板
	if r.originalPromptTemplate != nil {
		if deepAgent, ok := cbc.Agent().(hinterfaces.DeepAgentInterface); ok && deepAgent != nil {
			if reactAgent := deepAgent.ReactAgent(); reactAgent != nil {
				if reactCfg, ok := reactAgent.Config().(*saconfig.ReActAgentConfig); ok && reactCfg != nil {
					newReactCfg := *reactCfg
					newReactCfg.PromptTemplate = r.originalPromptTemplate
					if err := reactAgent.Configure(ctx, &newReactCfg); err != nil {
						logger.Error(logComponent).Err(err).Msg("TeamContextEvolutionRail: failed to restore PromptTemplate")
					}
				}
			}
		}
		r.originalPromptTemplate = nil
	}

	// 写回 memories_used 到结果字典
	if inputs := cbc.Inputs(); inputs != nil {
		if taskInputs, ok := inputs.(*agentinterfaces.TaskIterationInputs); ok && taskInputs != nil {
			if taskInputs.Result != nil {
				taskInputs.Result["memories_used"] = r.memoriesUsed
			}
		}
	}

	if !(r.autoSummarize && r.currentQuery != "") {
		return nil
	}

	// task_status：优先 pre-set，再用 inputs.TaskStatus，最后 "unknown"；消费后清空预置值
	taskStatus := ""
	if r.nextTaskStatus != nil {
		taskStatus = *r.nextTaskStatus
		r.nextTaskStatus = nil
	}
	if taskStatus == "" {
		if inputs := cbc.Inputs(); inputs != nil {
			if taskInputs, ok := inputs.(*agentinterfaces.TaskIterationInputs); ok && taskInputs != nil {
				taskStatus = taskInputs.TaskStatus
			}
		}
	}
	if taskStatus == "" {
		taskStatus = "unknown"
	}

	// 每个成员（含 leader）都写个人库并交接经验
	r.writePersonalAndHandoff(ctx, cbc, taskStatus)

	// 仅 leader 额外 drain 缓冲并写入共享库
	if r.isTeamLeader {
		r.SynthesizeTeamSummary(ctx, taskStatus, nil)
	}
	return nil
}

// SynthesizeTeamSummary 由 leader 排空团队缓冲并把合成结果写入共享库。
// 仅 leader 且 task_status 为 resolved/failed 时执行；异常只记录 Error 日志。
// Python: team_context_evolution_rail.py:413 synthesize_team_summary
func (r *TeamContextEvolutionRail) SynthesizeTeamSummary(ctx context.Context, taskStatus string, query *string) {
	if !r.isTeamLeader {
		logger.Warn(logComponent).
			Str("shared_ns", r.sharedNS).
			Msg("TeamContextEvolutionRail: synthesize_team_summary() called but is_team_leader=False")
		return
	}
	if taskStatus != "resolved" && taskStatus != "failed" {
		return
	}
	if query != nil {
		r.currentQuery = *query
	}
	if r.insightBuffer == nil {
		logger.Debug(logComponent).
			Str("shared_ns", r.sharedNS).
			Msg("TeamContextEvolutionRail: no insight buffer configured — nothing to synthesize")
		return
	}

	entries := r.insightBuffer.Drain()
	if len(entries) == 0 {
		logger.Debug(logComponent).
			Str("shared_ns", r.sharedNS).
			Msg("TeamContextEvolutionRail: no pending specialist insights to synthesize")
		return
	}

	insightLines := make([]string, 0, len(entries))
	for _, entry := range entries {
		querySnippet := entry.Query
		if runes := []rune(querySnippet); len(runes) > 80 {
			querySnippet = string(runes[:80]) + "..."
		}
		insightLines = append(insightLines, fmt.Sprintf(
			`- [%s] (status=%s, task: "%s") %s`,
			entry.Role, entry.TaskStatus, querySnippet, entry.Content,
		))
	}
	synthesisText := fmt.Sprintf(
		"Team synthesis — consolidated from %d specialist contributions:\n%s",
		len(insightLines), strings.Join(insightLines, "\n"),
	)

	if r.sharedService == nil {
		logger.Error(logComponent).
			Str("shared_ns", r.sharedNS).
			Msg("TeamContextEvolutionRail: team leader synthesis failed: shared service is nil")
		return
	}
	if _, err := r.sharedService.Summarize(
		ctx,
		r.sharedNS,
		"none",
		r.currentQuery,
		[]string{synthesisText},
		map[string]any{"task_status": taskStatus},
	); err != nil {
		logger.Error(logComponent).Err(err).
			Str("shared_ns", r.sharedNS).
			Msg("TeamContextEvolutionRail: team leader synthesis failed")
		return
	}

	// 统计去重后的角色集合（排序后输出，对齐 Python sorted set）
	roleSet := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		roleSet[entry.Role] = struct{}{}
	}
	roles := make([]string, 0, len(roleSet))
	for role := range roleSet {
		roles = append(roles, role)
	}
	sort.Strings(roles)

	logger.Info(logComponent).
		Int("insight_count", len(entries)).
		Int("role_count", len(roles)).
		Strs("roles", roles).
		Str("shared_ns", r.sharedNS).
		Str("task_status", taskStatus).
		Msg("TeamContextEvolutionRail: leader synthesized specialist insights into shared store")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// mergeMemories 归一化并合并两组检索结果（不重排、不去重、不截断）。
// Python: team_context_evolution_rail.py:499 _merge_memories
func (r *TeamContextEvolutionRail) mergeMemories(
	personalResult *ceservice.RetrieveResult,
	sharedResult *ceservice.RetrieveResult,
) *MergedRetrieveResult {
	var personalRaw, sharedRaw []ceschema.MemoryItem
	if personalResult != nil {
		personalRaw = personalResult.RetrievedMemory
	}
	if sharedResult != nil {
		sharedRaw = sharedResult.RetrievedMemory
	}

	personalItems := make([]MergedMemoryItem, 0, len(personalRaw))
	for _, mem := range personalRaw {
		personalItems = append(personalItems, toMergedItem(mem, "personal", r.personalNS))
	}
	sharedItems := make([]MergedMemoryItem, 0, len(sharedRaw))
	for _, mem := range sharedRaw {
		sharedItems = append(sharedItems, toMergedItem(mem, "shared", r.sharedNS))
	}

	return &MergedRetrieveResult{
		MemoryString:      r.formatBlock(personalItems, sharedItems),
		PersonalItems:     personalItems,
		SharedItems:       sharedItems,
		PersonalNamespace: r.personalNS,
		SharedNamespace:   r.sharedNS,
		RetrievedAt:       time.Now().UTC().Format(time.RFC3339Nano),
	}
}

// toMergedItem 将单条算法 retrieved memory 转换为 MergedMemoryItem。
// Python: team_context_evolution_rail.py:534 _to_merged_item
func toMergedItem(mem ceschema.MemoryItem, source string, namespace string) MergedMemoryItem {
	item := MergedMemoryItem{Source: source, Namespace: namespace}
	if mem == nil {
		return item
	}
	fields := mem.MemoryFields()
	content := fields.Content
	if content == "" && len(fields.Experience) > 0 {
		// Cognition 将知识存于 experience 列表，拼接后作为 content 暴露
		parts := make([]string, 0, len(fields.Experience))
		for _, e := range fields.Experience {
			if e != "" {
				parts = append(parts, e)
			}
		}
		content = strings.Join(parts, "; ")
	}
	var experience []string
	if len(fields.Experience) > 0 {
		experience = append([]string(nil), fields.Experience...)
	}
	item.Content = content
	item.Title = fields.Title
	item.Section = fields.Section
	item.WhenToUse = fields.WhenToUse
	item.Query = fields.Query
	item.Experience = experience
	return item
}

// formatBlock 格式化个人与共享记忆块。
// Python: team_context_evolution_rail.py:577 _format_block
func (r *TeamContextEvolutionRail) formatBlock(personalItems []MergedMemoryItem, sharedItems []MergedMemoryItem) string {
	var lines []string
	if len(personalItems) > 0 {
		lines = append(lines, fmt.Sprintf("Personal Experience [%s]:", r.agentRole))
		for _, item := range personalItems {
			lines = append(lines, "  • "+item.Content)
		}
		lines = append(lines, "")
	}
	if len(sharedItems) > 0 {
		lines = append(lines, "Team Insights:")
		for _, item := range sharedItems {
			lines = append(lines, "  • "+item.Content)
		}
		lines = append(lines, "")
	}
	return strings.TrimRightFunc(strings.Join(lines, "\n"), unicode.IsSpace)
}

// writePersonalAndHandoff 将当前轨迹写入个人库，并把提炼出的经验交给团队缓冲。
// Python: team_context_evolution_rail.py:314 _write_personal_and_handoff
func (r *TeamContextEvolutionRail) writePersonalAndHandoff(
	ctx context.Context,
	cbc *agentinterfaces.AgentCallbackContext,
	taskStatus string,
) {
	trajectory := r.extractTrajectory(cbc)
	if trajectory == "" {
		return
	}

	var personalResult *ceservice.SummarizeResult
	score := 0.0
	if taskStatus == "resolved" {
		score = 1.0
	}
	// 对齐 Python: is_correct=[True/False/None]；resolved/failed 用 []bool，
	// unknown 用 []any{nil} 保留空判定语义（不提前构造中间 any 变量）。
	extra := map[string]any{"score": []float64{score}}
	switch taskStatus {
	case "resolved":
		extra["is_correct"] = []bool{true}
	case "failed":
		extra["is_correct"] = []bool{false}
	default:
		extra["is_correct"] = []any{nil}
	}

	if r.personalService == nil {
		logger.Error(logComponent).
			Str("personal_ns", r.personalNS).
			Msg("TeamContextEvolutionRail: personal store write failed: personal service is nil")
	} else {
		result, err := r.personalService.Summarize(
			ctx,
			r.personalNS,
			"none",
			r.currentQuery,
			[]string{trajectory},
			extra,
		)
		if err != nil {
			logger.Error(logComponent).Err(err).
				Str("personal_ns", r.personalNS).
				Msg("TeamContextEvolutionRail: personal store write failed")
		} else {
			personalResult = result
			logger.Debug(logComponent).
				Str("personal_ns", r.personalNS).
				Msg("TeamContextEvolutionRail: personal store written")
		}
	}

	// task_status 不是 resolved/failed 时不交接经验
	if taskStatus != "resolved" && taskStatus != "failed" {
		logger.Debug(logComponent).
			Str("task_status", taskStatus).
			Msg("TeamContextEvolutionRail: insight hand-off skipped")
		return
	}

	if personalResult == nil || r.insightBuffer == nil {
		return
	}

	// 展开 Summarize 返回的 memory 对象并写入缓冲（RB 嵌套项展开为独立条目）
	added := 0
	appendInsight := func(content string, experience []string) {
		if content == "" && len(experience) > 0 {
			parts := make([]string, 0, len(experience))
			for _, e := range experience {
				if e != "" {
					parts = append(parts, e)
				}
			}
			content = strings.Join(parts, "; ")
		}
		if content != "" {
			r.insightBuffer.Add(TeamInsightEntry{
				Role:       r.agentRole,
				Query:      r.currentQuery,
				Content:    content,
				TaskStatus: taskStatus,
			})
			added++
		}
	}
	for _, entry := range personalResult.Memories {
		switch m := entry.(type) {
		case *ceschema.ReasoningBankMemory:
			if m == nil {
				continue
			}
			for _, item := range m.Memory {
				appendInsight(item.Content, nil)
			}
		case ceschema.ReasoningBankMemory:
			for _, item := range m.Memory {
				appendInsight(item.Content, nil)
			}
		default:
			fields := ceschema.MemoryFieldsFromEntry(entry)
			appendInsight(fields.Content, fields.Experience)
		}
	}

	if added > 0 {
		logger.Info(logComponent).
			Int("added", added).
			Str("personal_ns", r.personalNS).
			Str("task_status", taskStatus).
			Msg("TeamContextEvolutionRail: handed off insights to team buffer")
	}
}

// extractTrajectory 从 agent 的 context_engine 提取对话轨迹。
// 对齐旧 ContextEvolutionRail.extract_trajectory 的提取逻辑（Team rail 不嵌入它，偏差 D-24.4-5）。
func (r *TeamContextEvolutionRail) extractTrajectory(cbc *agentinterfaces.AgentCallbackContext) string {
	defer func() {
		if err := recover(); err != nil {
			logger.Warn(logComponent).Any("panic", err).Msg("TeamContextEvolutionRail: panic occurred while extracting trajectory")
		}
	}()

	deepAgent, ok := cbc.Agent().(hinterfaces.DeepAgentInterface)
	if !ok || deepAgent == nil {
		return ""
	}
	reactAgent := deepAgent.ReactAgent()
	if reactAgent == nil {
		return ""
	}
	ce := reactAgent.ContextEngine()
	if ce == nil {
		return ""
	}
	sess := cbc.Session()
	if sess == nil {
		return ""
	}
	sessionID := sess.GetSessionID()
	mc := ce.GetContext("default_context_id", sessionID)
	if mc == nil {
		return ""
	}
	messages, err := mc.GetMessages(0, true)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("TeamContextEvolutionRail: failed to get conversation messages")
		return ""
	}
	serviceMsgs := make([]ceservice.Message, 0, len(messages))
	for _, msg := range messages {
		serviceMsgs = append(serviceMsgs, ceservice.Message{
			Role:    roleTypeToString(msg.GetRole()),
			Content: msg.GetContent().Text(),
		})
	}
	return ceservice.FormatTrajectory(serviceMsgs)
}
