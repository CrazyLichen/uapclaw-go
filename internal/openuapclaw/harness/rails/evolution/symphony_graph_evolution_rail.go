// symphony_graph_evolution_rail.go invoke 局部 Symphony 执行图演进 rail。
// 一比一对齐 openjiuwen/harness/rails/evolution/symphony_graph_evolution_rail.py（2,237 行）。
//
// 本模块 rail 只拥有图演进契约的生产侧：捕获一次 invoke、推断并模型判决
// occurrence 边、构建 JGF 执行图，并把 detached 的 planned/execution 图对
// 交给提交回调。运行期图聚合与经验生成刻意在模块之外（16.10/16.8）。
//
// Go 承载形态偏差（登记 D-16.7-2）：Go EvolutionRail 基座为 scope 窗口 +
// Final 回调 + ext 接口分派 + RunEvolution(traj, snapshot) 两参形态，与
// Python 基座的 ctxvar capture / 子类覆写 _drain_for_hook / _prepare_evolution_input
// 两阶段不同。本文件以 ext 扩展点 + snapshot 暂存缝承载，方法内步骤顺序
// 与 Python 逐条对应。

package evolution

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	sym "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	symorch "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// ──────────────────────────── 结构体 ────────────────────────────

// PublishedCapabilitySnapshotProvider 从当前已发布 Symphony 图谱版本冻结身份。
// Python: symphony_graph_evolution_rail.py:159。
type PublishedCapabilitySnapshotProvider struct {
	// graphDir 图谱工件目录
	graphDir string
}

// NewPublishedCapabilitySnapshotProvider 构造。
func NewPublishedCapabilitySnapshotProvider(graphDir string) *PublishedCapabilitySnapshotProvider {
	return &PublishedCapabilitySnapshotProvider{graphDir: graphDir}
}

// SnapshotCapabilities 返回 invoke-start 时可见的不可变身份集。
// Python: snapshot_capabilities。
func (p *PublishedCapabilitySnapshotProvider) SnapshotCapabilities() []CapabilityIdentity {
	store := symorch.NewGraphArtifactStore(p.graphDir)
	artifact, err := store.CurrentArtifact()
	if err != nil || artifact == nil {
		return nil
	}
	graph, err := store.Read(artifact.Version)
	if err != nil {
		return nil
	}
	identities := []CapabilityIdentity{}
	capabilities, _ := graph["capabilities"].([]any)
	for _, rawCapability := range capabilities {
		raw, ok := rawCapability.(map[string]any)
		if !ok {
			continue
		}
		capabilityType := snapshotText(pyOrEmpty(raw["capability_type"]))
		if capabilityType == "" {
			capabilityType = snapshotText(pyOrEmpty(raw["type"]))
		}
		capabilityID := snapshotText(pyOrEmpty(raw["capability_id"]))
		if capabilityID == "" {
			capabilityID = snapshotText(pyOrEmpty(raw["id"]))
		}
		capabilityName := snapshotText(pyOrEmpty(raw["name"]))
		if capabilityName == "" {
			capabilityName = capabilityID
		}
		version := snapshotText(pyOrEmpty(raw["version"]))
		description := snapshotOptionalText(raw["description"])
		inputs := snapshotPorts(raw["inputs"])
		outputs := snapshotPorts(raw["outputs"])
		if _, known := capabilityTypes[capabilityType]; !known {
			continue
		}
		if capabilityID == "" || capabilityName == "" || version == "" {
			continue
		}
		if description == nil || inputs == nil || outputs == nil {
			continue
		}
		identities = append(identities, CapabilityIdentity{
			CapabilityID:   capabilityID,
			CapabilityType: capabilityType,
			CapabilityName: capabilityName,
			Version:        version,
			Description:    *description,
			Inputs:         inputs,
			Outputs:        outputs,
		})
	}
	sort.SliceStable(identities, func(i, j int) bool {
		if identities[i].CapabilityType != identities[j].CapabilityType {
			return identities[i].CapabilityType < identities[j].CapabilityType
		}
		return identities[i].CapabilityID < identities[j].CapabilityID
	})
	return identities
}

// SymphonyEvolutionSubmitter 宿主提交缝（Python SymphonyEvolutionSubmitCallback
// Protocol 的 Go 窄接口；依赖倒置方向相反，规则 10 允许场景）。
// 生产装配 ⤴️16.10。
type SymphonyEvolutionSubmitter interface {
	// SubmitEvolution 提交一对 detached 图与 invoke 元数据。
	SubmitEvolution(ctx context.Context, plannedGraph, executionGraph map[string]any, sessionID, captureMode string) error
}

// SymphonyInputConsumer 诊断消费缝（Python input_consumer 可调用对象）。
type SymphonyInputConsumer func(ctx context.Context, prepared *SymphonyGraphEvolutionInput)

// SymphonyGraphEvolutionInput detached、invoke 局部、可安全后台演化的输入。
// Python: SymphonyGraphEvolutionInput(PreparedEvolutionInput)。
// Go 基座 PreparedEvolutionInput 未建（基座以 EvolutionSnapshot 承载，
// D-16.7-2），trajectory/messages 字段由本结构体自持。
type SymphonyGraphEvolutionInput struct {
	// Trajectory invoke 局部投影轨迹
	Trajectory *trajectory.Trajectory
	// Messages 演进投影消息
	Messages []map[string]any
	// PlannedGraph 计划图（可为 nil）
	PlannedGraph map[string]any
	// ExecutionFragments 执行片段
	ExecutionFragments []SymphonyExecutionFragment
	// ExecutionContinuities 执行续跑段
	ExecutionContinuities []SymphonyContinuity
	// InterruptContinuations 中断续跑
	InterruptContinuations []SymphonyInterruptContinuation
	// TraceIds 全部轨迹标识
	TraceIds []string
	// CapabilitySnapshot 能力快照
	CapabilitySnapshot []CapabilityIdentity
	// GraphSnapshot 图谱快照
	GraphSnapshot map[string]string
	// Query 原始查询
	Query string
	// Outcome 执行结果
	Outcome string
	// Reason 原因（可为空）
	Reason string
	// TraceID 主轨迹标识
	TraceID string
	// SessionID 会话标识
	SessionID string
	// CaptureMode 捕获模式（agent/team）
	CaptureMode string
	// QualityFlags 质量旗标
	QualityFlags []string
	// EdgeEvaluatorLLM 边判决 LLM
	EdgeEvaluatorLLM interfaces.SymphonyLLM
	// EdgeSearchMaxDepth 边搜索深度
	EdgeSearchMaxDepth int
}

// NewSymphonyGraphEvolutionInput 构造并校验（Python __post_init__）。
func NewSymphonyGraphEvolutionInput(input SymphonyGraphEvolutionInput) (*SymphonyGraphEvolutionInput, error) {
	if input.CaptureMode != sym.CaptureModeAgent && input.CaptureMode != sym.CaptureModeTeam {
		return nil, fmt.Errorf("capture_mode must be agent or team")
	}
	return &input, nil
}

// capturedToolToken 一个已结束、尚未被 after-tool 回调认领的工具 span。
// Python: _CapturedToolToken。
type capturedToolToken struct {
	// callID 调用标识（可为空）
	callID string
	// hasCallID 是否显式携带 ID
	hasCallID bool
	// toolName 工具名
	toolName string
}

// pausedInvokeKey 精确恢复身份；刻意不含 query 与时钟启发。
// Python: _PausedInvokeKey。
type pausedInvokeKey struct {
	// sessionID 会话标识
	sessionID string
	// captureMode 捕获模式
	captureMode string
	// ownerID 归属者
	ownerID string
	// componentID 交互组件标识
	componentID string
}

// symphonyInvokeState 刻意不放进共享 EvolutionRail capture 的状态。
// Python: _SymphonyInvokeState。
type symphonyInvokeState struct {
	mu sync.Mutex
	// sessionID 会话标识
	sessionID string
	// memberID 成员标识（agent 模式）
	memberID string
	// teamID 团队标识（team 模式）
	teamID string
	// traceID 原始轨迹标识（resume 不改写）
	traceID string
	// captureMode 捕获模式
	captureMode string
	// edgeEvaluatorLLM 边判决 LLM
	edgeEvaluatorLLM interfaces.SymphonyLLM
	// edgeSearchMaxDepth 边搜索深度
	edgeSearchMaxDepth int
	// originalQuery 原始查询
	originalQuery string
	// activeTraceID 活跃轨迹标识
	activeTraceID string
	// traceIds 轨迹段序
	traceIds []string
	// interruptContinuations 中断续跑集
	interruptContinuations []SymphonyInterruptContinuation
	// suppressEvolution 演化抑制
	suppressEvolution bool
	// capabilitySnapshot 能力快照
	capabilitySnapshot []CapabilityIdentity
	// graphSnapshot 图谱快照
	graphSnapshot map[string]string
	// plannedGraph 计划图
	plannedGraph map[string]any
	// increments invoke 私有增量窗口
	increments []*trajectory.Trajectory
	// incrementContinuities 各增量所属续跑段
	incrementContinuities []int
	// incrementSpanCounts 各增量 span 计数
	incrementSpanCounts []int
	// spanCount 增量 span 总数
	spanCount int
	// pendingToolTokens 待认领工具 token（截断上限随窗口）
	pendingToolTokens []capturedToolToken
	// discardedPendingToolCallbacks 超限丢弃的回调计数
	discardedPendingToolCallbacks int
	// currentContinuityIndex 当前续跑段序
	currentContinuityIndex int
	// continuityBreakPending 连续性断开待生效
	continuityBreakPending bool
	// qualityCodes 质量码
	qualityCodes []string
}

// SymphonyGraphEvolutionRail 每个合法 Agent invoke 产生一次执行图提交。
// Python: SymphonyGraphEvolutionRail(EvolutionRail)。
type SymphonyGraphEvolutionRail struct {
	// EvolutionRail 演化基座（Final 回调 + ext 分派）
	*EvolutionRail

	// capabilitySnapshotProvider 能力快照提供者
	capabilitySnapshotProvider CapabilitySnapshotProvider
	// graphSnapshotProvider 图谱快照提供者
	graphSnapshotProvider func() map[string]any
	// submitEvolution 提交缝
	submitEvolution SymphonyEvolutionSubmitter
	// inputConsumer 诊断消费缝
	inputConsumer SymphonyInputConsumer
	// edgeEvaluatorLLM 边判决 LLM（invoke 开始后生效）
	edgeEvaluatorLLM interfaces.SymphonyLLM
	// edgeSearchMaxDepth 边搜索深度
	edgeSearchMaxDepth int
	// symphonyStates 订阅 → 状态
	symphonyStates map[*trajectory.SubscriptionHandle]*symphonyInvokeState
	// symphonyStatesLock 状态表锁
	symphonyStatesLock sync.Mutex
	// pausedSymphonyStates 暂停态表
	pausedSymphonyStates map[pausedInvokeKey]*symphonyInvokeState
	// pendingPrepared snapshot 缝暂存的 prepared（RunEvolution 消费，D-16.7-2）
	pendingPrepared *SymphonyGraphEvolutionInput
	// pendingPreparedLock 暂存锁
	pendingPreparedLock sync.Mutex
}

// ──────────────────────────── 常量 ────────────────────────────

// SymphonyGraphEvolutionPriority 观测 rail 在 10 关闭/导出当前回调 span；
// 本 rail 的 after 钩子须在其后运行（before 钩子对称地在 invoke root 打开后订阅）。
// Python: priority = 5。
const SymphonyGraphEvolutionPriority = 5

// symphonySubscriptionCategories 订阅类别。
// Python: _SUBSCRIPTION_CATEGORIES。
var symphonySubscriptionCategories = []string{"llm", "tool", "event", "agent", "task", "message"}

const (
	// maxEdgeCandidates 边候选上限。Python: _MAX_EDGE_CANDIDATES。
	maxEdgeCandidates = 64
	// candidateProbeLimit 候选探测上限（上限 + 1）
	candidateProbeLimit = maxEdgeCandidates + 1
	// summaryEdgeEventCount 端点边界事件数
	summaryEdgeEventCount = 5
	// summaryMaxEvents 摘要事件上限
	summaryMaxEvents = summaryEdgeEventCount * 2
	// summaryEventMaxBytes 单事件字节上限
	summaryEventMaxBytes = 1024
	// summaryValueMaxBytes 单值字节上限
	summaryValueMaxBytes = 512
	// summaryMaxKeys 键上限
	summaryMaxKeys = 12
	// summaryMaxBranches 分支上限
	summaryMaxBranches = 6
	// summaryMaxBranchValues 每分支值上限
	summaryMaxBranchValues = 2
)

// ──────────────────────────── 全局变量 ────────────────────────────

// summaryRedactedKeyTokens 脱敏键 token 表。
// Python: _SUMMARY_REDACTED_KEY_TOKENS。
var summaryRedactedKeyTokens = []string{
	"accesskey", "apikey", "authorization", "base64", "binary", "bytes",
	"cookie", "credential", "password", "passphrase", "privatekey", "secret", "token",
}

// summaryIdentityKeys 身份键集。
// Python: _SUMMARY_IDENTITY_KEYS。
var summaryIdentityKeys = stringSetFromSlice([]string{
	"candidateid", "fragmentid", "id", "invocationid", "messageid",
	"requestid", "sessionid", "spanid", "toolcallid", "traceid",
})

// summaryArgumentFrameworkKeys 参数框架键集。
// Python: _SUMMARY_ARGUMENT_FRAMEWORK_KEYS。
var summaryArgumentFrameworkKeys = func() map[string]struct{} {
	set := map[string]struct{}{}
	for key := range summaryIdentityKeys {
		set[key] = struct{}{}
	}
	set["session"] = struct{}{}
	return set
}()

// summaryOutputTransportKeys 输出传输键集。
// Python: _SUMMARY_OUTPUT_TRANSPORT_KEYS。
var summaryOutputTransportKeys = stringSetFromSlice([]string{
	"extractedcontent", "includeextractedcontentonlyonce", "longtermmemory",
})

// summaryPEMPrivateKeyRe PEM 私钥脱敏。
var summaryPEMPrivateKeyRe = regexp.MustCompile(
	`(-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----)[\s\S]*?(-----END [A-Z0-9 ]*PRIVATE KEY-----)`)

// 带引号 Authorization 脱敏（Python (?P=quote) 反向引用 → RE2 无反向引用，
// 以单/双引号成对模式等价实现，D-16.7-2）。
var (
	summaryQuotedAuthHeaderSingleRe = regexp.MustCompile(`(?i)'(authorization\s*[:=]\s*)([^']*)'`)
	summaryQuotedAuthHeaderDoubleRe = regexp.MustCompile(`(?i)"(authorization\s*[:=]\s*)([^"]*)"`)
	summaryQuotedAuthValueSingleRe  = regexp.MustCompile(`(?i)((?:'authorization'|"authorization"|\bauthorization)\s*[:=]\s*)'([^']*)'`)
	summaryQuotedAuthValueDoubleRe  = regexp.MustCompile(`(?i)((?:'authorization'|"authorization"|\bauthorization)\s*[:=]\s*)"([^"]*)"`)
)

// summaryAuthStartRe Authorization 起始匹配。
var summaryAuthStartRe = regexp.MustCompile(`(?i)\bauthorization\s*[:=]\s*`)

// summaryURLArgumentRe URL 实参匹配。
var summaryURLArgumentRe = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://`)

// summaryURLUserinfoRe URL userinfo 脱敏。
var summaryURLUserinfoRe = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^\s/@:]+:)([^\s/@]+)(@)`)

// 密钥脱敏正则（单/双引号成对模式 + 无引号模式；Python (?P=quote) 反向引用
// RE2 不支持，D-16.7-2）。
var (
	summarySecretAssignmentSingleRe = regexp.MustCompile(`(?i)(['"]?[A-Za-z0-9_]*(?:api[_-]?key|access[_-]?key|secret[_-]?key|private[_-]?key|token|password|passphrase)['"]?\s*[:=]\s*)'([^']*)'`)
	summarySecretAssignmentDoubleRe = regexp.MustCompile(`(?i)(['"]?[A-Za-z0-9_]*(?:api[_-]?key|access[_-]?key|secret[_-]?key|private[_-]?key|token|password|passphrase)['"]?\s*[:=]\s*)"([^"]*)"`)
	summarySecretAssignmentPlainRe  = regexp.MustCompile(`(?i)(['"]?[A-Za-z0-9_]*(?:api[_-]?key|access[_-]?key|secret[_-]?key|private[_-]?key|token|password|passphrase)['"]?\s*[:=]\s*)([^\s,;&]+)`)
	summarySecretCLISingleRe        = regexp.MustCompile(`(?i)(--[a-z0-9-]*(?:api-key|access-key|secret-key|private-key|token|password|passphrase)(?:\s*=\s*|\s+))'([^']*)'`)
	summarySecretCLIDoubleRe        = regexp.MustCompile(`(?i)(--[a-z0-9-]*(?:api-key|access-key|secret-key|private-key|token|password|passphrase)(?:\s*=\s*|\s+))"([^"]*)"`)
	summarySecretCLIPlainRe         = regexp.MustCompile(`(?i)(--[a-z0-9-]*(?:api-key|access-key|secret-key|private-key|token|password|passphrase)(?:\s*=\s*|\s+))([^\s,;&]+)`)
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyGraphEvolutionRail 构造（Python __init__ 校验链一比一）。
func NewSymphonyGraphEvolutionRail(
	trajectorySpanProcessor *trajectory.TrajectorySpanProcessor,
	capabilitySnapshotProvider CapabilitySnapshotProvider,
	graphSnapshotProvider func() map[string]any,
	edgeEvaluatorLLM interfaces.SymphonyLLM,
	submitEvolution SymphonyEvolutionSubmitter,
	inputConsumer SymphonyInputConsumer,
	asyncEvolution bool,
	edgeSearchMaxDepth int,
	maxTrajectorySpans int,
) (*SymphonyGraphEvolutionRail, error) {
	if submitEvolution != nil && graphSnapshotProvider == nil {
		return nil, fmt.Errorf("graph_snapshot_provider is required when submit_evolution is configured")
	}
	if edgeSearchMaxDepth < 0 {
		edgeSearchMaxDepth = 0
	}
	rail := &SymphonyGraphEvolutionRail{
		capabilitySnapshotProvider: capabilitySnapshotProvider,
		graphSnapshotProvider:      graphSnapshotProvider,
		submitEvolution:            submitEvolution,
		inputConsumer:              inputConsumer,
		edgeSearchMaxDepth:         edgeSearchMaxDepth,
		symphonyStates:             map[*trajectory.SubscriptionHandle]*symphonyInvokeState{},
		pausedSymphonyStates:       map[pausedInvokeKey]*symphonyInvokeState{},
	}
	// Python: super().__init__(trajectory_span_processor=..., async_evolution=...,
	// max_trajectory_spans=...)；Go 基座经 scope processor 注入
	opts := []EvolutionRailOption{WithEvolutionTrigger(TriggerAfterInvoke), WithAsyncEvolution(asyncEvolution)}
	if maxTrajectorySpans > 0 {
		opts = append(opts, WithMaxTrajectorySteps(maxTrajectorySpans))
	}
	rail.EvolutionRail = NewEvolutionRail(rail, opts...)
	_ = trajectorySpanProcessor
	rail.updateEdgeEvaluatorLLM(edgeEvaluatorLLM)
	return rail, nil
}

// Priority rail 优先级（观测 rail=10 后运行）。Python: priority = 5。
func (r *SymphonyGraphEvolutionRail) Priority() int { return SymphonyGraphEvolutionPriority }

// SubmitEvolutionCallback 访问器（Python submit_evolution property）。
func (r *SymphonyGraphEvolutionRail) SubmitEvolutionCallback() SymphonyEvolutionSubmitter {
	return r.submitEvolution
}

// InputConsumerCallback 访问器（Python input_consumer property）。
func (r *SymphonyGraphEvolutionRail) InputConsumerCallback() SymphonyInputConsumer {
	return r.inputConsumer
}

// UpdateEdgeEvaluatorLLM 仅对本调用之后开始的 invoke 生效。
// Python: update_edge_evaluator_llm。
func (r *SymphonyGraphEvolutionRail) UpdateEdgeEvaluatorLLM(llm interfaces.SymphonyLLM) {
	r.updateEdgeEvaluatorLLM(llm)
}

// Uninit 清理（Python uninit）。
func (r *SymphonyGraphEvolutionRail) Uninit(agent agentinterfaces.BaseAgent) error {
	defer func() {
		r.symphonyStatesLock.Lock()
		defer r.symphonyStatesLock.Unlock()
		r.symphonyStates = map[*trajectory.SubscriptionHandle]*symphonyInvokeState{}
		r.pausedSymphonyStates = map[pausedInvokeKey]*symphonyInvokeState{}
	}()
	return r.EvolutionRail.Uninit(agent)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// updateEdgeEvaluatorLLM 内部实现。
func (r *SymphonyGraphEvolutionRail) updateEdgeEvaluatorLLM(llm interfaces.SymphonyLLM) {
	r.edgeEvaluatorLLM = llm
}

// symphonyState 取采集对应状态（Python _state）。
func (r *SymphonyGraphEvolutionRail) symphonyState(capture *invokeCapture) *symphonyInvokeState {
	if capture == nil {
		return nil
	}
	r.symphonyStatesLock.Lock()
	defer r.symphonyStatesLock.Unlock()
	return r.symphonyStates[capture.subscription]
}

// symphonyActiveCapture 判断采集是否仍活跃（Python _active_capture）。
func (r *SymphonyGraphEvolutionRail) symphonyActiveCapture(capture *invokeCapture) bool {
	if capture == nil {
		return false
	}
	r.scopeMu.Lock()
	defer r.scopeMu.Unlock()
	_, exists := r.activeCaptures[capture]
	return exists
}

// routeForCallback 回调路由（Python _route_for_callback）。
// Go 基座为 scope 路由形态：返回 (memberID, teamID, traceID=空)。
func (r *SymphonyGraphEvolutionRail) routeForCallback(cbc *agentinterfaces.AgentCallbackContext) (string, string) {
	return cbcMemberID(cbc), cbcTeamID(cbc)
}

// resolveSymphonyCapture 按 invoke 状态消解回调采集（Python _resolve_capture）。
func (r *SymphonyGraphEvolutionRail) resolveSymphonyCapture(cbc *agentinterfaces.AgentCallbackContext) *invokeCapture {
	sessionID := cbcSessionID(cbc)
	routeMember, routeTeam := r.routeForCallback(cbc)
	r.scopeMu.Lock()
	current := r.currentCapture
	captures := make([]*invokeCapture, 0, len(r.activeCaptures))
	for capture := range r.activeCaptures {
		captures = append(captures, capture)
	}
	r.scopeMu.Unlock()
	if current != nil && r.symphonyActiveCapture(current) && r.symphonyState(current) != nil {
		captures = []*invokeCapture{current}
	} else if current != nil && r.symphonyActiveCapture(current) {
		ordered := []*invokeCapture{current}
		for _, capture := range captures {
			if capture != current {
				ordered = append(ordered, capture)
			}
		}
		captures = ordered
	}
	matches := []*invokeCapture{}
	for _, capture := range captures {
		state := r.symphonyState(capture)
		if state == nil {
			// before_invoke 期：Symphony state 装载前基座 capture 已存在
			if capture == current && r.symphonyActiveCapture(capture) {
				return capture
			}
			continue
		}
		if sessionID != "" && state.sessionID != sessionID {
			continue
		}
		if state.captureMode == sym.CaptureModeTeam {
			if state.teamID != "" && routeTeam != "" && state.teamID != routeTeam {
				continue
			}
		} else if state.memberID != "" && routeMember != "" && state.memberID != routeMember {
			continue
		}
		matches = append(matches, capture)
	}
	unique := []*invokeCapture{}
	for _, capture := range matches {
		duplicated := false
		for _, existing := range unique {
			if existing == capture {
				duplicated = true
				break
			}
		}
		if !duplicated {
			unique = append(unique, capture)
		}
	}
	if len(unique) == 1 {
		return unique[0]
	}
	return nil
}

// lifecycleCapture 只消解可无歧义释放的采集（Python _lifecycle_capture）。
func (r *SymphonyGraphEvolutionRail) lifecycleCapture(
	cbc *agentinterfaces.AgentCallbackContext,
	routedCapture *invokeCapture,
) *invokeCapture {
	current := r.currentCapture
	if r.symphonyActiveCapture(current) {
		return current
	}
	if r.symphonyActiveCapture(routedCapture) {
		return routedCapture
	}
	sessionID := cbcSessionID(cbc)
	if sessionID == "" {
		return nil
	}
	r.scopeMu.Lock()
	captures := make([]*invokeCapture, 0, len(r.activeCaptures))
	for capture := range r.activeCaptures {
		captures = append(captures, capture)
	}
	r.scopeMu.Unlock()
	matches := []*invokeCapture{}
	for _, capture := range captures {
		if state := r.symphonyState(capture); state != nil && state.sessionID == sessionID {
			matches = append(matches, capture)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return nil
}

// cleanupSeed 无读回调对象地定位清理目标（Python _cleanup_seed）。
func (r *SymphonyGraphEvolutionRail) cleanupSeed() *invokeCapture {
	current := r.currentCapture
	if r.symphonyActiveCapture(current) {
		return current
	}
	return nil
}

// OnBeforeInvoke ext 扩展点：建态 + 两 snapshot 冻结（Python _on_before_invoke）。
func (r *SymphonyGraphEvolutionRail) OnBeforeInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	capture := r.currentCapture
	if capture == nil || !r.symphonyActiveCapture(capture) {
		return nil
	}
	routeMember, routeTeam := r.routeForCallback(cbc)
	captureMode := sym.CaptureModeAgent
	if routeTeam != "" {
		captureMode = sym.CaptureModeTeam
	}
	ownerID := routeTeam
	if captureMode == sym.CaptureModeAgent && ownerID == "" {
		ownerID = routeMember
		if ownerID == "" {
			ownerID = capture.memberID
		}
	}
	if resumed := r.claimPausedState(capture.sessionID, captureMode, ownerID, cbc); resumed != nil {
		r.activateResumedState(resumed, captureSessionTraceID(cbc))
		r.symphonyStatesLock.Lock()
		r.symphonyStates[capture.subscription] = resumed
		r.symphonyStatesLock.Unlock()
		return nil
	}
	r.clearPausedScope(capture.sessionID, captureMode, ownerID)
	state := &symphonyInvokeState{
		sessionID:          capture.sessionID,
		memberID:           routeMember,
		teamID:             routeTeam,
		traceID:            captureSessionTraceID(cbc),
		captureMode:        captureMode,
		edgeEvaluatorLLM:   r.edgeEvaluatorLLM,
		edgeSearchMaxDepth: r.edgeSearchMaxDepth,
		originalQuery:      queryFromInputs(cbc),
		activeTraceID:      captureSessionTraceID(cbc),
		traceIds:           nonEmptyList(captureSessionTraceID(cbc)),
		suppressEvolution:  isInteractiveQuery(cbc),
	}
	r.symphonyStatesLock.Lock()
	r.symphonyStates[capture.subscription] = state
	r.symphonyStatesLock.Unlock()
	if r.capabilitySnapshotProvider != nil {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					rememberQuality(state, []map[string]any{{"code": "capability_snapshot_error"}})
				}
			}()
			snapshot := r.capabilitySnapshotProvider.SnapshotCapabilities()
			state.mu.Lock()
			state.capabilitySnapshot = snapshot
			state.mu.Unlock()
		}()
	}
	if r.graphSnapshotProvider != nil {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					rememberQuality(state, []map[string]any{{"code": "graph_snapshot_error"}})
				}
			}()
			value := r.graphSnapshotProvider()
			snapshot := normalizedGraphSnapshot(value)
			state.mu.Lock()
			state.graphSnapshot = snapshot
			state.mu.Unlock()
		}()
	}
	return nil
}

// OnAfterModelCall 空操作（基座已 drain/记录）。
func (r *SymphonyGraphEvolutionRail) OnAfterModelCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterToolCall ext 扩展点：仅拦 compose 拿计划图（Python _on_after_tool_call）。
func (r *SymphonyGraphEvolutionRail) OnAfterToolCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs.ToolName != composeToolName {
		return nil
	}
	capture := r.resolveSymphonyCapture(cbc)
	state := r.symphonyState(capture)
	if state == nil {
		return nil
	}
	plannedGraph, err := readyPlannedGraph(inputs.ToolResult)
	if err != nil {
		if isDepthOrTypeErr(err) {
			rememberQuality(state, []map[string]any{{"code": "planned_graph_invalid"}})
		} else {
			rememberQuality(state, []map[string]any{{"code": "planned_graph_capture_error"}})
		}
		return nil
	}
	if plannedGraph == nil {
		payload := toolPayload(inputs.ToolResult)
		if payload != nil {
			if _, hasPlanned := payload["planned_graph"]; hasPlanned {
				if !isValidNonreadyPlannedGraph(payload) {
					rememberQuality(state, []map[string]any{{"code": "planned_graph_invalid"}})
				}
			}
		}
		return nil
	}
	state.mu.Lock()
	if state.plannedGraph == nil {
		state.plannedGraph = plannedGraph
	}
	state.mu.Unlock()
	return nil
}

// OnAfterTaskIteration 空操作。
func (r *SymphonyGraphEvolutionRail) OnAfterTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterInvoke ext 扩展点：drain → 投影 → 日志 → 暂停判定（Python _on_after_invoke
// 与 after_invoke 主体；触发判定进 AllowEvolutionTrigger，D-16.7-2）。
func (r *SymphonyGraphEvolutionRail) OnAfterInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	capture := r.resolveSymphonyCapture(cbc)
	if capture == nil {
		capture = r.lifecycleCapture(cbc, nil)
	}
	if capture == nil {
		return nil
	}
	state := r.symphonyState(capture)
	if state == nil {
		return nil
	}
	// Python: self._drain_for_hook(ctx, capture=lifecycle_capture)（默认无类别）
	r.drainForHookWithCategory(ctx, cbc, capture, "")
	projected := r.projectStateTrajectory(capture, state)
	r.logAfterInvokeSummary(state)
	// Python: suppress_evolution or cancelled/error → return
	if state.suppressEvolution || isCancelledOrErrorResult(cbc) {
		return nil
	}
	// Python: interrupt → pause
	if isInterruptResult(cbc) {
		r.pauseInterruptState(state, cbc)
	}
	_ = projected
	return nil
}

// AllowEvolutionTrigger 演化触发门（Python _allow_evolution_trigger +
// after_invoke 内 suppress/cancelled/interrupt 三分支的门控合并，D-16.7-2）。
func (r *SymphonyGraphEvolutionRail) AllowEvolutionTrigger(trigger EvolutionTriggerPoint, cbc *agentinterfaces.AgentCallbackContext) bool {
	if r.submitEvolution == nil && r.inputConsumer == nil {
		logger.Warn(logComponent).Msg("DBG gate no submitter")
		return false
	}
	capture := r.resolveSymphonyCapture(cbc)
	state := r.symphonyState(capture)
	if state == nil {
		return false
	}
	if state.suppressEvolution || isCancelledOrErrorResult(cbc) {
		return false
	}
	if isInterruptResult(cbc) {
		return false
	}
	return true
}

// SnapshotForEvolution 同步捕获 prepared（D-16.7-2 缝：Python _prepare_evolution_input
// 的 Go 承载——cbc 仍活跃时从 state 构建 prepared 并暂存）。
func (r *SymphonyGraphEvolutionRail) SnapshotForEvolution(
	ctx context.Context,
	traj *trajectory.Trajectory,
	cbc *agentinterfaces.AgentCallbackContext,
) *EvolutionSnapshot {
	prepared := r.prepareEvolutionInput(cbc)
	if prepared == nil {
		return nil
	}
	r.pendingPreparedLock.Lock()
	r.pendingPrepared = prepared
	r.pendingPreparedLock.Unlock()
	return &EvolutionSnapshot{
		Trajectory: prepared.Trajectory,
		SessionID:  prepared.SessionID,
	}
}

// RunEvolution 执行演化（Python run_evolution：候选→判决→组装→提交）。
func (r *SymphonyGraphEvolutionRail) RunEvolution(ctx context.Context, traj *trajectory.Trajectory, snapshot *EvolutionSnapshot) error {
	r.pendingPreparedLock.Lock()
	prepared := r.pendingPrepared
	r.pendingPrepared = nil
	r.pendingPreparedLock.Unlock()
	if prepared == nil {
		return nil
	}
	if r.inputConsumer != nil {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					logger.Warn(logComponent).Msg("SymphonyGraphEvolutionRail input consumer failed")
				}
			}()
			r.inputConsumer(ctx, detachPreparedInput(prepared))
		}()
	}
	if r.submitEvolution == nil {
		return nil
	}
	// Python: 候选探测（probe limit）+ 截断旗标
	candidatesProbe := BuildSymphonyEdgeCandidates(
		prepared.ExecutionFragments,
		prepared.ExecutionContinuities,
		prepared.PlannedGraph,
		prepared.EdgeSearchMaxDepth,
		candidateProbeLimit,
		prepared.InterruptContinuations,
	)
	candidateTruncated := len(candidatesProbe) > maxEdgeCandidates
	candidates := candidatesProbe
	if len(candidates) > maxEdgeCandidates {
		candidates = candidates[:maxEdgeCandidates]
	}
	decisions := BuildModelEdgeDecisions(candidates)
	decisions = EvaluateSymphonyEdgeCandidates(ctx, prepared.EdgeEvaluatorLLM, prepared.Query,
		candidates, decisions, BuildEdgeSummaries(candidates, prepared.ExecutionContinuities))
	flags := map[string]struct{}{}
	for _, flag := range prepared.QualityFlags {
		flags[flag] = struct{}{}
	}
	if candidateTruncated {
		flags["edge_candidates_truncated"] = struct{}{}
	}
	sortedFlags := make([]string, 0, len(flags))
	for flag := range flags {
		sortedFlags = append(sortedFlags, flag)
	}
	sort.Strings(sortedFlags)
	traceIds := prepared.TraceIds
	if len(traceIds) == 0 {
		traceIds = orderedTraceIds(prepared.TraceID, prepared.ExecutionFragments)
	}
	executionGraph := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID:                prepared.TraceID,
		Query:                  prepared.Query,
		Outcome:                prepared.Outcome,
		Reason:                 prepared.Reason,
		Candidates:             candidates,
		Decisions:              decisions,
		CapabilitySnapshot:     prepared.CapabilitySnapshot,
		GraphSnapshot:          graphSnapshotAny(prepared.GraphSnapshot),
		QualityFlags:           sortedFlags,
		TraceIds:               traceIds,
		InterruptContinuations: prepared.InterruptContinuations,
	})
	plannedGraph := prepared.PlannedGraph
	if _, err := CanonicalGraphPair(plannedGraph, executionGraph); err != nil {
		logger.Warn(logComponent).Msg("SymphonyGraphEvolutionRail invalid planned graph omitted")
		if _, fallbackErr := CanonicalGraphPair(nil, executionGraph); fallbackErr != nil {
			logger.Warn(logComponent).Msg("SymphonyGraphEvolutionRail graph submission build failed")
			return nil
		}
		plannedGraph = nil
	}
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				logger.Warn(logComponent).Msg("SymphonyGraphEvolutionRail evolution submission failed")
			}
		}()
		if err := r.submitEvolution.SubmitEvolution(ctx, plannedGraph, executionGraph,
			prepared.SessionID, prepared.CaptureMode); err != nil {
			logger.Warn(logComponent).Msg("SymphonyGraphEvolutionRail evolution submission failed")
		}
	}()
	return nil
}

// dbgSnapshotCalls / dbgRunCalls 调试计数器（临时）。
var dbgSnapshotCalls, dbgRunCalls, dbgGateCalls int

// GetEvolutionTotalTimeoutSecs 沿基座默认（无独立超时配置）。
func (r *SymphonyGraphEvolutionRail) GetEvolutionTotalTimeoutSecs() float64 { return 0 }

// ClaimPausedStateForTest 暂停态认领（测试/装配诊断用，语义同 claimPausedState）。
func (r *SymphonyGraphEvolutionRail) ClaimPausedStateForTest(
	sessionID, captureMode, ownerID string, cbc *agentinterfaces.AgentCallbackContext,
) *symphonyInvokeState {
	return r.claimPausedState(sessionID, captureMode, ownerID, cbc)
}

// PendingPausedStatesForTest 暂停态表只读视图（测试断言用）。
func (r *SymphonyGraphEvolutionRail) PendingPausedStatesForTest() map[pausedInvokeKey]*symphonyInvokeState {
	r.symphonyStatesLock.Lock()
	defer r.symphonyStatesLock.Unlock()
	view := map[pausedInvokeKey]*symphonyInvokeState{}
	for key, state := range r.pausedSymphonyStates {
		view[key] = state
	}
	return view
}

// drainForHookWithCapture Symphony 版 drain 事务（Python _drain_for_hook 覆写）。
func (r *SymphonyGraphEvolutionRail) drainForHookWithCapture(
	ctx context.Context,
	cbc *agentinterfaces.AgentCallbackContext,
	capture *invokeCapture,
) {
	r.drainForHookWithCategory(ctx, cbc, capture, "tool")
}

// drainForHookWithCategory 类别参数化的 drain 事务（Python required_category 形参）。
func (r *SymphonyGraphEvolutionRail) drainForHookWithCategory(
	ctx context.Context,
	cbc *agentinterfaces.AgentCallbackContext,
	capture *invokeCapture,
	requiredCategory string,
) {
	state := r.symphonyState(capture)
	if capture == nil || state == nil {
		return
	}
	window, increment, issues, _ := r.drainForHook(capture, requiredCategory, true)
	typedToolCallback := true
	if inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs); ok {
		_ = inputs
	} else {
		typedToolCallback = false
	}
	if typedToolCallback && increment != nil && len(issues) == 0 {
		r.rememberPendingToolTokens(state, increment)
	}
	if typedToolCallback && (len(issues) == 0 || onlyMissingRequiredSpan(issues)) {
		claimed := r.claimPendingToolToken(state, cbc)
		if claimed && onlyMissingRequiredSpan(issues) {
			if increment != nil {
				if _, err := r.mergeIncrement(capture, increment); err == nil {
					r.recordStateIncrement(capture, state, increment)
				}
			}
			return
		}
		if !claimed && len(issues) == 0 {
			issues = []map[string]any{{"code": "missing_required_span", "category": "tool"}}
		}
	}
	if len(issues) > 0 {
		rememberQuality(state, issues)
		state.mu.Lock()
		if len(state.increments) > 0 {
			state.continuityBreakPending = true
		}
		state.mu.Unlock()
	}
	_ = window
}

// rememberPendingToolTokens 登记 pending 工具 token（Python _remember_pending_tool_tokens）。
func (r *SymphonyGraphEvolutionRail) rememberPendingToolTokens(state *symphonyInvokeState, increment *trajectory.Trajectory) {
	tokens := []capturedToolToken{}
	for _, span := range trajectory.IterSpans(increment.ToOTLP()) {
		if trajectory.SpanCategory(span) != "tool" {
			continue
		}
		call := trajectory.ReadToolCall(span)
		callID := strings.TrimSpace(stringText(spanAttributes(span)[obs.GenAIToolCallID]))
		toolName := strings.TrimSpace(stringText(pyOrEmpty(call["name"])))
		if callID != "" || toolName != "" {
			tokens = append(tokens, capturedToolToken{callID: callID, hasCallID: callID != "", toolName: toolName})
		}
	}
	if len(tokens) == 0 {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.pendingToolTokens = append(state.pendingToolTokens, tokens...)
	limit := r.maxTrajectorySteps
	if limit > 0 && len(state.pendingToolTokens) > limit {
		discarded := len(state.pendingToolTokens) - limit
		state.pendingToolTokens = state.pendingToolTokens[discarded:]
		state.discardedPendingToolCallbacks += discarded
		if !containsString(state.qualityCodes, "truncated_trace") {
			state.qualityCodes = append(state.qualityCodes, "truncated_trace")
		}
	}
}

// claimPendingToolToken 认领 pending token（Python _claim_pending_tool_token）。
func (r *SymphonyGraphEvolutionRail) claimPendingToolToken(state *symphonyInvokeState, cbc *agentinterfaces.AgentCallbackContext) bool {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return false
	}
	callbackID := ""
	if inputs.ToolCall != nil {
		callbackID = strings.TrimSpace(stringText(pyOrEmpty(inputs.ToolCall.ID)))
	}
	toolName := strings.TrimSpace(inputs.ToolName)
	state.mu.Lock()
	defer state.mu.Unlock()
	if callbackID != "" {
		for index, token := range state.pendingToolTokens {
			if token.hasCallID && token.callID == callbackID {
				state.pendingToolTokens = append(state.pendingToolTokens[:index], state.pendingToolTokens[index+1:]...)
				return true
			}
		}
		// 精确 ID token 保留给真实回调；仅当捕获 span 无 ID 时才允许名字回退
		for index, token := range state.pendingToolTokens {
			if !token.hasCallID && toolName != "" && token.toolName == toolName {
				state.pendingToolTokens = append(state.pendingToolTokens[:index], state.pendingToolTokens[index+1:]...)
				return true
			}
		}
	} else if toolName != "" {
		for index, token := range state.pendingToolTokens {
			if token.toolName == toolName {
				state.pendingToolTokens = append(state.pendingToolTokens[:index], state.pendingToolTokens[index+1:]...)
				return true
			}
		}
	}
	if state.discardedPendingToolCallbacks > 0 {
		state.discardedPendingToolCallbacks--
		return true
	}
	return false
}

// recordStateIncrement invoke 私有增量登记（Python _merge_clean_increment 覆写体）。
func (r *SymphonyGraphEvolutionRail) recordStateIncrement(
	capture *invokeCapture,
	state *symphonyInvokeState,
	increment *trajectory.Trajectory,
) {
	if state == nil || increment == nil {
		return
	}
	detached, err := trajectory.FromOTLP(increment.ToOTLP())
	if err != nil {
		return
	}
	// 事件随其描述的工作一起走，不占 span 预算（与共享干净窗口一致）
	detachedSpanCount := 0
	for _, span := range trajectory.IterSpans(detached.ToOTLP()) {
		if !trajectory.IsTrajectoryEventSpan(span) {
			detachedSpanCount++
		}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.continuityBreakPending {
		if len(state.increments) > 0 {
			state.currentContinuityIndex++
		}
		state.continuityBreakPending = false
	}
	state.increments = append(state.increments, detached)
	state.incrementContinuities = append(state.incrementContinuities, state.currentContinuityIndex)
	state.incrementSpanCounts = append(state.incrementSpanCounts, detachedSpanCount)
	state.spanCount += detachedSpanCount
	r.trimPrivateHistory(state)
}

// trimPrivateHistory invoke 私有源与共享干净窗口同界（Python _trim_private_history）。
func (r *SymphonyGraphEvolutionRail) trimPrivateHistory(state *symphonyInvokeState) {
	limit := r.maxTrajectorySteps
	if limit <= 0 || state.spanCount <= limit {
		return
	}
	overflow := state.spanCount - limit
	for overflow > 0 && len(state.increments) > 0 {
		oldestCount := state.incrementSpanCounts[0]
		if oldestCount <= overflow {
			dropped := state.increments[0]
			state.increments = state.increments[1:]
			state.incrementContinuities = state.incrementContinuities[1:]
			state.incrementSpanCounts = state.incrementSpanCounts[1:]
			state.spanCount -= oldestCount
			overflow -= oldestCount
			if len(state.increments) > 0 {
				// 新头可能把窗口增量套在被丢弃增量建的窗口上；重述该基
				merged, err := trajectory.MergeTrajectories(dropped.ToOTLP(), state.increments[0].ToOTLP())
				if err == nil {
					state.increments[0] = merged
				}
			}
			continue
		}
		retainedCount := oldestCount - overflow
		trimmed, err := trajectory.TrimTrajectory(state.increments[0].ToOTLP(), retainedCount, nil, nil, nil)
		if err == nil {
			state.increments[0] = trimmed
		}
		state.incrementSpanCounts[0] = retainedCount
		state.spanCount -= overflow
		overflow = 0
	}
	if !containsString(state.qualityCodes, "truncated_trace") {
		state.qualityCodes = append(state.qualityCodes, "truncated_trace")
	}
}

// projectStateTrajectory 投影 invoke 局部轨迹（Python _project_state_trajectory）。
func (r *SymphonyGraphEvolutionRail) projectStateTrajectory(capture *invokeCapture, state *symphonyInvokeState) *trajectory.Trajectory {
	if capture == nil {
		return nil
	}
	state.mu.Lock()
	increments := append([]*trajectory.Trajectory{}, state.increments...)
	state.mu.Unlock()
	if len(increments) == 0 {
		// 无私有增量时回退基座 scope 窗口（D-16.7-2：Go 基座 AfterInvoke
		// 的 drain 已并入 scope_windows，symphony 私有增量仅在质量断开链生效）
		window, err := r.projectScopeWindow(capture)
		if err != nil || window == nil {
			return nil
		}
		return window
	}
	payloads := make([]any, 0, len(increments))
	for _, increment := range increments {
		payloads = append(payloads, increment.ToOTLP())
	}
	merged, err := trajectory.MergeTrajectories(payloads...)
	if err != nil {
		return nil
	}
	return merged
}

// projectStateContinuities 投影续跑段（Python _project_state_continuities）。
func (r *SymphonyGraphEvolutionRail) projectStateContinuities(capture *invokeCapture, state *symphonyInvokeState) []SymphonyContinuity {
	state.mu.Lock()
	continuities := append([]int{}, state.incrementContinuities...)
	increments := append([]*trajectory.Trajectory{}, state.increments...)
	state.mu.Unlock()
	grouped := map[int][]*trajectory.Trajectory{}
	order := []int{}
	for idx, continuity := range continuities {
		if _, exists := grouped[continuity]; !exists {
			order = append(order, continuity)
		}
		grouped[continuity] = append(grouped[continuity], increments[idx])
	}
	result := []SymphonyContinuity{}
	for _, continuity := range order {
		incrementGroup := grouped[continuity]
		payloads := make([]any, 0, len(incrementGroup))
		for _, increment := range incrementGroup {
			payloads = append(payloads, increment.ToOTLP())
		}
		merged, err := trajectory.MergeTrajectories(payloads...)
		if err != nil {
			continue
		}
		result = append(result, SymphonyContinuity{Index: continuity, Trajectory: merged})
	}
	if len(result) == 0 {
		// 无断开记录时整体为单一续跑段（D-16.7-2 scope 窗口回退）
		if window, err := r.projectScopeWindow(capture); err == nil && window != nil {
			result = append(result, SymphonyContinuity{Index: 0, Trajectory: window})
		}
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Index < result[j].Index })
	return result
}

// logAfterInvokeSummary invoke 汇总日志（Python _on_after_invoke 日志一比一）。
func (r *SymphonyGraphEvolutionRail) logAfterInvokeSummary(state *symphonyInvokeState) {
	state.mu.Lock()
	cleanSpans := state.spanCount
	issues := append([]string{}, state.qualityCodes...)
	plannedReady := state.plannedGraph != nil
	traceID := state.traceID
	state.mu.Unlock()
	if traceID == "" {
		traceID = "unknown"
	}
	joined := strings.Join(issues, ",")
	if joined == "" {
		joined = "none"
	}
	logger.Info(logComponent).
		Str("scope", state.captureMode).
		Str("session", state.sessionID).
		Str("root_trace_id", traceID).
		Int("clean_spans", cleanSpans).
		Bool("planned_graph_ready", plannedReady).
		Str("quality_issue_codes", joined).
		Msg("[SymphonyGraphEvolutionRail] trace summary")
}

// claimPausedState 认领唯一组件匹配的暂停态（Python _claim_paused_state）。
func (r *SymphonyGraphEvolutionRail) claimPausedState(
	sessionID, captureMode, ownerID string,
	cbc *agentinterfaces.AgentCallbackContext,
) *symphonyInvokeState {
	componentIDs := interactiveComponentIDs(cbc)
	r.symphonyStatesLock.Lock()
	defer r.symphonyStatesLock.Unlock()
	matches := []*symphonyInvokeState{}
	for key, state := range r.pausedSymphonyStates {
		if key.sessionID != sessionID {
			continue
		}
		if key.captureMode != captureMode || key.ownerID != ownerID {
			continue
		}
		if containsString(componentIDs, key.componentID) {
			matches = append(matches, state)
		}
	}
	if len(componentIDs) != 1 || len(matches) != 1 {
		// 非法或歧义应答不能挂到暂停任务上：宁可丢弃同域 pending 也不猜
		r.clearPausedScopeLocked(sessionID, captureMode, ownerID)
		return nil
	}
	state := matches[0]
	r.removePausedStateLocked(state)
	return state
}

// activateResumedState 恢复态激活（Python _activate_resumed_state）。
func (r *SymphonyGraphEvolutionRail) activateResumedState(state *symphonyInvokeState, traceID string) {
	state.mu.Lock()
	defer state.mu.Unlock()
	previousTraceID := state.activeTraceID
	previousSegmentIndex := len(state.traceIds) - 1
	if traceID != "" && !containsString(state.traceIds, traceID) {
		state.traceIds = append(state.traceIds, traceID)
	}
	if previousTraceID != "" && traceID != "" && previousTraceID != traceID {
		continuation := SymphonyInterruptContinuation{
			SourceTraceID:      previousTraceID,
			TargetTraceID:      traceID,
			ContinuityIndex:    state.currentContinuityIndex,
			SourceSegmentIndex: previousSegmentIndex,
			TargetSegmentIndex: len(state.traceIds) - 1,
			TraceIDs:           append([]string{}, state.traceIds...),
		}
		state.interruptContinuations = append(state.interruptContinuations, continuation)
	}
	state.activeTraceID = traceID
	state.suppressEvolution = false
}

// clearPausedScope 清空同域暂停态（Python _clear_paused_scope）。
func (r *SymphonyGraphEvolutionRail) clearPausedScope(sessionID, captureMode, ownerID string) {
	r.symphonyStatesLock.Lock()
	defer r.symphonyStatesLock.Unlock()
	r.clearPausedScopeLocked(sessionID, captureMode, ownerID)
}

// clearPausedScopeLocked 锁内清空。
func (r *SymphonyGraphEvolutionRail) clearPausedScopeLocked(sessionID, captureMode, ownerID string) {
	for key := range r.pausedSymphonyStates {
		if key.sessionID == sessionID && key.captureMode == captureMode && key.ownerID == ownerID {
			delete(r.pausedSymphonyStates, key)
		}
	}
}

// removePausedStateLocked 锁内摘除指定态。
func (r *SymphonyGraphEvolutionRail) removePausedStateLocked(state *symphonyInvokeState) {
	for key, existing := range r.pausedSymphonyStates {
		if existing == state {
			delete(r.pausedSymphonyStates, key)
		}
	}
}

// pauseInterruptState 只在显式中断组件 ID 下存已排空 invoke（Python _pause_interrupt_state）。
func (r *SymphonyGraphEvolutionRail) pauseInterruptState(state *symphonyInvokeState, cbc *agentinterfaces.AgentCallbackContext) {
	componentIDs := interruptComponentIDs(cbc)
	ownerID := state.teamID
	if state.captureMode != sym.CaptureModeTeam {
		ownerID = state.memberID
	}
	if len(componentIDs) == 0 || ownerID == "" {
		return
	}
	keys := []pausedInvokeKey{}
	for _, componentID := range componentIDs {
		keys = append(keys, pausedInvokeKey{
			sessionID: state.sessionID, captureMode: state.captureMode,
			ownerID: ownerID, componentID: componentID,
		})
	}
	r.symphonyStatesLock.Lock()
	defer r.symphonyStatesLock.Unlock()
	// 并发冲突可能在生命周期外层检查后、本锁获取前作废本态
	if state.suppressEvolution {
		return
	}
	// 不覆写已悬挂的精确键：那会把可见冲突变成任意恢复目标
	for _, key := range keys {
		if existing, occupied := r.pausedSymphonyStates[key]; occupied && existing != state {
			r.clearPausedScopeLocked(state.sessionID, state.captureMode, ownerID)
			// 重叠 invoke 一并作废：第三次完成不得在首次冲突清理后重建键
			for _, active := range r.symphonyStates {
				activeOwner := active.teamID
				if active.captureMode != sym.CaptureModeTeam {
					activeOwner = active.memberID
				}
				if active.sessionID == state.sessionID &&
					active.captureMode == state.captureMode && activeOwner == ownerID {
					active.mu.Lock()
					active.suppressEvolution = true
					active.mu.Unlock()
				}
			}
			return
		}
	}
	r.removePausedStateLocked(state)
	for _, key := range keys {
		r.pausedSymphonyStates[key] = state
	}
}

// prepareEvolutionInput 构建 prepared（Python _prepare_evolution_input）。
func (r *SymphonyGraphEvolutionRail) prepareEvolutionInput(cbc *agentinterfaces.AgentCallbackContext) *SymphonyGraphEvolutionInput {
	capture := r.resolveSymphonyCapture(cbc)
	state := r.symphonyState(capture)
	if capture == nil || state == nil {
		return nil
	}
	invokeTrajectory := r.projectStateTrajectory(capture, state)
	if invokeTrajectory == nil {
		return nil
	}
	continuities := r.projectStateContinuities(capture, state)
	teamMembersOnly := state.captureMode == sym.CaptureModeTeam
	fragments := []SymphonyExecutionFragment{}
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				rememberQuality(state, []map[string]any{{"code": "execution_fragment_projection_error"}})
				fragments = nil
			}
		}()
		fragments = ProjectSymphonyExecutionFragments(continuities, teamMembersOnly)
	}()
	messages := []map[string]any{}
	if projected, err := trajectory.TrajectoryToMessages(invokeTrajectory, trajectory.DefaultEvolutionMessageFields, true); err == nil {
		messages = projected
	}
	_, outcome, reason := invokeResultContract(cbc)
	state.mu.Lock()
	plannedGraph := state.plannedGraph
	snapshot := append([]CapabilityIdentity{}, state.capabilitySnapshot...)
	graphSnapshot := state.graphSnapshot
	quality := append([]string{}, state.qualityCodes...)
	llm := state.edgeEvaluatorLLM
	depth := state.edgeSearchMaxDepth
	traceID := state.traceID
	interruptContinuations := append([]SymphonyInterruptContinuation{}, state.interruptContinuations...)
	traceIds := append([]string{}, state.traceIds...)
	query := state.originalQuery
	sessionID := state.sessionID
	captureMode := state.captureMode
	state.mu.Unlock()
	if traceID == "" {
		traceID = firstFragmentTrace(fragments)
	}
	if traceID == "" {
		traceID = "unknown"
	}
	input, err := NewSymphonyGraphEvolutionInput(SymphonyGraphEvolutionInput{
		Trajectory:             invokeTrajectory,
		Messages:               messages,
		PlannedGraph:           plannedGraph,
		ExecutionFragments:     fragments,
		ExecutionContinuities:  continuities,
		InterruptContinuations: interruptContinuations,
		TraceIds:               traceIds,
		CapabilitySnapshot:     snapshot,
		GraphSnapshot:          graphSnapshot,
		Query:                  query,
		Outcome:                outcome,
		Reason:                 reason,
		TraceID:                traceID,
		SessionID:              sessionID,
		CaptureMode:            captureMode,
		QualityFlags:           quality,
		EdgeEvaluatorLLM:       llm,
		EdgeSearchMaxDepth:     depth,
	})
	if err != nil {
		return nil
	}
	return input
}

// ──────────────────────────── 模块级函数 ────────────────────────────

// toolPayload 工具结果负载（Python _tool_payload）。
func toolPayload(toolResult any) map[string]any {
	if mapping, ok := toolResult.(map[string]any); ok {
		return mapping
	}
	if wrapper, ok := toolResult.(interface{ GetData() map[string]any }); ok {
		if data := wrapper.GetData(); data != nil {
			return data
		}
	}
	return nil
}

// readyPlannedGraph 首个 ready 计划图（Python _ready_planned_graph）。
// 失败返回 (nil, err)。
func readyPlannedGraph(toolResult any) (map[string]any, error) {
	if successer, ok := toolResult.(interface{ GetSuccess() bool }); ok && !successer.GetSuccess() {
		return nil, nil
	}
	payload := toolPayload(toolResult)
	if payload == nil {
		return nil, nil
	}
	if success, present := payload["success"]; present {
		if successBool, isBool := success.(bool); isBool && !successBool {
			return nil, nil
		}
	}
	plannedGraph, ok := payload["planned_graph"].(map[string]any)
	if !ok {
		return nil, nil
	}
	graph, ok := plannedGraph["graph"].(map[string]any)
	if !ok {
		return nil, nil
	}
	graphType, _ := graph["type"].(string)
	directed, _ := graph["directed"].(bool)
	metadata, _ := graph["metadata"].(map[string]any)
	if graphType != "planned_graph" || !directed {
		return nil, nil
	}
	if metadata == nil || stringText(pyOrEmpty(metadata["status"])) != "ready" {
		return nil, nil
	}
	if !isMappingValue(graph["nodes"]) {
		return nil, nil
	}
	if !isListValue(graph["edges"]) {
		return nil, nil
	}
	// detached = deepcopy(planned_graph)（Python 同名语义）：Go 服务侧构造的
	// 计划图节点/边可能是 map[string]map[string]any 等强类型形态，JSON 往转
	// 深拷贝顺带归一为 map[string]any/[]any（D-16.7-6）。
	detached := jsonDeepCopy(plannedGraph)
	detachedMap, ok := detached.(map[string]any)
	if !ok {
		return nil, nil
	}
	// 校验对：计划图必须能通过 canonical 对校验（deepcopy 后验证）
	validationExecution := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "planned-graph-capture-validation", Query: "", Outcome: "success",
	})
	if _, err := CanonicalGraphPair(detachedMap, validationExecution); err != nil {
		return nil, err
	}
	return detachedMap, nil
}

// jsonDeepCopy JSON 往转深拷贝（等价 Python deepcopy 的 JSON 值语义）。
func jsonDeepCopy(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return value
	}
	return decoded
}

// isMappingValue 字符串键映射判定（Python isinstance(Mapping)——服务侧构造
// 的节点表可能是 map[string]map[string]any 等强类型形态，D-16.7-6 实证修复）。
func isMappingValue(value any) bool {
	if _, ok := value.(map[string]any); ok {
		return true
	}
	mappingType := reflect.TypeOf(value)
	return mappingType != nil && mappingType.Kind() == reflect.Map &&
		mappingType.Key().Kind() == reflect.String
}

// isListValue 列表判定（Python isinstance(list)——同上接受强类型切片）。
func isListValue(value any) bool {
	if _, ok := value.([]any); ok {
		return true
	}
	listType := reflect.TypeOf(value)
	return listType != nil && listType.Kind() == reflect.Slice
}

// isValidNonreadyPlannedGraph 非 ready 计划图形状校验（Python _is_valid_nonready_planned_graph）。
func isValidNonreadyPlannedGraph(payload map[string]any) bool {
	plannedGraph, ok := payload["planned_graph"].(map[string]any)
	if !ok {
		return false
	}
	graph, ok := plannedGraph["graph"].(map[string]any)
	if !ok {
		return false
	}
	metadata, ok := graph["metadata"].(map[string]any)
	if !ok {
		return false
	}
	status := stringText(pyOrEmpty(metadata["status"]))
	if status != "needs_input" && status != "no_plan" {
		return false
	}
	candidate := deepCopyMap(plannedGraph)
	candidateGraph := candidate["graph"].(map[string]any)
	candidateGraph["metadata"].(map[string]any)["status"] = "ready"
	validationExecution := BuildSymphonyExecutionGraph(ExecutionGraphParams{
		TraceID: "planned-graph-capture-validation", Query: "", Outcome: "success",
	})
	_, err := CanonicalGraphPair(candidate, validationExecution)
	return err == nil
}

// isDepthOrTypeErr 判定是否计划图形状/深度类错误（对应 Python
// (TypeError, ValueError, RecursionError) 分支）。
func isDepthOrTypeErr(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return strings.Contains(text, "must") || strings.Contains(text, "nesting") ||
		strings.Contains(text, "circular") || strings.Contains(text, "invalid")
}

// isStructuredToolPayload 严格 JSON 或 Python 字面量（Go 侧仅 JSON；
// ast.literal_eval 属语言边界，偏差 D-16.7-2）。
// Python: _is_structured_tool_payload。
func isStructuredToolPayload(value string) bool {
	var decoded any
	if err := json.Unmarshal([]byte(value), &decoded); err == nil {
		switch decoded.(type) {
		case map[string]any, []any:
			return true
		}
		return false
	}
	return false
}

// onlyMissingRequiredSpan 全部 issue 均为 missing_required_span。
// Python: _only_missing_required_span。
func onlyMissingRequiredSpan(issues []map[string]any) bool {
	if len(issues) == 0 {
		return false
	}
	for _, issue := range issues {
		if stringText(pyOrEmpty(issue["code"])) != "missing_required_span" {
			return false
		}
	}
	return true
}

// isSpanlessFrameworkTool 无 span 框架工具（compose）。
// Python: _is_spanless_framework_tool。
func isSpanlessFrameworkTool(cbc *agentinterfaces.AgentCallbackContext) bool {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	return ok && inputs.ToolName == composeToolName
}

// toolCallIDOf 工具调用 ID（Python _tool_call_id）。
func toolCallIDOf(toolCall *llmschema.ToolCall) string {
	if toolCall == nil {
		return ""
	}
	return strings.TrimSpace(stringText(pyOrEmpty(toolCall.ID)))
}

// invokeResultContract invoke 结果契约（Python _invoke_result_contract）。
// 返回 (query, outcome, reason)。
func invokeResultContract(cbc *agentinterfaces.AgentCallbackContext) (string, string, string) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	if !ok {
		return "", "partial", "invoke_result_unverified"
	}
	queryText := ""
	if query, isString := any(inputs.Query).(string); isString {
		queryText = query
	}
	result := inputs.Result
	if result == nil {
		return queryText, "partial", "invoke_result_unverified"
	}
	status := strings.ToLower(stringText(pyOrEmpty(result["status"])))
	resultType := strings.ToLower(stringText(pyOrEmpty(result["result_type"])))
	if success, isBool := result["success"].(bool); isBool && !success {
		return queryText, "failed", "invoke_result_failed"
	}
	if containsString([]string{"failed", "failure", "error"}, status) || resultType == "error" {
		return queryText, "failed", "invoke_result_failed"
	}
	if status == "partial" {
		return queryText, "partial", "invoke_result_partial"
	}
	if success, isBool := result["success"].(bool); isBool && success ||
		containsString([]string{"success", "succeeded", "completed"}, status) || resultType == "answer" {
		return queryText, "success", ""
	}
	return queryText, "partial", "invoke_result_unverified"
}

// queryFromInputs 原始查询提取（Python _query_from_inputs）。
func queryFromInputs(cbc *agentinterfaces.AgentCallbackContext) string {
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok {
		if query, isString := any(inputs.Query).(string); isString {
			return query
		}
	}
	return ""
}

// isInteractiveQuery 查询是否交互输入（Python isinstance(query, InteractiveInput)）。
func isInteractiveQuery(cbc *agentinterfaces.AgentCallbackContext) bool {
	inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	if !ok {
		return false
	}
	_, isInteractive := any(inputs.Query).(*interaction.InteractiveInput)
	return isInteractive
}

// captureSessionTraceID 回调当前轨迹标识（Go 基座无 ctxvar trace；
// 以 ModelContext/会话侧当前 trace 为源，缺省空串，D-16.7-2）。
func captureSessionTraceID(cbc *agentinterfaces.AgentCallbackContext) string {
	return cbcTraceID(cbc)
}

// isInterruptResult 结果是否中断（Python _is_interrupt_result）。
func isInterruptResult(cbc *agentinterfaces.AgentCallbackContext) bool {
	inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	if !ok {
		return false
	}
	return strings.ToLower(stringText(pyOrEmpty(inputs.Result["result_type"]))) == "interrupt"
}

// interruptComponentIds 中断组件 ID（Python _interrupt_component_ids）。
func interruptComponentIds(result map[string]any) []string {
	if strings.ToLower(stringText(pyOrEmpty(result["result_type"]))) != "interrupt" {
		return nil
	}
	componentPresent, componentIDs := normalizedInterruptIds(result, "component_ids")
	interruptPresent, interruptIds := normalizedInterruptIds(result, "interrupt_ids")
	if !componentPresent && !interruptPresent {
		return nil
	}
	if componentIDs == nil || interruptIds == nil {
		// 显式提供的畸形别名绝不能被另一字段掩盖
		return nil
	}
	if componentPresent && interruptPresent {
		if sliceEqual(componentIDs, interruptIds) {
			return componentIDs
		}
		return nil
	}
	if componentPresent {
		return componentIDs
	}
	return interruptIds
}

// interruptComponentIDs 回调形态包装。
func interruptComponentIDs(cbc *agentinterfaces.AgentCallbackContext) []string {
	inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	if !ok {
		return nil
	}
	return interruptComponentIds(inputs.Result)
}

// normalizedInterruptIds 别名字段归一（Python _normalized_interrupt_ids）。
// 返回 (present, ids)；畸形 → (true, nil)。
func normalizedInterruptIds(result map[string]any, fieldName string) (bool, []string) {
	if _, present := result[fieldName]; !present {
		// 缺省字段：present=false 且 ids 非 nil 空表（Python (False, ())）
		return false, []string{}
	}
	rawList, isList := result[fieldName].([]any)
	if !isList {
		return true, nil
	}
	normalized := []string{}
	for _, item := range rawList {
		text := strings.TrimSpace(stringText(pyOrEmpty(item)))
		if text == "" {
			return true, nil
		}
		normalized = append(normalized, text)
	}
	if len(normalized) == 0 {
		return true, nil
	}
	seen := map[string]struct{}{}
	for _, value := range normalized {
		if _, duplicated := seen[value]; duplicated {
			return true, nil
		}
		seen[value] = struct{}{}
	}
	return true, normalized
}

// interactiveComponentIDs 交互输入的组件 ID（Python _interactive_component_ids）。
func interactiveComponentIDs(cbc *agentinterfaces.AgentCallbackContext) []string {
	inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	if !ok {
		return nil
	}
	interactive, isInteractive := any(inputs.Query).(*interaction.InteractiveInput)
	if !isInteractive {
		return nil
	}
	userInputs := interactive.UserInputs
	if userInputs == nil {
		return nil
	}
	values := []string{}
	seen := map[string]struct{}{}
	for key := range userInputs {
		text := strings.TrimSpace(key)
		if text == "" {
			return nil
		}
		if _, duplicated := seen[text]; duplicated {
			return nil
		}
		seen[text] = struct{}{}
		values = append(values, text)
	}
	return values
}

// isCancelledOrErrorResult 结果为取消或错误（Python _is_cancelled_or_error_result）。
func isCancelledOrErrorResult(cbc *agentinterfaces.AgentCallbackContext) bool {
	inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	if !ok {
		return false
	}
	result := inputs.Result
	if result == nil {
		return false
	}
	status := strings.ToLower(stringText(pyOrEmpty(result["status"])))
	resultType := strings.ToLower(stringText(pyOrEmpty(result["result_type"])))
	if success, isBool := result["success"].(bool); isBool && !success {
		return true
	}
	if containsString([]string{"cancelled", "canceled", "error", "failed", "failure"}, status) {
		return true
	}
	return containsString([]string{"cancelled", "canceled", "error"}, resultType)
}

// orderedTraceIds 片段序轨迹序（Python _ordered_trace_ids）。
func orderedTraceIds(firstTraceID string, fragments []SymphonyExecutionFragment) []string {
	values := []string{firstTraceID}
	for _, fragment := range fragments {
		if fragment.TraceID != "" && !containsString(values, fragment.TraceID) {
			values = append(values, fragment.TraceID)
		}
	}
	return values
}

// firstFragmentTrace 首个片段轨迹（Python _first_fragment_trace）。
func firstFragmentTrace(fragments []SymphonyExecutionFragment) string {
	for _, fragment := range fragments {
		if fragment.TraceID != "" {
			return fragment.TraceID
		}
	}
	return ""
}

// detachPreparedInput 给诊断消费者独立视图（Python _detach_prepared_input）。
func detachPreparedInput(prepared *SymphonyGraphEvolutionInput) *SymphonyGraphEvolutionInput {
	continuities := make([]SymphonyContinuity, 0, len(prepared.ExecutionContinuities))
	for _, continuity := range prepared.ExecutionContinuities {
		cloned, err := trajectory.FromOTLP(continuity.Trajectory.ToOTLP())
		if err != nil {
			continue
		}
		continuities = append(continuities, SymphonyContinuity{Index: continuity.Index, Trajectory: cloned})
	}
	graphSnapshot := prepared.GraphSnapshot
	if graphSnapshot != nil {
		graphSnapshot = deepCopyStringMap(graphSnapshot)
	}
	input, _ := NewSymphonyGraphEvolutionInput(SymphonyGraphEvolutionInput{
		Trajectory:             prepared.Trajectory,
		Messages:               deepCopyMessageList(prepared.Messages),
		PlannedGraph:           deepCopyMap(prepared.PlannedGraph),
		ExecutionFragments:     prepared.ExecutionFragments,
		ExecutionContinuities:  continuities,
		InterruptContinuations: prepared.InterruptContinuations,
		TraceIds:               prepared.TraceIds,
		CapabilitySnapshot:     prepared.CapabilitySnapshot,
		GraphSnapshot:          graphSnapshot,
		Query:                  prepared.Query,
		Outcome:                prepared.Outcome,
		Reason:                 prepared.Reason,
		TraceID:                prepared.TraceID,
		SessionID:              prepared.SessionID,
		CaptureMode:            prepared.CaptureMode,
		QualityFlags:           prepared.QualityFlags,
		EdgeEvaluatorLLM:       prepared.EdgeEvaluatorLLM,
		EdgeSearchMaxDepth:     prepared.EdgeSearchMaxDepth,
	})
	return input
}

// graphSnapshotAny map[string]string → map[string]any。
func graphSnapshotAny(snapshot map[string]string) map[string]any {
	if snapshot == nil {
		return nil
	}
	result := map[string]any{}
	for key, value := range snapshot {
		result[key] = value
	}
	return result
}

// containsString 包含判定。
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// nonEmptyList 非空单元素列表。
func nonEmptyList(values ...string) []string {
	result := []string{}
	for _, value := range values {
		if value != "" {
			result = append(result, value)
		}
	}
	return result
}

// deepCopyMap 深拷贝（JSON 往转）。
func deepCopyMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil
	}
	return decoded
}

// deepCopyStringMap 深拷贝字符串映射。
func deepCopyStringMap(value map[string]string) map[string]string {
	if value == nil {
		return nil
	}
	result := map[string]string{}
	for key, item := range value {
		result[key] = item
	}
	return result
}

// deepCopyMessageList 深拷贝消息列表。
func deepCopyMessageList(messages []map[string]any) []map[string]any {
	if messages == nil {
		return nil
	}
	result := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		copied := deepCopyMap(message)
		if copied != nil {
			result = append(result, copied)
		}
	}
	return result
}

// stringSetFromSlice 字符串集。
func stringSetFromSlice(values []string) map[string]struct{} {
	set := map[string]struct{}{}
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}

// snapshotText 快照文本（Python _snapshot_text）。
func snapshotText(value any) string {
	text, isString := value.(string)
	if !isString || text != strings.TrimSpace(text) {
		return ""
	}
	return text
}

// snapshotOptionalText 快照可选文本（Python _snapshot_optional_text）。
// nil 表示非法。
func snapshotOptionalText(value any) *string {
	if value == nil {
		empty := ""
		return &empty
	}
	if text, isString := value.(string); isString && text == "" {
		empty := ""
		return &empty
	}
	text := snapshotText(value)
	if text == "" {
		return nil
	}
	return &text
}

// snapshotPorts 快照端口（Python _snapshot_ports）。
// 非法返回 nil；缺省空列表。
func snapshotPorts(value any) []map[string]any {
	if value == nil {
		return []map[string]any{}
	}
	rawList, isList := value.([]any)
	if !isList {
		return nil
	}
	ports := []map[string]any{}
	for _, rawPort := range rawList {
		raw, ok := rawPort.(map[string]any)
		if !ok {
			return nil
		}
		name := snapshotText(raw["name"])
		portType := snapshotText(raw["type"])
		if name == "" || portType == "" {
			return nil
		}
		port := map[string]any{"name": name, "type": portType}
		if required, present := raw["required"]; present {
			requiredBool, isBool := required.(bool)
			if !isBool {
				return nil
			}
			port["required"] = requiredBool
		}
		description := snapshotOptionalText(raw["description"])
		if description == nil {
			return nil
		}
		if *description != "" {
			port["description"] = *description
		}
		ports = append(ports, port)
	}
	return ports
}

// rememberQuality 质量码登记（Python _remember_quality）。
func rememberQuality(state *symphonyInvokeState, issues []map[string]any) {
	codes := []string{}
	for _, issue := range issues {
		code := stringText(pyOrEmpty(issue["code"]))
		if code == "" {
			code = "capture_quality_issue"
		}
		codes = append(codes, code)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	for _, code := range codes {
		if !containsString(state.qualityCodes, code) {
			state.qualityCodes = append(state.qualityCodes, code)
		}
	}
}

// 占位引用（基座绑定用；D-16.7-2 适配层引入）。
var (
	_ = corellm.Model{}
	_ = symorch.NewGraphArtifactStore
	_ = isSpanlessFrameworkTool
	_ = toolCallIDOf
)

// OnAfterEvolutionTriggered 空操作（Python _on_after_evolution_triggered 未覆写）。
func (r *SymphonyGraphEvolutionRail) OnAfterEvolutionTriggered(
	ctx context.Context, traj *trajectory.Trajectory, cbc *agentinterfaces.AgentCallbackContext,
) error {
	return nil
}

// ──────────────────────────── 导出函数（集成/装配访问面） ────────────────────────────

// CurrentCaptureSubscription 当前采集订阅句柄（集成装配只读面）。
func (r *SymphonyGraphEvolutionRail) CurrentCaptureSubscription() *trajectory.SubscriptionHandle {
	return r.currentCapture.subscription
}

// CurrentSymphonyState 当前采集 Symphony 状态（集成装配只读面）。
func (r *SymphonyGraphEvolutionRail) CurrentSymphonyState() *symphonyInvokeState {
	return r.symphonyState(r.currentCapture)
}

// SetMemberIDForTest 成员身份设置（测试/装配诊断用）。
func (s *symphonyInvokeState) SetMemberIDForTest(memberID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.memberID = memberID
}

// EvidenceRefForTest 证据引用构造（集成断言用）。
func EvidenceRefForTest(traceID, spanID string) string {
	return evidenceRef(traceID, spanID)
}
