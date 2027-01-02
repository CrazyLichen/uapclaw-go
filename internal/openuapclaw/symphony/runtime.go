package symphony

// runtime.go 顶层 Symphony runtime 组合器（一比一对齐 openjiuwen/symphony/runtime.py 267 行；
// 16.6a 批二前置件——build.py/service.py 的构建/状态/plan 委派全部经本组合器）。
//
// 16.8a 回填：submit_evolution/_build_graph_evolution_input 真身落地；
// FlowEngine 转正为 *flow.SymphonyFlowEngine；Aclose Flow 排空段回填。
// 偏差 D-16.8a-1：graph_engine.SubmitObservation 受理降级（16.10 观测真身回收）。
// 偏差 D-16.6a-2 同族：async aclose → Go 同步 Close/Aclose。
// 偏差 D-16.8a-2'：EvolutionGraph pydantic 校验 ⤴️16.10——字典形态承载（D-16.6a-b2-1 延续）。

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
)

// runtimeLogComponent runtime 组件日志
const runtimeLogComponent = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

// CaptureModeAgent / CaptureModeTeam 捕获模式（对齐 runtime.py:39 CaptureMode Literal）。
const (
	CaptureModeAgent = "agent"
	CaptureModeTeam  = "team"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SymphonyRuntime 为应用运行时组装显式注入的 Symphony 服务（对齐 runtime.py:43）。
type SymphonyRuntime struct {
	// GraphEngine 图引擎门面
	GraphEngine *SymphonyGraphEngine
	// FlowEngine Flow 引擎（16.8a 转正；装配双门控下注入）
	FlowEngine *flow.SymphonyFlowEngine
	// GraphScopeID 图作用域 ID
	GraphScopeID string
	// orchestration 保留 engine 前生命周期/规划入口（对齐 runtime.py:69 注释原文）
	orchestration *orchestration.OrchestrationService
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyRuntime 构造（对齐 runtime.py:46 __init__：注入组装 OrchestrationService
// → GraphEngine → graph_scope_id 非空校验）。
func NewSymphonyRuntime(
	graphArtifactRoot string,
	capabilityProvider any,
	model *corellm.Model,
	modelResponseObserver interfaces.ModelResponseObserver,
	orchestrationConfig *orchestration.OrchestrationConfig,
	sourceSnapshot any,
	graphConfig map[string]any,
	prepareArtifact orchestration.PrepareArtifactHook,
	fingerprintService orchestration.FingerprintServiceLike,
	graphScopeID string,
) (*SymphonyRuntime, error) {
	orchestrationService, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:     graphArtifactRoot,
		CapabilityProvider:    capabilityProvider,
		Model:                 model,
		ModelResponseObserver: modelResponseObserver,
		Config:                orchestrationConfig,
		SourceSnapshot:        sourceSnapshot,
		GraphConfig:           graphConfig,
		PrepareArtifact:       prepareArtifact,
		FingerprintService:    fingerprintService,
	})
	if err != nil {
		return nil, err
	}
	trimmed := trimSpaces(graphScopeID)
	if trimmed == "" {
		return nil, fmt.Errorf("graph_scope_id must be non-empty")
	}
	return &SymphonyRuntime{
		GraphEngine:   NewSymphonyGraphEngine(orchestrationService),
		FlowEngine:    nil,
		GraphScopeID:  trimmed,
		orchestration: orchestrationService,
	}, nil
}

// Orchestration 保留的 pre-engine 生命周期/规划入口（对齐 runtime.py:69 self.orchestration）。
func (r *SymphonyRuntime) Orchestration() *orchestration.OrchestrationService { return r.orchestration }

// EvolutionSubmitResult 一次图观测与可选 flow 投影的结果（对齐 runtime.py:36）。
type EvolutionSubmitResult struct {
	// GraphReceipt 观测受理回执（观测中断时为 nil）
	GraphReceipt *observation.ObservationReceipt
	// NewCandidates flow 投影产出的组合候选
	NewCandidates []flow.CombinationCandidate
}

// SubmitEvolution 提交完整执行图并将成功边投影给 Flow（对齐 runtime.py:80）。
func (r *SymphonyRuntime) SubmitEvolution(plannedGraph, executionGraph map[string]any, sessionID, captureMode string) (*EvolutionSubmitResult, error) {
	input, err := r.buildGraphEvolutionInput(plannedGraph, executionGraph, sessionID, captureMode)
	if err != nil {
		return nil, err
	}
	receipt, err := r.GraphEngine.SubmitObservation(input)
	if err != nil {
		// 对齐 except Exception → warn + EvolutionSubmitResult(None)
		logger.Warn(runtimeLogComponent).
			Str("error_type", fmt.Sprintf("%T", err)).
			Msg("Symphony graph evolution submission failed")
		return &EvolutionSubmitResult{GraphReceipt: nil}, nil
	}
	projected := successfulExecutionGraph(executionGraph)
	if r.FlowEngine == nil || projected == nil {
		return &EvolutionSubmitResult{GraphReceipt: receipt}, nil
	}
	candidates, err := r.FlowEngine.Submit(projected)
	if err != nil {
		logger.Warn(runtimeLogComponent).
			Str("error_type", fmt.Sprintf("%T", err)).
			Msg("Symphony flow evolution submission failed")
		return &EvolutionSubmitResult{GraphReceipt: receipt}, nil
	}
	return &EvolutionSubmitResult{GraphReceipt: receipt, NewCandidates: candidates}, nil
}

// buildGraphEvolutionInput 规范化图对并组装观测输入（对齐 runtime.py:117）。
func (r *SymphonyRuntime) buildGraphEvolutionInput(plannedGraph, executionGraph map[string]any, sessionID, captureMode string) (*observation.GraphEvolutionInput, error) {
	graph, isMap := executionGraph["graph"].(map[string]any)
	if !isMap {
		return nil, fmt.Errorf("execution_graph.graph must be an object")
	}
	evidenceID := trimSpaces(pyStrOf(graph["id"]))
	if evidenceID == "" {
		return nil, fmt.Errorf("execution_graph.graph.id must be non-empty")
	}
	if captureMode != CaptureModeAgent && captureMode != CaptureModeTeam {
		return nil, fmt.Errorf("capture_mode must be agent or team")
	}
	rawSnapshot := snapshotFromPlan(plannedGraph)
	if rawSnapshot == nil {
		rawSnapshot = snapshotFromExecution(executionGraph)
	}
	if rawSnapshot == nil {
		return nil, fmt.Errorf("invoke-start graph snapshot is required")
	}
	merged := rawSnapshot["merged_revision"]
	var mergedPtr *string
	if merged != "" {
		mergedPtr = &merged
	}
	snapshotRef, err := observation.NewGraphSnapshotRef(rawSnapshot["static_revision"], rawSnapshot["observation_revision"], mergedPtr)
	if err != nil {
		return nil, err
	}
	outcome := taskOutcome(executionGraph)
	qualityFlags := stringListOrEmpty(executionGraph["quality_flags"])
	truncated := false
	for _, flag := range qualityFlags {
		if flag == "truncated_trace" {
			truncated = true
			break
		}
	}
	var plannedModel *observation.EvolutionGraph
	if plannedGraph != nil {
		if plannedValue, plannedIsMap := plannedGraph["graph"].(map[string]any); plannedIsMap {
			plannedModel, err = observation.NewEvolutionGraphFromMap(deepCopyAny(plannedValue).(map[string]any))
			if err != nil {
				return nil, err
			}
		}
	}
	executionModel, err := observation.NewEvolutionGraphFromMap(deepCopyAny(graph).(map[string]any))
	if err != nil {
		return nil, err
	}
	// Host 解析的成员类型归属 Flow 的产物资格检查：在观测图构造后移除
	// skill_type（对齐 runtime.py:143-144）。
	for nodeID, node := range executionModel.Nodes {
		delete(node.Metadata, "skill_type")
		executionModel.Nodes[nodeID] = node
	}
	trace, err := observation.NewTraceEvidence(
		orFirstText(executionGraph["trace_id"], evidenceID),
		sessionID,
		captureMode,
		nil,
		truncated,
		qualityFlags,
		nil,
		nil,
	)
	if err != nil {
		return nil, err
	}
	query := pyStrOf(executionGraph["query"])
	task := observation.TaskEvidence{
		Query:         &query,
		TaskClusterID: nil,
		Outcome:       *outcome,
	}
	return observation.NewGraphEvolutionInput(observation.GraphEvolutionInput{
		SchemaVersion:  observation.GraphEvolutionInputSchema,
		EvidenceID:     evidenceID,
		GraphScopeID:   r.GraphScopeID,
		ObservedAt:     time.Now().UTC(),
		GraphSnapshot:  *snapshotRef,
		Trace:          *trace,
		Task:           task,
		PlannedGraph:   plannedModel,
		ExecutionGraph: *executionModel,
	})
}

// CaptureGraphSnapshot 供 Rail invoke-start 注入的公开图谱快照（对齐 runtime.py:166）。
func (r *SymphonyRuntime) CaptureGraphSnapshot() (map[string]any, error) {
	snapshot, err := r.GraphEngine.GetSnapshot(r.GraphScopeID, "")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"static_revision":      snapshot.StaticRevision,
		"observation_revision": snapshot.ObservationRevision,
		"merged_revision":      snapshot.MergedRevision,
	}, nil
}

// Close 排空本 runtime 拥有的后台图观测工作（对齐 runtime.py:176；
// Flow 已配置时 Python raise——Go 形态同义）。
func (r *SymphonyRuntime) Close() error {
	if r.FlowEngine != nil {
		return fmt.Errorf("SymphonyRuntime with Flow configured must be closed with await aclose()")
	}
	return r.GraphEngine.Close()
}

// Aclose 排空图与可选 flow worker（对齐 runtime.py:183；async→同步）。
func (r *SymphonyRuntime) Aclose() error {
	if r.FlowEngine != nil {
		if err := r.FlowEngine.Close(); err != nil {
			logger.Warn(runtimeLogComponent).
				Str("error_type", fmt.Sprintf("%T", err)).
				Msg("Symphony flow runtime close failed")
		}
	}
	if err := r.GraphEngine.Close(); err != nil {
		// Python runtime.py aclose：Graph 关闭失败仅告警不向上抛
		logger.Warn(runtimeLogComponent).
			Str("error_type", fmt.Sprintf("%T", err)).
			Msg("Symphony graph runtime close failed")
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// snapshotFromPlan 计划图快照解析（对齐 runtime.py:207 _snapshot_from_plan）。
func snapshotFromPlan(plannedGraph map[string]any) map[string]string {
	if plannedGraph == nil {
		return nil
	}
	return snapshotMap(plannedGraph["graph_snapshot"])
}

// snapshotFromExecution 执行图快照解析（对齐 runtime.py:215）。
func snapshotFromExecution(executionGraph map[string]any) map[string]string {
	if executionGraph == nil {
		return nil
	}
	return snapshotMap(executionGraph["graph_snapshot"])
}

// snapshotMap 快照键值归一（兼容 rail map[string]string 与 plan dict map[string]any）。
func snapshotMap(value any) map[string]string {
	switch typed := value.(type) {
	case map[string]string:
		return typed
	case map[string]any:
		out := map[string]string{}
		for key, item := range typed {
			if text, ok := item.(string); ok {
				out[key] = text
			}
		}
		return out
	default:
		return nil
	}
}

// taskOutcome 任务结果归一（对齐 runtime.py:225 _task_outcome）。
func taskOutcome(executionGraph map[string]any) *observation.TaskOutcome {
	outcome := lowerText(executionGraph["outcome"])
	if outcome == "success" {
		value, _ := observation.NewTaskOutcome(observation.TaskOutcomeVerifiedSuccess, observation.EvidenceStrengthStrong, nil)
		return value
	}
	if outcome == "failed" {
		domain := observation.FailureDomainUnknown
		value, _ := observation.NewTaskOutcome(observation.TaskOutcomeVerifiedFailure, observation.EvidenceStrengthStrong, &domain)
		return value
	}
	value, _ := observation.NewTaskOutcome(observation.TaskOutcomePartial, observation.EvidenceStrengthWeak, nil)
	return value
}

// successfulExecutionGraph 投影成功执行图（对齐 runtime.py:244；
// 非 success → nil；仅保留 metadata.success===true 的边与端点节点）。
func successfulExecutionGraph(value map[string]any) map[string]any {
	if value["outcome"] != "success" {
		return nil
	}
	graph, isMap := value["graph"].(map[string]any)
	if !isMap {
		return nil
	}
	nodes, nodesIsMap := graph["nodes"].(map[string]any)
	if !nodesIsMap {
		return nil
	}
	edges := []any{}
	endpointIDs := map[string]bool{}
	if rawEdges, isList := graph["edges"].([]any); isList {
		for _, edgeRaw := range rawEdges {
			edge, isEdgeMap := edgeRaw.(map[string]any)
			if !isEdgeMap {
				continue
			}
			metadata, isMetaMap := edge["metadata"].(map[string]any)
			if !isMetaMap || metadata["success"] != true {
				continue
			}
			edges = append(edges, edge)
			for _, key := range []string{"source", "target"} {
				if v := edge[key]; v != nil && pyStrOf(v) != "" {
					endpointIDs[pyStrOf(v)] = true
				}
			}
		}
	}
	if len(edges) == 0 {
		return nil
	}
	// 对齐 projected = deepcopy(value)：全结构深拷贝后覆写 graph 边/节点
	//（复核偏差修复 D-16.7-4：原浅拷贝顶层键与 Python deepcopy 不等价——
	// 投影图与原图共享嵌套映射，消费方变更会回写原图）
	projected := deepCopyAny(value).(map[string]any)
	projectedGraph := map[string]any{"edges": edges}
	projectedNodes := map[string]any{}
	for nodeID, node := range nodes {
		if endpointIDs[nodeID] {
			projectedNodes[nodeID] = node
		}
	}
	projectedGraph["nodes"] = projectedNodes
	if graph, isMap := projected["graph"].(map[string]any); isMap {
		for key, val := range graph {
			if _, exists := projectedGraph[key]; !exists {
				projectedGraph[key] = val
			}
		}
	}
	projected["graph"] = projectedGraph
	return projected
}

// deepCopyAny JSON 往转深拷贝（等价 Python deepcopy 的 JSON 值语义）。
func deepCopyAny(value any) any {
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

// ──────────────────────────── 非导出函数（语言层助手） ────────────────────────────

// trimSpaces 去首尾空白。
func trimSpaces(s string) string {
	start, end := 0, len(s)
	for start < end && isSpaceByteAt(s[start]) {
		start++
	}
	for end > start && isSpaceByteAt(s[end-1]) {
		end--
	}
	return s[start:end]
}

// isSpaceByteAt ASCII 空白判定。
func isSpaceByteAt(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

// lowerText 小写文本归一。
func lowerText(value any) string {
	result := pyStrOf(value)
	out := make([]byte, len(result))
	for i := 0; i < len(result); i++ {
		b := result[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		out[i] = b
	}
	return string(out)
}

// pyStrOf 等价 Python str(value or "")。
func pyStrOf(value any) string {
	if value == nil {
		return ""
	}
	if str, ok := value.(string); ok {
		return str
	}
	return fmt.Sprintf("%v", value)
}

// ──────────────────────────── 非导出函数（16.8a 语言层助手） ────────────────────────────

// stringListOrEmpty 字符串列表归一（对齐 tuple(str(item) for item in ...)）。
func stringListOrEmpty(value any) []string {
	rawList, isList := value.([]any)
	if !isList {
		return []string{}
	}
	items := make([]string, 0, len(rawList))
	for _, item := range rawList {
		items = append(items, pyStrOf(item))
	}
	return items
}

// orFirstText 首个非空文本（对齐 str(execution_graph.get("trace_id") or evidence_id)）。
func orFirstText(values ...any) string {
	for _, value := range values {
		if text := pyStrOf(value); text != "" {
			return text
		}
	}
	return ""
}
