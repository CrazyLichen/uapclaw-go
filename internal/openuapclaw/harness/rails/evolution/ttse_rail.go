package evolution

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	hprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts"
	hsections "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/sections"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TTSERuntimeConfig TTSE rail 运行时配置快照（ApplyRuntimeConfig 输入）。
// Python: 24.5b adapter 热更新直接写 TTSEConfig 属性；Go 以值类型传参保持并发安全。
type TTSERuntimeConfig struct {
	// StorePath 共享 FACT/TIP 经验库 JSON 路径
	StorePath string
	// EvolveEnabled 是否在每轮任务结束后诱导经验
	EvolveEnabled bool
	// InjectEnabled 是否注入目录指引并暴露 ttse_consult
	InjectEnabled bool
	// DreamEnabled 是否启用 Auto-dream
	DreamEnabled bool
	// DreamInterval 两次 dream 尝试间的非 follow-up 迭代数
	DreamInterval int
	// DreamMinHours 距上次成功 dream 的最小小时数
	DreamMinHours float64
	// DreamTTLDays 超过该天数未被注入的规则被 prune
	DreamTTLDays int
	// ConsultTopK consult 每轨 top_k
	ConsultTopK int
	// ConsultRetrieveMode 检索模式：hybrid|embed|bm25
	ConsultRetrieveMode string
	// ConsultRRFK RRF 融合常数
	ConsultRRFK int
	// InducePolicy 诱导/blame/synthesize/分类 LLM 调用策略
	InducePolicy llm_resilience.LLMInvokePolicy
}

// TTSERailOption TTSERail 构造选项。
type TTSERailOption func(*TTSERail)

// TTSERail 单 Agent TTSE（FACT/TIP 双轨自演进）rail。
// 嵌入 EvolutionRail 获得轨迹采集与触发机制；读路径在 before_model_call 注入
// 类目目录与 ttse_consult 工具，写路径在 after_invoke 触发诱导。
// Python: harness/rails/evolution/ttse_rail.py:145 TTSERail
type TTSERail struct {
	*EvolutionRail
	NoOpExtension

	// llm 诱导/blame/synthesize/分类 LLM 客户端
	llm *llm.Model
	// model 模型名
	model string
	// config TTSE 配置（与 store 共享指针）
	config *ttse.TTSEConfig
	// store 共享经验库
	store *ttse.TTSERecordStore
	// successDetector 成功判分器
	successDetector ttse.SuccessDetector
	// evolutionLock 跨会话演化锁（共享 store 锁）
	evolutionLock *sync.Mutex
	// capabilitySource 能力枚举源（nil 时 Init 退化为 tool-only 源）
	capabilitySource ttse.CapabilitySource
	// mu 保护 config/closing/catalogSessions/lastCapabilities/agent/consultTools
	mu sync.Mutex
	// consultMu 串行化 consult 工具注册/注销的状态判断与 AbilityManager 调用
	consultMu sync.Mutex
	// agent 宿主 BaseAgent
	agent agentinterfaces.BaseAgent
	// attachmentManager 会话级附件管理器（Init 时缓存）
	attachmentManager *hprompts.Manager
	// consultTools rail 持有的 consult 工具
	consultTools []tool.Tool
	// lastCapabilities 最近一次诱导使用的能力文本
	lastCapabilities string
	// closing 是否已停止接受新演化工作
	closing bool
	// catalogSessions 写过的 catalog 附件会话集合
	catalogSessions map[string]struct{}
	// batchBuffer 批诱导缓冲
	batchBuffer []ttseBatchEntry
	// closeWaiters Close 重复调用的等待监视器
	closeWaiters []*utils.BackgroundTask
	// dreamTask 在途 Auto-dream 后台任务
	dreamTask *utils.BackgroundTask
}

// ttseBatchEntry 批诱导缓冲条目（含 per-task blame 证据）。
type ttseBatchEntry struct {
	// item 批诱导输入条目
	item ttse.InduceBatchItem
	// evidenceText 单任务 blame 证据（有界）
	evidenceText string
}

// agentToolCapabilitySource 无 adapter 注入时的最小工具能力源。
type agentToolCapabilitySource struct {
	agent agentinterfaces.BaseAgent
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ttseCatalogSection TTSE 目录附件 section 名
	// Python: ttse_rail.py _TTSE_CATALOG_SECTION
	ttseCatalogSection = "ttse_catalog"
	// ttseCatalogPriority 目录附件渲染优先级
	// Python: ttse_rail.py _TTSE_CATALOG_PRIORITY
	ttseCatalogPriority = 200
	// ttsePromptPriority 指引节系统提示优先级
	// Python: ttse_rail.py _TTSE_PROMPT_PRIORITY
	ttsePromptPriority = 43
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ttseConsultRuleLineRe consult 工具返回的编号规则行正则。
// Python: ttse_rail.py _CONSULT_RULE_LINE
var ttseConsultRuleLineRe = regexp.MustCompile(`^\d+\.\s+(.+)$`)

// ──────────────────────────── 导出函数 ────────────────────────────

// WithTTSESuccessDetector 注入自定义成功判分器。
func WithTTSESuccessDetector(det ttse.SuccessDetector) TTSERailOption {
	return func(r *TTSERail) {
		if det != nil {
			r.successDetector = det
		}
	}
}

// WithTTSECapabilitySource 注入能力枚举源（由产品 adapter 包装真实 BaseAgent+SkillManager）。
func WithTTSECapabilitySource(src ttse.CapabilitySource) TTSERailOption {
	return func(r *TTSERail) {
		r.capabilitySource = src
	}
}

// NewTTSERail 构造 TTSERail。
// Python: ttse_rail.py:163 __init__
func NewTTSERail(llmModel *llm.Model, model string, cfg *ttse.TTSEConfig, opts ...TTSERailOption) *TTSERail {
	cfgCopy := ttse.NewTTSEConfig()
	if cfg != nil {
		copyCfg := *cfg
		cfgCopy = &copyCfg
	}
	store := ttse.SharedStore(cfgCopy)
	r := &TTSERail{
		llm:              llmModel,
		model:            model,
		config:           cfgCopy,
		store:            store,
		evolutionLock:    store.EvolutionLock(),
		capabilitySource: nil,
		catalogSessions:  map[string]struct{}{},
	}
	r.successDetector = ttse.NewSignalBasedSuccessDetector(llmModel, model, cfgCopy, nil, nil, "")
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	r.EvolutionRail = NewEvolutionRail(r, WithEvolutionTrigger(TriggerAfterInvoke), WithAsyncEvolution(true))
	return r
}

// Init 注册 consult 工具并注入 guidance 节。
// Python: ttse_rail.py:198-204 init
func (r *TTSERail) Init(ctx context.Context, agent agentinterfaces.BaseAgent) error {
	r.mu.Lock()
	r.agent = agent
	r.mu.Unlock()
	r.attachmentManager = hprompts.ManagerFor(agent)
	if r.capabilitySource == nil && agent != nil {
		r.capabilitySource = &agentToolCapabilitySource{agent: agent}
	}
	if agent != nil {
		r.syncConsultTool(agent)
		r.applyCatalogGuidance(r.builderForAgent(agent))
	}
	return nil
}

// Uninit 清理 consult 工具、guidance 节与引用。
// Python: ttse_rail.py:206-220 uninit
func (r *TTSERail) Uninit(agent agentinterfaces.BaseAgent) error {
	r.BeginClose()
	r.consultMu.Lock()
	if agent != nil {
		r.dropConsultToolLocked(agent)
		if builder := r.builderForAgent(agent); builder != nil {
			builder.RemoveSection(hsections.SectionTTSEFactsTips)
		}
	}
	r.mu.Lock()
	r.agent = nil
	r.attachmentManager = nil
	r.consultTools = nil
	r.mu.Unlock()
	r.consultMu.Unlock()
	r.clearScopeWindows()
	return nil
}

// GetCallbacks 基座五回调 + before_model_call 注入回调。
// Python: TTSERail 覆写 before_model_call 并注册。
func (r *TTSERail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.EvolutionRail.GetCallbacks()
	callbacks[agentinterfaces.CallbackBeforeModelCall] = func(ctx context.Context, railCtx any) error {
		cbc, _ := railCtx.(*agentinterfaces.AgentCallbackContext)
		return r.BeforeModelCall(ctx, cbc)
	}
	callbacks[agentinterfaces.CallbackAfterTaskIteration] = func(ctx context.Context, railCtx any) error {
		cbc, _ := railCtx.(*agentinterfaces.AgentCallbackContext)
		return r.OnAfterTaskIteration(ctx, cbc)
	}
	return callbacks
}

// BeforeModelCall 目录指引注入与 catalog 附件挂载。
// Python: ttse_rail.py:942-953 before_model_call
func (r *TTSERail) BeforeModelCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	_ = ctx
	if r.isClosing() {
		return nil
	}
	builder := r.builderFromContext(cbc)
	r.applyCatalogGuidance(builder)
	if !r.configSnapshot().InjectEnabled {
		return nil
	}
	r.attachDiskCatalog(cbc)
	return nil
}

// SyncInjectMode 按当前 inject_enabled 同步 consult 工具（不重挂载）。
// Python: ttse_rail.py:326-330 sync_inject_mode
func (r *TTSERail) SyncInjectMode() {
	r.mu.Lock()
	agent := r.agent
	r.mu.Unlock()
	if agent != nil {
		r.syncConsultTool(agent)
	}
}

// ApplyRuntimeConfig 热更新 store path/开关/配置，不重挂载。
// Python: ttse_rail.py:303-325 apply_runtime_config
func (r *TTSERail) ApplyRuntimeConfig(cfg TTSERuntimeConfig) {
	r.mu.Lock()
	// 构建并发布新的不可变配置快照，避免原地改写与 store/后台 goroutine 读共享。
	var next ttse.TTSEConfig
	if r.config != nil {
		next = *r.config
	} else {
		next = *ttse.NewTTSEConfig()
	}
	oldPath := next.StorePath
	if cfg.StorePath != "" {
		next.StorePath = cfg.StorePath
	}
	next.EvolveEnabled = cfg.EvolveEnabled
	next.InjectEnabled = cfg.InjectEnabled
	next.DreamEnabled = cfg.DreamEnabled
	if cfg.DreamInterval > 0 {
		next.DreamInterval = cfg.DreamInterval
	}
	// DreamMinHours 允许为 0（测试进程覆盖 dream 口径时无最小间隔）。
	next.DreamMinHours = cfg.DreamMinHours
	if cfg.DreamTTLDays > 0 {
		next.DreamTTLDays = cfg.DreamTTLDays
	}
	if cfg.ConsultTopK > 0 {
		next.ConsultTopK = cfg.ConsultTopK
	}
	if cfg.ConsultRetrieveMode != "" {
		next.ConsultRetrieveMode = string(ttse.NormalizeConsultRetrieveMode(cfg.ConsultRetrieveMode))
	}
	if cfg.ConsultRRFK > 0 {
		next.ConsultRRFK = cfg.ConsultRRFK
	}
	next.InduceLLMPolicy = cfg.InducePolicy
	r.config = &next
	agent := r.agent
	r.mu.Unlock()
	if r.store != nil {
		r.store.SetConfig(next)
	}
	if oldPath != cfg.StorePath && cfg.StorePath != "" && r.store != nil {
		r.store.Reload()
	}
	r.SyncInjectMode()
	if agent != nil {
		r.applyCatalogGuidance(r.builderForAgent(agent))
	}
}

// AttachEmbedding 绑定或热更新 TTSE 库的 embedding provider，并同步配置快照。
// Python: interface_deep.py:10452-10476 attach_embedding / cfg.embedding
func (r *TTSERail) AttachEmbedding(provider ttse.EmbeddingProvider) {
	if provider == nil {
		return
	}
	r.mu.Lock()
	if r.config != nil {
		next := *r.config
		next.Embedding = provider
		r.config = &next
	}
	store := r.store
	r.mu.Unlock()
	if store != nil {
		store.AttachEmbedding(provider)
	}
}

// UpdateLLM 热更新诱导与判分 LLM 客户端。
// Python: ttse_rail.py:279-288 update_llm
func (r *TTSERail) UpdateLLM(llmModel *llm.Model, model string) {
	r.mu.Lock()
	r.llm = llmModel
	r.model = model
	det := r.successDetector
	r.mu.Unlock()
	if updater, ok := det.(interface {
		UpdateLLM(*llm.Model, string)
	}); ok {
		updater.UpdateLLM(llmModel, model)
	}
}

// BeginClose 停止接收新的诱导与调度工作（不丢弃在飞任务）。
// Python: ttse_rail.py:229-231 begin_close
func (r *TTSERail) BeginClose() {
	r.mu.Lock()
	r.closing = true
	r.mu.Unlock()
	r.pruneDoneBackgroundTasks()
}

// Closing 返回是否已进入关闭状态。
// Python: ttse_rail.py:224 closing property
func (r *TTSERail) Closing() bool { return r.isClosing() }

// ClearCatalog 清理本 rail 写过的动态 catalog 附件（sessionID 为 nil 清全部）。
// Python: ttse_rail.py:233-242 clear_catalog
func (r *TTSERail) ClearCatalog(ctx context.Context, sessionID *string) error {
	_ = ctx
	r.mu.Lock()
	var sessions []string
	if sessionID != nil {
		sessions = []string{*sessionID}
	} else {
		for sid := range r.catalogSessions {
			sessions = append(sessions, sid)
		}
	}
	manager := r.attachmentManager
	if manager == nil && r.agent != nil {
		manager = hprompts.ManagerFor(r.agent)
	}
	r.mu.Unlock()
	if manager != nil {
		for _, sid := range sessions {
			if _, err := manager.BindContextForSession(sid).ClearSection(ttseCatalogSection); err != nil {
				logger.Warn(logComponent).Err(err).Str("session_id", sid).Msg("[TTSERail] clear catalog attachment failed")
			}
		}
	}
	r.mu.Lock()
	for _, sid := range sessions {
		delete(r.catalogSessions, sid)
	}
	r.mu.Unlock()
	return nil
}

// Close 停止新工作并等待后台演化任务，超时返回 closing_timeout。
// Python: ttse_rail.py:244-277 aclose
func (r *TTSERail) Close(ctx context.Context, timeout, grace time.Duration) error {
	if timeout < 0 || grace < 0 {
		return fmt.Errorf("TTSE close timeouts must be non-negative")
	}
	r.BeginClose()
	pending := r.waitBackgroundTasks(ctx, timeout)
	if len(pending) > 0 && grace > 0 {
		pending = r.waitBackgroundTasksSpecific(ctx, pending, grace)
	}
	if len(pending) > 0 {
		return fmt.Errorf("TTSE closing_timeout: background work has not stopped")
	}
	r.clearScopeWindows()
	return r.ClearCatalog(ctx, nil)
}

// DrainBackgroundTasks 等待后台任务，超时后强制停止（不设置 closing）。
// Python: interface_deep.py:234-276 _drain_ttse_rail_background_tasks
// 逐任务以完整 timeout 预算等待（asyncio.wait_for 每个任务独立计时），超时后
// 取消该任务并继续处理其余任务。
func (r *TTSERail) DrainBackgroundTasks(ctx context.Context, timeout time.Duration) error {
	if timeout < 0 {
		timeout = 0
	}
	tasks := r.backgroundTasksSnapshot()
	if len(tasks) == 0 {
		return nil
	}
	cancelled := make([]string, 0)
	for _, task := range tasks {
		if task == nil {
			continue
		}
		if pending := r.waitBackgroundTasksSpecific(ctx, []*utils.BackgroundTask{task}, timeout); len(pending) == 0 {
			continue
		}
		logger.Warn(logComponent).
			Str("task", task.Name()).
			Dur("timeout", timeout).
			Msg("[TTSERail] background task still running after wait; cancelling")
		task.Cancel()
		cancelled = append(cancelled, task.Name())
	}
	if len(cancelled) > 0 {
		return fmt.Errorf("TTSE background task still running after %s: %s", timeout, strings.Join(cancelled, ", "))
	}
	return nil
}

// EvolveEnabled 返回演化开关（诊断触发配置读面）。
func (r *TTSERail) EvolveEnabled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.config.EvolveEnabled
}

// SuccessThreshold 返回成功判定阈值（诊断触发配置读面）。
func (r *TTSERail) SuccessThreshold() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.config.SuccessThreshold
}

// LastCapabilities 返回最近一次诱导使用的能力文本。
func (r *TTSERail) LastCapabilities() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastCapabilities
}

// Config 返回当前配置快照副本。
func (r *TTSERail) Config() ttse.TTSEConfig {
	return r.configSnapshot()
}

// OnBeforeInvoke 每轮 invoke 起始清空当前 scope 窗口。
// Python: ttse_rail.py:300-303 _on_before_invoke
func (r *TTSERail) OnBeforeInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	_ = ctx
	_ = cbc
	r.resetCurrentScope()
	return nil
}

// AllowEvolutionTrigger 每轮 invoke 均允许诱导（跳过 heartbeat/cron 后台运行）。
// Python: ttse_rail.py:400-411 _allow_evolution_trigger
func (r *TTSERail) AllowEvolutionTrigger(_ EvolutionTriggerPoint, cbc *agentinterfaces.AgentCallbackContext) bool {
	if r.isClosing() || !r.configSnapshot().EvolveEnabled {
		return false
	}
	if cbc != nil && isTTSEBackgroundRun(cbc) {
		return false
	}
	return true
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// configSnapshot 浅拷贝配置（r.mu 保护）。
func (r *TTSERail) configSnapshot() ttse.TTSEConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.config == nil {
		return *ttse.NewTTSEConfig()
	}
	return *r.config
}

// isClosing 返回 rail 是否已进入关闭状态（r.mu 保护）。
func (r *TTSERail) isClosing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closing
}

// builderForAgent 取 agent 的系统提示构建器。
func (r *TTSERail) builderForAgent(agent agentinterfaces.BaseAgent) saprompt.SystemPromptBuilderInterface {
	if agent == nil {
		return nil
	}
	return agent.SystemPromptBuilder()
}

// builderFromContext 按 Python 顺序取 builder：inputs.system_prompt_builder → agent。
// Go ModelCallInputs 无 prompt builder 字段，恒走 agent 分支。
func (r *TTSERail) builderFromContext(cbc *agentinterfaces.AgentCallbackContext) saprompt.SystemPromptBuilderInterface {
	if cbc != nil && cbc.Agent() != nil {
		if b := cbc.Agent().SystemPromptBuilder(); b != nil {
			return b
		}
	}
	r.mu.Lock()
	agent := r.agent
	r.mu.Unlock()
	return r.builderForAgent(agent)
}

// catalogGuidanceSection 构造 TTSE 指引节（priority 43，cn/en）。
// Python: ttse_rail.py:955-962 _catalog_guidance_section
func (r *TTSERail) catalogGuidanceSection() saprompt.PromptSection {
	return saprompt.NewPromptSection(hsections.SectionTTSEFactsTips, map[string]string{
		"cn": ttse.DiskCatalogGuidanceCN,
		"en": ttse.DiskCatalogGuidanceEN,
	}, ttsePromptPriority)
}

// applyCatalogGuidance 按 inject_enabled 增删 guidance 节。
// Python: ttse_rail.py:964-974 _apply_catalog_guidance
func (r *TTSERail) applyCatalogGuidance(builder saprompt.SystemPromptBuilderInterface) {
	if builder == nil {
		return
	}
	if !r.configSnapshot().InjectEnabled {
		builder.RemoveSection(hsections.SectionTTSEFactsTips)
		return
	}
	builder.AddSection(r.catalogGuidanceSection())
}

// attachDiskCatalog 写只含类目计数的 HISTORY 附件（section=ttse_catalog）。
// Python: ttse_rail.py:976-1000 _attach_disk_catalog
func (r *TTSERail) attachDiskCatalog(cbc *agentinterfaces.AgentCallbackContext) {
	if cbc == nil {
		return
	}
	manager := (*hprompts.Manager)(nil)
	if cbc.Agent() != nil {
		if m := hprompts.ManagerFor(cbc.Agent()); m != nil {
			manager = m
		}
	}
	if manager == nil {
		r.mu.Lock()
		manager = r.attachmentManager
		r.mu.Unlock()
	}
	if manager == nil {
		logger.Warn(logComponent).Msg("[TTSERail] skip catalog attachment: no prompt_attachment_manager")
		return
	}
	writer := manager.BindContext(cbc)
	sessionID := writer.SessionID()
	if sessionID == "" {
		logger.Warn(logComponent).Msg("[TTSERail] skip catalog attachment: no session_id")
		return
	}
	counts := r.store.CatalogCounts()
	content := ttse.RenderCatalogMarkdown(counts, nil)
	if _, err := writer.AddSection(ttseCatalogSection, content, hprompts.AttachmentText, "ttse_rail",
		hprompts.WithAttachmentPriority(ttseCatalogPriority),
		hprompts.WithAttachmentContentKind("text/markdown")); err != nil {
		logger.Warn(logComponent).Err(err).Str("session_id", sessionID).Msg("[TTSERail] skip catalog attachment")
		return
	}
	r.mu.Lock()
	r.catalogSessions[sessionID] = struct{}{}
	r.mu.Unlock()
	live := map[string]int{}
	for k, v := range counts {
		if v > 0 {
			live[k] = v
		}
	}
	logger.Info(logComponent).
		Str("session_id", sessionID).
		Any("counts", live).
		Msg("[TTSERail] trailed catalog attachment")
}

// syncConsultTool 按 inject_enabled 注册/注销 consult 工具。
// Python: ttse_rail.py:319-346 _sync_consult_tool / _drop_consult_tool
func (r *TTSERail) syncConsultTool(agent agentinterfaces.BaseAgent) {
	r.consultMu.Lock()
	defer r.consultMu.Unlock()
	cfg := r.configSnapshot()
	r.mu.Lock()
	have := len(r.consultTools) > 0
	r.mu.Unlock()
	want := cfg.InjectEnabled
	if agent == nil {
		return
	}
	abilityManager := agent.AbilityManager()
	if abilityManager == nil {
		return
	}
	if want && !have {
		tools := ttse.CreateTTSEConsultTools(r.store, ttse.ConsultToolOptions{
			MaxChars:    cfg.ConsultMaxChars,
			MaxRules:    cfg.ConsultMaxRules,
			DefaultTopK: cfg.ConsultTopK,
			RRFK:        cfg.ConsultRRFK,
		})
		for _, t := range tools {
			if t == nil {
				continue
			}
			abilityManager.AddAbility(t.Card(), t)
		}
		r.mu.Lock()
		r.consultTools = tools
		r.mu.Unlock()
		logger.Info(logComponent).Str("tool", ttse.TTSEConsultToolName).Msg("[TTSERail] registered ttse_consult")
	} else if have && !want {
		r.dropConsultToolLocked(agent)
	}
}

// dropConsultTool 注销 consult 工具并清空缓存。
// Python: ttse_rail.py:348-353 _drop_consult_tool
func (r *TTSERail) dropConsultTool(agent agentinterfaces.BaseAgent) {
	r.consultMu.Lock()
	defer r.consultMu.Unlock()
	r.dropConsultToolLocked(agent)
}

// dropConsultToolLocked 在已持有 consultMu 时注销 consult 工具并清空缓存。
func (r *TTSERail) dropConsultToolLocked(agent agentinterfaces.BaseAgent) {
	r.mu.Lock()
	have := len(r.consultTools) > 0
	r.consultTools = nil
	r.mu.Unlock()
	if !have || agent == nil {
		return
	}
	if abilityManager := agent.AbilityManager(); abilityManager != nil {
		abilityManager.RemoveAbility(ttse.TTSEConsultToolName)
	}
	logger.Info(logComponent).Str("tool", ttse.TTSEConsultToolName).Msg("[TTSERail] unregistered ttse_consult")
}

// waitBackgroundTasks 等待 base bgTasks 快照至 timeout，返回仍未完成的任务。
func (r *TTSERail) waitBackgroundTasks(ctx context.Context, timeout time.Duration) []*utils.BackgroundTask {
	tasks := r.backgroundTasksSnapshot()
	if len(tasks) == 0 {
		return nil
	}
	return r.waitBackgroundTasksSpecific(ctx, tasks, timeout)
}

// backgroundTasksSnapshot 拷贝当前仍未完成的后台任务列表，并顺带移除已完成的任务。
func (r *TTSERail) backgroundTasksSnapshot() []*utils.BackgroundTask {
	r.EvolutionRail.bgTasksMu.Lock()
	defer r.EvolutionRail.bgTasksMu.Unlock()
	out := make([]*utils.BackgroundTask, 0, len(r.EvolutionRail.bgTasks))
	for task := range r.EvolutionRail.bgTasks {
		if task == nil {
			continue
		}
		select {
		case <-task.Done():
			delete(r.EvolutionRail.bgTasks, task)
		default:
			out = append(out, task)
		}
	}
	return out
}

// waitBackgroundTasksSpecific 在超时或 ctx 取消前等待给定后台任务完成，返回仍未完成的任务列表。
// 对齐 Python TTSERail.aclose 的 asyncio.wait(tasks, timeout=...)：所有任务共享同一
// 总时间预算，deadline 按剩余时间逐任务递减（避免已触发 timer 的 <-timer.C 再次阻塞或
// 重复消费已耗尽通道）。
func (r *TTSERail) waitBackgroundTasksSpecific(ctx context.Context, tasks []*utils.BackgroundTask, timeout time.Duration) []*utils.BackgroundTask {
	if len(tasks) == 0 {
		return nil
	}
	if timeout < 0 {
		timeout = 0
	}
	deadline := time.Now().Add(timeout)
	pending := make([]*utils.BackgroundTask, 0)
	for _, task := range tasks {
		if task == nil || backgroundTaskCompleted(task) {
			continue
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || ctx.Err() != nil {
			pending = append(pending, task)
			continue
		}
		timer := time.NewTimer(remaining)
		select {
		case <-task.Done():
			timer.Stop()
		case <-timer.C:
			if !backgroundTaskCompleted(task) {
				pending = append(pending, task)
			}
		case <-ctx.Done():
			timer.Stop()
			if !backgroundTaskCompleted(task) {
				pending = append(pending, task)
			}
		}
	}
	return pending
}

// backgroundTaskCompleted 非阻塞判断后台任务是否已完成。
func backgroundTaskCompleted(task *utils.BackgroundTask) bool {
	if task == nil {
		return true
	}
	select {
	case <-task.Done():
		return true
	default:
		return false
	}
}

// isTTSEBackgroundRun 判断 heartbeat/cron 后台运行。
// Python: ttse_rail.py:413-438 _is_background_run
func isTTSEBackgroundRun(cbc *agentinterfaces.AgentCallbackContext) bool {
	if cbc == nil {
		return false
	}
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok && inputs != nil {
		if inputs.IsHeartbeat() || inputs.IsCron() {
			return true
		}
		if inputs.Extra != nil {
			if kind, ok := inputs.Extra["run_kind"].(string); ok {
				if strings.EqualFold(kind, "heartbeat") || strings.EqualFold(kind, "cron") {
					return true
				}
			}
		}
		if isHeartbeatOrCronConversation(inputs.ConversationID) {
			return true
		}
	}
	if extra := cbc.Extra(); extra != nil {
		if kind, ok := extra["run_kind"].(string); ok {
			if strings.EqualFold(kind, "heartbeat") || strings.EqualFold(kind, "cron") {
				return true
			}
		}
	}
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok && inputs != nil {
		if isHeartbeatOrCronConversation(inputs.ConversationID) {
			return true
		}
	}
	return false
}

// isHeartbeatOrCronConversation 判断会话 ID 是否属于心跳或定时任务触发的后台运行。
func isHeartbeatOrCronConversation(conversationID string) bool {
	cid := strings.TrimSpace(conversationID)
	if cid == "" {
		return false
	}
	return cid == "heartbeat" || cid == "cron" ||
		strings.HasPrefix(cid, "heartbeat_") || strings.HasPrefix(cid, "cron_") ||
		strings.HasPrefix(cid, "heartbeat:") || strings.HasPrefix(cid, "cron:")
}

// ToolInfos 实现 CapabilitySource：从 BaseAgent.AbilityManager 枚举工具。
func (s *agentToolCapabilitySource) ToolInfos(ctx context.Context) ([]ttse.CapabilityInfo, error) {
	if s == nil || s.agent == nil {
		return nil, nil
	}
	am := s.agent.AbilityManager()
	if am == nil {
		return nil, nil
	}
	infos, err := am.ListToolInfo(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := make([]ttse.CapabilityInfo, 0, len(infos))
	for _, info := range infos {
		if info == nil {
			continue
		}
		out = append(out, ttse.CapabilityInfo{
			Name:        info.GetName(),
			Description: info.GetDescription(),
		})
	}
	return out, nil
}

// Skills 最简源不含技能枚举（产品 adapter 注入完整源）。
func (s *agentToolCapabilitySource) Skills(context.Context) ([]ttse.CapabilityInfo, error) {
	return nil, nil
}

// 编译期校验：TTSERail 实现 EvolutionExtension。
var _ EvolutionExtension = (*TTSERail)(nil)

// SnapshotForEvolution 捕获本轮事件窗口消息、能力、query 与工具调用数。
// Python: ttse_rail.py:332-438 _prepare_evolution_input / _snapshot_from_prepared
func (r *TTSERail) SnapshotForEvolution(ctx context.Context, traj *trajectory.Trajectory, cbc *agentinterfaces.AgentCallbackContext) *EvolutionSnapshot {
	if !r.configSnapshot().EvolveEnabled {
		return nil
	}
	messages := []map[string]any{}
	if traj != nil {
		projected, err := trajectory.TrajectoryToMessages(traj, trajectory.DefaultEvolutionMessageFields, true)
		if err != nil {
			logger.Warn(logComponent).Err(err).Msg("[TTSERail] trajectory_to_messages failed")
		} else if len(projected) > 0 {
			messages = deepCopyMessages(projected)
		}
	}
	capabilities := r.safeRenderCapabilities(ctx)
	taskQuery := r.extractQuery(cbc)
	prepared := &TTSEPreparedInput{
		Trajectory:      traj,
		Messages:        deepCopyMessages(messages),
		Capabilities:    capabilities,
		TaskQuery:       taskQuery,
		InvokeToolCalls: ttse.CountToolCalls(messages),
		TaskID:          r.inputsTaskID(cbc),
		DimScores:       r.inputsDimScores(cbc),
		Score:           r.inputsExplicitScore(cbc),
	}
	return &EvolutionSnapshot{
		Trajectory: traj,
		Messages:   deepCopyMessages(messages),
		TTSE:       prepared,
	}
}

// RunEvolution 执行一次 TTSE 诱导（后台任务入口）。
// Python: ttse_rail.py:440-475 run_evolution
func (r *TTSERail) RunEvolution(ctx context.Context, traj *trajectory.Trajectory, snapshot *EvolutionSnapshot) error {
	if !r.configSnapshot().EvolveEnabled {
		logger.Debug(logComponent).Msg("[TTSERail] run_evolution skipped: evolve_enabled=False")
		return nil
	}
	if traj == nil {
		logger.Debug(logComponent).Msg("[TTSERail] run_evolution skipped: trajectory is None")
		return nil
	}
	logger.Info(logComponent).Msg("[TTSERail] run_evolution started")
	var prepared *TTSEPreparedInput
	if snapshot != nil {
		prepared = snapshot.TTSE
	}
	if prepared == nil {
		messages := []map[string]any{}
		if snapshot != nil {
			messages = deepCopyMessages(snapshot.Messages)
		} else {
			if projected, err := trajectory.TrajectoryToMessages(traj, trajectory.DefaultEvolutionMessageFields, true); err == nil {
				messages = deepCopyMessages(projected)
			}
		}
		prepared = &TTSEPreparedInput{Trajectory: traj, Messages: messages, InvokeToolCalls: ttse.CountToolCalls(messages)}
	}
	if err := r.runTTSEInductionWithCtx(ctx, traj, prepared); err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] induction failed")
		return nil
	}
	return nil
}

// RunTTSEInduction 供诊断触发使用的上下文归纳入口（snapshot map 形态）。
// Python: ttse_rail.py:478-604 _run_ttse_induction（诊断经 rail._run_ttse_induction 反射调用）
func (r *TTSERail) RunTTSEInduction(ctx context.Context, snapshot map[string]any) error {
	prepared := &TTSEPreparedInput{}
	messages := []map[string]any{}
	if raw, ok := snapshot["messages"]; ok {
		messages = messageMapsFromAny(raw)
	}
	prepared.Messages = deepCopyMessages(messages)
	prepared.InvokeToolCalls = ttse.CountToolCalls(messages)
	if raw, ok := snapshot["ttse_task_query"]; ok {
		prepared.TaskQuery = anyToString(raw)
	}
	if raw, ok := snapshot["task_id"]; ok {
		prepared.TaskID = anyToString(raw)
	}
	if raw, ok := snapshot["ttse_capabilities"]; ok {
		prepared.Capabilities = anyToString(raw)
	} else {
		prepared.Capabilities = ttse.RenderCapabilities(ctx, nil)
	}
	if raw, ok := snapshot["ttse_score"]; ok {
		if score, okScore := toFloatPtr(raw); okScore {
			prepared.Score = score
		}
	}
	if raw, ok := snapshot["ttse_dim_scores"]; ok {
		if dims, okDims := raw.(map[string]any); okDims {
			prepared.DimScores = dims
		}
	}
	return r.runTTSEInductionWithCtx(ctx, nil, prepared)
}

// OnAfterInvoke 可选轨迹快照导出（bench post-score 用，默认关）。
// Python: ttse_rail.py:1040-1074 _on_after_invoke / _export_trajectory_for_bench
func (r *TTSERail) OnAfterInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	cfg := r.configSnapshot()
	if !cfg.TrajectoryExportEnabled {
		return nil
	}
	r.exportTrajectoryForBench(ctx, cbc)
	return nil
}

// Flush 强制冲刷批缓冲（任务组边界/关闭前调用）。
// Python: ttse_rail.py:808-823 flush
func (r *TTSERail) Flush(ctx context.Context) error {
	r.evolutionLock.Lock()
	defer r.evolutionLock.Unlock()
	r.store.ReloadIfDiskNewer()
	if len(r.batchBuffer) == 0 {
		return nil
	}
	capabilities := r.LastCapabilities()
	if capabilities == "" {
		capabilities = ttse.RenderCapabilities(ctx, nil)
	}
	return r.flushBatchLocked(ctx, capabilities)
}

// OnAfterModelCall/OnAfterToolCall/OnAfterEvolutionTriggered/...
// 未覆写的 EvolutionExtension 方法由内嵌 NoOpExtension 提供。

// ──────────────────────────── 写路径非导出实现 ────────────────────────────

// runTTSEInductionWithCtx 执行一轮 TTSE 诱导：成功检测 → 失败时先追责淘汰 → 归纳新规则或按批缓冲。
// Python: ttse_rail.py:475-602 _run_ttse_induction
func (r *TTSERail) runTTSEInductionWithCtx(ctx context.Context, traj *trajectory.Trajectory, prepared *TTSEPreparedInput) error {
	if prepared == nil {
		return nil
	}
	messages := deepCopyMessages(prepared.Messages)
	capabilities := prepared.Capabilities
	r.setLastCapabilities(capabilities)

	taskQuery := prepared.TaskQuery
	if taskQuery == "" {
		taskQuery = lastUserText(messages)
	}
	llmModel, model, cfg := r.llmSnapshot()
	evidence := ttse.BuildInduceEvidence(messages, taskQuery, prepared.DimScores, prepared.Score, cfg.TrajCharBudget, "en")
	if evidence.IsEmpty() {
		logger.Debug(logComponent).Msg("[TTSERail] induction skipped: empty conversation/tool evidence")
		return nil
	}
	logger.Info(logComponent).
		Str("query", truncateRunesText(taskQuery, 80)).
		Int("batch_size", cfg.BatchSize).
		Bool("has_capabilities", capabilities != "").
		Msg("[TTSERail] starting induction")

	snapshotForDetector := map[string]any{
		"ttse_capabilities":      capabilities,
		"ttse_task_query":        taskQuery,
		"ttse_invoke_tool_calls": prepared.InvokeToolCalls,
	}
	if prepared.Score != nil {
		snapshotForDetector["ttse_score"] = *prepared.Score
	}
	if prepared.DimScores != nil {
		snapshotForDetector["ttse_dim_scores"] = prepared.DimScores
	}
	detectCtx := &ttse.SuccessDetectContext{ExplicitScore: prepared.Score, Query: taskQuery}
	result, err := r.successDetector.Detect(ctx, traj, messages, snapshotForDetector, detectCtx)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] success detector failed")
		return err
	}
	logger.Info(logComponent).
		Str("outcome", result.Outcome).
		Str("reason", result.Reason).
		Float64("score", result.Score).
		Msg("[TTSERail] success detect")
	if result.Outcome == "skip" {
		logger.Info(logComponent).Str("reason", result.Reason).Msg("[TTSERail] induction skipped: detect outcome=skip")
		return nil
	}
	evidenceText := evidence.EvidenceText
	r.evolutionLock.Lock()
	defer r.evolutionLock.Unlock()
	r.store.ReloadIfDiskNewer()
	if cfg.BatchSize <= 1 {
		if result.Outcome == "fail" {
			if err := r.blameAndResolve(ctx, taskQuery, evidenceText, capabilities, messages); err != nil {
				return err
			}
		}
		logger.Info(logComponent).
			Str("outcome", result.Outcome).
			Str("query", truncateRunesText(taskQuery, 80)).
			Msg("[TTSERail] induce() start")
		facts, tips, err := ttse.Induce(ctx, llmModel, model, cfg.InduceLLMPolicy,
			taskQuery, evidence.ConversationSnippet, evidence.ToolCallChain, capabilities,
			r.store.FactsTexts(), r.store.TipsTexts(), result.Outcome, evidence.GraderNote)
		if err != nil {
			return err
		}
		logger.Info(logComponent).
			Str("outcome", result.Outcome).
			Int("facts", len(facts)).
			Int("tips", len(tips)).
			Msg("[TTSERail] induce() done")
		added := r.addRules(ctx, facts, tips)
		if added > 0 {
			logger.Info(logComponent).
				Int("added", added).
				Str("outcome", result.Outcome).
				Any("stats", r.store.Stats()).
				Msg("[TTSERail] induced new rule(s)")
		}
		r.maybeProjectCatalog()
		return nil
	}
	bufferedEvidence := evidenceText
	if cfg.BatchTrajBudget > 0 {
		bufferedEvidence = truncateRunesText(bufferedEvidence, cfg.BatchTrajBudget)
	}
	r.batchBuffer = append(r.batchBuffer, ttseBatchEntry{
		item: ttse.InduceBatchItem{
			TaskID:              prepared.TaskID,
			TaskPrompt:          taskQuery,
			ConversationSnippet: evidence.ConversationSnippet,
			ToolCallChain:       evidence.ToolCallChain,
			GraderNote:          evidence.GraderNote,
			Outcome:             result.Outcome,
		},
		evidenceText: bufferedEvidence,
	})
	if result.Outcome == "fail" {
		if err := r.blameAndRetire(ctx, taskQuery, bufferedEvidence, messages); err != nil {
			return err
		}
	}
	if len(r.batchBuffer) >= cfg.BatchSize {
		return r.flushBatchLocked(ctx, capabilities)
	}
	return nil
}

// blameAndRetire 失败路径第一步：从本轮实际查询过的规则中找出致错规则并淘汰（不做合成）。
// Python: ttse_rail.py:604-647 _blame_and_retire
func (r *TTSERail) blameAndRetire(ctx context.Context, taskQuery, evidenceText string, messages []map[string]any) error {
	flat := r.store.SnapshotFlat()
	if len(flat) == 0 {
		logger.Info(logComponent).Msg("[TTSERail] blame skipped: bank is empty")
		return nil
	}
	flat = consultedRules(messages, flat)
	if len(flat) == 0 {
		logger.Info(logComponent).Msg("[TTSERail] blame skipped: this task consulted no bank rules")
		return nil
	}
	logger.Info(logComponent).Int("count", len(flat)).Msg("[TTSERail] blaming consulted rule(s)")
	numbered := ttse.RulesNumbered(flat)
	llmModel, model, cfg := r.llmSnapshot()
	idx, reason, err := ttse.Blame(ctx, llmModel, model, cfg.InduceLLMPolicy, taskQuery, evidenceText, numbered, len(flat))
	if err != nil {
		return err
	}
	if idx != nil && *idx >= 1 && *idx <= len(flat) {
		entry := flat[*idx-1]
		removed := r.store.Retire(entry.Text, entry.RType, reason, "", true)
		if removed > 0 {
			logger.Info(logComponent).
				Str("rtype", entry.RType).
				Int("idx", *idx).
				Str("reason", truncateRunesText(reason, 60)).
				Str("text", truncateRunesText(entry.Text, 60)).
				Msg("[TTSERail] retired")
		}
		r.maybeProjectCatalog()
	}
	return nil
}

// blameAndResolve 失败路径组合：先追责淘汰，再根据已淘汰规则合成一条修正建议。
// Python: ttse_rail.py:673-683 _blame_and_resolve
func (r *TTSERail) blameAndResolve(ctx context.Context, taskQuery, evidenceText, capabilities string, messages []map[string]any) error {
	logger.Info(logComponent).Str("query", truncateRunesText(taskQuery, 80)).Msg("[TTSERail] starting blame and resolve")
	if err := r.blameAndRetire(ctx, taskQuery, evidenceText, messages); err != nil {
		return err
	}
	return r.synthesizeResolving(ctx, capabilities)
}

// synthesizeResolving 失败路径第二步：当已淘汰规则不少于两条时，向模型请求一条新的解决建议。
// Python: ttse_rail.py:649-671 _synthesize_resolving
func (r *TTSERail) synthesizeResolving(ctx context.Context, capabilities string) error {
	retired := r.store.RetiredRecords()
	entries := make([]ttse.RuleEntry, 0, len(retired))
	for _, rec := range retired {
		text := anyToString(rec["text"])
		rtype := anyToString(rec["rtype"])
		if text != "" && (rtype == "fact" || rtype == "tip") {
			entries = append(entries, ttse.RuleEntry{Text: text, RType: rtype})
		}
	}
	if len(entries) < 2 {
		return nil
	}
	llmModel, model, cfg := r.llmSnapshot()
	newTip, err := ttse.Synthesize(ctx, llmModel, model, cfg.InduceLLMPolicy, ttse.RulesNumbered(entries), capabilities)
	if err != nil {
		return err
	}
	if newTip != "" && !r.llmSameRule(ctx, newTip, "tip") && r.store.AddTip(newTip) {
		logger.Info(logComponent).Str("tip", truncateRunesText(newTip, 80)).Msg("[TTSERail] synthesized resolving TIP")
		r.classifyAddedRules(ctx, []ttse.RuleEntry{{Text: newTip, RType: "tip"}})
	}
	return nil
}

// llmSameRule 用模型判断新规则与库内既有规则措辞是否重复，重复则给既有规则计数加一。
// Python: ttse_rail.py:685-723 _llm_same_rule
func (r *TTSERail) llmSameRule(ctx context.Context, text, rtype string) bool {
	var records []map[string]any
	if rtype == "fact" {
		records = r.store.FactsRecords()
	} else {
		records = r.store.TipsRecords()
	}
	if len(records) == 0 {
		return false
	}
	target := ttse.NormalizeRuleText(text)
	for _, rec := range records {
		if ttse.NormalizeRuleText(anyToString(rec["text"])) == target {
			return false
		}
	}
	shown := records
	if len(shown) > 40 {
		shown = shown[:40]
	}
	existing := make([]string, 0, len(shown))
	for _, rec := range shown {
		existing = append(existing, anyToString(rec["text"]))
	}
	llmModel, model, cfg := r.llmSnapshot()
	idx, err := ttse.MatchDuplicateRule(ctx, llmModel, model, cfg.InduceLLMPolicy, rtype, existing, text)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] dedup judge failed")
		return false
	}
	if idx == nil || *idx < 0 || *idx >= len(shown) {
		return false
	}
	kept := anyToString(shown[*idx]["text"])
	count := r.store.BumpCount(rtype, kept)
	if count == 0 {
		return false
	}
	logger.Info(logComponent).
		Str("rtype", rtype).
		Int("count", count).
		Str("kept", truncateRunesText(kept, 80)).
		Str("new", truncateRunesText(text, 80)).
		Msg("[TTSERail] merged via dedup judge")
	return true
}

// addRules 把归纳出的事实与建议去重写入规则库，返回实际新增条数。
// Python: ttse_rail.py:725-742 _add_rules
func (r *TTSERail) addRules(ctx context.Context, facts, tips []string) int {
	addedItems := make([]ttse.RuleEntry, 0, len(facts)+len(tips))
	added := 0
	for _, fact := range facts {
		if r.llmSameRule(ctx, fact, "fact") {
			continue
		}
		if r.store.AddFact(fact) {
			added++
			addedItems = append(addedItems, ttse.RuleEntry{Text: fact, RType: "fact"})
		}
	}
	for _, tip := range tips {
		if r.llmSameRule(ctx, tip, "tip") {
			continue
		}
		if r.store.AddTip(tip) {
			added++
			addedItems = append(addedItems, ttse.RuleEntry{Text: tip, RType: "tip"})
		}
	}
	if len(addedItems) > 0 {
		r.classifyAddedRules(ctx, addedItems)
	}
	return added
}

// classifyAddedRules 给新写入的规则补充类目归属（仅写库，不影响诱导结果）。
// Python: ttse_rail.py:744-756 _classify_added_rules
func (r *TTSERail) classifyAddedRules(ctx context.Context, items []ttse.RuleEntry) {
	llmModel, model, cfg := r.llmSnapshot()
	assignments := ttse.ClassifyRules(ctx, llmModel, model, cfg.InduceLLMPolicy, items, ttse.DefaultCategories)
	patched := r.store.SetCategories(assignments)
	logger.Info(logComponent).Int("patched", patched).Msg("[TTSERail] wrote category on new rule(s)")
}

// maybeProjectCatalog 规则库变化后重新投影类目目录（写盘失败只记日志）。
// Python: ttse_rail.py:766-770 _maybe_project_catalog
func (r *TTSERail) maybeProjectCatalog() {
	ttse.ProjectCatalog(r.store)
}

// flushBatchLocked 刷出当前批缓冲：先合成一次，再对整批任务做一次批量归纳（调用方须持有演进锁）。
// Python: ttse_rail.py:772-807 _flush_batch
func (r *TTSERail) flushBatchLocked(ctx context.Context, capabilities string) error {
	if len(r.batchBuffer) == 0 {
		return nil
	}
	if err := r.synthesizeResolving(ctx, capabilities); err != nil {
		return err
	}
	group := make([]ttse.InduceBatchItem, 0, len(r.batchBuffer))
	for _, entry := range r.batchBuffer {
		group = append(group, entry.item)
	}
	logger.Info(logComponent).Int("tasks", len(group)).Msg("[TTSERail] induce_batch() start")
	llmModel, model, cfg := r.llmSnapshot()
	facts, tips, err := ttse.InduceBatch(ctx, llmModel, model, cfg.InduceLLMPolicy, group, capabilities,
		r.store.FactsTexts(), r.store.TipsTexts())
	if err != nil {
		return err
	}
	logger.Info(logComponent).
		Int("tasks", len(group)).
		Int("facts", len(facts)).
		Int("tips", len(tips)).
		Msg("[TTSERail] induce_batch() done")
	added := r.addRules(ctx, facts, tips)
	r.batchBuffer = nil
	if added > 0 {
		logger.Info(logComponent).
			Int("added", added).
			Int("tasks", len(group)).
			Any("stats", r.store.Stats()).
			Msg("[TTSERail] batch-induced new rule(s)")
	}
	r.maybeProjectCatalog()
	return nil
}

// consultedRules 匹配本轮 ttse_consult 工具返回正文中出现的库内规则。
// Python: ttse_rail.py:94-131 _consulted_rules
func consultedRules(messages []map[string]any, flat []ttse.RuleEntry) []ttse.RuleEntry {
	type key struct{ section, text string }
	seen := map[key]struct{}{}
	for _, msg := range messages {
		role := anyToString(msg["role"])
		name := anyToString(msg["name"])
		if role != "tool" || name != ttse.TTSEConsultToolName {
			continue
		}
		content := anyToString(msg["content"])
		section := ""
		for _, line := range strings.Split(content, "\n") {
			stripped := strings.TrimSpace(line)
			if stripped == "" || strings.Contains(stripped, "… [truncated]") {
				continue
			}
			if stripped == "# FACT" {
				section = "fact"
				continue
			}
			if stripped == "# TIP" {
				section = "tip"
				continue
			}
			if section == "" {
				continue
			}
			m := ttseConsultRuleLineRe.FindStringSubmatch(stripped)
			if m == nil {
				continue
			}
			seen[key{section: section, text: ttse.NormalizeRuleText(m[1])}] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]ttse.RuleEntry, 0, len(flat))
	for _, entry := range flat {
		if _, ok := seen[key{section: entry.RType, text: ttse.NormalizeRuleText(entry.Text)}]; ok {
			out = append(out, entry)
		}
	}
	return out
}

// setLastCapabilities 记录最近一次诱导使用的能力文本（r.mu 保护）。
func (r *TTSERail) setLastCapabilities(val string) {
	r.mu.Lock()
	r.lastCapabilities = val
	r.mu.Unlock()
}

// capabilitySourceSnapshot 取当前能力枚举源（r.mu 保护）。
func (r *TTSERail) capabilitySourceSnapshot() ttse.CapabilitySource {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.capabilitySource
}

// safeRenderCapabilities 渲染能力列表文本，内部 panic 时记日志并返回空串。
func (r *TTSERail) safeRenderCapabilities(ctx context.Context) (out string) {
	defer func() {
		if rec := recover(); rec != nil {
			logger.Warn(logComponent).Any("panic", rec).Msg("[TTSERail] capability enumeration failed")
			out = ""
		}
	}()
	return ttse.RenderCapabilities(ctx, r.capabilitySourceSnapshot())
}

// safeListCapabilityNames 实时列出能力名集合，panic 时记录警告并返回空集合。
func (r *TTSERail) safeListCapabilityNames(ctx context.Context) (out map[string]bool) {
	defer func() {
		if rec := recover(); rec != nil {
			logger.Warn(logComponent).Any("panic", rec).Msg("[TTSERail] dream capability name fallback failed")
			out = map[string]bool{}
		}
	}()
	return ttse.ListCapabilityNames(ctx, r.capabilitySourceSnapshot())
}

// llmSnapshot 一次性取出模型客户端、模型名与配置副本（r.mu 保护）。
func (r *TTSERail) llmSnapshot() (*llm.Model, string, ttse.TTSEConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg := *r.config
	return r.llm, r.model, cfg
}

// extractQuery 从回调上下文提取本轮任务查询；依次查 Query、retrieval_query、消息与结果。
// Python: ttse_rail.py:1030-1038 _extract_query
func (r *TTSERail) extractQuery(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil {
		return ""
	}
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok && inputs != nil {
		if inputs.Query != nil {
			if text := inputs.Query.PlainText(); text != "" {
				return text
			}
		}
		if inputs.Extra != nil {
			if text := anyToString(inputs.Extra["retrieval_query"]); text != "" {
				return text
			}
			if msgs, ok := inputs.Extra["messages"]; ok {
				if text := lastUserText(messageMapsFromAny(msgs)); text != "" {
					return text
				}
			}
		}
		if inputs.Result != nil {
			if text := anyToString(inputs.Result["query"]); text != "" {
				return text
			}
		}
	}
	if extra := cbc.Extra(); extra != nil {
		if text := anyToString(extra["retrieval_query"]); text != "" {
			return text
		}
	}
	return ""
}

// lastUserText 从消息列表末尾向前找第一条非空用户消息正文。
// Python: ttse_rail.py:1040-1054 _last_user_text
func lastUserText(messages []map[string]any) string {
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		if anyToString(msg["role"]) == "user" {
			content := anyToString(msg["content"])
			if content != "" {
				return content
			}
		}
	}
	return ""
}

// inputsTaskID 从回调上下文读取任务 ID（先查输入扩展，再查上下文扩展）。
func (r *TTSERail) inputsTaskID(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil {
		return ""
	}
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok && inputs != nil && inputs.Extra != nil {
		if id := anyToString(inputs.Extra["task_id"]); id != "" {
			return id
		}
	}
	return anyToString(cbc.Extra()["task_id"])
}

// inputsDimScores 从回调上下文读取各维度评分映射。
func (r *TTSERail) inputsDimScores(cbc *agentinterfaces.AgentCallbackContext) map[string]any {
	if cbc == nil {
		return nil
	}
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok && inputs != nil && inputs.Extra != nil {
		if dims, ok := inputs.Extra["ttse_dim_scores"].(map[string]any); ok {
			return dims
		}
	}
	if dims, ok := cbc.Extra()["ttse_dim_scores"].(map[string]any); ok {
		return dims
	}
	return nil
}

// inputsExplicitScore 从回调上下文读取显式综合评分（不存在或无法解析时返回 nil）。
func (r *TTSERail) inputsExplicitScore(cbc *agentinterfaces.AgentCallbackContext) *float64 {
	if cbc == nil {
		return nil
	}
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok && inputs != nil && inputs.Extra != nil {
		if score, ok := toFloatPtr(inputs.Extra["ttse_score"]); ok {
			return score
		}
	}
	if score, ok := toFloatPtr(cbc.Extra()["ttse_score"]); ok {
		return score
	}
	return nil
}

// exportTrajectoryForBench 按开关导出本轮消息快照供 bench 后置归纳。
// Python: ttse_rail.py:1076-1116 _export_trajectory_for_bench
func (r *TTSERail) exportTrajectoryForBench(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) {
	cfg := r.configSnapshot()
	exportPath := strings.TrimSpace(cfg.TrajectoryExportPath)
	if exportPath == "" {
		exportPath = strings.TrimSpace(os.Getenv("TTSE_TRAJECTORY_EXPORT_PATH"))
	}
	if exportPath == "" {
		logger.Debug(logComponent).Msg("[TTSERail] traj export skipped: no path configured")
		return
	}
	if !filepath.IsAbs(exportPath) {
		logger.Warn(logComponent).Str("path", exportPath).Msg("[TTSERail] traj export path must be absolute; skipping")
		return
	}
	messages := []map[string]any{}
	if traj := r.CurrentWindowTrajectory(); traj != nil {
		projected, err := trajectory.TrajectoryToMessages(traj, trajectory.DefaultEvolutionMessageFields, true)
		if err != nil {
			logger.Warn(logComponent).Err(err).Msg("[TTSERail] traj export failed")
			return
		}
		messages = projected
	}
	if len(messages) == 0 {
		messages = normalizeMessagesFromCallback(cbc)
	}
	if len(messages) == 0 {
		logger.Debug(logComponent).Msg("[TTSERail] traj export skipped: no messages")
		return
	}
	capabilities := func() (out string) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Warn(logComponent).Any("panic", rec).Msg("[TTSERail] traj export capabilities failed")
				out = ""
			}
		}()
		return ttse.RenderCapabilities(ctx, r.capabilitySourceSnapshot())
	}()
	payload := map[string]any{
		"messages":          messages,
		"ttse_task_query":   r.extractQuery(cbc),
		"ttse_capabilities": capabilities,
		"evolve_enabled":    cfg.EvolveEnabled,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] traj export failed")
		return
	}
	if err := os.MkdirAll(filepath.Dir(exportPath), 0o755); err != nil {
		logger.Warn(logComponent).Err(err).Str("path", exportPath).Msg("[TTSERail] traj export failed")
		return
	}
	if err := os.WriteFile(exportPath, buf.Bytes(), 0o644); err != nil {
		logger.Warn(logComponent).Err(err).Str("path", exportPath).Msg("[TTSERail] traj export failed")
		return
	}
	logger.Info(logComponent).Str("path", exportPath).Int("messages", len(messages)).Msg("[TTSERail] exported trajectory snapshot")
}

// normalizeMessagesFromCallback 从回调上下文的输入扩展中取消息并规范为 role/content 形态。
// Python: ttse_rail.py:1114-1133 _normalize_messages
func normalizeMessagesFromCallback(cbc *agentinterfaces.AgentCallbackContext) []map[string]any {
	if cbc == nil {
		return nil
	}
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok && inputs != nil && inputs.Extra != nil {
		if raw, ok := inputs.Extra["messages"]; ok {
			return normalizeMessagesForExport(raw)
		}
	}
	return nil
}

// normalizeMessagesForExport 过滤没有 role 的消息，输出只含 role、content 的导出快照。
func normalizeMessagesForExport(raw any) []map[string]any {
	items := messageMapsFromAny(raw)
	out := make([]map[string]any, 0, len(items))
	for _, msg := range items {
		role, ok := msg["role"]
		if !ok || role == nil {
			continue
		}
		content := ""
		if rawContent, exists := msg["content"]; exists && rawContent != nil {
			content = anyToString(rawContent)
		}
		out = append(out, map[string]any{"role": anyToString(role), "content": content})
	}
	return out
}

// messageMapsFromAny 把任意消息集合（已转换的切片或单条映射）统一成消息切片。
func messageMapsFromAny(raw any) []map[string]any {
	switch v := raw.(type) {
	case nil:
		return nil
	case []map[string]any:
		return v
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case map[string]any:
		return []map[string]any{v}
	default:
		return nil
	}
}

// deepCopyMessages 深拷贝一整组消息，避免后续修改影响原快照。
func deepCopyMessages(messages []map[string]any) []map[string]any {
	if messages == nil {
		return nil
	}
	out := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		out = append(out, deepCopyMapValue(msg))
	}
	return out
}

// deepCopyMapValue 深拷贝单个映射值。
func deepCopyMapValue(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyAny(v)
	}
	return out
}

// deepCopyAny 按值类型递归拷贝映射、切片与字符串切片。
func deepCopyAny(v any) any {
	switch value := v.(type) {
	case map[string]any:
		return deepCopyMapValue(value)
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = deepCopyAny(item)
		}
		return out
	case []map[string]any:
		return deepCopyMessages(value)
	case []string:
		return append([]string(nil), value...)
	default:
		return v
	}
}

// anyToString 把任意值转为字符串（nil 返回空串，字节切片按原样转）。
func anyToString(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	case []byte:
		return string(value)
	default:
		return fmt.Sprint(value)
	}
}

// toFloatPtr 把任意数值或数字字符串解析为 float64 指针，无法解析时返回 false。
func toFloatPtr(v any) (*float64, bool) {
	var f float64
	switch value := v.(type) {
	case float64:
		f = value
	case float32:
		f = float64(value)
	case int:
		f = float64(value)
	case int64:
		f = float64(value)
	case int32:
		f = float64(value)
	case json.Number:
		parsed, err := value.Float64()
		if err != nil {
			return nil, false
		}
		f = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			return nil, false
		}
		f = parsed
	default:
		return nil, false
	}
	return &f, true
}

// truncateRunesText 按字符（rune）截断文本，limit <= 0 时返回空串。
func truncateRunesText(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// ──────────────────────────── Auto-dream 调度 ────────────────────────────

// OnAfterTaskIteration 计数非 follow-up 迭代并在达到间隔时调度静默 dream。
// Python: ttse_rail.py:829-855 _on_after_task_iteration
func (r *TTSERail) OnAfterTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if r.isClosing() {
		return nil
	}
	_, _, cfg := r.llmSnapshot()
	if !cfg.DreamEnabled {
		return nil
	}
	if dreamIterationBlocked(cbc) {
		return nil
	}
	interval := cfg.DreamInterval
	if interval < 1 {
		interval = 1
	}
	count, reached := ttse.BumpDreamSessionCount(cfg.ResolvedDreamStatePath(), interval)
	logger.Info(logComponent).Int("count", count).Int("interval", interval).Msg("[TTSERail] dream session count")
	if !reached {
		return nil
	}
	logger.Info(logComponent).Msg("[TTSERail] dream interval reached; scheduling offline dream")
	r.scheduleDream(cbc)
	return nil
}

// dreamIterationBlocked 判断本轮是否不应计入 dream 迭代（后台运行或 follow-up）。
// Python: ttse_rail.py:857-864 _dream_iteration_blocked
func dreamIterationBlocked(cbc *agentinterfaces.AgentCallbackContext) bool {
	if isTTSEBackgroundRun(cbc) {
		return true
	}
	if cbc == nil {
		return false
	}
	if inputs, ok := cbc.Inputs().(*agentinterfaces.TaskIterationInputs); ok && inputs != nil {
		if inputs.IsFollowUp {
			return true
		}
	}
	if extra := cbc.Extra(); extra != nil && truthyBool(extra["is_follow_up"]) {
		return true
	}
	return false
}

func truthyBool(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true") || strings.TrimSpace(v) == "1"
	case int:
		return v != 0
	}
	return false
}

// scheduleDream 启动后台 dream；在途任务未完成时跳过。
// Python: ttse_rail.py:866-893 _schedule_dream
func (r *TTSERail) scheduleDream(cbc *agentinterfaces.AgentCallbackContext) {
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		return
	}
	if r.dreamTask != nil && !backgroundTaskCompleted(r.dreamTask) {
		r.mu.Unlock()
		logger.Info(logComponent).Msg("[TTSERail] dream schedule skipped: prior dream still running")
		return
	}
	capabilities := r.lastCapabilities
	r.mu.Unlock()

	task, err := utils.CreateBackgroundTask(context.Background(), func(ctx context.Context) error {
		caps := capabilities
		if caps == "" {
			func() {
				defer func() {
					if rec := recover(); rec != nil {
						logger.Warn(logComponent).Any("panic", rec).Msg("[TTSERail] dream capability render failed")
						caps = ""
					}
				}()
				caps = r.safeRenderCapabilities(ctx)
			}()
		}
		if err := r.RunDream(ctx, caps); err != nil {
			logger.Warn(logComponent).Err(err).Msg("[TTSERail] dream task failed")
		}
		return nil
	}, "ttse-dream", "ttse_dream")
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] dream task create failed")
		return
	}
	r.mu.Lock()
	r.dreamTask = task
	r.mu.Unlock()
	r.bgTasksMu.Lock()
	r.bgTasks[task] = true
	r.bgTasksMu.Unlock()
	r.pruneDoneBackgroundTasks()
	logger.Info(logComponent).Msg("[TTSERail] offline dream task scheduled")
}

// RunDream 在演化锁内执行 Auto-dream（prune → merge → purge）。
// Python: ttse_rail.py:895-936 run_dream
func (r *TTSERail) RunDream(ctx context.Context, capabilities string) error {
	caps := capabilities
	if caps == "" {
		r.mu.Lock()
		caps = r.lastCapabilities
		r.mu.Unlock()
	}
	names := map[string]struct{}{}
	if caps != "" {
		for k, ok := range ttse.ParseCapabilityNamesFromText(caps) {
			if ok {
				names[k] = struct{}{}
			}
		}
	}
	if len(names) == 0 {
		logger.Warn(logComponent).Msg("[TTSERail] dream capabilities empty; falling back to ListCapabilityNames")
		for k, ok := range r.safeListCapabilityNames(ctx) {
			if ok {
				names[k] = struct{}{}
			}
		}
	}
	model, modelName, cfg := r.llmSnapshot()
	logger.Info(logComponent).Str("model", modelName).Int("caps", len(names)).Any("bank", r.store.Stats()).Msg("[TTSERail] offline dream begin")
	r.store.EvolutionLock().Lock()
	r.store.ReloadIfDiskNewer()
	result, _, err := ttse.RunDreamPass(ctx, r.store, &cfg, model, modelName, caps, names, 0)
	if err != nil {
		r.store.EvolutionLock().Unlock()
		return err
	}
	if !result.Skipped {
		var need []ttse.RuleEntry
		for _, item := range result.AddedItems {
			if r.recordNeedsCategory(item[0], item[1]) {
				need = append(need, ttse.RuleEntry{Text: item[0], RType: item[1]})
			}
		}
		if len(need) > 0 {
			r.classifyAddedRules(ctx, need)
		}
		r.maybeProjectCatalog()
	}
	r.store.EvolutionLock().Unlock()
	return nil
}

func (r *TTSERail) recordNeedsCategory(text, rtype string) bool {
	records := r.store.FactsRecords()
	if strings.EqualFold(rtype, "tip") {
		records = r.store.TipsRecords()
	}
	target := ttse.NormalizeRuleText(text)
	for _, rec := range records {
		if ttse.NormalizeRuleText(anyToString(rec["text"])) == target {
			cat := r.store.RecordCategory(rec)
			return cat == "" || cat == "other"
		}
	}
	return false
}
