package memory

import (
	"os"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	memrail "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/memory"
)

// TestBuildExternalMemoryRail_provider为空 对齐 Python L41-43：无 provider 返回 None
func TestBuildExternalMemoryRail_provider为空(t *testing.T) {
	cfg := map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{},
	}}
	if rail := BuildExternalMemoryRail(cfg, "."); rail != nil {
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
		if rail := BuildExternalMemoryRail(cfg, "."); rail != nil {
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
	rail := BuildExternalMemoryRail(cfg, ".")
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
	rail := BuildExternalMemoryRail(cfg, ".")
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
	rail := BuildExternalMemoryRail(cfg, ".")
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
	rail := BuildExternalMemoryRail(cfg, ".")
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
