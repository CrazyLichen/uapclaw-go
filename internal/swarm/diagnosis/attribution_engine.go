package diagnosis

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/attribution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// logComponentEngine 归因引擎日志组件常量。
const logComponentEngine = logger.ComponentAgentServer

// ──────────────────────────── 常量 ────────────────────────────

const (
	// engineLogSignalLimit 阶段日志行信号/产物文本上限（attribution_engine.py:359）
	engineLogSignalLimit = 200
	// engineLogEntryLimit 台账条目日志上限（attribution_engine.py:360）
	engineLogEntryLimit = 120
	// engineSummaryTextLimit 演进项摘要截断（attribution_engine.py:361）
	engineSummaryTextLimit = 300
	// engineSuggestionLimit 兜底建议截断（attribution_engine.py:362）
	engineSuggestionLimit = 200
	// engineRewardCardID Reward agent 卡片 id（attribution_engine.py:35）
	engineRewardCardID = "attribution-reward-agent"
	// engineTaskParseTimeoutS 任务解析超时秒数（attribution_engine.py:36）
	engineTaskParseTimeoutS = 180.0
)

// coreStageToZhou 核心 LLM 状态阶段 → 三 zhou 阶段 id（attribution_engine.py:37）。
var coreStageToZhou = map[string]string{
	"task_parse":   "task_parse",
	"keyword_diag": "diagnose",
	"attribution":  "attribute",
}

// summaryOnlyParseCodes 摘要兜底的解析错误码闭集（attribution_engine.py:86）。
var summaryOnlyParseCodes = map[string]bool{"TASK_INCOMPLETE": true, "MULTIPLE_UNRELATED_TASKS": true}

// engineTexts 阶段文案（attribution_engine.py:90，双语文案逐键对齐）。
var engineTexts = map[string]map[string]string{
	"zh": {
		"stage_task_parse": "任务解析", "stage_diagnose": "诊断分析", "stage_attribute": "归因分析",
		"empty_scope":                      "选中范围内没有完整可诊断的步骤（未完整覆盖的步骤已被剔除）",
		"task_description":                 "任务描述：{description}",
		"message_artifact":                 "消息产物 {node_id}：{text}",
		"file_artifact":                    "文件产物 {path}（{node_id} · {tool_type}）",
		"task_summary":                     "提取任务与 {artifacts} 个产物（消息 {messages} · 文件 {files}）",
		"parse_incomplete":                 "选中范围不包含完整任务，无法提取任务描述",
		"summary_generating":               "正在生成轨迹摘要",
		"parse_unrelated":                  "选中范围包含多个互不相关的任务，无法归因",
		"parse_invalid":                    "任务解析输出无法解析：{reason}",
		"model_failed":                     "任务解析模型调用失败：{reason}",
		"signal_line":                      "{signal_id} [{tier}] {source}：{text}（节点 {node_ids}）",
		"reward_total":                     "Reward 总分 {score}：{comment}",
		"reward_skipped_no_artifacts":      "Reward 已跳过：无任务产物",
		"reward_skipped_no_model":          "Reward 已跳过：未注入模型",
		"reward_failed":                    "Reward 失败：{reason}",
		"reward_no_signals":                "Reward 未产出有效信号，使用规则信号继续",
		"trajectory_summary_no_signals":    "本次没有可归因的信号，无需归因",
		"trajectory_summary_unavailable":   "未能生成轨迹摘要（模型调用失败或超时）",
		"attribute_skipped_no_signals":     "诊断分析没有产出可归因的信号，已跳过归因",
		"attribute_summary_skipped":        "已跳过归因 · 轨迹摘要已生成",
		"attribute_summary_skipped_failed": "已跳过归因 · 未能生成轨迹摘要",
		"diagnose_summary_reward":          "信号 {count} 条（Reward 模式）",
		"diagnose_summary_rule":            "信号 {count} 条（规则模式）",
		"diagnose_summary_rule_reason":     "信号 {count} 条（规则模式 · {reason}）",
		"perfect_skipped":                  "已跳过 perfect 信号：{ids}",
		"attribute_entry":                  "[{attr_id}] {text}（{start} → {end}）",
		"attribute_entry_node":             "[{attr_id}] {text}（{node_id}）",
		"attribute_invalid":                "标记无效：{signal_id}",
		"attribute_updated_prefix":         "（更新）",
		"attribute_mark":                   "标记 {category}：{signal_id}",
		"attribute_artifact":               "已提交产物改进意见（实验路径）",
		"attribute_skill":                  "已提交 Skill 改进：{key}",
		"attribute_experience":             "已提交经验判定：{outcome}",
		"attribute_summary":                "轨迹摘要已生成 · 失败原因 {causes} 条 · 演进项 {evolution} 条",
		"attribute_pending":                "未收口信号：{ids}",
		"attribute_failed_timeout":         "归因未完成：超时",
		"attribute_failed_tokens":          "归因未完成：超出 token 预算",
		"attribute_failed_error":           "归因未完成：运行出错",
		"attribute_failed_incomplete":      "归因未完成：仍有信号未收口",
		"dropped_anchors":                  "有 {count} 条归因的锚点无法在轨迹中定位，已省略",
		"llm_iter":                         "iter {iteration}",
		"llm_status_running":               "请求中",
		"llm_status_succeeded":             "成功",
		"llm_status_failed":                "失败",
	},
	"en": {
		"stage_task_parse": "Parse task", "stage_diagnose": "Diagnose", "stage_attribute": "Attribute causes",
		"empty_scope":                      "No complete steps to analyse in the selection (partially covered steps were dropped)",
		"task_description":                 "Task description: {description}",
		"message_artifact":                 "Message artifact {node_id}: {text}",
		"file_artifact":                    "File artifact {path} ({node_id} · {tool_type})",
		"task_summary":                     "Task and {artifacts} artifacts extracted ({messages} messages · {files} files)",
		"parse_incomplete":                 "The selection does not contain a complete task; no task description could be extracted",
		"summary_generating":               "Generating the trajectory summary",
		"parse_unrelated":                  "The selection contains multiple unrelated tasks; attribution is not possible",
		"parse_invalid":                    "The task parse output could not be parsed: {reason}",
		"model_failed":                     "Task parse model call failed: {reason}",
		"signal_line":                      "{signal_id} [{tier}] {source}: {text} (nodes {node_ids})",
		"reward_total":                     "Reward total score {score}: {comment}",
		"reward_skipped_no_artifacts":      "Reward skipped: no task artifacts",
		"reward_skipped_no_model":          "Reward skipped: no model injected",
		"reward_failed":                    "Reward failed: {reason}",
		"reward_no_signals":                "Reward produced no usable signals; rule signals are kept",
		"trajectory_summary_no_signals":    "No signals to attribute this run; nothing to attribute",
		"trajectory_summary_unavailable":   "Could not generate a trajectory summary (model call failed or timed out)",
		"attribute_skipped_no_signals":     "Diagnosis produced no signals to attribute; attribution was skipped",
		"attribute_summary_skipped":        "Attribution skipped · trajectory summary generated",
		"attribute_summary_skipped_failed": "Attribution skipped · trajectory summary was not generated",
		"diagnose_summary_reward":          "{count} signals (reward mode)",
		"diagnose_summary_rule":            "{count} signals (rule mode)",
		"diagnose_summary_rule_reason":     "{count} signals (rule mode · {reason})",
		"perfect_skipped":                  "Perfect signals skipped: {ids}",
		"attribute_entry":                  "[{attr_id}] {text} ({start} → {end})",
		"attribute_entry_node":             "[{attr_id}] {text} ({node_id})",
		"attribute_invalid":                "Marked invalid: {signal_id}",
		"attribute_updated_prefix":         "(updated) ",
		"attribute_mark":                   "Marked {category}: {signal_id}",
		"attribute_artifact":               "Artifact improvement submitted (experimental path)",
		"attribute_skill":                  "Skill improvement submitted: {key}",
		"attribute_experience":             "Experience verdict submitted: {outcome}",
		"attribute_summary":                "Summary ready · {causes} failure causes · {evolution} evolution items",
		"attribute_pending":                "Signals not closed: {ids}",
		"attribute_failed_timeout":         "Attribution did not finish: timed out",
		"attribute_failed_tokens":          "Attribution did not finish: token budget exceeded",
		"attribute_failed_error":           "Attribution did not finish: run failed",
		"attribute_failed_incomplete":      "Attribution did not finish: signals remain open",
		"dropped_anchors":                  "{count} attribution entries cannot be anchored in the trajectory and were omitted",
		"llm_iter":                         "iter {iteration}",
		"llm_status_running":               "running",
		"llm_status_succeeded":             "succeeded",
		"llm_status_failed":                "failed",
	},
}

// ──────────────────────────── 结构体 ────────────────────────────

// engineQueue 单队列顺序 emit 载体（attribution_engine.py:736 queue +
// _drain；asyncio 单 writer task → Go 单消费 goroutine，偏差 D-22.10-2）。
type engineQueue struct {
	events chan *EngineEvent
	done   chan struct{}
	emit   EmitFn
	wg     sync.WaitGroup
}

// newEngineQueue 构造并启动单消费排空 goroutine。
func newEngineQueue(emit EmitFn) *engineQueue {
	queue := &engineQueue{events: make(chan *EngineEvent, 256), done: make(chan struct{}), emit: emit}
	queue.wg.Add(1)
	go func() {
		defer queue.wg.Done()
		for event := range queue.events {
			_ = queue.emit(context.Background(), *event)
		}
		close(queue.done)
	}()
	return queue
}

// push 投递事件（put_nowait 等价）。
func (q *engineQueue) push(event *EngineEvent) { q.events <- event }

// close 关闭队列并等待排空（put None + await drainer 等价）。
func (q *engineQueue) close() {
	close(q.events)
	<-q.done
}

// queueStatusSink 核心状态事件渲染为阶段日志行入队（attribution_engine.py:326）。
type queueStatusSink struct {
	queue         *engineQueue
	text          map[string]string
	stageRedirect map[string]string
}

// redirectStage 把 source 阶段的后续状态行改投 target（attribution_engine.py:338）。
func (s *queueStatusSink) redirectStage(source, target string) { s.stageRedirect[source] = target }

// clearStageRedirect 停止改投（attribution_engine.py:342）。
func (s *queueStatusSink) clearStageRedirect(source string) { delete(s.stageRedirect, source) }

// Report 渲染一条核心 LLM 状态行（attribution_engine.py:346）。
func (s *queueStatusSink) Report(event *attribution.LlmRequestEvent) {
	rawStage := event.Stage
	stageID := s.stageRedirect[rawStage]
	if stageID == "" {
		stageID = coreStageToZhou[rawStage]
	}
	if stageID == "" {
		return
	}
	defer func() {
		if _ = recover(); true {
			logger.Debug(logComponentEngine).Msg("llm status line dropped")
		}
	}()
	s.queue.push(&EngineEvent{StageID: stageID, Kind: EngineEventOutputDelta, TextDelta: strPtrEngine(renderLLMLine(event, s.text))})
}

// renderLLMLine 渲染一行核心 LLM 请求事件（attribution_engine.py:253）：
// 恒以 "<request_id> · " 领起（前端 splitStageOutput 折叠）。
func renderLLMLine(event *attribution.LlmRequestEvent, text map[string]string) string {
	parts := []string{firstNonEmptyEngine(event.RequestID, "llm"), event.Stage}
	if event.Iteration != nil {
		parts = append(parts, fmt.Sprintf("iter %d", *event.Iteration))
	}
	statusText := text["llm_status_"+event.Status]
	if statusText == "" {
		statusText = event.Status
	}
	parts = append(parts, statusText)
	if event.Model != nil {
		parts = append(parts, *event.Model)
	}
	if event.ResponsePreview != nil {
		parts = append(parts, *event.ResponsePreview)
	}
	if event.Error != nil {
		parts = append(parts, *event.Error)
	}
	return strings.Join(parts, " · ")
}

// streamingRuntime 带流式上报的运行时（attribution_engine.py:608
// _StreamingRuntime）：record_* 写台账、记日志行并整表推送。
type streamingRuntime struct {
	*attribution.NodeBackedRuntime
	queue         *engineQueue
	text          map[string]string
	nodes         map[string][]*attribution.TrajectoryNode
	signals       []*attribution.DiagnosticSignal
	rewardPayload map[string]any
}

// log 阶段日志行。
func (r *streamingRuntime) log(line string) {
	r.queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventOutputDelta, TextDelta: &line})
}

// pushTables 整表推送 reward 失败原因与演进项（attribution_engine.py:644）。
func (r *streamingRuntime) pushTables() {
	defer func() {
		if _ = recover(); true {
			logger.Debug(logComponentEngine).Msg("attribution table update dropped")
		}
	}()
	causes, _ := translateRewardFailureCauses(r.NodeBackedRuntime, r.signals, r.rewardPayload, r.nodes)
	if r.rewardPayload != nil {
		r.queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventRewardFailureCauses, RewardFailureCauses: causes})
	}
	judges, _ := translateEvolutionJudge(r.NodeBackedRuntime, r.signals, r.nodes)
	r.queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventEvolutionJudge, EvolutionJudge: judges})
}

// RecordRewardFailure 记录并推送（attribution_engine.py:655）。
func (r *streamingRuntime) RecordRewardFailure(signalID string, entries []map[string]any) string {
	return r.recordCause(r.RewardAttributions(), signalID, entries)
}

// RecordSkillCause 记录并推送（attribution_engine.py:658）。
func (r *streamingRuntime) RecordSkillCause(signalID string, entries []map[string]any) string {
	return r.recordCause(r.SkillAttributions(), signalID, entries)
}

// RecordExperienceCause 记录并推送（attribution_engine.py:661）。
func (r *streamingRuntime) RecordExperienceCause(signalID string, entries []map[string]any) string {
	return r.recordCause(r.ExperienceAttributions(), signalID, entries)
}

// recordCause 共用：写台账 + 逐条日志 + 整表推送。
func (r *streamingRuntime) recordCause(bucket map[string][]map[string]any, signalID string, entries []map[string]any) string {
	status := attributionRecordBucket(bucket, signalID, entries)
	prefix := r.updatedPrefix(status)
	for _, entry := range bucket[signalID] {
		r.log(prefix + attributionEntryLine(entry, r.text))
	}
	r.pushTables()
	return status
}

// updatedPrefix 更新前缀（attribution_engine.py:640）。
func (r *streamingRuntime) updatedPrefix(status string) string {
	if status == "updated" {
		return r.text["attribute_updated_prefix"]
	}
	return ""
}

// MarkSignalTopic 标记并推送（attribution_engine.py:664）。
func (r *streamingRuntime) MarkSignalTopic(signalID, category string, skillKey, relation *string) string {
	status := r.NodeBackedRuntime.MarkSignalTopic(signalID, category, skillKey, relation)
	r.log(fmt.Sprintf("标记 %s：%s", category, signalID))
	r.pushTables()
	return status
}

// MarkSignalInvalid 标记无效（attribution_engine.py:671）。
func (r *streamingRuntime) MarkSignalInvalid(signalID string) string {
	status := r.NodeBackedRuntime.MarkSignalInvalid(signalID)
	r.log(fmt.Sprintf("标记无效：%s", signalID))
	return status
}

// RecordArtifactImprovement 产物建议（attribution_engine.py:676）。
func (r *streamingRuntime) RecordArtifactImprovement(md string) string {
	status := r.NodeBackedRuntime.RecordArtifactImprovement(md)
	r.log(r.updatedPrefix(status) + r.text["attribute_artifact"])
	return status
}

// RecordSkillEvolution 技能提案（attribution_engine.py:681）。
func (r *streamingRuntime) RecordSkillEvolution(key, md string, confidence float64) string {
	status := r.NodeBackedRuntime.RecordSkillEvolution(key, md, confidence)
	r.log(r.updatedPrefix(status) + fmt.Sprintf("已提交 Skill 改进：%s", key))
	r.pushTables()
	return status
}

// RecordExperienceEvolution 经验判定（attribution_engine.py:686）。
func (r *streamingRuntime) RecordExperienceEvolution(outcome string, suggestions []string) string {
	status := r.NodeBackedRuntime.RecordExperienceEvolution(outcome, suggestions)
	r.log(r.updatedPrefix(status) + fmt.Sprintf("已提交经验判定：%s", outcome))
	r.pushTables()
	return status
}

// RecordTrajectorySummary 总结（attribution_engine.py:691）。
func (r *streamingRuntime) RecordTrajectorySummary(summary string) string {
	status := r.NodeBackedRuntime.RecordTrajectorySummary(summary)
	r.log(r.updatedPrefix(status) + clip(summary, engineLogEntryLimit))
	return status
}

// AttributionCoreEngine 跑 agent-core 三阶段归因管线的诊断引擎
// （attribution_engine.py:738）。
type AttributionCoreEngine struct {
	// TaskParseModel 任务解析伪 agent 的模型面工厂
	TaskParseModel func(model *ResolvedDiagnosisModel) (attribution.TaskParseLLM, error)
	// WorkspaceResolver 会话 Reward 工作区解析
	WorkspaceResolver func(sessionID string) string
	// RunnerFactory 归因/摘要 agent runner 工厂（D-22.10-9 接线点）
	RunnerFactory func(inputs *EngineInputs, prompt string, tools []*attribution.AttributionTool, summaryOnly bool) (attribution.AttributionAgentRunner, error)
	// RewardEngine Reward 引擎（nil：Reward 跳过；22.10a 真身接线）
	RewardEngine attribution.RewardEngine
	// RewardAgentFactory ATTRIBUTION_REWARD=agent 路径的 reward deep agent 装配缝
	// （nil：记 skipped no agent runner injected）
	RewardAgentFactory attribution.RewardAgentRunnerFactory
}

// NewAttributionCoreEngine 构造（attribution_engine.py:752）。
func NewAttributionCoreEngine(
	taskParseModel func(*ResolvedDiagnosisModel) (attribution.TaskParseLLM, error),
	workspaceResolver func(string) string,
	runnerFactory func(*EngineInputs, string, []*attribution.AttributionTool, bool) (attribution.AttributionAgentRunner, error),
	rewardEngine attribution.RewardEngine,
	rewardAgentFactory attribution.RewardAgentRunnerFactory,
) *AttributionCoreEngine {
	return &AttributionCoreEngine{
		TaskParseModel: taskParseModel, WorkspaceResolver: workspaceResolver, RunnerFactory: runnerFactory,
		RewardEngine: rewardEngine, RewardAgentFactory: rewardAgentFactory,
	}
}

// Run 跑三阶段并返回结构化结果（attribution_engine.py:760）。
// EMPTY_SCOPE 以 EngineError 抛出；TASK_INCOMPLETE/MULTIPLE_UNRELATED_TASKS
// 仍返回轨迹摘要不判失败；无信号运行正常收口（attribute 跳过）。
func (e *AttributionCoreEngine) Run(ctx context.Context, inputs EngineInputs, emit EmitFn) (EngineResult, error) {
	text := engineTexts[inputs.Locale]
	if text == nil {
		text = engineTexts["zh"]
	}
	queue := newEngineQueue(emit)
	result, runErr := e.runStages(ctx, &inputs, text, queue)
	queue.close()
	if runErr != nil {
		return EngineResult{}, runErr
	}
	return result, nil
}

// runStages 三阶段主流程（attribution_engine.py:785 _run）。
func (e *AttributionCoreEngine) runStages(ctx context.Context, inputs *EngineInputs, text map[string]string, queue *engineQueue) (EngineResult, error) {
	modelName := ""
	if inputs.Model.Info.DisplayName != nil {
		modelName = *inputs.Model.Info.DisplayName
	}
	if modelName == "" {
		modelName = inputs.Model.Info.ID
	}
	sink := &queueStatusSink{queue: queue, text: text, stageRedirect: map[string]string{}}
	workspace := ""
	if e.WorkspaceResolver != nil {
		workspace = e.WorkspaceResolver(inputs.SessionID)
	}
	sliced := e.prepareNodes(inputs)
	if !anySliced(sliced) {
		return EngineResult{}, &EngineError{Code: EngineCodeEmptyScope, Message: text["empty_scope"]}
	}
	taskParseLLM, err := e.TaskParseModel(inputs.Model)
	if err != nil {
		return EngineResult{}, &EngineError{Code: "MODEL_UNAVAILABLE", Message: engineTextFormat(text["model_failed"], err.Error())}
	}
	// 阶段一
	parsed, taskErr := e.stageTaskParse(ctx, inputs, text, queue, sink, modelName, sliced, workspace, taskParseLLM)
	if taskErr != nil {
		// 摘要兜底（attribution_engine.py:833）：stage 已把 TaskParseError 转
		// EngineError，此处按引擎码判定（TASK_INCOMPLETE/MULTIPLE_UNRELATED_TASKS
		// → 摘要专用运行，TASK_INCOMPLETE 记为引擎错误上抛）。
		if engineErr, ok := taskErr.(*EngineError); ok && summaryOnlyParseCodes[engineErr.Code] {
			queue.push(&EngineEvent{StageID: "task_parse", Kind: EngineEventStageFinished, Status: strPtrEngine("completed"), Summary: strPtrEngine(engineErr.Message)})
			sink.redirectStage("attribution", "task_parse")
			summary := e.summaryOnly(ctx, inputs, text, queue, modelName, sliced, taskHintFromRequests(sliced))
			sink.clearStageRedirect("attribution")
			return EngineResult{TrajectorySummary: summary}, nil
		}
		return EngineResult{}, taskErr
	}
	// 阶段二
	diagnosis := e.stageDiagnose(ctx, inputs, text, queue, modelName, sliced, workspace, sink, parsed)
	// 阶段三
	if len(diagnosis.Signals) > 0 {
		return e.stageAttribute(ctx, inputs, text, queue, modelName, sliced, sink, parsed, diagnosis), nil
	}
	return e.resultWithoutSignals(ctx, inputs, text, queue, modelName, sliced, parsed, diagnosis), nil
}

// stageTaskParse 阶段一编排（attribution_engine.py:898）。
func (e *AttributionCoreEngine) stageTaskParse(ctx context.Context, inputs *EngineInputs, text map[string]string, queue *engineQueue, sink *queueStatusSink, modelName string, sliced map[string][]*attribution.TrajectoryNode, workspace string, taskParseLLM attribution.TaskParseLLM) (*attribution.TaskParseResult, error) {
	queue.push(&EngineEvent{StageID: "task_parse", Kind: EngineEventStageStarted, Title: strPtrEngine(text["stage_task_parse"])})
	parsed, err := attribution.RunTaskParse(
		sliced, nil, nil, inputs.Locale, taskParseLLM, strPtrOrNil(workspace), func(language string) (string, error) {
			return attribution.LoadTaskParsePrompt(language, attribution.LoadPromptFile)
		},
		nil, 2, sink, modelName, nil,
	)
	if err != nil {
		if parseErr, ok := err.(*attribution.TaskParseError); ok {
			switch parseErr.ErrorType {
			case "multiple_unrelated_tasks":
				return nil, &EngineError{Code: "MULTIPLE_UNRELATED_TASKS", Message: text["parse_unrelated"]}
			case "invalid_response":
				return nil, &EngineError{Code: "MODEL_OUTPUT_INVALID", Message: engineTextFormat(text["parse_invalid"], parseErr.Message)}
			default:
				return nil, &EngineError{Code: "TASK_INCOMPLETE", Message: text["parse_incomplete"]}
			}
		}
		return nil, &EngineError{Code: "MODEL_CALL_FAILED", Message: engineTextFormat(text["model_failed"], truncateRun(err.Error(), 200))}
	}
	queue.push(&EngineEvent{StageID: "task_parse", Kind: EngineEventOutputDelta, TextDelta: strPtrEngine(fmt.Sprintf(text["task_description"], parsed.TaskDescription))})
	candidates := map[string][2]string{}
	for _, candidate := range parsed.FileCandidates {
		candidates[candidate[0]] = [2]string{candidate[1], candidate[2]}
	}
	for _, artifact := range parsed.MessageArtifacts {
		line := fmt.Sprintf(text["message_artifact"], artifact[0], clip(artifact[1], engineLogSignalLimit))
		queue.push(&EngineEvent{StageID: "task_parse", Kind: EngineEventOutputDelta, TextDelta: &line})
	}
	for _, path := range parsed.FileArtifacts {
		entryPair := candidates[path]
		nodeID, toolType := entryPair[0], entryPair[1]
		line := fmt.Sprintf(text["file_artifact"], path, firstNonEmptyEngine(nodeID, "-"), firstNonEmptyEngine(toolType, "-"))
		queue.push(&EngineEvent{StageID: "task_parse", Kind: EngineEventOutputDelta, TextDelta: &line})
	}
	summary := fmt.Sprintf(text["task_summary"], len(parsed.MessageArtifacts)+len(parsed.FileArtifacts), len(parsed.MessageArtifacts), len(parsed.FileArtifacts))
	queue.push(&EngineEvent{StageID: "task_parse", Kind: EngineEventStageFinished, Status: strPtrEngine("completed"), Summary: &summary})
	return parsed, nil
}

// diagnosisModelRoute 诊断模型 → attribution.RewardModelRoute 适配
// （reward_adapter.py:113 route_from_model 的载体；模型组取首个启用路由，
// 偏差 D-22.10-16）。
func diagnosisModelRoute(model *ResolvedDiagnosisModel) attribution.RewardModelRoute {
	return &resolvedModelRoute{resolved: model.ResolvedSelection()}
}

// resolvedModelRoute 把诊断解析出的模型路由适配为归因奖励模型路由（携带已解析的模型选择）。
type resolvedModelRoute struct{ resolved common.ResolvedSelection }

// Build 编译为模型客户端（RewardModelBuilder 兼用面）。
func (r *resolvedModelRoute) Build() (*llm.Model, error) {
	return buildModelFromSelection(r.resolved)
}

// RewardRoute 提取 route 字段（reward_adapter.py:122-140）。
func (r *resolvedModelRoute) RewardRoute() (string, string, string, string, map[string]any, *bool, error) {
	single := func(model common.ResolvedModel) (string, string, string, string, map[string]any, *bool, error) {
		var vision *bool
		if declared, ok := model.ClientOptions["supports_vision"].(bool); ok {
			vision = &declared
		}
		return model.ModelName, model.APIBase, model.APIKey, model.Provider, model.RequestDefaults, vision, nil
	}
	switch typed := r.resolved.(type) {
	case common.ResolvedModel:
		return single(typed)
	case *common.ResolvedModel:
		return single(*typed)
	case common.ResolvedModelGroup:
		for _, route := range typed.Routes {
			if route.Enabled {
				return single(route.Model)
			}
		}
	case *common.ResolvedModelGroup:
		for _, route := range typed.Routes {
			if route.Enabled {
				return single(route.Model)
			}
		}
	}
	return "", "", "", "", nil, nil, fmt.Errorf("the diagnosis model has no model name or endpoint; set REWARD_CONFIG to a config file")
}

// stageDiagnose 阶段二编排（attribution_engine.py:947）。
func (e *AttributionCoreEngine) stageDiagnose(ctx context.Context, inputs *EngineInputs, text map[string]string, queue *engineQueue, modelName string, sliced map[string][]*attribution.TrajectoryNode, workspace string, sink *queueStatusSink, parsed *attribution.TaskParseResult) *attribution.DiagnosisResult {
	queue.push(&EngineEvent{StageID: "diagnose", Kind: EngineEventStageStarted, Title: strPtrEngine(text["stage_diagnose"])})
	diagnosis, _ := attribution.RunDiagnosis(
		fmt.Sprintf("diag-%d", timeNowUnixNano()), inputs.Locale, sliced, nil,
		derefString(inputs.UserNote), parsed, strPtrOrNil(workspace),
		attribution.KeywordModeRule, nil, 0.8, 8, e.RewardEngine, diagnosisModelRoute(inputs.Model), e.RewardAgentFactory,
	)
	for _, signal := range diagnosis.Signals {
		line := fmt.Sprintf(text["signal_line"], signal.SignalID, signal.Tier, string(signal.Source), clip(signal.Text, engineLogSignalLimit), firstNonEmptyEngine(strings.Join(signal.NodeIDs, ", "), "-"))
		queue.push(&EngineEvent{StageID: "diagnose", Kind: EngineEventOutputDelta, TextDelta: &line})
	}
	reward, _ := diagnosis.RunMeta["reward"].(map[string]any)
	var rewardNote *string
	if diagnosis.RewardOverall != nil {
		line := fmt.Sprintf(text["reward_total"], diagnosis.RewardOverall.TotalScore, diagnosis.RewardOverall.Comment)
		queue.push(&EngineEvent{StageID: "diagnose", Kind: EngineEventOutputDelta, TextDelta: &line})
	} else {
		if reward["skipped"] == "no artifacts" {
			rewardNote = strPtrEngine(text["reward_skipped_no_artifacts"])
		} else if reward["skipped"] == "no model injected" {
			rewardNote = strPtrEngine(text["reward_skipped_no_model"])
		} else if reward["failed"] != nil {
			reason := firstNonEmptyEngine(stringOfAny(reward["error"]), stringOfAny(reward["failed"]))
			rewardNote = strPtrEngine(fmt.Sprintf(text["reward_failed"], reason))
		} else if len(diagnosis.Signals) > 0 {
			rewardNote = strPtrEngine(text["reward_no_signals"])
		}
		if rewardNote != nil {
			queue.push(&EngineEvent{StageID: "diagnose", Kind: EngineEventOutputDelta, TextDelta: rewardNote})
		}
	}
	var summary string
	if diagnosis.SignalMode == attribution.SignalModeReward {
		summary = fmt.Sprintf(text["diagnose_summary_reward"], len(diagnosis.Signals))
	} else if rewardNote != nil {
		summary = fmt.Sprintf(text["diagnose_summary_rule_reason"], len(diagnosis.Signals), clip(*rewardNote, engineLogEntryLimit))
	} else {
		summary = fmt.Sprintf(text["diagnose_summary_rule"], len(diagnosis.Signals))
	}
	if diagnosis.RewardPayload != nil {
		queue.push(&EngineEvent{StageID: "diagnose", Kind: EngineEventReward, Reward: diagnosis.RewardPayload})
	}
	queue.push(&EngineEvent{StageID: "diagnose", Kind: EngineEventStageFinished, Status: strPtrEngine("completed"), Summary: &summary})
	return diagnosis
}

// resultWithoutSignals 无信号跳过归因仍写总结（attribution_engine.py:1006）。
func (e *AttributionCoreEngine) resultWithoutSignals(ctx context.Context, inputs *EngineInputs, text map[string]string, queue *engineQueue, modelName string, sliced map[string][]*attribution.TrajectoryNode, parsed *attribution.TaskParseResult, diagnosis *attribution.DiagnosisResult) EngineResult {
	queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventStageStarted, Title: strPtrEngine(text["stage_attribute"])})
	queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventOutputDelta, TextDelta: strPtrEngine(text["summary_generating"])})
	summary := e.summaryOnly(ctx, inputs, text, queue, modelName, sliced, parsed.TaskDescription)
	headline := text["attribute_summary_skipped"]
	if summary == text["trajectory_summary_unavailable"] {
		headline = text["attribute_summary_skipped_failed"]
	}
	queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventStageFinished, Status: strPtrEngine("skipped"), Summary: &headline, SkipReason: strPtrEngine(text["attribute_skipped_no_signals"])})
	return EngineResult{TrajectorySummary: summary, Reward: diagnosis.RewardPayload}
}

// stageAttribute 阶段三编排（attribution_engine.py:1026）。
func (e *AttributionCoreEngine) stageAttribute(ctx context.Context, inputs *EngineInputs, text map[string]string, queue *engineQueue, modelName string, sliced map[string][]*attribution.TrajectoryNode, sink *queueStatusSink, parsed *attribution.TaskParseResult, diagnosis *attribution.DiagnosisResult) EngineResult {
	if os.Getenv("UAPCLAW_REWARD_DEBUG") != "" {
		_ = os.WriteFile("/tmp/reward_stage_trace.json",
			[]byte(fmt.Sprintf("%s stage attribute entered signals=%d", time.Now().Format("15:04:05"), len(diagnosis.Signals))), 0o644)
	}
	queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventStageStarted, Title: strPtrEngine(text["stage_attribute"])})
	language := inputs.Locale
	if !anyNonPerfect(diagnosis.Signals) {
		var skipped []string
		for _, signal := range diagnosis.Signals {
			if signal.Tier == attribution.TierPerfect {
				skipped = append(skipped, signal.SignalID)
			}
		}
		if len(skipped) > 0 {
			line := fmt.Sprintf(text["perfect_skipped"], strings.Join(skipped, ", "))
			queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventOutputDelta, TextDelta: &line})
		}
		summary := e.summaryOnly(ctx, inputs, text, queue, modelName, sliced, parsed.TaskDescription)
		attributeSummary := fmt.Sprintf(text["attribute_summary"], 0, 0)
		queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventStageFinished, Status: strPtrEngine("completed"), Summary: &attributeSummary})
		return EngineResult{TrajectorySummary: summary, Reward: diagnosis.RewardPayload}
	}
	streaming := &streamingRuntime{
		NodeBackedRuntime: attribution.NewNodeBackedRuntime(sliced, language),
		queue:             queue, text: text, nodes: sliced,
		signals: diagnosis.Signals, rewardPayload: diagnosis.RewardPayload,
	}
	outcome := attribution.RunAttribution(
		ctx, nil, sliced, diagnosis.Signals, parsed.TaskDescription, diagnosis.RewardOverall,
		language, inputs.ModeProfile == ModeProfileTeam, inputs.SkillEvolution, inputs.TtseAdvice,
		streaming, modelName,
		func(prompt string, tools []*attribution.AttributionTool) (attribution.AttributionAgentRunner, error) {
			return e.RunnerFactory(inputs, prompt, tools, false)
		},
	)
	if len(outcome.SkippedSignalIDs) > 0 {
		line := fmt.Sprintf(text["perfect_skipped"], strings.Join(outcome.SkippedSignalIDs, ", "))
		queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventOutputDelta, TextDelta: &line})
	}
	if len(outcome.PendingSignalIDs) > 0 {
		line := fmt.Sprintf(text["attribute_pending"], strings.Join(outcome.PendingSignalIDs, ", "))
		queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventOutputDelta, TextDelta: &line})
	}
	causes, droppedCauses := translateRewardFailureCauses(streaming.NodeBackedRuntime, diagnosis.Signals, diagnosis.RewardPayload, sliced)
	judges, droppedJudges := translateEvolutionJudge(streaming.NodeBackedRuntime, diagnosis.Signals, sliced)
	if droppedCauses+droppedJudges > 0 {
		line := fmt.Sprintf(text["dropped_anchors"], droppedCauses+droppedJudges)
		queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventOutputDelta, TextDelta: &line})
	}
	result := EngineResult{
		TrajectorySummary:   firstNonEmptyEngine(derefString(outcome.TrajectorySummary), text["trajectory_summary_no_signals"]),
		RewardFailureCauses: causes,
		EvolutionJudge:      judges,
		Reward:              diagnosis.RewardPayload,
	}
	if streaming.ArtifactImprovement() != nil {
		result.ArtifactImprovement = streaming.ArtifactImprovement()
	}
	status := "completed"
	if outcome.Status == attribution.OutcomeFailed {
		key := "attribute_failed_error"
		if outcome.FailureKind != nil {
			key = "attribute_failed_" + *outcome.FailureKind
		}
		message := text[key]
		if message == "" {
			message = text["attribute_failed_error"]
		}
		if outcome.ErrorDetail != nil {
			message = message + "：" + *outcome.ErrorDetail
		}
		result.Error = &DiagnosisError{Code: "ATTRIBUTION_INCOMPLETE", Message: message}
		queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventOutputDelta, TextDelta: &message})
		status = "failed"
	}
	summary := fmt.Sprintf(text["attribute_summary"], len(causes), len(judges))
	queue.push(&EngineEvent{StageID: "attribute", Kind: EngineEventStageFinished, Status: strPtrEngine(status), Summary: &summary})
	return result
}

// summaryOnly 正常归因无法运行时的叙事摘要（attribution_engine.py:879）。
func (e *AttributionCoreEngine) summaryOnly(ctx context.Context, inputs *EngineInputs, text map[string]string, queue *engineQueue, modelName string, sliced map[string][]*attribution.TrajectoryNode, taskHint string) string {
	// 摘要 agent 只带 submit_trajectory_summary（run.py:803-830 摘要专用运行）。
	summaryRuntime := attribution.NewNodeBackedRuntime(sliced, inputs.Locale)
	var summaryTools []*attribution.AttributionTool
	for _, attributionTool := range attribution.BuildAttributionTools(summaryRuntime, nil) {
		if attributionTool.ToolName == "submit_trajectory_summary" {
			summaryTools = append(summaryTools, attributionTool)
		}
	}
	outcome := attribution.RunTrajectorySummary(ctx, sliced, inputs.Locale, summaryRuntime, modelName, taskHint,
		func(prompt string) (attribution.AttributionAgentRunner, error) {
			return e.RunnerFactory(inputs, prompt, summaryTools, true)
		})
	summary := ""
	if outcome.TrajectorySummary != nil {
		summary = strings.TrimSpace(*outcome.TrajectorySummary)
	}
	if summary == "" {
		return text["trajectory_summary_unavailable"]
	}
	return summary
}

// prepareNodes 转换/编号/切片快照节点（attribution_engine.py:235）。
func (e *AttributionCoreEngine) prepareNodes(inputs *EngineInputs) map[string][]*attribution.TrajectoryNode {
	snapshot := coreSnapshot(inputs.Snapshot, inputs.SessionID)
	nodes, _ := attribution.BuildNodesFromSnapshot(snapshot)
	assigned, _ := attribution.AssignNodeIDs(nodes, nil)
	ranges := make([]attribution.NodeRange, 0, len(inputs.Ranges))
	for _, item := range inputs.Ranges {
		ranges = append(ranges, attribution.NodeRange{SubjectID: item.SubjectID, StartTs: item.StartNano, EndTs: item.EndNano})
	}
	sliced := attribution.SliceNodesByRange(assigned, ranges)
	// 成因与经验判定高亮这些节点的 span：assistant 消息必须指向写下它的
	// 模型调用，而非更晚的上下文提交。
	anchoredNodes := AnchorAssistantNodes(sliced.Nodes, snapshot)
	return anchoredNodes
}

// taskHintFromRequests 任务解析不可用时的用户原话线索（attribution_engine.py:870）。
func taskHintFromRequests(sliced map[string][]*attribution.TrajectoryNode) string {
	var parts []string
	for _, node := range attribution.UserRequestNodes(sliced, nil) {
		if node.Content != nil {
			if content := strings.TrimSpace(*node.Content); content != "" {
				parts = append(parts, content)
			}
		}
	}
	return truncateRunEngine(strings.Join(parts, " / "), 2000)
}

// ──────────────────────────── 翻译层（attribution_engine.py:372-605） ────────────────────────────

// clip 折叠空白并截断（attribution_engine.py:363）。
func clip(value string, limit int) string {
	folded := strings.Join(strings.Fields(value), " ")
	runes := []rune(folded)
	if len(runes) <= limit {
		return folded
	}
	return strings.TrimRight(string(runes[:limit]), "") + "…"
}

// suggestionFromComment 无 agent 建议时的兜底：前两句、≤200 字符
// （attribution_engine.py:374）。
func suggestionFromComment(comment string) []string {
	folded := strings.Join(strings.Fields(derefString(&comment)), " ")
	if folded == "" {
		return nil
	}
	sentences := regexp.MustCompile(`[^。！？.!?]+[。！？.!?]?`).FindAllString(folded, -1)
	picked := ""
	if len(sentences) > 2 {
		picked = strings.Join(sentences[:2], "")
	} else {
		picked = strings.Join(sentences, "")
	}
	picked = strings.TrimSpace(picked)
	if picked == "" {
		picked = folded
	}
	return []string{truncateRunEngine(picked, engineSuggestionLimit)}
}

// attributionEntryLine 一条归因条目的阶段日志行（attribution_engine.py:385）。
func attributionEntryLine(entry map[string]any, text map[string]string) string {
	start := stringOfAny(entry["start_node_id"])
	end := stringOfAny(entry["end_node_id"])
	entryText := clip(stringOfAny(entry["text_md"]), engineLogEntryLimit)
	attrID := firstNonEmptyEngine(stringOfAny(entry["attr_id"]), "-")
	if end != "" && end != start {
		return fmt.Sprintf(text["attribute_entry"], attrID, entryText, start, end)
	}
	return fmt.Sprintf(text["attribute_entry_node"], attrID, entryText, start)
}

// nodeIndexOf 按节点 id 建索引（attribution_engine.py:398）。
func nodeIndexOf(nodes map[string][]*attribution.TrajectoryNode) map[string]*attribution.TrajectoryNode {
	index := map[string]*attribution.TrajectoryNode{}
	for _, subjectNodes := range nodes {
		for _, node := range subjectNodes {
			index[node.NodeID] = node
		}
	}
	return index
}

// signalRefOf 核心信号投影到持久化信号引用（attribution_engine.py:407）。
func signalRefOf(signal *attribution.DiagnosticSignal) SignalRef {
	category := anyToAny(signal.Metadata["category"])
	ref := SignalRef{
		ID: signal.SignalID, Source: string(signal.Source), Tier: signal.Tier,
		NodeIDs: append([]string(nil), signal.NodeIDs...), Text: signal.Text,
	}
	if text, ok := category.(string); ok && text != "" {
		ref.Category = &text
	}
	if signal.Score != nil {
		ref.Score = signal.Score
	}
	return ref
}

// entryRefsOf 一条归因条目锚定的步引用（attribution_engine.py:419）。
func entryRefsOf(entry map[string]any, index map[string]*attribution.TrajectoryNode) []StepRef {
	var refs []StepRef
	for _, key := range []string{"start_node_id", "end_node_id"} {
		nodeID := stringOfAny(entry[key])
		if nodeID == "" {
			continue
		}
		node := index[nodeID]
		if node == nil || node.TraceID == nil || node.SpanID == nil {
			continue
		}
		nodeValue := nodeID
		refs = append(refs, StepRef{
			TraceID: *node.TraceID, SpanID: *node.SpanID,
			SubjectID: node.SubagentKey, NodeID: &nodeValue,
		})
	}
	return refs
}

// mergeRefsOf 拼接引用组并按 trace:span 去重（attribution_engine.py:437）。
func mergeRefsOf(groups [][]StepRef) []StepRef {
	var merged []StepRef
	seen := map[string]bool{}
	for _, group := range groups {
		for _, ref := range group {
			key := ref.TraceID + ":" + ref.SpanID
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, ref)
		}
	}
	return merged
}

// relatedSignalOf 单信号明细（attribution_engine.py:449）。
func relatedSignalOf(signal *attribution.DiagnosticSignal, entries []map[string]any, index map[string]*attribution.TrajectoryNode) RelatedSignalAttribution {
	category := anyToAny(signal.Metadata["category"])
	related := RelatedSignalAttribution{
		SignalID: signal.SignalID, Source: string(signal.Source), Tier: signal.Tier,
		NodeIDs: append([]string(nil), signal.NodeIDs...),
	}
	if text, ok := category.(string); ok && text != "" {
		related.Category = &text
	}
	if signal.Score != nil {
		related.Score = signal.Score
	}
	for _, entry := range entries {
		related.Entries = append(related.Entries, map[string]any{
			"text_md": stringOfAny(entry["text_md"]),
			"refs":    stepRefsToDict(entryRefsOf(entry, index)),
		})
	}
	return related
}

// stepRefsToDict 步引用序列化。
func stepRefsToDict(refs []StepRef) []map[string]any {
	result := make([]map[string]any, 0, len(refs))
	for _, ref := range refs {
		result = append(result, map[string]any{
			"trace_id": ref.TraceID, "span_id": ref.SpanID,
			"subject_id": ref.SubjectID, "node_id": ref.NodeID,
		})
	}
	return result
}

// translateRewardFailureCauses 组装 §4.3（attribution_engine.py:474）；
// 建议优先取条目 agent 建议，缺省回落维度评语句首。
func translateRewardFailureCauses(runtime *attribution.NodeBackedRuntime, signals []*attribution.DiagnosticSignal, rewardPayload map[string]any, nodes map[string][]*attribution.TrajectoryNode) ([]RewardFailureCause, int) {
	index := nodeIndexOf(nodes)
	signalsByID := map[string]*attribution.DiagnosticSignal{}
	for _, signal := range signals {
		signalsByID[signal.SignalID] = signal
	}
	dimensions := map[string]string{}
	if rewardPayload != nil {
		for _, dimensionAny := range listOfAny(rewardPayload["dimensions"]) {
			dimension, ok := dimensionAny.(map[string]any)
			if !ok || stringOfAny(dimension["requirement"]) == "" {
				continue
			}
			dimensions[stringOfAny(dimension["requirement"])] = stringOfAny(dimension["comment"])
		}
	}
	var causes []RewardFailureCause
	dropped := 0
	ids := make([]string, 0, len(runtime.RewardAttributions()))
	for id := range runtime.RewardAttributions() {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, signalID := range ids {
		entries := runtime.RewardAttributions()[signalID]
		signal := signalsByID[signalID]
		if signal == nil {
			continue
		}
		dimension := strings.SplitN(signal.Text, "\n", 2)[0]
		for _, entry := range entries {
			refs := entryRefsOf(entry, index)
			if len(refs) == 0 {
				dropped++
				continue
			}
			agentSuggestion := strings.TrimSpace(stringOfAny(entry["suggestion"]))
			suggestion := []string{agentSuggestion}
			if agentSuggestion == "" {
				suggestion = suggestionFromComment(dimensions[dimension])
			}
			causes = append(causes, RewardFailureCause{
				ID:         fmt.Sprintf("rfc-%d", len(causes)+1),
				Dimension:  dimension,
				Summary:    stringOfAny(entry["text_md"]),
				Evidence:   refs,
				Suggestion: suggestion,
				Signal:     signalRefPtr(signalRefOf(signal)),
			})
		}
	}
	return causes, dropped
}

// markedSignalIDs 已标某类别且有效的信号（attribution_engine.py:524）。
func markedSignalIDs(runtime *attribution.NodeBackedRuntime, category string, skillKey *string) []string {
	invalid := runtime.InvalidSignals()
	var found []string
	for signalID, categories := range runtime.Marks() {
		if invalid[signalID] {
			continue
		}
		mark, ok := categories[category]
		if !ok {
			continue
		}
		if skillKey != nil && (mark.SkillKey == nil || *mark.SkillKey != *skillKey) {
			continue
		}
		found = append(found, signalID)
	}
	return found
}

// translateEvolutionJudge 组装 §4.4（attribution_engine.py:536）。
func translateEvolutionJudge(runtime *attribution.NodeBackedRuntime, signals []*attribution.DiagnosticSignal, nodes map[string][]*attribution.TrajectoryNode) ([]EvolutionJudge, int) {
	index := nodeIndexOf(nodes)
	signalsByID := map[string]*attribution.DiagnosticSignal{}
	for _, signal := range signals {
		signalsByID[signal.SignalID] = signal
	}
	var judges []EvolutionJudge
	dropped := 0
	// skill 项：按提案键反查已标信号
	skillKeys := make([]string, 0, len(runtime.SkillEvolutions()))
	for key := range runtime.SkillEvolutions() {
		skillKeys = append(skillKeys, key)
	}
	sort.Strings(skillKeys)
	for _, key := range skillKeys {
		payload := runtime.SkillEvolutions()[key]
		var relatedIDs []string
		for _, signalID := range markedSignalIDs(runtime, attribution.MarkCategorySkill, &key) {
			if _, hasCause := runtime.SkillAttributions()[signalID]; hasCause {
				relatedIDs = append(relatedIDs, signalID)
			}
		}
		var entries []map[string]any
		for _, signalID := range relatedIDs {
			entries = append(entries, runtime.SkillAttributions()[signalID]...)
		}
		refs := mergeRefsOf(entryRefGroups(entries, index))
		if len(refs) == 0 {
			dropped++
			continue
		}
		var texts []string
		for _, entry := range entries {
			texts = append(texts, stringOfAny(entry["text_md"]))
		}
		mdString := "-"
		if value, ok := payload["md_string"].(string); ok {
			mdString = value
		}
		confidence := 0.5
		if value, ok := payload["confidence"].(float64); ok {
			confidence = value
		}
		target := key
		judges = append(judges, EvolutionJudge{
			ID: fmt.Sprintf("evo-%d", len(judges)+1), Category: "skill",
			Summary:  clip(strings.Join(texts, " "), engineSummaryTextLimit),
			Evidence: refs, Suggestion: []string{mdString},
			Score: confidence, Target: &target,
			RelatedSignals: relatedSignalsList(relatedIDs, signalsByID, runtime.SkillAttributions(), index),
		})
	}
	// experience 项：全局判定一条
	if runtime.ExperienceEvolution() != nil {
		var relatedIDs []string
		for _, signalID := range markedSignalIDs(runtime, attribution.MarkCategoryExperience, nil) {
			if _, hasCause := runtime.ExperienceAttributions()[signalID]; hasCause {
				relatedIDs = append(relatedIDs, signalID)
			}
		}
		var entries []map[string]any
		for _, signalID := range relatedIDs {
			entries = append(entries, runtime.ExperienceAttributions()[signalID]...)
		}
		refs := mergeRefsOf(entryRefGroups(entries, index))
		if len(refs) == 0 {
			dropped++
		} else {
			outcome := firstNonEmptyEngine(stringOfAny(runtime.ExperienceEvolution()["outcome"]), "fail")
			var texts []string
			for _, entry := range entries {
				texts = append(texts, stringOfAny(entry["text_md"]))
			}
			experienceScore := 0.0
			if mapping, ok := experienceScoreTable[outcome]; ok {
				experienceScore = mapping
			}
			var suggestions []string
			if list, ok := runtime.ExperienceEvolution()["suggestions"].([]string); ok {
				suggestions = append(suggestions, list...)
			}
			judges = append(judges, EvolutionJudge{
				ID: fmt.Sprintf("evo-%d", len(judges)+1), Category: "experience",
				Summary:  clip(strings.Join(texts, " "), engineSummaryTextLimit),
				Evidence: refs, Suggestion: suggestions,
				Score: experienceScore, Outcome: &outcome,
				RelatedSignals: relatedSignalsList(relatedIDs, signalsByID, runtime.ExperienceAttributions(), index),
			})
		}
	}
	return judges, dropped
}

// entryRefGroups 条目组的引用组。
func entryRefGroups(entries []map[string]any, index map[string]*attribution.TrajectoryNode) [][]StepRef {
	groups := make([][]StepRef, 0, len(entries))
	for _, entry := range entries {
		groups = append(groups, entryRefsOf(entry, index))
	}
	return groups
}

// experienceScoreTable 经验 outcome → 分数（attribution_engine.py:597 常量）。
var experienceScoreTable = map[string]float64{"success": 1.0, "partial": 0.5, "fail": 0.0}

// relatedSignalsList 相关信号明细列表。
func relatedSignalsList(ids []string, signalsByID map[string]*attribution.DiagnosticSignal, attributions map[string][]map[string]any, index map[string]*attribution.TrajectoryNode) []RelatedSignalAttribution {
	result := make([]RelatedSignalAttribution, 0, len(ids))
	for _, id := range ids {
		signal := signalsByID[id]
		if signal == nil {
			continue
		}
		result = append(result, relatedSignalOf(signal, attributions[id], index))
	}
	return result
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// coreSnapshot zhou 快照投影到核心快照形态（attribution_engine.py:213）：
// 只产出 build_nodes_from_snapshot 消费的键。
func coreSnapshot(snapshot *TrajectorySnapshot, sessionID string) map[string]any {
	var subjects []any
	for _, subject := range snapshot.Subjects {
		var records []any
		for _, record := range subject.Records {
			if span := flattenSpan(record.OTLP); span != nil {
				records = append(records, span)
			}
		}
		kind := subject.Kind
		if kind == "" {
			kind = "subagent"
		}
		subjects = append(subjects, map[string]any{
			"subject_id": subject.SubjectID, "display_name": subject.DisplayName,
			"kind": kind, "records": records,
		})
	}
	return map[string]any{"session_id": sessionID, "subjects": subjects}
}

// flattenSpan 取单 span OTLP 信封里的唯一 span（attribution_engine.py:204）。
func flattenSpan(otlp map[string]any) map[string]any {
	for _, resourceAny := range listOfAny(otlp["resourceSpans"]) {
		resource, ok := resourceAny.(map[string]any)
		if !ok {
			continue
		}
		for _, scopeAny := range listOfAny(resource["scopeSpans"]) {
			scope, ok := scopeAny.(map[string]any)
			if !ok {
				continue
			}
			for _, spanAny := range listOfAny(scope["spans"]) {
				if span, ok := spanAny.(map[string]any); ok {
					return span
				}
			}
		}
	}
	return nil
}

// anySliced 切片后是否有任意主体非空。
func anySliced(sliced map[string][]*attribution.TrajectoryNode) bool {
	for _, nodes := range sliced {
		if len(nodes) > 0 {
			return true
		}
	}
	return false
}

// anyNonPerfect 是否存在非 perfect 信号。
func anyNonPerfect(signals []*attribution.DiagnosticSignal) bool {
	for _, signal := range signals {
		if signal.Tier != attribution.TierPerfect {
			return true
		}
	}
	return false
}

// normalizeParseCode 解析错误码归一（error_type 与 EngineError 码同名闭集）。
// normalizeParseCode 把 TaskParseError.ErrorType（python 错误名）归一为引擎码：
// incomplete_task→TASK_INCOMPLETE / multiple_unrelated_tasks→MULTIPLE_UNRELATED_TASKS
// / invalid_response→MODEL_OUTPUT_INVALID（与 stageTaskParse 的 switch 映射一致）。
func normalizeParseCode(code string) string {
	switch code {
	case "incomplete_task":
		return "TASK_INCOMPLETE"
	case "multiple_unrelated_tasks":
		return "MULTIPLE_UNRELATED_TASKS"
	case "invalid_response":
		return "MODEL_OUTPUT_INVALID"
	default:
		return code
	}
}

// timeNowUnixNano 当前纳秒。
func timeNowUnixNano() int64 { return timeNowNanos() }

// signalRefPtr 取指针。
func signalRefPtr(ref SignalRef) *SignalRef { return &ref }

// anyToAny 透传（保持键访问一致性）。
func anyToAny(value any) any { return value }

// attributionRecordBucket 引用 attribution 包的台账写入（导出面缺失时的
// 本地实现：补 attr_id + 整桶覆盖，与 NodeBackedRuntime.recordBucket 同语义）。
func attributionRecordBucket(bucket map[string][]map[string]any, signalID string, entries []map[string]any) string {
	status := "recorded"
	if _, exists := bucket[signalID]; exists {
		status = "updated"
	}
	stored := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		copied := map[string]any{}
		for key, value := range entry {
			copied[key] = value
		}
		if stringOfAny(copied["attr_id"]) == "" {
			copied["attr_id"] = attribution.NewAttrID()
		}
		stored = append(stored, copied)
	}
	bucket[signalID] = stored
	return status
}

// ──────────────────────────── 局部助手 ────────────────────────────

// engineTextFormat 模板 {key} 占位填充（Python str.format 等价；本批仅 reason）。
func engineTextFormat(template, reason string) string {
	return strings.ReplaceAll(template, "{reason}", reason)
}

// strPtrEngine 字符串指针（引擎局部）。
func strPtrEngine(text string) *string { return &text }

// firstNonEmptyEngine 首个非空串（引擎局部）。
func firstNonEmptyEngine(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// timeNowNanos 当前 Unix 纳秒。
func timeNowNanos() int64 { return time.Now().UnixNano() }

// strPtrOrNil 非空串指针（诊断包局部）。
func strPtrOrNil(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// truncateRun 按字符截断（诊断包局部）。
func truncateRun(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// truncateRunEngine 引擎局部截断。
func truncateRunEngine(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}
