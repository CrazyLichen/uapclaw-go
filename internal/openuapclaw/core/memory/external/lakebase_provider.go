package external

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	otelcommon "github.com/uapclaw/uapclaw-go/internal/common/otel"
)

// ──────────────────────────── 结构体 ────────────────────────────

// LakeBaseProvider LakeBase（DBay）外部记忆提供者。
// 对齐 Python: LakeBaseMemoryProvider (openjiuwen/core/memory/external/lakebase_memory_provider.py)
type LakeBaseProvider struct {
	BaseMemoryProvider

	// apiKey LakeBase API key
	apiKey string
	// baseURL LakeBase API 基础地址
	baseURL string
	// baseID 当前记忆 base ID
	baseID string
	// databaseID 数据库 ID（分支/版本）
	databaseID string
	// timeout HTTP 请求超时
	timeout time.Duration

	// mu 保护可变状态（Go 替代 Python 单线程 asyncio）
	mu sync.Mutex
	// httpClient HTTP 客户端（Initialize 后非 nil）
	httpClient *http.Client
	// initialized 是否已初始化
	initialized bool
	// availableBases 已访问的 base 列表
	availableBases []string
	// consecutiveFailures 连续失败次数
	consecutiveFailures int
	// breakerThreshold 熔断阈值
	breakerThreshold int
	// breakerCooldown 熔断冷却
	breakerCooldown time.Duration
	// breakerUntil 熔断截止时间
	breakerUntil time.Time
}

// lakeBaseHTTPError LakeBase HTTP 非 2xx 错误
type lakeBaseHTTPError struct {
	StatusCode int
	Body       string
}

func (e *lakeBaseHTTPError) Error() string {
	return fmt.Sprintf("API error [%d]: %s", e.StatusCode, e.Body)
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// defaultLakeBaseURL LakeBase 默认地址
	defaultLakeBaseURL = "http://localhost:8080/api/v1"
	// defaultLakeBaseTimeout LakeBase 默认超时（秒）
	defaultLakeBaseTimeout = 60.0
)

// ──────────────────────────── 全局变量 ────────────────────────────

// memoryTypes LakeBase 支持的记忆类型
var memoryTypes = []string{"fact", "episode", "procedural", "decision", "rejection", "convention"}

var lakeBaseToolSchemas = []ToolSchema{
	{
		Name:        "lkb_memory_search",
		Description: "Search memories by semantic similarity. Can filter by memory type.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":        map[string]any{"type": "string", "description": "Search query text"},
				"top_k":        map[string]any{"type": "integer", "default": 10, "description": "Maximum number of results"},
				"memory_types": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "enum": memoryTypes, "description": "Filter by memory types (optional)"},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:        "lkb_memory_add",
		Description: "Store a new memory. Choose appropriate memory_type for better organization.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"content":     map[string]any{"type": "string", "description": "Memory content to store"},
				"memory_type": map[string]any{"type": "string", "default": "fact", "enum": memoryTypes, "description": "Type of memory: fact (knowledge), episode (events), procedural (how-to), decision (choices), rejection (avoid), convention (rules)"},
				"importance":  map[string]any{"type": "number", "default": 0.5, "minimum": 0.0, "maximum": 1.0, "description": "Importance score (0-1), higher = more significant"},
				"metadata":    map[string]any{"type": "object", "description": "Optional structured metadata"},
			},
			"required": []string{"content"},
		},
	},
	{
		Name:        "lkb_memory_list",
		Description: "List memories with pagination. Optionally filter by type.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"memory_type": map[string]any{"type": "string", "enum": memoryTypes, "description": "Filter by memory type (optional)"},
				"offset":      map[string]any{"type": "integer", "default": 0, "description": "Pagination offset"},
				"limit":       map[string]any{"type": "integer", "default": 20, "maximum": 100, "description": "Page size"},
			},
			"required": []interface{}{},
		},
	},
	{
		Name:        "lkb_memory_get",
		Description: "Get a single memory by ID.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"memory_id": map[string]any{"type": "integer", "description": "Memory ID to retrieve"}},
			"required":   []string{"memory_id"},
		},
	},
	{
		Name:        "lkb_memory_delete",
		Description: "Delete a memory by ID.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"memory_id": map[string]any{"type": "integer", "description": "Memory ID to delete"}},
			"required":   []string{"memory_id"},
		},
	},
	{
		Name:        "lkb_memory_digest",
		Description: "Run reflection to extract behavioral traits from accumulated memories.",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []interface{}{}},
	},
	{
		Name:        "lkb_memory_traits",
		Description: "List all discovered behavioral traits.",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []interface{}{}},
	},
	{
		Name:        "lkb_memory_stats",
		Description: "Get memory base statistics (count, types, etc.).",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []interface{}{}},
	},
	{
		Name:        "lkb_memory_switch_base",
		Description: "Switch to a different memory base (workspace).",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"base_id": map[string]any{"type": "string", "description": "Target memory base ID to switch to"}},
			"required":   []string{"base_id"},
		},
	},
	{
		Name:        "lkb_branch_list",
		Description: "List all branches in the current database. Branches are isolated memory snapshots.",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "required": []interface{}{}},
	},
	{
		Name:        "lkb_branch_create",
		Description: "Create a new branch from the current state. Useful for experimenting with memory changes.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":             map[string]any{"type": "string", "description": "Branch name (e.g., 'experiment', 'backup')"},
				"parent_branch_id": map[string]any{"type": "string", "description": "Optional parent branch ID (defaults to current branch)"},
			},
			"required": []string{"name"},
		},
	},
	{
		Name:        "lkb_branch_delete",
		Description: "Delete a branch by ID. Cannot delete the default branch.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"branch_id": map[string]any{"type": "string", "description": "Branch ID to delete"}},
			"required":   []string{"branch_id"},
		},
	},
	{
		Name:        "lkb_branch_promote",
		Description: "Promote a branch to become the default. Merges its changes to main.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"branch_id": map[string]any{"type": "string", "description": "Branch ID to promote"}},
			"required":   []string{"branch_id"},
		},
	},
	{
		Name:        "lkb_branch_restore",
		Description: "Restore a branch to a specific version or LSN point.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"branch_id":  map[string]any{"type": "string", "description": "Branch ID to restore"},
				"version_id": map[string]any{"type": "string", "description": "Version ID to restore to (optional)"},
				"lsn":        map[string]any{"type": "string", "description": "LSN (Log Sequence Number) to restore to (optional)"},
			},
			"required": []string{"branch_id"},
		},
	},
	{
		Name:        "lkb_version_list",
		Description: "List all versions (snapshots) in a branch.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"branch_id": map[string]any{"type": "string", "description": "Branch ID (defaults to current branch)"}},
			"required":   []interface{}{},
		},
	},
	{
		Name:        "lkb_version_create",
		Description: "Create a named version (snapshot) for backup or restore points.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":        map[string]any{"type": "string", "description": "Version name (e.g., 'before_refactor')"},
				"description": map[string]any{"type": "string", "description": "Optional description"},
				"branch_id":   map[string]any{"type": "string", "description": "Branch ID (defaults to current branch)"},
			},
			"required": []string{"name"},
		},
	},
	{
		Name:        "lkb_version_delete",
		Description: "Delete a version snapshot.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"version_id": map[string]any{"type": "string", "description": "Version ID to delete"},
				"branch_id":  map[string]any{"type": "string", "description": "Branch ID (defaults to current branch)"},
			},
			"required": []string{"version_id"},
		},
	},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewLakeBaseProvider 创建 LakeBaseProvider 实例。
// 对齐 Python: LakeBaseMemoryProvider.__init__
func NewLakeBaseProvider(apiKey, baseURL, baseID, databaseID string, timeout float64) *LakeBaseProvider {
	return &LakeBaseProvider{
		apiKey:           apiKey,
		baseURL:          strings.TrimRight(baseURL, "/"),
		baseID:           baseID,
		databaseID:       databaseID,
		timeout:          time.Duration(timeout * float64(time.Second)),
		availableBases:   []string{baseID},
		breakerThreshold: 5,
		breakerCooldown:  120 * time.Second,
	}
}

// FromConfig 从配置字典创建 provider。
// 对齐 Python: LakeBaseMemoryProvider.from_config
func FromConfig(config map[string]any) *LakeBaseProvider {
	lbCfg, _ := config["lakebase"].(map[string]any)
	if lbCfg == nil {
		lbCfg = map[string]any{}
	}
	strOr := func(key, def string) string {
		if s, ok := lbCfg[key].(string); ok && s != "" {
			return s
		}
		return def
	}
	timeout := defaultLakeBaseTimeout
	if v, ok := lbCfg["timeout"]; ok && v != nil {
		if f, ok := lakeBaseFloat(v); ok {
			timeout = f
		}
	}
	return NewLakeBaseProvider(
		strOr("api_key", ""),
		strOr("base_url", defaultLakeBaseURL),
		strOr("base_id", "mem_default"),
		strOr("database_id", "db_agent_memory"),
		timeout,
	)
}

// Name 返回 Provider 唯一名称。
func (p *LakeBaseProvider) Name() string { return "lakebase" }

// IsAvailable 检查 Provider 是否已配置且就绪（无网络调用）。
func (p *LakeBaseProvider) IsAvailable() bool {
	return p.apiKey != "" && p.baseURL != "" && p.baseID != ""
}

// IsInitialized 返回 Provider 是否已初始化。
func (p *LakeBaseProvider) IsInitialized() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.initialized
}

// CurrentBaseID 返回当前记忆 base ID。
func (p *LakeBaseProvider) CurrentBaseID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.baseID
}

// Initialize 初始化 Provider：创建 HTTP 客户端并做非致命探活。
func (p *LakeBaseProvider) Initialize(ctx context.Context, _ ...ProviderOption) error {
	p.mu.Lock()
	if p.initialized {
		p.mu.Unlock()
		return nil
	}
	apiKey, baseURL, baseID := p.apiKey, p.baseURL, p.baseID
	timeout := p.timeout
	p.mu.Unlock()

	client := &http.Client{Transport: otelcommon.WrapTransport(http.DefaultTransport), Timeout: timeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/memory/bases/"+baseID+"/stats", nil)
	if err == nil {
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			logger.Warn(logComponent).Err(reqErr).Str("event_type", "lakebase_initialize").Str("base_id", baseID).Msg("Connection check failed")
		} else {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				logger.Info(logComponent).Str("event_type", "lakebase_initialize").Str("base_id", baseID).Msg("Connected to base")
			} else {
				logger.Warn(logComponent).Str("event_type", "lakebase_initialize").Str("base_id", baseID).Int("status", resp.StatusCode).Msg("Base not found, will create on first ingest")
			}
		}
	}

	p.mu.Lock()
	p.httpClient = client
	p.initialized = true
	p.mu.Unlock()
	logger.Info(logComponent).Str("event_type", "lakebase_initialize").Str("base_id", baseID).Msg("Initialized")
	return nil
}

// Shutdown 关闭 HTTP 客户端并清理状态。
func (p *LakeBaseProvider) Shutdown(_ context.Context) error {
	p.mu.Lock()
	client := p.httpClient
	p.httpClient = nil
	p.initialized = false
	p.mu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
	logger.Info(logComponent).Str("event_type", "lakebase_shutdown").Msg("Shutdown complete")
	return nil
}

// SystemPromptBlock 返回系统提示词引导块。
func (p *LakeBaseProvider) SystemPromptBlock() string {
	return `# LakeBase Memory System

You have access to LakeBase memory with semantic search and structured storage.

## Memory Operations
- ` + "`lkb_memory_search`" + `: Search memories by semantic similarity
- ` + "`lkb_memory_add`" + `: Store new memories with appropriate type
- ` + "`lkb_memory_list`" + `: List memories with pagination
- ` + "`lkb_memory_digest`" + `: Extract behavioral traits from accumulated memories

## Memory Types
- ` + "`fact`" + `: Static knowledge (preferences, system info)
- ` + "`episode`" + `: Events and interactions (session history)
- ` + "`procedural`" + `: How-to knowledge (workflows, procedures)
- ` + "`decision`" + `: Choices made (architecture decisions)
- ` + "`rejection`" + `: What to avoid (failed approaches)
- ` + "`convention`" + `: Project rules (coding standards)

## Multi-Workspace
- ` + "`lkb_memory_switch_base`" + `: Switch to different memory workspace

## Branching Operations (Phase 3)
- ` + "`lkb_branch_list`" + `: List all branches (isolated memory snapshots)
- ` + "`lkb_branch_create`" + `: Create a new branch for experimentation
- ` + "`lkb_branch_promote`" + `: Promote branch to default (merge changes)
- ` + "`lkb_branch_restore`" + `: Restore branch to a specific version/point
- ` + "`lkb_version_list`" + `: List version snapshots in a branch
- ` + "`lkb_version_create`" + `: Create named snapshot for backup

Usage tips:
- Use specific memory types for better organization
- Search before storing to avoid duplicates
- Run digest periodically to discover patterns
- Create branches before risky memory changes
- Create versions at stable points for easy rollback
`
}

// GetToolSchemas 返回 Provider 提供的工具 Schema 列表。
func (p *LakeBaseProvider) GetToolSchemas() []ToolSchema { return lakeBaseToolSchemas }

// Prefetch 根据查询预取记忆上下文。
func (p *LakeBaseProvider) Prefetch(ctx context.Context, query string, opts ...ProviderOption) (string, error) {
	if !p.IsInitialized() || query == "" {
		return "", nil
	}
	po := applyOptions(opts...)
	topK := 5
	if po.TopK > 0 {
		topK = po.TopK
	}
	mems, err := p.recall(ctx, query, topK, po.MemoryTypes)
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("event_type", "lakebase_prefetch").Msg("prefetch failed")
		return "", nil
	}
	if len(mems) == 0 {
		return "", nil
	}
	parts := []string{"## Related Memories"}
	for _, mem := range mems {
		typeLabel := asString(mem["memory_type"])
		if typeLabel == "" {
			typeLabel = "unknown"
		}
		content := asString(mem["content"])
		score := asFloat(mem["score"])
		parts = append(parts, fmt.Sprintf("- [%s] %s (score: %.2f)", typeLabel, content, score))
	}
	return strings.Join(parts, "\n"), nil
}

// SyncTurn 同步一轮对话为 episode 记忆。
func (p *LakeBaseProvider) SyncTurn(ctx context.Context, userMsg, assistantMsg string, opts ...ProviderOption) error {
	if !p.IsInitialized() || userMsg == "" {
		return nil
	}
	if p.isBreakerOpen() {
		logger.Warn(logComponent).Str("event_type", "lakebase_sync_turn").Msg("sync_turn skipped (breaker open)")
		return nil
	}
	po := applyOptions(opts...)
	content := "User: " + userMsg
	if assistantMsg != "" {
		content += "\nAssistant: " + assistantMsg
	}
	importance := 0.4
	if po.Importance != nil {
		importance = *po.Importance
	}
	if _, err := p.ingest(ctx, content, "episode", importance, po.Metadata); err != nil {
		p.recordFailure()
		logger.Warn(logComponent).Err(err).Str("event_type", "lakebase_sync_turn").Msg("sync_turn failed")
		return nil
	}
	p.resetBreaker()
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// basePath 返回当前 base 的路径前缀。
func (p *LakeBaseProvider) basePath() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return "/memory/bases/" + p.baseID
}

// doJSON 发送 JSON 请求并解析响应。
func (p *LakeBaseProvider) doJSON(ctx context.Context, method, path string, query url.Values, body any) (any, error) {
	p.mu.Lock()
	client := p.httpClient
	p.mu.Unlock()
	if client == nil {
		return nil, fmt.Errorf("HTTP client not initialized")
	}
	u := p.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &lakeBaseHTTPError{StatusCode: resp.StatusCode, Body: string(data)}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ingest 通过 LakeBase ingest API 存储记忆。
func (p *LakeBaseProvider) ingest(ctx context.Context, content, memoryType string, importance float64, metadata map[string]any) (map[string]any, error) {
	meta := metadata
	if meta == nil {
		meta = map[string]any{}
	}
	data, err := p.doJSON(ctx, http.MethodPost, p.basePath()+"/ingest", nil, map[string]any{
		"content": content, "role": "user", "memory_type": memoryType, "importance": importance, "metadata": meta,
	})
	if err != nil {
		return nil, err
	}
	m, _ := data.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// recall 通过 LakeBase recall API 做语义检索。
func (p *LakeBaseProvider) recall(ctx context.Context, query string, topK int, memTypes []string) ([]map[string]any, error) {
	data, err := p.doJSON(ctx, http.MethodPost, p.basePath()+"/recall", nil, map[string]any{
		"query": query, "top_k": topK, "memory_types": memTypes,
	})
	if err != nil {
		return nil, err
	}
	m, _ := data.(map[string]any)
	raw, _ := m["memories"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if im, ok := item.(map[string]any); ok {
			out = append(out, im)
		}
	}
	return out, nil
}

// listMemories 分页列出记忆。
func (p *LakeBaseProvider) listMemories(ctx context.Context, memoryType string, offset, limit int) (map[string]any, error) {
	q := url.Values{}
	q.Set("offset", strconv.Itoa(offset))
	q.Set("limit", strconv.Itoa(limit))
	if memoryType != "" {
		q.Set("memory_type", memoryType)
	}
	data, err := p.doJSON(ctx, http.MethodGet, p.basePath()+"/memories", q, nil)
	if err != nil {
		return nil, err
	}
	m, _ := data.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// getMemory 获取单条记忆。
func (p *LakeBaseProvider) getMemory(ctx context.Context, memoryID any) (map[string]any, error) {
	data, err := p.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/memories/%v", p.basePath(), memoryID), nil, nil)
	if err != nil {
		return nil, err
	}
	m, _ := data.(map[string]any)
	return m, nil
}

// deleteMemory 删除记忆。
func (p *LakeBaseProvider) deleteMemory(ctx context.Context, memoryID any) (map[string]any, error) {
	data, err := p.doJSON(ctx, http.MethodDelete, fmt.Sprintf("%s/memories/%v", p.basePath(), memoryID), nil, nil)
	if err != nil {
		return nil, err
	}
	m, _ := data.(map[string]any)
	return m, nil
}

// digest 运行 trait 抽取。
func (p *LakeBaseProvider) digest(ctx context.Context) (map[string]any, error) {
	data, err := p.doJSON(ctx, http.MethodPost, p.basePath()+"/digest", nil, nil)
	if err != nil {
		return nil, err
	}
	m, _ := data.(map[string]any)
	return m, nil
}

// listTraits 列出 traits。
func (p *LakeBaseProvider) listTraits(ctx context.Context) ([]any, error) {
	data, err := p.doJSON(ctx, http.MethodGet, p.basePath()+"/traits", nil, nil)
	if err != nil {
		return nil, err
	}
	arr, _ := data.([]any)
	if arr == nil {
		arr = []any{}
	}
	return arr, nil
}

// getStats 获取 base 统计。
func (p *LakeBaseProvider) getStats(ctx context.Context) (map[string]any, error) {
	data, err := p.doJSON(ctx, http.MethodGet, p.basePath()+"/stats", nil, nil)
	if err != nil {
		return nil, err
	}
	m, _ := data.(map[string]any)
	return m, nil
}

// isBreakerOpen 检查熔断器是否打开。
func (p *LakeBaseProvider) isBreakerOpen() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.consecutiveFailures < p.breakerThreshold {
		return false
	}
	if time.Now().Before(p.breakerUntil) {
		return true
	}
	p.consecutiveFailures = 0
	return false
}

// recordFailure 记录一次失败。
func (p *LakeBaseProvider) recordFailure() {
	p.mu.Lock()
	p.consecutiveFailures++
	count := p.consecutiveFailures
	opened := count >= p.breakerThreshold
	if opened {
		p.breakerUntil = time.Now().Add(p.breakerCooldown)
	}
	cooldown := p.breakerCooldown
	p.mu.Unlock()
	if opened {
		logger.Warn(logComponent).Str("event_type", "lakebase_breaker").Int("consecutive_failures", count).Dur("cooldown", cooldown).Msg("Circuit breaker opened")
	}
}

// resetBreaker 成功后重置熔断器。
func (p *LakeBaseProvider) resetBreaker() {
	p.mu.Lock()
	p.consecutiveFailures = 0
	p.mu.Unlock()
}

// lakeBaseFloat 将配置值安全转 float64。
func lakeBaseFloat(v any) (float64, bool) {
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

// asString 安全转字符串。
func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// asFloat 安全转 float64。
func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}
