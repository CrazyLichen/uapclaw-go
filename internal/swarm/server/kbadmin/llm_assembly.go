package kbadmin

// llm_assembly 30.3 caption 视觉 LLM 装配。
// 复用平台既有默认模型装配路径（与 sweeper/evolution_rails 同款：
// config.GetDefaultModels → ModelClientConfig 反序列化 → llm.NewModel），
// 不新造装配面。无可用模型 → (nil, nil)：captioner 禁用态软失败，
// 解析不阻塞（spec §6 拍板）。

import (
	"encoding/json"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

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
	entries := config.GetDefaultModels(nil)
	if len(entries) == 0 {
		logger.Warn(logComponent).Msg("no default models configured, image caption disabled")
		return nil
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
	entries := config.GetDefaultModels(nil)
	if len(entries) == 0 {
		logger.Warn(logComponent).Msg("no default models configured, kb enhance disabled")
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
