package observation

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 枚举 ────────────────────────────

// EvidenceStrength 上游组件已验证结果的可信强度（对齐 contracts.py:21）。
type EvidenceStrength string

const (
	// EvidenceStrengthStrong 强证据
	EvidenceStrengthStrong EvidenceStrength = "strong"
	// EvidenceStrengthWeak 弱证据
	EvidenceStrengthWeak EvidenceStrength = "weak"
	// EvidenceStrengthNone 无证据
	EvidenceStrengthNone EvidenceStrength = "none"
)

// TaskOutcomeLabel 演化 rail 或评估器产出的规范任务结果（对齐 contracts.py:29）。
type TaskOutcomeLabel string

const (
	// TaskOutcomeVerifiedSuccess 已验证成功
	TaskOutcomeVerifiedSuccess TaskOutcomeLabel = "verified_success"
	// TaskOutcomeVerifiedFailure 已验证失败
	TaskOutcomeVerifiedFailure TaskOutcomeLabel = "verified_failure"
	// TaskOutcomePartial 部分完成
	TaskOutcomePartial TaskOutcomeLabel = "partial"
	// TaskOutcomeCancelled 已取消
	TaskOutcomeCancelled TaskOutcomeLabel = "cancelled"
	// TaskOutcomeUnknown 未知
	TaskOutcomeUnknown TaskOutcomeLabel = "unknown"
)

// FailureDomain 判定图谱权重是否可更新的失败域（对齐 contracts.py:39）。
type FailureDomain string

const (
	// FailureDomainOrchestration 编排失败
	FailureDomainOrchestration FailureDomain = "orchestration"
	// FailureDomainSkillInput 技能输入失败
	FailureDomainSkillInput FailureDomain = "skill_input"
	// FailureDomainSkillLogic 技能逻辑失败
	FailureDomainSkillLogic FailureDomain = "skill_logic"
	// FailureDomainPermission 权限失败
	FailureDomainPermission FailureDomain = "permission"
	// FailureDomainNetwork 网络失败
	FailureDomainNetwork FailureDomain = "network"
	// FailureDomainExternalService 外部服务失败
	FailureDomainExternalService FailureDomain = "external_service"
	// FailureDomainTimeout 超时失败
	FailureDomainTimeout FailureDomain = "timeout"
	// FailureDomainCancelled 取消失败
	FailureDomainCancelled FailureDomain = "cancelled"
	// FailureDomainUnknown 未知失败域
	FailureDomainUnknown FailureDomain = "unknown"
)

// ──────────────────────────── 常量 ────────────────────────────

// GraphEvolutionInputSchema 观测输入 schema 版本（对齐 contracts.py:15）。
const GraphEvolutionInputSchema = "symphony.graph_evolution_input.v2"

// executionNodeMetadataFields 执行节点 metadata 允许字段集（对齐 contracts.py:17）。
var executionNodeMetadataFields = map[string]bool{
	"capability_type": true, "version": true, "description": true, "inputs": true, "outputs": true,
}

// capabilityPortFields 能力端口允许字段集（对齐 contracts.py:18）。
var capabilityPortFields = map[string]bool{
	"name": true, "type": true, "required": true, "description": true,
}

// ──────────────────────────── 结构体 ────────────────────────────

// GraphSnapshotRef 任务固定使用的静态与观测版本（对齐 contracts.py:53）。
type GraphSnapshotRef struct {
	// StaticRevision 静态图版本
	StaticRevision string `json:"static_revision"`
	// ObservationRevision 观测图版本
	ObservationRevision string `json:"observation_revision"`
	// MergedRevision 可选合并版本
	MergedRevision *string `json:"merged_revision,omitempty"`
}

// EvolutionGraphNode 计划或观测执行图中的 JGF 节点（对齐 contracts.py:61）。
type EvolutionGraphNode struct {
	// Label 节点标签（默认 skill）
	Label string `json:"label"`
	// Metadata 节点元数据
	Metadata map[string]any `json:"metadata"`
}

// EvolutionEdgeMetadata Rail 产生的最小本地边结果（对齐 contracts.py:68；extra=forbid）。
type EvolutionEdgeMetadata struct {
	// Success 边是否成功
	Success *bool `json:"success,omitempty"`
	// FailureDomain 边失败域
	FailureDomain *FailureDomain `json:"failure_domain,omitempty"`
}

// EvolutionGraphEdge 已观测迁移及可选边级结果证据（对齐 contracts.py:77）。
type EvolutionGraphEdge struct {
	// SourceID 源能力 ID（JSON 别名 source）
	SourceID string `json:"source_id"`
	// TargetID 目标能力 ID（JSON 别名 target）
	TargetID string `json:"target_id"`
	// RelationType 关系类型（JSON 别名 relation；默认 can_feed）
	RelationType string `json:"relation_type"`
	// Metadata 边结果元数据
	Metadata EvolutionEdgeMetadata `json:"metadata"`
}

// EvolutionGraph Rail/评估器/GraphEngine 交换的 JGF 兼容图（对齐 contracts.py:86）。
type EvolutionGraph struct {
	// ID 计划/执行图 ID
	ID *string `json:"id,omitempty"`
	// Type 图类型
	Type string `json:"type"`
	// Directed 是否有向
	Directed bool `json:"directed"`
	// Nodes 节点表
	Nodes map[string]EvolutionGraphNode `json:"nodes"`
	// Edges 边列表
	Edges []EvolutionGraphEdge `json:"edges"`
}

// TraceEvidence 不含原始会话 JSON 耦合的 trace 身份与质量元数据（对齐 contracts.py:96）。
type TraceEvidence struct {
	// TrajectoryID 轨迹 ID
	TrajectoryID string `json:"trajectory_id"`
	// SessionID 会话 ID
	SessionID string `json:"session_id"`
	// CaptureMode 捕获模式
	CaptureMode string `json:"capture_mode"`
	// RequestID 请求 ID（可选）
	RequestID *string `json:"request_id,omitempty"`
	// Truncated 轨迹是否截断
	Truncated bool `json:"truncated"`
	// QualityFlags 质量旗标
	QualityFlags []string `json:"quality_flags"`
	// SpanRefs span 引用
	SpanRefs []string `json:"span_refs"`
	// MemberTrajectoryRefs 成员轨迹引用
	MemberTrajectoryRefs []string `json:"member_trajectory_refs"`
}

// TaskOutcome GraphEngine 外部解析的任务级判定（对齐 contracts.py:109；extra=forbid）。
type TaskOutcome struct {
	// Label 任务结果标签
	Label TaskOutcomeLabel `json:"label"`
	// EvidenceStrength 证据强度
	EvidenceStrength EvidenceStrength `json:"evidence_strength"`
	// FailureDomain 失败域（verified_failure 必填）
	FailureDomain *FailureDomain `json:"failure_domain,omitempty"`
}

// TaskEvidence 用于限定边观测的任务级判定与查询（对齐 contracts.py:125）。
type TaskEvidence struct {
	// Query 任务查询（可选）
	Query *string `json:"query,omitempty"`
	// TaskClusterID 任务簇 ID（可选）
	TaskClusterID *string `json:"task_cluster_id,omitempty"`
	// Outcome 任务结果
	Outcome TaskOutcome `json:"outcome"`
}

// GraphEvolutionInput Symphony 观测层接受的规范输入（对齐 contracts.py:133；extra=forbid）。
type GraphEvolutionInput struct {
	// SchemaVersion schema 版本
	SchemaVersion string `json:"schema_version"`
	// EvidenceID 证据 ID
	EvidenceID string `json:"evidence_id"`
	// GraphScopeID 图作用域 ID
	GraphScopeID string `json:"graph_scope_id"`
	// ObservedAt 观测时间（必须带时区，归一 UTC）
	ObservedAt time.Time `json:"observed_at"`
	// GraphSnapshot 图的静态/观测快照引用
	GraphSnapshot GraphSnapshotRef `json:"graph_snapshot"`
	// Trace 轨迹证据元数据
	Trace TraceEvidence `json:"trace"`
	// Task 任务证据
	Task TaskEvidence `json:"task"`
	// PlannedGraph 计划图（可选）
	PlannedGraph *EvolutionGraph `json:"planned_graph,omitempty"`
	// ExecutionGraph 执行图
	ExecutionGraph EvolutionGraph `json:"execution_graph"`
}

// ObservationReceipt 异步聚合完成前返回的追加回执（对齐 contracts.py:219）。
type ObservationReceipt struct {
	// EvidenceID 证据 ID
	EvidenceID string `json:"evidence_id"`
	// GraphScopeID 图作用域 ID
	GraphScopeID string `json:"graph_scope_id"`
	// Sequence 证据序号（>=1）
	Sequence int `json:"sequence"`
	// Status accepted/audit_only/duplicate
	Status string `json:"status"`
	// Reason 未受理/审计原因
	Reason string `json:"reason"`
}

// GraphSnapshot 规划器使用的不可变静态+观测快照（对齐 contracts.py:229）。
type GraphSnapshot struct {
	// GraphScopeID 图作用域 ID
	GraphScopeID string `json:"graph_scope_id"`
	// StaticRevision 静态图版本
	StaticRevision string `json:"static_revision"`
	// ObservationRevision 观测版本
	ObservationRevision string `json:"observation_revision"`
	// MergedRevision 合并版本
	MergedRevision string `json:"merged_revision"`
	// HighWaterSequence 已投影的高水位序号
	HighWaterSequence int `json:"high_water_sequence"`
	// Overlay 观测覆盖层
	Overlay map[string]any `json:"overlay"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGraphSnapshotRef 构造并校验快照引用（static/observation 非空 trim）。
func NewGraphSnapshotRef(staticRevision, observationRevision string, mergedRevision *string) (*GraphSnapshotRef, error) {
	staticValue, err := models.ValidateNonEmptyString("static_revision", staticRevision)
	if err != nil {
		return nil, err
	}
	observationValue, err := models.ValidateNonEmptyString("observation_revision", observationRevision)
	if err != nil {
		return nil, err
	}
	var merged *string
	if mergedRevision != nil {
		value, mergeErr := models.ValidateNonEmptyString("merged_revision", *mergedRevision)
		if mergeErr != nil {
			return nil, mergeErr
		}
		merged = &value
	}
	return &GraphSnapshotRef{StaticRevision: staticValue, ObservationRevision: observationValue, MergedRevision: merged}, nil
}

// NewEvolutionGraphNode 构造并校验节点（label 默认 skill；metadata 脱敏）。
func NewEvolutionGraphNode(label string, metadata map[string]any) (*EvolutionGraphNode, error) {
	if label == "" {
		label = "skill"
	}
	value, err := models.ValidateNonEmptyString("label", label)
	if err != nil {
		return nil, err
	}
	cleaned := map[string]any{}
	if metadata != nil {
		if redacted, ok := models.ValidatePublicExtension("metadata", metadata).(map[string]any); ok {
			cleaned = redacted
		}
	}
	return &EvolutionGraphNode{Label: value, Metadata: cleaned}, nil
}

// NewEvolutionEdgeMetadata 构造并校验边元数据（对齐 extra=forbid）。
func NewEvolutionEdgeMetadata(success *bool, failureDomain *FailureDomain) (*EvolutionEdgeMetadata, error) {
	if failureDomain != nil && !isFailureDomain(*failureDomain) {
		return nil, fmt.Errorf("Input should be 'orchestration', 'skill_input', 'skill_logic', 'permission', 'network', 'external_service', 'timeout', 'cancelled' or 'unknown'")
	}
	return &EvolutionEdgeMetadata{Success: success, FailureDomain: failureDomain}, nil
}

// NewEvolutionGraphEdge 构造并校验边（source/target 非空；relation 默认 can_feed）。
func NewEvolutionGraphEdge(sourceID, targetID, relationType string, metadata *EvolutionEdgeMetadata) (*EvolutionGraphEdge, error) {
	source, err := models.ValidateNonEmptyString("source", sourceID)
	if err != nil {
		return nil, err
	}
	target, err := models.ValidateNonEmptyString("target", targetID)
	if err != nil {
		return nil, err
	}
	if relationType == "" {
		relationType = "can_feed"
	}
	relation, err := models.ValidateNonEmptyString("relation", relationType)
	if err != nil {
		return nil, err
	}
	meta := EvolutionEdgeMetadata{}
	if metadata != nil {
		meta = *metadata
	}
	return &EvolutionGraphEdge{SourceID: source, TargetID: target, RelationType: relation, Metadata: meta}, nil
}

// NewEvolutionGraph 构造并校验演化图（节点/边非空校验、节点 metadata 脱敏）。
func NewEvolutionGraph(id *string, graphType string, directed bool, nodes map[string]EvolutionGraphNode, edges []EvolutionGraphEdge) (*EvolutionGraph, error) {
	if graphType == "" {
		return nil, fmt.Errorf("type: 字段不可为空（NonEmptyString）")
	}
	typeValue, err := models.ValidateNonEmptyString("type", graphType)
	if err != nil {
		return nil, err
	}
	cleanedNodes := make(map[string]EvolutionGraphNode, len(nodes))
	for rawID, node := range nodes {
		nodeID, idErr := models.ValidateNonEmptyString("node_id", rawID)
		if idErr != nil {
			return nil, idErr
		}
		cleaned, nodeErr := NewEvolutionGraphNode(node.Label, node.Metadata)
		if nodeErr != nil {
			return nil, nodeErr
		}
		cleanedNodes[nodeID] = *cleaned
	}
	cleanedEdges := make([]EvolutionGraphEdge, 0, len(edges))
	for i := range edges {
		edge := edges[i]
		cleaned, edgeErr := NewEvolutionGraphEdge(edge.SourceID, edge.TargetID, edge.RelationType, &edge.Metadata)
		if edgeErr != nil {
			return nil, edgeErr
		}
		cleanedEdges = append(cleanedEdges, *cleaned)
	}
	var cleanedID *string
	if id != nil {
		value := strings.TrimSpace(*id)
		if value != "" {
			cleanedID = &value
		}
	}
	return &EvolutionGraph{ID: cleanedID, Type: typeValue, Directed: directed, Nodes: cleanedNodes, Edges: cleanedEdges}, nil
}

// NewEvolutionGraphFromMap 由字典构造演化图（JSON 往返 + 别名/校验；供 runtime 解析 rail 图）。
func NewEvolutionGraphFromMap(raw map[string]any) (*EvolutionGraph, error) {
	if raw == nil {
		return nil, fmt.Errorf("graph must be an object")
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var decoded EvolutionGraph
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, err
	}
	if decoded.Directed == false {
		// JSON 中未出现 directed 时默认 true；显式 false 保持 false
		if _, exists := raw["directed"]; !exists {
			decoded.Directed = true
		}
	}
	if decoded.Nodes == nil {
		decoded.Nodes = map[string]EvolutionGraphNode{}
	}
	if decoded.Edges == nil {
		decoded.Edges = []EvolutionGraphEdge{}
	}
	normalized, err := NewEvolutionGraph(decoded.ID, decoded.Type, decoded.Directed, decoded.Nodes, decoded.Edges)
	if err != nil {
		return nil, err
	}
	return normalized, nil
}

// NewTaskOutcome 构造并校验任务结果（verified_failure 必带 failure_domain）。
func NewTaskOutcome(label TaskOutcomeLabel, strength EvidenceStrength, failureDomain *FailureDomain) (*TaskOutcome, error) {
	if !isTaskOutcomeLabel(label) {
		return nil, fmt.Errorf("Input should be 'verified_success', 'verified_failure', 'partial', 'cancelled' or 'unknown'")
	}
	if !isEvidenceStrength(strength) {
		return nil, fmt.Errorf("Input should be 'strong', 'weak' or 'none'")
	}
	if failureDomain != nil && !isFailureDomain(*failureDomain) {
		return nil, fmt.Errorf("Input should be 'orchestration', 'skill_input', 'skill_logic', 'permission', 'network', 'external_service', 'timeout', 'cancelled' or 'unknown'")
	}
	if label == TaskOutcomeVerifiedFailure && failureDomain == nil {
		return nil, fmt.Errorf("verified_failure requires failure_domain")
	}
	return &TaskOutcome{Label: label, EvidenceStrength: strength, FailureDomain: failureDomain}, nil
}

// NewTraceEvidence 构造并校验 trace 证据（trajectory/session/capture_mode 非空）。
func NewTraceEvidence(trajectoryID, sessionID, captureMode string, requestID *string, truncated bool,
	qualityFlags, spanRefs, memberTrajectoryRefs []string) (*TraceEvidence, error) {
	trajectory, err := models.ValidateNonEmptyString("trajectory_id", trajectoryID)
	if err != nil {
		return nil, err
	}
	session, err := models.ValidateNonEmptyString("session_id", sessionID)
	if err != nil {
		return nil, err
	}
	capture, err := models.ValidateNonEmptyString("capture_mode", captureMode)
	if err != nil {
		return nil, err
	}
	cleanedFlags, err := nonEmptyStringSlice("quality_flags", qualityFlags)
	if err != nil {
		return nil, err
	}
	cleanedSpans, err := nonEmptyStringSlice("span_refs", spanRefs)
	if err != nil {
		return nil, err
	}
	cleanedMembers, err := nonEmptyStringSlice("member_trajectory_refs", memberTrajectoryRefs)
	if err != nil {
		return nil, err
	}
	return &TraceEvidence{
		TrajectoryID: trajectory, SessionID: session, CaptureMode: capture,
		RequestID: requestID, Truncated: truncated, QualityFlags: cleanedFlags,
		SpanRefs: cleanedSpans, MemberTrajectoryRefs: cleanedMembers,
	}, nil
}

// NewGraphEvolutionInput 构造并校验规范观测输入（脱敏、trim、UTC 归一、图契约校验）。
func NewGraphEvolutionInput(value GraphEvolutionInput) (*GraphEvolutionInput, error) {
	out := value
	if out.SchemaVersion == "" {
		out.SchemaVersion = GraphEvolutionInputSchema
	}
	if out.SchemaVersion != GraphEvolutionInputSchema {
		return nil, fmt.Errorf("Input should be '%s'", GraphEvolutionInputSchema)
	}
	evidenceID, err := models.ValidateNonEmptyString("evidence_id", out.EvidenceID)
	if err != nil {
		return nil, err
	}
	out.EvidenceID = evidenceID
	if out.GraphScopeID == "" {
		out.GraphScopeID = "default"
	}
	scopeID, err := models.ValidateNonEmptyString("graph_scope_id", out.GraphScopeID)
	if err != nil {
		return nil, err
	}
	out.GraphScopeID = scopeID
	if out.ObservedAt.IsZero() || out.ObservedAt.Location() == nil {
		return nil, fmt.Errorf("observed_at must include a timezone")
	}
	if _, offset := out.ObservedAt.Zone(); out.ObservedAt.Location() == time.UTC {
		// UTC 合法
	} else if offset == 0 && out.ObservedAt.Location() == nil {
		return nil, fmt.Errorf("observed_at must include a timezone")
	}
	out.ObservedAt = out.ObservedAt.UTC()

	snapshot, err := NewGraphSnapshotRef(out.GraphSnapshot.StaticRevision, out.GraphSnapshot.ObservationRevision, out.GraphSnapshot.MergedRevision)
	if err != nil {
		return nil, err
	}
	out.GraphSnapshot = *snapshot

	trace, err := NewTraceEvidence(out.Trace.TrajectoryID, out.Trace.SessionID, out.Trace.CaptureMode, out.Trace.RequestID,
		out.Trace.Truncated, out.Trace.QualityFlags, out.Trace.SpanRefs, out.Trace.MemberTrajectoryRefs)
	if err != nil {
		return nil, err
	}
	out.Trace = *trace

	outcome, err := NewTaskOutcome(out.Task.Outcome.Label, out.Task.Outcome.EvidenceStrength, out.Task.Outcome.FailureDomain)
	if err != nil {
		return nil, err
	}
	out.Task.Outcome = *outcome
	if out.PlannedGraph != nil {
		planned, plannedErr := NewEvolutionGraph(out.PlannedGraph.ID, out.PlannedGraph.Type, out.PlannedGraph.Directed, out.PlannedGraph.Nodes, out.PlannedGraph.Edges)
		if plannedErr != nil {
			return nil, plannedErr
		}
		out.PlannedGraph = planned
	}
	execution, err := NewEvolutionGraph(out.ExecutionGraph.ID, out.ExecutionGraph.Type, out.ExecutionGraph.Directed, out.ExecutionGraph.Nodes, out.ExecutionGraph.Edges)
	if err != nil {
		return nil, err
	}
	out.ExecutionGraph = *execution

	if err := validateGraphContract(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// NewObservationReceipt 构造并校验回执。
func NewObservationReceipt(evidenceID, graphScopeID string, sequence int, status, reason string) (*ObservationReceipt, error) {
	id, err := models.ValidateNonEmptyString("evidence_id", evidenceID)
	if err != nil {
		return nil, err
	}
	scope, err := models.ValidateNonEmptyString("graph_scope_id", graphScopeID)
	if err != nil {
		return nil, err
	}
	if sequence < 1 {
		return nil, fmt.Errorf("sequence must be greater than or equal to 1")
	}
	if status != "accepted" && status != "audit_only" && status != "duplicate" {
		return nil, fmt.Errorf("Input should be 'accepted', 'audit_only' or 'duplicate'")
	}
	return &ObservationReceipt{EvidenceID: id, GraphScopeID: scope, Sequence: sequence, Status: status, Reason: reason}, nil
}

// NewGraphSnapshot 构造并校验规划快照。
func NewGraphSnapshot(graphScopeID, staticRevision, observationRevision, mergedRevision string, highWaterSequence int, overlay map[string]any) (*GraphSnapshot, error) {
	scope, err := models.ValidateNonEmptyString("graph_scope_id", graphScopeID)
	if err != nil {
		return nil, err
	}
	staticValue, err := models.ValidateNonEmptyString("static_revision", staticRevision)
	if err != nil {
		return nil, err
	}
	observationValue, err := models.ValidateNonEmptyString("observation_revision", observationRevision)
	if err != nil {
		return nil, err
	}
	mergedValue, err := models.ValidateNonEmptyString("merged_revision", mergedRevision)
	if err != nil {
		return nil, err
	}
	if highWaterSequence < 0 {
		return nil, fmt.Errorf("high_water_sequence must be greater than or equal to 0")
	}
	if overlay == nil {
		overlay = map[string]any{}
	}
	return &GraphSnapshot{
		GraphScopeID: scope, StaticRevision: staticValue, ObservationRevision: observationValue,
		MergedRevision: mergedValue, HighWaterSequence: highWaterSequence, Overlay: overlay,
	}, nil
}

// UnmarshalJSON 解码 EvolutionGraph（directed 缺省 true、节点/边走构造校验）。
func (g *EvolutionGraph) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID       *string                       `json:"id"`
		Type     string                        `json:"type"`
		Directed *bool                         `json:"directed"`
		Nodes    map[string]EvolutionGraphNode `json:"nodes"`
		Edges    []EvolutionGraphEdge          `json:"edges"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	directed := true
	if raw.Directed != nil {
		directed = *raw.Directed
	}
	converted, err := NewEvolutionGraph(raw.ID, raw.Type, directed, raw.Nodes, raw.Edges)
	if err != nil {
		return err
	}
	*g = *converted
	return nil
}

// UnmarshalJSON 解码 TaskOutcome（extra=forbid 对齐 contracts.py:112）。
func (t *TaskOutcome) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for key := range raw {
		if key != "label" && key != "evidence_strength" && key != "failure_domain" {
			return fmt.Errorf("Extra inputs are not permitted: %s", key)
		}
	}
	var label TaskOutcomeLabel
	var strength EvidenceStrength
	var domain *FailureDomain
	if value, ok := raw["label"]; ok {
		if err := json.Unmarshal(value, &label); err != nil {
			return err
		}
	}
	if value, ok := raw["evidence_strength"]; ok {
		if err := json.Unmarshal(value, &strength); err != nil {
			return err
		}
	}
	if value, ok := raw["failure_domain"]; ok {
		if err := json.Unmarshal(value, &domain); err != nil {
			return err
		}
	}
	outcome, err := NewTaskOutcome(label, strength, domain)
	if err != nil {
		return err
	}
	*t = *outcome
	return nil
}

// UnmarshalJSON 解码 EvolutionGraphEdge（接受 source/target/relation 别名与 snake_case）。
func (e *EvolutionGraphEdge) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var err error
	if e.SourceID, err = unmarshalStringAlias(raw, "source", "source_id"); err != nil {
		return err
	}
	if e.TargetID, err = unmarshalStringAlias(raw, "target", "target_id"); err != nil {
		return err
	}
	relation := ""
	if _, ok := raw["relation"]; ok {
		relation, err = unmarshalStringAlias(raw, "relation", "relation_type")
		if err != nil {
			return err
		}
	} else if _, ok := raw["relation_type"]; ok {
		relation, err = unmarshalStringAlias(raw, "relation_type", "relation")
		if err != nil {
			return err
		}
	}
	if relation == "" {
		relation = "can_feed"
	}
	meta := EvolutionEdgeMetadata{}
	if rawMeta, ok := raw["metadata"]; ok {
		var metaMap map[string]json.RawMessage
		if err := json.Unmarshal(rawMeta, &metaMap); err != nil {
			return err
		}
		for key := range metaMap {
			if key != "success" && key != "failure_domain" {
				return fmt.Errorf("Extra inputs are not permitted: %s", key)
			}
		}
		if successRaw, exists := metaMap["success"]; exists {
			var success *bool
			if err := json.Unmarshal(successRaw, &success); err != nil {
				return err
			}
			meta.Success = success
		}
		if domainRaw, exists := metaMap["failure_domain"]; exists {
			var domain *FailureDomain
			if err := json.Unmarshal(domainRaw, &domain); err != nil {
				return err
			}
			if domain != nil && !isFailureDomain(*domain) {
				return fmt.Errorf("invalid failure_domain: %s", *domain)
			}
			meta.FailureDomain = domain
		}
	}
	constructed, err := NewEvolutionGraphEdge(e.SourceID, e.TargetID, relation, &meta)
	if err != nil {
		return err
	}
	*e = *constructed
	return nil
}

// UnmarshalJSON 解码 GraphEvolutionInput（extra=forbid、别名、时区校验、脱敏与契约校验）。
func (i *GraphEvolutionInput) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	forbidden := []string{"evidence_refs", "actual_output", "calls", "metadata"}
	_ = forbidden
	allowed := map[string]bool{
		"schema_version": true, "evidence_id": true, "graph_scope_id": true, "observed_at": true,
		"graph_snapshot": true, "trace": true, "task": true, "planned_graph": true, "execution_graph": true,
	}
	for key := range raw {
		if !allowed[key] {
			return fmt.Errorf("Extra inputs are not permitted: %s", key)
		}
	}
	type alias struct {
		SchemaVersion  string           `json:"schema_version"`
		EvidenceID     string           `json:"evidence_id"`
		GraphScopeID   string           `json:"graph_scope_id"`
		ObservedAt     string           `json:"observed_at"`
		GraphSnapshot  GraphSnapshotRef `json:"graph_snapshot"`
		Trace          TraceEvidence    `json:"trace"`
		Task           TaskEvidence     `json:"task"`
		PlannedGraph   *EvolutionGraph  `json:"planned_graph"`
		ExecutionGraph EvolutionGraph   `json:"execution_graph"`
	}
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	parsedTime, err := time.Parse(time.RFC3339Nano, decoded.ObservedAt)
	if err != nil {
		return fmt.Errorf("observed_at must include a timezone")
	}
	input := GraphEvolutionInput{
		SchemaVersion: decoded.SchemaVersion, EvidenceID: decoded.EvidenceID, GraphScopeID: decoded.GraphScopeID,
		ObservedAt: parsedTime, GraphSnapshot: decoded.GraphSnapshot, Trace: decoded.Trace,
		Task: decoded.Task, PlannedGraph: decoded.PlannedGraph, ExecutionGraph: decoded.ExecutionGraph,
	}
	validated, err := NewGraphEvolutionInput(input)
	if err != nil {
		return err
	}
	*i = *validated
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

func validateGraphContract(value *GraphEvolutionInput) error {
	if value.PlannedGraph != nil && value.PlannedGraph.Type != "planned_graph" {
		return fmt.Errorf("planned_graph.type must be planned_graph")
	}
	if value.ExecutionGraph.Type != "execution_graph" {
		return fmt.Errorf("execution_graph.type must be execution_graph")
	}
	for _, node := range value.ExecutionGraph.Nodes {
		if node.Label != "skill" {
			return fmt.Errorf("execution_graph nodes must be skills")
		}
		if err := validateExecutionNodeMetadata(node.Metadata, node.Label); err != nil {
			return err
		}
	}
	capabilityIDs := map[string]bool{}
	for nodeID := range value.ExecutionGraph.Nodes {
		capabilityIDs[nodeID] = true
	}
	missing := map[string]bool{}
	for _, edge := range value.ExecutionGraph.Edges {
		if !capabilityIDs[edge.SourceID] {
			missing[edge.SourceID] = true
		}
		if !capabilityIDs[edge.TargetID] {
			missing[edge.TargetID] = true
		}
	}
	if len(missing) > 0 {
		ids := make([]string, 0, len(missing))
		for id := range missing {
			ids = append(ids, id)
		}
		return fmt.Errorf("execution_graph references missing nodes: [%s]", strings.Join(sortedStrings(ids), " "))
	}
	return nil
}

func validateExecutionNodeMetadata(metadata map[string]any, label string) error {
	if metadata == nil {
		return fmt.Errorf("execution_graph node metadata must be an object")
	}
	for key := range metadata {
		if !executionNodeMetadataFields[key] {
			return fmt.Errorf("execution_graph node metadata contains unsupported fields")
		}
	}
	capabilityType, _ := metadata["capability_type"].(string)
	if capabilityType != label || !validContractText(metadata["version"]) {
		return fmt.Errorf("execution_graph node identity metadata is invalid")
	}
	if raw, exists := metadata["description"]; exists {
		if description, ok := raw.(string); !ok {
			return fmt.Errorf("execution_graph node description is invalid")
		} else if description != "" && !validContractText(description) {
			return fmt.Errorf("execution_graph node description is invalid")
		}
	}
	for _, fieldName := range []string{"inputs", "outputs"} {
		raw, exists := metadata[fieldName]
		if !exists {
			continue
		}
		ports, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("execution_graph node ports must be arrays")
		}
		for _, port := range ports {
			if err := validateCapabilityPort(port); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateCapabilityPort(value any) error {
	port, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("execution_graph node port is invalid")
	}
	for key := range port {
		if !capabilityPortFields[key] {
			return fmt.Errorf("execution_graph node port is invalid")
		}
	}
	if !validContractText(port["name"]) || !validContractText(port["type"]) {
		return fmt.Errorf("execution_graph node port identity is invalid")
	}
	if raw, exists := port["required"]; exists {
		if _, ok := raw.(bool); !ok {
			return fmt.Errorf("execution_graph node port required must be boolean")
		}
	}
	if raw, exists := port["description"]; exists {
		description, ok := raw.(string)
		if !ok {
			return fmt.Errorf("execution_graph node port description is invalid")
		}
		if description != "" && !validContractText(description) {
			return fmt.Errorf("execution_graph node port description is invalid")
		}
	}
	return nil
}

func validContractText(value any) bool {
	text, ok := value.(string)
	if !ok || text == "" || text != strings.TrimSpace(text) {
		return false
	}
	for _, r := range text {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return utf8.ValidString(text)
}

func unmarshalStringAlias(raw map[string]json.RawMessage, primary, fallback string) (string, error) {
	if value, ok := raw[primary]; ok {
		var out string
		if err := json.Unmarshal(value, &out); err != nil {
			return "", err
		}
		return out, nil
	}
	if value, ok := raw[fallback]; ok {
		var out string
		if err := json.Unmarshal(value, &out); err != nil {
			return "", err
		}
		return out, nil
	}
	return "", fmt.Errorf("missing required field: %s", primary)
}

func nonEmptyStringSlice(field string, values []string) ([]string, error) {
	if values == nil {
		return []string{}, nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed, err := models.ValidateNonEmptyString(field, value)
		if err != nil {
			return nil, err
		}
		out = append(out, trimmed)
	}
	return out, nil
}

func isEvidenceStrength(value EvidenceStrength) bool {
	switch value {
	case EvidenceStrengthStrong, EvidenceStrengthWeak, EvidenceStrengthNone:
		return true
	}
	return false
}

func isTaskOutcomeLabel(value TaskOutcomeLabel) bool {
	switch value {
	case TaskOutcomeVerifiedSuccess, TaskOutcomeVerifiedFailure, TaskOutcomePartial, TaskOutcomeCancelled, TaskOutcomeUnknown:
		return true
	}
	return false
}

func isFailureDomain(value FailureDomain) bool {
	switch value {
	case FailureDomainOrchestration, FailureDomainSkillInput, FailureDomainSkillLogic, FailureDomainPermission,
		FailureDomainNetwork, FailureDomainExternalService, FailureDomainTimeout, FailureDomainCancelled, FailureDomainUnknown:
		return true
	}
	return false
}

func sortedStrings(values []string) []string {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
	return values
}

// formatPythonUTC 对齐 Python datetime.isoformat()（UTC 输出 +00:00，微秒为 0 时省略小数）。
func formatPythonUTC(t time.Time) string {
	utc := t.UTC()
	base := utc.Format("2006-01-02T15:04:05")
	if micro := utc.Nanosecond() / 1000; micro != 0 {
		return fmt.Sprintf("%s.%06d+00:00", base, micro)
	}
	return base + "+00:00"
}
