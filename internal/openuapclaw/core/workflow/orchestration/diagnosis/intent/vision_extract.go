package intent

// ──────────────────────────── 导入 ────────────────────────────

import (
	"context"
	"encoding/base64"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"os"

	"github.com/uapclaw/uapclaw-go/internal/common/llmjson"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 常量 ────────────────────────────

// visionExtractPrompt 视觉现象特征抽取提示词（独立模板逐字管理，spec 31.3 §3；
// 业界实践：固定 JSON 要素 schema 输出，识别不到返回空值不硬凑）。
const visionExtractPrompt = `你是运维故障诊断助手。分析这张截图，抽取故障诊断要素，只输出 JSON，不要输出其他内容。
JSON 字段（识别不到的要素返回空值/空数组，不要编造）：
- error_code: 错误码或错误标识（HTTP 状态码/业务错误码/弹窗错误号），字符串
- error_messages: 错误消息原文列表（弹窗/日志行文本，含时间戳），字符串数组
- stack_snippets: 堆栈关键帧列表（如 Caused by: 行、调用栈关键帧），字符串数组
- ui_state: 界面状态描述（当前页面/弹窗/红色告警等标识），字符串
- timestamps: 图中可见的时间戳列表，字符串数组
输出示例：{"error_code": "500", "error_messages": ["timeout"], "stack_snippets": [], "ui_state": "红色告警", "timestamps": []}`

// VisionJSONSchema 视觉抽取输出 schema（llmjson.SchemaRepair 校正依据）
var VisionJSONSchema = map[string]llmjson.SchemaFieldType{
	"error_code":     llmjson.FieldString,
	"error_messages": llmjson.FieldList,
	"stack_snippets": llmjson.FieldList,
	"ui_state":       llmjson.FieldString,
	"timestamps":     llmjson.FieldList,
}

// ──────────────────────────── 结构体 ────────────────────────────

// VisionExtractor 图片附件现象特征抽取器（models.vision 直调，captioner 同款形态：
// 读落盘 Path → base64 → ContentPart{image_url} 一次 Invoke；spec 31.3 §3 第 3 条）。
// 装配侧（31.9）从 config.yaml models.vision 构造 *llm.Model 传入；
// DedicatedMultimodalModelConfigured("vision") 未配置 → 传 nil → 本类降级跳过。
type VisionExtractor struct {
	// visionModel models.vision 构造的多模态模型客户端；nil = 未配置（降级跳过）
	visionModel *llm.Model
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewVisionExtractor 构造；visionModel 为 nil 时 ExtractImages 恒返回空 Findings + Warn。
func NewVisionExtractor(visionModel *llm.Model) *VisionExtractor {
	if visionModel == nil {
		logger.Warn(logComponent).Msg("vision extractor disabled: models.vision not configured")
	}
	return &VisionExtractor{visionModel: visionModel}
}

// ExtractImages 逐图抽取现象特征：单图解析失败 Warn 跳过不中断其余图；
// 多图结果经 MergeVisionFindings 合并去重（provenance=全部来源文件名）。
// 仅 Kind=image 附件参与（调用方已过滤；本函数对非 image 附件跳过）。
func (v *VisionExtractor) ExtractImages(ctx context.Context, attachments []diagstate.ProblemAttachment) (diagstate.MachineFindings, error) {
	if v.visionModel == nil {
		logger.Warn(logComponent).Msg("vision extraction skipped: no vision model")
		return diagstate.MachineFindings{}, nil
	}
	var perImage []map[string]any
	var sources []string
	for _, att := range attachments {
		if att.Kind != "image" {
			continue
		}
		parsed := v.extractOne(ctx, att)
		if parsed != nil {
			perImage = append(perImage, parsed)
		}
		sources = append(sources, att.Filename)
	}
	return MergeVisionFindings(perImage, sources), nil
}

// MergeVisionFindings 多图结构化结果合并去重（同错误码/消息/堆栈算一条），
// Sources 汇总全部来源文件名（provenance，业界实践：输出带证据来源）。
func MergeVisionFindings(perImage []map[string]any, sources []string) diagstate.MachineFindings {
	mf := diagstate.MachineFindings{Sources: sources}
	seen := map[string]bool{}
	addUnique := func(slice *[]string, val string) {
		if val == "" || seen[val] {
			return
		}
		seen[val] = true
		*slice = append(*slice, val)
	}
	for _, m := range perImage {
		if m == nil {
			continue
		}
		addUnique(&mf.ErrorCodes, asString(m["error_code"]))
		for _, msg := range asStringSlice(m["error_messages"]) {
			addUnique(&mf.Messages, msg)
		}
		for _, s := range asStringSlice(m["stack_snippets"]) {
			addUnique(&mf.StackSnippets, s)
		}
		if mf.UIState == "" {
			mf.UIState = asString(m["ui_state"])
		}
		// timestamps 并入 Messages（时间戳属错误消息原文的一部分，查询合成同段）
		for _, ts := range asStringSlice(m["timestamps"]) {
			addUnique(&mf.Messages, ts)
		}
	}
	return mf
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// extractOne 单图抽取：读文件 → base64 → 多模态消息 Invoke → llmjson 修复链。
// 任一步失败 → Warn + nil（软失败，spec §3：识别不到不硬凑）。
func (v *VisionExtractor) extractOne(ctx context.Context, att diagstate.ProblemAttachment) map[string]any {
	logger.Info(logComponent).Str("filename", att.Filename).Str("path", att.Path).Msg("calling vision model for symptom extraction")
	imageBytes, err := os.ReadFile(att.Path)
	if err != nil {
		logger.Warn(logComponent).Str("path", att.Path).Err(err).Msg("vision extraction read file failed")
		return nil
	}
	imageB64 := base64.StdEncoding.EncodeToString(imageBytes)
	// captioner.go 同款多模态消息：text 提示词 + image_url data URI
	mimeType := att.MimeType
	if mimeType == "" {
		mimeType = "image/png"
	}
	msg := llmschema.NewUserMessage("", llmschema.WithMultiModalContent(
		llmschema.ContentPart{Type: "text", Text: visionExtractPrompt},
		llmschema.ContentPart{Type: "image_url", ImageURL: &llmschema.ImageURL{
			URL: "data:" + mimeType + ";base64," + imageB64,
		}},
	))
	// 31.5y 审计收口（拍板升级）：VisionJSONSchema → Structured Outputs
	resp, err := v.visionModel.Invoke(ctx, model_clients.NewMessagesParam(msg),
		model_clients.WithStructuredJSON("vision_extract", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"error_code":     map[string]any{"type": "string"},
				"error_messages": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"stack_snippets": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"ui_state":       map[string]any{"type": "string"},
			},
			"required":             []string{"error_code", "error_messages", "stack_snippets", "ui_state"},
			"additionalProperties": false,
		}))
	if err != nil {
		logger.Warn(logComponent).Str("filename", att.Filename).Err(err).Msg("vision extraction invoke failed")
		return nil
	}
	if resp == nil {
		return nil
	}
	// 修复链：ExtractJSON → ParseLLMJSON（Unmarshal 失败走 json-repair）→ SchemaRepair
	m, ok := llmjson.ParseLLMJSON(llmjson.ExtractJSON(resp.Content.Text()))
	if !ok {
		logger.Warn(logComponent).Str("filename", att.Filename).Msg("vision output not parseable after repair, skipping")
		return nil
	}
	return llmjson.SchemaRepair(m, VisionJSONSchema)
}

// asString 值转字符串（nil 安全；转换语义委托公共 llmjson.ForceString——
// 对齐 Python _force_string，不子包私抄转换逻辑；nil→"" 为视觉抽取契约，
// ForceString 对 nil 走 fmt.Sprint 会得 "<nil>"，故前置守卫）
func asString(v any) string {
	if v == nil {
		return ""
	}
	return llmjson.ForceString(v)
}

// asStringSlice 值转字符串列表（元素非字符串 fmt 化，nil 丢弃）
func asStringSlice(v any) []string {
	l, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l))
	for _, item := range l {
		s, ok := item.(string)
		if !ok {
			if item != nil {
				s = llmjson.ForceString(item)
			} else {
				continue
			}
		}
		out = append(out, s)
	}
	return out
}
