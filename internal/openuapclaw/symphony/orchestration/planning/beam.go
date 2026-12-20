package planning

// beam.go BidirectionalBeamPlanner：语义双向束搜索（一比一对齐 beam.py）。

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	orchestrationlanguage "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/language"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/model"
)

// ──────────────────────────── 常量 ────────────────────────────

// SemanticScoreThreshold 语义判断入选阈值（对齐 beam.py:40）。
const SemanticScoreThreshold = 0.5

// SeedBaselineScore 种子基线分（对齐 beam.py:41）。
const SeedBaselineScore = 0.5

// DefaultMaxConcurrentJudges 默认并发判断数（对齐 beam.py:42）。
const DefaultMaxConcurrentJudges = 3

// BeamDefaultMaxSkills 默认种子上限（对齐 beam.py:43）。
const BeamDefaultMaxSkills = 40

// BeamJudgeSystemPrompt 束扩展判断系统提示词（beam.py:69-90 逐字节拷贝）。
const BeamJudgeSystemPrompt = `You are Symphony's bidirectional beam expansion judge.
Return strict JSON only.

You receive:
- The user's query.
- The current Skill being expanded.
- A search direction: forward or backward.
- Candidate Skills already validated by existing can_feed edges.

Task:
- Score each candidate from 0.0 to 1.0 for usefulness to the user's query and
  the local Skill chain represented by the current Skill and search direction.
- Treat data dependency as already validated; do not judge edge feasibility.
- Do not invent Skills, inputs, outputs, or edge relationships.

Schema:
{
  "judgements": [
    {"candidate_id": "candidate-id", "score": 0.0, "reason": "short reason"}
  ]
}
`

// BeamFinalRerankSystemPrompt 最终重排系统提示词（beam.py:92-122 逐字节拷贝）。
const BeamFinalRerankSystemPrompt = `You are a final task orchestration reranker.
Return strict JSON only.

You receive the user's query, candidate plans produced by bidirectional beam
search, a candidate Skill pool, and the existing can_feed edges available among
those Skills.

Task:
- Select the best plan for completing the user's task.
- Candidate plans are references, not hard constraints. You may combine Skills
  from different plans or remove duplicate-function Skills.
- Use only Skill IDs from candidate_skill_pool.
- Use only edges from candidate_can_feed_edges. Skills without a dependency edge
  may remain parallel steps in the same plan.
- Preserve distinct Skills needed for multi-stage or multi-deliverable tasks.
- Prefer the shortest plan that covers the user's intent.
- Do not invent Skills, inputs, outputs, dependencies, or artifacts.
- Keep each reason <= 50 Chinese characters or <= 12 English words.

Schema:
{
  "selected_plan_index": 1,
  "reason": "short reason",
  "steps": [
    {"skill_id": "skill-a", "reason": "short reason"}
  ],
  "can_feed_edges": [
    {"source_id": "skill-a", "target_id": "skill-b"}
  ]
}
`

// BeamProgressCallback 束搜索进度回调（对齐 beam.py:44 BeamProgressCallback；
// Python 可返回 awaitable，Go 同步调用——语言层偏差 D-16.6a-1 同族）。
type BeamProgressCallback func(item map[string]any)

// explicitFileExtensionRe 显式文件扩展名（对齐 beam.py:46）。
var explicitFileExtensionRe = regexp.MustCompile(`[^A-Za-z0-9][\w.-]+\.([A-Za-z0-9]{1,12})\b`)

// mimeToOutputType MIME → 产出类型（对齐 beam.py:47）。
var mimeToOutputType = map[string]string{
	"application/json":              "json",
	"application/msword":            "docx",
	"application/pdf":               "pdf",
	"application/vnd.ms-excel":      "xlsx",
	"application/vnd.ms-powerpoint": "pptx",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": "pptx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         "xlsx",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   "docx",
	"text/csv":  "csv",
	"text/html": "html",
}

func init() {
	// 对齐 beam.py:59-67：注册扩展名 MIME 映射（Python mimetypes.add_type 同款）
	_ = mime.AddExtensionType(".doc", "application/msword")
	_ = mime.AddExtensionType(".docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
	_ = mime.AddExtensionType(".ppt", "application/vnd.ms-powerpoint")
	_ = mime.AddExtensionType(".pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation")
	_ = mime.AddExtensionType(".xls", "application/vnd.ms-excel")
	_ = mime.AddExtensionType(".xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
}

// graphStatusPriority 图节点状态优先级（对齐 beam.py:177）。
var graphStatusPriority = map[string]int{"pending": 0, "rejected": 1, "seed": 2, "selected": 3, "final": 4}

// ──────────────────────────── 结构体 ────────────────────────────

// BeamState 单个双向束搜索状态（对齐 beam.py:126；frozen→struct，D-16.6a-3）。
type BeamState struct {
	SkillIDs       []string
	EdgeIndices    []int
	SemanticScores []float64
	ScoreReasons   []string
	SeedSkillIDs   []string
	LastDirection  string
}

// Depth 状态深度（对齐 beam.py:136）。
func (s *BeamState) Depth() int { return len(s.SkillIDs) }

// Head 头技能（对齐 beam.py:140）。
func (s *BeamState) Head() string { return s.SkillIDs[0] }

// Tail 尾技能（对齐 beam.py:144）。
func (s *BeamState) Tail() string { return s.SkillIDs[len(s.SkillIDs)-1] }

// ToSearchState 转换为前向搜索状态（对齐 beam.py:148）。
func (s *BeamState) ToSearchState() *SearchState {
	return &SearchState{SkillIDs: s.SkillIDs, Edges: s.EdgeIndices, ScoreReasons: s.ScoreReasons}
}

// NeighborExpansion 单个待判断相邻候选（对齐 beam.py:156）。
type NeighborExpansion struct {
	CandidateID      string
	State            *BeamState
	Direction        string
	CurrentSkillID   string
	CandidateSkillID string
	EdgeIndex        int
}

// SemanticJudgement 单个邻居扩展的 LLM 判断（对齐 beam.py:168）。
type SemanticJudgement struct {
	CandidateID string
	Score       float64
	Reason      string
}

// BeamSearchGraph 面向用户的轻量搜索图（对齐 beam.py:186）。
type BeamSearchGraph struct {
	skillByID  map[string]map[string]any
	nodes      map[string]map[string]any
	graphEdges map[string]map[string]any
}

// NewBeamSearchGraph 构造（对齐 beam.py:189）。
func NewBeamSearchGraph(skillByID map[string]map[string]any) *BeamSearchGraph {
	return &BeamSearchGraph{
		skillByID:  skillByID,
		nodes:      map[string]map[string]any{},
		graphEdges: map[string]map[string]any{},
	}
}

// AddSeed 种子节点（对齐 beam.py:197）。
func (g *BeamSearchGraph) AddSeed(currentSkillID string) {
	g.ensureNode(currentSkillID, "seed", true)
}

// AddCandidate 候选扩展入图（对齐 beam.py:200）。
func (g *BeamSearchGraph) AddCandidate(expansion *NeighborExpansion) {
	status := "selected"
	if g.isSeed(expansion.CurrentSkillID) {
		status = "seed"
	}
	g.ensureNode(expansion.CurrentSkillID, status, false)
	g.ensureNode(expansion.CandidateSkillID, "pending", false)
	g.ensureEdge(expansion, "pending")
}

// ApplyJudgement 判断回写图状态（对齐 beam.py:211）。
func (g *BeamSearchGraph) ApplyJudgement(expansion *NeighborExpansion, judgement *SemanticJudgement) {
	status := "rejected"
	if judgement.Score >= SemanticScoreThreshold {
		status = "selected"
	}
	g.ensureNode(expansion.CandidateSkillID, status, false)
	g.ensureEdge(expansion, status)
}

// MarkFinalPlan 标记最终计划（对齐 beam.py:223）。
func (g *BeamSearchGraph) MarkFinalPlan(plan map[string]any) {
	for _, step := range mapSliceOfAny(plan["steps"]) {
		currentSkillID := strings.TrimSpace(pyString(step["skill_id"]))
		if currentSkillID == "" {
			continue
		}
		g.ensureNode(currentSkillID, "final", false)
	}
	for _, edge := range mapSliceOfAny(plan["can_feed_edges"]) {
		sourceID := strings.TrimSpace(pyString(orDefaultAny(edge["source_id"], edge["source"])))
		targetID := strings.TrimSpace(pyString(orDefaultAny(edge["target_id"], edge["target"])))
		edgeID := g.existingEdgeID(sourceID, targetID)
		if edgeID == "" {
			continue
		}
		g.graphEdges[edgeID]["status"] = dominantStatus(
			pyString(g.graphEdges[edgeID]["status"]), "final")
	}
}

// Snapshot 快照（对齐 beam.py:244）。
func (g *BeamSearchGraph) Snapshot() map[string]any {
	nodes := []map[string]any{}
	for _, node := range g.nodes {
		nodes = append(nodes, map[string]any{
			"id":     node["id"],
			"label":  node["label"],
			"status": node["status"],
			"seed":   node["seed"] == true,
		})
	}
	edges := []map[string]any{}
	for _, edge := range g.graphEdges {
		edges = append(edges, copyPublicGraphEdge(edge))
	}
	return map[string]any{"nodes": nodes, "edges": edges}
}

// ensureNode 节点保底（对齐 beam.py:258）。
func (g *BeamSearchGraph) ensureNode(currentSkillID, status string, seed bool) map[string]any {
	node, exists := g.nodes[currentSkillID]
	if !exists {
		node = map[string]any{
			"id":     currentSkillID,
			"label":  skillLabel(g.skillByID[currentSkillID]),
			"status": status,
			"seed":   seed,
		}
		g.nodes[currentSkillID] = node
	} else {
		node["status"] = dominantStatus(pyString(node["status"]), status)
		node["seed"] = (node["seed"] == true) || seed
	}
	return node
}

// ensureEdge 边保底（对齐 beam.py:279）。
func (g *BeamSearchGraph) ensureEdge(expansion *NeighborExpansion, status string) {
	edgeID := expansion.CurrentSkillID + "->" + expansion.CandidateSkillID
	graphEdge, exists := g.graphEdges[edgeID]
	if !exists {
		g.graphEdges[edgeID] = map[string]any{
			"id":     edgeID,
			"source": expansion.CurrentSkillID,
			"target": expansion.CandidateSkillID,
			"status": status,
		}
	} else {
		graphEdge["status"] = dominantStatus(pyString(graphEdge["status"]), status)
	}
}

// existingEdgeID 既有边 ID（正反向都查，对齐 beam.py:303）。
func (g *BeamSearchGraph) existingEdgeID(sourceID, targetID string) string {
	forwardID := sourceID + "->" + targetID
	if _, exists := g.graphEdges[forwardID]; exists {
		return forwardID
	}
	backwardID := targetID + "->" + sourceID
	if _, exists := g.graphEdges[backwardID]; exists {
		return backwardID
	}
	return ""
}

// isSeed 是否种子节点（对齐 beam.py:312）。
func (g *BeamSearchGraph) isSeed(currentSkillID string) bool {
	node, exists := g.nodes[currentSkillID]
	return exists && node["seed"] == true
}

// BidirectionalBeamPlanner 语义双向束搜索规划器（对齐 beam.py:317）。
type BidirectionalBeamPlanner struct {
	artifacts             *Artifacts
	model                 *corellm.Model
	modelResponseObserver interfaces.ModelResponseObserver
	minEdgeConfidence     float64
	topK                  int
	maxDepth              int
	maxConcurrentJudges   int
	skillByID             map[string]map[string]any
	candidateSkillIDs     []string
	progressCallback      BeamProgressCallback
	language              string
	dynamicOverlay        map[string]any
	taskClusterID         string
	eligibleEdges         []map[string]any
	beamGraph             *BeamSearchGraph
	outgoingEdges         map[string][]int
	incomingEdges         map[string][]int
	judgementCache        map[[4]string]*SemanticJudgement
	// cacheMu 保护 judgementCache 与命中/未命中计数：judgeGroups 并发调用
	// cacheGet/cacheSet，无锁并发读写 map 有 panic 风险。
	cacheMu sync.Mutex
	// cacheHits/cacheMisses 判断缓存命中/未命中计数；JudgeExpansions 经
	// judgeGroups 并发执行，Python 单线程事件循环下自增天然安全，Go 须原子。
	cacheHits      atomic.Int64
	cacheMisses    atomic.Int64
	judgeSemaphore chan struct{}
	// llmCallCount 判断阶段 LLM 调用计数；judgeGroups 并发执行（errgroup），
	// Python 单线程事件循环下 self.llm_call_count += 1 天然安全，Go 须原子。
	llmCallCount            atomic.Int64
	finalRerankCallCount    atomic.Int64
	judgeFailures           []string
	requiredOutputTypes     map[string]bool
	currentExpansions       map[string]*NeighborExpansion
	currentExpansionAliases map[string][]string
	runtimeSummary          map[string]any
}

// NewBidirectionalBeamPlanner 构造（对齐 beam.py:320 __init__；topK/maxDepth/
// maxConcurrentJudges 钳制 ≥1）。
func NewBidirectionalBeamPlanner(
	artifacts *Artifacts,
	modelClient *corellm.Model,
	modelResponseObserver interfaces.ModelResponseObserver,
	minEdgeConfidence float64,
	topK, maxDepth int,
	candidateSkillIDs []string,
	maxConcurrentJudges int,
	progressCallback BeamProgressCallback,
	language string,
	dynamicOverlay map[string]any,
	taskClusterID string,
) *BidirectionalBeamPlanner {
	if topK < 1 {
		topK = 1
	}
	if maxDepth < 1 {
		maxDepth = 1
	}
	if maxConcurrentJudges < 1 {
		maxConcurrentJudges = 1
	}
	overlay := dynamicOverlay
	if overlay == nil {
		overlay = map[string]any{}
	}
	p := &BidirectionalBeamPlanner{
		artifacts:               artifacts,
		model:                   modelClient,
		modelResponseObserver:   modelResponseObserver,
		minEdgeConfidence:       minEdgeConfidence,
		topK:                    topK,
		maxDepth:                maxDepth,
		maxConcurrentJudges:     maxConcurrentJudges,
		skillByID:               artifacts.SkillByID(),
		candidateSkillIDs:       NormalizeKnownSkillIDs(candidateSkillIDs, knownIDSet(artifacts.SkillByID())),
		progressCallback:        progressCallback,
		language:                language,
		dynamicOverlay:          overlay,
		taskClusterID:           taskClusterID,
		beamGraph:               NewBeamSearchGraph(artifacts.SkillByID()),
		judgementCache:          map[[4]string]*SemanticJudgement{},
		judgeSemaphore:          make(chan struct{}, maxConcurrentJudges),
		requiredOutputTypes:     map[string]bool{},
		currentExpansions:       map[string]*NeighborExpansion{},
		currentExpansionAliases: map[string][]string{},
	}
	p.eligibleEdges = p.sortedEligibleEdges()
	p.outgoingEdges = BuildOutgoingEdges(p.eligibleEdges)
	p.incomingEdges = BuildIncomingEdges(p.eligibleEdges)
	return p
}

// Plan 双向束搜索主循环（对齐 beam.py:367 plan 七步）。
func (p *BidirectionalBeamPlanner) Plan(ctx context.Context, query string) (map[string]any, error) {
	p.beamGraph = NewBeamSearchGraph(p.skillByID)
	p.finalRerankCallCount.Store(0)
	p.requiredOutputTypes = requiredOutputTypesFromQuery(query)
	querySignature := querySignature(query)
	frontier := p.initialStates()
	allStates := append([]*BeamState{}, frontier...)
	seedSkillIDs := make([]string, 0, len(frontier))
	for _, state := range frontier {
		seedSkillIDs = append(seedSkillIDs, state.SkillIDs[0])
	}
	for _, seedID := range seedSkillIDs {
		p.beamGraph.AddSeed(seedID)
	}
	_ = p.emitBeamEvent(ctx, "started", 0, p.beamGraph.Snapshot())
	roundIndex := 0

	for round := 0; round < maxInt(0, p.maxDepth-1); round++ {
		groups, cached := p.expansionGroups(querySignature, frontier)
		found := p.recordCandidatesFound()
		if found {
			_ = p.emitBeamEvent(ctx, "candidates_found", round+1, p.beamGraph.Snapshot())
		}
		if len(groups) == 0 && len(cached) == 0 {
			break
		}
		fresh, err := p.judgeGroups(ctx, query, groups)
		if err != nil {
			return nil, err
		}
		for candidateID, judgement := range fresh {
			expansion := p.expansionByID(candidateID)
			if expansion != nil {
				p.cacheSet(querySignature, expansion, judgement)
			}
		}
		judgements := map[string]*SemanticJudgement{}
		for id, judgement := range cached {
			judgements[id] = judgement
		}
		for id, judgement := range fresh {
			judgements[id] = judgement
		}
		judged := p.recordCandidatesJudged(judgements)
		if judged {
			_ = p.emitBeamEvent(ctx, "candidates_judged", round+1, p.beamGraph.Snapshot())
		}
		nextStates := p.applyJudgements(judgements)
		if len(nextStates) == 0 {
			_ = p.emitBeamEvent(ctx, "graph_merged", round+1, p.beamGraph.Snapshot())
			roundIndex = round + 1
			break
		}
		retained := p.rankAndTrim(nextStates, p.topK)
		allStates = retained
		frontier = retained
		roundIndex = round + 1
		_ = p.emitBeamEvent(ctx, "graph_merged", round+1, p.beamGraph.Snapshot())
	}

	finalStates := p.mergeConvergedStates(allStates)
	plans := p.plansFromStates(finalStates)
	if len(plans) > p.topK {
		plans = plans[:p.topK]
	}
	recommendedPlans := make([]map[string]any, 0, len(plans))
	for _, plan := range plans {
		recommendedPlans = append(recommendedPlans, p.planPayload(plan, query))
	}
	finalRerank := p.finalRerankPlans(ctx, query, recommendedPlans, seedSkillIDs)
	recommendedPlans = finalRerank["recommended_plans"].([]map[string]any)
	var finalPlan map[string]any
	if len(recommendedPlans) > 0 {
		finalPlan = recommendedPlans[0]
	} else {
		finalPlan = map[string]any{}
	}
	p.beamGraph.MarkFinalPlan(finalPlan)
	_ = p.emitBeamEvent(ctx, "completed", roundIndex, p.beamGraph.Snapshot())
	status := "no_plan"
	reason := ""
	if len(recommendedPlans) > 0 {
		status = pyString(recommendedPlans[0]["status"])
		reason = pyString(recommendedPlans[0]["reason"])
	}
	uniqueSkillIDs := map[string]bool{}
	for _, state := range allStates {
		for _, id := range state.SkillIDs {
			uniqueSkillIDs[id] = true
		}
	}
	var validationDetails []string
	if len(p.judgeFailures) > 10 {
		validationDetails = p.judgeFailures[:10]
	} else {
		validationDetails = p.judgeFailures
	}
	return map[string]any{
		"query":                   query,
		"language":                p.language,
		"graph_dir":               p.artifacts.GraphDir(),
		"planning_mode":           "bidirectional_beam",
		"llm_call_count":          int(p.llmCallCount.Load()) + int(p.finalRerankCallCount.Load()),
		"candidate_skill_count":   len(uniqueSkillIDs),
		"candidate_edge_count":    len(p.eligibleEdges),
		"dynamic_overlay_used":    p.runtimeSummary["applied_edges"] != 0,
		"runtime_scoring_summary": p.runtimeSummary,
		"plans":                   recommendedPlans,
		"recommended_plans":       recommendedPlans,
		"ranking_mode":            "bidirectional_beam",
		"beam_search": map[string]any{
			"mode":        "bidirectional_beam",
			"language":    p.language,
			"round_index": roundIndex,
			"graph":       p.beamGraph.Snapshot(),
		},
		"decision": map[string]any{
			"mode":                 "bidirectional_beam",
			"strategy":             "semantic_bidirectional_beam",
			"validated_count":      len(recommendedPlans),
			"candidate_count":      len(uniqueSkillIDs),
			"judge_llm_call_count": int(p.llmCallCount.Load()),
			"judge_cache_hits":     int(p.cacheHits.Load()),
			"judge_cache_misses":   int(p.cacheMisses.Load()),
			"final_rerank": map[string]any{
				"applied":                finalRerank["applied"],
				"llm_call_count":         int(p.finalRerankCallCount.Load()),
				"cross_plan_skill_merge": finalRerank["cross_plan_skill_merge"],
				"error":                  finalRerank["error"],
			},
		},
		"validation": map[string]any{"valid": true, "details": validationDetails},
		"status":     status,
		"reason":     reason,
	}, nil
}

// JudgeExpansions 单组判断（对齐 beam.py:489）。
func (p *BidirectionalBeamPlanner) JudgeExpansions(ctx context.Context, query string, expansions []*NeighborExpansion) (map[string]*SemanticJudgement, error) {
	if len(expansions) == 0 {
		return map[string]*SemanticJudgement{}, nil
	}
	first := expansions[0]
	currentSkill := p.skillByID[first.CurrentSkillID]
	if currentSkill == nil {
		currentSkill = map[string]any{}
	}
	candidates := make([]map[string]any, 0, len(expansions))
	for _, expansion := range expansions {
		candidates = append(candidates, p.candidatePayload(expansion))
	}
	payload := map[string]any{
		"query":         query,
		"direction":     first.Direction,
		"current_skill": SkillPayload(currentSkill),
		"candidates":    candidates,
	}
	payloadJSON, err := jsonMarshalNoEscape(payload)
	if err != nil {
		return nil, err
	}
	raw, err := model.InvokeJSON(
		ctx,
		p.model,
		BeamJudgeSystemPrompt+"\n"+orchestrationlanguage.PlannerLanguageInstruction(p.language),
		payloadJSON,
		nil,
		"Symphony bidirectional beam judgement",
		p.modelResponseObserver,
	)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if jsonErr := json.Unmarshal([]byte(raw), &data); jsonErr != nil {
		return map[string]*SemanticJudgement{}, nil
	}
	items, _ := data["judgements"].([]any)
	knownIDs := map[string]bool{}
	for _, expansion := range expansions {
		knownIDs[expansion.CandidateID] = true
	}
	judgements := map[string]*SemanticJudgement{}
	for _, item := range items {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		candidateID := strings.TrimSpace(pyString(m["candidate_id"]))
		if !knownIDs[candidateID] {
			continue
		}
		judgements[candidateID] = &SemanticJudgement{
			CandidateID: candidateID,
			Score:       clampScore(m["score"]),
			Reason:      strings.TrimSpace(pyString(m["reason"])),
		}
	}
	return judgements, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// judgeGroups 并发判断（对齐 beam.py:837；errgroup 快失败，D-16.6a-1）。
// ⚠️ 偏差 D-16.6a-9：Python 非 BaseError 判断失败记 _judge_failures 并跳组；
// Go 侧 InvokeJSON 错误不可分类，一律传播（BaseError 等价语义），_judge_failures
// 保留空实现字段对齐 payload 结构。
func (p *BidirectionalBeamPlanner) judgeGroups(ctx context.Context, query string, groups [][]*NeighborExpansion) (map[string]*SemanticJudgement, error) {
	type result struct {
		judgements map[string]*SemanticJudgement
	}
	g, ctx := errgroup.WithContext(ctx)
	results := make([]result, len(groups))
	for index, group := range groups {
		if len(group) == 0 {
			continue
		}
		index, group := index, group
		g.Go(func() error {
			judgements, err := p.judgeGroup(ctx, query, group)
			if err != nil {
				return err
			}
			results[index] = result{judgements}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	output := map[string]*SemanticJudgement{}
	for _, item := range results {
		for id, judgement := range item.judgements {
			output[id] = judgement
		}
	}
	return output, nil
}

// judgeGroup 单组判断（信号量限流；对齐 beam.py:850）。
func (p *BidirectionalBeamPlanner) judgeGroup(ctx context.Context, query string, group []*NeighborExpansion) (map[string]*SemanticJudgement, error) {
	p.judgeSemaphore <- struct{}{}
	defer func() { <-p.judgeSemaphore }()
	p.llmCallCount.Add(1)
	return p.JudgeExpansions(ctx, query, group)
}

// finalRerankPlans 最终重排（对齐 beam.py:534）。
func (p *BidirectionalBeamPlanner) finalRerankPlans(ctx context.Context, query string, recommendedPlans []map[string]any, seedSkillIDs []string) map[string]any {
	if len(recommendedPlans) > p.topK {
		recommendedPlans = recommendedPlans[:p.topK]
	}
	base := map[string]any{
		"applied":                false,
		"error":                  "",
		"cross_plan_skill_merge": false,
		"recommended_plans":      recommendedPlans,
	}
	if len(recommendedPlans) == 0 {
		return base
	}

	payload := p.finalRerankPayload(query, recommendedPlans, seedSkillIDs)
	p.finalRerankCallCount.Add(1)
	payloadJSON, err := jsonMarshalNoEscape(payload)
	if err != nil {
		return withRerankError(base, fmt.Sprintf("marshal: %v", err))
	}
	raw, invokeErr := model.InvokeJSON(
		ctx,
		p.model,
		BeamFinalRerankSystemPrompt+"\n"+orchestrationlanguage.PlannerLanguageInstruction(p.language),
		payloadJSON,
		nil,
		"Symphony beam final rerank",
		p.modelResponseObserver,
	)
	if invokeErr != nil {
		// 对齐 beam.py:570：rerank 失败不 fail，记 error 返回原计划
		return withRerankError(base, fmt.Sprintf("*errors.errorString: %v", invokeErr))
	}
	var selection map[string]any
	if jsonErr := json.Unmarshal([]byte(raw), &selection); jsonErr != nil || selection == nil {
		return withRerankError(base, "Final rerank returned non-object JSON.")
	}

	materialized := p.materializeFinalRerank(selection, query, recommendedPlans)
	if !materialized["valid"].(bool) {
		return withRerankError(base, materialized["detail"].(string))
	}

	primaryPlan := materialized["plan"].(map[string]any)
	output := []map[string]any{primaryPlan}
	seen := map[string]bool{dictPlanSignatureKey(primaryPlan): true}
	for _, plan := range recommendedPlans {
		signature := dictPlanSignatureKey(plan)
		if seen[signature] {
			continue
		}
		output = append(output, plan)
		seen[signature] = true
		if len(output) >= p.topK {
			break
		}
	}
	base["applied"] = true
	base["cross_plan_skill_merge"] = materialized["cross_plan_skill_merge"]
	base["recommended_plans"] = output
	return base
}

// withRerankError 携错误返回 rerank 基座。
func withRerankError(base map[string]any, errText string) map[string]any {
	out := map[string]any{}
	for key, value := range base {
		out[key] = value
	}
	out["error"] = errText
	return out
}

// finalRerankPayload 重排载荷（对齐 beam.py:600）。
func (p *BidirectionalBeamPlanner) finalRerankPayload(query string, recommendedPlans []map[string]any, seedSkillIDs []string) map[string]any {
	candidateSkillIDs := candidatePlanSkillIDs(recommendedPlans)
	requiredTypes := make([]string, 0, len(p.requiredOutputTypes))
	for outputType := range p.requiredOutputTypes {
		requiredTypes = append(requiredTypes, outputType)
	}
	sort.Strings(requiredTypes)
	return map[string]any{
		"query":                    query,
		"required_output_types":    requiredTypes,
		"candidate_skill_pool":     p.candidateSkillPoolForRerank(candidateSkillIDs, seedSkillIDs),
		"candidate_can_feed_edges": p.candidateEdgesForRerank(candidateSkillIDs),
		"candidate_plans":          compactPlansForRerank(recommendedPlans),
	}
}

// candidateSkillPoolForRerank 候选技能池（对齐 beam.py:622）。
func (p *BidirectionalBeamPlanner) candidateSkillPoolForRerank(candidateSkillIDs map[string]bool, seedSkillIDs []string) []map[string]any {
	seedSet := map[string]bool{}
	for _, id := range seedSkillIDs {
		seedSet[id] = true
	}
	ordered := make([]string, 0, len(candidateSkillIDs))
	for id := range candidateSkillIDs {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	output := []map[string]any{}
	for _, currentSkillID := range ordered {
		skill, exists := p.skillByID[currentSkillID]
		if !exists {
			continue
		}
		payload := SkillPayload(skill)
		payload["is_seed"] = seedSet[currentSkillID]
		outputs := []map[string]any{}
		if items, ok := skill["outputs"].([]any); ok {
			for _, item := range items {
				m, isMap := item.(map[string]any)
				if !isMap || pyString(m["name"]) == "" {
					continue
				}
				outputs = append(outputs, map[string]any{
					"name": pyString(orDefaultAny(m["name"], "")),
					"type": pyString(orDefaultAny(m["type"], "unknown")),
				})
			}
		}
		payload["outputs"] = outputs
		output = append(output, payload)
	}
	return output
}

// candidateEdgesForRerank 候选边池（对齐 beam.py:650）。
func (p *BidirectionalBeamPlanner) candidateEdgesForRerank(candidateSkillIDs map[string]bool) []map[string]any {
	output := []map[string]any{}
	for _, edge := range p.eligibleEdges {
		sourceID := SkillID(edge["source"])
		targetID := SkillID(edge["target"])
		if !candidateSkillIDs[sourceID] || !candidateSkillIDs[targetID] {
			continue
		}
		output = append(output, map[string]any{
			"source_id":      sourceID,
			"target_id":      targetID,
			"confidence":     edge["confidence"],
			"runtime_weight": edge["runtime_weight"],
			"planner_weight": edge["effective_weight"],
		})
	}
	return output
}

// materializeFinalRerank 材料化重排（对齐 beam.py:686）。
func (p *BidirectionalBeamPlanner) materializeFinalRerank(selection map[string]any, query string, recommendedPlans []map[string]any) map[string]any {
	selectedIndex := positiveInt(selection["selected_plan_index"])
	if selectedIndex == 0 {
		selectedIndex = 1
	}
	if selectedIndex > len(recommendedPlans) {
		selectedIndex = len(recommendedPlans)
	}
	selectedPlan := recommendedPlans[selectedIndex-1]
	rawSteps, hasSteps := selection["steps"]
	if !hasSteps || rawSteps == nil {
		reason := shortText(pyString(selection["reason"]))
		if reason == "" {
			reason = pyString(selectedPlan["reason"])
		}
		plan := map[string]any{}
		for key, value := range selectedPlan {
			plan[key] = value
		}
		plan["reason"] = reason
		plan["source"] = "bidirectional_beam_final_rerank"
		return map[string]any{
			"valid": true, "detail": "", "cross_plan_skill_merge": false, "plan": plan,
		}
	}

	allowedSkillIDs := candidatePlanSkillIDs(recommendedPlans)
	stepIDs := []string{}
	for _, currentSkillID := range normalizeStepIDs(rawSteps) {
		if !allowedSkillIDs[currentSkillID] {
			continue
		}
		if _, exists := p.skillByID[currentSkillID]; !exists {
			continue
		}
		stepIDs = append(stepIDs, currentSkillID)
	}
	if len(stepIDs) == 0 {
		return map[string]any{
			"valid": true, "detail": "", "cross_plan_skill_merge": false, "plan": selectedPlan,
		}
	}

	edgeResult := normalizeRerankEdges(selection["can_feed_edges"])
	selectedEdges := edgeResult
	if selection["can_feed_edges"] == nil {
		selectedEdges = p.defaultRerankEdges(stepIDs)
	}
	stepSet := map[string]bool{}
	for _, id := range stepIDs {
		stepSet[id] = true
	}
	eligibleEdgeKeys := map[[2]string]bool{}
	for _, edge := range p.eligibleEdges {
		eligibleEdgeKeys[[2]string{SkillID(edge["source"]), SkillID(edge["target"])}] = true
	}
	order := map[string]int{}
	for index, id := range stepIDs {
		order[id] = index
	}
	filteredEdges := [][2]string{}
	for _, edge := range selectedEdges {
		if !stepSet[edge[0]] || !stepSet[edge[1]] {
			continue
		}
		if !eligibleEdgeKeys[edge] {
			continue
		}
		if order[edge[0]] >= order[edge[1]] {
			continue
		}
		filteredEdges = append(filteredEdges, edge)
	}
	selectedEdges = filteredEdges

	// 对齐 beam.py:749：跨计划合并 = 新步骤集不全包含于原计划签名
	planSignature := map[string]bool{}
	for _, id := range dictPlanSignature(selectedPlan) {
		planSignature[id] = true
	}
	isSubset := true
	for _, id := range stepIDs {
		if !planSignature[id] {
			isSubset = false
			break
		}
	}
	return map[string]any{
		"valid":                  true,
		"detail":                 "",
		"cross_plan_skill_merge": !isSubset,
		"plan":                   p.finalRerankPlanPayload(selection, query, stepIDs, selectedEdges, recommendedPlans),
	}
}

// defaultRerankEdges 默认重排边（对齐 beam.py:759）。
func (p *BidirectionalBeamPlanner) defaultRerankEdges(stepIDs []string) [][2]string {
	order := map[string]int{}
	for index, id := range stepIDs {
		order[id] = index
	}
	output := [][2]string{}
	for _, item := range p.eligibleEdges {
		edge := [2]string{SkillID(item["source"]), SkillID(item["target"])}
		_, sourceIn := order[edge[0]]
		_, targetIn := order[edge[1]]
		if sourceIn && targetIn && order[edge[0]] < order[edge[1]] {
			output = append(output, edge)
		}
	}
	return output
}

// finalRerankPlanPayload 重排计划载荷（对齐 beam.py:771）。
func (p *BidirectionalBeamPlanner) finalRerankPlanPayload(selection map[string]any, query string, stepIDs []string, selectedEdges [][2]string, recommendedPlans []map[string]any) map[string]any {
	sourceSteps := planStepsBySkill(recommendedPlans)
	stepReasons := stepReasonsBySkill(selection["steps"])
	steps := []map[string]any{}
	producedArtifacts := []map[string]any{}
	for index, currentSkillID := range stepIDs {
		skill := p.skillByID[currentSkillID]
		sourceStep := sourceSteps[currentSkillID]
		if sourceStep == nil {
			sourceStep = map[string]any{}
		}
		outputs, _ := skill["outputs"].([]any)
		for _, item := range outputs {
			m, isMap := item.(map[string]any)
			if !isMap || pyString(m["name"]) == "" {
				continue
			}
			producedArtifacts = append(producedArtifacts, map[string]any{
				"name":   m["name"],
				"type":   orDefaultAny(m["type"], "unknown"),
				"source": "skill_output",
			})
		}
		steps = append(steps, map[string]any{
			"step":            index + 1,
			"skill_id":        currentSkillID,
			"capability_type": pyString(orDefaultAny(firstNonNilValue(skill["type"], skill["capability_type"]), "skill")),
			"name":            pyString(orDefaultAny(skill["name"], currentSkillID)),
			"inputs":          anySliceOfAny(skill["inputs"]),
			"outputs":         anySliceOfAny(skill["outputs"]),
			"missing_inputs":  sourceStep["missing_inputs"],
			"filled_inputs":   sourceStep["filled_inputs"],
			"reason":          orDefaultAny(stepReasons[currentSkillID], ""),
		})
	}
	rawMissingInputs := []map[string]any{}
	for _, step := range steps {
		rawMissingInputs = append(rawMissingInputs, mapSliceOfAny(step["missing_inputs"])...)
	}
	missingInputs := dedupeDictItems(rawMissingInputs)
	edgeByKey := map[[2]string]map[string]any{}
	for _, edge := range p.eligibleEdges {
		edgeByKey[[2]string{SkillID(edge["source"]), SkillID(edge["target"])}] = edge
	}
	edgeItems := []map[string]any{}
	for _, edge := range selectedEdges {
		edgeItems = append(edgeItems, EdgePlanItem(edgeByKey[edge]))
	}
	status := "ready"
	if len(missingInputs) > 0 {
		status = "needs_input"
	}
	reason := shortText(pyString(selection["reason"]))
	reasons := []string{}
	if reason != "" {
		reasons = []string{reason}
	}
	classification := "executable"
	if status != "ready" {
		classification = "structurally_valid_but_incomplete"
	}
	connectivityTrace := []string{}
	if len(edgeItems) > 0 {
		connectivityTrace = []string{"can_feed"}
	}
	return map[string]any{
		"title":               queryPlanTitle(query, p.language),
		"status":              status,
		"steps":               steps,
		"stages":              rerankPlanStages(steps, edgeItems),
		"produced_artifacts":  dedupeDictItems(producedArtifacts),
		"missing_inputs":      missingInputs,
		"can_feed_edges":      edgeItems,
		"reason":              reason,
		"reasons":             reasons,
		"plan_classification": classification,
		"connectivity_trace":  connectivityTrace,
		"source":              "bidirectional_beam_final_rerank",
	}
}

// cacheGet 缓存读取（对齐 beam.py:889）。
func (p *BidirectionalBeamPlanner) cacheGet(querySignature string, expansion *NeighborExpansion) *SemanticJudgement {
	key := cacheKey(querySignature, expansion)
	// judgeGroups 并发调用本函数，缓存 map 与命中/未命中计数须加锁
	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()
	cached, exists := p.judgementCache[key]
	if !exists {
		p.cacheMisses.Add(1)
		return nil
	}
	p.cacheHits.Add(1)
	return cached
}

// cacheSet 缓存写入（对齐 beam.py:901）。
func (p *BidirectionalBeamPlanner) cacheSet(querySignature string, expansion *NeighborExpansion, judgement *SemanticJudgement) {
	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()
	p.judgementCache[cacheKey(querySignature, expansion)] = judgement
}

// cacheKey 缓存键（对齐 beam.py:877）。
func cacheKey(querySignature string, expansion *NeighborExpansion) [4]string {
	return [4]string{
		querySignature,
		expansion.Direction,
		expansion.CurrentSkillID,
		expansion.CandidateSkillID,
	}
}

// initialStates 初始状态（对齐 beam.py:909）。
func (p *BidirectionalBeamPlanner) initialStates() []*BeamState {
	seeds := p.candidateSkillIDs
	if len(seeds) == 0 {
		seeds = p.defaultSeedSkillIDs()
	}
	states := []*BeamState{}
	for _, currentSkillID := range seeds {
		if _, exists := p.skillByID[currentSkillID]; !exists {
			continue
		}
		states = append(states, &BeamState{
			SkillIDs:       []string{currentSkillID},
			EdgeIndices:    []int{},
			SemanticScores: []float64{},
			ScoreReasons:   []string{},
			SeedSkillIDs:   append([]string{}, seeds...),
			LastDirection:  "seed",
		})
	}
	return p.rankAndTrim(states, p.topK)
}

// defaultSeedSkillIDs 默认种子（对齐 beam.py:925）。
func (p *BidirectionalBeamPlanner) defaultSeedSkillIDs() []string {
	output := []string{}
	seen := map[string]bool{}
	for _, edge := range p.eligibleEdges {
		for _, key := range []string{"source", "target"} {
			currentSkillID := SkillID(edge[key])
			if currentSkillID == "" {
				continue
			}
			if _, exists := p.skillByID[currentSkillID]; !exists {
				continue
			}
			if seen[currentSkillID] {
				continue
			}
			seen[currentSkillID] = true
			output = append(output, currentSkillID)
		}
		if len(output) >= BeamDefaultMaxSkills {
			return output
		}
	}
	if len(output) > 0 {
		return output
	}
	for index, skill := range p.artifacts.Skills {
		if index >= BeamDefaultMaxSkills {
			break
		}
		if currentSkillID := strings.TrimSpace(pyString(skill["id"])); currentSkillID != "" {
			output = append(output, currentSkillID)
		}
	}
	return output
}

// expansionGroups 扩展分组与缓存命中（对齐 beam.py:944）。
func (p *BidirectionalBeamPlanner) expansionGroups(querySignature string, states []*BeamState) ([][]*NeighborExpansion, map[string]*SemanticJudgement) {
	groups := [][]*NeighborExpansion{}
	cached := map[string]*SemanticJudgement{}
	currentExpansions := map[string]*NeighborExpansion{}
	pendingKeys := map[[4]string]string{}
	aliases := map[string][]string{}
	for _, state := range states {
		for _, pair := range []struct {
			direction      string
			currentSkillID string
		}{{"forward", state.Tail()}, {"backward", state.Head()}} {
			expansions := p.neighborExpansions(state, pair.direction, pair.currentSkillID)
			misses := []*NeighborExpansion{}
			for _, expansion := range expansions {
				currentExpansions[expansion.CandidateID] = expansion
				judgement := p.cacheGet(querySignature, expansion)
				if judgement == nil {
					misses = append(misses, expansion)
				} else {
					cached[expansion.CandidateID] = judgement
				}
			}
			if len(misses) > 0 {
				dedupedMisses := []*NeighborExpansion{}
				for _, expansion := range misses {
					key := cacheKey(querySignature, expansion)
					existingCandidateID, pending := pendingKeys[key]
					if pending {
						aliases[existingCandidateID] = append(aliases[existingCandidateID], expansion.CandidateID)
						continue
					}
					pendingKeys[key] = expansion.CandidateID
					dedupedMisses = append(dedupedMisses, expansion)
				}
				if len(dedupedMisses) > 0 {
					groups = append(groups, dedupedMisses)
				}
			}
		}
	}
	p.currentExpansions = currentExpansions
	p.currentExpansionAliases = aliases
	return groups, cached
}

// applyJudgementAliases 别名回填（对齐 beam.py:988）。
func (p *BidirectionalBeamPlanner) applyJudgementAliases(judgements map[string]*SemanticJudgement) map[string]*SemanticJudgement {
	output := map[string]*SemanticJudgement{}
	for id, judgement := range judgements {
		output[id] = judgement
	}
	for sourceID, aliasIDs := range p.currentExpansionAliases {
		judgement, exists := judgements[sourceID]
		if !exists {
			continue
		}
		for _, aliasID := range aliasIDs {
			output[aliasID] = &SemanticJudgement{CandidateID: aliasID, Score: judgement.Score, Reason: judgement.Reason}
		}
	}
	return output
}

// neighborExpansions 相邻扩展（对齐 beam.py:1005）。
func (p *BidirectionalBeamPlanner) neighborExpansions(state *BeamState, direction, currentSkillID string) []*NeighborExpansion {
	if state.Depth() >= p.maxDepth {
		return []*NeighborExpansion{}
	}
	var edgeIndices []int
	if direction == "forward" {
		edgeIndices = p.outgoingEdges[currentSkillID]
	} else {
		edgeIndices = p.incomingEdges[currentSkillID]
	}
	expansions := []*NeighborExpansion{}
	for _, edgeIndex := range edgeIndices {
		edge := p.eligibleEdges[edgeIndex]
		var candidateSkillID string
		if direction == "forward" {
			candidateSkillID = SkillID(edge["target"])
		} else {
			candidateSkillID = SkillID(edge["source"])
		}
		if candidateSkillID == "" {
			continue
		}
		if _, exists := p.skillByID[candidateSkillID]; !exists {
			continue
		}
		if containsString(state.SkillIDs, candidateSkillID) {
			continue
		}
		expansions = append(expansions, &NeighborExpansion{
			CandidateID:      fmt.Sprintf("%s:%d:%s:%s", direction, edgeIndex, stateSignature(state), candidateSkillID),
			State:            state,
			Direction:        direction,
			CurrentSkillID:   currentSkillID,
			CandidateSkillID: candidateSkillID,
			EdgeIndex:        edgeIndex,
		})
	}
	return expansions
}

// applyJudgements 判断落状态（对齐 beam.py:1043）。
func (p *BidirectionalBeamPlanner) applyJudgements(judgements map[string]*SemanticJudgement) []*BeamState {
	output := []*BeamState{}
	for candidateID, judgement := range judgements {
		if judgement.Score < SemanticScoreThreshold {
			continue
		}
		expansion := p.expansionByID(candidateID)
		if expansion == nil {
			continue
		}
		state := expansion.State
		var skillIDs []string
		var edgeIndices []int
		if expansion.Direction == "forward" {
			skillIDs = append(append([]string{}, state.SkillIDs...), expansion.CandidateSkillID)
			edgeIndices = append(append([]int{}, state.EdgeIndices...), expansion.EdgeIndex)
		} else {
			skillIDs = append([]string{expansion.CandidateSkillID}, state.SkillIDs...)
			edgeIndices = append([]int{expansion.EdgeIndex}, state.EdgeIndices...)
		}
		scores := append(append([]float64{}, state.SemanticScores...), judgement.Score)
		output = append(output, &BeamState{
			SkillIDs:       skillIDs,
			EdgeIndices:    edgeIndices,
			SemanticScores: scores,
			ScoreReasons:   appendUnique(state.ScoreReasons, judgement.Reason),
			SeedSkillIDs:   state.SeedSkillIDs,
			LastDirection:  expansion.Direction,
		})
	}
	return output
}

// expansionByID 当前轮扩展查找（对齐 beam.py:1076）。
func (p *BidirectionalBeamPlanner) expansionByID(candidateID string) *NeighborExpansion {
	return p.currentExpansions[candidateID]
}

// emitBeamEvent 进度事件（对齐 beam.py:1082；回调失败静默 debug）。
func (p *BidirectionalBeamPlanner) emitBeamEvent(ctx context.Context, event string, roundIndex int, graph map[string]any) error {
	item := map[string]any{
		"event":       event,
		"language":    p.language,
		"round_index": roundIndex,
		"graph":       graph,
	}
	if p.progressCallback == nil {
		return nil
	}
	func() {
		defer func() {
			// 对齐 beam.py:1101：回调异常仅记录不传播
			_ = recover()
		}()
		p.progressCallback(item)
	}()
	return nil
}

// recordCandidatesFound 记录候选发现（对齐 beam.py:1104）。
func (p *BidirectionalBeamPlanner) recordCandidatesFound() bool {
	expansions := sortedExpansions(p.currentExpansions)
	for _, expansion := range expansions {
		p.beamGraph.AddCandidate(expansion)
	}
	return len(expansions) > 0
}

// recordCandidatesJudged 记录判断完成（对齐 beam.py:1110）。
func (p *BidirectionalBeamPlanner) recordCandidatesJudged(judgements map[string]*SemanticJudgement) bool {
	found := false
	ids := make([]string, 0, len(judgements))
	for id := range judgements {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, candidateID := range ids {
		expansion := p.expansionByID(candidateID)
		if expansion == nil {
			continue
		}
		p.beamGraph.ApplyJudgement(expansion, judgements[candidateID])
		found = true
	}
	return found
}

// plansFromStates 状态→计划排序（对齐 beam.py:1126）。
func (p *BidirectionalBeamPlanner) plansFromStates(states []*BeamState) []*OrchestrationPlan {
	type statePlan struct {
		state *BeamState
		plan  *OrchestrationPlan
	}
	statePlans := []statePlan{}
	for _, state := range states {
		if len(state.SkillIDs) == 0 {
			continue
		}
		statePlans = append(statePlans, statePlan{
			state: state,
			plan:  StateToPlan(state.ToSearchState(), state.SeedSkillIDs, p.skillByID, p.eligibleEdges),
		})
	}
	sort.SliceStable(statePlans, func(i, j int) bool {
		si := -p.stateScore(statePlans[i].state, statePlans[i].plan)
		sj := -p.stateScore(statePlans[j].state, statePlans[j].plan)
		if si != sj {
			return si < sj
		}
		if len(statePlans[i].plan.MissingInputs) != len(statePlans[j].plan.MissingInputs) {
			return len(statePlans[i].plan.MissingInputs) < len(statePlans[j].plan.MissingInputs)
		}
		if len(statePlans[i].plan.Steps) != len(statePlans[j].plan.Steps) {
			return len(statePlans[i].plan.Steps) < len(statePlans[j].plan.Steps)
		}
		ii := make([]string, 0, len(statePlans[i].plan.Steps))
		for _, step := range statePlans[i].plan.Steps {
			ii = append(ii, step.SkillID)
		}
		jj := make([]string, 0, len(statePlans[j].plan.Steps))
		for _, step := range statePlans[j].plan.Steps {
			jj = append(jj, step.SkillID)
		}
		return strings.Join(ii, "\x00") < strings.Join(jj, "\x00")
	})
	plans := make([]*OrchestrationPlan, 0, len(statePlans))
	for _, item := range statePlans {
		plans = append(plans, item.plan)
	}
	return plans
}

// mergeConvergedStates 合并收敛状态（对齐 beam.py:1150）。
func (p *BidirectionalBeamPlanner) mergeConvergedStates(states []*BeamState) []*BeamState {
	deduped := p.dedupeStates(states)
	merged := append([]*BeamState{}, deduped...)
	var forward, backward []*BeamState
	for _, state := range deduped {
		switch state.LastDirection {
		case "forward":
			forward = append(forward, state)
		case "backward":
			backward = append(backward, state)
		}
	}
	for _, groups := range [][][]*BeamState{
		groupStates(forward, func(state *BeamState) string { return state.Tail() }),
		groupStates(backward, func(state *BeamState) string { return state.Head() }),
	} {
		for _, group := range groups {
			if len(group) < 2 {
				continue
			}
			if mergedState := p.mergeStateGroup(group); mergedState != nil {
				merged = append(merged, mergedState)
			}
		}
	}
	return p.dedupeStates(merged)
}

// mergeStateGroup 合并状态组（对齐 beam.py:1172）。
func (p *BidirectionalBeamPlanner) mergeStateGroup(states []*BeamState) *BeamState {
	skillSet := map[string]bool{}
	for _, state := range states {
		for _, id := range state.SkillIDs {
			skillSet[id] = true
		}
	}
	edgeIndexSet := map[int]bool{}
	for _, state := range states {
		for _, edgeIndex := range state.EdgeIndices {
			edgeIndexSet[edgeIndex] = true
		}
	}
	edgeIndices := make([]int, 0, len(edgeIndexSet))
	for edgeIndex := range edgeIndexSet {
		edgeIndices = append(edgeIndices, edgeIndex)
	}
	sort.Ints(edgeIndices)
	ordered := p.topologicalOrder(skillSet, edgeIndices)
	if ordered == nil {
		return nil
	}
	seedSeen := map[string]bool{}
	seedSkillIDs := []string{}
	for _, state := range states {
		for _, id := range state.SeedSkillIDs {
			if !seedSeen[id] {
				seedSeen[id] = true
				seedSkillIDs = append(seedSkillIDs, id)
			}
		}
	}
	semanticScores := []float64{}
	for _, state := range states {
		semanticScores = append(semanticScores, state.SemanticScores...)
	}
	uniqueReasons := []string{}
	for _, state := range states {
		for _, reason := range state.ScoreReasons {
			if reason != "" && !containsString(uniqueReasons, reason) {
				uniqueReasons = append(uniqueReasons, reason)
			}
		}
	}
	if len(uniqueReasons) > 8 {
		uniqueReasons = uniqueReasons[:8]
	}
	return &BeamState{
		SkillIDs:       ordered,
		EdgeIndices:    edgeIndices,
		SemanticScores: semanticScores,
		ScoreReasons:   uniqueReasons,
		SeedSkillIDs:   seedSkillIDs,
		LastDirection:  states[0].LastDirection,
	}
}

// topologicalOrder 拓扑排序（对齐 beam.py:1195；成环回 nil）。
func (p *BidirectionalBeamPlanner) topologicalOrder(skillIDs map[string]bool, edgeIndices []int) []string {
	incoming := map[string]int{}
	outgoing := map[string][]string{}
	for id := range skillIDs {
		incoming[id] = 0
	}
	for _, edgeIndex := range edgeIndices {
		edge := p.eligibleEdges[edgeIndex]
		sourceID := SkillID(edge["source"])
		targetID := SkillID(edge["target"])
		if !skillIDs[sourceID] || !skillIDs[targetID] {
			continue
		}
		outgoing[sourceID] = append(outgoing[sourceID], targetID)
		incoming[targetID]++
	}
	var ready []string
	for id, count := range incoming {
		if count == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)
	ordered := []string{}
	for len(ready) > 0 {
		currentSkillID := ready[0]
		ready = ready[1:]
		ordered = append(ordered, currentSkillID)
		targets := append([]string{}, outgoing[currentSkillID]...)
		sort.Strings(targets)
		for _, targetID := range targets {
			incoming[targetID]--
			if incoming[targetID] == 0 {
				ready = append(ready, targetID)
				sort.Strings(ready)
			}
		}
	}
	if len(ordered) != len(skillIDs) {
		return nil
	}
	return ordered
}

// dedupeStates 状态去重（对齐 beam.py:1225）。
func (p *BidirectionalBeamPlanner) dedupeStates(states []*BeamState) []*BeamState {
	type key struct {
		skills string
		edges  string
	}
	deduped := map[key]*BeamState{}
	order := []key{}
	for _, state := range states {
		edgeIndices := append([]int{}, state.EdgeIndices...)
		sort.Ints(edgeIndices)
		k := key{
			skills: strings.Join(state.SkillIDs, "\x00"),
			edges:  intsKey(edgeIndices),
		}
		existing, exists := deduped[k]
		if !exists || p.stateScore(state, nil) > p.stateScore(existing, nil) {
			if !exists {
				order = append(order, k)
			}
			deduped[k] = state
		}
	}
	out := make([]*BeamState, 0, len(deduped))
	for _, k := range order {
		out = append(out, deduped[k])
	}
	return out
}

// rankAndTrim 排序截断（对齐 beam.py:1234）。
func (p *BidirectionalBeamPlanner) rankAndTrim(states []*BeamState, limit int) []*BeamState {
	type rankedItem struct {
		state   *BeamState
		score   float64
		missing int
	}
	ranked := []rankedItem{}
	for _, state := range p.dedupeStates(states) {
		plan := p.statePlan(state)
		ranked = append(ranked, rankedItem{state, p.stateScore(state, plan), len(plan.MissingInputs)})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if a.missing != b.missing {
			return a.missing < b.missing
		}
		if len(a.state.SkillIDs) != len(b.state.SkillIDs) {
			return len(a.state.SkillIDs) < len(b.state.SkillIDs)
		}
		ai := strings.Join(a.state.SkillIDs, "\x00")
		bi := strings.Join(b.state.SkillIDs, "\x00")
		if ai != bi {
			return ai < bi
		}
		return intsKey(a.state.EdgeIndices) < intsKey(b.state.EdgeIndices)
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]*BeamState, 0, len(ranked))
	for _, item := range ranked {
		out = append(out, item.state)
	}
	return out
}

// stateScore 状态打分（对齐 beam.py:1255）。
func (p *BidirectionalBeamPlanner) stateScore(state *BeamState, plan *OrchestrationPlan) float64 {
	if plan == nil {
		plan = p.statePlan(state)
	}
	semanticScore := SeedBaselineScore
	if len(state.SemanticScores) > 0 {
		total := 0.0
		for _, score := range state.SemanticScores {
			total += score
		}
		semanticScore = total / float64(len(state.SemanticScores))
	}
	edgeConfidence := p.stateEdgeConfidence(state)
	inputCoverage := inputCoverageOf(plan)
	depthPenalty := len(state.SkillIDs) - 1
	if depthPenalty < 0 {
		depthPenalty = 0
	}
	return 0.45*semanticScore + 0.25*edgeConfidence + 0.20*inputCoverage - 0.03*float64(depthPenalty)
}

// statePlan 状态计划（对齐 beam.py:1270）。
func (p *BidirectionalBeamPlanner) statePlan(state *BeamState) *OrchestrationPlan {
	return StateToPlan(state.ToSearchState(), state.SeedSkillIDs, p.skillByID, p.eligibleEdges)
}

// stateEdgeConfidence 状态边置信度（对齐 beam.py:1278）。
func (p *BidirectionalBeamPlanner) stateEdgeConfidence(state *BeamState) float64 {
	if len(state.EdgeIndices) == 0 {
		return 1.0
	}
	values := []float64{}
	for _, index := range state.EdgeIndices {
		values = append(values, EdgeWeight(p.eligibleEdges[index]))
	}
	total := 0.0
	for _, value := range values {
		total += value
	}
	return total / float64(len(values))
}

// candidatePayload 候选载荷（对齐 beam.py:1294）。
func (p *BidirectionalBeamPlanner) candidatePayload(expansion *NeighborExpansion) map[string]any {
	return map[string]any{
		"candidate_id": expansion.CandidateID,
		"skill":        SkillPayload(p.skillByID[expansion.CandidateSkillID]),
	}
}

// sortedEligibleEdges 解析排序边（对齐 beam.py:1300）。
func (p *BidirectionalBeamPlanner) sortedEligibleEdges() []map[string]any {
	resolver := NewRuntimeEdgeResolver(
		p.artifacts,
		p.minEdgeConfidence,
		p.candidateSkillIDs,
		p.dynamicOverlay,
		p.taskClusterID,
	)
	output := resolver.Resolve()
	p.runtimeSummary = resolver.Summary()
	return output
}

// planPayload 计划载荷（对齐 beam.py:1312）。
func (p *BidirectionalBeamPlanner) planPayload(plan *OrchestrationPlan, query string) map[string]any {
	payload := plan.ToDict()
	reasons := plan.Reasons
	if len(reasons) > 3 {
		reasons = reasons[:3]
	}
	classification := "structurally_valid_but_incomplete"
	if plan.Status == "ready" {
		classification = "executable"
	}
	connectivityTrace := []string{}
	if len(plan.CanFeedEdges) > 0 {
		connectivityTrace = []string{"can_feed"}
	}
	payload["title"] = queryPlanTitle(query, p.language)
	payload["reason"] = strings.Join(reasons, "; ")
	payload["plan_classification"] = classification
	payload["connectivity_trace"] = connectivityTrace
	payload["source"] = "bidirectional_beam"
	return payload
}

// ──────────────────────────── 包级助手（对齐 beam.py:1330 起模块级函数） ────────────────────────────

// querySignature 查询签名（对齐 beam.py:1330）。
func querySignature(query string) string {
	normalized := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(query))), " ")
	sum := sha1.Sum([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// stateSignature 状态签名（对齐 beam.py:1335）。
func stateSignature(state *BeamState) string {
	payload := map[string]any{
		"skills":         state.SkillIDs,
		"edges":          state.EdgeIndices,
		"last_direction": state.LastDirection,
	}
	data, _ := json.Marshal(payload)
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])[:10]
}

// dictPlanSignature 计划签名序列（对齐 beam.py:1344）。
func dictPlanSignature(plan map[string]any) []string {
	out := []string{}
	for _, step := range mapSliceOfAny(plan["steps"]) {
		id := strings.TrimSpace(pyString(step["skill_id"]))
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// dictPlanSignatureKey 签名键化。
func dictPlanSignatureKey(plan map[string]any) string {
	return strings.Join(dictPlanSignature(plan), "\x00")
}

// candidatePlanSkillIDs 计划并集技能（对齐 beam.py:1352）。
func candidatePlanSkillIDs(plans []map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, plan := range plans {
		for _, id := range dictPlanSignature(plan) {
			out[id] = true
		}
	}
	return out
}

// normalizeRerankEdges 归一重排边（对齐 beam.py:1367）。
func normalizeRerankEdges(rawEdges any) [][2]string {
	items, isList := rawEdges.([]any)
	if !isList {
		return [][2]string{}
	}
	edges := [][2]string{}
	seen := map[[2]string]bool{}
	for _, item := range items {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		sourceID := strings.TrimSpace(SkillID(firstNonNilValue(m["source_id"], m["source"])))
		targetID := strings.TrimSpace(SkillID(firstNonNilValue(m["target_id"], m["target"])))
		if sourceID == "" || targetID == "" {
			continue
		}
		edge := [2]string{sourceID, targetID}
		if sourceID == targetID || seen[edge] {
			continue
		}
		seen[edge] = true
		edges = append(edges, edge)
	}
	return edges
}

// positiveInt 正整数解析（对齐 beam.py:1387；失败回 0）。
func positiveInt(value any) int {
	switch v := value.(type) {
	case float64:
		if v > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	case string:
		var parsed int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &parsed); err == nil && parsed > 0 {
			return parsed
		}
	}
	return 0
}

// shortText 截短文本（对齐 beam.py:1395；默认 80）。
func shortText(value string) string {
	text := strings.Join(strings.Fields(value), " ")
	if len([]rune(text)) <= 80 {
		return text
	}
	return strings.TrimRight(string([]rune(text)[:80]), " ")
}

// planStepsBySkill 计划步骤索引（对齐 beam.py:1402）。
func planStepsBySkill(plans []map[string]any) map[string]map[string]any {
	output := map[string]map[string]any{}
	for _, plan := range plans {
		for _, step := range mapSliceOfAny(plan["steps"]) {
			currentSkillID := strings.TrimSpace(pyString(step["skill_id"]))
			if currentSkillID == "" {
				continue
			}
			if _, exists := output[currentSkillID]; !exists {
				output[currentSkillID] = step
			}
		}
	}
	return output
}

// stepReasonsBySkill 步骤理由索引（对齐 beam.py:1416）。
func stepReasonsBySkill(rawSteps any) map[string]string {
	items, isList := rawSteps.([]any)
	if !isList {
		return map[string]string{}
	}
	output := map[string]string{}
	for _, item := range items {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		currentSkillID := strings.TrimSpace(SkillID(m["skill_id"]))
		if currentSkillID != "" {
			output[currentSkillID] = shortText(pyString(m["reason"]))
		}
	}
	return output
}

// dedupeDictItems 字典项去重（对齐 beam.py:1429）。
func dedupeDictItems(items []map[string]any) []map[string]any {
	output := []map[string]any{}
	seen := map[string]bool{}
	for _, item := range items {
		data, err := json.Marshal(item)
		if err != nil {
			continue
		}
		key := string(data)
		if seen[key] {
			continue
		}
		seen[key] = true
		output = append(output, item)
	}
	return output
}

// rerankPlanStages 重排计划分层（对齐 beam.py:1441）。
func rerankPlanStages(steps []map[string]any, edges []map[string]any) []map[string]any {
	stepByID := map[string]map[string]any{}
	stepOrder := []string{}
	for _, step := range steps {
		id := pyString(step["skill_id"])
		if _, exists := stepByID[id]; !exists {
			stepOrder = append(stepOrder, id)
		}
		stepByID[id] = step
	}
	incoming := map[string]map[string]bool{}
	for id := range stepByID {
		incoming[id] = map[string]bool{}
	}
	for _, edge := range edges {
		sourceID := pyString(edge["source_id"])
		targetID := pyString(edge["target_id"])
		if _, sourceExists := stepByID[sourceID]; sourceExists {
			if _, targetExists := incoming[targetID]; targetExists {
				incoming[targetID][sourceID] = true
			}
		}
	}
	remaining := append([]string{}, stepOrder...)
	completed := map[string]bool{}
	stages := []map[string]any{}
	for len(remaining) > 0 {
		ready := []string{}
		for _, id := range remaining {
			satisfied := true
			for dep := range incoming[id] {
				if !completed[dep] {
					satisfied = false
					break
				}
			}
			if satisfied {
				ready = append(ready, id)
			}
		}
		if len(ready) == 0 {
			ready = []string{remaining[0]}
		}
		stageSkills := []map[string]any{}
		for _, id := range ready {
			stageSkills = append(stageSkills, stepByID[id])
		}
		stages = append(stages, map[string]any{"stage": len(stages) + 1, "skills": stageSkills})
		for _, id := range ready {
			completed[id] = true
		}
		next := []string{}
		for _, id := range remaining {
			if !completed[id] {
				next = append(next, id)
			}
		}
		remaining = next
	}
	return stages
}

// requiredOutputTypesFromQuery 查询产出类型推断（对齐 beam.py:1470）。
func requiredOutputTypesFromQuery(query string) map[string]bool {
	outputTypes := map[string]bool{}
	for _, match := range explicitFileExtensionRe.FindAllStringSubmatch(query, -1) {
		if len(match) < 2 {
			continue
		}
		normalized := strings.ToLower(strings.TrimSpace(match[1]))
		normalized = strings.TrimPrefix(normalized, ".")
		mimeType := mime.TypeByExtension("." + normalized)
		if mapped, exists := mimeToOutputType[mimeType]; exists {
			outputTypes[mapped] = true
		} else if mimeType != "" && strings.HasPrefix(mimeType, "image/") {
			outputTypes["image"] = true
		}
	}
	return outputTypes
}

// clampScore 分数钳制（对齐 beam.py:1482）。
func clampScore(value any) float64 {
	parsed, ok := toFloat(value)
	if !ok {
		return 0.0
	}
	if parsed < 0 {
		return 0
	}
	if parsed > 1 {
		return 1
	}
	return parsed
}

// queryPlanTitle 查询计划标题（对齐 beam.py:1490）。
func queryPlanTitle(query, language string) string {
	title := strings.Join(strings.Fields(query), " ")
	if title == "" {
		return orchestrationlanguage.DefaultBeamPlanTitle(language)
	}
	runes := []rune(title)
	if len(runes) <= 80 {
		return title
	}
	return strings.TrimRight(string(runes[:77]), " ") + "..."
}

// appendUnique 追加唯一理由（对齐 beam.py:1499）。
func appendUnique(values []string, value string) []string {
	text := strings.TrimSpace(value)
	if text == "" || containsString(values, text) {
		return values
	}
	return append(values, text)
}

// groupStates 分组（对齐 beam.py:1506）。
func groupStates(states []*BeamState, keyFn func(*BeamState) string) [][]*BeamState {
	grouped := map[string][]*BeamState{}
	order := []string{}
	for _, state := range states {
		k := keyFn(state)
		if _, exists := grouped[k]; !exists {
			order = append(order, k)
		}
		grouped[k] = append(grouped[k], state)
	}
	out := make([][]*BeamState, 0, len(grouped))
	for _, k := range order {
		out = append(out, grouped[k])
	}
	return out
}

// dominantStatus 主导状态（对齐 beam.py:1516）。
func dominantStatus(current, incoming string) string {
	currentPriority, currentExists := graphStatusPriority[current]
	if !currentExists {
		currentPriority = -1
	}
	incomingPriority, incomingExists := graphStatusPriority[incoming]
	if !incomingExists {
		incomingPriority = -1
	}
	if incomingPriority >= currentPriority {
		return incoming
	}
	return current
}

// copyPublicGraphEdge 公开边投影（对齐 beam.py:1522）。
func copyPublicGraphEdge(edge map[string]any) map[string]any {
	return map[string]any{
		"source": edge["source"],
		"target": edge["target"],
		"status": edge["status"],
	}
}

// skillLabel 技能标签（对齐 beam.py:1530）。
func skillLabel(skill map[string]any) string {
	currentSkillID := strings.TrimSpace(pyString(skill["id"]))
	return orDefaultString(strings.TrimSpace(pyString(orDefaultAny(skill["name"], currentSkillID))), currentSkillID)
}

// orDefaultString 空串回默认。
func orDefaultString(value, def string) string {
	if value == "" {
		return def
	}
	return value
}

// sortedExpansions 扩展排序（对齐 beam.py:1535）。
func sortedExpansions(expansions map[string]*NeighborExpansion) []*NeighborExpansion {
	out := make([]*NeighborExpansion, 0, len(expansions))
	for _, expansion := range expansions {
		out = append(out, expansion)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Direction != b.Direction {
			return a.Direction < b.Direction
		}
		if a.CurrentSkillID != b.CurrentSkillID {
			return a.CurrentSkillID < b.CurrentSkillID
		}
		if a.CandidateSkillID != b.CandidateSkillID {
			return a.CandidateSkillID < b.CandidateSkillID
		}
		if a.EdgeIndex != b.EdgeIndex {
			return a.EdgeIndex < b.EdgeIndex
		}
		return a.CandidateID < b.CandidateID
	})
	return out
}

// intsKey int 切片键化。
func intsKey(values []int) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, fmt.Sprintf("%d", value))
	}
	return strings.Join(parts, ",")
}

// maxInt 两数取大。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// inputCoverageOf 输入覆盖率（对齐 beam.py:1284）。
func inputCoverageOf(plan *OrchestrationPlan) float64 {
	required := 0
	for _, step := range plan.Steps {
		for _, item := range step.Inputs {
			if pyBool(item["required"], true) {
				required++
			}
		}
	}
	if required <= 0 {
		return 1.0
	}
	missing := len(plan.MissingInputs)
	coverage := (float64(required) - float64(missing)) / float64(required)
	if coverage < 0 {
		return 0
	}
	if coverage > 1 {
		return 1
	}
	return coverage
}

// compactPlansForRerank 计划紧凑投影（对齐 beam.py:673 _compact_plan_for_rerank）。
func compactPlansForRerank(plans []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(plans))
	for index, plan := range plans {
		out = append(out, map[string]any{
			"plan_index":          index + 1,
			"skills":              dictPlanSignature(plan),
			"missing_input_count": len(mapSliceOfAny(plan["missing_inputs"])),
			"status":              plan["status"],
		})
	}
	return out
}
