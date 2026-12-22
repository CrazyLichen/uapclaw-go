package symphony

// llm.go LLM 配置与请求级绑定（一比一对齐 llm.py:27-325 与 502-536 身份哈希段；
// 327-606 用量/probe/observer 见 llm_usage.go——偏差 新-c 分段）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// ──────────────────────────── 常量 ────────────────────────────

// LLMIdentitySchemaVersion 身份哈希 schema 版本（对齐 llm.py LLM_IDENTITY_SCHEMA_VERSION）。
const LLMIdentitySchemaVersion = "JiuwenSwarm-llm-identity-v1"

// ──────────────────────────── 结构体 ────────────────────────────

// LLMConfig 由 JiuwenSwarm 模型设置解析出的 LLM 对话配置（对齐 llm.py:45 LLMConfig）。
type LLMConfig struct {
	// Model 模型名
	Model string
	// ModelClientConfig 客户端配置
	ModelClientConfig map[string]any
	// ModelConfigObj 请求配置
	ModelConfigObj map[string]any
	// Temperature 采样温度（nil=未设）
	Temperature *float64
	// TopP 核采样（nil=未设）
	TopP *float64
}

// registeredRequestModel 已注册请求模型条目（对齐 llm.py:245 _RegisteredRequestModel）。
type registeredRequestModel struct {
	config    *LLMConfig
	errorType string
}

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// registeredRequestModels 请求模型注册表（对齐 _REGISTERED_REQUEST_MODELS）
	registeredRequestModels = map[string]*registeredRequestModel{}
	// registeredRequestModelsLock 注册表锁（对齐 _REGISTERED_REQUEST_MODELS_LOCK）
	registeredRequestModelsLock sync.RWMutex
	// requestLLMConfigRefKey 请求级配置 context 键（ContextVar 语言层承载，D-16.6a-2 同族）
	requestLLMConfigRefKey requestLLMConfigRefKeyType
)

// requestLLMConfigRefKeyType context 键类型。
type requestLLMConfigRefKeyType struct{}

// SYMPHONYLLMConfigRefKey run_context.extra 里的请求级配置引用键
// （Python SYMPHONY_LLM_CONFIG_REF_KEY = "_symphony_llm_config_ref"，llm.py）。
const SYMPHONYLLMConfigRefKey = "_symphony_llm_config_ref"

// ──────────────────────────── 导出函数 ────────────────────────────

// LLMConfigFromModelEntry 由单条解析出的 Jiuwen 模型条目构造（对齐 llm.py:82
// from_model_entry：deepcopy → model 五级回落 → api_base/api_key/client_provider
// 校验 → reasoning 注入与剥离 → extra_body 注入 thinking 关闭 → model 字段规整）。
func LLMConfigFromModelEntry(entry map[string]any) (*LLMConfig, error) {
	if entry == nil {
		entry = map[string]any{}
	}
	clientConfig := copyMapAny(dictOrEmpty(entry["model_client_config"]))
	requestConfig := copyMapAny(dictOrEmpty(entry["model_config_obj"]))
	model := strings.TrimSpace(pyStrOf(firstNonNilValue(
		requestConfig["model"], requestConfig["model_name"],
		clientConfig["model_name"], clientConfig["model"], "")))
	if model == "" {
		return nil, fmt.Errorf("JiuwenSwarm default model is missing model_name.")
	}
	if strings.TrimSpace(pyStrOf(clientConfig["api_base"])) == "" {
		return nil, fmt.Errorf("JiuwenSwarm default model is missing api_base.")
	}
	if requiresAPIKey(clientConfig) && strings.TrimSpace(pyStrOf(clientConfig["api_key"])) == "" {
		return nil, fmt.Errorf("JiuwenSwarm default model is missing api_key.")
	}
	if strings.TrimSpace(pyStrOf(clientConfig["client_provider"])) == "" {
		return nil, fmt.Errorf("JiuwenSwarm default model is missing client_provider.")
	}
	// 对齐 llm.py:114 inject_reasoning_params（Go 真身 swarm/common）
	if injected := swarmcommon.InjectReasoningParams(clientConfig, requestConfig); injected != nil {
		requestConfig = injected
	}
	// 对齐 llm.py:117-123：剥离思考族键
	for _, key := range []string{"reasoning", "reasoning_effort", "thinking", "enable_thinking", "thinking_budget", "thinking_strategy", "chat_template_kwargs"} {
		delete(requestConfig, key)
	}
	extraBody := dictOrEmpty(requestConfig["extra_body"])
	extraBody = copyMapAny(extraBody)
	for _, key := range []string{"reasoning", "reasoning_effort", "thinking", "enable_thinking", "thinking_budget", "thinking_strategy", "chat_template_kwargs"} {
		delete(extraBody, key)
	}
	// 对齐 llm.py:132：extra_body 合并 thinking_disabled_request_overrides
	for key, value := range ThinkingDisabledRequestOverrides()["extra_body"].(map[string]any) {
		extraBody[key] = value
	}
	requestConfig["extra_body"] = extraBody
	delete(requestConfig, "model_name")
	requestConfig["model"] = model
	return &LLMConfig{
		Model:             model,
		ModelClientConfig: clientConfig,
		ModelConfigObj:    requestConfig,
	}, nil
}

// LLMConfigFromModel 由请求选中的模型实例构造（对齐 llm.py:137 from_model；
// client_id 剔除——注释原文：core 实例注册 UUID 不属于端点有效模型身份）。
func LLMConfigFromModel(model *corellm.Model) (*LLMConfig, error) {
	if model == nil {
		return nil, fmt.Errorf("LLMConfig.from_model requires a model instance.")
	}
	clientConfig := structFieldsAsDict(model.ClientConfig)
	delete(clientConfig, "client_id")
	return LLMConfigFromModelEntry(map[string]any{
		"model_client_config": clientConfig,
		"model_config_obj":    structFieldsAsDict(model.ModelConfig),
	})
}

// Backend 后端标识（对齐 llm.py backend property）。
func (c *LLMConfig) Backend() string { return "jiuwenswarm" }

// BaseURL 归一 API 基址（对齐 llm.py base_url property；去尾斜杠）。
func (c *LLMConfig) BaseURL() string {
	clientConfig := c.ModelClientConfig
	if clientConfig == nil {
		clientConfig = map[string]any{}
	}
	return strings.TrimRight(strings.TrimSpace(pyStrOf(clientConfig["api_base"])), "/")
}

// ModelClientKwargs 客户端构造参数（对齐 llm.py model_client_kwargs；
// endpoint_profile 缺省按 host 补全——swarm/common 真身）。
func (c *LLMConfig) ModelClientKwargs() map[string]any {
	clientConfig := copyMapAny(orMap(c.ModelClientConfig))
	if c.BaseURL() != "" {
		clientConfig["api_base"] = c.BaseURL()
	}
	if pyStrOf(clientConfig["endpoint_profile"]) == "" {
		inferred := swarmcommon.ResolveEndpointProfileOverride(pyStrOf(orDefaultAny(clientConfig["api_base"], clientConfig["base_url"])))
		if inferred != "" {
			clientConfig["endpoint_profile"] = inferred
		}
	}
	return clientConfig
}

// ModelRequestKwargs 请求构造参数（对齐 llm.py model_request_kwargs；
// sampling override——swarm/common 真身）。
func (c *LLMConfig) ModelRequestKwargs() map[string]any {
	requestConfig := copyMapAny(orMap(c.ModelConfigObj))
	requestConfig["model"] = c.Model
	if c.Temperature != nil {
		requestConfig["temperature"] = *c.Temperature
	}
	if c.TopP != nil {
		requestConfig["top_p"] = *c.TopP
	}
	if override := swarmcommon.ResolveSamplingOverride(c.BaseURL(), c.Model); override != nil {
		for key, value := range override {
			requestConfig[key] = value
		}
	}
	return requestConfig
}

// CreateModel 创建 orchestration 使用的 core 模型（对齐 llm.py create_model）。
func (c *LLMConfig) CreateModel() (*corellm.Model, error) {
	clientKwargs := c.ModelClientKwargs()
	requestKwargs := c.ModelRequestKwargs()
	clientConfig := &schema.ModelClientConfig{}
	if err := remarshal(clientKwargs, clientConfig); err != nil {
		return nil, err
	}
	// client_id 为 core 实例注册 UUID（Python core 自动生成）——Go 显式必填，
	// 以配置稳定哈希派生（不跨进程复用语义由调用方 model 缓存承担）
	if strings.TrimSpace(clientConfig.ClientID) == "" {
		clientConfig.ClientID = "symphony-" + StableIdentitySha256(clientKwargs)[:12]
	}
	requestConfig := &schema.ModelRequestConfig{}
	if err := remarshal(requestKwargs, requestConfig); err != nil {
		return nil, err
	}
	return corellm.NewModel(clientConfig, requestConfig)
}

// IdentityDigest 哈希全部生效 client/request 设置且不暴露值（对齐 llm.py identity_digest）。
func (c *LLMConfig) IdentityDigest() string {
	return StableIdentitySha256(map[string]any{
		"schema_version": LLMIdentitySchemaVersion,
		"backend":        c.Backend(),
		"client_config":  c.ModelClientKwargs(),
		"request_config": c.ModelRequestKwargs(),
	})
}

// RegisterRequestModel 注册请求选中模型并返回非密引用（对齐 llm.py:264；
// 有效配置走稳定身份便于排队后续轮次解析；转换失败保留脱敏错误类型）。
func RegisterRequestModel(model *corellm.Model) string {
	var reference string
	var entry *registeredRequestModel
	config, err := LLMConfigFromModel(model)
	if err == nil {
		reference = config.IdentityDigest()
		entry = &registeredRequestModel{config: config}
	} else {
		sum := sha256.Sum256([]byte(fmt.Sprintf("invalid:%p:%T", model, err)))
		reference = hex.EncodeToString(sum[:])
		entry = &registeredRequestModel{errorType: fmt.Sprintf("%T", err)}
	}
	registeredRequestModelsLock.Lock()
	defer registeredRequestModelsLock.Unlock()
	registeredRequestModels[reference] = entry
	return reference
}

// ResolveRequestLLMConfig 解析不透明请求模型引用，无默认回落（对齐 llm.py:289）。
func ResolveRequestLLMConfig(reference string) (*LLMConfig, error) {
	registeredRequestModelsLock.RLock()
	entry, exists := registeredRequestModels[strings.TrimSpace(reference)]
	registeredRequestModelsLock.RUnlock()
	if !exists {
		return nil, fmt.Errorf("request-selected model configuration expired")
	}
	if entry.config == nil {
		suffix := ""
		if entry.errorType != "" {
			suffix = fmt.Sprintf(" (%s)", entry.errorType)
		}
		return nil, fmt.Errorf("request-selected model configuration is unavailable%s", suffix)
	}
	return entry.config, nil
}

// BindRequestLLMConfig 绑定请求选中模型引用到当前工具任务（对齐 llm.py:304；
// ContextVar token → context value，返回派生 ctx）。
func BindRequestLLMConfig(ctx context.Context, reference string) context.Context {
	return context.WithValue(ctx, requestLLMConfigRefKey, strings.TrimSpace(reference))
}

// CurrentRequestLLMConfig 返回当前任务生效的请求级配置（对齐 llm.py:310）。
func CurrentRequestLLMConfig(ctx context.Context) (*LLMConfig, error) {
	reference, _ := ctx.Value(requestLLMConfigRefKey).(string)
	if reference == "" {
		return nil, nil
	}
	return ResolveRequestLLMConfig(reference)
}

// ThinkingDisabledRequestOverrides 思考关闭覆盖（对齐 llm.py:489）。
func ThinkingDisabledRequestOverrides() map[string]any {
	return map[string]any{"extra_body": map[string]any{
		"thinking":             map[string]any{"type": "disabled"},
		"enable_thinking":      false,
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
	}}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// requiresAPIKey 镜像原生模型栈的免 key 认证契约（对齐 llm.py:31）。
func requiresAPIKey(clientConfig map[string]any) bool {
	authMode := enumValue(clientConfig["auth_mode"])
	apiMode := enumValue(clientConfig["api_mode"])
	provider := strings.ReplaceAll(enumValue(clientConfig["client_provider"]), "-", "_")
	return !(authMode == "none" || authMode == "custom_headers" || authMode == "openai_account_oauth" ||
		apiMode == "responses" ||
		provider == "openaiaccount" || provider == "openai_account")
}

// enumValue 等价 _enum_value：value 属性回落 + trim + lower。
func enumValue(value any) string {
	return strings.ToLower(strings.TrimSpace(pyStrOf(value)))
}

// StableIdentitySha256 规范值身份哈希（对齐 llm.py:502 _stable_identity_sha256）。
func StableIdentitySha256(value any) string {
	sum := sha256.Sum256([]byte(CanonicalIdentityValue(value)))
	return hex.EncodeToString(sum[:])
}

// CanonicalIdentityValue 递归规范化（对齐 llm.py:513 _canonical_identity_value）：
// map 键排序、列表保序、None→""、数值走 repr——读原文后按逐分支移植。
func CanonicalIdentityValue(value any) string {
	return canonicalIdentityValue(value)
}

// canonicalIdentityValue 递归实现。
func canonicalIdentityValue(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, canonicalIdentityValue(item))
		}
		return "[" + joinStrings(parts, ",") + "]"
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, key+"="+canonicalIdentityValue(v[key]))
		}
		return "{" + joinStrings(parts, ",") + "}"
	default:
		return fmt.Sprintf("%v", v)
	}
}

// ──────────────────────────── 非导出函数（本文件局部助手） ────────────────────────────

// copyMapAny 深浅拷贝（Python deepcopy 的 map 层承载；嵌套 map/list 浅复制一层值引用——
// Python deepcopy 全深拷贝，登记语言层差异：调用方均不做嵌套变更，语义等价）。
func copyMapAny(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

// dictOrEmpty 非 dict 回空 dict（对齐 isinstance(value, dict) 守卫）。
func dictOrEmpty(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// orMap nil map → 空 map。
func orMap(source map[string]any) map[string]any {
	if source == nil {
		return map[string]any{}
	}
	return source
}

// structFieldsAsDict 结构体 → 字段字典（对齐 llm.py:139 as_dict：非导出字段剔除）。
func structFieldsAsDict(value any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	data, err := jsonMarshalNoEscape(value)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := jsonUnmarshalInto(data, &out); err != nil {
		return map[string]any{}
	}
	return out
}

// remarshal map → 目标结构体（**kwargs 展开语义承载）。
func remarshal(source map[string]any, target any) error {
	data, err := jsonMarshalNoEscape(source)
	if err != nil {
		return err
	}
	return jsonUnmarshalInto(data, target)
}

// joinStrings 等价 strings.Join（本文件局部，避免多 import 面）。
func joinStrings(parts []string, sep string) string {
	result := ""
	for index, part := range parts {
		if index > 0 {
			result += sep
		}
		result += part
	}
	return result
}
