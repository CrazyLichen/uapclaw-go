package diagnosis

import (
	"context"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
)

// logComponentTtse TTSE 触发器日志组件常量。
const logComponentTtse = logger.ComponentAgentServer

// ──────────────────────────── 结构体 ────────────────────────────

// TTSERailHandle 诊断触发所需 rail 窄接口（只含归纳执行与配置读面）。
// 24.5b：取代 Python 私有属性反射（_ttse_config/_last_capabilities/_run_ttse_induction），
// 由 *evolution.TTSERail 导出访问器结构性满足（D-24.5b-2）。
type TTSERailHandle interface {
	// EvolveEnabled 是否开启演化
	EvolveEnabled() bool
	// SuccessThreshold 成功阈值
	SuccessThreshold() float64
	// LastCapabilities 最近一次能力文本
	LastCapabilities() string
	// RunTTSEInduction 以 snapshot 驱动一次归纳
	RunTTSEInduction(ctx context.Context, snapshot map[string]any) error
}

// ttseTriggerState 后台任务的存活引用集合（ttse_trigger.py:23 _background_tasks；
// asyncio.create_task 的后台语义 → Go goroutine + 任务表，偏差 D-22.10-2）。
var ttseTriggerState = struct {
	mu    sync.Mutex
	tasks map[string]*ttseInductionJob
}{tasks: map[string]*ttseInductionJob{}}

// ttseInductionJob 一个后台归纳任务。
type ttseInductionJob struct {
	// SessionID 被诊断会话
	SessionID string
	// Jobs 归纳作业（snapshot 载体）
	Jobs []map[string]any
	// RailRun 归纳入口（TTSE rail RunTTSEInduction；nil= rail 未挂载）
	RailRun func(snapshot map[string]any) error
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ttseMaxSignals 单次触发信号上限（ttse_trigger.py:21）
	ttseMaxSignals = 50
	// ttseDefaultSuccessThreshold TTSE 成功阈值缺省（ttse_trigger.py:22）
	ttseDefaultSuccessThreshold = 0.7
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ExplicitScore 把判定映射到 TTSE 显式任务分（ttse_trigger.py:110）。
// TTSE 以 0 为 fail、(0, threshold) 为 partial、≥threshold 为 success——
// 判定结论保持权威，分数被调整进匹配区段。
func ExplicitScore(outcome string, score float64, threshold float64) float64 {
	switch outcome {
	case "fail":
		return 0.0
	case "success":
		if score > threshold {
			return score
		}
		return threshold
	default:
		if 0.0 < score && score < threshold {
			return score
		}
		return threshold / 2
	}
}

// TriggerTtseInduction 经驻留 rail 为已诊断经验根因启动 TTSE 归纳
// （ttse_trigger.py:149）。归纳本身（银行锁下的多次 LLM 调用）后台运行，
// triggered 结果只表示 TTSE 接受了工作。
func TriggerTtseInduction(
	ctx context.Context,
	agentManager *runtime.AgentManager,
	channelID string,
	sessionID string,
	signals []map[string]any,
	isAgentWorkSession func(sessionID string) bool,
	resolveRail func(ctx context.Context, agent *runtime.UapClawSwarm, sessionID string) TTSERailHandle,
) map[string]any {
	if len(signals) == 0 {
		return map[string]any{"ok": false, "error": "signals must be a non-empty list", "code": "BAD_REQUEST"}
	}
	if isAgentWorkSession != nil && !isAgentWorkSession(sessionID) {
		return map[string]any{"ok": false, "error": "this session mode does not support TTSE", "code": "TTSE_NOT_SUPPORTED"}
	}
	var agent *runtime.UapClawSwarm
	if agentManager != nil {
		agent = agentManager.GetAgentForSessionNowait(channelIDOr(channelID), sessionID)
	}
	var rail TTSERailHandle
	if resolveRail != nil {
		rail = resolveRail(ctx, agent, sessionID)
	}
	if rail == nil {
		return map[string]any{"ok": false, "error": "TTSE is not enabled for this session", "code": "TTSE_UNAVAILABLE"}
	}
	if !rail.EvolveEnabled() {
		return map[string]any{"ok": false, "error": "TTSE evolution is disabled", "code": "TTSE_UNAVAILABLE"}
	}
	threshold := rail.SuccessThreshold()
	if threshold <= 0 {
		threshold = ttseDefaultSuccessThreshold
	}
	capabilities := rail.LastCapabilities()

	results := map[string]any{}
	var jobs []map[string]any
	limit := len(signals)
	if limit > ttseMaxSignals {
		limit = ttseMaxSignals
	}
	for _, item := range signals[:limit] {
		if item == nil {
			continue
		}
		signalID := stringOrAny(item["id"])
		if signalID == "" {
			continue
		}
		messages, ok := snapshotMessages(item["messages"])
		if !ok {
			results[signalID] = map[string]any{"result": "failed", "message": "no conversation to learn from"}
			continue
		}
		score := ExplicitScore(stringOrAny(item["outcome"]), anyToFloatTtse(item["score"]), threshold)
		jobs = append(jobs, map[string]any{
			"id": signalID,
			"snapshot": map[string]any{
				"messages":          messages,
				"ttse_task_query":   stringOrAny(item["task_query"]),
				"ttse_score":        score,
				"ttse_capabilities": capabilities,
			},
		})
		results[signalID] = map[string]any{"result": "triggered"}
	}
	if len(jobs) > 0 {
		railForJob := rail
		railRun := func(snapshot map[string]any) error {
			return railForJob.RunTTSEInduction(context.Background(), snapshot)
		}
		job := &ttseInductionJob{SessionID: sessionID, Jobs: jobs, RailRun: railRun}
		ttseTriggerState.mu.Lock()
		ttseTriggerState.tasks[sessionID] = job
		ttseTriggerState.mu.Unlock()
		go runInductionAsync(job)
	}
	return map[string]any{"ok": true, "payload": map[string]any{"results": results}}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// snapshotMessages 归一信号消息为 []any（服务层传 []map[string]any）。
func snapshotMessages(raw any) ([]any, bool) {
	switch msgs := raw.(type) {
	case []map[string]any:
		if len(msgs) == 0 {
			return nil, false
		}
		out := make([]any, 0, len(msgs))
		for _, msg := range msgs {
			out = append(out, msg)
		}
		return out, true
	case []any:
		if len(msgs) == 0 {
			return nil, false
		}
		return msgs, true
	default:
		return nil, false
	}
}

// runInductionAsync 后台执行归纳（_run_induction 等价；逐作业失败只记日志）。
func runInductionAsync(job *ttseInductionJob) {
	if job == nil {
		return
	}
	defer func() {
		ttseTriggerState.mu.Lock()
		delete(ttseTriggerState.tasks, job.SessionID)
		ttseTriggerState.mu.Unlock()
	}()
	if job.RailRun == nil {
		logger.Warn(logComponentTtse).
			Str("session_id", job.SessionID).
			Msg("TTSE rail has no induction entry")
		return
	}
	for _, item := range job.Jobs {
		snapshot, _ := item["snapshot"].(map[string]any)
		if err := job.RailRun(snapshot); err != nil {
			logger.Warn(logComponentTtse).
				Err(err).
				Str("id", stringOrAny(item["id"])).
				Msg("TTSE induction failed")
		}
	}
}

// channelIDOr 渠道 id 缺省。
func channelIDOr(channelID string) string {
	if channelID == "" {
		return "default"
	}
	return channelID
}

// anyToFloatTtse 宽松转浮点。
func anyToFloatTtse(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return 0.0
	}
}
