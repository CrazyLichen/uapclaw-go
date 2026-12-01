package confirm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

const logComponentConfirm = logger.ComponentAgentCore

// 判定途径（Trail 审计字段）
const (
	viaReserved = "reserved_word"
	viaLLM      = "llm_classify"
	viaFallback = "fallback"
)

// 保留字（工单关单/重开回调映射；runner 侧 answers["confirm"] → 本值域）
const (
	ReservedResolved   = "resolved"
	ReservedUnresolved = "unresolved"
)

// 低置信兜底阈值与分类超时（diagnosis_workflow.yaml confirm 域段可配，默认保守值）
const (
	lowConfidenceThreshold = 0.6
	classifyTimeout        = 10 * time.Second
)

// ──────────────────────────── 结构体 ────────────────────────────

// IntentClassifier LLM 三态分类客户端（装配侧从 config.yaml models 段构造注入；
// nil = 未配置 → 恒走兜底。模型配置边界：不进 diagnosis_workflow.yaml，spec 31.7 §6；
// 真实模型端点包装 ⤴️31.12 真模型批——本批交付接口与 httptest 边界）。
type IntentClassifier struct {
	// endpoint 分类端点（装配侧由 llm.Model 客户端包装产出；测试注入 httptest）
	endpoint string
}

// classifyRequest / classifyResponse 结构化 schema（spec 31.7 §6 三态）
type classifyRequest struct {
	Text string `json:"text"`
}

type classifyResponse struct {
	Intent     string  `json:"intent"`
	Confidence float64 `json:"confidence"`
	Reason     string  `json:"reason"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ClassifyUserInput 三层判定入口（顺序固定：①保留字 ②LLM ③兜底）。
// 返回 (判定, 途径)；途径供 Trail 审计。
func ClassifyUserInput(ctx context.Context, cls *IntentClassifier, text string) (diagstate.ConfirmAnswerKind, string) {
	switch text {
	case ReservedResolved:
		return diagstate.ConfirmAnswered, viaReserved
	case ReservedUnresolved:
		return diagstate.ConfirmUnresolvedSupplement, viaReserved
	}
	if cls != nil {
		if kind, err := cls.classify(ctx, text); err == nil && kind != "" {
			return kind, viaLLM
		} else if err != nil {
			logger.Warn(logComponentConfirm).Err(err).Msg("confirm classify failed, fallback")
		}
	}
	return diagstate.ConfirmUnresolvedSupplement, viaFallback
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// classify LLM 单次调用（超时/畸形/低置信/未知枚举 → error → 调用方兜底）
func (c *IntentClassifier) classify(ctx context.Context, text string) (diagstate.ConfirmAnswerKind, error) {
	cctx, cancel := context.WithTimeout(ctx, classifyTimeout)
	defer cancel()
	body, _ := json.Marshal(classifyRequest{Text: text})
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("classify endpoint status %d", resp.StatusCode)
	}
	var cr classifyResponse
	if err := json.NewDecoder(resp.Body).Decode(&cr); err != nil {
		return "", err
	}
	if cr.Confidence < lowConfidenceThreshold {
		return "", fmt.Errorf("low confidence %.2f < %.2f", cr.Confidence, lowConfidenceThreshold)
	}
	switch cr.Intent {
	case "confirmed":
		return diagstate.ConfirmAnswered, nil
	case "unresolved_supplement":
		return diagstate.ConfirmUnresolvedSupplement, nil
	case "supplement_only":
		return diagstate.ConfirmSupplementOnly, nil
	default:
		return "", fmt.Errorf("unknown intent %q", cr.Intent)
	}
}
