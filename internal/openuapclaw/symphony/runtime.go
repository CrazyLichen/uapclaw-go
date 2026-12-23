package symphony

// runtime.go 顶层 Symphony runtime 组合器（一比一对齐 openjiuwen/symphony/runtime.py 267 行；
// 16.6a 批二前置件——build.py/service.py 的构建/状态/plan 委派全部经本组合器）。
//
// 偏差 D-16.6a-b2-1：submit_evolution/_build_graph_evolution_input/capture_graph_snapshot
// 依赖 observation 的 EvolutionGraph/GraphEvolutionInput/GraphSnapshotRef 与
// flow.SymphonyFlowEngine（⤴️16.8/16.10 未实装）——沿 16.2 观测桩形态以
// 「未实装」错误承载；构造/orchestration/close/aclose 为真身。
// 偏差 D-16.6a-2 同族：async aclose → Go 同步 Close。

import (
	"encoding/json"
	"fmt"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
)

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
	GraphEngine *orchestration.SymphonyGraphEngine
	// FlowEngine Flow 引擎（16.8 未实装，恒 nil）
	FlowEngine any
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
		GraphEngine:   orchestration.NewSymphonyGraphEngine(orchestrationService, false),
		FlowEngine:    nil, // 16.8 Flow 未实装
		GraphScopeID:  trimmed,
		orchestration: orchestrationService,
	}, nil
}

// Orchestration 保留的 pre-engine 生命周期/规划入口（对齐 runtime.py:69 self.orchestration）。
func (r *SymphonyRuntime) Orchestration() *orchestration.OrchestrationService { return r.orchestration }

// SubmitEvolution 提交完整执行图并将成功边投影给 Flow（对齐 runtime.py:80；
// ⤴️16.10 观测模型/16.8 Flow 未实装——沿 16.2 观测桩形态承载）。
func (r *SymphonyRuntime) SubmitEvolution(plannedGraph, executionGraph map[string]any, sessionID, captureMode string) (*orchestration.ObservationReceipt, error) {
	return nil, fmt.Errorf("symphony observation service is not implemented yet (deferred to 16.10)")
}

// CaptureGraphSnapshot 供 Rail invoke-start 注入的公开图谱快照（对齐 runtime.py:166；
// ⤴️16.10 get_snapshot 实装后启用——当前观测桩恒错，降级承载）。
func (r *SymphonyRuntime) CaptureGraphSnapshot() (map[string]any, error) {
	// 对齐 runtime.py:167 graph_engine.get_snapshot(graph_scope_id)——
	// ⤴️16.10 观测桩恒错，降级承载（GetSnapshot 为公开面）
	snapshot, err := r.GraphEngine.GetSnapshot(r.GraphScopeID, "")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"static_revision":      snapshot.StaticRevision,
		"observation_revision": "",
		"merged_revision":      "",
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
		// 16.8 Flow 未实装——排空段随 Flow 落地补齐
		return fmt.Errorf("symphony flow engine is not implemented yet (deferred to 16.8)")
	}
	return r.GraphEngine.Close()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// snapshotFromPlan 计划图快照解析（对齐 runtime.py:207 _snapshot_from_plan）。
func snapshotFromPlan(plannedGraph map[string]any) map[string]any {
	if plannedGraph == nil {
		return nil
	}
	value, isMap := plannedGraph["graph_snapshot"].(map[string]any)
	if !isMap {
		return nil
	}
	return value
}

// snapshotFromExecution 执行图快照解析（对齐 runtime.py:215）。
func snapshotFromExecution(executionGraph map[string]any) map[string]any {
	value, isMap := executionGraph["graph_snapshot"].(map[string]any)
	if !isMap {
		return nil
	}
	return value
}

// taskOutcome 任务结果归一（对齐 runtime.py:225 _task_outcome；⚠️ 依赖
// observation TaskOutcome/TaskOutcomeLabel ⤴️16.10——以字典形态承载字段结构）。
func taskOutcome(executionGraph map[string]any) map[string]any {
	outcome := lowerText(executionGraph["outcome"])
	if outcome == "success" {
		return map[string]any{"label": "verified_success", "evidence_strength": "strong"}
	}
	if outcome == "failed" {
		return map[string]any{"label": "verified_failure", "evidence_strength": "strong", "failure_domain": "unknown"}
	}
	return map[string]any{"label": "partial", "evidence_strength": "weak"}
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
