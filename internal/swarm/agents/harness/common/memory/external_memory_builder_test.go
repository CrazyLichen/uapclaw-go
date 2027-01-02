package memory

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	ext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/memory/external"
	memrail "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/memory"
)

// TestBuildExternalMemoryRail_provider为空 对齐 Python L41-43：无 provider 返回 None
func TestBuildExternalMemoryRail_provider为空(t *testing.T) {
	cfg := map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{},
	}}
	if rail := BuildExternalMemoryRail(cfg, ".", "__default__"); rail != nil {
		t.Errorf("provider 空时应返回 nil, got %T", rail)
	}
}

// TestBuildExternalMemoryRail_未知provider 对齐 Python L54 + L133-142：
// 未知 provider 走插件分支，plugin_discovery 不可用 → warn + None
// 回归偏差 #8：agentarts 已移除，落未知分支返回 nil
func TestBuildExternalMemoryRail_未知provider(t *testing.T) {
	for _, name := range []string{"agentarts", "unknown-prov"} {
		cfg := map[string]any{"memory": map[string]any{
			"engine": "both",
			"external": map[string]any{
				"provider": name,
				"mem0":     map[string]any{"api_key": "k"},
			},
		}}
		if rail := BuildExternalMemoryRail(cfg, ".", "__default__"); rail != nil {
			t.Errorf("provider=%s 应返回 nil（插件机制不可用）, got %T", name, rail)
		}
	}
}

// TestBuildExternalMemoryRail_mem0可用 对齐 _build_mem0_provider (L89-107)
func TestBuildExternalMemoryRail_mem0可用(t *testing.T) {
	cfg := map[string]any{"memory": map[string]any{
		"engine": "both",
		"external": map[string]any{
			"provider": "mem0",
			"mem0":     map[string]any{"api_key": "sk-test"},
		},
	}}
	rail := BuildExternalMemoryRail(cfg, ".", "__default__")
	if rail == nil {
		t.Fatal("mem0 配置完整时应构建成功")
	}
	if _, ok := rail.(*memrail.ExternalMemoryRail); !ok {
		t.Fatalf("类型 = %T, want *memrail.ExternalMemoryRail", rail)
	}
}

// TestBuildMem0Provider_默认值与环境回退 对齐 L89-107（含品牌映射）
func TestBuildMem0Provider_默认值与环境回退(t *testing.T) {
	// 纯 env 场景（无 mem0 配置段）
	t.Setenv("MEM0_API_KEY", "env-key")
	t.Setenv("MEM0_USER_ID", "env-user")
	t.Setenv("MEM0_AGENT_ID", "env-agent")

	p := buildMem0Provider(ExternalMemoryConfig{})
	if p == nil {
		t.Fatal("env 提供时应构建成功")
	}
	if !p.IsAvailable() {
		t.Error("有 api_key 应可用")
	}
	// SystemPromptBlock 含 user_id，env-user 应出现（env 优先于品牌默认）
	if !strings.Contains(p.SystemPromptBlock(), "env-user") {
		t.Errorf("SystemPromptBlock = %q, 应含 env-user（env 优先于品牌默认）", p.SystemPromptBlock())
	}
}

// TestBuildMem0Provider_无key返回nil 对齐 L104-106：is_available false → None
func TestBuildMem0Provider_无key返回nil(t *testing.T) {
	t.Setenv("MEM0_API_KEY", "") // 防 CI 环境泄漏
	if p := buildMem0Provider(ExternalMemoryConfig{}); p != nil {
		t.Error("无 api_key 应返回 nil")
	}
}

// TestBuildMem0Provider_品牌默认值 对齐 L94-95：
// jiuwenswarm-user/jiuwenswarm → uapclawswarm-user/uapclawswarm（品牌映射）
func TestBuildMem0Provider_品牌默认值(t *testing.T) {
	t.Setenv("MEM0_API_KEY", "k")
	t.Setenv("MEM0_USER_ID", "")
	t.Setenv("MEM0_AGENT_ID", "")

	p := buildMem0Provider(ExternalMemoryConfig{
		Mem0: map[string]any{"api_key": "k"},
	})
	if p == nil {
		t.Fatal("有 api_key 应构建成功")
	}
	// SystemPromptBlock 格式 "Active. User: {user_id}." 断言品牌默认 user
	if !strings.Contains(p.SystemPromptBlock(), "uapclawswarm-user") {
		t.Errorf("SystemPromptBlock = %q, 应含品牌默认 user uapclawswarm-user", p.SystemPromptBlock())
	}
}

// TestBuildMem0Provider_rerank配置 对齐 L96：bool(mem0_cfg.get("rerank", True))
func TestBuildMem0Provider_rerank配置(t *testing.T) {
	t.Setenv("MEM0_API_KEY", "k")
	// 显式 false 覆盖默认 true
	p := buildMem0Provider(ExternalMemoryConfig{
		Mem0: map[string]any{"api_key": "k", "rerank": false},
	})
	if p == nil {
		t.Fatal("有 api_key 应构建成功")
	}
	// 非 bool 类型（如字符串 "yes"）回落默认 true
	p2 := buildMem0Provider(ExternalMemoryConfig{
		Mem0: map[string]any{"api_key": "k", "rerank": "yes"},
	})
	if p2 == nil {
		t.Fatal("非 bool rerank 不影响构建")
	}
}

// TestBuildOpenVikingProvider_无endpoint返回nil 对齐 L127-129
func TestBuildOpenVikingProvider_无endpoint返回nil(t *testing.T) {
	t.Setenv("OPENVIKING_ENDPOINT", "") // 防 CI 环境泄漏
	if p := buildOpenVikingProvider(ExternalMemoryConfig{}); p != nil {
		t.Error("无 endpoint 应返回 nil")
	}
}

// TestBuildOpenVikingProvider_account环境变量回退 对齐 L118：
// 回退链为 account = cfg，其次 OPENVIKING_ACCOUNT 环境变量，最后 "root"
func TestBuildOpenVikingProvider_account环境变量回退(t *testing.T) {
	t.Setenv("OPENVIKING_ACCOUNT", "env-acct")

	p := buildOpenVikingProvider(ExternalMemoryConfig{
		OpenViking: map[string]any{"endpoint": "http://vk"},
	})
	if p == nil {
		t.Fatal("有 endpoint 应构建成功")
	}
	// account=env-acct 经断言途径有限（跨包私有），
	// 此处仅验证 env 非空时不落 root 的构建路径不报错

	// OPENVIKING_USER 同理由 provider 内部处理
	p2 := buildOpenVikingProvider(ExternalMemoryConfig{
		OpenViking: map[string]any{
			"endpoint": "http://vk",
			"account":  "cfg-acct", // cfg 优先于 env
		},
	})
	if p2 == nil {
		t.Fatal("cfg account 优先时应构建成功")
	}
}

// TestBuildOpenVikingProvider_构建 对齐 L110-130：
// OPENVIKING_* env 回退由 provider 内部完成（agentcore 既有测试覆盖内部默认值），
// builder 侧验证构建成功边界
func TestBuildOpenVikingProvider_构建(t *testing.T) {
	p := buildOpenVikingProvider(ExternalMemoryConfig{
		OpenViking: map[string]any{"endpoint": "http://vk"},
	})
	if p == nil {
		t.Fatal("有 endpoint 应构建成功")
	}
	if p.Name() != "openviking" {
		t.Errorf("Name = %q, want openviking", p.Name())
	}
}

// TestBuildOpenJiuwenProvider_构建 对齐 L81-86：BuildOpenJiuwenProviderConfig 组装
func TestBuildOpenJiuwenProvider_构建(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	t.Setenv("EMBED_MODEL", "m1")
	p := buildOpenJiuwenProvider(ExternalMemoryConfig{})
	if p == nil {
		t.Fatal("openjiuwen 分支应构建成功（provider 自身 is_available 宽松）")
	}
	if p.Name() != "openjiuwen" {
		t.Errorf("Name = %q, want openjiuwen", p.Name())
	}
}

// TestBuildOpenJiuwenProvider_mkdir失败 对齐 Python 异常传播：
// _resolve_ltm_dir mkdir 失败 → 整链返回 nil
func TestBuildOpenJiuwenProvider_mkdir失败(t *testing.T) {
	// UAPCLAW_DATA_DIR 指向「文件/子目录」路径 → MkdirAll 失败（父路径是文件）
	blocker := t.TempDir()
	blockFile := blocker + "/blocker"
	if err := writeFile(blockFile, ""); err != nil {
		t.Fatalf("准备阻挡文件失败: %v", err)
	}
	t.Setenv("UAPCLAW_DATA_DIR", blockFile+"/sub")
	// WorkspaceDir 有 sync.Once 缓存，Setenv 后必须重置才能生效
	workspace.SetUserHome(workspace.UserHomeDir())
	defer workspace.SetUserHome(workspace.UserHomeDir())

	p := buildOpenJiuwenProvider(ExternalMemoryConfig{})
	if p != nil {
		t.Error("mkdir 失败应沿链返回 nil（对齐 Python 异常传播）")
	}
}

// TestBuildExternalMemoryRail_成功路径 对齐 L66-75：rail 构造使用 ext_cfg 默认值
func TestBuildExternalMemoryRail_成功路径(t *testing.T) {
	t.Setenv("MEM0_API_KEY", "k")
	cfg := map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{"provider": "mem0"},
	}}
	rail := BuildExternalMemoryRail(cfg, ".", "__default__")
	if rail == nil {
		t.Fatal("应构建成功")
	}
	if _, ok := rail.(*memrail.ExternalMemoryRail); !ok {
		t.Fatalf("类型 = %T", rail)
	}
	// user_id/scope_id 默认值填充已在 TestGetExternalMemoryConfig_默认值填充 覆盖，
	// 此处断言 rail 类型 + 可用 provider 即可
}

// TestBuildExternalMemoryRail_openjiuwen分支 对齐 L54-56：四路分发 case "openjiuwen"
func TestBuildExternalMemoryRail_openjiuwen分支(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	// WorkspaceDir 有 sync.Once 缓存，Setenv 后必须重置才能生效
	workspace.SetUserHome(workspace.UserHomeDir())
	defer workspace.SetUserHome(workspace.UserHomeDir())

	cfg := map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{"provider": "openjiuwen"},
	}}
	rail := BuildExternalMemoryRail(cfg, ".", "__default__")
	if rail == nil {
		t.Fatal("openjiuwen 分支应构建成功")
	}
	if _, ok := rail.(*memrail.ExternalMemoryRail); !ok {
		t.Fatalf("类型 = %T", rail)
	}
}

// TestBuildExternalMemoryRail_openviking分支 对齐 L54-57：四路分发 case "openviking"
func TestBuildExternalMemoryRail_openviking分支(t *testing.T) {
	cfg := map[string]any{"memory": map[string]any{
		"engine": "both",
		"external": map[string]any{
			"provider":   "openviking",
			"openviking": map[string]any{"endpoint": "http://vk"},
		},
	}}
	rail := BuildExternalMemoryRail(cfg, ".", "__default__")
	if rail == nil {
		t.Fatal("openviking 分支应构建成功")
	}
	if _, ok := rail.(*memrail.ExternalMemoryRail); !ok {
		t.Fatalf("类型 = %T", rail)
	}
}

// TestLoadPluginProvider 对齐 L133-142：插件机制不可用恒 nil
func TestLoadPluginProvider(t *testing.T) {
	if p := loadPluginProvider("any", nil); p != nil {
		t.Error("插件机制不可用应返回 nil")
	}
}

// writeFile 写测试文件辅助
func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}

func TestBuildJiuwenSDKConfigDict_全量拼装(t *testing.T) {
	injectTestConfigLoader(t, `embed:
  embed_api_key: ek
  embed_base_url: http://embed/v1/embeddings
  embed_model: bge-m3
`)
	ClearConfigCache()
	defer ClearConfigCache()
	full := map[string]any{"models": map[string]any{"defaults": []any{
		map[string]any{"is_default": false, "model_client_config": map[string]any{"api_base": "http://other", "api_key": "x", "model_name": "m"}},
		map[string]any{"is_default": true, "model_client_config": map[string]any{
			"api_base": "https://dashscope.aliyuncs.com/compatible-mode/v1", "api_key": "lk", "model_name": "qwen", "client_provider": "OpenAI",
		}},
	}}}
	cfg := buildJiuwenSDKConfigDict(map[string]any{
		"kv_type": "sqlite", "kv_url": "redis://bad", "vector_type": "memory", "db_type": "memory",
		"embedder_dim": 768, "log_file": "agent_memory.log", "log_level": "debug",
	}, full)
	globals := cfg["globals"].(map[string]any)
	if globals["embedder_dim"] != 768 || globals["enable_thinking"] != "false" || globals["embedder_ssl_verify"] != "false" || globals["graph_enabled"] != false || globals["rerank_enabled"] != false {
		t.Errorf("globals 固定项错误: %v", globals)
	}
	if globals["log_file"] != "agent_memory.log" || globals["log_level"] != "DEBUG" {
		t.Errorf("log 配置错误: %v", globals)
	}
	if globals["llm_api_key"] != "lk" || globals["llm_model"] != "qwen" || globals["llm_base_url"] == "" {
		t.Errorf("llm 凭证错误: %v", globals)
	}
	if globals["embedder_base_url"] != "http://embed/v1" || globals["embedder_model"] != "bge-m3" || globals["embedder_api_key"] != "ek" {
		t.Errorf("embed 凭证错误: %v", globals)
	}
	if cfg["llm"].(map[string]any)["default"].(map[string]any)["target"] != "dashscope" {
		t.Errorf("llm target 错误: %v", cfg["llm"])
	}
	if cfg["embedder"].(map[string]any)["default"].(map[string]any)["target"] != "openai" {
		t.Errorf("embedder target 错误: %v", cfg["embedder"])
	}
	kv := cfg["kv_store"].(map[string]any)["default"].(map[string]any)
	if kv["target"] != "sqlite" || kv["params"].(map[string]any)["db_path"] != "agent_memory.db" {
		t.Errorf("kv sqlite 错误: %v", kv)
	}
	vec := cfg["vector_store"].(map[string]any)["default"].(map[string]any)
	if vec["target"] != "memory" {
		t.Errorf("vector memory 错误: %v", vec)
	}
	ft := cfg["fulltext_store"].(map[string]any)["default"].(map[string]any)
	if ft["target"] != "memory" {
		t.Errorf("fulltext memory 错误: %v", ft)
	}
	if cfg["tokenizer"].(map[string]any)["default"].(map[string]any)["target"] != "jieba" {
		t.Errorf("tokenizer 错误: %v", cfg["tokenizer"])
	}
}

func TestBuildJiuwenSDKConfigDict_默认值与缺凭证(t *testing.T) {
	injectTestConfigLoader(t, "embed: {}\n")
	ClearConfigCache()
	defer ClearConfigCache()
	cfg := buildJiuwenSDKConfigDict(nil, map[string]any{})
	if _, ok := cfg["llm"]; ok {
		t.Error("无 LLM 凭证不应有 llm 段")
	}
	if _, ok := cfg["embedder"]; ok {
		t.Error("无 embed 凭证不应有 embedder 段")
	}
	kv := cfg["kv_store"].(map[string]any)["default"].(map[string]any)
	if kv["target"] != "sqlite" || kv["params"].(map[string]any)["db_path"] != "agent_memory.db" {
		t.Errorf("默认 kv 错误: %v", kv)
	}
	vec := cfg["vector_store"].(map[string]any)["default"].(map[string]any)
	if vec["target"] != "milvus" || vec["params"].(map[string]any)["uri"] != "http://localhost:19530" || vec["params"].(map[string]any)["metric_type"] != "COSINE" || vec["params"].(map[string]any)["collection"] != "agent_memory_vectors" {
		t.Errorf("默认 vector 错误: %v", vec)
	}
	ft := cfg["fulltext_store"].(map[string]any)["default"].(map[string]any)
	if ft["target"] != "elasticsearch" || ft["params"].(map[string]any)["hosts"] != "http://localhost:9200" {
		t.Errorf("默认 fulltext 错误: %v", ft)
	}
	// 三个后端 memory 分支
	cfg2 := buildJiuwenSDKConfigDict(map[string]any{"kv_type": "memory", "vector_type": "memory", "db_type": "memory"}, map[string]any{})
	for _, key := range []string{"kv_store", "vector_store", "fulltext_store"} {
		if cfg2[key].(map[string]any)["default"].(map[string]any)["target"] != "memory" {
			t.Errorf("%s memory 分支错误: %v", key, cfg2[key])
		}
	}
	// redis / milvus / elasticsearch 自定义 URL
	cfg3 := buildJiuwenSDKConfigDict(map[string]any{
		"kv_type": "redis", "kv_url": "redis://r:6379/1", "vector_type": "milvus", "vector_url": "http://m:19531", "db_type": "elasticsearch", "db_url": "http://es:9201",
	}, map[string]any{})
	if cfg3["kv_store"].(map[string]any)["default"].(map[string]any)["params"].(map[string]any)["url"] != "redis://r:6379/1" {
		t.Errorf("redis url 错误")
	}
	if cfg3["vector_store"].(map[string]any)["default"].(map[string]any)["params"].(map[string]any)["uri"] != "http://m:19531" {
		t.Errorf("milvus uri 错误")
	}
	if cfg3["fulltext_store"].(map[string]any)["default"].(map[string]any)["params"].(map[string]any)["hosts"] != "http://es:9201" {
		t.Errorf("es hosts 错误")
	}
}

func TestStripEmbeddingsSuffix(t *testing.T) {
	cases := map[string]string{
		"http://x/v1/embeddings": "http://x/v1",
		"http://x/v1/embedding/": "http://x/v1",
		"http://x/v1":            "http://x/v1",
		"":                       "",
	}
	for in, want := range cases {
		if got := stripEmbeddingsSuffix(in); got != want {
			t.Errorf("strip(%q)=%q, want %q", in, got, want)
		}
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	if v, ok := os.LookupEnv(key); ok {
		_ = os.Unsetenv(key)
		t.Cleanup(func() { _ = os.Setenv(key, v) })
	}
}

func TestBuildLakebaseProvider_配置与回退(t *testing.T) {
	for _, k := range []string{"LAKEBASE_API_KEY", "LAKEBASE_API_URL", "LAKEBASE_MEM_BASE_ID", "LAKEBASE_DATABASE_ID"} {
		unsetEnv(t, k)
	}
	t.Setenv("LAKEBASE_API_KEY", "")
	p := buildLakebaseProvider(ExternalMemoryConfig{})
	if p != nil {
		t.Error("无 api_key 应返回 nil")
	}
	p = buildLakebaseProvider(ExternalMemoryConfig{Lakebase: map[string]any{
		"api_key": "lb-key", "base_url": "http://lb/api/v1", "base_id": "b1", "database_id": "d1", "timeout": 30.0,
	}})
	if p == nil || !p.IsAvailable() {
		t.Fatal("配置完整应构建成功")
	}
	lb, ok := p.(*ext.LakeBaseProvider)
	if !ok || lb.CurrentBaseID() != "b1" {
		t.Fatalf("类型/baseID 错误: %T", p)
	}
	// env 回退 + 默认
	t.Setenv("LAKEBASE_API_KEY", "env-key")
	t.Setenv("LAKEBASE_API_URL", "http://env-lb/api/v1")
	t.Setenv("LAKEBASE_MEM_BASE_ID", "env-base")
	t.Setenv("LAKEBASE_DATABASE_ID", "env-db")
	p2 := buildLakebaseProvider(ExternalMemoryConfig{Lakebase: map[string]any{}})
	lb2 := p2.(*ext.LakeBaseProvider)
	if lb2 == nil || !lb2.IsAvailable() {
		t.Fatal("env 回退应可用")
	}
	// 默认 base_url/base_id/database_id（仅 api_key，env 置空视同缺失）
	t.Setenv("LAKEBASE_API_URL", "")
	t.Setenv("LAKEBASE_MEM_BASE_ID", "")
	t.Setenv("LAKEBASE_DATABASE_ID", "")
	p3 := buildLakebaseProvider(ExternalMemoryConfig{Lakebase: map[string]any{"api_key": "k"}})
	if p3 == nil {
		t.Fatal("默认值应可构建")
	}
}

func TestBuildJiuwenProvider_Server分支(t *testing.T) {
	for _, k := range []string{"JIUWEN_MEMORY_MODE", "JIUWEN_MEMORY_TENANT_ID", "JIUWEN_MEMORY_USER_ID", "JIUWEN_MEMORY_BASE_URL", "JIUWEN_MEMORY_API_KEY"} {
		unsetEnv(t, k)
	}
	p := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{
		"mode": "server", "tenant_id": "org1",
		"server": map[string]any{"base_url": "http://mem2:8137", "api_key": "k", "read_timeout": 0, "write_timeout": 10.0},
	}}, nil)
	if p == nil {
		t.Fatal("server 配置完整应构建成功")
	}
	jp, ok := p.(*ext.JiuwenMemoryProvider)
	if !ok || jp.Mode() != "server" || jp.Name() != "jiuwen_memory" {
		t.Fatalf("类型/模式错误: %T", p)
	}
	// 显式空 env 覆盖默认 URL → unavailable 返回 nil（Python os.environ.get 语义）
	t.Setenv("JIUWEN_MEMORY_BASE_URL", "")
	p2 := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{"mode": "server", "server": map[string]any{"base_url": ""}}}, nil)
	if p2 != nil {
		t.Errorf("base_url 为空且 env 显式为空应返回 nil, got %T", p2)
	}
	// 顶层兼容 base_url + env
	t.Setenv("JIUWEN_MEMORY_BASE_URL", "http://env-mem2:8137")
	t.Setenv("JIUWEN_MEMORY_API_KEY", "ek")
	t.Setenv("JIUWEN_MEMORY_TENANT_ID", "env-tenant")
	p3 := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{"mode": "server"}}, nil)
	if p3 == nil {
		t.Fatal("env base_url 应构建成功")
	}
	// infer_turns/save_assistant_turns 传参
	p4 := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{
		"mode": "server", "infer_turns": false, "save_assistant_turns": true,
		"server": map[string]any{"base_url": "http://x"},
	}}, nil)
	if p4 == nil {
		t.Fatal("infer/save 配置应构建成功")
	}
}

func TestBuildJiuwenProvider_SDK分支failClosed(t *testing.T) {
	unsetEnv(t, "JIUWEN_MEMORY_MODE")
	p := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{
		"mode": "sdk", "sdk": map[string]any{"kv_type": "memory"},
	}}, map[string]any{})
	if p != nil {
		t.Errorf("Go 无 SDK 内核应 fail-closed 返回 nil, got %T", p)
	}
}

func TestBuildExternalMemoryRail_新增两路分支(t *testing.T) {
	cfgLB := map[string]any{"memory": map[string]any{
		"engine": "both", "external": map[string]any{"provider": "lakebase", "lakebase": map[string]any{"api_key": "k", "base_url": "http://lb"}},
	}}
	if rail := BuildExternalMemoryRail(cfgLB, ".", "__default__"); rail == nil {
		t.Error("lakebase 分支应构建成功")
	}
	cfgJM := map[string]any{"memory": map[string]any{
		"engine": "both", "external": map[string]any{"provider": "jiuwenmemory", "jiuwen": map[string]any{
			"mode": "server", "server": map[string]any{"base_url": "http://mem2"},
		}},
	}}
	if rail := BuildExternalMemoryRail(cfgJM, ".", "__default__"); rail == nil {
		t.Error("jiuwenmemory 分支应构建成功")
	}
}

func TestBuildExternalMemoryRail_sessionID透传(t *testing.T) {
	t.Setenv("MEM0_API_KEY", "k")
	cfg := map[string]any{"memory": map[string]any{
		"engine": "both", "external": map[string]any{"provider": "mem0"},
	}}
	rail := BuildExternalMemoryRail(cfg, ".", "sess-123")
	if rail == nil {
		t.Fatal("应构建成功")
	}
	rv := reflect.ValueOf(rail).Elem().FieldByName("sessionID")
	if !rv.IsValid() || rv.String() != "sess-123" {
		t.Errorf("rail.sessionID = %q, want sess-123", rv.String())
	}
}

func TestJiuwenBuilder辅助函数(t *testing.T) {
	if strCfgDefault("", "d") != "d" || strCfgDefault("x", "d") != "x" || strCfgDefault(1, "d") != "d" {
		t.Error("strCfgDefault 错误")
	}
	if intValDefault(int(2), 9) != 2 || intValDefault(int64(3), 9) != 3 || intValDefault(float64(4), 9) != 4 || intValDefault("5", 9) != 5 || intValDefault("bad", 9) != 9 || intValDefault(0, 9) != 9 || intValDefault(nil, 9) != 9 {
		t.Error("intValDefault 错误")
	}
	if f, ok := anyToFloat(int(1)); !ok || f != 1 {
		t.Error("anyToFloat int 错误")
	}
	if f, ok := anyToFloat(int64(2)); !ok || f != 2 {
		t.Error("anyToFloat int64 错误")
	}
	if f, ok := anyToFloat(float32(3)); !ok || f != 3 {
		t.Error("anyToFloat float32 错误")
	}
	if f, ok := anyToFloat("4.5"); !ok || f != 4.5 {
		t.Error("anyToFloat string 错误")
	}
	if _, ok := anyToFloat("bad"); ok {
		t.Error("anyToFloat invalid 错误")
	}
	if f, ok := anyToFloat(nil); ok || f != 0 {
		t.Error("anyToFloat nil 错误")
	}
	unsetEnv(t, "TEST_LOOKUP_ENV_KEY")
	if lookupEnvDefault("TEST_LOOKUP_ENV_KEY", "def") != "def" {
		t.Error("lookupEnvDefault 默认值错误")
	}
	t.Setenv("TEST_LOOKUP_ENV_KEY", "v")
	if lookupEnvDefault("TEST_LOOKUP_ENV_KEY", "def") != "v" {
		t.Error("lookupEnvDefault 取值错误")
	}
	if jiuwenSeconds(0, 0, 30, 30) != 30 || jiuwenSeconds("45", nil, 30, 30) != 45 || jiuwenSeconds(-5, nil, 30, 30) != 30 {
		t.Error("jiuwenSeconds 错误")
	}
}

func TestBuildJiuwenProvider_顶层配置与默认回退(t *testing.T) {
	for _, k := range []string{"JIUWEN_MEMORY_MODE", "JIUWEN_MEMORY_TENANT_ID", "JIUWEN_MEMORY_USER_ID", "JIUWEN_MEMORY_BASE_URL", "JIUWEN_MEMORY_API_KEY"} {
		unsetEnv(t, k)
	}
	p := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{
		"mode": "server", "base_url": "http://top-level:8137", "api_key": "tk",
		"read_timeout": "45", "write_timeout": 200.0,
	}}, nil)
	if p == nil {
		t.Fatal("顶层配置应构建成功")
	}
	jp := p.(*ext.JiuwenMemoryProvider)
	if jp.Mode() != "server" {
		t.Error("应 server 模式")
	}
	// 未配置 base_url 与环境变量：默认 http://127.0.0.1:8137 可构建
	p2 := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{"mode": "server"}}, nil)
	if p2 == nil {
		t.Error("默认 base_url 应可构建")
	}
	// 未知 mode 走 server 分支
	p3 := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{"mode": "weird", "base_url": "http://x"}}, nil)
	if p3 == nil {
		t.Error("未知 mode 应回落 server 分支")
	}
	// SDK 无凭证也应 fail-closed
	p4 := buildJiuwenProvider(ExternalMemoryConfig{Jiuwen: map[string]any{"mode": "sdk"}}, nil)
	if p4 != nil {
		t.Error("sdk 应 fail-closed")
	}
}
