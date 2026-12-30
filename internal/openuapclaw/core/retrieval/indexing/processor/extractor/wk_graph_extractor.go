package extractor

// wk_graph_extractor.go 图谱抽取（31.5u：WeKnora internal/application/service/
// graph.go graphBuilder 一比一移植——实体抽取/关系抽取/合并逻辑/批量并发；
// 用户裁决图谱抽取层对齐 WK，偏离 openjiuwen 13.17 对齐口径，spec §27 登记。
// 不移植：WK 图存储层（calculateWeights/calculateDegrees/graph repo）——
// 产物桥接为 []common.Triple 进本仓独立 triple 索引（检索链 GraphRetriever
// 零改动；ChunkIDs 多源 → 每 (元素, chunk) 对一行展开）。

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 常量 ────────────────────────────

// WKEntity 实体（WeKnora types.Entity 同构）
type WKEntity struct {
	ID          string   `json:"id"`
	ChunkIDs    []string `json:"chunk_ids"`
	Frequency   int      `json:"frequency"`
	Title       string   `json:"title"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
}

// WKRelationship 关系（WeKnora types.Relationship 同构）
type WKRelationship struct {
	ID          string   `json:"id"`
	ChunkIDs    []string `json:"chunk_ids"`
	Source      string   `json:"source"`
	Target      string   `json:"target"`
	Description string   `json:"description"`
	Strength    int      `json:"strength"`
}

// WKGraphExtractor 图谱抽取器（graphBuilder 抽取层移植）
type WKGraphExtractor struct {
	// llmClient LLM 客户端（与 TripleExtractor 同型）
	llmClient *llm.Model
	// language 抽取描述语言（WeKnora {{language}} 占位——RenderPromptPlaceholders）
	language string
	// entityMapByTitle / entityMap / relationshipMap 合并态（graph.go 同款互斥保护）
	entityMapByTitle map[string]*WKEntity
	entityMap        map[string]*WKEntity
	relationshipMap  map[string]*WKRelationship
	mu               sync.Mutex
	// jobMu 抽取任务串行闸（worker 级共享实例——Extract 按次重置合并态后
	// 必须串行化整程，防止并发任务的实体/关系写交错）
	jobMu sync.Mutex
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// wkDefaultLLMTemperature 低温度保证确定性抽取（graph.go:25）
	wkDefaultLLMTemperature = 0.1
	// wkMinEntitiesForRelation 关系抽取最少实体数（graph.go:46）
	wkMinEntitiesForRelation = 2
	// wkDefaultRelationBatchSize 关系抽取分批大小（graph.go:44）
	wkDefaultRelationBatchSize = 5
	// wkMaxConcurrentEntity/Relation 并发上限（graph.go:38/41）
	wkMaxConcurrentEntity   = 4
	wkMaxConcurrentRelation = 4
)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewWKGraphExtractor 构造（language 缺省 "Chinese"——WeKnora
// LanguageNameFromContext 的常见回退）
func NewWKGraphExtractor(llmClient *llm.Model, language string) *WKGraphExtractor {
	if language == "" {
		language = "Chinese"
	}
	return &WKGraphExtractor{
		llmClient:        llmClient,
		language:         language,
		entityMapByTitle: map[string]*WKEntity{},
		entityMap:        map[string]*WKEntity{},
		relationshipMap:  map[string]*WKRelationship{},
	}
}

// Extract 实现 extractor.Extractor：BuildGraph 抽取半区移植（逐 chunk 实体
// 并发 → 分批关系并发 → 桥接 Triple；权重/度数为图存储层不移植）。
func (w *WKGraphExtractor) Extract(ctx context.Context, chunks []common.TextChunk, _ ...ExtractOption) ([]common.Triple, error) {
	if w.llmClient == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbTripleExtractionProcessError,
			exception.WithParam("error_msg", "llm client is nil"))
	}
	// 方案 A（2026-12-07 拍板）：抽取态按次重建 + 整程串行。worker 级共享
	// 实例原先 entityMap/relationshipMap 跨任务累积——跨 KB 实体污染（ChunkIDs
	// 指到别的库的 chunk）、重解析重复膨胀、并发任务写交错；整程持 jobMu +
	// 入口清空恢复 graphBuilder per-request 语义（跨文档合并语义由检索侧
	// 种子直查路承担，见 spec §27）
	w.jobMu.Lock()
	defer w.jobMu.Unlock()
	w.mu.Lock()
	w.entityMapByTitle = map[string]*WKEntity{}
	w.entityMap = map[string]*WKEntity{}
	w.relationshipMap = map[string]*WKRelationship{}
	w.mu.Unlock()
	// ① 实体抽取：逐 chunk 并发（graph.go BuildGraph 实体段；errgroup limit 4）
	type entResult struct {
		idx  int
		ents []*WKEntity
	}
	entSem := make(chan struct{}, wkMaxConcurrentEntity)
	entResults := make([]entResult, len(chunks))
	var wg sync.WaitGroup
	for i := range chunks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			entSem <- struct{}{}
			defer func() { <-entSem }()
			ents, err := w.extractEntities(ctx, chunks[i])
			if err != nil {
				logger.Error(logComponent).Str("chunk_id", chunks[i].ID).Err(err).
					Msg("Failed to extract entities from chunk")
				return // 单块失败跳过（WK extractEntities 错误日志继续）
			}
			entResults[i] = entResult{idx: i, ents: ents}
		}(i)
	}
	wg.Wait()

	// ② 关系抽取：分批（relationChunkSize=5）并发（graph.go 关系段）
	type relBatch struct {
		chunks   []common.TextChunk
		entities []*WKEntity
	}
	var batches []relBatch
	for start := 0; start < len(chunks); start += wkDefaultRelationBatchSize {
		end := start + wkDefaultRelationBatchSize
		if end > len(chunks) {
			end = len(chunks)
		}
		var ents []*WKEntity
		for j := start; j < end && j < len(entResults); j++ {
			ents = append(ents, entResults[j].ents...)
		}
		if len(ents) < wkMinEntitiesForRelation {
			continue
		}
		batches = append(batches, relBatch{chunks: chunks[start:end], entities: ents})
	}
	relSem := make(chan struct{}, wkMaxConcurrentRelation)
	var relWG sync.WaitGroup
	for _, b := range batches {
		relWG.Add(1)
		go func(b relBatch) {
			defer relWG.Done()
			relSem <- struct{}{}
			defer func() { <-relSem }()
			if err := w.extractRelationships(ctx, b.chunks, b.entities); err != nil {
				logger.Error(logComponent).Err(err).
					Msg("Failed to extract relationships for batch")
			}
		}(b)
	}
	relWG.Wait()

	// ③ 桥接 Triple（entity/relationship × ChunkIDs 多行展开——每行 metadata
	// chunk_id 单键，GraphRetriever fetchTriples/fetchChunks 零改动）
	triples := make([]common.Triple, 0)
	for _, e := range w.sortedEntities() {
		for _, cid := range e.ChunkIDs {
			triples = append(triples, common.Triple{
				Subject:   e.Title,
				Predicate: e.Type,
				Object:    e.Description,
				Metadata: map[string]any{
					"chunk_id": cid, "kind": "entity",
					"title": e.Title, "type": e.Type, "description": e.Description,
					"frequency": e.Frequency,
				},
			})
		}
	}
	for _, r := range w.sortedRelationships() {
		for _, cid := range r.ChunkIDs {
			triples = append(triples, common.Triple{
				Subject:   r.Source,
				Predicate: fmt.Sprintf("strength %d", r.Strength),
				Object:    r.Description,
				Metadata: map[string]any{
					"chunk_id": cid, "kind": "relationship",
					"source": r.Source, "target": r.Target,
					"description": r.Description, "strength": r.Strength,
				},
			})
		}
	}
	return triples, nil
}

// Process Processor 契约兼容入口（base.go Extractor 接口要求）。
func (w *WKGraphExtractor) Process(ctx context.Context, chunks []common.TextChunk, opts ...ExtractOption) ([]common.Triple, error) {
	return w.Extract(ctx, chunks, opts...)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// extractEntities 单 chunk 实体抽取（graph.go:99-190 移植——prompt 渲染/
// 解析/合并 entityMapByTitle；无效实体跳过）
func (w *WKGraphExtractor) extractEntities(ctx context.Context, chunk common.TextChunk) ([]*WKEntity, error) {
	if strings.TrimSpace(chunk.Text) == "" {
		return []*WKEntity{}, nil
	}
	prompt := renderWKPrompt(WKExtractEntitiesPrompt, w.language)
	messages := model_clients.NewMessagesParam(llmschema.NewUserMessage(
		prompt + "\n\n" + chunk.Text))
	resp, err := w.llmClient.Invoke(ctx, messages,
		model_clients.WithInvokeTemperature(wkDefaultLLMTemperature))
	if err != nil {
		return nil, fmt.Errorf("LLM entity extraction failed: %w", err)
	}
	var content string
	if resp != nil {
		content = resp.Content.Text()
	}
	var extracted []*WKEntity
	if err := parseWKJSON(content, &extracted); err != nil {
		return nil, fmt.Errorf("failed to parse entity extraction response: %w", err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	var out []*WKEntity
	for _, e := range extracted {
		if e == nil || e.Title == "" || e.Description == "" {
			continue // 无效实体跳过（graph.go:166）
		}
		if exist, exists := w.entityMapByTitle[e.Title]; !exists {
			e.ID = uuid.NewString()
			e.ChunkIDs = []string{chunk.ID}
			e.Frequency = 1
			w.entityMapByTitle[e.Title] = e
			w.entityMap[e.ID] = e
			out = append(out, e)
		} else {
			// 已存在：频次累加 + ChunkIDs 并集（graph.go:174-190 同语义）
			exist.Frequency++
			for _, cid := range exist.ChunkIDs {
				if cid == chunk.ID {
					exist.ChunkIDs = append(exist.ChunkIDs, chunk.ID)
					break
				}
			}
			out = append(out, exist)
		}
	}
	return out, nil
}

// extractRelationships 关系抽取（graph.go:194-318 移植——entities JSON+合并
// 正文一次调用；findRelationChunkIDs 交集；source#target 合并）
func (w *WKGraphExtractor) extractRelationships(ctx context.Context, chunks []common.TextChunk, entities []*WKEntity) error {
	if len(entities) < wkMinEntitiesForRelation {
		return nil
	}
	entitiesJSON, err := json.Marshal(entities)
	if err != nil {
		return fmt.Errorf("failed to serialize entities: %w", err)
	}
	content := mergeWKChunkContents(chunks)
	if content == "" {
		return nil
	}
	prompt := renderWKPrompt(WKExtractRelationshipsPrompt, w.language)
	messages := model_clients.NewMessagesParam(llmschema.NewUserMessage(
		prompt + "\n\n" + fmt.Sprintf("Entities: %s\n\nText: %s", string(entitiesJSON), content)))
	resp, err := w.llmClient.Invoke(ctx, messages,
		model_clients.WithInvokeTemperature(wkDefaultLLMTemperature))
	if err != nil {
		return fmt.Errorf("LLM relationship extraction failed: %w", err)
	}
	var content2 string
	if resp != nil {
		content2 = resp.Content.Text()
	}
	var extracted []*WKRelationship
	if err := parseWKJSON(content2, &extracted); err != nil {
		return fmt.Errorf("failed to parse relationship extraction response: %w", err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	for _, rel := range extracted {
		if rel == nil {
			continue
		}
		relationChunkIDs := wkFindRelationChunkIDs(rel.Source, rel.Target, entities)
		if len(relationChunkIDs) == 0 {
			continue // 无共同源块跳过（graph.go:259）
		}
		key := rel.Source + "#" + rel.Target
		if exist, exists := w.relationshipMap[key]; !exists {
			rel.ID = uuid.NewString()
			rel.ChunkIDs = relationChunkIDs
			w.relationshipMap[key] = rel
		} else {
			exist.ChunkIDs = append(exist.ChunkIDs, relationChunkIDs...)
		}
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// wkFindRelationChunkIDs 源/目标实体的 ChunkIDs 并集（graph.go:319 移植）
func wkFindRelationChunkIDs(source, target string, entities []*WKEntity) []string {
	set := map[string]struct{}{}
	for _, e := range entities {
		if e != nil && (e.Title == source || e.Title == target) {
			for _, cid := range e.ChunkIDs {
				set[cid] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(set))
	for cid := range set {
		out = append(out, cid)
	}
	return out
}

// mergeWKChunkContents 合并 chunk 正文（WeKnora MergeTextChunks 简化保真：
// 按 ChunkIndex 稳定排序直接拼接——无 StartAt/EndAt 偏移列，重叠裁剪偏差
// 登记为空隙拼接）
func mergeWKChunkContents(chunks []common.TextChunk) string {
	sorted := make([]common.TextChunk, len(chunks))
	copy(sorted, chunks)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	var b strings.Builder
	for _, c := range sorted {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		b.WriteString(c.Text)
	}
	return b.String()
}

// renderWKPrompt {{language}} 占位注入（WeKnora RenderPromptPlaceholders 同语义）
func renderWKPrompt(tmpl, language string) string {
	return strings.ReplaceAll(tmpl, "{{language}}", language)
}

// parseWKJSON LLM 响应 JSON 容错解析（提取首个 [...] 数组——对齐
// ParseLLMJsonResponse 容错语义）
func parseWKJSON(content string, v any) error {
	start := strings.Index(content, "[")
	end := strings.LastIndex(content, "]")
	if start < 0 || end <= start {
		return fmt.Errorf("no JSON array in LLM response")
	}
	return json.Unmarshal([]byte(content[start:end+1]), v)
}

// sortedEntities 稳定输出序（title 排序——map 遍历序不确定）
func (w *WKGraphExtractor) sortedEntities() []*WKEntity {
	out := make([]*WKEntity, 0, len(w.entityMap))
	for _, e := range w.entityMap {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Title < out[j].Title })
	return out
}

// sortedRelationships 返回按稳定顺序排序后的关系列表。
func (w *WKGraphExtractor) sortedRelationships() []*WKRelationship {
	out := make([]*WKRelationship, 0, len(w.relationshipMap))
	for _, r := range w.relationshipMap {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source+out[i].Target < out[j].Source+out[j].Target })
	return out
}
