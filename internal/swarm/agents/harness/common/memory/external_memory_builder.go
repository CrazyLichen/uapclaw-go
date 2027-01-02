package memory

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	ext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/memory/external"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	memrail "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/memory"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// mem0DefaultUser mem0 默认用户标识（品牌映射：Python jiuwenswarm-user）
	mem0DefaultUser = "uapclawswarm-user"
	// mem0DefaultAgent mem0 默认 Agent 标识（品牌映射：Python jiuwenswarm）
	mem0DefaultAgent = "uapclawswarm"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildExternalMemoryRail 从配置构建 ExternalMemoryRail，禁用/失败返回 nil。
// 对齐 Python build_external_memory_rail (builder.py L29-78)：
// 任何失败返回 nil——主流程永不阻断。
// provider 分发：openjiuwen / mem0 / openviking / lakebase / jiuwenmemory / 其他（插件，当前不可用）。
// 注意：Go 侧不包含 agentarts 分支（严格对齐 jiuwenswarm builder 分发链，
// agentarts provider 保留在 agentcore 但不经此 builder 接线）。
// workspaceDir 为签名占位（Python builder 签名带它但函数体未用，
// LTM 目录用 get_user_workspace_dir 即 workspace.WorkspaceDir）。
// sessionID 透传给 ExternalMemoryRail（对齐 Python builder session_id="__default__"
// 默认值与 adapter _build_external_memory_rail 传入的 _parent_session_id or "__default__"）。
func BuildExternalMemoryRail(cfg map[string]any, workspaceDir string, sessionID string) agentinterfaces.AgentRail {
	_ = workspaceDir // 对齐 Python：签名保留但函数体未用

	extCfg := GetExternalMemoryConfig(cfg)
	if extCfg.Provider == "" {
		return nil
	}

	var provider ext.MemoryProvider
	if extCfg.Provider == "openjiuwen" {
		provider = buildOpenJiuwenProvider(extCfg)
	} else if extCfg.Provider == "mem0" {
		provider = buildMem0Provider(extCfg)
	} else if extCfg.Provider == "openviking" {
		provider = buildOpenVikingProvider(extCfg)
	} else if extCfg.Provider == "lakebase" {
		provider = buildLakebaseProvider(extCfg)
	} else if extCfg.Provider == "jiuwenmemory" {
		provider = buildJiuwenProvider(extCfg, cfg)
	} else {
		provider = loadPluginProvider(extCfg.Provider, extCfg.AllowedPlugins)
	}
	if provider == nil {
		return nil
	}

	rail := memrail.NewExternalMemoryRail(provider, extCfg.UserID, extCfg.ScopeID, sessionID)
	logger.Info(logComponent).
		Str("event_type", "external_memory_builder").
		Str("provider", extCfg.Provider).
		Msg("ExternalMemoryRail built")
	return rail
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildOpenJiuwenProvider 构建 openjiuwen LTM provider。
// 对齐 Python _build_openjiuwen_provider (L81-86)。
func buildOpenJiuwenProvider(extCfg ExternalMemoryConfig) ext.MemoryProvider {
	providerConfig, err := BuildOpenJiuwenProviderConfig(extCfg, nil)
	if err != nil {
		// Python: mkdir 失败抛异常 → builder 外层 except → None
		logger.Warn(logComponent).
			Str("event_type", "external_memory_builder").
			Str("provider", "openjiuwen").
			Err(err).
			Msg("build provider failed")
		return nil
	}
	return ext.NewOpenJiuwenProvider(providerConfig)
}

// buildMem0Provider 构建 Mem0 SaaS provider。
// 对齐 Python _build_mem0_provider (L89-107)：
// config 段优先，MEM0_* env 回退，默认值经品牌映射 uapclawswarm。
func buildMem0Provider(extCfg ExternalMemoryConfig) ext.MemoryProvider {
	mem0Cfg := extCfg.Mem0
	strOr := func(key string) string {
		if s, ok := mem0Cfg[key].(string); ok && s != "" {
			return s
		}
		return ""
	}
	// Python L93: api_key = mem0_cfg.get("api_key") or os.environ.get("MEM0_API_KEY", "")
	apiKey := strOrEnv(strOr("api_key"), "MEM0_API_KEY")
	// Python L94: user_id = ... or os.environ.get("MEM0_USER_ID", "jiuwenswarm-user")
	userID := strOrEnv(strOr("user_id"), "MEM0_USER_ID")
	if userID == "" {
		userID = mem0DefaultUser
	}
	// Python L95: agent_id = ... or os.environ.get("MEM0_AGENT_ID", "jiuwenswarm")
	agentID := strOrEnv(strOr("agent_id"), "MEM0_AGENT_ID")
	if agentID == "" {
		agentID = mem0DefaultAgent
	}
	// Python L96: rerank = bool(mem0_cfg.get("rerank", True))
	rerank := true
	if b, ok := mem0Cfg["rerank"].(bool); ok {
		rerank = b
	}

	provider := ext.NewMem0Provider(apiKey, userID, agentID, rerank)
	if !provider.IsAvailable() {
		// Python L104-106: logger.warning("[ExternalMemoryBuilder] Mem0 unavailable (no API key)")
		logger.Warn(logComponent).
			Str("event_type", "external_memory_builder").
			Msg("Mem0 unavailable (no API key)")
		return nil
	}
	return provider
}

// buildOpenVikingProvider 构建 OpenViking provider。
// 对齐 Python _build_openviking_provider (L110-130)：
// endpoint/api_key/user 的 env 回退由 provider 内部完成（NewOpenVikingProvider
// 已实现 OPENVIKING_* 读取）；account 的 env 回退在 builder 层完成，
// 且 env 缺省时落 "root"（Python L118 基线；provider 内部默认 "default"
// 是 openjiuwen 基线，builder 显式传值覆盖之）。
// agent 不传（空串落 provider 内部默认 hermes）——对齐 Python builder 不传 agent。
func buildOpenVikingProvider(extCfg ExternalMemoryConfig) ext.MemoryProvider {
	vkCfg := extCfg.OpenViking
	strOr := func(key string) string {
		if s, ok := vkCfg[key].(string); ok && s != "" {
			return s
		}
		return ""
	}
	endpoint := strOr("endpoint")
	apiKey := strOr("api_key")
	account := strOr("account")
	user := strOr("user")
	// Python L118: account = vk_cfg.get("account") or os.environ.get("OPENVIKING_ACCOUNT", "root")
	if account == "" {
		if envVal := os.Getenv("OPENVIKING_ACCOUNT"); envVal != "" {
			account = envVal
		} else {
			account = "root"
		}
	}

	// Python builder 不传 agent 参数（provider 默认 hermes）→ 传空串
	provider := ext.NewOpenVikingProvider(endpoint, apiKey, account, user, "")
	if !provider.IsAvailable() {
		// Python L127-129: logger.warning("[ExternalMemoryBuilder] OpenViking unavailable (no endpoint)")
		logger.Warn(logComponent).
			Str("event_type", "external_memory_builder").
			Msg("OpenViking unavailable (no endpoint)")
		return nil
	}
	return provider
}

// loadPluginProvider 加载用户安装的记忆插件。
// 对齐 Python _load_plugin_provider (L133-142)：plugin_discovery 模块
// 在 jiuwenswarm 中不存在 → ImportError → 恒 warn + None。
// Go 侧同样无插件机制，恒返回 nil。
func loadPluginProvider(name string, allowed []string) ext.MemoryProvider {
	logger.Warn(logComponent).
		Str("event_type", "external_memory_builder").
		Str("plugin", name).
		Int("allowed_count", len(allowed)).
		Msg("plugin requested but plugin_discovery not yet available")
	return nil
}

// jiuwenLLMCreds jiuwenswarm 默认 LLM 凭证与 agent-memory target。
type jiuwenLLMCreds struct {
	APIKey  string
	Model   string
	BaseURL string
	Target  string
}

// buildJiuwenSDKConfigDict 将 jiuwen.sdk 扁平配置 + jiuwenswarm LLM/embed 配置
// 拼成 agent-memory 两层命名空间配置字典。
// 对齐 Python _build_jiuwen_sdk_config_dict。
func buildJiuwenSDKConfigDict(sdkCfg map[string]any, fullConfig map[string]any) map[string]any {
	if sdkCfg == nil {
		sdkCfg = map[string]any{}
	}
	kvType := strings.ToLower(strCfgDefault(sdkCfg["kv_type"], "sqlite"))
	kvURL := strCfgDefault(sdkCfg["kv_url"], "")
	vectorType := strings.ToLower(strCfgDefault(sdkCfg["vector_type"], "milvus"))
	vectorURL := strCfgDefault(sdkCfg["vector_url"], "")
	dbType := strings.ToLower(strCfgDefault(sdkCfg["db_type"], "elasticsearch"))
	dbURL := strCfgDefault(sdkCfg["db_url"], "")
	embedderDim := intValDefault(sdkCfg["embedder_dim"], 1024)

	creds := jiuwenswarmLLMCreds(fullConfig)
	embedCfg := GetEmbedConfig()

	globals := map[string]any{
		"vector_enabled":      true,
		"graph_enabled":       false,
		"rerank_enabled":      false,
		"embedder_dim":        embedderDim,
		"chunk_size":          512,
		"enable_thinking":     "false",
		"embedder_ssl_verify": "false",
	}
	logFile := strings.TrimSpace(strCfgDefault(sdkCfg["log_file"], ""))
	if logFile == "" {
		dir := workspace.LogsDir()
		if err := os.MkdirAll(dir, 0o755); err == nil {
			logFile = filepath.Join(dir, "jiuwen_memory.log")
		} else {
			logger.Warn(logComponent).Err(err).Str("event_type", "external_memory").Msg("resolve agent-memory log dir failed")
		}
	}
	if logFile != "" {
		globals["log_file"] = logFile
		if lvl := strings.ToUpper(strings.TrimSpace(strCfgDefault(sdkCfg["log_level"], ""))); lvl != "" {
			globals["log_level"] = lvl
		}
	}
	hasLLM := creds.APIKey != "" && creds.Model != "" && creds.BaseURL != ""
	if hasLLM {
		globals["llm_api_key"] = creds.APIKey
		globals["llm_model"] = creds.Model
		globals["llm_base_url"] = creds.BaseURL
	}
	hasEmbed := embedCfg.APIKey != "" && embedCfg.BaseURL != "" && embedCfg.Model != ""
	if hasEmbed {
		globals["embedder_api_key"] = embedCfg.APIKey
		globals["embedder_base_url"] = stripEmbeddingsSuffix(embedCfg.BaseURL)
		globals["embedder_model"] = embedCfg.Model
	}

	cfg := map[string]any{
		"globals":        globals,
		"tokenizer":      map[string]any{"default": map[string]any{"target": "jieba"}},
		"kv_store":       kvSpec(kvType, kvURL),
		"vector_store":   vectorSpec(vectorType, vectorURL, embedderDim),
		"fulltext_store": fulltextSpec(dbType, dbURL),
	}
	if hasLLM {
		cfg["llm"] = map[string]any{"default": map[string]any{"target": creds.Target}}
	}
	if hasEmbed {
		cfg["embedder"] = map[string]any{"default": map[string]any{"target": "openai"}}
	}
	return cfg
}

// kvSpec kv_type/kv_url → agent-memory kv_store.default spec。
func kvSpec(kvType, kvURL string) map[string]any {
	switch kvType {
	case "redis":
		url := kvURL
		if url == "" {
			url = "redis://localhost:6379/0"
		}
		return map[string]any{"default": map[string]any{"target": "redis", "params": map[string]any{"url": url}}}
	case "memory":
		return map[string]any{"default": map[string]any{"target": "memory"}}
	default:
		if kvURL != "" && strings.Contains(kvURL, "://") {
			kvURL = "agent_memory.db"
		}
		path := kvURL
		if path == "" {
			path = "agent_memory.db"
		}
		return map[string]any{"default": map[string]any{"target": "sqlite", "params": map[string]any{"db_path": path}}}
	}
}

// vectorSpec vector_type/vector_url/dim → agent-memory vector_store.default spec。
func vectorSpec(vectorType, vectorURL string, dim int) map[string]any {
	if vectorType == "memory" {
		return map[string]any{"default": map[string]any{"target": "memory"}}
	}
	uri := vectorURL
	if uri == "" {
		uri = "http://localhost:19530"
	}
	return map[string]any{"default": map[string]any{
		"target": "milvus",
		"params": map[string]any{
			"uri": uri, "collection": "agent_memory_vectors", "dim": dim, "metric_type": "COSINE",
		},
	}}
}

// fulltextSpec db_type/db_url → agent-memory fulltext_store.default spec。
func fulltextSpec(dbType, dbURL string) map[string]any {
	if dbType == "memory" {
		return map[string]any{"default": map[string]any{"target": "memory"}}
	}
	hosts := dbURL
	if hosts == "" {
		hosts = "http://localhost:9200"
	}
	return map[string]any{"default": map[string]any{"target": "elasticsearch", "params": map[string]any{"hosts": hosts}}}
}

// jiuwenswarmLLMCreds 从 models.defaults 提取默认 LLM 凭证与 target。
// 对齐 Python _jiuwenswarm_llm_creds。
func jiuwenswarmLLMCreds(fullConfig map[string]any) jiuwenLLMCreds {
	if fullConfig == nil {
		fullConfig = loadConfig()
	}
	modelsCfg, _ := fullConfig["models"].(map[string]any)
	var defaultModel map[string]any
	if modelsCfg != nil {
		switch d := modelsCfg["defaults"].(type) {
		case []any:
			for _, entry := range d {
				if m, ok := entry.(map[string]any); ok && m["is_default"] == true {
					defaultModel = m
					break
				}
			}
			if defaultModel == nil && len(d) > 0 {
				defaultModel, _ = d[0].(map[string]any)
			}
		case map[string]any:
			defaultModel = d
		default:
			defaultModel, _ = modelsCfg["default"].(map[string]any)
		}
	}
	clientCfg, _ := defaultModel["model_client_config"].(map[string]any)
	if clientCfg == nil {
		clientCfg = map[string]any{}
	}
	apiBase := strCfgDefault(clientCfg["api_base"], "")
	apiKey := strCfgDefault(clientCfg["api_key"], "")
	modelName := strCfgDefault(clientCfg["model_name"], "")
	clientProvider := strCfgDefault(clientCfg["client_provider"], "OpenAI")
	target := "openai"
	if strings.Contains(strings.ToLower(apiBase+clientProvider), "dashscope") {
		target = "dashscope"
	}
	return jiuwenLLMCreds{APIKey: apiKey, Model: modelName, BaseURL: apiBase, Target: target}
}

// stripEmbeddingsSuffix 去掉 embed URL 尾部的 /embeddings 或 /embedding。
// 对齐 Python _strip_embeddings_suffix。
func stripEmbeddingsSuffix(baseURL string) string {
	if baseURL == "" {
		return baseURL
	}
	s := strings.TrimRight(baseURL, "/")
	lower := strings.ToLower(s)
	for _, suffix := range []string{"/embeddings", "/embedding"} {
		if strings.HasSuffix(lower, suffix) {
			return strings.TrimRight(s[:len(s)-len(suffix)], "/")
		}
	}
	return baseURL
}

// strCfgDefault 字符串值非空返回，否则默认。
func strCfgDefault(v any, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

// intValDefault 数值转 int（0/缺失回落默认）。
// 对齐 Python int(v or 1024) 语义。
func intValDefault(v any, def int) int {
	var n int
	switch t := v.(type) {
	case int:
		n = t
	case int64:
		n = int(t)
	case float64:
		n = int(t)
	case string:
		i, err := strconv.Atoi(t)
		if err != nil {
			return def
		}
		n = i
	default:
		return def
	}
	if n == 0 {
		return def
	}
	return n
}

// anyToFloat 数值/字符串转 float64。
func anyToFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	}
	return 0, false
}

// jiuwenDurationSeconds 将秒配置转 time.Duration，并应用最小钳制。
// 对齐 Python float(v or default) + max(..., floor)。
func jiuwenSeconds(v1, v2 any, def, floor float64) float64 {
	pick := func(v any) (float64, bool) {
		f, ok := anyToFloat(v)
		if !ok || f == 0 {
			return 0, false
		}
		return f, true
	}
	sec := def
	if f, ok := pick(v1); ok {
		sec = f
	} else if f, ok := pick(v2); ok {
		sec = f
	}
	if sec < floor {
		sec = floor
	}
	return sec
}

// buildLakebaseProvider 构建 LakeBase（DBay）外部记忆 provider。
// 对齐 Python _build_lakebase_provider。
func buildLakebaseProvider(extCfg ExternalMemoryConfig) ext.MemoryProvider {
	lbCfg := extCfg.Lakebase
	strOr := func(key string) string {
		if s, ok := lbCfg[key].(string); ok && s != "" {
			return s
		}
		return ""
	}
	apiKey := strOrEnv(strOr("api_key"), "LAKEBASE_API_KEY")
	baseURL := strOrEnv(strOr("base_url"), "LAKEBASE_API_URL")
	if baseURL == "" {
		baseURL = "http://localhost:8080/api/v1"
	}
	baseID := strOrEnv(strOr("base_id"), "LAKEBASE_MEM_BASE_ID")
	if baseID == "" {
		baseID = "mem_default"
	}
	databaseID := strOrEnv(strOr("database_id"), "LAKEBASE_DATABASE_ID")
	if databaseID == "" {
		databaseID = "db_agent_memory"
	}
	timeout := 60.0
	if v, ok := lbCfg["timeout"]; ok && v != nil {
		if f, ok := anyToFloat(v); ok && f != 0 {
			timeout = f
		}
	}
	if apiKey == "" {
		logger.Warn(logComponent).Str("event_type", "external_memory_builder").Str("provider", "lakebase").Msg("LakeBase unavailable (no api_key)")
		return nil
	}
	provider := ext.NewLakeBaseProvider(apiKey, baseURL, baseID, databaseID, timeout)
	if !provider.IsAvailable() {
		logger.Warn(logComponent).Str("event_type", "external_memory_builder").Str("provider", "lakebase").Msg("LakeBase unavailable (config incomplete)")
		return nil
	}
	logger.Info(logComponent).Str("event_type", "external_memory_builder").Str("provider", "lakebase").Str("base_url", baseURL).Str("base_id", baseID).Msg("LakeBase provider built")
	return provider
}

// buildJiuwenProvider 构建 Jiuwen（agent-memory）外部记忆 provider。
// 对齐 Python _build_jiuwen_provider；Go 无 SDK 内核，sdk 模式 fail-closed（D-24.6-1）。
func buildJiuwenProvider(extCfg ExternalMemoryConfig, fullConfig map[string]any) ext.MemoryProvider {
	jCfg := extCfg.Jiuwen
	if jCfg == nil {
		jCfg = map[string]any{}
	}
	strCfg := func(key string) string {
		if s, ok := jCfg[key].(string); ok && s != "" {
			return s
		}
		return ""
	}
	mode := strings.ToLower(strings.TrimSpace(strCfg("mode")))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(os.Getenv("JIUWEN_MEMORY_MODE")))
	}
	if mode == "" {
		mode = "server"
	}
	tenantID := strOrEnv(strCfg("tenant_id"), "JIUWEN_MEMORY_TENANT_ID")
	if tenantID == "" {
		tenantID = "default"
	}
	userID := strOrEnv(strCfg("user_id"), "JIUWEN_MEMORY_USER_ID")
	inferTurns := true
	if b, ok := jCfg["infer_turns"].(bool); ok {
		inferTurns = b
	}
	saveAssistantTurns := false
	if b, ok := jCfg["save_assistant_turns"].(bool); ok {
		saveAssistantTurns = b
	}

	if mode == "sdk" {
		sdkCfg, _ := jCfg["sdk"].(map[string]any)
		configDict := buildJiuwenSDKConfigDict(sdkCfg, fullConfig)
		provider, err := ext.NewJiuwenMemoryProvider(ext.JiuwenMemoryOptions{
			Mode: "sdk", TenantID: tenantID, UserID: userID, ConfigDict: configDict,
			InferTurns: &inferTurns, SaveAssistantTurns: &saveAssistantTurns,
		})
		if err != nil {
			logger.Warn(logComponent).Str("event_type", "external_memory_builder").Str("provider", "jiuwenmemory").Err(err).Msg("build provider failed")
			return nil
		}
		if !provider.IsAvailable() {
			logger.Warn(logComponent).Str("event_type", "external_memory_builder").Str("provider", "jiuwenmemory").Str("mode", "sdk").Msg("Jiuwen unavailable (sdk mode not supported in Go: jiuwen_memory kernel unavailable)")
			return nil
		}
		logger.Info(logComponent).Str("event_type", "external_memory_builder").Str("provider", "jiuwenmemory").Str("mode", "sdk").Str("tenant", tenantID).Msg("Jiuwen provider built")
		return provider
	}

	serverCfg, _ := jCfg["server"].(map[string]any)
	if serverCfg == nil {
		serverCfg = map[string]any{}
	}
	serverStr := func(key string) string {
		if s, ok := serverCfg[key].(string); ok && s != "" {
			return s
		}
		return ""
	}
	baseURL := serverStr("base_url")
	if baseURL == "" {
		baseURL = strCfg("base_url")
	}
	if baseURL == "" {
		baseURL = lookupEnvDefault("JIUWEN_MEMORY_BASE_URL", "http://127.0.0.1:8137")
	}
	apiKey := serverStr("api_key")
	if apiKey == "" {
		apiKey = strCfg("api_key")
	}
	if apiKey == "" {
		apiKey = os.Getenv("JIUWEN_MEMORY_API_KEY")
	}
	readSec := jiuwenSeconds(serverCfg["read_timeout"], jCfg["read_timeout"], 30.0, 30.0)
	writeSec := jiuwenSeconds(serverCfg["write_timeout"], jCfg["write_timeout"], 120.0, 120.0)
	provider, err := ext.NewJiuwenMemoryProvider(ext.JiuwenMemoryOptions{
		Mode: "server", BaseURL: baseURL, APIKey: apiKey, TenantID: tenantID, UserID: userID,
		ReadTimeout:  time.Duration(readSec * float64(time.Second)),
		WriteTimeout: time.Duration(writeSec * float64(time.Second)),
		InferTurns:   &inferTurns, SaveAssistantTurns: &saveAssistantTurns,
	})
	if err != nil {
		logger.Warn(logComponent).Str("event_type", "external_memory_builder").Str("provider", "jiuwenmemory").Err(err).Msg("build provider failed")
		return nil
	}
	if !provider.IsAvailable() {
		logger.Warn(logComponent).Str("event_type", "external_memory_builder").Str("provider", "jiuwenmemory").Msg("Jiuwen unavailable (no base_url)")
		return nil
	}
	logger.Info(logComponent).Str("event_type", "external_memory_builder").Str("provider", "jiuwenmemory").Str("mode", "server").Str("base_url", baseURL).Str("tenant", tenantID).Msg("Jiuwen provider built")
	return provider
}

// lookupEnvDefault 环境变量存在则取值（含空串），不存在返回默认值。
// 对齐 Python os.environ.get(key, default) 语义。
func lookupEnvDefault(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}
