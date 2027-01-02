package external

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	otelcommon "github.com/uapclaw/uapclaw-go/internal/common/otel"
)

// ──────────────────────────── 结构体 ────────────────────────────

// JiuwenMemoryOptions JiuwenMemoryProvider 构造选项。
// 对齐 Python JiuwenMemoryProvider.__init__ 关键字参数。
type JiuwenMemoryOptions struct {
	Mode               string
	BaseURL            string
	APIKey             string
	TenantID           string
	UserID             string
	IdentityOrg        string
	IdentityUser       string
	ReadTimeout        time.Duration
	WriteTimeout       time.Duration
	ConfigDict         map[string]any
	InferTurns         *bool
	SaveAssistantTurns *bool
}

// jiuwenMemoryBackend JiuwenMemory 后端（server / sdk）统一接口。
type jiuwenMemoryBackend interface {
	backendUserID() string
	backendTenantID() string
	isAvailable() bool
	isInitialized() bool
	initialize(ctx context.Context, po ProviderOptions) error
	search(ctx context.Context, query string, topK int, po ProviderOptions) ([]map[string]any, error)
	prefetch(ctx context.Context, query string, po ProviderOptions) (string, error)
	add(ctx context.Context, content string, infer bool, tags []string, po ProviderOptions) (map[string]any, error)
	syncTurn(ctx context.Context, userMsg, assistantMsg string, infer, saveAssistant bool, po ProviderOptions) error
	handleToolCall(ctx context.Context, toolName string, args map[string]any) (string, error)
	shutdown(ctx context.Context) error
}

// serverBackend JiuwenMemory HTTP server 后端。
// 对齐 Python _ServerBackend。
type serverBackend struct {
	baseURL             string
	apiKey              string
	tenantID            string
	userID              string
	identityOrg         string
	identityUser        string
	readTimeout         time.Duration
	writeTimeout        time.Duration
	httpClient          *http.Client
	initialized         bool
	mu                  sync.Mutex
	consecutiveFailures int
	breakerOpenUntil    time.Time
}

// JiuwenMemoryProvider JiuwenMemory（mem2.0）外部记忆提供者门面。
// 对齐 Python JiuwenMemoryProvider。
type JiuwenMemoryProvider struct {
	BaseMemoryProvider
	backend            jiuwenMemoryBackend
	mode               string
	inferTurns         bool
	saveAssistantTurns bool
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	jiuwenReadTimeoutDefault  = 30 * time.Second
	jiuwenWriteTimeoutDefault = 120 * time.Second
	jiuwenBreakerThreshold    = 5
	jiuwenBreakerCooldown     = 120 * time.Second
	jiuwenDefaultTopK         = 10
	jiuwenMaxTopK             = 50
)

// ──────────────────────────── 全局变量 ────────────────────────────

var jiuwenToolSchemas = []ToolSchema{
	{
		Name:        "mem2_search",
		Description: "Search long-term memories by meaning. Returns ranked hits across keyword (BM25), vector, and graph recall channels. Use this to recall user facts, preferences, or past context.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "What to search for."},
				"top_k": map[string]any{"type": "integer", "description": "Max results (default 10, max 50)."},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:        "mem2_add",
		Description: "Store a durable memory. By default the content is stored verbatim and indexed (no LLM extraction). Set infer=true to have the server extract and dedup self-contained facts from the content instead.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"content": map[string]any{"type": "string", "description": "The text to remember."},
				"infer":   map[string]any{"type": "boolean", "description": "Run LLM extraction + dedup on the content (default: false)."},
				"tags":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional labels for later filtering."},
			},
			"required": []string{"content"},
		},
	},
}

var _ MemoryProvider = (*JiuwenMemoryProvider)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewJiuwenMemoryProvider 创建 JiuwenMemoryProvider。
func NewJiuwenMemoryProvider(opts JiuwenMemoryOptions) (*JiuwenMemoryProvider, error) {
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = "server"
	}
	if mode != "server" && mode != "sdk" {
		return nil, fmt.Errorf("mode must be 'server' or 'sdk', got %q", opts.Mode)
	}
	readTimeout := opts.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = jiuwenReadTimeoutDefault
	}
	writeTimeout := opts.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = jiuwenWriteTimeoutDefault
	}
	if writeTimeout < jiuwenWriteTimeoutDefault {
		writeTimeout = jiuwenWriteTimeoutDefault
	}
	tenantID := opts.TenantID
	if tenantID == "" {
		tenantID = "default"
	}
	identityOrg := opts.IdentityOrg
	if identityOrg == "" {
		identityOrg = "local"
	}
	identityUser := opts.IdentityUser
	if identityUser == "" {
		identityUser = "developer"
	}
	inferTurns := true
	if opts.InferTurns != nil {
		inferTurns = *opts.InferTurns
	}
	saveAssistantTurns := false
	if opts.SaveAssistantTurns != nil {
		saveAssistantTurns = *opts.SaveAssistantTurns
	}
	var backend jiuwenMemoryBackend
	if mode == "sdk" {
		backend = &sdkBackend{
			configDict:         opts.ConfigDict,
			tenantID:           tenantID,
			userID:             opts.UserID,
			inferTurns:         inferTurns,
			saveAssistantTurns: saveAssistantTurns,
		}
	} else {
		backend = &serverBackend{
			baseURL:      strings.TrimRight(opts.BaseURL, "/"),
			apiKey:       opts.APIKey,
			tenantID:     tenantID,
			userID:       opts.UserID,
			identityOrg:  identityOrg,
			identityUser: identityUser,
			readTimeout:  readTimeout,
			writeTimeout: writeTimeout,
		}
	}
	return &JiuwenMemoryProvider{
		backend:            backend,
		mode:               mode,
		inferTurns:         inferTurns,
		saveAssistantTurns: saveAssistantTurns,
	}, nil
}

// Name 返回 Provider 唯一名称。
func (p *JiuwenMemoryProvider) Name() string { return "jiuwen_memory" }

// Mode 返回后端模式。
func (p *JiuwenMemoryProvider) Mode() string { return p.mode }

// IsAvailable 检查 Provider 是否已配置且就绪（无网络调用）。
func (p *JiuwenMemoryProvider) IsAvailable() bool { return p.backend.isAvailable() }

// IsInitialized 返回 Provider 是否已初始化。
func (p *JiuwenMemoryProvider) IsInitialized() bool { return p.backend.isInitialized() }

// Initialize 初始化 Provider。
func (p *JiuwenMemoryProvider) Initialize(ctx context.Context, opts ...ProviderOption) error {
	po := applyOptions(opts...)
	if po.InferTurns != nil {
		p.inferTurns = *po.InferTurns
	}
	if po.SaveAssistantTurns != nil {
		p.saveAssistantTurns = *po.SaveAssistantTurns
	}
	return p.backend.initialize(ctx, po)
}

// GetToolSchemas 返回 Provider 工具 Schema。
func (p *JiuwenMemoryProvider) GetToolSchemas() []ToolSchema { return jiuwenToolSchemas }

// SystemPromptBlock 返回 Provider 的静态系统提示词引导块。
func (p *JiuwenMemoryProvider) SystemPromptBlock() string {
	user := p.backend.backendUserID()
	if user == "" {
		user = "?"
	}
	return fmt.Sprintf("# Jiuwen Memory\nActive. user=%s, tenant=%s.\nUse mem2_search to recall memories, mem2_add to store a fact. Conversation turns are extracted into memories automatically.", user, p.backend.backendTenantID())
}

// Prefetch 根据查询预取记忆上下文。
func (p *JiuwenMemoryProvider) Prefetch(ctx context.Context, query string, opts ...ProviderOption) (string, error) {
	return p.backend.prefetch(ctx, query, applyOptions(opts...))
}

// SyncTurn 同步一轮对话到外部记忆。
func (p *JiuwenMemoryProvider) SyncTurn(ctx context.Context, userMsg, assistantMsg string, opts ...ProviderOption) error {
	po := applyOptions(opts...)
	infer := p.inferTurns
	if po.InferTurns != nil {
		infer = *po.InferTurns
	}
	saveAssistant := p.saveAssistantTurns
	if po.SaveAssistantTurns != nil {
		saveAssistant = *po.SaveAssistantTurns
	}
	return p.backend.syncTurn(ctx, userMsg, assistantMsg, infer, saveAssistant, po)
}

// HandleToolCall 处理工具调用并返回结果字符串。
func (p *JiuwenMemoryProvider) HandleToolCall(ctx context.Context, toolName string, args map[string]any) (string, error) {
	return p.backend.handleToolCall(ctx, toolName, args)
}

// Shutdown 关闭 Provider 释放资源。
func (p *JiuwenMemoryProvider) Shutdown(ctx context.Context) error {
	return p.backend.shutdown(ctx)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// backendUserID 返回后端当前 user_id。
func (s *serverBackend) backendUserID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.userID
}

// backendTenantID 返回后端当前 tenant_id。
func (s *serverBackend) backendTenantID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tenantID
}

func (s *serverBackend) isAvailable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baseURL != ""
}

func (s *serverBackend) isInitialized() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initialized
}

func (s *serverBackend) isBreakerOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.consecutiveFailures < jiuwenBreakerThreshold {
		return false
	}
	if time.Now().Before(s.breakerOpenUntil) {
		return true
	}
	s.consecutiveFailures = 0
	return false
}

func (s *serverBackend) recordSuccess() {
	s.mu.Lock()
	s.consecutiveFailures = 0
	s.mu.Unlock()
}

func (s *serverBackend) recordFailure() {
	s.mu.Lock()
	s.consecutiveFailures++
	count := s.consecutiveFailures
	opened := count >= jiuwenBreakerThreshold
	if opened {
		s.breakerOpenUntil = time.Now().Add(jiuwenBreakerCooldown)
	}
	s.mu.Unlock()
	if opened {
		logger.Warn(logComponent).Str("event_type", "jiuwen_memory_breaker").Int("consecutive_failures", count).Dur("cooldown", jiuwenBreakerCooldown).Msg("circuit breaker opened")
	}
}

func (s *serverBackend) headers() map[string]string {
	s.mu.Lock()
	apiKey := s.apiKey
	s.mu.Unlock()
	h := map[string]string{"Content-Type": "application/json"}
	if apiKey != "" {
		h["Authorization"] = "Bearer " + apiKey
	}
	return h
}

// scopePayload 构造五段 scope 对象。
// 对齐 Python _ServerBackend._scope_payload。
func (s *serverBackend) scopePayload(po ProviderOptions) map[string]string {
	s.mu.Lock()
	tenant := s.tenantID
	user := s.userID
	identityOrg := s.identityOrg
	identityUser := s.identityUser
	s.mu.Unlock()
	if po.TenantID != "" {
		tenant = po.TenantID
	}
	if tenant == "" {
		tenant = "default"
	}
	if po.UserID != "" {
		user = po.UserID
	} else if user == "" {
		user = po.ScopeID
	}
	return map[string]string{
		"org": identityOrg, "space": "", "user": identityUser, "agent": tenant, "session": user,
	}
}

// initialize 初始化 server 后端（应用覆盖 + healthz 探活）。
func (s *serverBackend) initialize(ctx context.Context, po ProviderOptions) error {
	s.mu.Lock()
	if po.TenantID != "" {
		s.tenantID = po.TenantID
	} else if s.tenantID == "" {
		s.tenantID = "default"
	}
	if po.UserID != "" {
		s.userID = po.UserID
	} else if s.userID == "" && po.ScopeID != "" {
		s.userID = po.ScopeID
	}
	if po.IdentityOrg != "" {
		s.identityOrg = po.IdentityOrg
	}
	if po.IdentityUser != "" {
		s.identityUser = po.IdentityUser
	}
	if po.BaseURL != "" {
		s.baseURL = strings.TrimRight(po.BaseURL, "/")
	}
	if po.APIKey != "" {
		s.apiKey = po.APIKey
	}
	baseURL := s.baseURL
	readTimeout := s.readTimeout
	headers := map[string]string{"Content-Type": "application/json"}
	if s.apiKey != "" {
		headers["Authorization"] = "Bearer " + s.apiKey
	}
	s.mu.Unlock()

	if baseURL == "" {
		return fmt.Errorf("Mem2 server base_url is required.")
	}
	client := &http.Client{Transport: otelcommon.WrapTransport(http.DefaultTransport)}
	s.mu.Lock()
	s.httpClient = client
	s.mu.Unlock()

	// 可选 liveness 探活，永不致命
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, baseURL+"/healthz", nil)
	if err == nil {
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			logger.Warn(logComponent).Err(reqErr).Str("event_type", "jiuwen_memory_initialize").Str("base_url", baseURL).Msg("healthz failed")
		} else {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				logger.Info(logComponent).Str("event_type", "jiuwen_memory_initialize").Str("base_url", baseURL).Msg("connected")
			} else {
				logger.Warn(logComponent).Str("event_type", "jiuwen_memory_initialize").Str("base_url", baseURL).Int("status", resp.StatusCode).Msg("healthz returned non-200")
			}
		}
	}
	s.mu.Lock()
	s.initialized = true
	s.mu.Unlock()
	return nil
}

// postVerb 发送 POST /v1/<verb>，失败返回 nil 并计熔断。
func (s *serverBackend) postVerb(ctx context.Context, verb string, payload map[string]any, write bool) any {
	s.mu.Lock()
	client := s.httpClient
	initialized := s.initialized
	baseURL := s.baseURL
	timeout := s.readTimeout
	if write {
		timeout = s.writeTimeout
	}
	headers := map[string]string{"Content-Type": "application/json"}
	if s.apiKey != "" {
		headers["Authorization"] = "Bearer " + s.apiKey
	}
	s.mu.Unlock()
	if client == nil || !initialized || s.isBreakerOpen() {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	b, err := json.Marshal(payload)
	if err != nil {
		s.recordFailure()
		return nil
	}
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, baseURL+"/v1/"+verb, bytes.NewReader(b))
	if err != nil {
		s.recordFailure()
		return nil
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		s.recordFailure()
		logger.Debug(logComponent).Err(err).Str("event_type", "jiuwen_memory_http").Str("verb", verb).Msg("/v1 request failed")
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.recordFailure()
		logger.Debug(logComponent).Err(err).Str("event_type", "jiuwen_memory_http").Str("verb", verb).Int("status", resp.StatusCode).Msg("/v1 request failed")
		return nil
	}
	var out any
	if err := json.Unmarshal(body, &out); err != nil {
		s.recordFailure()
		logger.Debug(logComponent).Err(err).Str("event_type", "jiuwen_memory_http").Str("verb", verb).Msg("response parse failed")
		return nil
	}
	s.recordSuccess()
	return out
}

// search 调用 /v1/search。
func (s *serverBackend) search(ctx context.Context, query string, topK int, po ProviderOptions) ([]map[string]any, error) {
	if query == "" || s.isBreakerOpen() {
		return []map[string]any{}, nil
	}
	if topK <= 0 {
		topK = jiuwenDefaultTopK
	}
	if topK > jiuwenMaxTopK {
		topK = jiuwenMaxTopK
	}
	payload := map[string]any{
		"query":      query,
		"context":    map[string]any{"scope": s.scopePayload(po)},
		"top_k":      topK,
		"disclosure": "l2",
	}
	data := s.postVerb(ctx, "search", payload, false)
	m, ok := data.(map[string]any)
	if !ok {
		return []map[string]any{}, nil
	}
	items, _ := m["items"].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		im, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, map[string]any{
			"item_id": asString(im["unit_id"]),
			"content": asString(im["content"]),
			"score":   asFloat(im["score"]),
		})
	}
	return out, nil
}

// prefetch 搜索并格式化为提示词上下文。
func (s *serverBackend) prefetch(ctx context.Context, query string, po ProviderOptions) (string, error) {
	if query == "" || s.isBreakerOpen() {
		return "", nil
	}
	topK := po.TopK
	if topK <= 0 {
		topK = jiuwenDefaultTopK
	}
	if topK > jiuwenMaxTopK {
		topK = jiuwenMaxTopK
	}
	hits, _ := s.search(ctx, query, topK, po)
	bullets := make([]string, 0, len(hits))
	for _, h := range hits {
		content := strings.TrimSpace(asString(h["content"]))
		if content != "" {
			bullets = append(bullets, "- "+content)
		}
	}
	if len(bullets) == 0 {
		return "", nil
	}
	return "## Jiuwen Memory\n" + strings.Join(bullets, "\n"), nil
}

// add 调用 /v1/add。
func (s *serverBackend) add(ctx context.Context, content string, infer bool, tags []string, po ProviderOptions) (map[string]any, error) {
	if content == "" || s.isBreakerOpen() {
		return nil, nil
	}
	systemMetadata := map[string]string{}
	if infer {
		systemMetadata["infer"] = "true"
	}
	var sysAny any
	if len(systemMetadata) > 0 {
		sysAny = systemMetadata
	}
	tagsV := tags
	if tagsV == nil {
		tagsV = []string{}
	}
	payload := map[string]any{
		"content":         content,
		"scope":           s.scopePayload(po),
		"tags":            tagsV,
		"system_metadata": sysAny,
	}
	data := s.postVerb(ctx, "add", payload, true)
	if data == nil {
		return nil, nil
	}
	units, ok := data.([]any)
	if !ok || len(units) == 0 {
		return map[string]any{"item_id": nil}, nil
	}
	unit, _ := units[0].(map[string]any)
	segments, _ := unit["segments"].([]any)
	parts := make([]string, 0, len(segments))
	for _, seg := range segments {
		if sm, ok := seg.(map[string]any); ok {
			parts = append(parts, asString(sm["content"]))
		}
	}
	return map[string]any{
		"item_id": asString(unit["id"]),
		"item": map[string]any{
			"content": strings.Join(parts, "\n"),
			"tier":    asString(unit["tier"]),
		},
	}, nil
}

// syncTurn 同步一轮对话。
func (s *serverBackend) syncTurn(ctx context.Context, userMsg, assistantMsg string, infer, saveAssistant bool, po ProviderOptions) error {
	if s.isBreakerOpen() {
		return nil
	}
	if userMsg != "" {
		_, _ = s.add(ctx, userMsg, infer, []string{"conversation", "user"}, po)
	}
	if saveAssistant && assistantMsg != "" {
		_, _ = s.add(ctx, assistantMsg, false, []string{"conversation", "assistant"}, po)
	}
	return nil
}

// handleToolCall 处理 mem2_search / mem2_add。
func (s *serverBackend) handleToolCall(ctx context.Context, toolName string, args map[string]any) (string, error) {
	if !s.isInitialized() {
		return marshalJSONString(map[string]any{"error": "Memory provider not initialized"}), nil
	}
	if s.isBreakerOpen() {
		return marshalJSONString(map[string]any{"error": "Mem2 server temporarily unavailable (repeated failures); will retry."}), nil
	}
	switch toolName {
	case "mem2_search":
		query := toolArgString(args, "query")
		if query == "" {
			return marshalJSONString(map[string]any{"error": "Missing required parameter: query"}), nil
		}
		topK := toolArgInt(args, "top_k", jiuwenDefaultTopK)
		if topK > jiuwenMaxTopK {
			topK = jiuwenMaxTopK
		}
		hits, _ := s.search(ctx, query, topK, ProviderOptions{})
		payload := make([]map[string]any, 0, len(hits))
		for _, h := range hits {
			payload = append(payload, map[string]any{
				"content": asString(h["content"]), "item_id": asString(h["item_id"]), "score": asFloat(h["score"]),
			})
		}
		return marshalJSONString(map[string]any{"results": payload, "count": len(payload)}), nil
	case "mem2_add":
		content := toolArgString(args, "content")
		if content == "" {
			return marshalJSONString(map[string]any{"error": "Missing required parameter: content"}), nil
		}
		infer := false
		if b, ok := args["infer"].(bool); ok {
			infer = b
		}
		tags := toolArgStringSlice(args, "tags")
		data, _ := s.add(ctx, content, infer, tags, ProviderOptions{})
		if data == nil {
			return marshalJSONString(map[string]any{"error": "Mem2 add failed (server unavailable)."}), nil
		}
		item, _ := data["item"].(map[string]any)
		itemID := asString(data["item_id"])
		result := "deduped"
		if itemID != "" {
			result = "stored"
		}
		return marshalJSONString(map[string]any{
			"result": result, "item_id": data["item_id"],
			"content": asString(item["content"]), "tier": asString(item["tier"]),
		}), nil
	default:
		return marshalJSONString(map[string]any{"error": "Unknown tool: " + toolName}), nil
	}
}

// shutdown 关闭 HTTP 客户端。
func (s *serverBackend) shutdown(_ context.Context) error {
	s.mu.Lock()
	client := s.httpClient
	s.httpClient = nil
	s.initialized = false
	s.mu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
	return nil
}

// ──────────────────────────── SDK 后端（fail-closed） ────────────────────────────

// sdkBackend JiuwenMemory 进程内 SDK 后端。
// Go 无 jiuwen_memory 内核包，保留 Python _SDKBackend 结构面并运行时 fail-closed（D-24.6-1）。
type sdkBackend struct {
	configDict         map[string]any
	tenantID           string
	userID             string
	inferTurns         bool
	saveAssistantTurns bool
	initialized        bool
}

func (s *sdkBackend) backendUserID() string   { return s.userID }
func (s *sdkBackend) backendTenantID() string { return s.tenantID }
func (s *sdkBackend) isAvailable() bool       { return false }
func (s *sdkBackend) isInitialized() bool     { return s.initialized }

func (s *sdkBackend) initialize(_ context.Context, _ ProviderOptions) error {
	err := fmt.Errorf("JiuwenMemory SDK mode is not available in Go: jiuwen_memory kernel is not implemented")
	logger.Warn(logComponent).Str("event_type", "jiuwen_memory_sdk").Str("tenant", s.tenantID).Str("user", s.userID).Msg("SDK mode unavailable in Go")
	return err
}

func (s *sdkBackend) search(_ context.Context, _ string, _ int, _ ProviderOptions) ([]map[string]any, error) {
	return []map[string]any{}, nil
}

func (s *sdkBackend) prefetch(_ context.Context, _ string, _ ProviderOptions) (string, error) {
	return "", nil
}

func (s *sdkBackend) add(_ context.Context, _ string, _ bool, _ []string, _ ProviderOptions) (map[string]any, error) {
	return nil, nil
}

func (s *sdkBackend) syncTurn(_ context.Context, _, _ string, _, _ bool, _ ProviderOptions) error {
	return nil
}

func (s *sdkBackend) handleToolCall(_ context.Context, _ string, _ map[string]any) (string, error) {
	return marshalJSONString(map[string]any{
		"error":   "JiuwenMemory SDK mode is not available in Go: jiuwen_memory kernel is not implemented",
		"results": []any{},
	}), nil
}

func (s *sdkBackend) shutdown(_ context.Context) error {
	s.initialized = false
	return nil
}
