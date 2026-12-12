package graph

import (
	"fmt"
	"sort"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 常量 ────────────────────────────

// allowedRelationTypes 允许的关系类型白名单（对齐 models.py:12 ALLOWED_RELATION_TYPES frozenset）
var allowedRelationTypes = map[string]bool{"can_feed": true}

// ──────────────────────────── 结构体 ────────────────────────────

// GraphDiagnostic 图构建期结构化诊断。
// 对齐 models.py:20
type GraphDiagnostic struct {
	// Stage 诊断阶段
	Stage string
	// Severity 严重级别
	Severity string
	// Code 诊断码
	Code string
	// Message 诊断消息
	Message string
	// SkillID 关联 Skill 标识
	SkillID string
	// Details 附加明细
	Details map[string]any
}

// SkillRegistry 按 Skill ID 校验登记的注册表。
// 对齐 models.py:42
type SkillRegistry struct {
	// Skills 按 Skill ID 索引的指纹
	Skills map[string]fingerprint.FingerprintLike
	// Diagnostics 构建诊断
	Diagnostics []GraphDiagnostic
}

// RelationCandidate 供 LLM 复审的廉价确定性 Skill 对候选。
// 对齐 models.py:53
type RelationCandidate struct {
	// SourceID 源 Skill 标识
	SourceID string
	// TargetID 目标 Skill 标识
	TargetID string
	// RelationHints 关系提示
	RelationHints []string
	// CandidateMethods 候选方法
	CandidateMethods []string
	// Priority 优先级
	Priority string
	// Evidence 证据
	Evidence map[string]any
}

// LLMMatch schema 归一化后的 LLM 关系判定。
// 对齐 models.py:80
type LLMMatch struct {
	// SourceID 源 Skill 标识
	SourceID string
	// TargetID 目标 Skill 标识
	TargetID string
	// RelationType 关系类型
	RelationType string
	// Confidence 置信度
	Confidence float64
	// Method 判定方法
	Method string
	// Reasons 判定理由
	Reasons []string
	// SupportingFields 支撑字段
	SupportingFields map[string]any
	// CandidateID 关联候选标识
	CandidateID string
	// Accepted 是否采纳
	Accepted bool
	// Diagnostics 诊断
	Diagnostics []string
	// Raw 原始输出
	Raw map[string]any
}

// GraphNode 类型化图谱节点。
// 对齐 models.py:112
type GraphNode struct {
	// ID 节点标识
	ID string
	// Type 节点类型
	Type string
	// Label 展示标签
	Label string
	// Properties 节点属性
	Properties map[string]any
}

// GraphEdge 类型化图谱边。
// 对齐 models.py:130
type GraphEdge struct {
	// Source 源节点标识
	Source string
	// Target 目标节点标识
	Target string
	// Type 关系类型
	Type string
	// Confidence 置信度（默认 1.0）
	Confidence float64
	// Method 产出方法（默认 deterministic）
	Method string
	// Evidence 证据
	Evidence map[string]any
}

// SkillGraph Skill 图谱节点与类型化边。
// 对齐 models.py:156
type SkillGraph struct {
	// Nodes 节点列表
	Nodes []GraphNode
	// Edges 边列表
	Edges []GraphEdge
}

// GraphLookup 在线图谱检索与规划使用的查询表。
// 对齐 models.py:170
type GraphLookup struct {
	// ByOutput 按产物名索引
	ByOutput map[string][]string
	// ByInput 按参数名索引
	ByInput map[string][]string
	// ByDataType 按数据类型索引
	ByDataType map[string][]string
	// Neighbors 邻居索引
	Neighbors map[string][]string
	// UpstreamByInput 按参数名的上游索引
	UpstreamByInput map[string][]string
	// DownstreamByOutput 按产物名的下游索引
	DownstreamByOutput map[string][]string
	// ByTextTerm 按文本词项索引
	ByTextTerm map[string][]string
}

// BuildManifest 在线加载入口使用的清单。
// 对齐 models.py:194
type BuildManifest struct {
	// SchemaVersion schema 版本
	SchemaVersion string
	// Artifacts 工件文件清单
	Artifacts map[string]string
	// Thresholds 关系阈值
	Thresholds map[string]float64
	// PlanningDefaults 规划默认参数
	PlanningDefaults map[string]any
	// CandidateGeneration 候选生成配置
	CandidateGeneration map[string]any
	// LLM LLM 配置
	LLM map[string]any
	// CreatedAt 创建时间
	CreatedAt string
}

// GraphConstructionResult 完整图构建结果。
// 对齐 models.py:244
type GraphConstructionResult struct {
	// Manifest 构建清单
	Manifest BuildManifest
	// Skills 归一化指纹列表
	Skills []fingerprint.FingerprintLike
	// Candidates 关系候选
	Candidates []RelationCandidate
	// LLMMatches LLM 判定
	LLMMatches []LLMMatch
	// Graph Skill 图谱
	Graph SkillGraph
	// Lookup 查询表
	Lookup GraphLookup
	// Diagnostics 诊断
	Diagnostics []GraphDiagnostic
}

// ──────────────────────────── 导出函数 ────────────────────────────

// IsAllowedRelationType 关系类型是否在白名单内（ALLOWED_RELATION_TYPES 成员判定）
func IsAllowedRelationType(relationType string) bool {
	return allowedRelationTypes[relationType]
}

// ToDict 诊断的图谱表示（对齐 models.py:30 to_dict：skill_id 键名映射为 capability_id）
func (d GraphDiagnostic) ToDict() map[string]any {
	details := d.Details
	if details == nil {
		details = map[string]any{}
	}
	return map[string]any{
		"capability_id": d.SkillID,
		"stage":         d.Stage,
		"severity":      d.Severity,
		"code":          d.Code,
		"message":       d.Message,
		"details":       details,
	}
}

// OrderedSkills 按 Skill ID 升序返回指纹（对齐 models.py:48）
func (r *SkillRegistry) OrderedSkills() []fingerprint.FingerprintLike {
	ids := make([]string, 0, len(r.Skills))
	for id := range r.Skills {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]fingerprint.FingerprintLike, 0, len(ids))
	for _, id := range ids {
		out = append(out, r.Skills[id])
	}
	return out
}

// Key 候选对的确定性键（对齐 models.py:64 property）
func (c *RelationCandidate) Key() string {
	return fmt.Sprintf("%s->%s", c.SourceID, c.TargetID)
}

// ToDict 候选的图谱表示（对齐 models.py:68）
func (c *RelationCandidate) ToDict() map[string]any {
	relationHints := c.RelationHints
	if relationHints == nil {
		relationHints = []string{}
	}
	candidateMethods := c.CandidateMethods
	if candidateMethods == nil {
		candidateMethods = []string{}
	}
	evidence := c.Evidence
	if evidence == nil {
		evidence = map[string]any{}
	}
	return map[string]any{
		"candidate_id":      c.Key(),
		"source_id":         c.SourceID,
		"target_id":         c.TargetID,
		"relation_hints":    relationHints,
		"candidate_methods": candidateMethods,
		"priority":          c.Priority,
		"evidence":          evidence,
	}
}

// ToDict LLM 判定的图谱表示（对齐 models.py:95）
func (m *LLMMatch) ToDict() map[string]any {
	reasons := m.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	supporting := m.SupportingFields
	if supporting == nil {
		supporting = map[string]any{}
	}
	diagnostics := m.Diagnostics
	if diagnostics == nil {
		diagnostics = []string{}
	}
	raw := m.Raw
	if raw == nil {
		raw = map[string]any{}
	}
	return map[string]any{
		"candidate_id":      m.CandidateID,
		"source_id":         m.SourceID,
		"target_id":         m.TargetID,
		"relation_type":     m.RelationType,
		"confidence":        m.Confidence,
		"method":            m.Method,
		"reasons":           reasons,
		"supporting_fields": supporting,
		"accepted":          m.Accepted,
		"diagnostics":       diagnostics,
		"raw":               raw,
	}
}

// Key 边的确定性键（对齐 models.py:141 property）
func (e *GraphEdge) Key() string {
	return fmt.Sprintf("%s->%s:%s", e.Source, e.Target, e.Type)
}

// ToDict 节点的图谱表示（对齐 models.py:121）
func (n *GraphNode) ToDict() map[string]any {
	properties := n.Properties
	if properties == nil {
		properties = map[string]any{}
	}
	return map[string]any{
		"id":         n.ID,
		"type":       n.Type,
		"label":      n.Label,
		"properties": properties,
	}
}

// ToDict 边的图谱表示（对齐 models.py:145）
func (e *GraphEdge) ToDict() map[string]any {
	evidence := e.Evidence
	if evidence == nil {
		evidence = map[string]any{}
	}
	return map[string]any{
		"source":     e.Source,
		"target":     e.Target,
		"type":       e.Type,
		"confidence": e.Confidence,
		"method":     e.Method,
		"evidence":   evidence,
	}
}

// ToDict Skill 图谱的表示（对齐 models.py:162）
func (g *SkillGraph) ToDict() map[string]any {
	nodes := make([]map[string]any, 0, len(g.Nodes))
	for i := range g.Nodes {
		nodes = append(nodes, g.Nodes[i].ToDict())
	}
	edges := make([]map[string]any, 0, len(g.Edges))
	for i := range g.Edges {
		edges = append(edges, g.Edges[i].ToDict())
	}
	return map[string]any{"nodes": nodes, "edges": edges}
}

// ToDict 查询表的表示（对齐 models.py:181）
func (l *GraphLookup) ToDict() map[string]any {
	return map[string]any{
		"by_output":            l.ByOutput,
		"by_input":             l.ByInput,
		"by_data_type":         l.ByDataType,
		"neighbors":            l.Neighbors,
		"upstream_by_input":    l.UpstreamByInput,
		"downstream_by_output": l.DownstreamByOutput,
		"by_text_term":         l.ByTextTerm,
	}
}

// ToDict 清单的表示（对齐 models.py:231）
func (m *BuildManifest) ToDict() map[string]any {
	return map[string]any{
		"schema_version":       m.SchemaVersion,
		"artifacts":            m.Artifacts,
		"thresholds":           m.Thresholds,
		"planning_defaults":    m.PlanningDefaults,
		"candidate_generation": m.CandidateGeneration,
		"llm":                  m.LLM,
		"created_at":           m.CreatedAt,
	}
}

// NewGraphEdge 带默认值构造边（对齐 dataclass 默认 confidence=1.0/method=deterministic）
func NewGraphEdge(source, target, edgeType string) GraphEdge {
	return GraphEdge{Source: source, Target: target, Type: edgeType, Confidence: 1.0, Method: "deterministic"}
}

// NewGraphNode 带默认值构造节点（对齐 dataclass 默认 properties 空字典）
func NewGraphNode(id, nodeType, label string) GraphNode {
	return GraphNode{ID: id, Type: nodeType, Label: label, Properties: map[string]any{}}
}

// NewBuildManifest 带默认值构造清单（对齐 models.py:198-228 默认工厂）
func NewBuildManifest() *BuildManifest {
	return &BuildManifest{
		SchemaVersion: "Orchestration-graph-v1",
		Artifacts: map[string]string{
			"skills":        "skills.json",
			"graph":         "skill_graph.json",
			"graph_lookup":  "graph_lookup.json",
			"llm_matches":   "llm_matches.json",
			"diagnostics":   "diagnostics.json",
			"io_name_vocab": "io_name_vocab.json",
		},
		Thresholds: map[string]float64{"can_feed": 0.7},
		PlanningDefaults: map[string]any{
			"min_edge_confidence":    0.7,
			"max_depth":              4,
			"max_plans":              20,
			"max_branch":             8,
			"max_entry_skills":       40,
			"top_m":                  12,
			"top_k":                  3,
			"include_candidates":     true,
			"conservative_reject":    true,
			"enable_backward_search": true,
		},
		CandidateGeneration: map[string]any{},
		LLM:                 map[string]any{},
		CreatedAt:           time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00"),
	}
}
