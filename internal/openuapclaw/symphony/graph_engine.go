package symphony

import (
	"context"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
)

// SymphonyGraphEngine 暴露图谱生命周期操作并保持服务内聚的统一门面。
// 对齐 graph_engine.py:27（方案 A：D-16-2-h 回收，归位 symphony 包根）。
type SymphonyGraphEngine struct {
	orchestrationService *orchestration.OrchestrationService
	// observationService 观测服务（非空即真实实现，替代 16.2 占位桩）
	observationService *observation.GraphObservationService
}

// ProgressCallback 进度回调别名（对齐 graph_engine.py:23）。
type ProgressCallback = orchestration.ProgressCallback

// logComponent 门面日志组件
const logComponent = logger.ComponentAgentCore

// NewSymphonyGraphEngine 构造门面（对齐 graph_engine.py:35 __init__）。
func NewSymphonyGraphEngine(orchestrationService *orchestration.OrchestrationService) *SymphonyGraphEngine {
	root := orchestrationService.GraphArtifactRoot()
	return &SymphonyGraphEngine{
		orchestrationService: orchestrationService,
		observationService:   observation.NewGraphObservationService(root),
	}
}

// Status 返回工件状态（对齐 graph_engine.py:39）
func (e *SymphonyGraphEngine) Status(expectedSnapshot map[string]any) (*artifactstore.GraphArtifactStatus, error) {
	return e.orchestrationService.Status(expectedSnapshot, false)
}

// Read 读取能力图谱（对齐 graph_engine.py:42）
func (e *SymphonyGraphEngine) Read(version string) (orchestration.CapabilityGraph, error) {
	return e.orchestrationService.Read(version)
}

// AddSkills 批次新增 Skill 并重投影观测（对齐 graph_engine.py:45）
func (e *SymphonyGraphEngine) AddSkills(ctx context.Context, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error) {
	result, err := e.orchestrationService.ApplySkillGraphMutation(ctx, orchestration.MutationAdd, changedSkillIDs, requestID, sourceRevision)
	if err != nil {
		return nil, err
	}
	if err := e.reprojectObservations(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

// UpdateSkills 批次更新 Skill 并重投影观测（对齐 graph_engine.py:61）
func (e *SymphonyGraphEngine) UpdateSkills(ctx context.Context, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error) {
	result, err := e.orchestrationService.ApplySkillGraphMutation(ctx, orchestration.MutationUpdate, changedSkillIDs, requestID, sourceRevision)
	if err != nil {
		return nil, err
	}
	if err := e.reprojectObservations(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

// DeleteSkills 批次删除 Skill 并重投影观测（对齐 graph_engine.py:77）
func (e *SymphonyGraphEngine) DeleteSkills(ctx context.Context, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error) {
	result, err := e.orchestrationService.ApplySkillGraphMutation(ctx, orchestration.MutationDelete, changedSkillIDs, requestID, sourceRevision)
	if err != nil {
		return nil, err
	}
	if err := e.reprojectObservations(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

// Build 全量构建（对齐 graph_engine.py:93）
func (e *SymphonyGraphEngine) Build(ctx context.Context, force bool, progress, progressCallback ProgressCallback, prepareArtifact orchestration.PrepareArtifactHook) (*artifactstore.GraphBuildResult, error) {
	result, err := e.orchestrationService.Build(ctx, force, progress, progressCallback, prepareArtifact)
	if err != nil {
		return nil, err
	}
	if err := e.reprojectObservations(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

// CancelBuild 取消构建（对齐 graph_engine.py:110）
func (e *SymphonyGraphEngine) CancelBuild(ctx context.Context) (*artifactstore.GraphArtifactStatus, error) {
	return e.orchestrationService.CancelBuild(ctx)
}

// Plan 在线编排：动态图开启时先取观测快照喂给服务（对齐 graph_engine.py:113）
func (e *SymphonyGraphEngine) Plan(ctx context.Context, query string, candidateIDs []string, language string, progress ProgressCallback, disabledCapabilityIDs []string, graphScopeID, mergedRevision, taskClusterID, mode string, progressCallback ProgressCallback) (orchestration.OrchestrationPlan, error) {
	var snapshotPayload map[string]any
	var graphRevision string
	var graphSnapshot map[string]any
	if e.orchestrationService.Config().DynamicGraphEnabled {
		snapshot, err := e.observationService.GetSnapshot(graphScopeID, mergedRevision)
		if err != nil {
			if mergedRevision != "" {
				return nil, err
			}
			logger.Warn(logComponent).
				Err(err).
				Msg("Symphony observation snapshot is unavailable; planning with the current static graph.")
		} else if snapshot != nil {
			snapshotPayload = snapshot.Overlay
			graphRevision = snapshot.StaticRevision
			graphSnapshot = map[string]any{
				"graph_scope_id":       snapshot.GraphScopeID,
				"static_revision":      snapshot.StaticRevision,
				"observation_revision": snapshot.ObservationRevision,
				"merged_revision":      snapshot.MergedRevision,
				"high_water_sequence":  snapshot.HighWaterSequence,
			}
		}
	}
	return e.orchestrationService.Plan(ctx, query, candidateIDs, language, progress,
		disabledCapabilityIDs, snapshotPayload, graphRevision, graphSnapshot, taskClusterID, mode, progressCallback)
}

// SubmitObservation 追加一条规范执行观测供异步学习（对齐 graph_engine.py:156）
func (e *SymphonyGraphEngine) SubmitObservation(value *observation.GraphEvolutionInput) (*observation.ObservationReceipt, error) {
	return e.observationService.Submit(value)
}

// GetSnapshot 返回不可变静态加观测规划快照（对齐 graph_engine.py:161）
func (e *SymphonyGraphEngine) GetSnapshot(graphScopeID, mergedRevision string) (*observation.GraphSnapshot, error) {
	return e.observationService.GetSnapshot(graphScopeID, mergedRevision)
}

// FlushObservations 等待已提交观测对后续规划可见（对齐 graph_engine.py:170；timeout 秒，<=0 无超时）。
func (e *SymphonyGraphEngine) FlushObservations(timeout float64) error {
	timeoutDuration := time.Duration(0)
	if timeout > 0 {
		timeoutDuration = time.Duration(timeout * float64(time.Second))
	}
	return e.observationService.Flush(timeoutDuration)
}

// Close 排空并停止门面持有的观测 worker（对齐 graph_engine.py:175）
func (e *SymphonyGraphEngine) Close() error {
	return e.observationService.Close()
}

func (e *SymphonyGraphEngine) getSnapshot(graphScopeID, mergedRevision string) (*observation.GraphSnapshot, error) {
	return e.observationService.GetSnapshot(graphScopeID, mergedRevision)
}

func (e *SymphonyGraphEngine) reprojectObservations(ctx context.Context) error {
	_ = ctx
	if !e.orchestrationService.Config().DynamicGraphEnabled {
		return nil
	}
	if _, err := e.observationService.ReprojectAllSafely(); err != nil {
		logger.Warn(logComponent).
			Err(err).
			Msg("Symphony observation reprojection failed; the published static graph remains active.")
	}
	return nil
}
