package orchestration

// service_plan.go 在线编排计划（一比一对齐 service.py:238 plan 及其模块级助手）。

import (
	"context"
	"fmt"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"strings"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/language"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/planning"
)

// Plan 在线编排（对齐 service.py:238 plan；D-16-2-c 本批回收，签名重整见 spec §3.9）。
func (s *OrchestrationService) Plan(
	ctx context.Context,
	query string,
	candidateIDs []string,
	languageCode string,
	progress ProgressCallback,
	disabledCapabilityIDs []string,
	dynamicOverlay map[string]any,
	graphRevision string,
	graphSnapshot map[string]any,
	taskClusterID string,
	mode string,
	progressCallback ProgressCallback,
) (OrchestrationPlan, error) {
	// 对齐 service.py:540：progress/progress_callback 双参互斥
	callback := resolveProgressCallback(progress, progressCallback)
	// 对齐 service.py:254：模型必需
	if s.model == nil {
		return nil, fmt.Errorf("Symphony planning requires a model.")
	}
	// 对齐 service.py:256：plan_started
	emitPlanEvent(callback, "plan_started", map[string]any{"query": query})
	// 对齐 service.py:257：禁用能力过滤（load_graph_artifacts 错误传播）
	loaded, loadErr := artifactstore.LoadGraphArtifacts(s.graphArtifactRoot, graphRevision)
	if loadErr != nil {
		return nil, loadErr
	}
	artifacts := artifactstore.FilterDisabledGraphArtifacts(loaded, disabledCapabilityIDs)
	// 对齐 service.py:261：模式校验（config.mode 兜底）
	planningMode := mode
	if planningMode == "" {
		planningMode = s.config.Mode
	}
	if planningMode != "fast" && planningMode != "beam" {
		return nil, fmt.Errorf("Unsupported orchestration mode: %s", planningMode)
	}
	// 对齐 service.py:264：语言归一
	normalizedLanguage := language.ResolveOrchestrationLanguage(languageCode)
	// 对齐 service.py:265：候选短名单归一
	selected, _ := inputCandidateSummary(candidateIDs, artifacts.Skills)
	// 对齐 service.py:266：overlay 有效性门
	effectiveOverlay := map[string]any{}
	if s.config.DynamicGraphEnabled && dynamicOverlay != nil {
		effectiveOverlay = dynamicOverlay
	}
	// planning 工件视图转换（D-16.6a-10 import cycle 缝）
	planArtifacts := planning.NewArtifacts(artifacts.GraphDir, artifacts.Skills, artifacts.Graph)

	// 对齐 service.py:267-293：planner 分派
	plannerResult, planErr := func() (map[string]any, error) {
		if planningMode == "beam" {
			planner := planning.NewBidirectionalBeamPlanner(
				planArtifacts,
				s.model,
				s.modelResponseObserver,
				s.config.MinEdgeConfidence,
				s.config.TopK,
				s.config.MaxDepth,
				selected,
				planning.DefaultMaxConcurrentJudges,
				plannerProgressCallback(callback),
				normalizedLanguage,
				effectiveOverlay,
				taskClusterID,
			)
			return planner.Plan(ctx, query)
		}
		planner := planning.NewFastOneShotPlanner(
			planArtifacts,
			s.model,
			s.modelResponseObserver,
			s.config.MinEdgeConfidence,
			s.config.MaxDepth,
			selected,
			normalizedLanguage,
			effectiveOverlay,
			taskClusterID,
		)
		return planner.Plan(ctx, query)
	}()
	if planErr != nil {
		return nil, planErr
	}
	// 对齐 service.py:295：失败透传
	if success, exists := plannerResult["success"]; exists && success == false {
		detail := strings.TrimSpace(pyStr(plannerResult["detail"]))
		if detail == "" {
			detail = "Symphony planner failed to produce a valid plan."
		}
		return nil, fmt.Errorf("Symphony planning failed: %s", detail)
	}
	// 对齐 service.py:298：plan_id
	plannerResult["plan_id"] = uuid.NewString()
	// 对齐 service.py:299：最小 JGF 投影
	plannedGraph, projErr := BuildPlannedGraph(plannerResult, artifacts)
	if projErr != nil {
		return nil, projErr
	}
	// 对齐 service.py:300：graph_snapshot 注入
	if graphSnapshot != nil {
		snapshotCopy := map[string]any{}
		for key, value := range graphSnapshot {
			snapshotCopy[key] = value
		}
		plannedGraph["graph_snapshot"] = snapshotCopy
	}
	// 对齐 service.py:302：公开结果
	publicResult := OrchestrationPlan{"planned_graph": plannedGraph}
	// 对齐 service.py:303：plan_completed
	emitPlanEvent(callback, "plan_completed", map[string]any{"plan_id": plannerResult["plan_id"]})
	return publicResult, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// resolveProgressCallback / inputCandidateSummary 复用 service.go 既有实现（16.3 落）。

// emitPlanEvent 事件发射（对齐 service.py:604 _emit；Go 回调同步无 awaitable 形态）。
func emitPlanEvent(callback ProgressCallback, event string, details map[string]any) {
	if callback == nil {
		return
	}
	item := OrchestrationProgress{"event": event}
	for key, value := range details {
		item[key] = value
	}
	_ = callback(item)
}

// plannerProgressCallback planner 事件适配（对齐 service.py:549）。
func plannerProgressCallback(callback ProgressCallback) planning.BeamProgressCallback {
	if callback == nil {
		return nil
	}
	return func(item map[string]any) {
		event := pyStr(item["event"])
		if event == "" {
			event = "plan_progress"
		}
		details := map[string]any{}
		for key, value := range item {
			if key != "event" {
				details[key] = value
			}
		}
		emitPlanEvent(callback, event, details)
	}
}
