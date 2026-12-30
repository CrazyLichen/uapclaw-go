package observation

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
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

// EdgeIdentityFromObservation 由观测边构造点边身份（对齐 identity.py:94）。
// 端点内容哈希取静态索引；缺失时返回 nil（该边不参与归一化）。
func EdgeIdentityFromObservation(edge EvolutionGraphEdge, staticIndex *StaticGraphIndex) *EdgeIdentity {
	if staticIndex == nil {
		return nil
	}
	sourceID := NormalizeCapabilityID(edge.SourceID)
	targetID := NormalizeCapabilityID(edge.TargetID)
	sourceHash := staticIndex.ContentHashByID[sourceID]
	targetHash := staticIndex.ContentHashByID[targetID]
	if sourceHash == "" || targetHash == "" {
		return nil
	}
	relationType := edge.RelationType
	if relationType == "" {
		relationType = "can_feed"
	}
	return &EdgeIdentity{
		SourceID:          sourceID,
		TargetID:          targetID,
		RelationType:      relationType,
		SourceContentHash: sourceHash,
		TargetContentHash: targetHash,
	}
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
		"identity_schema":     PointEdgeIdentitySchema,
		"source_id":           e.SourceID,
		"target_id":           e.TargetID,
		"relation_type":       e.RelationType,
		"source_content_hash": e.SourceContentHash,
		"target_content_hash": e.TargetContentHash,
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

// normalizeJSONValue 将带 json tag 的结构体/切片/指针归一为 canonical/writer 可消费的通用值。
func normalizeJSONValue(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	switch typed := value.(type) {
	case json.Number, string, bool, float64, float32:
		return typed, nil
	}
	rv := reflect.ValueOf(value)
	for rv.Kind() == reflect.Interface || rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, nil
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Map:
		if rv.IsNil() {
			return map[string]any{}, nil
		}
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			item, err := normalizeJSONValue(iter.Value().Interface())
			if err != nil {
				return nil, err
			}
			out[fmt.Sprint(iter.Key().Interface())] = item
		}
		return out, nil
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return []any{}, nil
		}
		out := make([]any, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			item, err := normalizeJSONValue(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = item
		}
		return out, nil
	case reflect.Struct:
		typ := rv.Type()
		out := map[string]any{}
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if field.PkgPath != "" {
				continue
			}
			tag := field.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name := field.Name
			omitEmpty := false
			if tag != "" {
				parts := strings.Split(tag, ",")
				if parts[0] != "" {
					name = parts[0]
				}
				for _, option := range parts[1:] {
					if option == "omitempty" {
						omitEmpty = true
					}
				}
			}
			fv := rv.Field(i)
			if omitEmpty && fv.IsZero() {
				continue
			}
			if !fv.CanInterface() {
				continue
			}
			item, err := normalizeJSONValue(fv.Interface())
			if err != nil {
				return nil, err
			}
			out[name] = item
		}
		return out, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(rv.Uint()), nil
	case reflect.Float32:
		return float32(rv.Float()), nil
	case reflect.Float64:
		return rv.Float(), nil
	case reflect.Bool:
		return rv.Bool(), nil
	case reflect.String:
		return rv.String(), nil
	default:
		return value, nil
	}
}

// canonicalJSON 产出 Python json.dumps(sort_keys=True, ensure_ascii=False,
// separators=(",",":")) 等价的规范 JSON 文本（浮点走 pythonsem.PyFloatRepr）。
func canonicalJSON(value any) (string, error) {
	normalized, err := normalizeJSONValue(value)
	if err != nil {
		return "", err
	}
	return canonicalJSONNormalized(normalized)
}

// canonicalJSONNormalized 把已规范化的值序列化为规范 JSON 文本。
func canonicalJSONNormalized(value any) (string, error) {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		var builder strings.Builder
		builder.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				builder.WriteByte(',')
			}
			encodedKey, err := encodeJSONString(key)
			if err != nil {
				return "", err
			}
			builder.WriteString(encodedKey)
			builder.WriteByte(':')
			encodedValue, err := canonicalJSONNormalized(v[key])
			if err != nil {
				return "", err
			}
			builder.WriteString(encodedValue)
		}
		builder.WriteByte('}')
		return builder.String(), nil
	case map[string]string:
		converted := make(map[string]any, len(v))
		for key, item := range v {
			converted[key] = item
		}
		return canonicalJSONNormalized(converted)
	case []any:
		var builder strings.Builder
		builder.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				builder.WriteByte(',')
			}
			encoded, err := canonicalJSONNormalized(item)
			if err != nil {
				return "", err
			}
			builder.WriteString(encoded)
		}
		builder.WriteByte(']')
		return builder.String(), nil
	case []map[string]any:
		items := make([]any, len(v))
		for i := range v {
			items[i] = v[i]
		}
		return canonicalJSONNormalized(items)
	case []string:
		items := make([]any, len(v))
		for i := range v {
			items[i] = v[i]
		}
		return canonicalJSONNormalized(items)
	case string:
		return encodeJSONString(v)
	case float64:
		return pythonsem.PyFloatRepr(v), nil
	case float32:
		return pythonsem.PyFloatRepr(float64(v)), nil
	case bool:
		if v {
			return "true", nil
		}
		return "false", nil
	case nil:
		return "null", nil
	case int:
		return fmt.Sprintf("%d", v), nil
	case int64:
		return fmt.Sprintf("%d", v), nil
	case json.Number:
		return v.String(), nil
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
}

// encodeJSONString 编码 JSON 字符串（不转义 HTML 字符，保持中文原文）。
func encodeJSONString(value string) (string, error) {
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
