package evolution

// symphony_evaluation_cases.go 从 16.7 rail 的 prepared 输入投影评估轨迹（Go-only，D-16.10-8）。
// Python 无对应物；依赖既有 execution fragments / trajectory / capability snapshot 模型。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// evaluationCaseLogComponent 轨迹投影日志组件
const evaluationCaseLogComponent = logger.ComponentAgentCore

// ProjectSymphonyEvaluationCases 从 rail prepared 输入投影每次能力执行的评估用例。
// 规则见 spec §3.1：失败片段跳过、脱敏、确定性 case_id、latency 取片段 span 时间。
func ProjectSymphonyEvaluationCases(prepared *SymphonyGraphEvolutionInput) (cases []models.EvaluationCase) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Warn(evaluationCaseLogComponent).Msg("Symphony evaluation case projection failed")
			cases = nil
		}
	}()
	if prepared == nil || len(prepared.ExecutionFragments) == 0 {
		return []models.EvaluationCase{}
	}
	index := newIdentityIndex(prepared.CapabilitySnapshot)
	spanMap := map[[2]string]map[string]any{}
	for _, continuity := range prepared.ExecutionContinuities {
		if continuity.Trajectory == nil {
			continue
		}
		for _, span := range trajectory.IterSpans(continuity.Trajectory.ToOTLP()) {
			if identity := trajectory.SpanIdentityOf(span); identity != nil {
				key := [2]string{identity.TraceID, identity.SpanID}
				if _, exists := spanMap[key]; !exists {
					spanMap[key] = span
				}
			}
		}
	}
	result := make([]models.EvaluationCase, 0, len(prepared.ExecutionFragments))
	for _, fragment := range prepared.ExecutionFragments {
		identity := index.resolve(fragment)
		if identity == nil {
			continue
		}
		var minStart, maxEnd int64
		fragmentError := false
		hasSpanTime := false
		for _, spanID := range fragment.SpanIDs {
			span := spanMap[[2]string{fragment.TraceID, spanID}]
			if span == nil {
				continue
			}
			if trajectory.ReadSpanError(span) != nil {
				fragmentError = true
			}
		}
		anchor := spanMap[[2]string{fragment.TraceID, fragment.AnchorSpanID}]
		if anchor != nil {
			sortKey := trajectory.SpanSortKeyOf(anchor)
			if sortKey.StartTime > 0 {
				minStart, maxEnd, hasSpanTime = sortKey.StartTime, sortKey.EndTime, true
			}
		}
		if !hasSpanTime {
			for _, spanID := range fragment.SpanIDs {
				span := spanMap[[2]string{fragment.TraceID, spanID}]
				if span == nil {
					continue
				}
				sortKey := trajectory.SpanSortKeyOf(span)
				if sortKey.StartTime > 0 {
					if !hasSpanTime || sortKey.StartTime < minStart {
						minStart = sortKey.StartTime
					}
					if sortKey.EndTime > maxEnd {
						maxEnd = sortKey.EndTime
					}
					hasSpanTime = true
				}
			}
		}
		success := fragmentSuccess(prepared.Outcome, fragmentError)
		var latency *models.Latency
		if hasSpanTime && maxEnd > minStart {
			e2e := float64(maxEnd-minStart) / 1e6
			latency, _ = models.NewLatency(nil, &e2e)
		}
		var eventTime *string
		if hasSpanTime {
			value := time.Unix(0, minStart).UTC().Format(time.RFC3339Nano)
			eventTime = &value
		} else {
			value := time.Now().UTC().Format(time.RFC3339Nano)
			eventTime = &value
		}
		message := sanitizeEvaluationMessages(prepared.Messages)
		query := models.RedactSensitiveText(prepared.Query)
		caseID := evaluationCaseID(prepared, fragment, identity)
		item, err := models.NewEvaluationCase(caseID, identity.CapabilityID, identity.CapabilityType, query, nil, nil, message, nil, success, latency, eventTime)
		if err != nil {
			logger.Debug(evaluationCaseLogComponent).Str("error_type", fmt.Sprintf("%T", err)).Msg("Symphony evaluation case skipped")
			continue
		}
		result = append(result, *item)
	}
	return result
}

// fragmentSuccess 根据片段执行结果计算成功标记（成功 true、失败 false、其余 nil）。
func fragmentSuccess(outcome string, fragmentError bool) *bool {
	if fragmentError {
		value := false
		return &value
	}
	switch outcome {
	case "success":
		value := true
		return &value
	case "failed":
		value := false
		return &value
	default:
		return nil
	}
}

// evaluationCaseID 按轨迹/会话/片段/能力身份生成稳定的评估用例 ID。
func evaluationCaseID(prepared *SymphonyGraphEvolutionInput, fragment SymphonyExecutionFragment, identity *CapabilityIdentity) string {
	payload := map[string]any{
		"trace_id":        fragment.TraceID,
		"session_id":      prepared.SessionID,
		"fragment_id":     fragment.FragmentID,
		"capability_id":   identity.CapabilityID,
		"capability_type": identity.CapabilityType,
	}
	encoded, _ := json.Marshal(payload)
	sum := sha256.Sum256(encoded)
	return "symphony_" + hex.EncodeToString(sum[:])[:32]
}

// sanitizeEvaluationMessages 对消息列表逐条脱敏。
func sanitizeEvaluationMessages(messages []map[string]any) []map[string]any {
	if len(messages) == 0 {
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		sanitized, ok := sanitizeEvaluationValue(message).(map[string]any)
		if !ok {
			continue
		}
		out = append(out, sanitized)
	}
	return out
}

// sanitizeEvaluationValue 递归脱敏值中的敏感字段（敏感键替换为 <redacted>）。
func sanitizeEvaluationValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if models.IsSensitiveName(key) {
				out[key] = "<redacted>"
				continue
			}
			out[key] = sanitizeEvaluationValue(typed[key])
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = sanitizeEvaluationValue(typed[i])
		}
		return out
	case []map[string]any:
		items := make([]any, len(typed))
		for i := range typed {
			items[i] = typed[i]
		}
		sanitized, _ := sanitizeEvaluationValue(items).([]any)
		out := make([]map[string]any, 0, len(sanitized))
		for _, item := range sanitized {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case string:
		return models.RedactSensitiveText(typed)
	default:
		return typed
	}
}
