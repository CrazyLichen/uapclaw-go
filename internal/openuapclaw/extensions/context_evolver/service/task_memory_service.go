package service

import (
	"context"
	"crypto/md5"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	ceconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/config"
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
	op "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/op"
	cepersistence "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/persistence"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/vector_store"
	aceretrieve "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/retrieve/task/ace"
	cogretrieve "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/retrieve/task/cognition"
	rbretrieve "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/retrieve/task/rb"
	emeretrieve "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/retrieve/task/reme"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
	acesummary "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/summary/task/ace"
	cogsummary "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/summary/task/cognition"
	rbsummary "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/summary/task/rb"
	remesummary "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/summary/task/reme"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RetrieveResult 检索结果。对齐 Python RetrieveResponse(BaseModel)。
type RetrieveResult struct {
	// Status 操作状态（对齐 Python RetrieveResponse.status）
	Status string `json:"status"`
	// MemoryString 格式化后的记忆文本
	MemoryString string
	// RetrievedMemory 检索到的记忆项列表
	RetrievedMemory []ceschema.MemoryItem
	// Query 查询
	Query string
	// UserID 用户标识
	UserID string
	// Algorithm 算法名称
	Algorithm string
}

// SummarizeResult 摘要结果。对齐 Python SummarizeResponse(BaseModel)。
type SummarizeResult struct {
	// Status 操作状态（对齐 Python SummarizeResponse.status）
	Status string `json:"status"`
	// Memories 更新后的 memory 对象列表（Python SummarizeResponse.memory）
	Memories []ceschema.MemoryInterface
	// UserID 用户标识
	UserID string
	// Query 查询
	Query string
	// Algorithm 算法名称
	Algorithm string
}

// PlaybookResult 获取 Playbook 结果。对齐 Python get_playbook 返回字典。
type PlaybookResult struct {
	// UserID 用户标识
	UserID string `json:"user_id"`
	// MemoryCount 记忆数量
	MemoryCount int `json:"memory_count"`
	// Memories 记忆列表（id/content 与节点 metadata 合并）
	Memories []map[string]any `json:"memories"`
}

// ClearPlaybookResult 清除 Playbook 结果。对齐 Python clear_playbook 返回字典。
type ClearPlaybookResult struct {
	// Status 操作状态
	Status string `json:"status"`
	// Message 状态消息
	Message string `json:"message"`
}

// AddMemoryResult 添加记忆结果。
type AddMemoryResult struct {
	// Status 操作状态
	Status string
	// MemoryID 记忆标识
	MemoryID string
	// UserID 用户标识
	UserID string
	// Algorithm 算法名称
	Algorithm string
}

// MaTTSResult MaTTS 试验结果。
type MaTTSResult struct {
	// Trials 试验结果列表
	Trials []TrialOutput
	// Query 查询
	Query string
	// UserID 用户标识
	UserID string
	// MattsMode MaTTS 模式
	MattsMode string
}

// AddMemoryRequest 手动添加记忆请求。对齐 Python AddMemoryRequest。
type AddMemoryRequest struct {
	// Content 记忆内容（必填）
	Content string
	// Query 用于 embedding 的查询（仅 ReasoningBank）
	Query *string
	// WhenToUse 何时使用此记忆（仅 ReMe/RefCon/DivCon）
	WhenToUse *string
	// Title 记忆标题（仅 ReasoningBank）
	Title *string
	// Description 记忆描述（仅 ReasoningBank）
	Description *string
	// Section 记忆分类（仅 ACE），默认 "general"
	Section string
	// Label 记忆标签（仅 ReasoningBank）
	Label *string
	// Attributes 动态 schema 标签（仅 Cognition）
	Attributes map[string]any
}

// taskMemoryServiceConfig 内部配置结构，不导出。
// 对齐 Python TaskMemoryService.__init__ 中所有参数均为可选，走 config.get() 兜底。
type taskMemoryServiceConfig struct {
	// llmModel LLM 模型名称，空=从 ceconfig 读取或使用默认 "gpt-5.2"
	llmModel string
	// embeddingModel Embedding 模型名称，空=从 ceconfig 读取或使用默认 "text-embedding-3-small"
	embeddingModel string
	// apiKey API 密钥，空=从 ceconfig 读取
	apiKey string
	// apiBase API 基地址，空=从 ceconfig 读取或使用默认
	apiBase string
	// retrievalAlgo 检索算法，空=从 ceconfig 读取或使用默认 "ACE"
	retrievalAlgo string
	// summaryAlgo 总结算法，空=从 ceconfig 读取或使用默认 "ACE"
	summaryAlgo string
	// persistType 持久化类型，nil=从 ceconfig 读取，空字符串=关闭
	persistType *string
	// persistPath JSON 持久化路径模板
	persistPath string
	// milvusHost Milvus 主机
	milvusHost string
	// milvusPort Milvus 端口
	milvusPort int
	// milvusCollection Milvus 集合名
	milvusCollection string
}

// TaskMemoryService 任务记忆服务，提供记忆检索/总结/管理的统一入口。
// 对齐 Python TaskMemoryService。
// Python: openjiuwen/extensions/context_evolver/service/task_memory_service.py
type TaskMemoryService struct {
	// serviceContext 共享服务上下文
	serviceContext *cecontext.ServiceContext
	// llm LLM 服务（具体类型，对齐 Python self.llm）
	llm *LLMWrapper
	// embedding Embedding 服务（具体类型，对齐 Python self.embedding）
	embedding *EmbeddingWrapper
	// vectorStore 向量存储
	vectorStore cecontext.VectorStoreService
	// retrievalAlgorithm 检索算法名称
	retrievalAlgorithm string
	// summaryAlgorithm 总结算法名称
	summaryAlgorithm string
	// retrieveFlow 检索管线
	retrieveFlow op.BaseOp
	// summaryFlow 总结管线
	summaryFlow op.BaseOp
	// persistType 持久化类型（nil=关闭）
	persistType *string
	// persistPath JSON 持久化路径模板
	persistPath string
	// milvusHost Milvus 主机
	milvusHost string
	// milvusPort Milvus 端口
	milvusPort int
	// milvusCollection Milvus 集合名
	milvusCollection string
	// persistenceHelper 持久化助手
	persistenceHelper *cepersistence.MemoryPersistenceHelper
}

// ──────────────────────────── 枚举 ────────────────────────────
// TaskMemoryServiceOption 构造选项函数。对齐 Python TaskMemoryService 的可选参数风格。
type TaskMemoryServiceOption func(*taskMemoryServiceConfig)

// ──────────────────────────── 全局变量 ────────────────────────────
// algoNameMap 算法名规范化映射。对齐 Python normalize_algo_name。
var algoNameMap = map[string]string{
	"RB":             "ReasoningBank",
	"REASONINGBANK":  "ReasoningBank",
	"REASONING_BANK": "ReasoningBank",
	"REME":           "ReMe",
	"ACE":            "ACE",
	"REFCON":         "RefCon",
	"DIVCON":         "DivCon",
	"COGNITION":      "Cognition",
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewTaskMemoryService 创建任务记忆服务。
// 对齐 Python TaskMemoryService() 无参创建风格，所有参数从 ceconfig 读取。
// 通过 Functional Options 覆盖默认值。
func NewTaskMemoryService(opts ...TaskMemoryServiceOption) (*TaskMemoryService, error) {
	cfg := &taskMemoryServiceConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	cfg = applyConfigDefaults(cfg)

	// 对齐 Python：logger.info("Initializing TaskMemoryService...")
	logger.Info(logComponent).Msg("Initializing TaskMemoryService")

	// 对齐 Python：创建 ServiceContext
	sc := cecontext.NewServiceContext()

	// 对齐 Python：创建 LLMWrapper（provider/temperature/max_tokens）
	llmProvider := ceconfig.GetString("MODEL_PROVIDER", "OpenAI")
	llmTemperature := configFloat("LLM_TEMPERATURE", 0.7)
	llm, err := NewLLMWrapper(cfg.llmModel, cfg.apiKey, cfg.apiBase, llmTemperature, 4096, llmProvider)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("TaskMemoryService initialization failed")
		return nil, exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryServiceInitFailed,
			exception.WithMsg(fmt.Sprintf("Failed to create LLM wrapper: %s", err.Error())),
		)
	}

	// 对齐 Python：创建 EmbeddingWrapper（支持独立 EMBEDDING_API_KEY/EMBEDDING_API_BASE）
	embedAPIKey := ceconfig.GetString("EMBEDDING_API_KEY", "")
	if embedAPIKey == "" {
		embedAPIKey = cfg.apiKey
	}
	embedAPIBase := ceconfig.GetString("EMBEDDING_API_BASE", "")
	if embedAPIBase == "" {
		embedAPIBase = cfg.apiBase
	}
	emb, err := NewEmbeddingWrapper(cfg.embeddingModel, embedAPIKey, embedAPIBase)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("TaskMemoryService initialization failed")
		return nil, exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryServiceInitFailed,
			exception.WithMsg(fmt.Sprintf("Failed to create Embedding wrapper: %s", err.Error())),
		)
	}

	// 对齐 Python：创建 MemoryVectorStore
	vs := vector_store.NewMemoryVectorStore()

	// 对齐 Python：注册服务
	sc.RegisterService("llm", llm)
	sc.RegisterService("embedding_model", emb)
	sc.RegisterService("vector_store", vs)

	return newTaskMemoryServiceWithServices(sc, llm, emb, vs, cfg)
}

// WithLLMModel 设置 LLM 模型名称。对齐 Python llm_model 参数。
func WithLLMModel(model string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.llmModel = model }
}

// WithEmbeddingModel 设置 Embedding 模型名称。对齐 Python embedding_model 参数。
func WithEmbeddingModel(model string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.embeddingModel = model }
}

// WithAPIKey 设置 API 密钥。对齐 Python api_key 参数。
func WithAPIKey(key string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.apiKey = key }
}

// WithAPIBase 设置 API 基地址。对齐 Python api_base 参数。
func WithAPIBase(base string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.apiBase = base }
}

// WithRetrievalAlgo 设置检索算法。对齐 Python retrieval_algo 参数。
func WithRetrievalAlgo(algo string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.retrievalAlgo = algo }
}

// WithSummaryAlgo 设置总结算法。对齐 Python summary_algo 参数。
func WithSummaryAlgo(algo string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.summaryAlgo = algo }
}

// WithPersistType 设置持久化类型。对齐 Python persist_type 参数。
func WithPersistType(pt string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.persistType = &pt }
}

// WithPersistPath 设置 JSON 持久化路径模板。对齐 Python persist_path 参数。
func WithPersistPath(path string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.persistPath = path }
}

// WithMilvusHost 设置 Milvus 主机。对齐 Python milvus_host 参数。
func WithMilvusHost(host string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.milvusHost = host }
}

// WithMilvusPort 设置 Milvus 端口。对齐 Python milvus_port 参数。
func WithMilvusPort(port int) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.milvusPort = port }
}

// WithMilvusCollection 设置 Milvus 集合名。对齐 Python milvus_collection 参数。
func WithMilvusCollection(collection string) TaskMemoryServiceOption {
	return func(c *taskMemoryServiceConfig) { c.milvusCollection = collection }
}

// Retrieve 检索记忆。对齐 Python TaskMemoryService.retrieve(user_id, query, **kwargs)。
func (s *TaskMemoryService) Retrieve(ctx context.Context, userID string, query string) (*RetrieveResult, error) {
	// 对齐 Python：logger.info("Retrieving task memory for user=%s, query='%s...'", ...)
	logger.Info(logComponent).
		Str("user_id", userID).
		Str("query", truncate(query, 50)).
		Msg("Retrieving task memory")

	// 对齐 Python：创建 RuntimeContext
	rc := cecontext.NewRuntimeContext()
	rc.Set("user_id", userID)
	rc.Set("query", query)

	// 对齐 Python：执行 retrieveFlow
	if err := s.retrieveFlow.Execute(ctx, rc); err != nil {
		return nil, exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryRetrieveExecutionError,
			exception.WithMsg(err.Error()),
		)
	}

	// 对齐 Python：按算法格式化结果
	// 使用 GetTyped[[]ceschema.MemoryItem] 提取，遍历调 FormatMemoryString 构建 MemoryString
	var memoryString string
	retrievedMemories, _ := cecontext.GetTyped[[]ceschema.MemoryItem](rc, "retrieved_memories")

	switch s.retrievalAlgorithm {
	case "ReasoningBank", "ACE":
		// RB/ACE：遍历 MemoryItem 切片，调 FormatMemoryString 拼接
		memoryString = formatMemoryItems(retrievedMemories)
	default:
		// ReMe/RefCon/DivCon/Cognition：直接从 RuntimeContext 取 memory_string
		if ms, ok := rc.Get("memory_string").(string); ok {
			memoryString = ms
		}
	}

	result := &RetrieveResult{
		Status:          "success",
		MemoryString:    memoryString,
		RetrievedMemory: retrievedMemories,
		Query:           query,
		UserID:          userID,
		Algorithm:       s.retrievalAlgorithm,
	}

	// 对齐 Python：logger.info("Retrieved memories:\n%s\nUsing %s memories", ...)
	logger.Info(logComponent).
		Int("memories_count", len(retrievedMemories)).
		Str("algorithm", s.retrievalAlgorithm).
		Msg("Retrieved memories")

	return result, nil
}

// Summarize 总结记忆。对齐 Python TaskMemoryService.summarize(user_id, matts, query, trajectories, **kwargs)。
func (s *TaskMemoryService) Summarize(ctx context.Context, userID string, matts string, query string, trajectories []string, extraKwargs ...map[string]any) (*SummarizeResult, error) {
	// 对齐 Python：logger.info("Summarizing %s trajectories for user=%s", ...)
	logger.Info(logComponent).
		Int("trajectory_count", len(trajectories)).
		Str("user_id", userID).
		Msg("Summarizing trajectories")

	// 对齐 Python：创建 RuntimeContext
	rc := cecontext.NewRuntimeContext()
	rc.Set("user_id", userID)
	rc.Set("matts", matts)
	rc.Set("query", query)
	rc.Set("trajectories", trajectories)

	// 合并额外参数
	for _, kw := range extraKwargs {
		for k, v := range kw {
			rc.Set(k, v)
		}
	}

	// 对齐 Python：执行 summaryFlow
	if err := s.summaryFlow.Execute(ctx, rc); err != nil {
		return nil, exception.NewBaseError(
			exception.StatusToolchainEvolvingMemorySummarizeExecutionError,
			exception.WithMsg(err.Error()),
		)
	}

	// 对齐 Python：按算法提取 memory 对象（[]MemoryInterface）
	var memories []ceschema.MemoryInterface
	switch s.summaryAlgorithm {
	case "ACE":
		typed, _ := cecontext.GetTyped[[]ceschema.ACEMemory](rc, "memories")
		for _, m := range typed {
			memories = append(memories, m)
		}
	case "ReasoningBank":
		typed, _ := cecontext.GetTyped[[]*ceschema.ReasoningBankMemory](rc, "memories")
		for _, m := range typed {
			memories = append(memories, m)
		}
	case "ReMe", "RefCon", "DivCon":
		typed, _ := cecontext.GetTyped[[]*ceschema.ReMeMemory](rc, "memories")
		for _, m := range typed {
			memories = append(memories, m)
		}
	case "Cognition":
		typed, _ := cecontext.GetTyped[[]ceschema.CognitionMemory](rc, "memories")
		for _, m := range typed {
			memories = append(memories, m)
		}
	default:
		typed, _ := cecontext.GetTyped[[]ceschema.ACEMemory](rc, "memories")
		for _, m := range typed {
			memories = append(memories, m)
		}
	}

	result := &SummarizeResult{
		Status:    "success",
		Memories:  memories,
		UserID:    userID,
		Query:     query,
		Algorithm: s.summaryAlgorithm,
	}

	return result, nil
}

// AddMemory 手动添加记忆。对齐 Python TaskMemoryService.add_memory(user_id, request)。
func (s *TaskMemoryService) AddMemory(ctx context.Context, userID string, req AddMemoryRequest) (*AddMemoryResult, error) {
	// 对齐 Python AddMemoryRequest.section: str = "general" 的缺省值语义
	if req.Section == "" {
		req.Section = "general"
	}

	// 对齐 Python：logger.info("Adding manual %s memory for user=%s", ...)
	logger.Info(logComponent).
		Str("algorithm", s.summaryAlgorithm).
		Str("user_id", userID).
		Msg("Adding manual memory")

	var node *schema.VectorNode
	var memoryID string

	switch s.summaryAlgorithm {
	case "ReasoningBank":
		if req.Content == "" {
			return nil, exception.NewBaseError(
				exception.StatusToolchainEvolvingMemoryAddExecutionError,
				exception.WithMsg("ReasoningBank add_memory requires content"),
			)
		}
		node, memoryID = s.createRBMemory(ctx, userID, req)
	case "ReMe", "RefCon", "DivCon":
		whenToUse := firstNonEmpty(req.WhenToUse, req.Query, req.Description)
		if req.Content == "" || whenToUse == "" {
			return nil, exception.NewBaseError(
				exception.StatusToolchainEvolvingMemoryAddExecutionError,
				exception.WithMsg(fmt.Sprintf("%s add_memory requires content and when_to_use", s.summaryAlgorithm)),
			)
		}
		node, memoryID = s.createReMeMemory(ctx, userID, req)
	case "Cognition":
		if req.Content == "" {
			return nil, exception.NewBaseError(
				exception.StatusToolchainEvolvingMemoryAddExecutionError,
				exception.WithMsg("Cognition algorithm requires 'content' parameters"),
			)
		}
		node, memoryID = s.createCognitionMemory(ctx, userID, req)
	case "ACE":
		// Section 已在入口归一化为 "general"，此处只需校验 content
		if req.Content == "" {
			return nil, exception.NewBaseError(
				exception.StatusToolchainEvolvingMemoryAddExecutionError,
				exception.WithMsg("ACE add_memory requires content"),
			)
		}
		node, memoryID = s.createACEMemory(ctx, userID, req)
	default:
		return nil, exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryAddExecutionError,
			exception.WithMsg(fmt.Sprintf("Unsupported algorithm for add_memory: %s", s.summaryAlgorithm)),
		)
	}

	if node == nil {
		return nil, exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryAddExecutionError,
			exception.WithMsg("Failed to create memory node"),
		)
	}

	// 对齐 Python：获取 embedding
	emb, err := s.embedding.Embed(ctx, node.Content)
	if err != nil {
		return nil, exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryEmbeddingExecutionError,
			exception.WithMsg(fmt.Sprintf("Failed to embed memory: %s", err.Error())),
		)
	}
	node.Embedding = emb

	// 对齐 Python：upsert 到 vectorStore
	if err := s.vectorStore.Upsert(ctx, node); err != nil {
		return nil, exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryVectorStoreExecutionError,
			exception.WithMsg(fmt.Sprintf("Failed to upsert memory: %s", err.Error())),
		)
	}

	// 对齐 Python：持久化（{node_id: node_data} dict 格式）
	if s.persistenceHelper != nil {
		algoName := algoToPersistName(s.summaryAlgorithm)
		if err := s.persistenceHelper.Save(ctx, userID, algoName, map[string]any{memoryID: node.ToDict()}); err != nil {
			logger.Error(logComponent).Err(err).Msg("Failed to persist memory")
		}
	}

	// 对齐 Python：logger.info("Added %s memory: %s", ...)
	logger.Info(logComponent).
		Str("algorithm", s.summaryAlgorithm).
		Str("memory_id", memoryID).
		Msg("Added memory")

	return &AddMemoryResult{
		Status:    "success",
		MemoryID:  memoryID,
		UserID:    userID,
		Algorithm: s.summaryAlgorithm,
	}, nil
}

// LoadMemories 从持久化后端加载记忆。对齐 Python TaskMemoryService.load_memories(user_id)。
func (s *TaskMemoryService) LoadMemories(ctx context.Context, userID string) error {
	if s.persistenceHelper == nil {
		return nil // 无持久化后端，直接返回
	}

	algoName := algoToPersistName(s.summaryAlgorithm)
	nodesDict, err := s.persistenceHelper.Load(ctx, userID, algoName)
	if err != nil {
		// 对齐 Python: load_memories 内部捕获异常，只记录日志不重新抛出
		logger.Error(logComponent).
			Str("user_id", userID).
			Err(err).
			Msg("Failed to load existing memories")
		return nil
	}
	if len(nodesDict) == 0 {
		return nil // 对齐 Python: if not data: return
	}

	loaded := 0
	// 对齐 Python：将加载的 node 插入 vectorStore
	// Python 用 {node_id: node_data} dict 格式，不是 {"nodes": [...]} list
	for id, nodeData := range nodesDict {
		if nodeMap, ok := nodeData.(map[string]any); ok {
			vn, err := schema.VectorNodeFromDict(nodeMap)
			if err != nil {
				logger.Warn(logComponent).
					Str("node_id", id).
					Err(err).
					Msg("Failed to load node from persistence")
				continue
			}
			if err := s.vectorStore.Upsert(ctx, vn); err != nil {
				logger.Warn(logComponent).
					Str("node_id", id).
					Err(err).
					Msg("Failed to upsert node into vector store")
			}
			loaded++
		}
	}

	// 对齐 Python: logger.info("Loaded %d memories into vector store (algo=%s)", count, algo_name)
	logger.Info(logComponent).
		Int("count", loaded).
		Str("algo", algoName).
		Msg("Loaded memories into vector store")

	return nil
}

// Reconfigure 重新配置算法并重建管线。对齐 Python TaskMemoryService.reconfigure(algorithm)。
func (s *TaskMemoryService) Reconfigure(algorithm string) error {
	normalized, err := NormalizeAlgoName(algorithm)
	if err != nil {
		return err
	}

	s.retrievalAlgorithm = normalized
	s.summaryAlgorithm = normalized

	// 重建管线
	s.retrieveFlow = s.createRetrieveFlow()
	s.summaryFlow = s.createSummaryFlow()

	// 对齐 Python：logger.info("TaskMemoryService reconfigured: retrieval=%s, summary=%s", ...)
	logger.Info(logComponent).
		Str("retrieval", s.retrievalAlgorithm).
		Str("summary", s.summaryAlgorithm).
		Msg("TaskMemoryService reconfigured")

	return nil
}

// PersistType 返回持久化类型。对齐 Python @property persist_type。
func (s *TaskMemoryService) PersistType() *string { return s.persistType }

// PersistPath 返回持久化路径。对齐 Python @property persist_path。
func (s *TaskMemoryService) PersistPath() string { return s.persistPath }

// MilvusHost 返回 Milvus 主机。对齐 Python @property milvus_host。
func (s *TaskMemoryService) MilvusHost() string { return s.milvusHost }

// MilvusPort 返回 Milvus 端口。对齐 Python @property milvus_port。
func (s *TaskMemoryService) MilvusPort() int { return s.milvusPort }

// MilvusCollection 返回 Milvus 集合名。对齐 Python @property milvus_collection。
func (s *TaskMemoryService) MilvusCollection() string { return s.milvusCollection }

// PersistenceHelper 返回持久化助手。对齐 Python @property persistence_helper。
func (s *TaskMemoryService) PersistenceHelper() *cepersistence.MemoryPersistenceHelper {
	return s.persistenceHelper
}

// SummaryAlgorithm 返回总结算法名称。对齐 Python @property summary_algorithm。
func (s *TaskMemoryService) SummaryAlgorithm() string {
	return s.summaryAlgorithm
}

// VectorStore 返回向量存储服务。对齐 Python TaskMemoryService.vector_store 属性。
// 用于 run_trials 独立模式的持久化预加载/写回。
func (s *TaskMemoryService) VectorStore() cecontext.VectorStoreService {
	return s.vectorStore
}

// GetPlaybook 获取用户的 Playbook 记忆。对齐 Python TaskMemoryService.get_playbook(user_id)。
// 返回 user_id/memory_count/memories，memories 条目为 {"id","content",**metadata}。
func (s *TaskMemoryService) GetPlaybook(ctx context.Context, userID string) (*PlaybookResult, error) {
	if s.vectorStore == nil {
		err := exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryFetchExecutionError,
			exception.WithMsg("vector store is nil"),
		)
		logger.Error(logComponent).Err(err).Str("user_id", userID).Msg("Get playbook failed")
		return nil, err
	}
	// 对齐 Python: vector_store.get_all(metadata_filter={"workspace_id": user_id})
	allVectors := s.vectorStore.GetAll(map[string]any{"workspace_id": userID})
	memories := make([]map[string]any, 0, len(allVectors))
	for _, node := range allVectors {
		if node == nil {
			continue
		}
		// 对齐 Python: {"id": node.id, "content": node.content, **node.metadata}
		// metadata 覆盖同名 id/content 键。
		data := map[string]any{
			"id":      node.ID,
			"content": node.Content,
		}
		for k, v := range node.Metadata {
			data[k] = v
		}
		memories = append(memories, data)
	}
	return &PlaybookResult{
		UserID:      userID,
		MemoryCount: len(memories),
		Memories:    memories,
	}, nil
}

// ClearPlaybook 清除用户的 Playbook 记忆。对齐 Python TaskMemoryService.clear_playbook(user_id)。
// Python 当前实现直接清空整个 vector_store，不做 user_id 过滤。
func (s *TaskMemoryService) ClearPlaybook(ctx context.Context, userID string) (*ClearPlaybookResult, error) {
	// 对齐 Python: logger.warning("Clearing playbook for user=%s", user_id)
	logger.Warn(logComponent).Str("user_id", userID).Msg("Clearing playbook")
	if s.vectorStore == nil {
		err := exception.NewBaseError(
			exception.StatusToolchainEvolvingMemoryClearExecutionError,
			exception.WithMsg("vector store is nil"),
		)
		logger.Error(logComponent).Err(err).Str("user_id", userID).Msg("Clear playbook failed")
		return nil, err
	}
	s.vectorStore.Clear()
	return &ClearPlaybookResult{
		Status:  "success",
		Message: fmt.Sprintf("Cleared playbook for user %s", userID),
	}, nil
}

// NormalizeAlgoName 规范化算法名称。对齐 Python normalize_algo_name。
func NormalizeAlgoName(algo string) (string, error) {
	upper := strings.ToUpper(algo)
	if normalized, ok := algoNameMap[upper]; ok {
		return normalized, nil
	}
	return "", exception.NewBaseError(
		exception.StatusToolchainEvolvingMemoryConfigInvalid,
		exception.WithMsg(fmt.Sprintf(
			"Invalid algorithm '%s'. Must be one of: ACE, ReasoningBank, ReMe, Cognition, RefCon, DivCon.", algo,
		)),
	)
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// newTaskMemoryServiceWithServices 内部构造逻辑，被 NewTaskMemoryService 共用。
func newTaskMemoryServiceWithServices(
	sc *cecontext.ServiceContext,
	llm *LLMWrapper,
	emb *EmbeddingWrapper,
	vs cecontext.VectorStoreService,
	cfg *taskMemoryServiceConfig,
) (*TaskMemoryService, error) {
	// 对齐 Python：规范化算法名
	retrievalAlgo, err := NormalizeAlgoName(cfg.retrievalAlgo)
	if err != nil {
		return nil, err
	}
	summaryAlgo, err := NormalizeAlgoName(cfg.summaryAlgo)
	if err != nil {
		return nil, err
	}

	// 对齐 Python：Configuration 日志
	logger.Info(logComponent).
		Str("llm_model", cfg.llmModel).
		Str("embedding_model", cfg.embeddingModel).
		Msg("Configuration")

	// 对齐 Python：Selected algorithms 日志
	logger.Info(logComponent).
		Str("retrieval", retrievalAlgo).
		Str("summary", summaryAlgo).
		Msg("Selected algorithms")

	svc := &TaskMemoryService{
		serviceContext:     sc,
		llm:                llm,
		embedding:          emb,
		vectorStore:        vs,
		retrievalAlgorithm: retrievalAlgo,
		summaryAlgorithm:   summaryAlgo,
		persistType:        cfg.persistType,
		persistPath:        cfg.persistPath,
		milvusHost:         cfg.milvusHost,
		milvusPort:         cfg.milvusPort,
		milvusCollection:   cfg.milvusCollection,
	}

	// 对齐 Python：创建 MemoryPersistenceHelper
	if cfg.persistType != nil && *cfg.persistType != "" {
		opts := []cepersistence.PersistenceOption{}
		if cfg.persistPath != "" {
			opts = append(opts, cepersistence.WithPersistPath(cfg.persistPath))
		}
		svc.persistenceHelper = cepersistence.NewMemoryPersistenceHelper(opts...)

		// 对齐 Python：logger.info("Memory persistence enabled: type=%s, path=%s", ...)
		logger.Info(logComponent).
			Str("type", *cfg.persistType).
			Str("path", cfg.persistPath).
			Msg("Memory persistence enabled")
	}

	// 对齐 Python：创建管线
	svc.retrieveFlow = svc.createRetrieveFlow()
	svc.summaryFlow = svc.createSummaryFlow()

	// 对齐 Python：logger.info("TaskMemoryService initialized successfully with retrieval=%s, summary=%s", ...)
	logger.Info(logComponent).
		Str("retrieval", retrievalAlgo).
		Str("summary", summaryAlgo).
		Msg("TaskMemoryService initialized successfully")

	return svc, nil
}

// applyConfigDefaults 应用配置默认值。
// 对齐 Python TaskMemoryService.__init__：llm_model or config.get("MODEL_NAME") or "gpt-5.2"。
// 仅处理连接/初始化参数，运行时参数由 ceconfig 实时读取。
func applyConfigDefaults(cfg *taskMemoryServiceConfig) *taskMemoryServiceConfig {
	if cfg == nil {
		cfg = &taskMemoryServiceConfig{}
	}
	// 对齐 Python：llm_model = llm_model or config.get("MODEL_NAME") or config.get("LLM_MODEL", "gpt-5.2")
	if cfg.llmModel == "" {
		cfg.llmModel = ceconfig.GetString("MODEL_NAME", ceconfig.GetString("LLM_MODEL", "gpt-5.2"))
	}
	// 对齐 Python：embedding_model = embedding_model or config.get("EMBEDDING_MODEL", "text-embedding-3-small")
	if cfg.embeddingModel == "" {
		cfg.embeddingModel = ceconfig.GetString("EMBEDDING_MODEL", "text-embedding-3-small")
	}
	// 对齐 Python：api_key = api_key or config.get("API_KEY")
	if cfg.apiKey == "" {
		cfg.apiKey = ceconfig.GetString("API_KEY", "")
	}
	// 对齐 Python：api_base = config.get("API_BASE")
	if cfg.apiBase == "" {
		cfg.apiBase = ceconfig.GetString("API_BASE", "https://api.openai.com/v1")
	}
	// 对齐 Python：retrieval_algo = (retrieval_algo or config.get("RETRIEVAL_ALGO", "ACE")).upper()
	if cfg.retrievalAlgo == "" {
		cfg.retrievalAlgo = ceconfig.GetString("RETRIEVAL_ALGO", "ACE")
	}
	// 对齐 Python：summary_algo = (summary_algo or config.get("SUMMARY_ALGO", "ACE")).upper()
	if cfg.summaryAlgo == "" {
		cfg.summaryAlgo = ceconfig.GetString("SUMMARY_ALGO", "ACE")
	}
	// 对齐 Python：persist_type = persist_type or config.get("PERSIST_TYPE")
	if cfg.persistType == nil {
		if pt := ceconfig.GetString("PERSIST_TYPE", ""); pt != "" {
			cfg.persistType = &pt
		}
	}
	// 对齐 Python：persist_path = persist_path or config.get("PERSIST_PATH", "./memories/{algo_name}/{user_id}.json")
	if cfg.persistPath == "" {
		cfg.persistPath = ceconfig.GetString("PERSIST_PATH", "./memories/{algo_name}/{user_id}.json")
	}
	// 对齐 Python：milvus_host = milvus_host (默认 "localhost")
	if cfg.milvusHost == "" {
		cfg.milvusHost = "localhost"
	}
	// 对齐 Python：milvus_port = milvus_port (默认 19530)
	if cfg.milvusPort == 0 {
		cfg.milvusPort = 19530
	}
	// 对齐 Python：milvus_collection = milvus_collection (默认 "vector_nodes")
	if cfg.milvusCollection == "" {
		cfg.milvusCollection = "vector_nodes"
	}
	return cfg
}

// createRetrieveFlow 创建检索管线。对齐 Python _create_retrieve_flow。
// 运行时参数从 ceconfig 实时读取，对齐 Python config.get()。
func (s *TaskMemoryService) createRetrieveFlow() op.BaseOp {
	sc := s.serviceContext

	switch s.retrievalAlgorithm {
	case "ReasoningBank":
		topK := ceconfig.GetInt("TOPK_QUERY", 1)
		return rbretrieve.NewRBRecallMemoryOp(sc, topK)

	case "ACE":
		return aceretrieve.NewACERecallMemoryOp(sc)

	case "ReMe":
		topKRetrieval := ceconfig.GetInt("TOPK_RETRIEVAL", 10)
		topKRerank := ceconfig.GetInt("TOPK_RERANK", 5)
		llmRerank := ceconfig.GetBool("LLM_RERANK", true)
		llmRewrite := ceconfig.GetBool("LLM_REWRITE", true)
		return op.Seq(emeretrieve.NewRecallMemoryOp(sc, topKRetrieval)).
			Then(emeretrieve.NewRerankMemoryOp(sc, llmRerank, topKRerank)).
			Then(emeretrieve.NewRewriteMemoryOp(sc, llmRewrite))

	case "Cognition":
		topKRetrieval := ceconfig.GetInt("TOPK_RETRIEVAL", 10)
		topKRerank := ceconfig.GetInt("TOPK_RERANK", 5)
		return op.Seq(cogretrieve.NewLoadSchemaOp(sc)).
			Then(cogretrieve.NewClassifyQueryOp(sc)).
			Then(cogretrieve.NewRecallCognitionOp(sc, topKRetrieval)).
			Then(cogretrieve.NewRerankCognitionOp(sc, topKRerank)).
			Then(cogretrieve.NewRewriteMemoryOp(sc))

	case "RefCon", "DivCon":
		// 同 ReMe 但用硬编码参数（对齐 Python）
		return op.Seq(emeretrieve.NewRecallMemoryOp(sc, 10)).
			Then(emeretrieve.NewRerankMemoryOp(sc, true, 5)).
			Then(emeretrieve.NewRewriteMemoryOp(sc, true))

	default:
		// 不应到达（NormalizeAlgoName 已校验），防御性返回 ACE
		return aceretrieve.NewACERecallMemoryOp(sc)
	}
}

// createSummaryFlow 创建总结管线。对齐 Python _create_summary_flow。
// 运行时参数从 ceconfig 实时读取，对齐 Python config.get()。
func (s *TaskMemoryService) createSummaryFlow() op.BaseOp {
	sc := s.serviceContext

	switch s.summaryAlgorithm {
	case "ACE":
		maxPlaybookSize := ceconfig.GetInt("MAX_PLAYBOOK_SIZE", 50)
		useGroundTruth := ceconfig.GetBool("USE_GROUNDTRUTH", false)
		flow := op.Seq(acesummary.NewLoadPlaybookOp(sc)).
			Then(op.Par(acesummary.NewReflectOp(sc, useGroundTruth)).With(acesummary.NewParallelReflectOp(sc, useGroundTruth))).
			Then(op.Par(acesummary.NewCurateOp(sc)).With(acesummary.NewParallelCurateOp(sc))).
			Then(acesummary.NewApplyDeltaOp(sc, maxPlaybookSize))
		if s.persistType != nil {
			flow = flow.Then(acesummary.NewPersistMemoryOp(sc, s.persistenceHelper))
		}
		return flow

	case "ReasoningBank":
		parOp := op.Par(rbsummary.NewSummarizeMemoryOp(sc)).With(rbsummary.NewSummarizeMemoryParallelOp(sc))
		flow := op.Seq(parOp).Then(rbsummary.NewUpdateVectorStoreOp(sc))
		if s.persistType != nil {
			flow = flow.Then(rbsummary.NewPersistMemoryOp(sc, s.persistenceHelper))
		}
		return flow

	case "ReMe":
		extractBest := ceconfig.GetBool("EXTRACT_BEST_TRAJ", true)
		extractWorst := ceconfig.GetBool("EXTRACT_WORST_TRAJ", true)
		extractComparative := ceconfig.GetBool("EXTRACT_COMPARATIVE_TRAJ", true)
		memoryValidation := ceconfig.GetBool("MEMORY_VALIDATION", true)
		memoryDeduplication := ceconfig.GetBool("MEMORY_DEDUPLICATION", true)
		flow := op.Seq(remesummary.NewTrajectoryPreprocessOp(sc)).
			Then(op.Par(
				remesummary.NewSuccessExtractionOp(sc, extractBest),
			).With(
				remesummary.NewFailureExtractionOp(sc, extractWorst),
			).With(
				remesummary.NewComparativeExtractionOp(sc, extractComparative),
			)).
			Then(remesummary.NewMemoryValidationOp(sc, memoryValidation)).
			Then(remesummary.NewMemoryDeduplicationOp(sc, memoryDeduplication, 0.9)).
			Then(remesummary.NewUpdateVectorStoreOp(sc))
		if s.persistType != nil {
			flow = flow.Then(remesummary.NewPersistMemoryOp(sc, s.persistenceHelper))
		}
		return flow

	case "Cognition":
		flow := op.Seq(cogsummary.NewSolutionClassifyOp(sc)).
			Then(cogsummary.NewGenerateExperienceOp(sc)).
			Then(cogsummary.NewUpdateVectorStoreOp(sc))
		if s.persistType != nil {
			flow = flow.Then(cogsummary.NewPersistMemoryOp(sc, s.persistenceHelper))
		}
		return flow

	case "RefCon", "DivCon":
		flow := op.Seq(remesummary.NewTrajectoryPreprocessOp(sc)).
			Then(remesummary.NewComparativeAllExtractionOp(sc, true)).
			Then(remesummary.NewMemoryValidationOp(sc, false)).
			Then(remesummary.NewMemoryDeduplicationOp(sc, true, 0.9)).
			Then(remesummary.NewUpdateVectorStoreOp(sc))
		if s.persistType != nil {
			flow = flow.Then(remesummary.NewPersistMemoryOp(sc, s.persistenceHelper))
		}
		return flow

	default:
		// 防御性返回 ACE flow
		maxPlaybookSize := ceconfig.GetInt("MAX_PLAYBOOK_SIZE", 50)
		return op.Seq(acesummary.NewLoadPlaybookOp(sc)).
			Then(op.Par(acesummary.NewReflectOp(sc, false)).With(acesummary.NewParallelReflectOp(sc, false))).
			Then(op.Par(acesummary.NewCurateOp(sc)).With(acesummary.NewParallelCurateOp(sc))).
			Then(acesummary.NewApplyDeltaOp(sc, maxPlaybookSize))
	}
}

// createRBMemory 创建 ReasoningBank 格式的记忆。
func (s *TaskMemoryService) createRBMemory(_ context.Context, userID string, req AddMemoryRequest) (*schema.VectorNode, string) {
	title := ""
	if req.Title != nil {
		title = *req.Title
	}
	if title == "" {
		if req.Query != nil && *req.Query != "" {
			title = *req.Query
		} else {
			title = "Memory"
		}
	}
	description := ""
	if req.Description != nil {
		description = *req.Description
	}
	if description == "" {
		if req.Query != nil && *req.Query != "" {
			description = *req.Query
		} else {
			description = title
		}
	}
	query := description
	if req.Query != nil && *req.Query != "" {
		query = *req.Query
	}
	label := ""
	if req.Label != nil {
		label = *req.Label
	}

	// 对齐 Python: memoryID = reasoning_bank_{workspaceID}_{md5(title|content)}
	combined := title
	if combined == "" {
		combined = req.Content
	}
	contentHash := md5.Sum([]byte(combined))
	memoryID := fmt.Sprintf("reasoning_bank_%s_%x", userID, contentHash)

	metadata := map[string]any{
		"workspace_id": userID,
		"algorithm":    "ReasoningBank",
		"memory_type":  "manual",
		"title":        title,
		"description":  description,
		"query":        query,
		"label":        label,
	}

	return schema.NewVectorNode(memoryID, req.Content, nil, metadata), memoryID
}

// createReMeMemory 创建 ReMe 格式的记忆。
// 对齐 Python: memory = ReMeMemory(...); vector_node = memory.to_vector_node()
// node_id = f"reme_{workspace_id}_{md5(when_to_use)[:12]}"，嵌入内容为 when_to_use。
func (s *TaskMemoryService) createReMeMemory(_ context.Context, userID string, req AddMemoryRequest) (*schema.VectorNode, string) {
	whenToUse := firstNonEmpty(req.WhenToUse, req.Query, req.Description)
	now := time.Now().UTC()
	stepType := "manual"
	confidence := 1.0
	utility := 1.0
	memory := ceschema.ReMeMemory{
		BaseMemory: ceschema.BaseMemory{WorkspaceID: userID},
		WhenToUse:  whenToUse,
		Content:    req.Content,
		Score:      1.0,
		CreatedAt:  now,
		UpdatedAt:  now,
		Metadata: ceschema.ReMeMemoryMetadata{
			Tags:       []string{},
			StepType:   &stepType,
			ToolsUsed:  []string{},
			Confidence: &confidence,
			Freq:       1,
			Utility:    &utility,
		},
	}
	node := memory.ToVectorNode()
	return node, node.ID
}

// createCognitionMemory 创建 Cognition 格式的记忆。
// Python: TaskMemoryService.add_memory Cognition 分支
func (s *TaskMemoryService) createCognitionMemory(_ context.Context, userID string, req AddMemoryRequest) (*schema.VectorNode, string) {
	desc := firstNonEmpty(req.Description, firstStringPtr(req.WhenToUse, req.Query), nil)
	if desc == "" {
		desc = "Manual Seed"
	}
	q := firstNonEmpty(req.Query, req.WhenToUse)
	if q == "" {
		q = "Manual Seed"
	}
	customAttrs := req.Attributes
	if customAttrs == nil {
		customAttrs = map[string]any{}
	}
	defaultDomain := "general"
	if req.Section != "" && req.Section != "general" {
		defaultDomain = req.Section
	}
	var domain any = defaultDomain
	if v, ok := customAttrs["domain"]; ok {
		domain = v
	}
	var intent any = "general"
	if v, ok := customAttrs["intent"]; ok {
		intent = v
	}
	var other any
	if v, ok := customAttrs["other"]; ok {
		other = v
	}
	finalAttrs := map[string]any{"domain": domain, "intent": intent, "other": other}
	sum := md5.Sum([]byte(req.Content))
	isCorrect := true
	memory := ceschema.CognitionMemory{
		BaseMemory:  ceschema.BaseMemory{WorkspaceID: userID},
		ID:          fmt.Sprintf("%x", sum[:4]),
		Query:       q,
		Description: desc,
		Experience:  []string{req.Content},
		IsCorrect:   &isCorrect,
		Attributes:  finalAttrs,
		CreatedAt:   time.Now().UTC(),
	}
	node := memory.ToVectorNode()
	return node, node.ID
}

// configFloat 读取浮点配置值。对齐 Python config.get(key, default) 的数值语义。
func configFloat(key string, defaultVal float64) float64 {
	v := ceconfig.Get(key, defaultVal)
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		if f, err := strconv.ParseFloat(n, 64); err == nil {
			return f
		}
	}
	return defaultVal
}

// helper 读取首个非空 *string/value
func firstNonEmpty(values ...any) string {
	for _, v := range values {
		if v == nil {
			continue
		}
		switch val := v.(type) {
		case string:
			if val != "" {
				return val
			}
		case *string:
			if val != nil && *val != "" {
				return *val
			}
		}
	}
	return ""
}

// firstStringPtr 返回多个字符串指针中第一个非空值。
func firstStringPtr(vals ...*string) string {
	for _, p := range vals {
		if p != nil && *p != "" {
			return *p
		}
	}
	return ""
}

// createACEMemory 创建 ACE 格式的记忆。
// 对齐 Python: memory = ACEMemory(...); vector_node = memory.to_vector_node()
// node_id = f"ace_{workspace_id}_{id}"，id = f"{section}-{md5(content)[:8]}"。
func (s *TaskMemoryService) createACEMemory(_ context.Context, userID string, req AddMemoryRequest) (*schema.VectorNode, string) {
	contentHash := md5.Sum([]byte(req.Content))
	now := time.Now().UTC()
	memory := ceschema.ACEMemory{
		BaseMemory: ceschema.BaseMemory{WorkspaceID: userID},
		// 4 字节 = 8 个 hex 字符，等价 Python hexdigest()[:8]
		ID:        fmt.Sprintf("%s-%x", req.Section, contentHash[:4]),
		Section:   req.Section,
		Content:   req.Content,
		CreatedAt: now,
		UpdatedAt: now,
	}
	node := memory.ToVectorNode()
	return node, node.ID
}

// algoToPersistName 算法名到持久化名的映射。
// 对齐 Python：ACE->ace, ReasoningBank->rb, ReMe/RefCon/DivCon->reme。
func algoToPersistName(algo string) string {
	switch algo {
	case "ACE":
		return "ace"
	case "ReasoningBank":
		return "rb"
	case "ReMe", "RefCon", "DivCon":
		return "reme"
	case "Cognition":
		return "cognition"
	default:
		return strings.ToLower(algo)
	}
}

// formatMemoryItems 遍历 MemoryItem 切片，调 FormatMemoryString 拼接为文本。
// 对齐 Python 各算法的 memory_string 格式化逻辑。
func formatMemoryItems(items []ceschema.MemoryItem) string {
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, item.FormatMemoryString())
	}
	return strings.Join(parts, "\n")
}
