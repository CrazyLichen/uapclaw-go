package adapter

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagents"
	commrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestNewCodeAdapter 测试 CodeAdapter 构造函数。
func TestNewCodeAdapter(t *testing.T) {
	c := NewCodeAdapter()

	// deep 非空
	if c.deep == nil {
		t.Error("deep 不应为 nil")
	}

	// isCodeAgent = true 场景
	if !c.deep.isCodeAgent {
		t.Error("isCodeAgent 应为 true")
	}

	// forceEnglishRuntimePrompt = true 场景
	if !c.forceEnglishRuntimePrompt {
		t.Error("forceEnglishRuntimePrompt 应为 true")
	}

	// agentName 继承 DeepAdapter 默认值
	if c.deep.agentName != "main_agent" {
		t.Errorf("agentName = %q, want %q", c.deep.agentName, "main_agent")
	}
}

// TestCodeAdapter_接口满足性 编译期检查 CodeAdapter 实现 AgentAdapter 接口。
func TestCodeAdapter_接口满足性(t *testing.T) {
	var _ AgentAdapter = (*CodeAdapter)(nil)
}

// TestCodeAdapter_CreateInstance_dreamingMode 测试 CodeAdapter 固定 dreaming_mode="code"。
func TestCodeAdapter_CreateInstance_dreamingMode(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()

	err := c.CreateInstance(ctx, nil, "code", "", nil)
	if err != nil {
		t.Fatalf("CreateInstance error: %v", err)
	}
	if c.deep.dreamingMode != "code" {
		t.Errorf("dreamingMode = %q, want %q", c.deep.dreamingMode, "code")
	}
	if c.deep.isCodeAgent != true {
		t.Errorf("isCodeAgent = %v, want true", c.deep.isCodeAgent)
	}
}

// TestCodeAdapter_CreateInstance_mode存储 测试 mode/subMode 存储。
func TestCodeAdapter_CreateInstance_mode存储(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()

	err := c.CreateInstance(ctx, nil, "agent.code.plan", "plan", nil)
	if err != nil {
		t.Fatalf("CreateInstance error: %v", err)
	}
	if c.deep.mode != "agent.code.plan" {
		t.Errorf("mode = %q, want %q", c.deep.mode, "agent.code.plan")
	}
	if c.deep.subMode != "plan" {
		t.Errorf("subMode = %q, want %q", c.deep.subMode, "plan")
	}
}

// TestCodeAdapter_Cleanup 测试 Cleanup 委托。
func TestCodeAdapter_Cleanup(t *testing.T) {
	c := NewCodeAdapter()
	if err := c.Cleanup(); err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}
}

// TestCodeAdapter_ProcessInterrupt_委托 测试 ProcessInterrupt 委托 DeepAdapter。
func TestCodeAdapter_ProcessInterrupt_委托(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	params, _ := json.Marshal(map[string]any{"intent": "cancel"})
	req := schema.NewAgentRequest("req-1", "ch-1", schema.ReqMethod("chat.send"), params)
	resp, err := c.ProcessInterrupt(ctx, req)
	if err != nil {
		t.Errorf("ProcessInterrupt error: %v", err)
	}
	if resp == nil {
		t.Error("ProcessInterrupt 返回 nil 响应")
	}
}

// TestCodeAdapter_HandleUserAnswer_委托 测试 HandleUserAnswer 委托。
func TestCodeAdapter_HandleUserAnswer_委托(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	params, _ := json.Marshal(map[string]any{"request_id": "test_123", "answers": []any{}})
	req := schema.NewAgentRequest("req-1", "ch-1", schema.ReqMethod("chat.user_answer"), params)
	resp, err := c.HandleUserAnswer(ctx, req)
	if err != nil {
		t.Errorf("HandleUserAnswer error: %v", err)
	}
	if resp == nil {
		t.Error("HandleUserAnswer 返回 nil 响应")
	}
}

// TestCodeAdapter_HandleHeartbeat_委托 测试 HandleHeartbeat 委托。
func TestCodeAdapter_HandleHeartbeat_委托(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	sid := "normal_session"
	req := schema.NewAgentRequest("req-1", "ch-1", schema.ReqMethod("chat.send"), nil,
		schema.WithAgentSessionID(sid),
	)
	resp, err := c.HandleHeartbeat(ctx, req)
	if err != nil {
		t.Errorf("HandleHeartbeat error: %v", err)
	}
	if resp != nil {
		t.Errorf("非 heartbeat 应返回 nil，got %v", resp)
	}
}

// TestCodeAdapter_ProcessMessageImpl_未初始化 测试未初始化时返回错误。
func TestCodeAdapter_ProcessMessageImpl_未初始化(t *testing.T) {
	c := NewCodeAdapter()
	// 10.3.28f：本用例测方法体（instance 为 nil 时的降级分支），不是根分流。
	// 标记 session-scoped 让分流头跳过；根分流由 *分流到child 用例覆盖。
	c.deep.MarkAsSessionScoped("test-session")
	ctx := t.Context()
	req := schema.NewAgentRequest("req-1", "ch-1", schema.ReqMethod("chat.send"), nil)
	_, err := c.ProcessMessageImpl(ctx, req, nil)
	if err == nil {
		t.Error("instance=nil 时应返回错误")
	}
}

// TestCodeAdapter_ProcessMessageStreamImpl_未初始化 测试未初始化时返回错误。
func TestCodeAdapter_ProcessMessageStreamImpl_未初始化(t *testing.T) {
	c := NewCodeAdapter()
	// 10.3.28f：本用例测方法体（instance 为 nil 时的降级分支），不是根分流。
	// 标记 session-scoped 让分流头跳过；根分流由 *分流到child 用例覆盖。
	c.deep.MarkAsSessionScoped("test-session")
	ctx := t.Context()
	req := schema.NewAgentRequest("req-1", "ch-1", schema.ReqMethod("chat.send"), nil)
	_, err := c.ProcessMessageStreamImpl(ctx, req, nil)
	if err == nil {
		t.Error("instance=nil 时应返回错误")
	}
}

// TestCodeAdapter_ReloadAgentConfig_根无instance不报错 与 DeepAdapter 同语义：
// 根的 instance 为空时不报错也不惰建（上游 _reload_agent_config :13623-13630）。
func TestCodeAdapter_ReloadAgentConfig_根无instance不报错(t *testing.T) {
	c := NewCodeAdapter()
	if err := c.ReloadAgentConfig(t.Context(), nil, nil, "", nil); err != nil {
		t.Errorf("根的 instance 为空时不应报错，实际 %v", err)
	}
	if c.deep.instance != nil {
		t.Error("根不应因此惰建 instance")
	}
}

// TestCodeAdapter_ReloadAgentConfig_child无instance报错 child 的 instance 为空时报错。
func TestCodeAdapter_ReloadAgentConfig_child无instance报错(t *testing.T) {
	c := NewCodeAdapter()
	c.deep.MarkAsSessionScoped("s1")
	if err := c.ReloadAgentConfig(t.Context(), nil, nil, "", nil); err == nil {
		t.Error("child 的 instance 为 nil 时应返回错误")
	}
}

// TestCodeAdapter_CompressContext_委托 测试 CompressContext 委托。
func TestCodeAdapter_CompressContext_委托(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	result, err := c.CompressContext(ctx, "s1", nil, false, nil)
	if err != nil {
		t.Errorf("CompressContext 无实例应返回 nil error, got %v", err)
	}
	if result == nil || result["result"] != "noop" {
		t.Errorf("CompressContext 无实例应返回 {result: noop}, got %v", result)
	}
}

// TestCodeAdapter_GetContextUsage_委托 测试 GetContextUsage 委托。
func TestCodeAdapter_GetContextUsage_委托(t *testing.T) {
	c := NewCodeAdapter()
	// 10.3.28f：本用例测方法体（instance 为 nil 时的降级分支），不是根分流。
	// 标记 session-scoped 让分流头跳过；根分流由 *分流到child 用例覆盖。
	c.deep.MarkAsSessionScoped("test-session")
	ctx := t.Context()
	result, err := c.GetContextUsage(ctx, "s1")
	if result != nil || err != nil {
		t.Errorf("GetContextUsage 无实例应返回 nil, nil")
	}
}

// TestCodeAdapter_GenerateRecap_委托 测试 GenerateRecap 委托。
func TestCodeAdapter_GenerateRecap_委托(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	result, err := c.GenerateRecap(ctx, "s1")
	if err != nil {
		t.Errorf("GenerateRecap 无实例应返回 nil error, got %v", err)
	}
	if result == nil || result["status"] != "no_turn" {
		t.Errorf("GenerateRecap 无实例应返回 {status: no_turn}, got %v", result)
	}
}

// TestCodeAdapter_TryStartDreaming_委托 测试 TryStartDreaming 委托。
func TestCodeAdapter_TryStartDreaming_委托(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	// dreamingMode 未设置（空），应跳过
	if err := c.TryStartDreaming(ctx, nil); err != nil {
		t.Errorf("TryStartDreaming error = %v", err)
	}
}

// TestCodeAdapter_TryStopDreaming_委托 测试 TryStopDreaming 委托。
func TestCodeAdapter_TryStopDreaming_委托(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	if err := c.TryStopDreaming(ctx); err != nil {
		t.Errorf("TryStopDreaming error = %v", err)
	}
}

// TestCodeAdapter_AbortOnGatewayDisconnect_委托 测试 AbortOnGatewayDisconnect 委托。
func TestCodeAdapter_AbortOnGatewayDisconnect_委托(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	// 不应 panic
	c.AbortOnGatewayDisconnect(ctx)
}

// TestCodeAdapter_UpdateRuntimeConfig_ForceEnglish 测试 CodeAdapter 覆写的 updateRuntimeConfig 包含 SetForceEnglish。
// Python: JiuwenClawCodeAdapter._update_runtime_config() — 完全覆写，包含 set_force_english
func TestCodeAdapter_UpdateRuntimeConfig_ForceEnglish(t *testing.T) {
	c := NewCodeAdapter()
	c.deep.configCache = map[string]any{"preferred_language": "en"}
	ctx := t.Context()

	// 构造 RuntimePromptRail，挂到 deep 上
	rail := commrails.NewRuntimePromptRail("en", "web")
	c.deep.runtimePromptRail = rail

	config := &runtimeConfig{
		CWD:       "/tmp/cwd",
		Mode:      "code",
		SessionID: "acp_s1",
	}
	c.updateRuntimeConfig(ctx, config)

	// 验证 runtime_state.yaml 被写入
	// 15.20 ⑧：runtime_state 按 session 隔离（writer 传 session 文件）
	yamlPath := commrails.RuntimeStatePath("acp_s1")
	raw := readRuntimeStateYAMLWithRetry(t, yamlPath)

	// Channel 应来自 sessionID 前缀
	if v, _ := raw["channel"].(string); v != "acp" {
		t.Errorf("channel = %q, want %q", v, "acp")
	}

	// Mode 应为 "code"（不在 modeDisplayMap 中，直接显示原值）
	if v, _ := raw["mode"].(string); v != "code" {
		t.Errorf("mode = %q, want %q", v, "code")
	}
}

// TestCodeAdapter_UpdateRuntimeConfig_OutputLanguage 测试 CodeAdapter 用 resolveOutputLanguage 写 YAML。
// Python CodeAdapter 差异: _write_runtime_state(language=self._resolve_output_language(), ...)
func TestCodeAdapter_UpdateRuntimeConfig_OutputLanguage(t *testing.T) {
	c := NewCodeAdapter()
	// CodeAdapter.resolveRuntimeLanguage() 默认返回 "en"
	// CodeAdapter.resolveOutputLanguage() 委托 deep.resolveRuntimeLanguage()
	// 当 preferred_language=zh 时: resolveRuntimeLanguage → "en", resolveOutputLanguage → "cn"
	c.deep.configCache = map[string]any{"preferred_language": "zh"}
	ctx := t.Context()

	c.deep.runtimePromptRail = commrails.NewRuntimePromptRail("en", "web")

	config := &runtimeConfig{
		CWD:  "/tmp/cwd",
		Mode: "code",
	}
	c.updateRuntimeConfig(ctx, config)

	// 验证 YAML 中 language 来自 resolveOutputLanguage（"cn"）而非 resolveRuntimeLanguage（"en"）
	// 15.20 ⑧：runtime_state 按 session 隔离（writer 传 session 文件）
	yamlPath := commrails.RuntimeStatePath("acp_s1")
	raw := readRuntimeStateYAMLWithRetry(t, yamlPath)

	if v, _ := raw["language"].(string); v != "cn" {
		t.Errorf("language = %q, want %q（来自 resolveOutputLanguage）", v, "cn")
	}
}

// TestCodeAdapter_UpdateRuntimeConfig_nil配置 测试 CodeAdapter.updateRuntimeConfig 传入 nil 不 panic。
func TestCodeAdapter_UpdateRuntimeConfig_nil配置(t *testing.T) {
	c := NewCodeAdapter()
	ctx := t.Context()
	// 不应 panic
	c.updateRuntimeConfig(ctx, nil)
}

// TestCodeAdapter_CreateInstance_agentWorkspaceDir路径 测试 agentWorkspaceDir 对齐
// Python get_agent_workspace_dir() = {DATA_DIR}/agent/workspace（interface_code.py:250，
// utils.py:1294 get_agent_root_dir()/"workspace"）。
// 回归背景：曾误用 AgentRootDir()（少一层 /workspace），导致 coding_memory/user_todos
// 落盘到 {DATA_DIR}/agent/coding_memory 而非 {DATA_DIR}/agent/workspace/coding_memory。
func TestCodeAdapter_CreateInstance_agentWorkspaceDir路径(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
	// 模拟已初始化：创建 config 目录防 getResolvedPaths 回退 ResourcesDir
	if err := os.MkdirAll(filepath.Join(tmpDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}

	c := NewCodeAdapter()
	ctx := t.Context()
	if err := c.CreateInstance(ctx, map[string]any{}, "agent.work.plan", "", nil); err != nil {
		t.Fatalf("CreateInstance error: %v", err)
	}

	want := filepath.Join(tmpDir, "agent", "workspace")
	if c.deep.agentWorkspaceDir != want {
		t.Errorf("agentWorkspaceDir = %q, want %q", c.deep.agentWorkspaceDir, want)
	}
}

// TestCodeAdapter_CreateInstance_configBase已缓存 测试 configBase 缓存到 deep 字段。
// 回归背景：CodeAdapter.CreateInstance 曾漏存（DeepAdapter 步骤 6 有此赋值，
// deep_adapter.go:412），导致 getToolCards 中 c.deep.configBase["acp_agents"] 恒为 nil，
// acp_chat 永不激活。
func TestCodeAdapter_CreateInstance_configBase已缓存(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
	// 模拟已初始化：创建 config 目录 + 最小 config.yaml（含顶层 models 段供断言）
	if err := os.MkdirAll(filepath.Join(tmpDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	minimalYAML := "models:\n  defaults: []\nmodes:\n  code:\n    tools: []\n    rails: []\n"
	if err := os.WriteFile(filepath.Join(tmpDir, "config", "config.yaml"), []byte(minimalYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	c := NewCodeAdapter()
	ctx := t.Context()
	if err := c.CreateInstance(ctx, map[string]any{}, "agent.work.plan", "", nil); err != nil {
		t.Fatalf("CreateInstance error: %v", err)
	}

	if c.deep.configBase == nil {
		t.Fatal("configBase 应缓存到 deep 字段（getToolCards 读取 acp_agents 依赖它）")
	}
	if _, ok := c.deep.configBase["models"]; !ok {
		t.Error("configBase 应包含顶层 models 段")
	}
}

// TestCodeAdapter_ResolveEmbeddingConfig_顶层embed段 测试 embedding 配置从顶层 embed 段读取。
// Python: create_coding_memory_rail(config=get_config()) → config.get("embed")
// （interface_code.py:121，默认 config.yaml 顶层 L350 即有 embed 段）。
// 回归背景：曾误读 configCache（react 段），导致顶层 embed 配置永远读不到、静默降级。
func TestCodeAdapter_ResolveEmbeddingConfig_顶层embed段(t *testing.T) {
	c := NewCodeAdapter()
	// 模拟 CreateInstance 后的 configBase（顶层 embed 段，非 react.embed）
	c.deep.configBase = map[string]any{
		"embed": map[string]any{
			"embed_api_key":  "test-key",
			"embed_base_url": "http://127.0.0.1:1",
			"embed_model":    "text-embedding-test",
		},
	}
	// configCache 只有 react 段内容（不含 embed）——修复后不应从这里读
	c.deep.configCache = map[string]any{
		"agent_name": "main_agent",
	}

	emb := c.resolveEmbeddingConfig()
	if emb == nil {
		t.Fatal("顶层 embed 段存在时应返回 EmbeddingConfig")
	}
	if emb.APIKey != "test-key" {
		t.Errorf("APIKey = %q, want %q", emb.APIKey, "test-key")
	}
	if emb.BaseURL != "http://127.0.0.1:1" {
		t.Errorf("BaseURL = %q, want %q", emb.BaseURL, "http://127.0.0.1:1")
	}
	if emb.ModelName != "text-embedding-test" {
		t.Errorf("ModelName = %q, want %q", emb.ModelName, "text-embedding-test")
	}
}

// TestCodeAdapter_ResolveEmbeddingConfig_无embed段降级 测试无 embed 段时返回 nil（buildCodingMemoryRail 降级空配置）。
func TestCodeAdapter_ResolveEmbeddingConfig_无embed段降级(t *testing.T) {
	c := NewCodeAdapter()
	c.deep.configBase = map[string]any{"models": map[string]any{}}
	c.deep.configCache = map[string]any{}

	if emb := c.resolveEmbeddingConfig(); emb != nil {
		t.Errorf("无 embed 段时应返回 nil, got %+v", emb)
	}
}

// TestFlattenStringDirs 验证附加目录配置值的展平规则（对齐 Python 的 str/list 两分支）。
func TestFlattenStringDirs(t *testing.T) {
	listSep := string(os.PathListSeparator)

	// 字符串按 PathListSeparator 切分并 trim；空项丢弃
	got := flattenStringDirs(" /a " + listSep + "/b" + listSep + "")
	if len(got) != 2 || got[0] != "/a" || got[1] != "/b" {
		t.Errorf("string 分支 = %v, want [/a /b]", got)
	}

	// []any（YAML/JSON 反序列化主流形态）
	gotAny := flattenStringDirs([]any{"/c", " /d ", ""})
	if len(gotAny) != 2 || gotAny[0] != "/c" || gotAny[1] != "/d" {
		t.Errorf("[]any 分支 = %v, want [/c /d]", gotAny)
	}

	// nil 与其他类型 → 空切片（非 nil，确保「已配置但为空」可区分）
	if gotNil := flattenStringDirs(nil); gotNil == nil || len(gotNil) != 0 {
		t.Errorf("nil 应返回空非 nil 切片, got %v (nil? %t)", gotNil, gotNil == nil)
	}
	if gotInt := flattenStringDirs(42); len(gotInt) != 0 {
		t.Errorf("非字符串类型应返回空切片, got %v", gotInt)
	}
}

// TestProjectMemoryAdditionalDirectories_三级回退 验证 overrides → configCache → env 的优先级。
func TestProjectMemoryAdditionalDirectories_三级回退(t *testing.T) {
	t.Setenv("UAPCLAWSWARM_ADDITIONAL_DIRECTORIES", "/from/env")

	// 1) 未配置任何一级 → 回退 env
	c := NewCodeAdapter()
	if got := c.projectMemoryAdditionalDirectories(); len(got) != 1 || got[0] != "/from/env" {
		t.Errorf("仅 env 时 = %v, want [/from/env]", got)
	}

	// 2) 配置了 configCache → env 不参与
	c = NewCodeAdapter()
	c.deep.configCache = map[string]any{
		"project_memory": map[string]any{"additional_directories": []any{"/from/config"}},
	}
	if got := c.projectMemoryAdditionalDirectories(); len(got) != 1 || got[0] != "/from/config" {
		t.Errorf("configCache 存在时 = %v, want [/from/config]", got)
	}

	// 3) instanceOverrides 优先于 configCache
	c = NewCodeAdapter()
	c.deep.configCache = map[string]any{
		"project_memory": map[string]any{"additional_directories": []any{"/from/config"}},
	}
	c.deep.instanceOverrides = map[string]any{
		"project_memory_additional_directories": []any{"/from/override"},
	}
	if got := c.projectMemoryAdditionalDirectories(); len(got) != 1 || got[0] != "/from/override" {
		t.Errorf("overrides 应最优先, got %v", got)
	}
}

// TestUpdateRailsForMode_不因canonicalMode回落Deep分支 回归（S-01）：
// 真实入参是 "agent.code.normal"/"agent.code.plan"/"team.code.normal"（handle_message 回写 canonical
// 串），旧门控 `mode != "code"` 恒真，会把 code 会话交给 DeepAdapter 的 agent 分支
// 处理（卸载 SubagentRail 且永不重建）。此处以「Deep 分支产生的 rail 字段」为观察点。
func TestUpdateRailsForMode_不因canonicalMode回落Deep分支(t *testing.T) {
	for _, mode := range []string{"code", "agent.code.normal", "agent.code.plan", "team.code.normal"} {
		c := NewCodeAdapter()
		c.updateRailsForMode(context.Background(), mode)
		if c.deep.contextProcessorRail != nil {
			t.Fatalf("%q: 不应回落到 DeepAdapter.updateAgentModeRails（ContextProcessorRail 被创建）", mode)
		}
		if c.deep.contextAssembleRail != nil {
			t.Fatalf("%q: 不应回落到 DeepAdapter.updateAgentModeRails（ContextAssembleRail 被创建）", mode)
		}
	}
}

// TestCodeAdapterBuildConfiguredSubagents_BrowserAgent 验证 browser runtime 开启时
// 装配 browser_agent，并注入 BROWSER_DRIVER / BROWSER_MANAGED_BINARY 默认值。
func TestCodeAdapterBuildConfiguredSubagents_BrowserAgent(t *testing.T) {
	t.Setenv("PLAYWRIGHT_RUNTIME_MCP_ENABLED", "true")
	t.Setenv("BROWSER_RUNTIME_MCP_ENABLED", "")
	t.Setenv("BROWSER_DRIVER", "")
	t.Setenv("BROWSER_MANAGED_BINARY", "")

	c := newCodeAdapterWithModel(t)
	specs, _ := c.buildConfiguredSubagents(map[string]any{
		"max_iterations": 20,
		"subagents": map[string]any{
			"browser_agent": map[string]any{"max_iterations": 7},
		},
	}, map[string]any{
		"browser": map[string]any{"chrome_path": "/opt/chrome"},
	})

	browser := findSubagentSpecByName(specs, subagents.BrowserAgentFactoryName)
	if browser == nil {
		t.Fatal("browser runtime 开启时应装配 browser_agent")
	}
	if browser.MaxIterations != 7 {
		t.Errorf("browser_agent MaxIterations = %d, want 7", browser.MaxIterations)
	}
	if got := os.Getenv("BROWSER_DRIVER"); got != "managed" {
		t.Errorf("BROWSER_DRIVER = %q, want %q", got, "managed")
	}
	if got := os.Getenv("BROWSER_MANAGED_BINARY"); got != "/opt/chrome" {
		t.Errorf("BROWSER_MANAGED_BINARY = %q, want %q", got, "/opt/chrome")
	}
}

// TestCodeAdapterBuildConfiguredSubagents_BrowserRuntime未开启 验证 runtime 关闭时不装配。
func TestCodeAdapterBuildConfiguredSubagents_BrowserRuntime未开启(t *testing.T) {
	t.Setenv("PLAYWRIGHT_RUNTIME_MCP_ENABLED", "false")
	t.Setenv("BROWSER_RUNTIME_MCP_ENABLED", "")

	c := newCodeAdapterWithModel(t)
	specs, _ := c.buildConfiguredSubagents(map[string]any{
		"subagents": map[string]any{
			"browser_agent": map[string]any{"enabled": true},
		},
	}, map[string]any{})

	if got := findSubagentSpecByName(specs, subagents.BrowserAgentFactoryName); got != nil {
		t.Fatal("browser runtime 未开启时不应装配 browser_agent")
	}
}

// TestCodeAdapterBuildConfiguredSubagents_CodeAgentMaxIterations 验证 code_agent
// 迭代上限按 code_agent.max_iterations → react.max_iterations → 100 回退（interface_code.py:2586-2588）。
func TestCodeAdapterBuildConfiguredSubagents_CodeAgentMaxIterations(t *testing.T) {
	tests := []struct {
		name     string
		reactMax int
		codeCfg  map[string]any
		want     int
	}{
		{
			name:     "子段优先",
			reactMax: 20,
			codeCfg:  map[string]any{"enabled": true, "max_iterations": 7},
			want:     7,
		},
		{
			name:     "回退react",
			reactMax: 20,
			codeCfg:  map[string]any{"enabled": true},
			want:     20,
		},
		{
			name:     "回退默认100",
			reactMax: 0,
			codeCfg:  map[string]any{"enabled": true},
			want:     100,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCodeAdapterWithModel(t)
			config := map[string]any{
				"subagents": map[string]any{"code_agent": tt.codeCfg},
			}
			if tt.reactMax > 0 {
				config["max_iterations"] = tt.reactMax
			}

			specs, _ := c.buildConfiguredSubagents(config, map[string]any{})
			code := findSubagentSpecByName(specs, subagents.CodeAgentFactoryName)
			if code == nil {
				t.Fatal("code_agent 未装配")
			}
			if code.MaxIterations != tt.want {
				t.Errorf("code_agent MaxIterations = %d, want %d", code.MaxIterations, tt.want)
			}
		})
	}
}

// TestCodeAdapterBuildConfiguredSubagents_ResearchAgent保留 锁定 Go 有意保留的
// code 模式 research_agent（Python interface_code.py:659-757 未注册该子代理）。
func TestCodeAdapterBuildConfiguredSubagents_ResearchAgent保留(t *testing.T) {
	c := newCodeAdapterWithModel(t)
	specs, _ := c.buildConfiguredSubagents(map[string]any{
		"subagents": map[string]any{
			"research_agent": map[string]any{"enabled": true},
		},
	}, map[string]any{})

	if got := findSubagentSpecByName(specs, subagents.ResearchAgentFactoryName); got == nil {
		t.Fatal("Go 有意保留的 code 模式 research_agent 不应被移除")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newCodeAdapterWithModel 构造带可用模型的 CodeAdapter。
func newCodeAdapterWithModel(t *testing.T) *CodeAdapter {
	t.Helper()
	c := NewCodeAdapter()
	if model := c.deep.createModel(map[string]any{
		"models": map[string]any{
			"defaults": []any{modelEntry("m1", 8000, true, "")},
		},
	}); model == nil {
		t.Fatal("测试模型构建失败")
	}
	return c
}

// findSubagentSpecByName 按 AgentCard 名称查找子代理规格。
func findSubagentSpecByName(specs []hschema.SubagentSpec, name string) *hschema.SubAgentConfig {
	for _, spec := range specs {
		cfg, ok := spec.(*hschema.SubAgentConfig)
		if ok && cfg.AgentCard != nil && cfg.AgentCard.GetName() == name {
			return cfg
		}
	}
	return nil
}
