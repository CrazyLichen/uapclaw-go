package settle

import (
	"context"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/llmjson"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

const logComponentSettle = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

// extractPrompt 摘要五项抽取提示词（spec 31.8 决议 6：一次 LLM 调用五项输出；
// 逐字管理常量；triples 由模型按结论内容自行取舍——business 无根因时可能只产
// 方案/影响边，决议 3"产出边由内容决定"）。
// 2026-12-16 真模型实测加固（deepseek-v4-1-flash 偶发省略 steps 键）：steps 必填
// 不可省略。同日拍板：JSON 输出约束走 response_format 协议级结构化输出（见
// NewExtractRuntime），提示词不再承担格式强制（仅保留五键 schema 描述）。
const extractPrompt = `你是工单问题沉淀助手。请从下面的案例正文中抽取以下六项。六个键都必须存在，不可省略：
{"symptom_brief":"表象摘要：精简规范化表述（用于库内去重比对，≤30字）","root_cause_brief":"根因摘要：精简规范化根因类别名（结论未含根因时留空串）","component":"归属组件（正文可判时填，否则空串）","steps":["排查检查点1-3条：怎么确认/排除该根因，每条一句话，必填不可省略——即使正文未明示根因，也给验证或排除步骤"],"questions":["面向检索的自然语言问题2-3条：用户会用什么说法查到这个案例（口语化同义问法，不含案例原文照抄）"],"triples":[{"subject":"表象","predicate":"归类","object":"根因"},{"subject":"根因","predicate":"方案","object":"方案摘要"},{"subject":"根因","predicate":"影响","object":"组件"}]}
谓词仅允许：归类/方案/影响。表象摘要与根因摘要用规范化短语（同义不同措辞应取通用说法）。 questions 按 WeKnora generate_questions 口径（D-31.5y-1：案例链自有扩展）。

案例正文：
`

// ──────────────────────────── 结构体 ────────────────────────────

// ExtractOut 摘要五项抽取输出（spec 31.8 决议 6）。
type ExtractOut struct {
	// SymptomBrief 表象摘要（判重聚合、metadata、实体归一比对介质——决议 8）
	SymptomBrief string
	// RootCauseBrief 根因摘要（business 无根因时为空）
	RootCauseBrief string
	// Component 组件提取
	Component string
	// Steps 排查检查点 1-3 条（metadata.discriminative，31.5b 判定树素材）
	Steps []string
	// Triples 三元组边（metadata 由 archive 层补 case_doc_id/hit_count/类型枚举）
	Triples []common.Triple
	// Questions 检索问题 2-3 条（31.5y 问题提取——gq 台账/向量行素材；
	// 降级路径由 SymptomBrief 确定性派生）
	Questions []string
}

// ExtractRuntime 抽取运行时（invoke 缝形态与 GuidanceRuntime 同款：真实 *llm.Model
// 由装配侧包一层；替身只允许落在注入缝上——真实链纪律）。
type ExtractRuntime struct {
	// invoke LLM 调用缝（nil = 未装配 → Extract 恒 error，调用方走降级归档）
	invoke func(ctx context.Context, prompt string) (string, error)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewExtractRuntime 装配构造（文本消息一次 Invoke，guidance 同款形态）。
// 2026-12-16 拍板：结构化抽取走 response_format（OpenAI json_object——协议级
// 约束，不依赖提示词格式要求——prompt 约束不稳定）；llmjson 修复链保留作兜底。
func NewExtractRuntime(model *llm.Model) *ExtractRuntime {
	if model == nil {
		logger.Warn(logComponentSettle).Msg("extract runtime disabled: models.defaults not available")
		return &ExtractRuntime{}
	}
	return &ExtractRuntime{invoke: func(ctx context.Context, prompt string) (string, error) {
		msg := llmschema.NewUserMessage(prompt)
		// 31.5y 审计收口（拍板升级）：六项抽取 → Structured Outputs
		resp, err := model.Invoke(ctx, model_clients.NewMessagesParam(msg),
			model_clients.WithStructuredJSON("settle_extract", map[string]any{
				"type": "object",
				"properties": map[string]any{
					"symptom_brief":    map[string]any{"type": "string"},
					"root_cause_brief": map[string]any{"type": "string"},
					"component":        map[string]any{"type": "string"},
					"steps":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"questions":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"triples": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"subject":   map[string]any{"type": "string"},
								"predicate": map[string]any{"type": "string", "enum": []string{"归类", "方案", "影响"}},
								"object":    map[string]any{"type": "string"},
							},
							"required":             []string{"subject", "predicate", "object"},
							"additionalProperties": false,
						},
					},
				},
				"required":             []string{"symptom_brief", "root_cause_brief", "component", "steps", "questions", "triples"},
				"additionalProperties": false,
			}))
		if err != nil {
			return "", err
		}
		if resp == nil {
			return "", fmt.Errorf("extract invoke: nil response")
		}
		return resp.Content.Text(), nil
	}}
}

// NewExtractRuntimeWithInvoke 注入缝构造（测试/装配）。
func NewExtractRuntimeWithInvoke(fn func(ctx context.Context, prompt string) (string, error)) *ExtractRuntime {
	return &ExtractRuntime{invoke: fn}
}

// ExtractFive 一次 LLM 调用产出五项（输入=案例正文+结论；排查凭据不入参——决议 6）。
// 解析走 llmjson 修复链（ParseComponentHint 同款）；LLM 失败如实上抛——降级归档
// 由调用方（settle_archive）处置（spec §5.4）。
func (r *ExtractRuntime) ExtractFive(ctx context.Context, caseText string,
	conclusion diagstate.DiagnosisConclusion) (*ExtractOut, error) {
	if r == nil || r.invoke == nil {
		return nil, fmt.Errorf("extract runtime disabled")
	}
	prompt := extractPrompt + caseText +
		"\n\n结论（根因/排查方法/解决步骤供抽取参照）：\n根因：" + conclusion.RootCause +
		"\n排查方法：" + conclusion.Troubleshooting +
		"\n解决步骤：" + conclusion.Solution
	out, err := r.invoke(ctx, prompt)
	if err != nil {
		logger.Error(logComponentSettle).Err(err).
			Str("event_type", "LLM_CALL_ERROR").
			Str("method", "ExtractFive").
			Msg("settle extract invoke failed")
		return nil, err
	}
	parsed, err := parseExtractOut(out)
	if err != nil {
		logger.Error(logComponentSettle).Err(err).
			Str("event_type", "LLM_CALL_ERROR").
			Str("method", "ExtractFive").
			Msg("settle extract parse failed")
		return nil, err
	}
	return parsed, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseExtractOut LLM 输出 → 五项结构（llmjson 修复链；triples 逐条校验谓词白名单）
func parseExtractOut(modelOutput string) (*ExtractOut, error) {
	m, ok := llmjson.ParseLLMJSON(llmjson.ExtractJSON(modelOutput))
	if !ok {
		return nil, fmt.Errorf("extract output not valid JSON")
	}
	repaired := llmjson.SchemaRepair(m, map[string]llmjson.SchemaFieldType{
		"symptom_brief":    llmjson.FieldString,
		"root_cause_brief": llmjson.FieldString,
		"component":        llmjson.FieldString,
		"steps":            llmjson.FieldList,
		"questions":        llmjson.FieldList,
	})
	out := &ExtractOut{
		SymptomBrief:   strings.TrimSpace(repaired["symptom_brief"].(string)),
		RootCauseBrief: strings.TrimSpace(repaired["root_cause_brief"].(string)),
		Component:      strings.TrimSpace(repaired["component"].(string)),
		Steps:          toStringSlice(repaired["steps"]),
		Questions:      toStringSlice(repaired["questions"]),
	}
	// triples：数组逐条取 subject/predicate/object（宽松解析，坏条目跳过）
	if arr, ok := m["triples"].([]any); ok {
		for _, item := range arr {
			tr, ok := item.(map[string]any)
			if !ok {
				continue
			}
			p := stringOf(tr["predicate"])
			if p != "归类" && p != "方案" && p != "影响" {
				continue // 谓词白名单外跳过（主 spec §5.3 合法边表）
			}
			s, o := stringOf(tr["subject"]), stringOf(tr["object"])
			if s == "" || o == "" {
				continue
			}
			out.Triples = append(out.Triples, common.Triple{
				Subject: s, Predicate: p, Object: o,
				Metadata: map[string]any{},
			})
		}
	}
	logger.Info(logComponentSettle).
		Int("raw_len", len(modelOutput)).
		Int("steps_count", len(out.Steps)).
		Int("questions_count", len(out.Questions)).
		Int("triples_count", len(out.Triples)).
		Str("symptom_brief", out.SymptomBrief).
		Str("root_cause_brief", out.RootCauseBrief).
		Msg("settle extract parsed")
	return out, nil
}

// stringOf any → string 安全提取
func stringOf(v any) string { s, _ := v.(string); return s }

// toStringSlice any → []string 安全提取
func toStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s := stringOf(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}
