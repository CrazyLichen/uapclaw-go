package symphony

// build.go 离线 Symphony 图谱构建与刷新（一比一对齐 build.py:62-561）。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	coresymphony "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/evaluation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	coreobservation "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
	coreorchestration "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// SymphonyRuntimeType build.py 引用的 core SymphonyRuntime 别名。
type SymphonyRuntimeType = coresymphony.SymphonyRuntime

// ──────────────────────────── 结构体 ────────────────────────────

// GraphStatus 图谱存在性与差异状态（对齐 build.py:62）。
type GraphStatusResult struct {
	Success         bool
	GraphDir        string
	Exists          bool
	Stale           bool
	SkillCount      int
	ChangedCount    int
	AddedCount      int
	RemovedCount    int
	ResumeAvailable bool
	CheckpointDir   string
	Detail          string
}

// ToDict 投影（对齐 build.py:75，键序照原文）。
func (s *GraphStatusResult) ToDict() map[string]any {
	return map[string]any{
		"success": s.Success, "graph_dir": s.GraphDir, "exists": s.Exists,
		"stale": s.Stale, "skill_count": s.SkillCount, "changed_count": s.ChangedCount,
		"added_count": s.AddedCount, "removed_count": s.RemovedCount,
		"resume_available": s.ResumeAvailable, "checkpoint_dir": s.CheckpointDir,
		"detail": s.Detail,
	}
}

// GraphBuildOutcome 构建结果（对齐 build.py:92 GraphBuildResult；Go 与
// orchestration.GraphBuildResult 同名避撞——偏差 新-c 同族）。
type GraphBuildOutcome struct {
	Success               bool
	GraphDir              string
	SkillCount            int
	ReusedCount           int
	ExtractedCount        int
	RemovedCount          int
	EdgeCount             int
	DiagnosticsCount      int
	RelationReusedCount   int
	RelationResolvedCount int
	Version               string
	Detail                string
}

// ToDict 投影（对齐 build.py:103）。
func (r *GraphBuildOutcome) ToDict() map[string]any {
	return map[string]any{
		"success": r.Success, "graph_dir": r.GraphDir, "skill_count": r.SkillCount,
		"reused_count": r.ReusedCount, "extracted_count": r.ExtractedCount,
		"removed_count": r.RemovedCount, "edge_count": r.EdgeCount,
		"diagnostics_count":       r.DiagnosticsCount,
		"relation_reused_count":   r.RelationReusedCount,
		"relation_resolved_count": r.RelationResolvedCount,
		"version":                 r.Version, "detail": r.Detail,
	}
}

// GraphBuildRuntimeFactory 可测应用边界后的 core 指纹组件工厂（对齐 build.py:123）。
type GraphBuildRuntimeFactory struct {
	// ScanFn 扫描注入点（nil 时走真身 SkillFolderScanner）
	ScanFn func(skillsRoot string, maxDepth *int) (*fingerprint.ScanResult, error)
	// FingerprintServiceFn 指纹服务注入点（nil 时走真身 FingerprintService）
	FingerprintServiceFn func(scanResult *fingerprint.ScanResult, artifactRoot string, llmConfig *LLMConfig, runtimeConfig *swarmcommon.SymphonyConfig) (orchestrationFingerprintService, error)
}

// coreModelSymphonyLLM core Model → interfaces.SymphonyLLM 适配（首消费方 16.6a 批二）。
type coreModelSymphonyLLM struct{ model *corellm.Model }

// NewCoreModelSymphonyLLM 构造 core Model → SymphonyLLM 适配（16.7 装配缝
// 消费方：symphony_graph_evolution rail 边判决 LLM；同包私有形态的导出入口）。
func NewCoreModelSymphonyLLM(model *corellm.Model) interfaces.SymphonyLLM {
	return &coreModelSymphonyLLM{model: model}
}

// Invoke 实现 SymphonyLLM（core Invoke 的 any 载荷承载）。
func (a *coreModelSymphonyLLM) Invoke(ctx context.Context, messages interfaces.SymphonyMessages, options *interfaces.InvokeOptions) (any, error) {
	invokeOpts := []model_clients.InvokeOption{}
	if options != nil {
		if options.Temperature != nil {
			invokeOpts = append(invokeOpts, model_clients.WithInvokeTemperature(*options.Temperature))
		}
		if options.Timeout != nil {
			invokeOpts = append(invokeOpts, model_clients.WithInvokeTimeout(*options.Timeout))
		}
		if options.MaxTokens != nil {
			invokeOpts = append(invokeOpts, model_clients.WithInvokeMaxTokens(int(*options.MaxTokens)))
		}
	}
	return a.model.Invoke(ctx, modelClientsMessages(messages), invokeOpts...)
}

// modelClientsMessages interfaces 联合形态 → model_clients 参数（字段承载）。
func modelClientsMessages(messages interfaces.SymphonyMessages) model_clients.MessagesParam {
	if messages.IsText {
		return model_clients.NewTextMessagesParam(messages.Text)
	}
	return model_clients.NewDictsMessagesParam(messages.Items)
}

// symphonyObserverAdapter 批二闭包 → interfaces.ModelResponseObserver 适配。
type symphonyObserverAdapter struct {
	inner func(response any, stage string, operation any)
}

// 观察接口（interfaces.ModelResponseObserver func 形态——直接函数值承载）。
func symphonyObserverAdapterOf(inner func(response any, stage string, operation any)) interfaces.ModelResponseObserver {
	return func(response any, stage string, operation string) error {
		inner(response, stage, operation)
		return nil
	}
}

// orchestrationFingerprintService 指纹服务最小消费面（真身 *fingerprint.FingerprintService）。
type orchestrationFingerprintService interface {
	Build(ctx context.Context, force bool, traces []models.EvaluationCase, window *evaluation.EvaluationWindow, progressCallback func(map[string]any)) (*models.FingerprintArtifact, error)
}

// SymphonyGraphBuilder 构建与刷新离线图谱（对齐 build.py:161）。
type SymphonyGraphBuilder struct {
	// runtimeFactory 组件工厂
	runtimeFactory *GraphBuildRuntimeFactory
	// stateBuilder 状态构建器
	stateBuilder *GraphStateBuilder
	// activeCheckpoint 在途断点
	activeCheckpoint *BuildCheckpoint
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyGraphBuilder 构造（对齐 build.py:165；nil 工厂走真身）。
func NewSymphonyGraphBuilder(runtimeFactory *GraphBuildRuntimeFactory, stateBuilder *GraphStateBuilder) *SymphonyGraphBuilder {
	if runtimeFactory == nil {
		runtimeFactory = &GraphBuildRuntimeFactory{}
	}
	if stateBuilder == nil {
		stateBuilder = &GraphStateBuilder{}
	}
	return &SymphonyGraphBuilder{runtimeFactory: runtimeFactory, stateBuilder: stateBuilder}
}

// Scan 真身扫描（对齐 build.py:126 scan 静态方法）。
func (f *GraphBuildRuntimeFactory) Scan(skillsRoot string, maxDepth *int) (*fingerprint.ScanResult, error) {
	if f.ScanFn != nil {
		return f.ScanFn(skillsRoot, maxDepth)
	}
	scanner, err := fingerprint.NewSkillFolderScanner(skillsRoot, nil, maxDepth, "", "")
	if err != nil {
		return nil, err
	}
	return scanner.Scan()
}

// FingerprintService 真身指纹服务（对齐 build.py:133 fingerprint_service 静态方法）。
func (f *GraphBuildRuntimeFactory) FingerprintService(scanResult *fingerprint.ScanResult, artifactRoot string, llmConfig *LLMConfig, runtimeConfig *swarmcommon.SymphonyConfig) (orchestrationFingerprintService, error) {
	if f.FingerprintServiceFn != nil {
		return f.FingerprintServiceFn(scanResult, artifactRoot, llmConfig, runtimeConfig)
	}
	// 偏差 D-16.6a-b2-2：Python 传 FingerprintArtifactCapabilityProvider（core 服务
	// 消费指纹元组）；16.1 Go FingerprintService 契约消费描述符 provider——
	// 以 ScanResultCapabilityProvider 接线，复用计数由 LogicalFingerprintCounts 承载
	settings := FingerprintSettingsFromSwarm(runtimeConfig, llmConfig)
	var llm interfaces.SymphonyLLM
	var observer interfaces.ModelResponseObserver
	if llmConfig != nil {
		model, modelErr := ModelFromConfig(llmConfig)
		if modelErr != nil {
			return nil, modelErr
		}
		llm = &coreModelSymphonyLLM{model: model}
		observer = symphonyObserverAdapterOf(ModelResponseObserverFromConfig(llmConfig))
	}
	return fingerprint.NewFingerprintService(
		&ScanResultCapabilityProvider{Result: scanResult},
		artifactRoot,
		llm,
		settings,
		nil,
		observer,
	)
}

// Status 图谱状态（对齐 build.py:172 status）。
func (b *SymphonyGraphBuilder) Status(skillsRoot, graphDir string, llmConfig *LLMConfig, symphonyConfig *swarmcommon.SymphonyConfig) (*GraphStatusResult, error) {
	runtimeConfig := symphonyConfig
	if runtimeConfig == nil {
		runtimeConfig = swarmcommon.DefaultSymphonyConfig()
	}
	outputDir := absPathStr(graphDir)
	scanResult, err := b.runtimeFactory.Scan(skillsRoot, runtimeConfig.Fingerprint.Scan.MaxDepth)
	if err != nil {
		return nil, err
	}
	currentHashes := b.stateBuilder.CapabilityHashes(scanResult.Capabilities)
	state := LoadGraphState(outputDir)
	activeEntries := state.ActiveEntries()
	exists := GraphExists(outputDir)
	added := []string{}
	for path := range currentHashes {
		if _, inState := activeEntries[path]; !inState {
			added = append(added, path)
		}
	}
	changed := []string{}
	for path, digest := range currentHashes {
		if entry, inState := activeEntries[path]; inState && entry.ContentHash != digest {
			changed = append(changed, path)
		}
	}
	removed := []string{}
	for path := range activeEntries {
		if _, inHashes := currentHashes[path]; !inHashes {
			removed = append(removed, path)
		}
	}
	stale := !exists || len(added) > 0 || len(changed) > 0 || len(removed) > 0
	if exists && !stale {
		// 对齐 build.py:196-225：读取已发布工件 → 状态源快照 → identity runtime fresh 判定
		identityStale, staleErr := b.statusStaleViaIdentity(outputDir, scanResult, currentHashes, runtimeConfig, llmConfig)
		if staleErr != nil {
			stale = true
		} else {
			stale = identityStale
		}
	}
	resumeFrom := LatestIncompleteBuild(outputDir)
	detail := "graph is fresh"
	if !exists {
		detail = "Symphony graph is missing"
	} else if stale {
		detail = "Symphony graph is stale"
	}
	sort.Strings(added)
	sort.Strings(changed)
	sort.Strings(removed)
	return &GraphStatusResult{
		Success: true, GraphDir: outputDir, Exists: exists, Stale: stale,
		SkillCount: len(scanResult.Capabilities), ChangedCount: len(changed),
		AddedCount: len(added), RemovedCount: len(removed),
		ResumeAvailable: resumeFrom != "",
		CheckpointDir:   resumeFrom,
		Detail:          detail,
	}, nil
}

// Build 构建/刷新（对齐 build.py:242 build，步骤序照搬；ctx 承载取消链，
// Python asyncio CancelledError 的 Go 等价协作取消，见 D-16.11-3）。
func (b *SymphonyGraphBuilder) Build(
	ctx context.Context,
	skillsRoot, graphDir string,
	llmConfig *LLMConfig,
	force bool,
	buildLog func(stage string, details map[string]any),
	symphonyConfig *swarmcommon.SymphonyConfig,
	resume bool,
	evaluationWindow *evaluation.EvaluationWindow,
) (*GraphBuildOutcome, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runtimeConfig := symphonyConfig
	if runtimeConfig == nil {
		runtimeConfig = swarmcommon.DefaultSymphonyConfig()
	}
	outputDir := absPathStr(graphDir)
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, err
	}
	ResetLLMTokenUsage()
	runID := NewRunID()
	checkpoint := NewBuildCheckpoint(BuildRunDir(outputDir, runID))
	artifactDir := filepath.Join(BuildRunDir(outputDir, runID), "artifacts")
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		return nil, err
	}
	var resumeFrom string
	if resume {
		resumeFrom = LatestIncompleteBuild(outputDir)
	}
	details := map[string]any{"status": "running", "skills_root": skillsRoot, "graph_dir": outputDir, "artifact_dir": artifactDir, "force": force, "resume_from": resumeFrom}
	checkpoint.Record("update.start", "running", details)
	b.activeCheckpoint = checkpoint
	if resumeFrom != "" {
		RecordBuildLog(buildLog, "resume.detected", map[string]any{"checkpoint_dir": resumeFrom})
	}

	RecordBuildLog(buildLog, "scan.start", map[string]any{"skills_root": skillsRoot})
	scanResult, err := b.runtimeFactory.Scan(skillsRoot, runtimeConfig.Fingerprint.Scan.MaxDepth)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	currentHashes := b.stateBuilder.CapabilityHashes(scanResult.Capabilities)
	oldState := LoadGraphState(outputDir)
	activeEntries := oldState.ActiveEntries()
	removedPaths := []string{}
	for path := range activeEntries {
		if _, inHashes := currentHashes[path]; !inHashes {
			removedPaths = append(removedPaths, path)
		}
	}
	settings := FingerprintSettingsFromSwarm(runtimeConfig, llmConfig)
	fingerprintSignature := settings.Signature()
	reusedCount, extractedCount := LogicalFingerprintCounts(outputDir, currentHashes, activeEntries, fingerprintSignature, force)
	RecordBuildLog(buildLog, "scan.done", map[string]any{"capability_count": len(scanResult.Capabilities), "diagnostics_count": len(scanResult.Diagnostics)})
	RecordBuildLog(buildLog, "diff.done", map[string]any{"reused_count": reusedCount, "extracted_count": extractedCount, "removed_count": len(removedPaths)})
	checkpoint.Record("fingerprint.start", "running", nil)
	RecordBuildLog(buildLog, "fingerprint.extract.start", map[string]any{"capability_count": len(scanResult.Capabilities)})
	fingerprintService, err := b.runtimeFactory.FingerprintService(scanResult, outputDir, llmConfig, runtimeConfig)
	if err != nil {
		return nil, err
	}

	recordFingerprintProgress := func(event map[string]any) {
		if pyStrOf(event["event"]) != "fingerprint.extract.progress" {
			return
		}
		RecordBuildLog(buildLog, "fingerprint.extract.start", map[string]any{"current": event["current"], "total": event["total"]})
	}
	traceStore := coreobservation.NewEvaluationCaseStore(outputDir)
	traces, traceErr := traceStore.Load()
	if traceErr != nil {
		RecordBuildLog(buildLog, "trace.load.failed", map[string]any{"error": fmt.Sprintf("%T", traceErr)})
		traces = nil
	} else if len(traces) > 0 {
		RecordBuildLog(buildLog, "trace.cases.loaded", map[string]any{"count": len(traces)})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fingerprintArtifact, buildErr := fingerprintService.Build(ctx, force, traces, evaluationWindow, recordFingerprintProgress)
	if buildErr != nil {
		return nil, buildErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fingerprintFailureCount := 0
	for i := range fingerprintArtifact.Fingerprints {
		fingerprintFailureCount += len(fingerprintArtifact.Fingerprints[i].Failures)
	}
	checkpoint.Record("fingerprint.done", "running", map[string]any{"reused_count": reusedCount, "extracted_count": extractedCount, "failure_count": fingerprintFailureCount})
	RecordBuildLog(buildLog, "fingerprint.done", map[string]any{"reused_count": reusedCount, "extracted_count": extractedCount, "failure_count": fingerprintFailureCount})
	RecordBuildLog(buildLog, "artifact.fingerprints.write.start", map[string]any{"artifact": fingerprint.FingerprintArtifactFilename})
	if err := WriteJSONFile(filepath.Join(artifactDir, fingerprint.FingerprintArtifactFilename), fingerprintArtifact); err != nil {
		return nil, err
	}
	RecordBuildLog(buildLog, "artifact.fingerprints.write.done", map[string]any{"artifact": fingerprint.FingerprintArtifactFilename, "fingerprint_count": len(fingerprintArtifact.Fingerprints)})

	RecordBuildLog(buildLog, "graph.build.start", map[string]any{"fingerprint_count": len(fingerprintArtifact.Fingerprints), "workers": runtimeConfig.Build.Workers})
	capabilityDicts := capabilityDictsOf(&fingerprintArtifact.Fingerprints)
	sourceSnapshot := GraphSourceSnapshot(capabilityDicts, currentHashes, fingerprintArtifact, fingerprintSignature, runtimeConfig, llmConfig)
	fingerprintsByID := map[string]*models.CapabilityFingerprint{}
	for i := range fingerprintArtifact.Fingerprints {
		fp := &fingerprintArtifact.Fingerprints[i]
		fingerprintsByID[fp.CapabilityID] = fp
	}
	newState := b.stateBuilder.NextState(scanResult.Capabilities, currentHashes, fingerprintsByID, oldState, removedPaths)
	preparedGraph := map[string]any{}
	graphResolution := map[string]any{}
	// graphResolution 并发保护：Python 单线程事件循环无此问题——
	// Go 进度事件（分发 goroutine）与 prepare_artifact（构建 goroutine）并发读写
	var graphResolutionMu sync.Mutex

	prepareArtifact := func(versionDir string) error {
		// 在 agent-core 切换 current.json 之前把版本补齐（对齐 Python 原注释语义）
		graphPayload, err := ReadJSONFile(filepath.Join(versionDir, "graph.json"))
		if err != nil {
			return err
		}
		for key, value := range graphPayload {
			preparedGraph[key] = value
		}
		edgeCount := lenOfAny(graphPayload["edges"])
		relationReused, relationResolved := RelationCacheCounts(graphPayload, force)
		graphDiagnostics := mapSliceAny(graphPayload["diagnostics"])
		graphResolutionMu.Lock()
		candidateCount := NonnegativeInt(graphResolution["candidate_count"], 0)
		matchCount := NonnegativeInt(graphResolution["match_count"], edgeCount)
		acceptedMatchCount := NonnegativeInt(graphResolution["accepted_match_count"], edgeCount)
		graphResolutionMu.Unlock()
		checkpoint.Record("graph.done", "running", map[string]any{"edge_count": edgeCount, "relation_reused_count": relationReused, "relation_resolved_count": relationResolved})
		RecordBuildLog(buildLog, "graph.build.done", map[string]any{
			"candidate_count": candidateCount, "match_count": matchCount,
			"accepted_match_count": acceptedMatchCount, "edge_count": edgeCount,
			"diagnostics_count":     len(graphDiagnostics),
			"relation_reused_count": relationReused, "relation_resolved_count": relationResolved,
		})
		checkpoint.Record("publish.start", "running", nil)
		RecordBuildLog(buildLog, "artifact.graph.write.start", nil)
		if err := CopyFingerprintArtifact(artifactDir, versionDir); err != nil {
			return err
		}
		if err := WriteJSONFile(filepath.Join(versionDir, "llm_token_usage.json"), GetLLMTokenUsageSummary()); err != nil {
			return err
		}
		RecordBuildLog(buildLog, "artifact.graph.write.done", nil)
		RecordBuildLog(buildLog, "state.write.start", map[string]any{"path": filepath.Join(versionDir, GraphStateFilename)})
		if err := WriteGraphState(newState, versionDir); err != nil {
			return err
		}
		RecordBuildLog(buildLog, "state.write.done", nil)
		return nil
	}

	// 偏差 D-16.6a-b2-3：Python capability_provider 传 CapabilityProvider 对象
	// （FingerprintArtifactCapabilityProvider）；Go orchestration LoadInventory
	// 契约为 []any/callable——以 callable 返回指纹列表承载
	fingerprintProvider := func() ([]any, error) {
		items := make([]any, 0, len(fingerprintArtifact.Fingerprints))
		for i := range fingerprintArtifact.Fingerprints {
			items = append(items, &fingerprintArtifact.Fingerprints[i])
		}
		return items, nil
	}
	runtime, err := coresymphony.NewSymphonyRuntime(
		outputDir,
		fingerprintProvider,
		modelOrNil(llmConfig),
		observerOrNil(llmConfig),
		mustBuildOrchestrationConfig(runtimeConfig),
		sourceSnapshot,
		GraphConfigFromSwarm(runtimeConfig),
		prepareArtifact,
		nil,
		"default",
	)
	if err != nil {
		return nil, err
	}
	checkpoint.Record("graph.start", "running", nil)
	progressAdapter := PublicProgressAdapter(buildLog, graphResolution)
	var progress coreorchestration.ProgressCallback
	if progressAdapter != nil {
		progress = func(item coreorchestration.OrchestrationProgress) any {
			graphResolutionMu.Lock()
			defer graphResolutionMu.Unlock()
			progressAdapter(item)
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	graphBuild, buildGraphErr := runtime.Orchestration().Build(ctx, force, progress, nil, nil)
	if buildGraphErr != nil {
		return nil, buildGraphErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var graphPayload map[string]any
	if len(preparedGraph) > 0 {
		graphPayload = preparedGraph
	} else {
		payload, readErr := runtime.Orchestration().Read("")
		if readErr != nil {
			return nil, readErr
		}
		graphPayload = payload
	}
	edgeCount := lenOfAny(graphPayload["edges"])
	graphDiagnostics := mapSliceAny(graphPayload["diagnostics"])
	relationReused, relationResolved := RelationCacheCounts(graphPayload, force)
	publishedDir := filepath.Dir(graphBuild.GraphPath)
	checkpoint.Record("publish.done", "success", map[string]any{"version": graphBuild.Version, "published_dir": publishedDir})
	CleanupPublishedBuildArtifacts(artifactDir)

	return &GraphBuildOutcome{
		Success:               true,
		GraphDir:              outputDir,
		SkillCount:            len(scanResult.Capabilities),
		ReusedCount:           reusedCount,
		ExtractedCount:        extractedCount,
		RemovedCount:          len(removedPaths),
		EdgeCount:             edgeCount,
		DiagnosticsCount:      len(scanResult.Diagnostics) + fingerprintFailureCount + len(graphDiagnostics),
		RelationReusedCount:   relationReused,
		RelationResolvedCount: relationResolved,
		Version:               graphBuild.Version,
	}, nil
}

// CancelActiveCheckpoint 任务中止后标记在途断点取消（对齐 build.py:540）。
func (b *SymphonyGraphBuilder) CancelActiveCheckpoint(reason string) bool {
	checkpoint := b.activeCheckpoint
	if checkpoint == nil {
		return false
	}
	if _, err := os.Stat(checkpoint.Path); err != nil {
		return false
	}
	if !checkpoint.IsRunning() {
		return false
	}
	checkpoint.RecordCancelled(reason)
	return true
}

// ClearActiveCheckpoint 公开构建调用结束后释放断点引用（对齐 build.py:554）。
func (b *SymphonyGraphBuilder) ClearActiveCheckpoint() {
	b.activeCheckpoint = nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// statusStaleViaIdentity 身份 runtime fresh 判定（对齐 build.py:196-225 内联段）。
func (b *SymphonyGraphBuilder) statusStaleViaIdentity(outputDir string, scanResult *fingerprint.ScanResult, currentHashes map[string]string, runtimeConfig *swarmcommon.SymphonyConfig, llmConfig *LLMConfig) (bool, error) {
	runtime, err := newIdentityRuntime(outputDir)
	if err != nil {
		return true, err
	}
	artifact, err := runtime.Orchestration().Read("")
	if err != nil {
		return true, err
	}
	capabilities := mapSliceAny(artifact["capabilities"])
	sourceSnapshot, _ := artifact["source_snapshot"].(map[string]any)
	if sourceSnapshot == nil {
		sourceSnapshot = map[string]any{}
	}
	expectedSnapshot := GraphStatusSourceSnapshot(capabilities, currentHashes, runtimeConfig, llmConfig, sourceSnapshot)
	// scan 快照合并（model_dump(mode=json, exclude_none=True) 承载）
	if scanSnapshot := scanResult.SourceSnapshot(); scanSnapshot != nil {
		if data, err := jsonMarshalNoEscape(scanSnapshot); err == nil {
			var decoded map[string]any
			if jsonUnmarshalInto(data, &decoded) == nil {
				for key, value := range decoded {
					expectedSnapshot[key] = value
				}
			}
		}
	}
	buildConfig, err := GraphBuildOrchestrationConfigFromSwarm(runtimeConfig)
	if err != nil {
		return true, err
	}
	identityRuntime, err := coresymphony.NewSymphonyRuntime(
		outputDir, []any{}, nil, nil,
		buildConfig,
		expectedSnapshot,
		GraphConfigFromSwarm(runtimeConfig),
		nil, nil, "default",
	)
	if err != nil {
		return true, err
	}
	status, err := identityRuntime.Orchestration().Status(expectedSnapshot, false)
	if err != nil {
		return true, err
	}
	return !status.Fresh, nil
}

// capabilityDictsOf 指纹 → 字典列表（to_dict 承载）。
func capabilityDictsOf(fingerprints *[]models.CapabilityFingerprint) []map[string]any {
	out := make([]map[string]any, 0, len(*fingerprints))
	for i := range *fingerprints {
		out = append(out, (*fingerprints)[i].ToDict())
	}
	return out
}

// modelOrNil nil llm → nil model。
func modelOrNil(llmConfig *LLMConfig) *corellm.Model {
	if llmConfig == nil {
		return nil
	}
	model, err := ModelFromConfig(llmConfig)
	if err != nil {
		return nil
	}
	return model
}

// observerOrNil nil llm → nil observer。
func observerOrNil(llmConfig *LLMConfig) interfaces.ModelResponseObserver {
	if llmConfig == nil {
		return nil
	}
	return symphonyObserverAdapterOf(ModelResponseObserverFromConfig(llmConfig))
}

// observerAdapter 接口适配（ModelResponseObserver → 批二闭包）。
type observerAdapter struct {
	inner func(response any, stage string, operation any)
}

// ObserveResponse 接口方法（签名以 interfaces.ModelResponseObserver 原文为准）。
// mustBuildOrchestrationConfig 构建期配置（失败 panic——Python dataclass 构造同价）。
func mustBuildOrchestrationConfig(runtimeConfig *swarmcommon.SymphonyConfig) *coreorchestration.OrchestrationConfig {
	cfg, err := GraphBuildOrchestrationConfigFromSwarm(runtimeConfig)
	if err != nil {
		panic(err)
	}
	return cfg
}

// absPathStr 绝对化。
func absPathStr(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// timeNowIso 保留（updated_at 语义锚）。
var (
	_ = time.Now
	_ = interfaces.ModelResponseObserver(nil)
	_ = model_clients.WithInvokeTimeout
)
