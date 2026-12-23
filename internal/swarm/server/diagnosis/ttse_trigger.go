package diagnosis

import (
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// logComponentTtse TTSE 触发器日志组件常量。
const logComponentTtse = logger.ComponentAgentServer

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ttseMaxSignals 单次触发信号上限（ttse_trigger.py:21）
	ttseMaxSignals = 50
	// ttseDefaultSuccessThreshold TTSE 成功阈值缺省（ttse_trigger.py:22）
	ttseDefaultSuccessThreshold = 0.7
)

// ──────────────────────────── 结构体 ────────────────────────────

// ttseTriggerState 后台任务的存活引用集合（ttse_trigger.py:23 _background_tasks；
// asyncio.create_task 的后台语义 → Go goroutine + WaitGroup，偏差 D-22.10-2）。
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
	// RailRun 归纳入口（TTSE rail 的 _run_ttse_induction 等价；nil= rail 未挂载）
	RailRun func(snapshot map[string]any) error
}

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
// triggered 结果只表示 TTSE 接受了工作。Rail 解析失败返回 TTSE_UNAVAILABLE
// ——TTSE 本体挂账 24.5（D-22.10-1），本实现保留全部协议结构。
func TriggerTtseInduction(
	agentManager interface {
		GetAgentForSessionNowait(channelID, sessionID string) (any, error)
	},
	channelID string,
	sessionID string,
	signals []map[string]any,
	isAgentWorkSession func(sessionID string) bool,
	resolveRail func(agent any, sessionID string) any,
) map[string]any {
	if len(signals) == 0 {
		return map[string]any{"ok": false, "error": "signals must be a non-empty list", "code": "BAD_REQUEST"}
	}
	if isAgentWorkSession != nil && !isAgentWorkSession(sessionID) {
		return map[string]any{"ok": false, "error": "this session mode does not support TTSE", "code": "TTSE_NOT_SUPPORTED"}
	}
	var agent any
	if agentManager != nil {
		agent, _ = agentManager.GetAgentForSessionNowait(channelIDOr(channelID), sessionID)
	}
	rail := resolveRail(agent, sessionID)
	if rail == nil {
		return map[string]any{"ok": false, "error": "TTSE is not enabled for this session", "code": "TTSE_UNAVAILABLE"}
	}
	threshold := ttseDefaultSuccessThreshold
	var results = map[string]any{}
	var jobs []map[string]any
	limit := len(signals)
	if limit > ttseMaxSignals {
		limit = ttseMaxSignals
	}
	for _, item := range signals[:limit] {
		signalID := stringOrAny(item["id"])
		if signalID == "" {
			continue
		}
		messages, isList := item["messages"].([]any)
		if !isList || len(messages) == 0 {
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
				"ttse_capabilities": "",
			},
		})
		results[signalID] = map[string]any{"result": "triggered"}
	}
	if len(jobs) > 0 {
		railRun := railInductionOf(rail)
		job := &ttseInductionJob{SessionID: sessionID, Jobs: jobs, RailRun: railRun}
		ttseTriggerState.mu.Lock()
		ttseTriggerState.tasks[sessionID] = job
		ttseTriggerState.mu.Unlock()
		go runInductionAsync(job)
	}
	return map[string]any{"ok": true, "payload": map[string]any{"results": results}}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// railInductionOf 从 rail 取归纳入口（ttse_trigger.py:134：agent-core 无
// 公开入口，按名查 rail 的 _run_ttse_induction；Go rail 未挂载 → nil）。
func railInductionOf(rail any) func(map[string]any) error {
	return nil
}

// runInductionAsync 后台执行归纳（_run_induction 等价；逐作业失败只记日志）。
func runInductionAsync(job *ttseInductionJob) {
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
				Str("id", stringOrAny(item["id"])).
				Msg("TTSE induction failed")
		}
	}
	ttseTriggerState.mu.Lock()
	delete(ttseTriggerState.tasks, job.SessionID)
	ttseTriggerState.mu.Unlock()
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
	if number, ok := value.(float64); ok {
		return number
	}
	return 0.0
}

// ptrStringOf 非空串指针。
func ptrStringOf(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// unusedStrings 保持 strings 引用（占位符消费面随 24.5 回填）。
var _ = strings.TrimSpace
