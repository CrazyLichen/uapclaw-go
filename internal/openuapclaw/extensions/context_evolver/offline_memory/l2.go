package offlinememory

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/output_parsers"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// L2ReflectionResult L2 成对协作反思结果。
// Python: l2.py:23 L2ReflectionResult
type L2ReflectionResult struct {
	// CorrelationNotes 对搭档的协作观察笔记（curated）
	CorrelationNotes string
	// Profile 本次 episode 支持的新画像观测（仅新增部分）
	Profile map[string]any
}

// ReflectPairOptions ReflectPair 的可选参数（对齐 Python keyword-only 参数）。
type ReflectPairOptions struct {
	// ReflectingRole 反思方角色
	ReflectingRole string
	// PartnerRole 搭档角色
	PartnerRole string
	// EvidenceBlock 二者之间的消息交换与任务事件证据
	EvidenceBlock string
	// ExistingNotes 已有的协作笔记（用于 curate）
	ExistingNotes string
	// Retries 重试次数，默认 3
	Retries int
}

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件标识
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 导出函数 ────────────────────────────

// ReflectPair 调用模型为一个 (reflecting_role, partner_role) 对生成
// curated correlation_notes 与 new-only profile observations。
// Python: l2.py:29 reflect_pair
func ReflectPair(ctx context.Context, model *llm.Model, opts ReflectPairOptions) (*L2ReflectionResult, error) {
	retries := opts.Retries
	if retries <= 0 {
		retries = 3
	}
	messages := model_clients.NewMessagesParam(
		llmschema.NewSystemMessage(L2SystemPrompt),
		llmschema.NewUserMessage(BuildL2UserPrompt(
			opts.ReflectingRole, opts.PartnerRole, opts.EvidenceBlock, opts.ExistingNotes,
		)),
	)
	parser := output_parsers.NewJsonOutputParser()
	var lastErr error
	for attempt := 0; attempt < retries; attempt++ {
		response, err := model.Invoke(ctx, messages)
		if err != nil {
			return nil, err
		}
		parsed, parseErr := parser.Parse(response)
		if parseErr == nil {
			result, valErr := validateL2Result(parsed)
			if valErr == nil {
				return result, nil
			}
			err = valErr
		} else {
			err = parseErr
		}
		lastErr = err
		logger.Warn(logComponent).
			Err(err).
			Int("attempt", attempt+1).
			Int("retries", retries).
			Msg("L2 reflection call failed")
	}
	return nil, exception.NewBaseError(
		exception.StatusToolchainEvolvingMemoryLlmGenerationExecutionError,
		exception.WithMsg(fmt.Sprintf("L2 reflection failed after %d attempts: %v", retries, lastErr)),
	)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validateL2Result 校验并构造 L2ReflectionResult（对齐 Pydantic model_validate）。
func validateL2Result(raw any) (*L2ReflectionResult, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("validation error: expected JSON object, got %T", raw)
	}
	result := &L2ReflectionResult{Profile: map[string]any{}}
	if v, exists := m["correlation_notes"]; exists && v != nil {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("validation error: correlation_notes must be string, got %T", v)
		}
		result.CorrelationNotes = s
	}
	if v, exists := m["profile"]; exists {
		if v == nil {
			return nil, fmt.Errorf("validation error: profile must be dict, got null")
		}
		p, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("validation error: profile must be dict, got %T", v)
		}
		result.Profile = p
	}
	return result, nil
}
