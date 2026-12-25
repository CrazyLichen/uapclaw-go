package orchestration

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// SymphonyGraphEngine 暴露图谱生命周期操作并保持服务内聚的统一门面。
// 对齐 graph_engine.py:27
type SymphonyGraphEngine struct {
	orchestrationService *OrchestrationService
	// dynamicGraphEnabled 动态图开关（对齐 orchestration_service.config.dynamic_graph_enabled；
	// 观测层 16.10 未落地，True 分支为降级桩路径，偏差 D-16-2-b）
	dynamicGraphEnabled bool
}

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

// ──────────────────────────── 枚举 ────────────────────────────
// ProgressCallback 进度回调（对齐 graph_engine.py:23）
type ProgressCallback func(OrchestrationProgress) any

// ──────────────────────────── 常量 ────────────────────────────
// logComponent 门面日志组件
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 导出函数 ────────────────────────────
// NewSymphonyGraphEngine 构造门面（对齐 graph_engine.py:35 __init__；
// observation service 为降级桩，GraphObservationService(graph_artifact_root) ⤴️16.10）
func NewSymphonyGraphEngine(orchestrationService *OrchestrationService, dynamicGraphEnabled bool) *SymphonyGraphEngine {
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
// D-16-2-c 已回收（16.6a 批一）：service.Plan 真身见 service_plan.go；
// 门面参数保持 graphScopeID/mergedRevision（getSnapshot 桩消费面 ⤴️16.10），
// mergedRevision 映射 Python plan 的 graph_revision，snapshot.Overlay 映射
// graph_snapshot（spec §3.9 签名重整）。
func (e *SymphonyGraphEngine) Plan(ctx context.Context, query string, candidateIDs []string, language string, progress ProgressCallback, disabledCapabilityIDs []string, graphScopeID, mergedRevision, taskClusterID, mode string, progressCallback ProgressCallback) (OrchestrationPlan, error) {
	var snapshotPayload map[string]any
	if e.dynamicGraphEnabled {
		s, err := e.getSnapshot(graphScopeID, mergedRevision)
		if err != nil {
			if mergedRevision != "" {
				return nil, err
			}
			logger.Warn(logComponent).
				Err(err).
				Msg("Symphony observation snapshot is unavailable; planning with the current static graph.")
		} else if s != nil {
			snapshotPayload = s.Overlay
		}
	}
	return e.orchestrationService.Plan(ctx, query, candidateIDs, language, progress,
		disabledCapabilityIDs, nil, mergedRevision, snapshotPayload, taskClusterID, mode, progressCallback)
}

// SubmitObservation 追加一条规范执行观测供异步学习（对齐 graph_engine.py:156）
//
// 偏差 D-16.8a-1（16.8a，回收条件 16.10）：Python 侧观测服务不存在即异常中断，
// runtime.submit_evolution 捕获后 warn 返回——Go 观测层未落（16.10），恒错将
// 永久阻断 flow 投影，故改「受理降级」：收下输入+warn+合成 receipt。
func (e *SymphonyGraphEngine) SubmitObservation(value GraphEvolutionInput) (*ObservationReceipt, error) {
	logger.Warn(logComponent).
		Str("event", "observation_submit_degraded").
		Msg("observation service deferred to 16.10; accepting degraded receipt")
	return &ObservationReceipt{Accepted: true}, nil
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
// 偏差 D-16-2-b：⤴️16.10 观测层落地后实装排空——当前无观测 worker，
// 排空零 worker 为成功（Python observation_service.close() 在真实服务上同样无错）。
func (e *SymphonyGraphEngine) Close() error {
	return nil
}
