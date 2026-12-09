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
	diagprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/prompts"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

const logComponentSettle = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

// extractPrompt 摘要五项抽取提示词（spec 31.8 决议 6：一次 LLM 调用五项输出；
// 31.6b 迁 diagnosis/prompts 模板包 settle_extract_zh.md——workspace 覆盖目录
// 同名替换，embed 兜底；triples 由模型按结论内容自行取舍——business 无根因时
// 可能只产方案/影响边，决议 3"产出边由内容决定"。
// 2026-12-16 真模型实测加固（deepseek-v4-1-flash 偶发省略 steps 键）：steps 必填
// 不可省略。同日拍板：JSON 输出约束走 response_format 协议级结构化输出（见
// NewExtractRuntime），提示词不再承担格式强制（仅保留五键 schema 描述））。
var extractPrompt = diagprompts.MustLoad("settle_extract_zh.md")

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
	// Triples 三元组边（metadata 由 archive 层补 doc_id/hit_count/类型枚举）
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
	// 结论参照段：仅拼非空字段（2026-12-17 修复——裸"根因："空标签误导模型
	// 输出空 root_cause_brief；根因信号本就在 Solution 渲染文本的"根因"段
	// 里，参照段重复空标签反而压制提取。模板侧同步放开"从正文归纳根因"）
	prompt := extractPrompt + caseText + "\n\n结论（根因/排查方法/解决步骤供抽取参照）：\n" +
		conclusionRef("根因：", conclusion.RootCause) +
		conclusionRef("排查方法：", conclusion.Troubleshooting) +
		conclusionRef("解决步骤：", conclusion.Solution)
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

// conclusionRef 参照段单行组装（值为空跳过——不产裸标签行，BuildCaseText.add 同语义）
func conclusionRef(label, value string) string {
	if t := strings.TrimSpace(value); t != "" {
		return label + t + "\n"
	}
	return ""
}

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
