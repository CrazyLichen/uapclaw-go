package config

import (
	"log"
	"os"
)

// GlobalEndpoint 全局检索端点配置（embedding/rerank 同构，spec 2026-12-05-domain31-31.5 §1.1）。
type GlobalEndpoint struct {
	// APIKey API 密钥
	APIKey string
	// BaseURL 服务端点地址
	BaseURL string
	// Model 模型名称
	Model string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// GetGlobalRerank 读取默认 config.yaml 顶层 rerank 段；缺段返回零值。
// 对齐 embed 段同款消费路径（task_memory 等），供 kbadmin 检索编排层回落使用。
func GetGlobalRerank() GlobalEndpoint {
	m, err := loadDefaultConfigMap()
	if err != nil {
		log.Printf("[config] 加载默认 config.yaml 失败: %v", err)
		return GlobalEndpoint{}
	}
	return globalEndpointFromMap(m, "rerank", "api_key", "base_url", "model")
}

// GetGlobalEmbed 读取默认 config.yaml 顶层 embed 段（键名带 embed_ 前缀）。
func GetGlobalEmbed() GlobalEndpoint {
	m, err := loadDefaultConfigMap()
	if err != nil {
		log.Printf("[config] 加载默认 config.yaml 失败: %v", err)
		return GlobalEndpoint{}
	}
	return globalEndpointFromMap(m, "embed", "embed_api_key", "embed_base_url", "embed_model")
}

// GetGlobalEmbedFromEnv 环境变量兜底读取 embed 三项（EMBED_API_KEY/EMBED_API_BASE/EMBED_MODEL），
// config.yaml 缺段时使用（部署以 env 注入为常态，见 resources/config.yaml 注释）。
func GetGlobalEmbedFromEnv() GlobalEndpoint {
	return GlobalEndpoint{
		APIKey:  os.Getenv("EMBED_API_KEY"),
		BaseURL: os.Getenv("EMBED_API_BASE"),
		Model:   os.Getenv("EMBED_MODEL"),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// globalEndpointFromMap 从 config map 指定段解析三项字符串；段缺/值非字符串按空处理。
func globalEndpointFromMap(m map[string]any, section, keyAPI, keyURL, keyModel string) GlobalEndpoint {
	sec, _ := m[section].(map[string]any)
	if sec == nil {
		return GlobalEndpoint{}
	}
	return GlobalEndpoint{
		APIKey:  mapString(sec, keyAPI),
		BaseURL: mapString(sec, keyURL),
		Model:   mapString(sec, keyModel),
	}
}

// mapString 取 map 中的字符串值；非字符串（含 nil）返回空。
func mapString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// GetKBAnswerImageLimit 检索回答附图上限（config.yaml 顶层 kb.answer_image_limit；
// 默认 3 对齐 WeKnora MaxContextImages，ark 等 endpoint 有每请求图片数上限时
// 显式配置降低）。非法/缺省值回落 3；下限钳 1。
func GetKBAnswerImageLimit() int {
	m, err := loadDefaultConfigMap()
	if err != nil {
		return 3
	}
	sec, _ := m["kb"].(map[string]any)
	if sec == nil {
		return 3
	}
	v, _ := sec["answer_image_limit"].(int)
	if v == 0 {
		if f, ok := sec["answer_image_limit"].(float64); ok {
			v = int(f)
		}
	}
	if v < 1 {
		return 3
	}
	return v
}
