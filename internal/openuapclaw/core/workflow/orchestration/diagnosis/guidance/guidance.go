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
)

// ──────────────────────────── 常量 ────────────────────────────
// logComponent 日志组件标识（诊断域统一 ComponentAgentCore）
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 结构体 ────────────────────────────

// GuidanceRuntime 判别问题生成运行时（31.5 KBSearchNode 装配注入）。模型取
// config.yaml models.defaults（决议 G-31-4-3：节点内自取、不加 override 键）；
// invoke 缝 nil = 未装配 → MatchSymptom 恒 error（kbsearch 走不匹配重查分支）。
type GuidanceRuntime struct {
	// invoke LLM 调用缝（构造期注入；真实 *llm.Model 由装配侧包一层传入，
	// intent 子包 FunnelRuntime.HintInvoker 同款先例——替身只允许落在注入缝上）
	invoke func(ctx context.Context, prompt string) (string, error)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGuidanceRuntime 装配构造（models.defaults 客户端；vision_extractor 同款形态：
// 文本消息一次 Invoke）。model nil = 未装配（MatchSymptom 恒 error）。
func NewGuidanceRuntime(model *llm.Model) *GuidanceRuntime {
	if model == nil {
		logger.Warn(logComponent).Msg("guidance runtime disabled: models.defaults not available")
		return &GuidanceRuntime{}
	}
	return &GuidanceRuntime{invoke: func(ctx context.Context, prompt string) (string, error) {
		msg := llmschema.NewUserMessage(prompt)
		// 31.6b 修订：invoke 为共用缝——历史绑定的 questions StructuredJSON
		// schema 属已删 GenerateQuestions 死链路，且会强制 MatchSymptom 输出
		// 变形（表象自由文本判别恒失败），回归纯文本 Invoke；match_symptom
		// 解析走 parseMatchSymptom 宽松容错。
		resp, err := model.Invoke(ctx, model_clients.NewMessagesParam(msg))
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

// ──────────────────────────── 非导出函数 ────────────────────────────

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

// lowConfidenceThreshold LLM 判别低置信兜底阈值（与 confirm.classify 同语义）
const lowConfidenceThreshold = 0.6

// matchSymptomPrompt 表象认同判别提示词（31.6b 迁 diagnosis/prompts 模板包
// match_symptom_zh.md——文本逐字不变；业界分类最佳实践：任务 + 互斥候选定义
// + 严格 JSON 输出 + 无匹配语义。含 %s 占位与"用户回应："拼接锚，调用侧拼接不变）。
var matchSymptomPrompt = diagprompts.MustLoad("match_symptom_zh.md")

// MatchSymptom LLM 判别用户自由文本是否认同某候选表象（用户定稿 3：多表象
// 卡自由文本先 LLM 确认同意与否——同意→锁定该表象缩小根因范围；不同意→
// 答复进 Extras 重查过滤循环）。invoke 未装配 → 返回不匹配（调用方兜底）。
func (g *GuidanceRuntime) MatchSymptom(ctx context.Context, symptoms []string, text string) (string, error) {
	if g == nil || g.invoke == nil {
		return "", fmt.Errorf("guidance runtime not configured")
	}
	resp, err := g.invoke(ctx, fmt.Sprintf(matchSymptomPrompt,
		strings.Join(symptoms, "\n"), text))
	if err != nil {
		return "", err
	}
	return parseMatchSymptom(resp)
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
