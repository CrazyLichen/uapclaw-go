// Package flow 的 engine 文件：SymphonyFlowEngine——经验沉淀与能力包安装准备；
// 不执行用户任务，也不做本地安装。
//
// 对齐 Python：openjiuwen/symphony/flow/engine.py（641 行，一比一）。
// 偏差 D-16.8a-2：asyncio.Task/Future 等待族 → goroutine+channel 等价
// （单 worker 合并蒸馏，多 waiter 经广播 channel 收敛，future 语义对齐）。
package flow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// ──────────────────────────── 常量 ────────────────────────────

const engineLogComponent = logger.ComponentAgentCore

// ──────────────────────────── 结构体 ────────────────────────────

// DistillReport 一次批处理蒸馏的汇总（对齐 engine.py:47）。
type DistillReport struct {
	// EvidenceTotal 证据总数
	EvidenceTotal int
	// GroupsTotal 分组总数
	GroupsTotal int
	// GroupsWithoutStructure 无成功边结构的轨迹
	GroupsWithoutStructure []string
	// RecipesSaved 新落盘配方
	RecipesSaved []string
	// RecipesUnchanged 未变化配方
	RecipesUnchanged []string
}

// SymphonyFlowConfig flow 运行参数（对齐 orchestration/config.py:40）。
type SymphonyFlowConfig struct {
	// Enabled 是否启用
	Enabled bool
	// MinSuccesses 判级最小成功次数
	MinSuccesses int
	// MinPackSuccessRate 判级最小组合成功率
	MinPackSuccessRate float64
	// MaxNarrativeExamples 叙事最大示例数
	MaxNarrativeExamples int
}

// DefaultSymphonyFlowConfig 缺省参数（对齐 DEFAULT_FLOW_*）。
func DefaultSymphonyFlowConfig() SymphonyFlowConfig {
	return SymphonyFlowConfig{Enabled: true, MinSuccesses: 1, MinPackSuccessRate: 0.8, MaxNarrativeExamples: 5}
}

// distillOutcome 单 waiter 的蒸馏结果（candidates 或 error）。
type distillOutcome struct {
	candidates []CombinationCandidate
	err        error
}

// SymphonyFlowEngine 经验沉淀与能力包安装准备引擎（对齐 engine.py:58）。
type SymphonyFlowEngine struct {
	// Config 运行参数
	Config SymphonyFlowConfig
	// LLMClient 叙事蒸馏 LLM（可 nil）
	LLMClient interfaces.SymphonyLLM
	// Store 文件存储
	Store *FlowStore
	// Packager 能力包冻结器
	Packager *CapabilityPackager
	// Gate 评审门
	Gate *PackageReviewGate
	// SkillAdapter 产物渲染适配器（nil→默认 SkillAdapter）
	SkillAdapter SkillArtifactAdapter

	workerActive  bool
	pendingWaiter []chan distillOutcome
	retryNeeded   bool
	lastWorkerErr error
	closed        bool
	workerMux     sync.Mutex
	artifactMux   sync.Mutex
	artifactLocks map[string]*sync.Mutex
	// distillFn 测试注入点：非 nil 时替代 Distill（用于验证蒸馏失败后的 worker 复位路径）
	distillFn func() (*DistillReport, error)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyFlowEngine 构造（对齐 engine.py:61；缺省 store/packager/gate 逐项对齐）。
func NewSymphonyFlowEngine(
	flowDir string,
	config *SymphonyFlowConfig,
	llmClient interfaces.SymphonyLLM,
	store *FlowStore,
	packager *CapabilityPackager,
	gate *PackageReviewGate,
	skillAdapter SkillArtifactAdapter,
) *SymphonyFlowEngine {
	if config == nil {
		cfg := DefaultSymphonyFlowConfig()
		config = &cfg
	}
	if store == nil {
		store = NewFlowStore(flowDir)
	}
	if packager == nil {
		packager = &CapabilityPackager{}
	}
	if gate == nil {
		gate = NewPackageReviewGate(nil)
	}
	return &SymphonyFlowEngine{
		Config:        *config,
		LLMClient:     llmClient,
		Store:         store,
		Packager:      packager,
		Gate:          gate,
		SkillAdapter:  skillAdapter,
		artifactLocks: map[string]*sync.Mutex{},
	}
}

// Ingest 接入一条执行图证据（trace_id 幂等）；规范化失败返回 False（对齐 engine.py:87）。
func (e *SymphonyFlowEngine) Ingest(payload map[string]any) bool {
	if stringOrEmpty(payload["outcome"]) != OutcomeSuccess {
		return false
	}
	evidence := NormalizeExecutionGraph(payload)
	if evidence == nil {
		return false
	}
	if !e.membersSupported(evidence.Graph) {
		return false
	}
	return e.Store.AppendEvidence(evidence)
}

// Submit 接入证据并经单 worker 合并蒸馏（对齐 engine.py:108）。
func (e *SymphonyFlowEngine) Submit(payload map[string]any) ([]CombinationCandidate, error) {
	if e.isClosed() {
		return nil, errors.New("SymphonyFlowEngine is closed")
	}
	if stringOrEmpty(payload["outcome"]) != OutcomeSuccess {
		return []CombinationCandidate{}, nil
	}
	inserted := e.Ingest(payload)
	if !inserted {
		if e.workerRunning() {
			return e.scheduleDistillation()
		}
		if e.retryNeededSnapshot() || e.evidenceChangedSinceDistillation() {
			return e.scheduleDistillation()
		}
		candidates := e.unacknowledgedCurrentCandidates()
		if len(candidates) > 0 {
			return candidates, nil
		}
		return []CombinationCandidate{}, nil
	}
	return e.scheduleDistillation()
}

// Start 经正常 worker 路径懒恢复持久化证据（对齐 engine.py:127）。
func (e *SymphonyFlowEngine) Start() ([]CombinationCandidate, error) {
	if e.isClosed() {
		return nil, errors.New("SymphonyFlowEngine is closed")
	}
	if len(e.Store.ReadEvidence()) == 0 {
		return []CombinationCandidate{}, nil
	}
	if e.workerRunning() {
		return e.scheduleDistillation()
	}
	if e.retryNeededSnapshot() || e.evidenceChangedSinceDistillation() {
		return e.scheduleDistillation()
	}
	candidates := e.unacknowledgedCurrentCandidates()
	if len(candidates) > 0 {
		return candidates, nil
	}
	return []CombinationCandidate{}, nil
}

// Flush 等待既有调度蒸馏全部完成（对齐 engine.py:206）。
func (e *SymphonyFlowEngine) Flush() error {
	waiter := make(chan distillOutcome, 1)
	e.workerMux.Lock()
	active := e.workerActive
	if active {
		e.pendingWaiter = append(e.pendingWaiter, waiter)
	}
	e.workerMux.Unlock()
	if active {
		outcome := <-waiter
		if outcome.err != nil {
			return fmt.Errorf("Symphony flow distillation worker failed: %w", outcome.err)
		}
		return nil
	}
	// Python flush 亦传播 _last_worker_error（shield 仅等待既有 task）
	e.workerMux.Lock()
	lastErr := e.lastWorkerErr
	e.workerMux.Unlock()
	if lastErr != nil {
		return fmt.Errorf("Symphony flow distillation worker failed: %w", lastErr)
	}
	return nil
}

// Close 排空全部工作并拒绝后续提交（对齐 engine.py:215）。
func (e *SymphonyFlowEngine) Close() error {
	e.workerMux.Lock()
	e.closed = true
	e.workerMux.Unlock()
	err := e.Flush()
	if err != nil {
		logger.Warn(engineLogComponent).
			Err(err).
			Msg("[SymphonyFlowEngine] close observed worker failure")
	}
	return nil
}

// Distill 批处理蒸馏：确定性分组 → 只蒸馏变化组 → 版本化落盘（对齐 engine.py:229）。
func (e *SymphonyFlowEngine) Distill() (*DistillReport, error) {
	evidenceSnapshot := e.Store.ReadEvidence()
	processedFingerprint := e.Store.EvidenceFingerprint(evidenceSnapshot)
	records := []*RecipeEvidence{}
	for _, record := range evidenceSnapshot {
		if record.Outcome == OutcomeSuccess && e.membersSupported(record.Graph) {
			records = append(records, record)
		}
	}
	report := &DistillReport{EvidenceTotal: len(records)}
	groups := GroupByStructure(records)
	report.GroupsTotal = len(groups)
	groupedTraces := map[string]struct{}{}
	for _, group := range groups {
		for _, record := range group.Records {
			groupedTraces[record.TraceID] = struct{}{}
		}
	}
	for _, record := range records {
		if _, grouped := groupedTraces[record.TraceID]; !grouped {
			report.GroupsWithoutStructure = append(report.GroupsWithoutStructure, record.TraceID)
		}
	}
	stats := AggregateEdges(records)
	maxExamples := e.Config.MaxNarrativeExamples

	signatures := make([]string, 0, len(groups))
	for signature := range groups {
		signatures = append(signatures, signature)
	}
	sort.Strings(signatures)

	for _, signature := range signatures {
		group := groups[signature]
		result := DistillGroup(group, stats, e.Config.MinSuccesses, e.Config.MinPackSuccessRate)
		existing := e.Store.ReadRecipe(result.RecipeID, 0)
		if existing != nil &&
			e.membersSupported(existing.CombinationStructure) &&
			StructureUnchanged(existing.CombinationStructure, result.MemberIDs, group.Edges) {
			unchanged := intFromAnyOr(existing.Quality["execution_count"], 0) == intFromAnyOr(result.Quality["execution_count"], 0) &&
				existing.Status == result.Status &&
				existing.Grade == result.Grade
			if unchanged {
				report.RecipesUnchanged = append(report.RecipesUnchanged, result.RecipeID)
				continue
			}
			becameVerified := result.Grade == RecipeGradeVerified && existing.Grade != RecipeGradeVerified
			if becameVerified {
				// 首次达到可安装阈值：此时才补 LLM 叙事并按内容升版本，
				// 未达标期间只积累模板草稿，不浪费 LLM 调用。
				recipe, err := e.buildRecipe(result, group.Records, maxExamples, true)
				if err != nil {
					return nil, err
				}
				if e.saveRecipeVersioned(recipe) {
					report.RecipesSaved = append(report.RecipesSaved, recipe.RecipeID)
				} else {
					report.RecipesUnchanged = append(report.RecipesUnchanged, recipe.RecipeID)
				}
				continue
			}
			provenance := RecipeProvenance(result, group.Records)
			provenance["sample_queries"] = sanitizeQuerySlice(provenance["sample_queries"])
			refreshed := *existing
			refreshed.Quality = result.Quality
			refreshed.Status = result.Status
			refreshed.Grade = result.Grade
			mergedProvenance := map[string]any{}
			for key, value := range provenance {
				mergedProvenance[key] = value
			}
			narrativeSource := stringOrEmpty(existing.Provenance["narrative_source"])
			if narrativeSource == "" {
				narrativeSource = "template"
			}
			mergedProvenance["narrative_source"] = narrativeSource
			refreshed.Provenance = mergedProvenance
			if _, err := e.Store.UpdateRecipeCurrent(&refreshed); err != nil {
				return nil, err
			}
			report.RecipesUnchanged = append(report.RecipesUnchanged, result.RecipeID)
			continue
		}
		// 仅基于合格证据重建不兼容的遗留 recipe：新的不可变版本
		// 不得为旧证据推断类型。
		recipe, err := e.buildRecipe(result, group.Records, maxExamples, result.Grade == RecipeGradeVerified)
		if err != nil {
			return nil, err
		}
		if e.saveRecipeVersioned(recipe) {
			report.RecipesSaved = append(report.RecipesSaved, recipe.RecipeID)
		} else {
			report.RecipesUnchanged = append(report.RecipesUnchanged, recipe.RecipeID)
		}
	}
	// 将完整输入快照（含已过滤的历史）标记为已处理；在等待期间
	// 到达的证据保持 pending 状态。
	e.Store.SaveDistillationFingerprint(processedFingerprint)
	return report, nil
}

// ReviewAndPrepareInstall 显式评审某一不可变版本，approved 后渲染（对齐 engine.py:394）。
func (e *SymphonyFlowEngine) ReviewAndPrepareInstall(recipeID string, recipeVersion int, targetKind string) *InstallPreparation {
	if targetKind == "" {
		targetKind = TargetKindSkill
	}
	if _, supported := SupportedTargetKinds[targetKind]; !supported {
		return &InstallPreparation{
			RecipeID: recipeID, TargetKind: targetKind, Verdict: VerdictRejected,
			Reasons: []string{"unsupported target_kind: " + targetKind},
		}
	}
	current := e.Store.ReadRecipe(recipeID, 0)
	versioned := e.Store.ReadRecipe(recipeID, recipeVersion)
	if current == nil || versioned == nil {
		return &InstallPreparation{
			RecipeID: recipeID, TargetKind: targetKind, Verdict: VerdictRejected,
			Reasons: []string{fmt.Sprintf("recipe not found: %s v%d", recipeID, recipeVersion)},
		}
	}
	if current.Version != recipeVersion {
		return &InstallPreparation{
			RecipeID: recipeID, TargetKind: targetKind, Verdict: VerdictRejected,
			Reasons: []string{fmt.Sprintf("stale recipe version: current=v%d, requested=v%d", current.Version, recipeVersion)},
		}
	}
	recipe := current
	if !e.membersSupported(recipe.CombinationStructure) {
		return &InstallPreparation{
			RecipeID: recipeID, TargetKind: targetKind, Verdict: VerdictRejected,
			Reasons: []string{"SkillPack members must be verified ordinary Skills"},
		}
	}
	pkg, err := e.Packager.BuildPackage(recipe, targetKind)
	if err != nil {
		return &InstallPreparation{
			RecipeID: recipeID, TargetKind: targetKind, Verdict: VerdictRejected,
			Reasons: []string{err.Error()},
		}
	}

	packageID := stringOrEmpty(pkg["package_id"])
	artifactDir, dirErr := e.Store.ArtifactDir(packageID, targetKind)
	if dirErr != nil {
		return &InstallPreparation{
			RecipeID: recipeID, TargetKind: targetKind, Verdict: VerdictRejected,
			Reasons: []string{dirErr.Error()},
		}
	}
	artifactLock := e.artifactLockFor(packageID, targetKind)
	artifactLock.Lock()
	defer artifactLock.Unlock()
	review := e.Gate.Review(pkg, artifactDir)
	if _, saveErr := e.Store.SaveReview(review.ToDict()); saveErr != nil {
		logger.Warn(engineLogComponent).Err(saveErr).Msg("[SymphonyFlowEngine] save review failed")
	}
	if review.Verdict != VerdictApproved {
		removeArtifactPath(artifactDir)
		return &InstallPreparation{
			RecipeID: recipeID, TargetKind: targetKind, Verdict: review.Verdict,
			Package: pkg, Review: review, Reasons: review.FailureReasons(),
		}
	}
	if err := e.publishApprovedPackage(pkg, artifactDir); err != nil {
		return &InstallPreparation{
			RecipeID: recipeID, TargetKind: targetKind, Verdict: VerdictRejected,
			Package: pkg, Review: review, Reasons: []string{err.Error()},
		}
	}
	return &InstallPreparation{
		RecipeID: recipeID, TargetKind: targetKind, Verdict: VerdictApproved,
		Package: pkg, ArtifactDir: artifactDir, Review: review,
	}
}

// PrepareInstall 显式安装准备入口的兼容别名（对齐 engine.py:482）。
func (e *SymphonyFlowEngine) PrepareInstall(recipeID string, recipeVersion int, targetKind string) *InstallPreparation {
	return e.ReviewAndPrepareInstall(recipeID, recipeVersion, targetKind)
}

// GetRecipe 当前配方（对齐 engine.py:538）。
func (e *SymphonyFlowEngine) GetRecipe(recipeID string) *ExperienceRecipe {
	return e.Store.ReadRecipe(recipeID, 0)
}

// ListRecipes 配方标识列表（对齐 engine.py:541）。
func (e *SymphonyFlowEngine) ListRecipes() []string {
	return e.Store.ListRecipeIDs()
}

// GetCandidate active verified 配方的公开展示快照（对齐 engine.py:544）。
func (e *SymphonyFlowEngine) GetCandidate(recipeID string, version int) *CombinationCandidate {
	var recipe *ExperienceRecipe
	if version > 0 {
		recipe = e.Store.ReadRecipe(recipeID, version)
	} else {
		recipe = e.GetRecipe(recipeID)
	}
	if recipe == nil || recipe.Status != RecipeStatusActive || recipe.Grade != RecipeGradeVerified {
		return nil
	}
	if !e.membersSupported(recipe.CombinationStructure) {
		return nil
	}
	return candidateFromRecipe(recipe)
}

// ListCandidates 全部当前 active verified 候选（对齐 engine.py:556）。
func (e *SymphonyFlowEngine) ListCandidates() []CombinationCandidate {
	candidates := []CombinationCandidate{}
	for _, recipeID := range e.ListRecipes() {
		if candidate := e.GetCandidate(recipeID, 0); candidate != nil {
			candidates = append(candidates, *candidate)
		}
	}
	return candidates
}

// AcknowledgeCandidate 一候选版本完成确认（对齐 engine.py:566）。
func (e *SymphonyFlowEngine) AcknowledgeCandidate(recipeID string, version int) bool {
	current := e.GetRecipe(recipeID)
	if current == nil {
		return false
	}
	if current.Version != version || current.Status != RecipeStatusActive || current.Grade != RecipeGradeVerified {
		return false
	}
	return e.Store.AcknowledgeCandidate(recipeID, version)
}

// ReleaseCandidate 释放延后候选版本以便再次提供（对齐 engine.py:576）。
func (e *SymphonyFlowEngine) ReleaseCandidate(recipeID string, version int) bool {
	current := e.GetRecipe(recipeID)
	if current == nil {
		return false
	}
	if current.Version != version || current.Status != RecipeStatusActive || current.Grade != RecipeGradeVerified {
		return false
	}
	return e.Store.ReleaseCandidate(recipeID, version)
}

// ReviewHistory 评审结果按包存储；v1 返回最近一次（对齐 engine.py:586）。
func (e *SymphonyFlowEngine) ReviewHistory(packageID string) []*ReviewResult {
	results := []*ReviewResult{}
	for _, value := range e.Store.ReadReviews(packageID) {
		results = append(results, ReviewResultFromDict(value))
	}
	return results
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isClosed 关闭态（对齐 self._closed）。
func (e *SymphonyFlowEngine) isClosed() bool {
	e.workerMux.Lock()
	defer e.workerMux.Unlock()
	return e.closed
}

// workerRunning worker 是否活跃。
func (e *SymphonyFlowEngine) workerRunning() bool {
	e.workerMux.Lock()
	defer e.workerMux.Unlock()
	return e.workerActive
}

// retryNeededSnapshot 重试标记快照。
func (e *SymphonyFlowEngine) retryNeededSnapshot() bool {
	e.workerMux.Lock()
	defer e.workerMux.Unlock()
	return e.retryNeeded
}

// scheduleDistillation 挂 waiter 并惰性启动 worker（对齐 engine.py:143）。
func (e *SymphonyFlowEngine) scheduleDistillation() ([]CombinationCandidate, error) {
	waiter := make(chan distillOutcome, 1)
	e.workerMux.Lock()
	e.pendingWaiter = append(e.pendingWaiter, waiter)
	if !e.workerActive {
		e.workerActive = true
		e.workerMux.Unlock()
		go e.drainDistillation()
	} else {
		e.workerMux.Unlock()
	}
	outcome := <-waiter
	return outcome.candidates, outcome.err
}

// drainDistillation worker 主循环（对齐 engine.py:150；D-16.8a-2 goroutine 承载）。
func (e *SymphonyFlowEngine) drainDistillation() {
	offeredKeys := map[string]struct{}{}
	for {
		// 「取队列 + 判空 + 退出」必须在同一临界区内原子完成：若拆成两个
		// 临界区，scheduleDistillation 可能在取走 waiters 之后、置
		// workerActive=false 之前把新 waiter 追加进 pendingWaiter，
		// 该 waiter 既不会被本循环消费（下一次循环已退出）也不会有人再
		// 启动 worker（workerActive 仍为 true），最终永久阻塞。
		e.workerMux.Lock()
		waiters := e.pendingWaiter
		e.pendingWaiter = nil
		if len(waiters) == 0 {
			e.workerActive = false
			e.workerMux.Unlock()
			return
		}
		e.workerMux.Unlock()
		if !e.retryNeededSnapshot() && !e.evidenceChangedSinceDistillation() {
			for _, waiter := range waiters {
				waiter <- distillOutcome{}
			}
			continue
		}
		distill := e.Distill
		if e.distillFn != nil {
			distill = e.distillFn
		}
		report, err := distill()
		if err != nil {
			e.workerMux.Lock()
			e.retryNeeded = true
			e.lastWorkerErr = err
			// 失败退出同样要复位 workerActive，否则后续 scheduleDistillation/
			// Flush 追加 waiter 后无人消费（Python 下次调度会因 task.done() 重建）
			e.workerActive = false
			failed := append(append([]chan distillOutcome{}, waiters...), e.pendingWaiter...)
			e.pendingWaiter = nil
			e.workerMux.Unlock()
			for _, waiter := range failed {
				waiter <- distillOutcome{err: err}
			}
			return
		}
		e.workerMux.Lock()
		e.retryNeeded = false
		e.lastWorkerErr = nil
		e.workerMux.Unlock()
		candidates := []CombinationCandidate{}
		for _, candidate := range e.newVerifiedCandidates(report) {
			key := candidate.RecipeID + ":v" + itoa(candidate.Version)
			if _, offered := offeredKeys[key]; !offered {
				candidates = append(candidates, candidate)
				offeredKeys[key] = struct{}{}
			}
		}
		for index, waiter := range waiters {
			if index == 0 {
				waiter <- distillOutcome{candidates: candidates}
			} else {
				waiter <- distillOutcome{}
			}
		}
	}
}

// evidenceChangedSinceDistillation 水位比对（对齐 engine.py:183）。
func (e *SymphonyFlowEngine) evidenceChangedSinceDistillation() bool {
	return e.Store.EvidenceFingerprint(nil) != e.Store.ReadDistillationFingerprint()
}

// unacknowledgedCurrentCandidates 未确认的当前候选（对齐 engine.py:186）。
func (e *SymphonyFlowEngine) unacknowledgedCurrentCandidates() []CombinationCandidate {
	candidates := []CombinationCandidate{}
	for _, recipeID := range e.ListRecipes() {
		candidate := e.GetCandidate(recipeID, 0)
		if candidate == nil {
			continue
		}
		if !e.Store.IsCandidateAcknowledged(candidate.RecipeID, candidate.Version) {
			candidates = append(candidates, *candidate)
		}
	}
	return candidates
}

// newVerifiedCandidates 蒸馏报告中的新 verified 候选（对齐 engine.py:196）。
func (e *SymphonyFlowEngine) newVerifiedCandidates(report *DistillReport) []CombinationCandidate {
	candidates := []CombinationCandidate{}
	seen := map[string]struct{}{}
	ordered := []string{}
	for _, recipeID := range append(append([]string{}, report.RecipesSaved...), report.RecipesUnchanged...) {
		if _, exists := seen[recipeID]; !exists {
			seen[recipeID] = struct{}{}
			ordered = append(ordered, recipeID)
		}
	}
	for _, recipeID := range ordered {
		recipe := e.GetRecipe(recipeID)
		if recipe == nil || recipe.Status != RecipeStatusActive || recipe.Grade != RecipeGradeVerified {
			continue
		}
		if !e.Store.IsCandidateAcknowledged(recipe.RecipeID, recipe.Version) {
			candidates = append(candidates, *candidateFromRecipe(recipe))
		}
	}
	return candidates
}

// buildRecipe 配方构建（对齐 engine.py:338；use_llm=False 时模板叙事）。
func (e *SymphonyFlowEngine) buildRecipe(
	result *DistillResult,
	records []*RecipeEvidence,
	maxExamples int,
	useLLM bool,
) (*ExperienceRecipe, error) {
	var llmClient interfaces.SymphonyLLM
	if useLLM {
		llmClient = e.LLMClient
	}
	capabilityInfos := map[string]any{}
	rawNodes, _ := result.SkillPack["nodes"].(map[string]any)
	for nodeID, rawNode := range rawNodes {
		node, ok := rawNode.(map[string]any)
		if !ok {
			continue
		}
		metadata, _ := node["metadata"].(map[string]any)
		if metadata == nil {
			metadata = map[string]any{}
		}
		capabilityInfos[nodeID] = metadata
	}
	texts := DistillTexts(records, result.SkillPack, maxExamples, llmClient, capabilityInfos)
	existing := e.Store.ReadRecipe(result.RecipeID, 0)
	version := 1
	if existing != nil {
		version = existing.Version + 1
	}
	provenance := RecipeProvenance(result, records)
	provenance["sample_queries"] = sanitizeQuerySlice(provenance["sample_queries"])
	mergedProvenance := map[string]any{}
	for key, value := range provenance {
		mergedProvenance[key] = value
	}
	mergedProvenance["narrative_source"] = texts["narrative_source"]
	return &ExperienceRecipe{
		RecipeID:             result.RecipeID,
		Name:                 stringOrEmpty(texts["name"]),
		Version:              version,
		Status:               result.Status,
		Grade:                result.Grade,
		Applicability:        texts["applicability"].(map[string]any),
		CombinationStructure: result.SkillPack,
		ExecutionNarrative:   stringOrEmpty(texts["execution_narrative"]),
		Quality:              result.Quality,
		Provenance:           mergedProvenance,
	}, nil
}

// saveRecipeVersioned 内容未变化时不产生新版本；返回是否落盘（对齐 engine.py:379）。
func (e *SymphonyFlowEngine) saveRecipeVersioned(recipe *ExperienceRecipe) bool {
	existing := e.Store.ReadRecipe(recipe.RecipeID, 0)
	if existing != nil && existing.ContentIdentity() == recipe.ContentIdentity() {
		recipe.Version = existing.Version
		if _, err := e.Store.UpdateRecipeCurrent(recipe); err != nil {
			logger.Warn(engineLogComponent).Err(err).Msg("[SymphonyFlowEngine] update recipe current failed")
		}
		return false
	}
	if existing != nil && existing.Status == RecipeStatusDeprecated {
		return false
	}
	if _, err := e.Store.SaveRecipe(recipe); err != nil {
		logger.Warn(engineLogComponent).Err(err).Msg("[SymphonyFlowEngine] save recipe failed")
		return false
	}
	return true
}

// publishApprovedPackage 渲染、发布并持久化一个包（回滚边界内）（对齐 engine.py:497）。
func (e *SymphonyFlowEngine) publishApprovedPackage(pkg map[string]any, artifactDir string) error {
	if err := os.MkdirAll(filepath.Dir(artifactDir), 0o755); err != nil {
		return err
	}
	temporary, err := os.MkdirTemp(filepath.Dir(artifactDir), "."+filepath.Base(artifactDir)+".")
	if err != nil {
		return err
	}
	var backupRoot, backup string
	published := false
	removeBackup := true
	defer func() {
		removeArtifactPath(temporary)
		if backupRoot != "" && removeBackup {
			removeArtifactPath(backupRoot)
		}
	}()
	func() {
		defer func() {
			if recover() != nil {
				err = fmt.Errorf("render failed")
			}
		}()
		if e.SkillAdapter == nil {
			if _, renderErr := (SkillAdapter{}).Render(pkg, temporary); renderErr != nil {
				panic(renderErr)
			}
		} else {
			if _, renderErr := e.SkillAdapter.Render(pkg, temporary); renderErr != nil {
				panic(renderErr)
			}
		}
	}()
	if err != nil {
		return err
	}
	if _, statErr := os.Lstat(artifactDir); statErr == nil {
		backupRoot, err = os.MkdirTemp(filepath.Dir(artifactDir), "."+filepath.Base(artifactDir)+".backup.")
		if err != nil {
			return err
		}
		backup = filepath.Join(backupRoot, "previous")
		if err = os.Rename(artifactDir, backup); err != nil {
			return err
		}
	}
	if err = os.Rename(temporary, artifactDir); err != nil {
		return err
	}
	published = true
	if _, err = e.Store.SavePackage(pkg); err != nil {
		// Python except BaseException：published→移除 artifact；有 backup 且 artifact 缺席→回滚
		if published {
			removeArtifactPath(artifactDir)
		}
		if backup != "" && pathExists(backup) && !pathExists(artifactDir) {
			if restoreErr := os.Rename(backup, artifactDir); restoreErr != nil {
				removeBackup = false
				return err
			}
			return err
		} else if backup != "" && pathExists(backup) {
			removeBackup = false
		}
		return err
	}
	return nil
}

// membersSupported 成员门（对齐 engine.py:99；仅 SkillPackAdapter 形态校验）。
func (e *SymphonyFlowEngine) membersSupported(structure map[string]any) bool {
	if e.SkillAdapter == nil {
		return true
	}
	// Python isinstance(self.skill_adapter, SkillPackAdapter)——非该形态不校验
	if _, isPack := e.SkillAdapter.(SkillPackAdapter); !isPack {
		return true
	}
	return (SkillPackAdapter{}).ValidateMembers(structure) == nil
}

// artifactLockFor (package_id, kind) 粒度互斥锁（对齐 engine.py:445 asyncio.Lock 族）。
func (e *SymphonyFlowEngine) artifactLockFor(packageID, targetKind string) *sync.Mutex {
	e.artifactMux.Lock()
	defer e.artifactMux.Unlock()
	key := packageID + ":" + targetKind
	lock, exists := e.artifactLocks[key]
	if !exists {
		lock = &sync.Mutex{}
		e.artifactLocks[key] = lock
	}
	return lock
}

// sanitizeQuerySlice sample_queries 脱敏（对齐 engine.py:304）。
func sanitizeQuerySlice(value any) []any {
	queries := asAnySlice(value)
	result := make([]any, 0, len(queries))
	for _, query := range queries {
		result = append(result, SanitizeDistilledText(query))
	}
	return result
}

// candidateFromRecipe 配方→展示快照（对齐 engine.py:608）。
func candidateFromRecipe(recipe *ExperienceRecipe) *CombinationCandidate {
	summaryParts := []string{
		pyStrip(stringOrEmpty(recipe.Applicability["task_description"])),
		pyStrip(stringOrEmpty(recipe.Applicability["trigger_conditions"])),
	}
	parts := []string{}
	for _, part := range summaryParts {
		if part != "" {
			parts = append(parts, part)
		}
	}
	summary := strings.Join(parts, " — ")
	rawEdges, _ := recipe.CombinationStructure["edges"].([]any)
	structure := [][3]string{}
	for _, rawEdge := range rawEdges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			continue
		}
		relation := stringOrEmpty(edge["relation"])
		if relation == "" {
			relation = string(CanFeed)
		}
		structure = append(structure, [3]string{stringOrEmpty(edge["source"]), stringOrEmpty(edge["target"]), relation})
	}
	return &CombinationCandidate{
		RecipeID:       recipe.RecipeID,
		Version:        recipe.Version,
		Name:           recipe.Name,
		Applicability:  summary,
		Structure:      structure,
		ExecutionCount: intFromAnyOr(recipe.Quality["execution_count"], 0),
		SuccessCount:   intFromAnyOr(recipe.Quality["success_count"], 0),
		SuccessRate:    floatFromAnyOr(recipe.Quality["pack_success_rate"], 0.0),
	}
}

// removeArtifactPath 符号链接/文件/目录三形态删除（对齐 engine.py:637）。
func removeArtifactPath(path string) {
	info, err := os.Lstat(path)
	if err != nil {
		return
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode().IsRegular() {
		_ = os.Remove(path)
	} else if info.IsDir() {
		_ = os.RemoveAll(path)
	}
}

// pathExists 路径存在判定（不跟随符号链接，对齐 os.path.lexists）。
func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
