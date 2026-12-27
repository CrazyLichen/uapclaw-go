package cognition

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	op "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/op"
	cepersistence "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/persistence"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SolutionClassifyOp 基于完整轨迹重新分类属性。
// Python: update.py:20 SolutionClassifyOp
type SolutionClassifyOp struct{ op.OpBase }

// GenerateExperienceOp 从轨迹提取 description 与 experience。
// Python: update.py:88 GenerateExperienceOp
type GenerateExperienceOp struct{ op.OpBase }

// UpdateVectorStoreOp 将生成信息转为 CognitionMemory 节点并 upsert。
// Python: update.py:132 UpdateVectorStoreOp
type UpdateVectorStoreOp struct{ op.OpBase }

// PersistMemoryOp 将内存中的 Cognition 记忆持久化到磁盘/Milvus。
// Python: update.py:185 PersistMemoryOp
type PersistMemoryOp struct {
	op.OpBase
	helper *cepersistence.MemoryPersistenceHelper
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// cognitionAlgoName 持久化算法名。
	// Python: update.py:188 _ALGO_NAME = "cognition"
	cognitionAlgoName = "cognition"
	// maxRetries 摘要 LLM 调用重试次数。
	maxRetries = 5
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSolutionClassifyOp 创建 SolutionClassifyOp。
func NewSolutionClassifyOp(sc *cecontext.ServiceContext) *SolutionClassifyOp {
	return &SolutionClassifyOp{OpBase: *op.NewOpBase(sc)}
}

// NewGenerateExperienceOp 创建 GenerateExperienceOp。
func NewGenerateExperienceOp(sc *cecontext.ServiceContext) *GenerateExperienceOp {
	return &GenerateExperienceOp{OpBase: *op.NewOpBase(sc)}
}

// NewUpdateVectorStoreOp 创建 UpdateVectorStoreOp。
func NewUpdateVectorStoreOp(sc *cecontext.ServiceContext) *UpdateVectorStoreOp {
	return &UpdateVectorStoreOp{OpBase: *op.NewOpBase(sc)}
}

// NewPersistMemoryOp 创建 Cognition 记忆持久化操作。
func NewPersistMemoryOp(sc *cecontext.ServiceContext, helper *cepersistence.MemoryPersistenceHelper) *PersistMemoryOp {
	return &PersistMemoryOp{OpBase: *op.NewOpBase(sc), helper: helper}
}

// Execute 选择最佳轨迹并重分类属性。
// Python: update.py:23 SolutionClassifyOp.async_execute
func (o *SolutionClassifyOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) error {
	trajectories := trajectoriesFromContext(rc)
	if len(trajectories) == 0 {
		logger.Warn(logComponent).Msg("No trajectories found. Skipping.")
		return nil
	}
	isCorrectList := boolListFromContext(rc, "is_correct")
	scores := floatListFromContext(rc, "score")
	if len(scores) == 0 {
		scores = floatListFromContext(rc, "label")
	}
	bestIdx := 0
	foundTrue := false
	for i, ok := range isCorrectList {
		if ok {
			bestIdx = i
			foundTrue = true
			break
		}
	}
	if !foundTrue && len(scores) > 0 {
		maxScore := scores[0]
		for _, s := range scores[1:] {
			if s > maxScore {
				maxScore = s
			}
		}
		if maxScore > 0 {
			for i, s := range scores {
				if s == maxScore {
					bestIdx = i
					break
				}
			}
		}
	}
	if bestIdx >= len(trajectories) {
		bestIdx = 0
	}
	rc.Set("best_trajectory", trajectories[bestIdx])
	switch {
	case len(isCorrectList) > 0 && bestIdx < len(isCorrectList):
		rc.Set("best_is_correct", isCorrectList[bestIdx])
	case len(scores) > 0 && bestIdx < len(scores):
		rc.Set("best_is_correct", scores[bestIdx] != 0)
	default:
		rc.Set("best_is_correct", nil)
	}
	query, _ := cecontext.GetTyped[string](rc, "query")
	initialAttributes := stringAnyMapFromContext(rc, "query_attributes")
	schema := stringAnyMapFromContext(rc, "attribute_schema")
	if len(schema) == 0 {
		schema = map[string]any{"domain": []any{}, "intent": []any{}, "other": []any{}}
	}
	prompt := strings.ReplaceAll(CognitionSummaryPrompts.ClassifySolutionPrompt, "@@QUERY@@", query)
	prompt = strings.ReplaceAll(prompt, "@@INITIAL_ATTRIBUTES@@", jsonText(initialAttributes))
	prompt = strings.ReplaceAll(prompt, "@@TRAJECTORY@@", trajectories[bestIdx])
	prompt = strings.ReplaceAll(prompt, "@@CURRENT_SCHEMA@@", jsonTextIndent(schema))
	llm := o.LLM()
	if llm == nil {
		logger.Warn(logComponent).Msg("LLM not configured. Using initial attributes.")
		rc.Set("final_attributes", initialAttributes)
		return nil
	}
	keys := sortedKeys(schema)
	for attempt := 0; attempt < maxRetries; attempt++ {
		raw, err := llm.Generate(ctx, prompt, cecontext.WithTemperature(0.3))
		if err == nil {
			result := SafeJSONLoads(raw)
			if len(result) == 0 {
				err = fmt.Errorf("parsed JSON is empty")
			} else {
				final := make(map[string]any, len(keys))
				for _, k := range keys {
					final[k] = result[k]
				}
				rc.Set("final_attributes", final)
				logger.Debug(logComponent).Msg("Successfully classified solution")
				return nil
			}
		}
		logger.Warn(logComponent).Err(err).Int("attempt", attempt+1).Msg("Solution Classify attempt failed")
		if attempt == maxRetries-1 {
			logger.Error(logComponent).Msg("All solution classify attempts failed. Using initial attributes.")
			rc.Set("final_attributes", initialAttributes)
		}
	}
	return nil
}

// Execute 生成 description 与 experience。
// Python: update.py:91 GenerateExperienceOp.async_execute
func (o *GenerateExperienceOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) error {
	bestTrajectory, _ := cecontext.GetTyped[string](rc, "best_trajectory")
	bestIsCorrect := rc.Get("best_is_correct")
	query, _ := cecontext.GetTyped[string](rc, "query")
	prompt := strings.ReplaceAll(CognitionSummaryPrompts.WriteCognitionPrompt, "@@QUERY@@", query)
	prompt = strings.ReplaceAll(prompt, "@@TRAJECTORY@@", bestTrajectory)
	prompt = strings.ReplaceAll(prompt, "@@IS_CORRECT@@", pyBoolRepr(bestIsCorrect))
	llm := o.LLM()
	if llm == nil {
		logger.Warn(logComponent).Msg("LLM not configured. Setting empty experience.")
		rc.Set("generated_description", "LLM not available.")
		rc.Set("generated_experience", []string{"No insights extracted."})
		return nil
	}
	for attempt := 0; attempt < maxRetries; attempt++ {
		raw, err := llm.Generate(ctx, prompt, cecontext.WithTemperature(0.3))
		if err == nil {
			result := SafeJSONLoads(raw)
			description, _ := result["description"].(string)
			experienceRaw, isList := result["experience"].([]any)
			if description != "" && isList && len(experienceRaw) > 0 {
				experience := make([]string, 0, len(experienceRaw))
				for _, item := range experienceRaw {
					if item != nil {
						experience = append(experience, fmt.Sprint(item))
					}
				}
				rc.Set("generated_description", description)
				rc.Set("generated_experience", experience)
				logger.Debug(logComponent).Int("items", len(experience)).Msg("Successfully generated experience")
				return nil
			}
			err = fmt.Errorf("missing or invalid 'description'/'experience' keys in JSON")
		}
		logger.Warn(logComponent).Err(err).Int("attempt", attempt+1).Msg("Write Cognition attempt failed")
		if attempt == maxRetries-1 {
			logger.Error(logComponent).Msg("All write cognition attempts failed. Using fallback empty experience.")
		}
		rc.Set("generated_description", "The description of this task is not generated properly.")
		rc.Set("generated_experience", []string{""})
	}
	return nil
}

// Execute 将经验转为 CognitionMemory 并写入向量库。
// Python: update.py:135 UpdateVectorStoreOp.async_execute
func (o *UpdateVectorStoreOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) error {
	experienceRaw := rc.Get("generated_experience")
	experience, _ := experienceRaw.([]string)
	description, _ := cecontext.GetTyped[string](rc, "generated_description")
	attributes := stringAnyMapFromContext(rc, "final_attributes")
	bestIsCorrect := rc.Get("best_is_correct")
	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}
	query, _ := cecontext.GetTyped[string](rc, "query")
	if query == "" {
		query = "Unknown Query"
	}
	if len(experience) == 0 || len(attributes) == 0 {
		logger.Warn(logComponent).Msg("Missing experience or attributes. Skipping vector store update.")
		rc.Set("memories", []ceschema.CognitionMemory{})
		rc.Set("memory_ids", []string{})
		return nil
	}
	contentStr := jsonText(experience) + query
	sum := md5.Sum([]byte(contentStr))
	memID := "cog_" + hex.EncodeToString(sum[:])[:8]
	var isCorrect *bool
	if b, ok := bestIsCorrect.(bool); ok {
		isCorrect = &b
	}
	memory := ceschema.CognitionMemory{
		BaseMemory:  ceschema.BaseMemory{WorkspaceID: userID},
		ID:          memID,
		Query:       query,
		Description: description,
		Experience:  append([]string(nil), experience...),
		IsCorrect:   isCorrect,
		Attributes:  deepCopyAnyMap(attributes),
		CreatedAt:   time.Now().UTC(),
	}
	node := memory.ToVectorNode()
	vectorStore := o.VectorStore()
	embeddingModel := o.EmbeddingModel()
	if vectorStore == nil || embeddingModel == nil {
		logger.Error(logComponent).Msg("Vector store or Embedding model not configured. Memory lost.")
		rc.Set("memories", []ceschema.CognitionMemory{})
		rc.Set("memory_ids", []string{})
		return nil
	}
	embedding, err := embeddingModel.Embed(ctx, node.Content)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("Failed to upsert Cognition memory to vector store")
		rc.Set("memories", []ceschema.CognitionMemory{})
		rc.Set("memory_ids", []string{})
		return nil
	}
	node.Embedding = embedding
	if err := vectorStore.Upsert(ctx, node); err != nil {
		logger.Error(logComponent).Err(err).Msg("Failed to upsert Cognition memory to vector store")
		rc.Set("memories", []ceschema.CognitionMemory{})
		rc.Set("memory_ids", []string{})
		return nil
	}
	logger.Info(logComponent).Str("node_id", node.ID).Msg("Successfully upserted Cognition memory")
	rc.Set("memories", []ceschema.CognitionMemory{memory})
	rc.Set("memory_ids", []string{node.ID})
	return nil
}

// Execute 持久化 Cognition 记忆到磁盘/Milvus。
// Python: update.py:203 PersistMemoryOp.async_execute
func (o *PersistMemoryOp) Execute(ctx context.Context, rc *cecontext.RuntimeContext) error {
	userID, _ := cecontext.GetTyped[string](rc, "user_id")
	if userID == "" {
		userID = "default"
	}
	vectorStore := o.VectorStore()
	if vectorStore == nil {
		rc.Set("persist_count", 0)
		return nil
	}
	allNodes := vectorStore.GetAll(map[string]any{"workspace_id": userID, "type": "exp_memory"})
	if len(allNodes) == 0 {
		logger.Info(logComponent).Str("user_id", userID).Msg("PersistMemoryOp (Cognition): no memories to persist")
		rc.Set("persist_count", 0)
		return nil
	}
	nodesDict := make(map[string]any, len(allNodes))
	for _, node := range allNodes {
		nodesDict[node.ID] = node.ToDict()
	}
	if o.helper != nil {
		if err := o.helper.Save(ctx, userID, cognitionAlgoName, nodesDict); err != nil {
			logger.Error(logComponent).Err(err).Msg("Failed to persist Cognition memories")
			rc.Set("persist_count", 0)
			return nil
		}
	}
	rc.Set("persist_count", len(nodesDict))
	helperType := "none"
	if o.helper != nil {
		helperType = o.helper.PersistType()
	}
	logger.Info(logComponent).Int("count", len(nodesDict)).Str("user_id", userID).Str("helper_type", helperType).
		Msg("PersistMemoryOp (Cognition): persisted memories")
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// sortedKeys 返回排序后的 map 键列表。
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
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
		return "{}"
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// stringAnyMapFromContext 从运行时上下文读取 map[string]any 值。
func stringAnyMapFromContext(rc *cecontext.RuntimeContext, key string) map[string]any {
	if m, ok := cecontext.GetTyped[map[string]any](rc, key); ok && m != nil {
		return m
	}
	return map[string]any{}
}

// trajectoriesFromContext 从运行时上下文读取轨迹字符串列表。
func trajectoriesFromContext(rc *cecontext.RuntimeContext) []string {
	raw := rc.Get("trajectories")
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if item != nil {
				if s, ok := item.(string); ok {
					out = append(out, s)
				} else {
					out = append(out, fmt.Sprint(item))
				}
			}
		}
		return out
	default:
		return nil
	}
}

// boolListFromContext 从运行时上下文读取布尔列表。
func boolListFromContext(rc *cecontext.RuntimeContext, key string) []bool {
	raw := rc.Get(key)
	switch v := raw.(type) {
	case []bool:
		return v
	case []any:
		out := make([]bool, 0, len(v))
		for _, item := range v {
			if b, ok := item.(bool); ok {
				out = append(out, b)
			} else {
				out = append(out, false)
			}
		}
		return out
	case bool:
		return []bool{v}
	default:
		return nil
	}
}

// floatListFromContext 从运行时上下文读取浮点列表。
func floatListFromContext(rc *cecontext.RuntimeContext, key string) []float64 {
	raw := rc.Get(key)
	switch v := raw.(type) {
	case []float64:
		return v
	case []int:
		out := make([]float64, len(v))
		for i, x := range v {
			out[i] = float64(x)
		}
		return out
	case []any:
		out := make([]float64, 0, len(v))
		for _, item := range v {
			switch val := item.(type) {
			case float64:
				out = append(out, val)
			case int:
				out = append(out, float64(val))
			case bool:
				if val {
					out = append(out, 1)
				} else {
					out = append(out, 0)
				}
			default:
				out = append(out, 0)
			}
		}
		return out
	default:
		return nil
	}
}

// pyBoolRepr 按 Python 风格输出 bool/None 文本。
func pyBoolRepr(v any) string {
	switch val := v.(type) {
	case nil:
		return "None"
	case bool:
		if val {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprint(val)
	}
}

// deepCopyAnyMap 深拷贝 map 中的嵌套容器。
func deepCopyAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		switch val := v.(type) {
		case map[string]any:
			dst[k] = deepCopyAnyMap(val)
		case []any:
			cp := make([]any, len(val))
			copy(cp, val)
			dst[k] = cp
		case []string:
			dst[k] = append([]string(nil), val...)
		default:
			dst[k] = v
		}
	}
	return dst
}
