package evolution

import (
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	ceopt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/metis"
	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	contextevolveop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator/context_evolve_call"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MetisContextEvolveRailOptions Metis rail 构造参数。
// Python: metis_context_evolve_rail.py:31 MetisContextEvolveRail.__init__（kwargs 形态 → Go options struct）
type MetisContextEvolveRailOptions struct {
	// LLM Manager 与反射器使用的 Model 客户端
	LLM *llm.Model
	// Model 调用时使用的模型名
	Model string
	// TrajectorySpanProcessor 共享轨迹采集处理器（Go EvolutionRail 无参保留该字段用于对齐/未来接线）
	TrajectorySpanProcessor *trajectory.TrajectorySpanProcessor
	// UserID 必填记忆隔离作用域（非 session id）
	UserID string
	// Store 可选预配置记忆库；传入后 PersistDir 不生效
	Store *metis.MetisMemoryStore
	// PersistDir 可选快照目录；nil 使用默认 "./memories/metis"；内存模式请传 Store
	PersistDir *string
	// Threshold 成功任务数达到后触发 CodeTool 提炼（默认 3）
	Threshold int
	// ExecutorContext 提供给反射模型的额外执行环境说明
	ExecutorContext string
	// InjectMemories 是否注入检索内容（默认 true；nil 走默认）
	InjectMemories *bool
	// AutoEvolve 是否自动演进（默认 true；nil 走默认）
	AutoEvolve *bool
	// OutcomeResolver 任务结果归一化回调（nil 用 DefaultOutcomeResolver）
	OutcomeResolver OutcomeResolver
	// EvolutionTrigger 演化触发点（空值默认 AFTER_INVOKE）
	EvolutionTrigger EvolutionTriggerPoint
	// AsyncEvolution 是否后台演化（默认 true；nil 走默认）
	AsyncEvolution *bool
	// MaxConcurrentEvolution 并发演化上限（默认 1；<=0 走默认）
	MaxConcurrentEvolution int
	// Reflector Go 测试/复用注入的反射器（nil 用 LLM+Model 构造 MetisReflectorLLM）
	Reflector metis.PromptLLM
}

// MetisContextEvolveRail Metis 工作区任务记忆的在线读写驱动。
// Python: harness/rails/evolution/metis_context_evolve_rail.py:31
type MetisContextEvolveRail struct {
	*ContextEvolveRail
	// memoryStore Metis 记忆库引用（Store() 接口返回 ContractStore）
	memoryStore *metis.MetisMemoryStore
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// metisMemorySectionName Metis 注入 prompt section 名。
	// Python: metis_context_evolve_rail.py:27 _MEMORY_SECTION_NAME
	metisMemorySectionName = "metis_task_memory"
	// metisMemorySectionPriority 注入 section 优先级（紧随 86 的 evolution protocol）。
	// Python: metis_context_evolve_rail.py:28 _MEMORY_SECTION_PRIORITY = 87
	metisMemorySectionPriority = 87
	// defaultMetisPersistDir 默认快照目录。
	defaultMetisPersistDir = "./memories/metis"
	// defaultMetisThreshold 默认 CodeTool 提炼阈值。
	defaultMetisThreshold = 3
)

// ──────────────────────────── 导出函数 ────────────────────────────

// MetisBoolPtr 返回 bool 指针（供 Options 的可选布尔默认值使用）。
func MetisBoolPtr(v bool) *bool { return &v }

// NewMetisContextEvolveRail 装配 Metis 四件套并创建在线 rail。
// Python: MetisContextEvolveRail.__init__
func NewMetisContextEvolveRail(opts MetisContextEvolveRailOptions) (*MetisContextEvolveRail, error) {
	if opts.UserID == "" {
		return nil, exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg("MetisContextEvolveRail requires a non-empty user_id"),
		)
	}
	if opts.LLM == nil && opts.Reflector == nil {
		return nil, exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg("MetisContextEvolveRail requires llm or Reflector"),
		)
	}
	store := opts.Store
	if store == nil {
		dir := opts.PersistDir
		if dir == nil {
			d := defaultMetisPersistDir
			dir = &d
		}
		store = metis.NewMetisMemoryStore(metis.WithPersistDir(dir))
	}
	var reflector metis.PromptLLM
	if opts.Reflector != nil {
		reflector = opts.Reflector
	} else {
		reflector = metis.NewMetisReflectorLLM(opts.LLM, opts.Model)
	}
	threshold := opts.Threshold
	if threshold == 0 {
		threshold = defaultMetisThreshold
	}
	optimizerOpts := []ceopt.MetisOptimizerOption{
		ceopt.WithMetisOptimizerThreshold(threshold),
		ceopt.WithMetisOptimizerExecutorContext(opts.ExecutorContext),
	}
	if opts.Reflector != nil {
		optimizerOpts = append(optimizerOpts, ceopt.WithMetisOptimizerReflector(reflector))
	}
	optimizer, err := ceopt.NewMetisContextEvolveOptimizer(opts.LLM, opts.Model, optimizerOpts...)
	if err != nil {
		return nil, err
	}
	injectMemories := true
	if opts.InjectMemories != nil {
		injectMemories = *opts.InjectMemories
	}
	autoEvolve := true
	if opts.AutoEvolve != nil {
		autoEvolve = *opts.AutoEvolve
	}
	asyncEvolution := true
	if opts.AsyncEvolution != nil {
		asyncEvolution = *opts.AsyncEvolution
	}
	trigger := opts.EvolutionTrigger
	if trigger == "" {
		trigger = TriggerAfterInvoke
	}
	maxConcurrent := opts.MaxConcurrentEvolution
	if maxConcurrent <= 0 {
		maxConcurrent = 1
	}
	queryService := metis.NewMetisQueryService(store, reflector)
	operator := contextevolveop.NewMetisContextEvolveOperator(opts.UserID)
	var resolver OutcomeResolver
	if opts.OutcomeResolver != nil {
		resolver = opts.OutcomeResolver
	}
	baseRail, err := NewContextEvolveRail(
		queryService,
		store,
		optimizer,
		operator,
		opts.UserID,
		[]string{evoschema.TaskMemoryTarget},
		metisMemorySectionName,
		metisMemorySectionPriority,
		WithContextEvolveInjectContext(injectMemories),
		WithContextEvolveAutoEvolve(autoEvolve),
		WithContextEvolveOutcomeResolver(resolver),
		WithContextEvolveEvolutionTrigger(trigger),
		WithContextEvolveAsyncEvolution(asyncEvolution),
		WithContextEvolveMaxConcurrentEvolution(maxConcurrent),
		WithContextEvolveSignalContextBuilder(buildMetisSignalContext),
	)
	if err != nil {
		return nil, err
	}
	return &MetisContextEvolveRail{ContextEvolveRail: baseRail, memoryStore: store}, nil
}

// BuildSignalContext 将捕获的任务事实映射为 Metis 专属信号字段。
// Python: metis_context_evolve_rail.py:98 build_signal_context
func (r *MetisContextEvolveRail) BuildSignalContext(facts *ContextEvolveFacts) map[string]any {
	return buildMetisSignalContext(facts)
}

// MemoryStore 返回底层 Metis 记忆库引用。
func (r *MetisContextEvolveRail) MemoryStore() *metis.MetisMemoryStore {
	return r.memoryStore
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildMetisSignalContext 映射 facts → {query, outcome, selected_tip_ids}。
// Python: metis_context_evolve_rail.py:98 build_signal_context
func buildMetisSignalContext(facts *ContextEvolveFacts) map[string]any {
	query := ""
	outcome := "Unknown"
	selected := []string{}
	if facts != nil {
		query = facts.Query
		if facts.Outcome != "" {
			outcome = facts.Outcome
		}
		if raw, ok := facts.EvolutionContext["selected_tip_ids"]; ok && raw != nil {
			switch v := raw.(type) {
			case []string:
				selected = append([]string(nil), v...)
			case []any:
				for _, item := range v {
					if item != nil {
						selected = append(selected, anyToStr(item))
					}
				}
			}
		}
	}
	return map[string]any{
		"query":            query,
		"outcome":          outcome,
		"selected_tip_ids": selected,
	}
}
