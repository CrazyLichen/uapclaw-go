// Package observation 提供 Symphony 观测域的稳定边身份与静态图谱校验助手。
//
// 本包为 16.6a 批一前置件：仅落地 observation/identity.py 中无 contracts
// 依赖的部分（POINT_EDGE_IDENTITY_SCHEMA 常量为 planning/runtime.go 的硬依赖；
// EdgeIdentity/StaticGraphIndex 为 16.8 经验侧消费面）。依赖 contracts.py
// 真身类型的 EdgeIdentityFromObservation 及 contracts/service/store 主体
// ⤴️16.10 与观测桩回收同批落地（勘误 D-16.6a-6）。
//
// 文件目录：
//
//	observation/
//	├── doc.go           # 包文档
//	└── identity.go     # 稳定边身份与静态图谱索引（identity.py 部分移植）
//
// 对应 Python 代码：openjiuwen/symphony/observation/identity.py（部分）·
// 其余（contracts/service/store）⤴️16.10。
package observation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"bytes"
	"fmt"
	"sort"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EdgeIdentity 绑定端点内容的点边迁移（对齐 identity.py:54 EdgeIdentity）。
type EdgeIdentity struct {
	// SourceID 源能力 ID（已归一）
	SourceID string
	// TargetID 目标能力 ID（已归一）
	TargetID string
	// RelationType 关系类型
	RelationType string
	// SourceContentHash 源端内容哈希
	SourceContentHash string
	// TargetContentHash 目标端内容哈希
	TargetContentHash string
}

// StaticGraphIndex 由单一不可变静态工件导出的身份与 schema 索引（对齐 identity.py:79）。
type StaticGraphIndex struct {
	// Revision 工件版本
	Revision string
	// CapabilityIDs 能力 ID 集合（frozenset 语义）
	CapabilityIDs map[string]bool
	// GraphHashByID 能力 ID → 图身份哈希
	GraphHashByID map[string]string
	// ContentHashByID 能力 ID → 内容哈希
	ContentHashByID map[string]string
	// EdgesByIdentity 身份哈希 → 原始边
	EdgesByIdentity map[string]map[string]any
	// EdgeIdentities 身份哈希 → 边身份
	EdgeIdentities map[string]*EdgeIdentity
}

// ──────────────────────────── 常量 ────────────────────────────

// PointEdgeIdentitySchema 点边身份 schema 版本（对齐 identity.py:12）。
const PointEdgeIdentitySchema = "symphony.point-edge.v1"

// ──────────────────────────── 导出函数 ────────────────────────────

// StableHash 以确定性键序哈希一个 JSON 兼容值（对齐 identity.py:15 stable_hash；
// 自含实现，禁止复用 orchestration 包助手——planning→observation 单向依赖，防 import cycle）。
func StableHash(value any) string {
	payload, err := canonicalJSON(value)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// CapabilityKey 构造「类型:ID」能力键（对齐 identity.py:22 capability_key）。
func CapabilityKey(capabilityType, capabilityID string) string {
	return strings.ToLower(strings.TrimSpace(capabilityType)) + ":" + NormalizeCapabilityID(capabilityID)
}

// NormalizeCapabilityID 归一能力 ID：剥 skill:/capability: 前缀（对齐 identity.py:26）。
func NormalizeCapabilityID(value any) string {
	return strings.TrimPrefix(strings.TrimPrefix(pyString(value), "skill:"), "capability:")
}

// NormalizePortMappings 归一端口映射为去重有序元组集（对齐 identity.py:30）。
// 仅保留 source_output/target_input 均非空（trim 后）的项；按规范化键排序去重。
func NormalizePortMappings(values []map[string]any) []map[string]string {
	seen := make(map[string]map[string]string)
	for _, value := range values {
		normalized := make(map[string]string, 2)
		for _, key := range []string{"source_output", "target_input"} {
			raw := pyString(value[key])
			if strings.TrimSpace(raw) != "" {
				normalized[key] = strings.TrimSpace(raw)
			}
		}
		if normalized["source_output"] == "" || normalized["target_input"] == "" {
			continue
		}
		seen[normalized["source_output"]+"\x00"+normalized["target_input"]] = normalized
	}
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]map[string]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, seen[key])
	}
	return out
}

// StaticEdgePortMappings 提取静态边的端口映射（对齐 identity.py:45；
// 优先 evidence.supporting_fields.port_mappings，回落 evidence.port_mappings）。
func StaticEdgePortMappings(edge map[string]any) []map[string]string {
	evidence, _ := edge["evidence"].(map[string]any)
	supporting, _ := evidence["supporting_fields"].(map[string]any)
	raw := supporting["port_mappings"]
	if raw == nil {
		raw = evidence["port_mappings"]
	}
	items, _ := raw.([]any)
	values := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			values = append(values, m)
		}
	}
	return NormalizePortMappings(values)
}

// BuildStaticGraphIndex 由静态工件 payload 构建身份索引（对齐 identity.py:113）。
func BuildStaticGraphIndex(revision string, payload map[string]any) *StaticGraphIndex {
	capabilities := mappingItems(payload["capabilities"])
	graphHashes, _ := payload["graph_identity_hashes"].(map[string]any)
	contentHashes, _ := payload["capability_hashes"].(map[string]any)

	graphHashByID := make(map[string]string)
	contentHashByID := make(map[string]string)
	capabilityIDs := make(map[string]bool)
	for _, capability := range capabilities {
		capabilityID := NormalizeCapabilityID(firstNonNil(capability["capability_id"], capability["id"]))
		capabilityType := pyString(firstNonNil(capability["capability_type"], capability["type"], "skill"))
		identityKey := CapabilityKey(capabilityType, capabilityID)
		graphHashByID[capabilityID] = pyString(orDefault(graphHashes[identityKey], ""))
		contentHashByID[capabilityID] = pyString(orDefault(contentHashes[identityKey], ""))
		capabilityIDs[capabilityID] = true
	}

	edgesByIdentity := make(map[string]map[string]any)
	edgeIdentities := make(map[string]*EdgeIdentity)
	edgeItems, _ := payload["edges"].([]any)
	for _, item := range edgeItems {
		edge, ok := item.(map[string]any)
		if !ok {
			continue
		}
		sourceID := NormalizeCapabilityID(edge["source"])
		targetID := NormalizeCapabilityID(edge["target"])
		identity := &EdgeIdentity{
			SourceID:          sourceID,
			TargetID:          targetID,
			RelationType:      pyString(orDefault(edge["type"], "can_feed")),
			SourceContentHash: contentHashByID[sourceID],
			TargetContentHash: contentHashByID[targetID],
		}
		hash := identity.IdentityHash()
		edgesByIdentity[hash] = edge
		edgeIdentities[hash] = identity
	}

	return &StaticGraphIndex{
		Revision:        revision,
		CapabilityIDs:   capabilityIDs,
		GraphHashByID:   graphHashByID,
		ContentHashByID: contentHashByID,
		EdgesByIdentity: edgesByIdentity,
		EdgeIdentities:  edgeIdentities,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// IdentityHash 返回身份哈希（对齐 identity.py:64 identity_hash property）。
func (e *EdgeIdentity) IdentityHash() string {
	return StableHash(e.ToDict())
}

// ToDict 投影为字典（对齐 identity.py:68 to_dict）。
func (e *EdgeIdentity) ToDict() map[string]any {
	return map[string]any{
		"identity_schema":      PointEdgeIdentitySchema,
		"source_id":            e.SourceID,
		"target_id":            e.TargetID,
		"relation_type":        e.RelationType,
		"source_content_hash":  e.SourceContentHash,
		"target_content_hash":  e.TargetContentHash,
	}
}

// ValidatesNodes 校验节点 ID 全部为已知能力（对齐 identity.py:90）。
func (s *StaticGraphIndex) ValidatesNodes(nodeIDs []string) bool {
	for _, value := range nodeIDs {
		if !s.CapabilityIDs[NormalizeCapabilityID(value)] {
			return false
		}
	}
	return true
}

// canonicalJSON 产出 Python json.dumps(sort_keys=True, ensure_ascii=False,
// separators=(",",":")) 等价的规范 JSON 文本。
func canonicalJSON(value any) (string, error) {
	buf := &bytes.Buffer{}
	encoder := json.NewEncoder(buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// pyString 等价 Python str(value or "")：nil/空串归空，其余走 fmt（D-16.6a-4 同款）。
func pyString(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", value)
}

// mappingItems 提取 []any 中的 map 项（等价 Python isinstance(item, Mapping) 过滤）。
func mappingItems(raw any) []map[string]any {
	items, _ := raw.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// firstNonNil 返回首个非 nil 参数（等价 Python `a or b` 的取值序）。
func firstNonNil(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// orDefault 值为 nil/空串时回默认（等价 Python `x or default`）。
func orDefault(value any, def any) any {
	if value == nil {
		return def
	}
	if s, ok := value.(string); ok && s == "" {
		return def
	}
	return value
}
