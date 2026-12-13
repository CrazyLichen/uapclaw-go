// Package guidance 判别式引导纯方法层（诊断工作流 31.4；原独立 GuidanceNode
// 并入 KBSearchNode 多向分支——spec 2026-11-30-domain31-31.4-guidance-design.md
// 决议 G-31-4-1，节点主体与检索接线 ⤴️31.5 kbsearch 子包）。
//
// 职责：候选渲染（强类型→分节 prompt 文本）+ LLM 调用（注入缝）+ 输出 schema
// 与 ask_user 卡载荷同构映射（薄校验钳制）+ 固定兜底卡 + 引导版归并
// （guidance_merge.go）。归并自治：不 import intent 子包任何归并/漏斗逻辑。
//
// 文件目录：
//
//	guidance/
//	├── doc.go               # 包文档
//	├── guidance.go          # RenderCandidatesPrompt/GenerateQuestions/FallbackQuestions/ClampQuestions
//	└── guidance_merge.go   # MergeGuidanceAnswers 引导版归并（按问绑定入 Extras/失配丢弃）
//
// 对应设计文档：docs/superpowers/specs/2026-11-30-domain31-31.4-guidance-design.md
package guidance

// ──────────────────────────── 导入 ────────────────────────────

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/llmjson"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	diagprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/prompts"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 常量 ────────────────────────────

// GuidanceRuntime 判别问题生成运行时（31.5 KBSearchNode 装配注入）。模型取
// config.yaml models.defaults（决议 G-31-4-3：节点内自取、不加 override 键）；
// invoke 缝 nil = 未装配 → GenerateQuestions 恒 error（调用方走兜底卡）。
type GuidanceRuntime struct {
	// invoke LLM 调用缝（构造期注入；真实 *llm.Model 由装配侧包一层传入，
	// intent 子包 FunnelRuntime.HintInvoker 同款先例——替身只允许落在注入缝上）
	invoke func(ctx context.Context, prompt string) (string, error)
}

// ──────────────────────────── 常量 ────────────────────────────
// guidancePrompt 判别式引导生成提示词（独立模板逐字管理，spec 31.4 §2.2）。
// 输出 schema 与 ask_user 卡载荷同构（interrupt helpers buildMultiQuestions
// 同款字段）——渲染给工单系统的就是 LLM 生成的内容，中间不允许会丢信息的转换层。
const guidancePrompt = `你是运维故障诊断助手。检索结果命中多个根因方向，需要生成判别式澄清问题帮助用户区分。只输出 JSON，不要输出其他内容。
输入给出：候选根因分布（类别/历史命中次数/区分性特征）、用户表象与组件、已有特征。
要求：
- 最多 4 个问题（questions 数组）
- 每个问题可带 options（label/value），无合适选项时 options 留空数组（用户自由输入）
- 问题应从各根因方向的区分性特征反推（如"偶发还是必现？""日志有无 X 关键字？"），带命中次数提示
输出 schema：{"questions": [{"question": "...", "options": [{"label": "...", "value": "..."}], "multi_select": false, "header": "..."}]}`

// guidanceMaxQuestions 判别卡问题上限（spec §2.2 钳制）
const guidanceMaxQuestions = 4

// logComponent 日志组件标识（诊断域统一 ComponentAgentCore）
const logComponent = logger.ComponentAgentCore

// lowConfidenceThreshold LLM 判别低置信兜底阈值（与 confirm.classify 同语义）
const lowConfidenceThreshold = 0.6

// ──────────────────────────── 全局变量 ────────────────────────────
// matchSymptomPrompt 表象认同判别提示词（31.6b 迁 diagnosis/prompts 模板包
// match_symptom_zh.md——workspace 覆盖目录同名替换，embed 兜底；业界分类最佳
// 实践：任务 + 互斥候选定义 + 严格 JSON 输出 + 无匹配语义；{symptoms}/{response}
// 调用期拼接）。
var matchSymptomPrompt = diagprompts.MustLoad("match_symptom_zh.md")

// MatchSymptom LLM 判别用户自由文本是否认同某候选表象（用户定稿 3：多表象
// 卡自由文本先 LLM 确认同意与否——同意→锁定该表象缩小根因范围；不同意→
// 答复进 Extras 重查过滤循环）。invoke 未装配 → 返回不匹配（调用方兜底）。
func (g *GuidanceRuntime) MatchSymptom(ctx context.Context, symptoms []string, text string) (string, error) {
	if g == nil || g.invoke == nil {
		return "", fmt.Errorf("guidance runtime not configured")
	}
	resp, err := g.invoke(ctx, renderMatchSymptom(symptoms, text))
	if err != nil {
		return "", err
	}
	return parseMatchSymptom(resp)
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewGuidanceRuntime 装配构造（models.defaults 客户端；vision_extractor 同款形态：
// 文本消息一次 Invoke）。model nil = 未装配（GenerateQuestions 恒 error）。
func NewGuidanceRuntime(model *llm.Model) *GuidanceRuntime {
	if model == nil {
		logger.Warn(logComponent).Msg("guidance runtime disabled: models.defaults not available")
		return &GuidanceRuntime{}
	}
	return &GuidanceRuntime{invoke: func(ctx context.Context, prompt string) (string, error) {
		msg := llmschema.NewUserMessage(prompt)
		// 31.5y 审计收口（拍板升级）：questions 为 JSON 输出 → Structured
		// Outputs（json_schema strict——schema 级约束比 json_object 更稳定）；
		// llmjson 修复链保留兜底
		resp, err := model.Invoke(ctx, model_clients.NewMessagesParam(msg),
			model_clients.WithStructuredJSON("guidance_questions", map[string]any{
				"type": "object",
				"properties": map[string]any{
					"questions": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"question":     map[string]any{"type": "string"},
								"multi_select": map[string]any{"type": "boolean"},
								"header":       map[string]any{"type": "string"},
								"options": map[string]any{
									"type": "array",
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"label": map[string]any{"type": "string"},
											"value": map[string]any{"type": "string"},
										},
										"required":             []string{"label", "value"},
										"additionalProperties": false,
									},
								},
							},
							"required":             []string{"question", "options", "multi_select", "header"},
							"additionalProperties": false,
						},
					},
				},
				"required":             []string{"questions"},
				"additionalProperties": false,
			}))
		if err != nil {
			return "", err
		}
		if resp == nil {
			return "", fmt.Errorf("guidance invoke: nil response")
		}
		return resp.Content.Text(), nil
	}}
}

// NewGuidanceRuntimeWithInvoke 注入缝构造（测试/装配；真实链路纪律：替身只落注入缝）。
func NewGuidanceRuntimeWithInvoke(fn func(ctx context.Context, prompt string) (string, error)) *GuidanceRuntime {
	return &GuidanceRuntime{invoke: fn}
}

// RenderCandidatesPrompt 强类型候选渲染为分节自然语言（禁 JSON 倾倒——原始 JSON
// 对 LLM 是噪音；业界语义路由"utterance 工程"：分节话术 + 明确输出 schema 说明）。
// 2026-12-06 收窄：component 形参退役（组件概念出 intent 链）。
func RenderCandidatesPrompt(cands []diagstate.RootCauseCandidate, symptom string, extras []string) string {
	var b strings.Builder
	b.WriteString(guidancePrompt)
	b.WriteString("\n\n候选根因分布（按历史案例聚类）：\n")
	for i, c := range cands {
		fmt.Fprintf(&b, "%d. %s", i+1, c.RootCause)
		if c.HitCount > 0 {
			fmt.Fprintf(&b, " —— 命中 %d 次", c.HitCount)
		}
		if len(c.Discriminative) > 0 {
			fmt.Fprintf(&b, "；区分性特征：%s", strings.Join(c.Discriminative, " / "))
		}
		b.WriteByte('\n')
	}
	if symptom != "" {
		fmt.Fprintf(&b, "\n表象：%s\n", symptom)
	}
	if len(extras) > 0 {
		fmt.Fprintf(&b, "已有特征：%s\n", strings.Join(extras, "；"))
	}
	return b.String()
}

// ClampQuestions 薄校验钳制：≤4 问、空 question 剔除、无 label option 剔除；
// 无 options 合法（自由补充问）。产出即 ask_user 卡载荷字段形态（导出供 31.5
// KBSearchNode 消费侧复用同一钳制）。
func ClampQuestions(raw []any) []map[string]any {
	qs := make([]map[string]any, 0, len(raw))
	for _, q := range raw {
		qm, ok := q.(map[string]any)
		if !ok {
			continue
		}
		question := strings.TrimSpace(asString(qm["question"]))
		if question == "" {
			continue
		}
		var opts []map[string]any
		if rawOpts, ok := qm["options"].([]any); ok {
			for _, o := range rawOpts {
				om, ok := o.(map[string]any)
				if !ok {
					continue
				}
				label := strings.TrimSpace(asString(om["label"]))
				if label == "" {
					continue
				}
				opts = append(opts, map[string]any{"label": label, "value": asString(om["value"])})
			}
		}
		qs = append(qs, map[string]any{
			"question":     question,
			"options":      opts,
			"multi_select": asBool(qm["multi_select"]),
			"header":       asString(qm["header"]),
		})
		if len(qs) >= guidanceMaxQuestions {
			break
		}
	}
	return qs
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// rootCauseDigest 根因分布摘要（结构化日志字段；候选歪/提示词歪的事后区分依据）
func rootCauseDigest(cands []diagstate.RootCauseCandidate) string {
	parts := make([]string, 0, len(cands))
	for _, c := range cands {
		parts = append(parts, fmt.Sprintf("%s×%d", c.RootCause, c.HitCount))
	}
	return strings.Join(parts, ", ")
}

// asString 值转字符串（nil 安全；转换语义委托公共 llmjson.ForceString——
// 对齐 Python _force_string，不子包私抄转换逻辑；nil→"" 是卡载荷契约，
// ForceString 对 nil 走 fmt.Sprint 会得 "<nil>"，故前置守卫）
func asString(v any) string {
	if v == nil {
		return ""
	}
	return llmjson.ForceString(v)
}

// asBool 值转 bool（非 bool 形态回落 false——卡默认单选）
func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

// renderMatchSymptom 判别提示词渲染（{symptoms}/{response} 槽调用期拼接）。
func renderMatchSymptom(symptoms []string, text string) string {
	return strings.ReplaceAll(
		strings.ReplaceAll(matchSymptomPrompt, "{symptoms}", strings.Join(symptoms, "\n")),
		"{response}", text)
}

// parseMatchSymptom 判别结果解析（LLM 输出 JSON 容错：剥离围栏/前后噪音）。
func parseMatchSymptom(resp string) (string, error) {
	raw := strings.TrimSpace(resp)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	if i := strings.Index(raw, "{"); i > 0 {
		raw = raw[i:]
	}
	if j := strings.LastIndex(raw, "}"); j >= 0 && j+1 <= len(raw) {
		raw = raw[:j+1]
	}
	var cr struct {
		Matched    string  `json:"matched"`
		Confidence float64 `json:"confidence"`
	}
	if err := json.Unmarshal([]byte(raw), &cr); err != nil {
		return "", fmt.Errorf("match symptom output not JSON: %w", err)
	}
	if cr.Confidence < lowConfidenceThreshold {
		return "", fmt.Errorf("low confidence %.2f", cr.Confidence)
	}
	return cr.Matched, nil
}
