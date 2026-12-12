package orchestration

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// logComponent 门面日志组件
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 结构体 ────────────────────────────

// ProgressCallback 进度回调（对齐 graph_engine.py:23）
type ProgressCallback func(OrchestrationProgress) any

// OrchestrationService 门面消费的编排服务能力面（对齐 Python OrchestrationService 被
// OrchestrationServiceAPI（Go 命名必要偏差：Python 同名类为真身，16.3 落地；接口为门面消费面）
// SymphonyGraphEngine 调用的六个方法；真身实现 service.py：build/apply_skill_graph_mutation
// 属 16.3 构建批、plan 属 16.6 编排批——偏差 D-16-2-c）
type OrchestrationServiceAPI interface {
	// Status 工件状态（对齐 service.py:115）
	Status(expectedSnapshot map[string]any, building bool) (*GraphArtifactStatus, error)
	// Read 读取当前或指定版本图谱（对齐 service.py:126）
	Read(version string) (CapabilityGraph, error)
	// Build 全量构建发布（对齐 service.py:129）
	Build(ctx context.Context, force bool, progress, progressCallback ProgressCallback, prepareArtifact PrepareArtifactHook) (*GraphBuildResult, error)
	// CancelBuild 取消构建（对齐 service.py:232）
	CancelBuild(ctx context.Context) (*GraphArtifactStatus, error)
	// ApplySkillGraphMutation 应用同质 Skill 变更批（对齐 service.py:204）
	ApplySkillGraphMutation(ctx context.Context, operation MutationOperation, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error)
	// Plan 在线编排（对齐 service.py:238；⤴️16.6；snapshot 为观测快照透传位，⤴️16.10）
	Plan(ctx context.Context, query string, candidateIDs []string, language string, progress ProgressCallback, disabledCapabilityIDs []string, graphScopeID, mergedRevision, taskClusterID, mode string, progressCallback ProgressCallback, snapshot *GraphSnapshot) (OrchestrationPlan, error)
}

// SymphonyGraphEngine 暴露图谱生命周期操作并保持服务内聚的统一门面。
// 对齐 graph_engine.py:27
type SymphonyGraphEngine struct {
	orchestrationService OrchestrationServiceAPI
	// dynamicGraphEnabled 动态图开关（对齐 orchestration_service.config.dynamic_graph_enabled；
	// 观测层 16.10 未落地，True 分支为降级桩路径，偏差 D-16-2-b）
	dynamicGraphEnabled bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyGraphEngine 构造门面（对齐 graph_engine.py:35 __init__；
// observation service 为降级桩，GraphObservationService(graph_artifact_root) ⤴️16.10）
func NewSymphonyGraphEngine(orchestrationService OrchestrationServiceAPI, dynamicGraphEnabled bool) *SymphonyGraphEngine {
	return &SymphonyGraphEngine{
		orchestrationService: orchestrationService,
		dynamicGraphEnabled:  dynamicGraphEnabled,
	}
}

// Status 返回工件状态（对齐 graph_engine.py:39）
func (e *SymphonyGraphEngine) Status(expectedSnapshot map[string]any) (*GraphArtifactStatus, error) {
	return e.orchestrationService.Status(expectedSnapshot, false)
}

// Read 读取能力图谱（对齐 graph_engine.py:42）
func (e *SymphonyGraphEngine) Read(version string) (CapabilityGraph, error) {
	return e.orchestrationService.Read(version)
}

// AddSkills 批次新增 Skill 并重投影观测（对齐 graph_engine.py:45）
func (e *SymphonyGraphEngine) AddSkills(ctx context.Context, changedSkillIDs []string, requestID, sourceRevision string) (*models.GraphMutationResult, error) {
	result, err := e.orchestrationService.ApplySkillGraphMutation(ctx, MutationAdd, changedSkillIDs, requestID, sourceRevision)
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
	result, err := e.orchestrationService.ApplySkillGraphMutation(ctx, MutationUpdate, changedSkillIDs, requestID, sourceRevision)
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
	result, err := e.orchestrationService.ApplySkillGraphMutation(ctx, MutationDelete, changedSkillIDs, requestID, sourceRevision)
	if err != nil {
		return nil, err
	}
	if err := e.reprojectObservations(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

// Build 全量构建（对齐 graph_engine.py:93）
func (e *SymphonyGraphEngine) Build(ctx context.Context, force bool, progress, progressCallback ProgressCallback, prepareArtifact PrepareArtifactHook) (*GraphBuildResult, error) {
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
func (e *SymphonyGraphEngine) CancelBuild(ctx context.Context) (*GraphArtifactStatus, error) {
	return e.orchestrationService.CancelBuild(ctx)
}

// Plan 在线编排：动态图开启时先取观测快照喂给服务（对齐 graph_engine.py:113）
//
// 偏差 D-16-2-b：观测快照为降级桩——dynamicGraphEnabled=false 走 Python 的
// snapshot=None 路径；true 分支结构落位但观测服务未实装（⤴️16.10）
// 偏差 D-16-2-c：service.Plan 本批未实施（⤴️16.6），转发返回未实现错误
func (e *SymphonyGraphEngine) Plan(ctx context.Context, query string, candidateIDs []string, language string, progress ProgressCallback, disabledCapabilityIDs []string, graphScopeID, mergedRevision, taskClusterID, mode string, progressCallback ProgressCallback) (OrchestrationPlan, error) {
	var snapshot *GraphSnapshot
	if e.dynamicGraphEnabled {
		s, err := e.getSnapshot(graphScopeID, mergedRevision)
		if err != nil {
			if mergedRevision != "" {
				return nil, err
			}
			logger.Warn(logComponent).
				Err(err).
				Msg("Symphony observation snapshot is unavailable; planning with the current static graph.")
		} else {
			snapshot = s
		}
	}
	return e.orchestrationService.Plan(ctx, query, candidateIDs, language, progress,
		disabledCapabilityIDs, graphScopeID, mergedRevision, taskClusterID, mode, progressCallback,
		snapshot)
}

// SubmitObservation 追加一条规范执行观测供异步学习（对齐 graph_engine.py:156）
//
// 偏差 D-16-2-b：⤴️16.10 观测层落地后实装
func (e *SymphonyGraphEngine) SubmitObservation(value GraphEvolutionInput) (*ObservationReceipt, error) {
	return nil, fmt.Errorf("observation service is not implemented yet (deferred to 16.10)")
}

// GetSnapshot 返回不可变静态加观测规划快照（对齐 graph_engine.py:161）
//
// 偏差 D-16-2-b：⤴️16.10 观测层落地后实装
func (e *SymphonyGraphEngine) GetSnapshot(graphScopeID, mergedRevision string) (*GraphSnapshot, error) {
	return nil, fmt.Errorf("observation service is not implemented yet (deferred to 16.10)")
}

// FlushObservations 等待已提交观测对后续规划可见（对齐 graph_engine.py:170）
//
// 偏差 D-16-2-b：⤴️16.10 观测层落地后实装
func (e *SymphonyGraphEngine) FlushObservations(timeout float64) error {
	return fmt.Errorf("observation service is not implemented yet (deferred to 16.10)")
}

// Close 排空并停止门面持有的观测 worker（对齐 graph_engine.py:175）
//
// 偏差 D-16-2-b：⤴️16.10 观测层落地后实装
func (e *SymphonyGraphEngine) Close() error {
	return fmt.Errorf("observation service is not implemented yet (deferred to 16.10)")
}

// ──────────────────────────── 观测降级桩类型（⤴️16.10） ────────────────────────────

// GraphSnapshot 静态加观测规划快照占位（对齐 observation GraphSnapshot，16.10 实装）
type GraphSnapshot struct {
	// StaticRevision 静态图版本
	StaticRevision string
	// Overlay 观测覆盖层
	Overlay map[string]any
}

// GraphEvolutionInput 图演化输入占位（对齐 observation GraphEvolutionInput，16.10 实装）
type GraphEvolutionInput struct {
	// Payload 原始观测载荷
	Payload map[string]any
}

// ObservationReceipt 观测受理回执占位（对齐 observation ObservationReceipt，16.10 实装）
type ObservationReceipt struct {
	// Accepted 是否受理
	Accepted bool
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// getSnapshot 内部快照取数（对齐 graph_engine.py:130 asyncio.to_thread(get_snapshot)；
// 桩：16.10 前恒返回未实现）
func (e *SymphonyGraphEngine) getSnapshot(graphScopeID, mergedRevision string) (*GraphSnapshot, error) {
	return nil, fmt.Errorf("observation service is not implemented yet (deferred to 16.10)")
}

// reprojectObservations 变更/构建后观测重投影（对齐 graph_engine.py:180）
//
// dynamicGraphEnabled=false → no-op（Python False 分支）；true 分支异常仅记
// Warn、静态图保持激活（偏差 D-16-2-b：重投影本体 ⤴️16.10）
func (e *SymphonyGraphEngine) reprojectObservations(ctx context.Context) error {
	if !e.dynamicGraphEnabled {
		return nil
	}
	err := fmt.Errorf("observation service is not implemented yet (deferred to 16.10)")
	logger.Warn(logComponent).
		Err(err).
		Msg("Symphony observation reprojection failed; the published static graph remains active.")
	return nil
}
