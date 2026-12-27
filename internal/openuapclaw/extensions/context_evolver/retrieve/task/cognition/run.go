package cognition

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	op "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/op"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// LoadSchemaOp 从 vector store 加载动态属性 schema。
// Python: run.py:29 LoadSchemaOp
type LoadSchemaOp struct{ op.OpBase }

// ClassifyQueryOp 用 LLM 将用户 query 分类到属性。
// Python: run.py:69 ClassifyQueryOp
type ClassifyQueryOp struct{ op.OpBase }

// RecallCognitionOp 基于属性与语义召回相关记忆。
// Python: run.py:115 RecallCognitionOp
type RecallCognitionOp struct {
	op.OpBase
	topK int
}

// RerankCognitionOp 用 LLM 重排召回的记忆。
// Python: run.py:189 RerankCognitionOp
type RerankCognitionOp struct {
	op.OpBase
	topK int
}

// RewriteMemoryOp 生成最终 memory string 与 RetrievedMemory 列表。
// Python: run.py:241 RewriteMemoryOp
type RewriteMemoryOp struct{ op.OpBase }

// ──────────────────────────── 常量 ────────────────────────────

const (
	// logComponent 日志组件常量
	logComponent = logger.ComponentAgentCore
	// defaultTopK 默认 topK
	defaultTopK = 5
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewLoadSchemaOp 创建 LoadSchemaOp。
func NewLoadSchemaOp(sc *cecontext.ServiceContext) *LoadSchemaOp {
	return &LoadSchemaOp{OpBase: *op.NewOpBase(sc)}
}

// NewClassifyQueryOp 创建 ClassifyQueryOp。
func NewClassifyQueryOp(sc *cecontext.ServiceContext) *ClassifyQueryOp {
	return &ClassifyQueryOp{OpBase: *op.NewOpBase(sc)}
}

// NewRecallCognitionOp 创建 RecallCognitionOp。
func NewRecallCognitionOp(sc *cecontext.ServiceContext, topK int) *RecallCognitionOp {
	if topK <= 0 {
		topK = defaultTopK
	}
	return &RecallCognitionOp{OpBase: *op.NewOpBase(sc), topK: topK}
}

// NewRerankCognitionOp 创建 RerankCognitionOp。
func NewRerankCognitionOp(sc *cecontext.ServiceContext, topK int) *RerankCognitionOp {
	if topK <= 0 {
		topK = defaultTopK
	}
	return &RerankCognitionOp{OpBase: *op.NewOpBase(sc), topK: topK}
}

// NewRewriteMemoryOp 创建 RewriteMemoryOp。
func NewRewriteMemoryOp(sc *cecontext.ServiceContext) *RewriteMemoryOp {
	return &RewriteMemoryOp{OpBase: *op.NewOpBase(sc)}
}

// Execute 加载 schema 与全部 Cognition 记忆。
// Python: run.py:32 LoadSchemaOp.async_execute
func (o *LoadSchemaOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) error {
	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}
	schema := map[string]any{"domain": []any{}, "intent": []any{}, "other": []any{}}
	allCognitions := []*ceschema.CognitionMemory{}
	vectorStore := o.VectorStore()
	if vectorStore == nil {
		logger.Warn(logComponent).Msg("Vector store not configured, using empty schema.")
		rc.Set("attribute_schema", schema)
		rc.Set("all_cognitions", allCognitions)
		return nil
	}
	nodes, err := vectorStore.Search(ctx, make([]float64, 2560), 10000, map[string]any{
		"workspace_id": userID, "type": "exp_memory",
	})
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("Error retrieving nodes from vector store")
	} else {
		for _, node := range nodes {
			cog := ceschema.NewCognitionMemoryFromVectorNode(node)
			if cog == nil {
				nodeID := ""
				if node != nil {
					nodeID = node.ID
				}
				logger.Warn(logComponent).Str("node_id", nodeID).Msg("Failed to parse cognition node")
				continue
			}
			allCognitions = append(allCognitions, cog)
			for k, v := range cog.Attributes {
				if _, exists := schema[k]; !exists {
					schema[k] = []any{}
				}
				if v != nil && !containsAttrValue(schema[k], v) {
					schema[k] = append(schema[k].([]any), v)
				}
			}
		}
	}
	rc.Set("attribute_schema", schema)
	rc.Set("all_cognitions", allCognitions)
	logger.Info(logComponent).Int("cognition_count", len(allCognitions)).Msg("Loaded cognitions, rebuilt dynamic schema")
	return nil
}

// Execute 用 LLM 分类 query 属性。
// Python: run.py:72 ClassifyQueryOp.async_execute
func (o *ClassifyQueryOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) error {
	query, _ := cecontext.GetTyped[string](rc, "query")
	schema := getStringAnyMap(rc, "attribute_schema", map[string]any{"domain": []any{}, "intent": []any{}, "other": []any{}})
	allKeys := sortedKeys(schema)
	llm := o.LLM()
	if llm == nil {
		logger.Warn(logComponent).Msg("LLM not configured. Skipping classification.")
		attrs := make(map[string]any, len(allKeys))
		for _, k := range allKeys {
			attrs[k] = nil
		}
		rc.Set("query_attributes", attrs)
		return nil
	}
	structured := make(map[string]any, len(schema))
	for k, v := range schema {
		if k != "other" {
			structured[k] = v
		}
	}
	prompt := strings.ReplaceAll(CognitionPrompts.ClassifyQueryPrompt, "@@ALL_KEYS@@", jsonText(allKeys))
	prompt = strings.ReplaceAll(prompt, "@@KEY_VALUE@@", jsonText(structured))
	prompt = strings.ReplaceAll(prompt, "@@EXISTING_OTHERS@@", jsonText(schema["other"]))
	prompt = strings.ReplaceAll(prompt, "@@QUERY@@", query)

	for attempt := 0; attempt < 5; attempt++ {
		raw, err := llm.Generate(ctx, prompt, cecontext.WithTemperature(0.3))
		if err == nil {
			result, parseErr := parseJSONObject(stripJSON(raw))
			if parseErr == nil {
				allStructuredNull := true
				for k := range structured {
					if v, exists := result[k]; exists && v != nil {
						allStructuredNull = false
						break
					}
				}
				if allStructuredNull && result["other"] == nil {
					err = fmt.Errorf("logical conflict: 'other' cannot be null if all structured keys are null")
				} else {
					attrs := make(map[string]any, len(allKeys))
					for _, k := range allKeys {
						attrs[k] = result[k]
					}
					rc.Set("query_attributes", attrs)
					return nil
				}
			} else {
				err = parseErr
			}
		}
		logger.Warn(logComponent).Err(err).Int("attempt", attempt+1).Msg("Classify Query attempt failed")
		if attempt == 4 {
			fallback := make(map[string]any, len(allKeys))
			for _, k := range allKeys {
				fallback[k] = nil
			}
			fallback["other"] = "Unclassified"
			rc.Set("query_attributes", fallback)
		}
	}
	return nil
}

// Execute 召回相关 Cognition 记忆。
// Python: run.py:122 RecallCognitionOp.async_execute
func (o *RecallCognitionOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) error {
	queryAttrs := getStringAnyMap(rc, "query_attributes", map[string]any{})
	allCognitions, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "all_cognitions")
	schema := getStringAnyMap(rc, "attribute_schema", map[string]any{})

	relevant := []*ceschema.CognitionMemory{}
	matchedIDs := map[string]struct{}{}
	assignedStructured := map[string]any{}
	for k, v := range queryAttrs {
		if k != "other" && v != nil {
			assignedStructured[k] = v
		}
	}
	if len(assignedStructured) > 0 {
		for _, cog := range allCognitions {
			match := true
			for k, v := range assignedStructured {
				if !attrEqual(cog.Attributes[k], v) {
					match = false
					break
				}
			}
			if match {
				relevant = append(relevant, cog)
				matchedIDs[cog.ID] = struct{}{}
			}
		}
		if len(relevant) == 0 {
			for _, cog := range allCognitions {
				anyMatch := false
				for k, v := range assignedStructured {
					if attrEqual(cog.Attributes[k], v) {
						anyMatch = true
						break
					}
				}
				if anyMatch {
					if _, seen := matchedIDs[cog.ID]; !seen {
						relevant = append(relevant, cog)
						matchedIDs[cog.ID] = struct{}{}
					}
				}
			}
		}
	}

	qOther, qOtherOK := queryAttrs["other"].(string)
	if !qOtherOK && queryAttrs["other"] != nil {
		qOther = fmt.Sprint(queryAttrs["other"])
	}
	existingOthers := anySlice(schema["other"])
	topOthers := existingOthers
	if qOther != "" && len(existingOthers) > 0 {
		if len(existingOthers) > o.topK && o.EmbeddingModel() != nil {
			embeddingModel := o.EmbeddingModel()
			texts := make([]string, 0, len(existingOthers))
			for _, item := range existingOthers {
				texts = append(texts, fmt.Sprint(item))
			}
			if qEmb, err := embeddingModel.Embed(ctx, qOther); err == nil {
				if tEmbs, err := embeddingModel.EmbedBatch(ctx, texts); err == nil {
					scores := cosineScores(tEmbs, qEmb)
					indices := make([]int, len(scores))
					for i := range indices {
						indices[i] = i
					}
					sort.SliceStable(indices, func(i, j int) bool { return scores[indices[i]] > scores[indices[j]] })
					if len(indices) > o.topK {
						indices = indices[:o.topK]
					}
					topOthers = make([]any, 0, len(indices))
					for _, idx := range indices {
						topOthers = append(topOthers, existingOthers[idx])
					}
				} else {
					logger.Warn(logComponent).Err(err).Msg("Semantic 'other' match failed, using all existing others")
				}
			} else {
				logger.Warn(logComponent).Err(err).Msg("Semantic 'other' match failed, using all existing others")
			}
		}
		for _, cog := range allCognitions {
			if _, seen := matchedIDs[cog.ID]; seen {
				continue
			}
			otherVal := cog.Attributes["other"]
			if otherVal != nil && containsAttrValue(topOthers, otherVal) {
				relevant = append(relevant, cog)
				matchedIDs[cog.ID] = struct{}{}
			}
		}
	}
	if len(relevant) == 0 {
		logger.Info(logComponent).Int("count", len(allCognitions)).Msg("No attribute/semantic match found. Using all cognitions as fallback candidates.")
		relevant = allCognitions
	}
	rc.Set("recalled_cognitions", relevant)
	logger.Info(logComponent).Int("count", len(relevant)).Msg("Recalled candidate cognitions")
	return nil
}

// Execute 用 LLM 重排候选记忆。
// Python: run.py:196 RerankCognitionOp.async_execute
func (o *RerankCognitionOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) error {
	relevant, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "recalled_cognitions")
	if len(relevant) <= o.topK {
		rc.Set("selected_cognitions", relevant)
		return nil
	}
	llm := o.LLM()
	if llm == nil {
		logger.Warn(logComponent).Msg("LLM not configured. Skipping reranking.")
		rc.Set("selected_cognitions", relevant[:o.topK])
		return nil
	}
	candidates := make([]map[string]any, 0, len(relevant))
	validIDs := map[string]struct{}{}
	for _, r := range relevant {
		candidates = append(candidates, map[string]any{"id": r.ID, "query": r.Query, "description": r.Description})
		validIDs[r.ID] = struct{}{}
	}
	currentQuery, _ := cecontext.GetTyped[string](rc, "query")
	prompt := strings.ReplaceAll(CognitionPrompts.RerankPrompt, "@@TOP_K@@", fmt.Sprint(o.topK))
	prompt = strings.ReplaceAll(prompt, "@@CURRENT_QUERY@@", currentQuery)
	prompt = strings.ReplaceAll(prompt, "@@CANDIDATES_JSON@@", jsonTextIndent(candidates))

	for attempt := 0; attempt < 5; attempt++ {
		raw, err := llm.Generate(ctx, prompt, cecontext.WithTemperature(0.3))
		if err == nil {
			var selectedRaw any
			if parseErr := json.Unmarshal([]byte(stripJSON(raw)), &selectedRaw); parseErr != nil {
				err = parseErr
			} else if arr, ok := selectedRaw.([]any); !ok {
				err = fmt.Errorf("expected a list of IDs, got %T", selectedRaw)
			} else {
				selectedSet := map[string]struct{}{}
				count := 0
				for _, sid := range arr {
					id := fmt.Sprint(sid)
					if _, valid := validIDs[id]; valid {
						selectedSet[id] = struct{}{}
						count++
						if count >= o.topK {
							break
						}
					}
				}
				selected := make([]*ceschema.CognitionMemory, 0, len(selectedSet))
				for _, r := range relevant {
					if _, ok := selectedSet[r.ID]; ok {
						selected = append(selected, r)
					}
				}
				rc.Set("selected_cognitions", selected)
				logger.Debug(logComponent).Msg("Successfully reranked cognitions")
				return nil
			}
		}
		logger.Warn(logComponent).Err(err).Int("attempt", attempt+1).Msg("Rerank attempt failed")
		if attempt == 4 {
			logger.Error(logComponent).Msg("All rerank attempts failed. Using top_k recalled items.")
			rc.Set("selected_cognitions", relevant[:o.topK])
		}
	}
	return nil
}

// Execute 生成最终 memory string 与检索条目。
// Python: run.py:244 RewriteMemoryOp.async_execute
func (o *RewriteMemoryOp) Execute(_ context.Context, rc *cecontext.RuntimeContext) error {
	selected, _ := cecontext.GetTyped[[]*ceschema.CognitionMemory](rc, "selected_cognitions")
	if len(selected) == 0 {
		logger.Info(logComponent).Msg("No cognitions selected, setting empty memory string.")
		rc.Set("memory_string", "")
		rc.Set("retrieved_memories", []ceschema.MemoryItem{})
		return nil
	}
	var catalog strings.Builder
	items := make([]ceschema.MemoryItem, 0, len(selected))
	i := 1
	for _, cog := range selected {
		for _, exp := range cog.Experience {
			fmt.Fprintf(&catalog, "- [%d]: %s\n", i, exp)
			i++
		}
		items = append(items, ceschema.CognitionRetrievedMemory{
			ID: cog.ID, Query: cog.Query, Description: cog.Description,
			Experience: append([]string(nil), cog.Experience...),
		})
	}
	rc.Set("memory_string", catalog.String())
	rc.Set("retrieved_memories", items)
	logger.Info(logComponent).Int("insight_count", i-1).Int("cognition_count", len(selected)).Msg("Generated memory string")
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// stripJSON 去除响应文本中的代码块围栏并提取 JSON。
func stripJSON(response string) string {
	text := strings.TrimSpace(response)
	if strings.HasPrefix(text, "```json") {
		text = text[7:]
	} else if strings.HasPrefix(text, "```") {
		text = text[3:]
	}
	text = strings.TrimSuffix(text, "```")
	return strings.TrimSpace(text)
}

// parseJSONObject 解析 JSON 对象文本。
func parseJSONObject(text string) (map[string]any, error) {
	var result map[string]any
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		return nil, err
	}
	if result == nil {
		result = map[string]any{}
	}
	return result, nil
}

// jsonText 将值序列化为紧凑 JSON 文本。
func jsonText(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// jsonTextIndent 将值序列化为带缩进的 JSON 文本。
func jsonTextIndent(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "[]"
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// sortedKeys 返回排序后的 map 键列表。
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// getStringAnyMap 从运行时上下文读取 map[string]any 值，缺失时返回回退值。
func getStringAnyMap(rc *cecontext.RuntimeContext, key string, fallback map[string]any) map[string]any {
	if m, ok := cecontext.GetTyped[map[string]any](rc, key); ok && m != nil {
		return m
	}
	return fallback
}

// containsAttrValue 判断属性值列表是否包含指定值。
func containsAttrValue(list any, value any) bool {
	for _, item := range anySlice(list) {
		if attrEqual(item, value) {
			return true
		}
	}
	return false
}

// anySlice 将任意值转为切片。
func anySlice(raw any) []any {
	switch v := raw.(type) {
	case []any:
		return v
	case []string:
		out := make([]any, len(v))
		for i, s := range v {
			out[i] = s
		}
		return out
	default:
		return []any{}
	}
}

// attrEqual 判断两个属性值是否相等。
func attrEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == b
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// cosineScores 计算向量间的余弦相似度。
func cosineScores(vecs [][]float64, query []float64) []float64 {
	qNorm := norm(query)
	out := make([]float64, len(vecs))
	for i, vec := range vecs {
		denom := norm(vec) * qNorm
		if denom == 0 || math.IsNaN(denom) {
			out[i] = 0
			continue
		}
		dot := 0.0
		n := len(vec)
		if len(query) < n {
			n = len(query)
		}
		for j := 0; j < n; j++ {
			dot += vec[j] * query[j]
		}
		s := dot / denom
		if math.IsNaN(s) {
			s = 0
		}
		out[i] = s
	}
	return out
}

// norm 计算向量范数。
func norm(vec []float64) float64 {
	sum := 0.0
	for _, v := range vec {
		sum += v * v
	}
	return math.Sqrt(sum)
}
