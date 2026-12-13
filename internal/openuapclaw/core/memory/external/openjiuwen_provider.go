package external

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	db "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/db"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	kv "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/kv"
	vector "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/vector"
	memconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/memory/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/memory/ltm"
	apiembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// ──────────────────────────── 结构体 ────────────────────────────

// OpenJiuwenProvider 基于 openjiuwen LongTermMemory 的外部记忆提供者。
// 对齐 Python: OpenJiuwenMemoryProvider (openjiuwen/core/memory/external/openjiuwen_memory_provider.py)
//
// 不依赖外部 REST API，直接使用项目自身 LTM 引擎（全局单例）。
// 支持双模式构造：config dict 驱动创建 store/embedding + 直接注入。
type OpenJiuwenProvider struct {
	BaseMemoryProvider
	// cfg 配置字典（对齐 Python self._config）
	cfg map[string]any
	// kvStore KV 存储（直接注入或 Initialize 中根据 config 创建）
	kvStore kv.BaseKVStore
	// vectorStore 向量存储（直接注入或 Initialize 中根据 config 创建）
	vectorStore vector.BaseVectorStore
	// dbStore 数据库存储（直接注入或 Initialize 中根据 config 创建）
	dbStore db.BaseDbStore
	// embeddingModel 嵌入模型（直接注入或 Initialize 中根据 config 创建）
	embeddingModel embedding.BaseEmbedding
	// engineConfig 记忆引擎配置（直接注入）
	engineConfig *memconfig.MemoryEngineConfig
	// scopeConfig 记忆作用域配置（直接注入或从 config 解析）
	scopeConfig *memconfig.MemoryScopeConfig
	// agentMemoryConfig Agent 记忆配置（直接注入）
	agentMemoryConfig *memconfig.AgentMemoryConfig
	// userID 用户标识
	userID string
	// scopeID 作用域标识
	scopeID string
	// sessionID 会话标识
	sessionID string
	// initialized 是否已初始化
	initialized bool
}

// SearchResultItem ltm_search 工具结果条目。
// T-01: 提升为包级类型（原为 handleSearch 方法内局部类型），
// 使外部调用方可通过具体类型反序列化结果。
// 对齐 Python L310-324 的 results 列表元素结构。
type SearchResultItem struct {
	// ID 记忆条目标识
	ID string `json:"id"`
	// Content 记忆内容
	Content string `json:"content"`
	// Type 记忆类型标签
	Type string `json:"type"`
	// Score 相关性得分
	Score float64 `json:"score"`
}

// SummaryResultItem ltm_search_summary 工具结果条目。
// T-01: 提升为包级类型（原为 handleSearchSummary 方法内局部类型）。
// 对齐 Python L333-346 的 results 列表元素结构。
type SummaryResultItem struct {
	// ID 记忆条目标识
	ID string `json:"id"`
	// Content 记忆内容
	Content string `json:"content"`
	// Score 相关性得分
	Score float64 `json:"score"`
}

// ──────────────────────────── 枚举 ────────────────────────────
// OpenJiuwenProviderOption OpenJiuwenProvider 的可选参数。
type OpenJiuwenProviderOption func(*OpenJiuwenProvider)

// ──────────────────────────── 常量 ────────────────────────────
const (
	// defaultRecallUserMemNum 默认用户记忆召回数量
	// 对齐 Python: DEFAULT_RECALL_USER_MEM_NUM = 5
	defaultRecallUserMemNum = 5
	// defaultRecallHistoryMemNum 默认历史摘要召回数量
	// 对齐 Python: DEFAULT_RECALL_HISTORY_MEM_NUM = 3
	defaultRecallHistoryMemNum = 3
	// defaultKVBackend 默认 KV 后端
	// 对齐 Python: _DEFAULT_KV_BACKEND = "memory"
	defaultKVBackend = "memory"
	// defaultVectorBackend 默认向量后端
	// 对齐 Python: _DEFAULT_VECTOR_BACKEND = "chroma"
	defaultVectorBackend = "chroma"
	// defaultDBBackend 默认数据库后端
	// 对齐 Python: _DEFAULT_DB_BACKEND = "sqlite"
	defaultDBBackend = "sqlite"
)

// ──────────────────────────── 全局变量 ────────────────────────────
var (

	// ltmSearchSchema ltm_search 工具 Schema
	// 对齐 Python: LTM_SEARCH_SCHEMA
	ltmSearchSchema = ToolSchema{
		Name:        "ltm_search",
		Description: "在长期记忆中搜索相关信息。搜索范围包括用户用户画像、情景记忆和语义记忆。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":     map[string]any{"type": "string", "description": "搜索查询内容"},
				"num":       map[string]any{"type": "integer", "description": "最大返回结果数量", "default": defaultRecallUserMemNum},
				"threshold": map[string]any{"type": "number", "description": "最小相关性阈值 (0-1)", "default": 0.3},
			},
			"required": []string{"query"},
		},
	}

	// ltmSearchSummarySchema ltm_search_summary 工具 Schema
	// 对齐 Python: LTM_SEARCH_SUMMARY_SCHEMA
	ltmSearchSummarySchema = ToolSchema{
		Name:        "ltm_search_summary",
		Description: "在长期记忆中搜索历史会话摘要。用于回忆之前讨论的话题和达成的结论。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "搜索查询内容"},
				"num":   map[string]any{"type": "integer", "description": "最大返回结果数量", "default": defaultRecallHistoryMemNum},
			},
			"required": []string{"query"},
		},
	}
)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewOpenJiuwenProvider 创建 OpenJiuwenProvider 实例。
// 对齐 Python: OpenJiuwenMemoryProvider.__init__(config, kv_store, vector_store, db_store, embedding_model, engine_config, scope_config, agent_memory_config)
//
// 双模式构造：config dict 驱动创建 store/embedding + 直接注入。
// config 为 nil 时默认空 map。注入的 store/embedding 优先，缺失的由 Initialize 中根据 config 创建。
func NewOpenJiuwenProvider(config map[string]any, opts ...OpenJiuwenProviderOption) *OpenJiuwenProvider {
	if config == nil {
		config = make(map[string]any)
	}
	p := &OpenJiuwenProvider{
		cfg:               config,
		userID:            ltm.DefaultValue,
		scopeID:           ltm.DefaultValue,
		sessionID:         ltm.DefaultValue,
		agentMemoryConfig: memconfig.DefaultAgentMemoryConfig(),
	}
	// 对齐 Python L79: self._scope_config = scope_config or self._parse_scope_config()
	p.scopeConfig = p.parseScopeConfig()
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// UCWithKVStore 设置 KV 存储。
func UCWithKVStore(store kv.BaseKVStore) OpenJiuwenProviderOption {
	return func(p *OpenJiuwenProvider) { p.kvStore = store }
}

// UCWithVectorStore 设置向量存储。
func UCWithVectorStore(store vector.BaseVectorStore) OpenJiuwenProviderOption {
	return func(p *OpenJiuwenProvider) { p.vectorStore = store }
}

// UCWithDbStore 设置数据库存储。
func UCWithDbStore(store db.BaseDbStore) OpenJiuwenProviderOption {
	return func(p *OpenJiuwenProvider) { p.dbStore = store }
}

// UCWithEmbeddingModel 设置嵌入模型。
func UCWithEmbeddingModel(model embedding.BaseEmbedding) OpenJiuwenProviderOption {
	return func(p *OpenJiuwenProvider) { p.embeddingModel = model }
}

// UCWithEngineConfig 设置记忆引擎配置。
func UCWithEngineConfig(cfg *memconfig.MemoryEngineConfig) OpenJiuwenProviderOption {
	return func(p *OpenJiuwenProvider) { p.engineConfig = cfg }
}

// UCWithScopeConfig 设置记忆作用域配置。
func UCWithScopeConfig(cfg *memconfig.MemoryScopeConfig) OpenJiuwenProviderOption {
	return func(p *OpenJiuwenProvider) { p.scopeConfig = cfg }
}

// UCWithAgentMemoryConfig 设置 Agent 记忆配置。
func UCWithAgentMemoryConfig(cfg *memconfig.AgentMemoryConfig) OpenJiuwenProviderOption {
	return func(p *OpenJiuwenProvider) { p.agentMemoryConfig = cfg }
}

// Name 返回 Provider 唯一名称。
// Python: @property name -> "openjiuwen"
func (p *OpenJiuwenProvider) Name() string {
	return "openjiuwen"
}

// IsAvailable 检查 Provider 是否已配置且就绪。
// Python: is_available() -> bool
// 三 store 都有 OR config.embedding.model_name 存在
func (p *OpenJiuwenProvider) IsAvailable() bool {
	if p.kvStore != nil && p.vectorStore != nil && p.dbStore != nil {
		return true
	}
	embedCfg, _ := p.cfg["embedding"].(map[string]any)
	if embedCfg == nil {
		return false
	}
	modelName, _ := embedCfg["model_name"].(string)
	return modelName != ""
}

// IsInitialized 返回 Provider 是否已初始化。
// Python: @property is_initialized -> self._is_initialized
// T-02: 不加锁说明——initialized 仅在 Initialize/Shutdown 中写入，
// 契约上这两个方法在 Provider 生命周期内不并发调用（Python asyncio 单线程
// 协程同样无锁）。AgentArtsProvider 加锁是因为其 mu 还保护其他并发字段；
// 本 Provider 其余字段均为构造后只读，故不加锁与 Python 语义一致。
func (p *OpenJiuwenProvider) IsInitialized() bool {
	return p.initialized
}

// GetToolSchemas 返回 Provider 提供的工具 Schema 列表。
// Python: get_tool_schemas() -> [LTM_SEARCH_SCHEMA, LTM_SEARCH_SUMMARY_SCHEMA]
func (p *OpenJiuwenProvider) GetToolSchemas() []ToolSchema {
	return []ToolSchema{ltmSearchSchema, ltmSearchSummarySchema}
}

// SystemPromptBlock 返回 Provider 的系统提示词引导块。
// Python: system_prompt_block() (L133-148)
// 提示词内容从 Python 源码直接复制，禁止自行翻译或改写。
func (p *OpenJiuwenProvider) SystemPromptBlock() string {
	return "# Long-Term Memory System\n\n" +
		"You have long-term memory capabilities and can remember user information across sessions. " +
		"The system automatically extracts valuable information from conversations and stores it in memory.\n\n" +
		"## Memory Search\n\n" +
		"When you need to recall previous information, use the `ltm_search` tool to search long-term memory.\n" +
		"- Search queries should contain key information (names, dates, event keywords)\n" +
		"- If results are insufficient, try searching again with different keywords\n\n" +
		"## Automatic Memory\n\n" +
		"The system automatically extracts from each conversation:\n" +
		"- User profile (identity, preferences, habits)\n" +
		"- Episodic memory (specific events, decisions)\n" +
		"- Semantic memory (background knowledge, technical details)\n" +
		"- Conversation summaries (key conclusions, main points)"
}

// Shutdown 关闭 Provider 释放资源。
// Python: async def shutdown() -> None: self._is_initialized = False
func (p *OpenJiuwenProvider) Shutdown(_ context.Context) error {
	p.initialized = false
	return nil
}

// Initialize 初始化 Provider。
// 对齐 Python: async def initialize(self, **kwargs) -> None (L100-131)
//
// 完整流程：
// 1. 从 opts 解析 user_id / scope_id / session_id
// 2. 缺失 store → 根据 config 创建
// 3. 获取 LTM 全局单例
// 4. LTM.KVStore 为 nil → RegisterStore
// 5. scopeConfig 不为 nil → LTM.SetScopeConfig
// 6. 标记 initialized 为 true
func (p *OpenJiuwenProvider) Initialize(ctx context.Context, opts ...ProviderOption) error {
	po := applyOptions(opts...)

	// 对齐 Python: self._user_id = kwargs.get("user_id", self._user_id)
	if po.UserID != "" {
		p.userID = po.UserID
	}
	if po.ScopeID != "" {
		p.scopeID = po.ScopeID
	}
	if po.SessionID != "" {
		p.sessionID = po.SessionID
	}

	// 对齐 Python: if self._kv_store is None: self._kv_store = self._create_kv_store()
	if p.kvStore == nil {
		p.kvStore = p.createKVStore()
	}
	if p.vectorStore == nil {
		p.vectorStore = p.createVectorStore()
	}
	if p.dbStore == nil {
		p.dbStore = p.createDBStore(ctx)
	}
	if p.embeddingModel == nil {
		p.embeddingModel = p.createEmbedding()
	}

	// 对齐 Python: if not self._kv_store or not self._vector_store or not self._db_store: logger.error(...); return
	if p.kvStore == nil || p.vectorStore == nil || p.dbStore == nil {
		// 对齐 Python L114-116: logger.error("[OpenJiuwenMemoryProvider] Store creation failed")
		// Go 差异：Python 是 void 返回，Go 签名返回 error，应返回 error 让调用方感知失败
		logger.Error(logComponent).Msg("failed to create Store")
		return fmt.Errorf("store creation failed: kv=%v vector=%v db=%v",
			p.kvStore != nil, p.vectorStore != nil, p.dbStore != nil)
	}

	// 对齐 Python: self._ltm = LongTermMemory()
	ltmInstance := ltm.GetLongTermMemory()

	// 对齐 Python: if self._ltm.kv_store is None: await self._ltm.register_store(...)
	if ltmInstance.KVStore() == nil {
		registerOpts := []ltm.RegisterStoreOption{
			ltm.WithVectorStore(p.vectorStore),
			ltm.WithDbStore(p.dbStore),
			ltm.WithEmbeddingModel(p.embeddingModel),
		}
		if err := ltmInstance.RegisterStore(ctx, p.kvStore, registerOpts...); err != nil {
			logger.Error(logComponent).Err(err).Msg("LTM RegisterStore failed")
			return err
		}
	}

	// 对齐 Python: if self._scope_config: await self._ltm.set_scope_config(self._scope_id, self._scope_config)
	// 注意：scopeConfig 在构造时已解析（对齐 Python L79），此处仅使用
	if p.scopeConfig != nil {
		if err := ltmInstance.SetScopeConfig(ctx, p.scopeID, p.scopeConfig); err != nil {
			logger.Warn(logComponent).Err(err).Str("scope_id", p.scopeID).Msg("SetScopeConfig failed")
		}
	}

	// 对齐 Python L131: self._is_initialized = True
	p.initialized = true
	return nil
}

// HandleToolCall 处理工具调用并返回结果字符串。
// 对齐 Python: async def handle_tool_call(self, tool_name, args) -> str (L153-164)
func (p *OpenJiuwenProvider) HandleToolCall(ctx context.Context, toolName string, args map[string]any) (string, error) {
	// 对齐 Python L154-155: if not self._ltm or not self._is_initialized: return json.dumps({"error": "Memory provider not initialized"})
	if !p.initialized {
		b, _ := json.Marshal(map[string]string{"error": "Memory provider not initialized"})
		return string(b), nil
	}
	ltmInstance := ltm.GetLongTermMemory()
	if !ltmInstance.IsInitialized() {
		b, _ := json.Marshal(map[string]string{"error": "Memory provider not initialized"})
		return string(b), nil
	}

	// 对齐 Python L156-164: try: if/elif/else except Exception as e: return json.dumps({"error": str(e), "results": []})
	// M-02: 两个已知工具 case 的 error 处理完全一致，合并为单一 case
	switch toolName {
	case "ltm_search", "ltm_search_summary":
		result, err := p.dispatchToolCall(ctx, toolName, args)
		if err != nil {
			// 对齐 Python L163-164: except Exception as e: return json.dumps({"error": str(e), "results": []})
			b, _ := json.Marshal(map[string]any{"error": err.Error(), "results": []any{}})
			return string(b), nil
		}
		b, _ := json.Marshal(result)
		return string(b), nil
	default:
		// 对齐 Python L162: return json.dumps({"error": f"Unknown tool: {tool_name}"})
		b, _ := json.Marshal(map[string]string{"error": fmt.Sprintf("Unknown tool: %s", toolName)})
		return string(b), nil
	}
}

// Prefetch 根据查询预取记忆上下文。
// 对齐 Python: async def prefetch(self, query, **kwargs) -> str (L166-201)
func (p *OpenJiuwenProvider) Prefetch(ctx context.Context, query string, opts ...ProviderOption) (string, error) {
	// 对齐 Python L167-168: if not self._ltm or not self._is_initialized: return ""
	ltmInstance := ltm.GetLongTermMemory()
	if !p.initialized || !ltmInstance.IsInitialized() {
		return "", nil
	}

	po := applyOptions(opts...)
	userID := p.userID
	if po.UserID != "" {
		userID = po.UserID
	}
	scopeID := p.scopeID
	if po.ScopeID != "" {
		scopeID = po.ScopeID
	}

	parts := make([]string, 0)

	// 对齐 Python L172-185: mem_results = await self._ltm.search_user_mem(...)
	func() {
		defer func() {
			if r := recover(); r != nil {
				// 对齐 Python L185-186: except Exception as e: logger.warning(f"prefetch search_user_mem failed: {e}")
				logger.Warn(logComponent).Any("panic", r).Msg("prefetch search_user_mem failed")
			}
		}()
		results, err := ltmInstance.SearchUserMem(ctx, query, defaultRecallUserMemNum,
			ltm.SearchWithUserID(userID),
			ltm.SearchWithScopeID(scopeID),
			ltm.SearchWithThreshold(0.3),
		)
		if err != nil {
			// 对齐 Python L185-186: logger.warning(f"prefetch search_user_mem failed: {e}")
			logger.Warn(logComponent).Err(err).Msg("prefetch search_user_mem failed")
			return
		}
		if len(results) > 0 {
			// 对齐 Python L181: parts.append("## Related Memories")
			parts = append(parts, "## Related Memories")
			for _, r := range results {
				// 对齐 Python L183: type_label = r.mem_info.type.value if r.mem_info.type else "unknown"
				typeLabel := "unknown"
				if r.MemInfo != nil {
					typeLabel = r.MemInfo.Type.String()
				}
				content := ""
				if r.MemInfo != nil {
					content = r.MemInfo.Content
				}
				// 对齐 Python L184: parts.append(f"- [{type_label}] {r.mem_info.content} (score: {r.score:.2f})")
				parts = append(parts, fmt.Sprintf("- [%s] %s (score: %.2f)", typeLabel, content, r.Score))
			}
		}
	}()

	// 对齐 Python L187-199: summary_results = await self._ltm.search_user_history_summary(...)
	func() {
		defer func() {
			if r := recover(); r != nil {
				// 对齐 Python L199-200: except Exception as e: logger.warning(f"prefetch search_user_history_summary failed: {e}")
				logger.Warn(logComponent).Any("panic", r).Msg("prefetch search_user_history_summary failed")
			}
		}()
		results, err := ltmInstance.SearchUserHistorySummary(ctx, query, defaultRecallHistoryMemNum,
			ltm.SearchWithUserID(userID),
			ltm.SearchWithScopeID(scopeID),
			ltm.SearchWithThreshold(0.3),
		)
		if err != nil {
			logger.Warn(logComponent).Err(err).Msg("prefetch search_user_history_summary failed")
			return
		}
		if len(results) > 0 {
			// 对齐 Python L196: parts.append("\n## Related History Summaries")
			// S-03: 保留前导 "\n"——strings.Join 只在元素间插入 \n，
			// 前导 \n 使此标题与上一节之间形成双换行（对齐 Python 拼接效果）
			parts = append(parts, "\n## Related History Summaries")
			for _, r := range results {
				content := ""
				if r.MemInfo != nil {
					content = r.MemInfo.Content
				}
				// 对齐 Python L198: parts.append(f"- {r.mem_info.content} (score: {r.score:.2f})")
				parts = append(parts, fmt.Sprintf("- %s (score: %.2f)", content, r.Score))
			}
		}
	}()

	// 对齐 Python L200-201: if not parts: return "" / return "\n".join(parts) if parts else ""
	if len(parts) == 0 {
		return "", nil
	}
	// M-03: 对齐 Python "\n".join(parts)，使用 strings.Join 替代手动拼接
	result := strings.Join(parts, "\n")
	return result, nil
}

// SyncTurn 同步一轮对话到外部记忆。
// 对齐 Python: async def sync_turn(self, user_msg, assistant_msg, **kwargs) -> None (L203-225)
func (p *OpenJiuwenProvider) SyncTurn(ctx context.Context, userMsg, assistantMsg string, opts ...ProviderOption) error {
	// 对齐 Python L204-205: if not self._ltm or not self._is_initialized: return
	ltmInstance := ltm.GetLongTermMemory()
	if !p.initialized || !ltmInstance.IsInitialized() {
		return nil
	}

	po := applyOptions(opts...)
	userID := p.userID
	if po.UserID != "" {
		userID = po.UserID
	}
	scopeID := p.scopeID
	if po.ScopeID != "" {
		scopeID = po.ScopeID
	}
	sessionID := p.sessionID
	if po.SessionID != "" {
		sessionID = po.SessionID
	}

	// 对齐 Python L209: messages: list[BaseMessage] = []
	var messages []llmschema.BaseMessage
	// 对齐 Python L210-211: if user_msg: messages.append(UserMessage(content=user_msg))
	if userMsg != "" {
		messages = append(messages, llmschema.NewUserMessage(userMsg))
	}
	// 对齐 Python L212-213: if assistant_msg: messages.append(AssistantMessage(content=assistant_msg))
	if assistantMsg != "" {
		messages = append(messages, llmschema.NewAssistantMessage(assistantMsg))
	}
	// 对齐 Python L214-215: if not messages: return
	if len(messages) == 0 {
		return nil
	}

	// T-05: 对齐 Python L216-225: try: await self._ltm.add_messages(...) except Exception as e: logger.warning(...)
	// Python sync_turn 返回 None（吞错），Go 签名保留 error 但此处对齐语义吞掉错误。
	// mem0/viking/agentarts 三个 provider 均已吞错，此处保持四者一致；
	// rail 层 AfterInvoke 同样吞错（只做熔断计数 + Warn 日志），错误不会向上传播。
	func() {
		defer func() {
			if r := recover(); r != nil {
				// 对齐 Python L224-225: except Exception as e: logger.warning(f"sync_turn add_messages failed: {e}")
				logger.Warn(logComponent).Any("panic", r).Msg("sync_turn add_messages failed")
			}
		}()
		// 对齐 Python L217-223: await self._ltm.add_messages(messages, self._agent_memory_config, user_id=user_id, scope_id=scope_id, session_id=session_id)
		_, err := ltmInstance.AddMessages(ctx, messages, p.agentMemoryConfig,
			ltm.WithUserID(userID),
			ltm.WithScopeID(scopeID),
			ltm.WithSessionID(sessionID),
		)
		if err != nil {
			// 对齐 Python L224-225: logger.warning(f"sync_turn add_messages failed: {e}")
			logger.Warn(logComponent).Err(err).Msg("sync_turn add_messages failed")
		}
	}()

	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// dispatchToolCall 分发工具调用到对应的 handleXxx 方法。
// 对齐 Python: handle_tool_call 中的 if/elif 分支
func (p *OpenJiuwenProvider) dispatchToolCall(ctx context.Context, toolName string, args map[string]any) (map[string]any, error) {
	switch toolName {
	case "ltm_search":
		return p.handleSearch(ctx, args)
	case "ltm_search_summary":
		return p.handleSearchSummary(ctx, args)
	default:
		return nil, fmt.Errorf("unknown tool: %s", toolName)
	}
}

// handleSearch 处理 ltm_search 工具调用。
// 对齐 Python: _handle_search (L302-324)
func (p *OpenJiuwenProvider) handleSearch(ctx context.Context, args map[string]any) (map[string]any, error) {
	// 对齐 Python L303-308: results = await self._ltm.search_user_mem(query=..., num=..., user_id=..., scope_id=..., threshold=...)
	query, _ := args["query"].(string)
	num := defaultRecallUserMemNum
	if n, ok := args["num"]; ok {
		num = int(floatVal(n))
	}
	// 对齐 Python L308: threshold=args.get("threshold", 0.3)
	// 使用 floatVal 统一处理 int/float64 等数字类型
	// 对齐 Python L308: threshold=args.get("threshold", 0.3)
	// 直接使用传入值，threshold=0 是合法的（不进行相关性过滤）
	threshold := 0.3
	if t, ok := args["threshold"]; ok {
		threshold = floatVal(t)
	}

	ltmInstance := ltm.GetLongTermMemory()
	results, err := ltmInstance.SearchUserMem(ctx, query, num,
		ltm.SearchWithUserID(p.userID),
		ltm.SearchWithScopeID(p.scopeID),
		ltm.SearchWithThreshold(threshold),
	)
	if err != nil {
		return nil, err
	}

	// 对齐 Python L310-324: 构建 results 列表
	// T-01: 使用包级类型 SearchResultItem（原为方法内局部类型，
	// 外部无法通过具体类型反序列化结果）
	out := make([]SearchResultItem, 0, len(results))
	for _, r := range results {
		typeStr := "unknown"
		memID := ""
		content := ""
		score := r.Score
		if r.MemInfo != nil {
			// 对齐 Python L315: type_label = r.mem_info.type.value if r.mem_info.type else "unknown"
			typeStr = r.MemInfo.Type.String()
			memID = r.MemInfo.MemID
			content = r.MemInfo.Content
		}
		out = append(out, SearchResultItem{
			ID: memID, Content: content, Type: typeStr, Score: score,
		})
	}
	return map[string]any{"results": out, "count": len(out)}, nil
}

// handleSearchSummary 处理 ltm_search_summary 工具调用。
// 对齐 Python: _handle_search_summary (L326-347)
func (p *OpenJiuwenProvider) handleSearchSummary(ctx context.Context, args map[string]any) (map[string]any, error) {
	// 对齐 Python L327-331: results = await self._ltm.search_user_history_summary(query=..., num=..., user_id=..., scope_id=..., threshold=0.3)
	query, _ := args["query"].(string)
	num := defaultRecallHistoryMemNum
	if n, ok := args["num"]; ok {
		num = int(floatVal(n))
	}

	ltmInstance := ltm.GetLongTermMemory()
	results, err := ltmInstance.SearchUserHistorySummary(ctx, query, num,
		ltm.SearchWithUserID(p.userID),
		ltm.SearchWithScopeID(p.scopeID),
		ltm.SearchWithThreshold(0.3),
	)
	if err != nil {
		return nil, err
	}

	// 对齐 Python L333-346: 构建 results 列表
	// T-01: 使用包级类型 SummaryResultItem（原因同 SearchResultItem）
	out := make([]SummaryResultItem, 0, len(results))
	for _, r := range results {
		memID := ""
		content := ""
		score := r.Score
		if r.MemInfo != nil {
			memID = r.MemInfo.MemID
			content = r.MemInfo.Content
		}
		out = append(out, SummaryResultItem{ID: memID, Content: content, Score: score})
	}
	return map[string]any{"results": out, "count": len(out)}, nil
}

// createKVStore 根据 config 创建 KV 存储。
// 对齐 Python: _create_kv_store (L240-258)
func (p *OpenJiuwenProvider) createKVStore() kv.BaseKVStore {
	kvCfg, _ := p.cfg["kv"].(map[string]any)
	if kvCfg == nil {
		kvCfg = make(map[string]any)
	}
	// 对齐 Python L242: backend = kv_cfg.get("backend", self._DEFAULT_KV_BACKEND)
	backend, _ := kvCfg["backend"].(string)
	if backend == "" {
		backend = defaultKVBackend
	}
	switch backend {
	case "memory":
		// 对齐 Python L244-245: InMemoryKVStore()
		return kv.NewInMemoryKVStore()
	case "shelve":
		// 对齐 Python L253-254: ShelveStore(db_path=kv_cfg.get("path", "memory_kv"))
		// M-04: 默认路径对齐 Python 相对路径 "memory_kv"（落在进程 CWD）
		path, _ := kvCfg["path"].(string)
		if path == "" {
			path = "memory_kv"
		}
		store, err := kv.NewFileKVStore(path)
		if err != nil {
			// 对齐 Python L256-257: logger.error("[OpenJiuwenMemoryProvider] KV store creation failed ({backend}): {e}")
			logger.Error(logComponent).Str("backend", backend).Err(err).Msg("failed to create KV store")
			return nil
		}
		return store
	case "sqlite":
		// 对齐 Python L247-251: DbBasedKVStore(engine)
		// M-04: 默认路径对齐 Python 相对路径 "memory_kv.db"
		path, _ := kvCfg["path"].(string)
		if path == "" {
			path = "memory_kv.db"
		}
		dsn := fmt.Sprintf("file:%s?cache=shared&_journal_mode=WAL", path)
		gormDB, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
		if err != nil {
			logger.Error(logComponent).Str("backend", backend).Err(err).Msg("failed to create KV store")
			return nil
		}
		return kv.NewDbBasedKVStore(gormDB)
	default:
		logger.Error(logComponent).Str("backend", backend).Msg("unsupported KV backend type")
		return nil
	}
}

// createVectorStore 根据 config 创建向量存储。
// 对齐 Python: _create_vector_store (L260-270)
func (p *OpenJiuwenProvider) createVectorStore() vector.BaseVectorStore {
	vecCfg, _ := p.cfg["vector"].(map[string]any)
	if vecCfg == nil {
		vecCfg = make(map[string]any)
	}
	// 对齐 Python L262: backend = vec_cfg.get("backend", self._DEFAULT_VECTOR_BACKEND)
	backend, _ := vecCfg["backend"].(string)
	if backend == "" {
		backend = defaultVectorBackend
	}
	switch backend {
	case "chroma":
		// 对齐 Python L264-266: create_vector_store(backend, **{k: v for k, v in vec_cfg.items() if k != "backend"})
		// M-04: Python chroma 默认 persist_directory=None（内存模式），
		// 对齐为空字符串语义（NewChromaVectorStore 内部处理为内存模式）
		persistDir, _ := vecCfg["persist_directory"].(string)
		return vector.NewChromaVectorStore(persistDir)
	default:
		// 对齐 Python L268-269: logger.error("[OpenJiuwenMemoryProvider] Vector store creation failed ({backend}): {e}")
		logger.Error(logComponent).Str("backend", backend).Msg("unsupported vector backend type")
		return nil
	}
}

// createDBStore 根据 config 创建数据库存储。
// 对齐 Python: _create_db_store (L272-284)
func (p *OpenJiuwenProvider) createDBStore(ctx context.Context) db.BaseDbStore {
	dbCfg, _ := p.cfg["db"].(map[string]any)
	if dbCfg == nil {
		dbCfg = make(map[string]any)
	}
	// 对齐 Python L274: backend = db_cfg.get("backend", self._DEFAULT_DB_BACKEND)
	backend, _ := dbCfg["backend"].(string)
	if backend == "" {
		backend = defaultDBBackend
	}
	switch backend {
	case "sqlite":
		// 对齐 Python L276-280: DefaultDbStore(engine)
		// M-05: 默认文件名对齐 Python "memory.db"（相对路径，落在进程 CWD）
		path, _ := dbCfg["path"].(string)
		if path == "" {
			path = "memory.db"
		}
		dsn := fmt.Sprintf("file:%s?cache=shared&_journal_mode=WAL", path)
		gormDB, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
		if err != nil {
			// 对齐 Python L282-283: logger.error("[OpenJiuwenMemoryProvider] DB store creation failed ({backend}): {e}")
			logger.Error(logComponent).Str("backend", backend).Err(err).Msg("failed to create DB store")
			return nil
		}
		return db.NewDefaultDbStore(gormDB)
	default:
		logger.Error(logComponent).Str("backend", backend).Msg("unsupported DB backend type")
		return nil
	}
}

// createEmbedding 根据 config 创建嵌入模型。
// 对齐 Python: _create_embedding (L286-300)
func (p *OpenJiuwenProvider) createEmbedding() embedding.BaseEmbedding {
	embedCfg, _ := p.cfg["embedding"].(map[string]any)
	if embedCfg == nil {
		return nil
	}
	// 对齐 Python L288-289: if not embed_cfg.get("model_name"): return None
	modelName, _ := embedCfg["model_name"].(string)
	if modelName == "" {
		return nil
	}
	// 对齐 Python L291-297: APIEmbedding(config)
	baseURL, _ := embedCfg["base_url"].(string)
	apiKey, _ := embedCfg["api_key"].(string)
	cfg := apiembedding.EmbeddingConfig{
		ModelName: modelName,
		BaseURL:   baseURL,
		APIKey:    apiKey,
	}
	emb := apiembedding.NewAPIEmbedding(cfg)
	if emb == nil {
		// 对齐 Python L298-299: logger.error("[OpenJiuwenMemoryProvider] Embedding creation failed: {e}")
		logger.Error(logComponent).Msg("failed to create Embedding")
		return nil
	}
	return emb
}

// parseScopeConfig 从 config 解析 MemoryScopeConfig。
// 对齐 Python: _parse_scope_config (L230-238)
func (p *OpenJiuwenProvider) parseScopeConfig() *memconfig.MemoryScopeConfig {
	scopeCfg, _ := p.cfg["scope_config"].(map[string]any)
	if len(scopeCfg) == 0 {
		return nil
	}
	data, err := json.Marshal(scopeCfg)
	if err != nil {
		// 对齐 Python L237: logger.warning("[OpenJiuwenMemoryProvider] Failed to parse scope_config: {e}")
		logger.Warn(logComponent).Err(err).Msg("failed to parse scope_config")
		return nil
	}
	cfg := &memconfig.MemoryScopeConfig{}
	if err := json.Unmarshal(data, cfg); err != nil {
		logger.Warn(logComponent).Err(err).Msg("failed to parse scope_config")
		return nil
	}
	return cfg
}
