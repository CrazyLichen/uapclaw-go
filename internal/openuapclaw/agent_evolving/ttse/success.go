package ttse

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/signal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SuccessOutcome 任务结果判定：success/partial/fail/skip + 分数 + 原因。
// Python: success.py SuccessOutcome dataclass
type SuccessOutcome struct {
	// Outcome success / partial / fail / skip
	Outcome string
	// Score 数值分（0~1）
	Score float64
	// Reason 判定原因
	Reason string
}

// SuccessDetectContext 判分上下文窄面（对应 Python ctx/inputs 的显式分与 query）。
type SuccessDetectContext struct {
	// ExplicitScore ctx/inputs 提供的显式分（可选）
	ExplicitScore *float64
	// Query ctx/inputs 提供的 query（可选）
	Query string
}

// SuccessDetector 任务成功判分器接口（门控 blame/synthesize）。
// Python: success.py SuccessDetector
type SuccessDetector interface {
	Detect(
		ctx context.Context,
		traj *trajectory.Trajectory,
		messages []map[string]any,
		snapshot map[string]any,
		detectCtx *SuccessDetectContext,
	) (SuccessOutcome, error)
}

// TrajectoryErrorSuccessDetector 显式分优先，否则扫描轨迹错误（测试/bench 注入）。
// Python: success.py TrajectoryErrorSuccessDetector
type TrajectoryErrorSuccessDetector struct {
	successThreshold float64
}

// SignalBasedSuccessDetector 默认 TTSE 判分器：显式分/信号快路径/门限/Judge。
// Python: success.py SignalBasedSuccessDetector
type SignalBasedSuccessDetector struct {
	// llm Judge LLM 客户端
	llm *llm.Model
	// model 模型名
	model string
	// config TTSE 配置
	config *TTSEConfig
	// signalDetector 可注入会话信号检测器
	signalDetector *signal.ConversationSignalDetector
	// policy Detect LLM 调用策略
	policy llm_resilience.LLMInvokePolicy
	// language 语言
	language string
}

// ──────────────────────────── 全局变量 ────────────────────────────

// validOutcomes Judge 合法 outcome 集合。
// Python: success.py _VALID_OUTCOMES
var validOutcomes = map[string]bool{"success": true, "partial": true, "fail": true}

// judgeFenceRe 匹配 Markdown JSON 围栏（Judge 输出容错）。
var judgeFenceRe = regexp.MustCompile("(?is)```(?:json)?\\s*([\\s\\S]*?)```")

// judgeBracedRe 匹配首个 JSON 对象。
var judgeBracedRe = regexp.MustCompile(`(?s)\{[\s\S]*\}`)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTrajectoryErrorSuccessDetector 构造轨迹错误判分器（阈值缺省 0.999）。
// Python: success.py TrajectoryErrorSuccessDetector.__init__
func NewTrajectoryErrorSuccessDetector(successThreshold ...float64) *TrajectoryErrorSuccessDetector {
	threshold := 0.999
	if len(successThreshold) > 0 {
		threshold = successThreshold[0]
	}
	return &TrajectoryErrorSuccessDetector{successThreshold: threshold}
}

// Detect 显式分优先，否则轨迹记录错误→fail，默认 success。
// Python: success.py:141-154 TrajectoryErrorSuccessDetector.detect
func (d *TrajectoryErrorSuccessDetector) Detect(
	_ context.Context,
	traj *trajectory.Trajectory,
	messages []map[string]any,
	snapshot map[string]any,
	detectCtx *SuccessDetectContext,
) (SuccessOutcome, error) {
	if score := explicitScore(snapshot, detectCtx); score != nil {
		return outcomeFromExplicitScore(*score, d.successThreshold), nil
	}
	if trajectoryHasError(traj) {
		return SuccessOutcome{Outcome: "fail", Score: 0.0, Reason: "trajectory-error"}, nil
	}
	return SuccessOutcome{Outcome: "success", Score: 1.0, Reason: "no-error-default"}, nil
}

// NewSignalBasedSuccessDetector 构造默认判分器。
// Python: success.py SignalBasedSuccessDetector.__init__
func NewSignalBasedSuccessDetector(
	llmModel *llm.Model,
	model string,
	config *TTSEConfig,
	signalDetector *signal.ConversationSignalDetector,
	policy *llm_resilience.LLMInvokePolicy,
	language string,
) *SignalBasedSuccessDetector {
	if config == nil {
		config = NewTTSEConfig()
	}
	effectivePolicy := config.DetectLLMPolicy
	if policy != nil {
		effectivePolicy = *policy
	}
	if language == "" {
		language = "cn"
	}
	return &SignalBasedSuccessDetector{
		llm:            llmModel,
		model:          model,
		config:         config,
		signalDetector: signalDetector,
		policy:         effectivePolicy,
		language:       language,
	}
}

// UpdateLLM 热更新 Judge LLM 客户端与模型名。
// Python: success.py:299-302 update_llm
func (d *SignalBasedSuccessDetector) UpdateLLM(llmModel *llm.Model, model string) {
	if llmModel != nil {
		d.llm = llmModel
	}
	d.model = model
}

// ClassifyExplicitScore 将显式分映射到 success/partial/fail。
// Python: success.py:92-101 classify_explicit_score
func ClassifyExplicitScore(score float64, successThreshold float64) string {
	if score >= successThreshold {
		return "success"
	}
	if score > 0 {
		return "partial"
	}
	return "fail"
}

// Detect 默认判分主流程（显式分→执行失败→用户反馈→工具门限→Judge）。
// Python: success.py:304-412 SignalBasedSuccessDetector.detect
func (d *SignalBasedSuccessDetector) Detect(
	ctx context.Context,
	traj *trajectory.Trajectory,
	messages []map[string]any,
	snapshot map[string]any,
	detectCtx *SuccessDetectContext,
) (SuccessOutcome, error) {
	logger.Info(logComponent).Str("detector", "SignalBasedSuccessDetector").Msg("[TTSERail] detect start")
	score := explicitScore(snapshot, detectCtx)
	if score != nil {
		outcome := outcomeFromExplicitScore(*score, d.config.SuccessThreshold)
		logger.Info(logComponent).
			Float64("score", *score).
			Float64("threshold", d.config.SuccessThreshold).
			Str("outcome", outcome.Outcome).
			Msg("[TTSERail] detect branch=explicit_score")
		return outcome, nil
	}
	msgs := messages
	if msgs == nil {
		msgs = []map[string]any{}
	}
	if hasExecutionFailure(traj, msgs, d.signalDetector) {
		logger.Info(logComponent).Msg("[TTSERail] detect branch=partial_execution_failure")
		return SuccessOutcome{Outcome: "partial", Score: 0.5, Reason: "signal:execution_failure"}, nil
	}
	if hasUserIntentFeedback(ctx, msgs, d.llm, d.model, d.signalDetector, d.language) {
		logger.Info(logComponent).Msg("[TTSERail] detect branch=partial_user_intent")
		return SuccessOutcome{Outcome: "partial", Score: 0.5, Reason: "signal:user_intent"}, nil
	}
	invokeN, hasInvokeN := snapshotInt(snapshot, "ttse_invoke_tool_calls")
	var nCalls int
	gateSource := "messages"
	if hasInvokeN {
		nCalls = invokeN
		gateSource = "invoke"
	} else {
		nCalls = CountToolCalls(msgs)
	}
	logger.Info(logComponent).
		Int("tool_calls", nCalls).
		Int("min", d.config.DetectMinToolCalls).
		Str("gate", map[bool]string{true: "pass", false: "fail"}[nCalls >= d.config.DetectMinToolCalls]).
		Str("source", gateSource).
		Msg("[TTSERail] detect tool_calls gate")
	if nCalls < d.config.DetectMinToolCalls {
		logger.Info(logComponent).
			Int("tool_calls", nCalls).
			Int("min", d.config.DetectMinToolCalls).
			Str("source", gateSource).
			Msg("[TTSERail] detect branch=skip_tool_calls")
		return SuccessOutcome{
			Outcome: "skip",
			Score:   0.0,
			Reason:  fmt.Sprintf("gate:tool_calls=%d<%d", nCalls, d.config.DetectMinToolCalls),
		}, nil
	}
	paths := ExtractOutputPaths(msgs, d.config.DetectMaxOutputPaths)
	query := taskQuery(detectCtx, snapshot, msgs)
	finalReply := ExtractFinalReply(msgs, d.config.DetectFinalReplyChars)
	logger.Info(logComponent).
		Int("query_len", runeLen(query)).
		Int("reply_len", runeLen(finalReply)).
		Int("n_paths", len(paths)).
		Strs("paths", paths).
		Msg("[TTSERail] detect branch=judge_llm")
	logger.Info(logComponent).Str("final_reply", finalReply).Msg("[TTSERail] detect final_reply")
	prompt := DetectJudgePrompt(query, finalReply)
	raw, err := llm_resilience.InvokeTextWithRetry(
		ctx, d.llm, d.model, prompt, d.policy,
		llm_resilience.WithTemperature(0.0),
	)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] detect Judge LLM failed")
		return SuccessOutcome{Outcome: "skip", Score: 0.0, Reason: fmt.Sprintf("judge_error:%v", err)}, nil
	}
	data, ok := parseJudgeJSON(raw)
	if !ok {
		logger.Warn(logComponent).Msg("[TTSERail] detect Judge JSON parse failed")
		return SuccessOutcome{Outcome: "skip", Score: 0.0, Reason: "judge_bad_json"}, nil
	}
	parsed := outcomeFromJudge(data)
	if parsed == nil {
		logger.Warn(logComponent).Str("outcome", fmt.Sprint(data["outcome"])).Msg("[TTSERail] detect Judge outcome invalid")
		return SuccessOutcome{Outcome: "skip", Score: 0.0, Reason: "judge_bad_outcome"}, nil
	}
	logger.Info(logComponent).Str("outcome", parsed.Outcome).Str("reason", parsed.Reason).Msg("[TTSERail] detect branch=judge")
	return *parsed, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// explicitScore 读取显式 ttse_score（snapshot 优先，其次 ctx/inputs）。
// Python: success.py:74-89 _explicit_score
func explicitScore(snapshot map[string]any, detectCtx *SuccessDetectContext) *float64 {
	var value any
	if snapshot != nil {
		if v, ok := snapshot["ttse_score"]; ok && v != nil {
			value = v
		}
	}
	if value == nil && detectCtx != nil && detectCtx.ExplicitScore != nil {
		return detectCtx.ExplicitScore
	}
	if value == nil {
		return nil
	}
	score, ok := toFloatScore(value)
	if !ok {
		return nil
	}
	return &score
}

// outcomeFromExplicitScore 将显式分转为 SuccessOutcome。
// Python: success.py:104-110 _outcome_from_explicit_score
func outcomeFromExplicitScore(score, threshold float64) SuccessOutcome {
	return SuccessOutcome{
		Outcome: ClassifyExplicitScore(score, threshold),
		Score:   score,
		Reason:  "explicit-score",
	}
}

// snapshotInt 读取 snapshot 中的整数（严格遵守 Python isinstance(int)）。
func snapshotInt(snapshot map[string]any, key string) (int, bool) {
	if snapshot == nil {
		return 0, false
	}
	raw, ok := snapshot[key]
	if !ok {
		return 0, false
	}
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case int32:
		return int(v), true
	default:
		return 0, false
	}
}

// trajectoryHasError 扫描 OTLP span 的错误标记（D-24.5a-4）。
// Python: success.py:113-124 _trajectory_has_error（Duck steps）
func trajectoryHasError(traj *trajectory.Trajectory) bool {
	if traj == nil {
		return false
	}
	for _, span := range trajectory.IterSpans(traj) {
		attrs := trajectory.SpanAttributes(span)
		for _, key := range []string{"error", "exception.type", "exception.message"} {
			if value, ok := attrs[key]; ok && value != nil {
				if text, ok := value.(string); !ok || strings.TrimSpace(text) != "" {
					return true
				}
			}
		}
		status := trajectory.SpanStatus(span)
		if code, ok := status["code"]; ok {
			codeText := strings.ToUpper(fmt.Sprint(code))
			if strings.Contains(codeText, "ERROR") || codeText == "2" {
				return true
			}
		}
	}
	return false
}

// taskQuery 提取任务 query（snapshot → ctx → 最后 user 消息）。
// Python: success.py:157-174 _task_query
func taskQuery(detectCtx *SuccessDetectContext, snapshot map[string]any, messages []map[string]any) string {
	if snapshot != nil {
		if q, ok := snapshot["ttse_task_query"].(string); ok && q != "" {
			return q
		}
	}
	if detectCtx != nil && detectCtx.Query != "" {
		return detectCtx.Query
	}
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		if getString(msg, "role") != "user" {
			continue
		}
		if content := getString(msg, "content"); content != "" {
			return content
		}
	}
	return ""
}

// hasExecutionFailure 检测执行失败信号（注入 detector 优先，否则确定性扫描）。
// Python: success.py:177-198 _has_execution_failure
func hasExecutionFailure(
	traj *trajectory.Trajectory,
	messages []map[string]any,
	detector *signal.ConversationSignalDetector,
) bool {
	var signals []*signal.EvolutionSignal
	if detector != nil {
		signals = detector.DetectTrajectorySignals(traj, messages, map[string]bool{
			"execution_failure": true, "script_artifact": true,
		})
	} else {
		msgs := messages
		if msgs == nil && traj != nil {
			msgs = trajectoryMessages(traj)
		}
		signals = signal.DetectToolErrorSignals(msgs)
	}
	for _, sig := range signals {
		if sig != nil && sig.SignalType == "execution_failure" {
			return true
		}
	}
	return false
}

// trajectoryMessages 把轨迹投影为消息列表。
func trajectoryMessages(traj *trajectory.Trajectory) []map[string]any {
	msgs, err := trajectory.TrajectoryToMessages(traj, nil, false)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] trajectory message projection failed")
		return nil
	}
	return msgs
}

// hasUserIntentFeedback 判断被动用户反馈是否产生 user_intent 信号。
// Python: success.py:201-234 _has_user_intent_feedback
func hasUserIntentFeedback(
	ctx context.Context,
	messages []map[string]any,
	llmModel *llm.Model,
	model string,
	detector *signal.ConversationSignalDetector,
	language string,
) bool {
	if detector == nil {
		detector = signal.NewConversationSignalDetector()
	}
	if detector != nil {
		detector = detector.BindLLM(llmModel, model, language)
	}
	if detector == nil {
		return false
	}
	msgs := make([]map[string]any, len(messages))
	copy(msgs, messages)
	signals, err := detector.DetectUserIntent(ctx, msgs, true)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] detect user_intent failed")
		return false
	}
	return len(signals) > 0
}

// parseJudgeJSON 容错解析 Judge 输出 JSON 对象。
// Python: success.py:237-255 _parse_judge_json
func parseJudgeJSON(raw string) (map[string]any, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, false
	}
	candidates := []string{text}
	if match := judgeFenceRe.FindStringSubmatch(text); len(match) > 1 {
		candidates = append([]string{strings.TrimSpace(match[1])}, candidates...)
	}
	if match := judgeBracedRe.FindString(text); match != "" {
		candidates = append(candidates, match)
	}
	for _, candidate := range candidates {
		var data map[string]any
		if err := json.Unmarshal([]byte(candidate), &data); err == nil && data != nil {
			return data, true
		}
	}
	return nil, false
}

// outcomeFromJudge 将 Judge JSON 转为 SuccessOutcome；非法 outcome 返回 nil。
// Python: success.py:258-264 _outcome_from_judge
func outcomeFromJudge(data map[string]any) *SuccessOutcome {
	outcome := strings.ToLower(strings.TrimSpace(fmt.Sprint(data["outcome"])))
	if !validOutcomes[outcome] {
		return nil
	}
	reason := strings.TrimSpace(fmt.Sprint(data["reason"]))
	if reason == "" || reason == "<nil>" {
		reason = "judge"
	}
	scoreByOutcome := map[string]float64{"success": 1.0, "partial": 0.5, "fail": 0.0}
	return &SuccessOutcome{
		Outcome: outcome,
		Score:   scoreByOutcome[outcome],
		Reason:  "judge:" + reason,
	}
}

// toFloatScore 宽松把数值/字符串转 float64。
func toFloatScore(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}
