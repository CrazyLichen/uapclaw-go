package confirm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

const logComponentConfirm = logger.ComponentAgentCore

// 判定途径（日志审计字段）
const (
	viaReserved = "reserved_word"
	viaLLM      = "llm_classify"
	viaFallback = "fallback"
)

// ViaLLM 分类途径审计值（llm_classify——真模型集成用例断言用）
func ViaLLM() string { return viaLLM }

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
	// endpoint 分类端点（HTTP 包装形态；测试注入 httptest）
	endpoint string
	// invoke LLM 直调缝（2026-12-16 真实模型接线：装配侧注入 models.defaults
	// 客户端；非空时优先于 endpoint——对齐 GuidanceRuntime 的 invoke 缝惯例）
	invoke func(ctx context.Context, prompt string) (string, error)
}

// classifyPrompt confirm 应答三态分类提示词（业界分类最佳实践：角色 + 互斥
// 标签定义 + few-shot + 严格 JSON 输出 + 低置信策略——置信低于阈值由调用方
// 兜底 unresolved_supplement，宁可人工跟进不误关单）。
const classifyPrompt = `你是售后工单诊断系统的应答分类器。用户刚刚收到了一版故障排查方案，现在对方案做出回应。请判断用户的回应属于以下哪一类：

- "confirmed"：用户明确表示问题已解决，或认可方案有效（如"解决了"、"可以了"、"好了，推送正常了"）
- "unresolved_supplement"：用户表示问题仍未解决，并且提供了新的现象、报错或线索（如"还是不行，重启后报 502"、"试了没用，日志里有超时"）
- "supplement_only"：用户只是补充背景信息，没有明确表态解决与否（如"我们的服务器是双机部署的"、"用的是 nginx 1.24"）

输出要求：只输出一个 JSON 对象，不要输出任何其他内容，格式：
{"intent": "confirmed|unresolved_supplement|supplement_only", "confidence": 0.0到1.0的数字, "reason": "一句话依据"}

注意：判断拿不准时降低 confidence（低于 0.6 系统会兜底转人工跟进，宁可保守不误关单）。

示例：
用户：搞定啦，推送正常了 → {"intent": "confirmed", "confidence": 0.95, "reason": "明确表示问题已解决"}
用户：还是不行，重启后依然复现 → {"intent": "unresolved_supplement", "confidence": 0.9, "reason": "明确未解决且描述了复现"}
用户：我们用的是双机部署 → {"intent": "supplement_only", "confidence": 0.85, "reason": "仅补充环境信息，未表态"}
用户：好像好了一点，但偶尔还是会卡 → {"intent": "unresolved_supplement", "confidence": 0.8, "reason": "部分缓解但未彻底解决"}

用户回应：`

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
// 返回 (判定, 途径)；途径供日志审计。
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

// NewIntentClassifierFromModel 真实模型构造（models.defaults 客户端；三态分类
// 提示词见 classifyPrompt——业界分类最佳实践形态）。model nil 返回 nil（装配侧
// 降级兜底，与 NewGuidanceRuntime 同语义）。
func NewIntentClassifierFromModel(model *llm.Model) *IntentClassifier {
	if model == nil {
		return nil
	}
	return &IntentClassifier{invoke: func(ctx context.Context, prompt string) (string, error) {
		msg := llmschema.NewUserMessage(prompt)
		// 31.5y 审计收口（拍板升级）：三态判定 → Structured Outputs（enum
		// 枚举由 API 强制——三态永不越界）；llmjson 修复链保留兜底
		resp, err := model.Invoke(ctx, model_clients.NewMessagesParam(msg),
			model_clients.WithStructuredJSON("confirm_verdict", map[string]any{
				"type": "object",
				"properties": map[string]any{
					"intent": map[string]any{
						"type": "string",
						"enum": []string{"confirmed", "unresolved_supplement", "supplement_only"},
					},
					"confidence": map[string]any{"type": "number"},
					"reason":     map[string]any{"type": "string"},
				},
				"required":             []string{"intent", "confidence", "reason"},
				"additionalProperties": false,
			}))
		if err != nil {
			return "", err
		}
		if resp == nil {
			return "", fmt.Errorf("classify invoke: nil response")
		}
		return resp.Content.Text(), nil
	}}
}

// classify LLM 单次调用（超时/畸形/低置信/未知枚举 → error → 调用方兜底）。
// 双后端：invoke 缝（真实模型直调——classifyPrompt 完整提示词）优先，
// endpoint HTTP 形态（既有测试/外部分类服务）回退。
func (c *IntentClassifier) classify(ctx context.Context, text string) (diagstate.ConfirmAnswerKind, error) {
	cctx, cancel := context.WithTimeout(ctx, classifyTimeout)
	defer cancel()
	var raw string
	if c.invoke != nil {
		r, err := c.invoke(cctx, classifyPrompt+text)
		if err != nil {
			return "", err
		}
		raw = r
	} else {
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
		crJSON, _ := json.Marshal(cr)
		raw = string(crJSON)
	}
	return parseClassify(raw)
}

// parseClassify 分类结果解析（LLM 输出 JSON 容错：剥离 markdown 围栏/前后噪音）
func parseClassify(raw string) (diagstate.ConfirmAnswerKind, error) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	if i := strings.Index(raw, "{"); i > 0 {
		raw = raw[i:]
	}
	if j := strings.LastIndex(raw, "}"); j >= 0 && j+1 <= len(raw) {
		raw = raw[:j+1]
	}
	var cr classifyResponse
	if err := json.Unmarshal([]byte(raw), &cr); err != nil {
		return "", fmt.Errorf("classify output not JSON: %w", err)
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
