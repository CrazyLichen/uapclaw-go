package kbadmin

// llm_assembly 30.3 caption 视觉 LLM 装配。
// 复用平台既有默认模型装配路径（与 sweeper/evolution_rails 同款：
// config.GetDefaultModels → ModelClientConfig 反序列化 → llm.NewModel），
// 不新造装配面。无可用模型 → (nil, nil)：captioner 禁用态软失败，
// 解析不阻塞（spec §6 拍板）。

import (
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// defaultModelsHook 默认模型条目读取钩子（生产恒为 config.GetDefaultModels(nil)；
// 测试经测试助手替换——对齐 enhanceLLMHook 先例，不做 Set 函数直改包级变量）
var defaultModelsHook = func() []map[string]any { return config.GetDefaultModels(nil) }

// resolveVisionLLM 从平台默认模型配置解析视觉 LLM 客户端（caption 用）。
// override 为文档级图像描述覆盖（31.5m）：nil = 自动（首条默认模型）；
// Enabled=false 调用方（parseStep）短路不进本函数；Model 非 nil 按三级匹配
// 选条目（未命中 Warn 后回落首条）。装配失败 Warn 日志 + 返回 nil
// （captioner 禁用态），不阻塞解析。
func resolveVisionLLM(override *DocImageCaptionOverride) *llm.Model {
	if override != nil && !override.Enabled {
		return nil
	}
	// Python: from jiuwenswarm.common.config import get_default_models
	entries := filterUsableModelEntries(defaultModelsHook())
	if len(entries) == 0 {
		logger.Warn(logComponent).Msg("no usable default models, image caption disabled")
		return nil
	}
	// supports_vision 过滤（2026-12-14 用户拍板）：显式声明支持的条目优先——
	// 文本模型生成的 caption 是无语义占位描述（32MB 开局指导书 298 图实测）。
	// 全仓无显式 true → Warn 回落原 entries 口径（宽松选型，与回答链看图的
	// 严格门控口径区分，见 spec 已知偏差 D4）。
	if vision := filterVisionCapableEntries(entries); len(vision) > 0 {
		entries = vision
	} else {
		logger.Warn(logComponent).
			Msg("no explicit supports_vision model entry, caption fallback to first default")
	}

	entry := entries[0]
	if override != nil && override.Model != "" {
		if picked := pickModelEntry(entries, override.Model); picked != nil {
			entry = picked
		} else {
			logger.Warn(logComponent).Str("model", override.Model).
				Msg("caption vision model not matched, fallback to first default")
		}
	}
	// Python: mcc = entry.get("model_client_config", {})
	mcc, _ := entry["model_client_config"].(map[string]any)
	if mcc == nil {
		mcc = map[string]any{}
	}
	// Python: model_name = mcc.get("model_name", "")（装配挪入 assembleModelClient）

	// ModelClientConfig 反序列化与默认值回退段已抽为 assembleModelClient（30.4
	// 与 resolveEnhanceLLM 共用，行为零变化）
	m := assembleModelClient(mcc)
	if m == nil {
		logger.Warn(logComponent).
			Msg("vision LLM assembly failed, image caption disabled")
	}
	return m
}

// pickModelEntry enhance_model 三级匹配（spec §5）：alias → model_name →
// is_default 条目（无显式默认取第一个）。匹配不到返回 nil。
func pickModelEntry(entries []map[string]any, enhanceModel string) map[string]any {
	if enhanceModel != "" {
		for _, e := range entries { // ① alias
			if alias, _ := e["alias"].(string); alias != "" && alias == enhanceModel {
				return e
			}
		}
		for _, e := range entries { // ② model_name
			if mcc, ok := e["model_client_config"].(map[string]any); ok {
				if name, _ := mcc["model_name"].(string); name != "" && name == enhanceModel {
					return e
				}
			}
		}
	}
	for _, e := range entries { // ③ is_default
		if b, _ := e["is_default"].(bool); b {
			return e
		}
	}
	if len(entries) > 0 {
		return entries[0]
	}
	return nil
}

// assembleModelClient 从条目的 model_client_config 装配 llm.Model
// （30.4 从 resolveVisionLLM 抽取共用；行为零变化）。
// ModelClientConfig 自定义 UnmarshalJSON，支持 known/extra 字段拆分；
// 回退默认值（对齐 sweeper 装配先例）。失败返回 nil。
func assembleModelClient(mcc map[string]any) *llm.Model {
	var clientConfig llmschema.ModelClientConfig
	if mccData, err := json.Marshal(mcc); err == nil {
		if err := json.Unmarshal(mccData, &clientConfig); err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("ModelClientConfig deserialization failed, LLM disabled")
			return nil
		}
	}
	if clientConfig.ClientProvider == "" {
		clientConfig.ClientProvider = "OpenAI"
	}
	if clientConfig.Timeout <= 0 {
		clientConfig.Timeout = 60.0
	}
	if clientConfig.MaxRetries <= 0 {
		clientConfig.MaxRetries = 3
	}
	if clientConfig.ClientID == "" {
		clientConfig.ClientID = uuid.New().String()
	}
	modelName, _ := mcc["model_name"].(string)
	modelConfig := llmschema.NewModelRequestConfig(
		llmschema.WithModelName(modelName),
	)
	model, err := llm.NewModel(&clientConfig, modelConfig)
	if err != nil {
		logger.Warn(logComponent).Err(err).
			Str("model_name", modelName).
			Msg("LLM assembly failed")
		return nil
	}
	return model
}

// resolveEnhanceLLM 按 KB config.enhance_model 装配文本对话 LLM（30.4）。
// 返回 (nil, "") 表示装配失败：enhance 三子项软降级 failed（spec §5）。
// 第二返回值为命中路径日志锚点：alias / model_name / fallback / none。
func resolveEnhanceLLM(enhanceModel string) (*llm.Model, string) {
	// 31.5v 修复③：先过滤占位/空条目再选型——出厂模板 models.defaults 常带
	// ${API_BASE} 类占位符（env 未注入解析为空或沿用 example.com 示例值），
	// 原逻辑直接选中装配出打占位域名的客户端（HTTP 405 Example Domain 类
	// 故障）。web UI 配置的真实条目与占位条目同存于 models.defaults，过滤后
	// pickModelEntry 自然选中真实条目（与主对话模型同源），消除双真相源错位。
	entries := filterUsableModelEntries(config.GetDefaultModels(nil))
	if len(entries) == 0 {
		logger.Warn(logComponent).Msg("no usable default models (placeholder/empty entries), kb enhance disabled")
		return nil, "none"
	}
	entry := pickModelEntry(entries, enhanceModel)
	if entry == nil {
		return nil, "none"
	}
	// 命中路径判定（日志锚点）：按选中条目实际命中的键回判
	match := "fallback"
	if enhanceModel != "" {
		if alias, _ := entry["alias"].(string); alias != "" && alias == enhanceModel {
			match = "alias"
		} else if mcc0, ok := entry["model_client_config"].(map[string]any); ok {
			if name, _ := mcc0["model_name"].(string); name != "" && name == enhanceModel {
				match = "model_name"
			}
		}
	}
	mcc, _ := entry["model_client_config"].(map[string]any)
	if mcc == nil {
		mcc = map[string]any{}
	}
	m := assembleModelClient(mcc)
	if m == nil {
		return nil, match
	}
	modelName, _ := mcc["model_name"].(string)
	logger.Info(logComponent).Str("model_name", modelName).Str("match", match).
		Msg("kb enhance LLM resolved")
	return m, match
}

// filterUsableModelEntries 过滤不可用模型条目（31.5v 修复③）：model_client_config
// 缺失、api_base/model_name 为空或仍含未解析占位符（${VAR}）的条目跳过并记
// Warn——这类条目装配出的客户端会把请求打到占位域名（example.com 类 405）或
// 空端点。过滤后剩余真实条目交 pickModelEntry 三级匹配。
func filterUsableModelEntries(entries []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		mcc, _ := e["model_client_config"].(map[string]any)
		base, _ := mcc["api_base"].(string)
		name, _ := mcc["model_name"].(string)
		if !isUnresolvedModelValue(base) && !isUnresolvedModelValue(name) {
			out = append(out, e)
			continue
		}
		logger.Warn(logComponent).
			Str("model_name", name).
			Str("api_base", base).
			Msg("skip unusable default model entry (placeholder/empty api_base or model_name)")
	}
	return out
}

// isUnresolvedModelValue 模型配置值是否为空/未解析占位符（${VAR} 形式——
// env 未注入时 ResolveEnvVars 替换为空串，残留字面量视为未解析）。
func isUnresolvedModelValue(v string) bool {
	t := strings.TrimSpace(v)
	return t == "" || strings.Contains(t, "${")
}

// filterVisionCapableEntries 过滤出显式声明 supports_vision=true 的条目。
// supports_vision 经 llmschema.ModelClientConfig 反序列化判定（json tag 单
// 事实源，对齐 harness/rails ModelSupportsVision 字段读取；kbadmin 不 import
// harness，避免依赖倒挂）。未声明（nil）/false 的条目跳过。
func filterVisionCapableEntries(entries []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		var cfg llmschema.ModelClientConfig
		if mcc, ok := e["model_client_config"].(map[string]any); ok {
			if data, err := json.Marshal(mcc); err == nil {
				_ = json.Unmarshal(data, &cfg)
			}
		}
		if cfg.SupportsVision != nil && *cfg.SupportsVision {
			out = append(out, e)
		}
	}
	return out
}
