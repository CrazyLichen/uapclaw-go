package persistence

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/file_connector"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MilvusConnector Milvus 后端接口（P7 实现）。
// P1 只定义接口，实现在 P7 和 ContextEvolutionRail 一起完成。
// Python: openjiuwen/extensions/context_evolver/core/db_connector/milvus_connector.py
type MilvusConnector interface {
	// SaveToDB 保存数据到 Milvus 命名空间
	SaveToDB(ctx context.Context, namespace string, data map[string]any) error
	// LoadFromDB 从 Milvus 命名空间加载数据
	LoadFromDB(ctx context.Context, namespace string) (map[string]any, error)
	// Exists 检查命名空间是否有数据
	Exists(ctx context.Context, namespace string) bool
	// Delete 删除命名空间数据
	Delete(ctx context.Context, namespace string) bool
	// Ping 探测 Milvus 连接可达性（用于 auto 模式后端探测）
	Ping(ctx context.Context) bool
	// Search 按 namespace 检索相似向量（对齐 Python MilvusConnector.search）
	Search(ctx context.Context, namespace string, embedding []float32, topK int, metric string) ([]map[string]any, error)
	// DeleteNodes 按节点 ID 删除指定命名空间数据（对齐 Python delete_nodes）
	DeleteNodes(ctx context.Context, namespace string, nodeIDs []string) bool
	// ListNamespaces 列出全部命名空间（对齐 Python list_namespaces）
	ListNamespaces(ctx context.Context) []string
	// Count 统计命名空间节点数，namespace 为空时统计全集合（对齐 Python count）
	Count(ctx context.Context, namespace string) int
	// Flush 刷新集合持久化（对齐 Python flush）
	Flush(ctx context.Context)
	// Close 关闭客户端连接（对齐 Python close）
	Close(ctx context.Context)
}

// MemoryPersistenceHelper 记忆持久化助手。
// 支持 JSON 文件和 Milvus 双后端。"auto" 模式探测 Milvus 可达性后回退 JSON。
// P1 阶段只实现 JSON 后端，Milvus 在 P7 启用。
// Python: openjiuwen/extensions/context_evolver/core/persistence.py
type MemoryPersistenceHelper struct {
	persistType      string
	persistPath      string
	milvusHost       string
	milvusPort       int
	milvusCollection string

	jsonConnector   *file_connector.JSONFileConnector
	milvusConnector MilvusConnector // P7 注入
	resolvedType    string          // auto 探测后缓存
	resolveOnce     sync.Once       // 保证只探测一次
}

// PersistenceOption 持久化助手配置选项。
type PersistenceOption func(*MemoryPersistenceHelper)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// defaultPersistPath 默认持久化路径模板
	// 对齐 Python: "./memories/{algo_name}/{user_id}.json"
	defaultPersistPath = "./memories/{algo_name}/{user_id}.json"

	// defaultMilvusHost 默认 Milvus 主机
	// 对齐 Python: milvus_host="localhost"
	defaultMilvusHost = "localhost"

	// defaultMilvusPort 默认 Milvus 端口
	// 对齐 Python: milvus_port=19530
	defaultMilvusPort = 19530

	// defaultMilvusCollection 默认 Milvus 集合名
	// 对齐 Python: milvus_collection="vector_nodes"
	defaultMilvusCollection = "vector_nodes"

	// probeTimeout Milvus 探测超时时间
	// 在无 Milvus 环境中 gRPC 连接会阻塞，3 秒超时后回退 JSON 后端
	probeTimeout = 3 * time.Second

	// logComponent 日志组件标识
	logComponent = logger.ComponentCommon
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewMemoryPersistenceHelper 创建记忆持久化助手。
// 对齐 Python 默认 persistType="auto"，惰性探测 Milvus 可达性。
func NewMemoryPersistenceHelper(opts ...PersistenceOption) *MemoryPersistenceHelper {
	h := &MemoryPersistenceHelper{
		persistType:      "auto",
		persistPath:      defaultPersistPath,
		milvusHost:       defaultMilvusHost,
		milvusPort:       defaultMilvusPort,
		milvusCollection: defaultMilvusCollection,
		jsonConnector:    file_connector.NewJSONFileConnector(),
		resolvedType:     "", // auto 模式下待探测
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Namespace 生成 Milvus 命名空间键。
// 对齐 Python _namespace(user_id, algo_name) → "memory_{algo_name}_{user_id}"。
func Namespace(userID, algoName string) string {
	return fmt.Sprintf("memory_%s_%s", algoName, userID)
}

// WithPersistType 设置持久化类型。
func WithPersistType(pt string) PersistenceOption {
	return func(h *MemoryPersistenceHelper) { h.persistType = pt }
}

// WithPersistPath 设置路径模板。
func WithPersistPath(p string) PersistenceOption {
	return func(h *MemoryPersistenceHelper) { h.persistPath = p }
}

// WithMilvusHost 设置 Milvus 主机。
func WithMilvusHost(host string) PersistenceOption {
	return func(h *MemoryPersistenceHelper) { h.milvusHost = host }
}

// WithMilvusPort 设置 Milvus 端口。
func WithMilvusPort(port int) PersistenceOption {
	return func(h *MemoryPersistenceHelper) { h.milvusPort = port }
}

// WithMilvusCollection 设置 Milvus 集合名。
func WithMilvusCollection(name string) PersistenceOption {
	return func(h *MemoryPersistenceHelper) { h.milvusCollection = name }
}

// Save 持久化节点到后端。
// 对齐 Python MemoryPersistenceHelper.save(user_id, algo_name, nodes_dict)。
// auto 模式惰性探测后路由到 milvus 或 json 后端。
// 空数据直接返回（对齐 Python）。
func (h *MemoryPersistenceHelper) Save(ctx context.Context, userID, algoName string, nodesDict map[string]any) error {
	if len(nodesDict) == 0 {
		logger.Debug(logComponent).Str("user_id", userID).Str("algo", algoName).Msg("empty data, skipping persistence")
		return nil
	}
	h.resolveBackend()
	switch h.resolvedType {
	case "milvus":
		ns := Namespace(userID, algoName)
		return h.milvusConnector.SaveToDB(ctx, ns, nodesDict)
	default:
		return h.saveJSON(userID, algoName, nodesDict)
	}
}

// Load 从后端加载节点。
// 对齐 Python MemoryPersistenceHelper.load(user_id, algo_name)。
// auto 模式惰性探测后路由到 milvus 或 json 后端。
func (h *MemoryPersistenceHelper) Load(ctx context.Context, userID, algoName string) (map[string]any, error) {
	h.resolveBackend()
	switch h.resolvedType {
	case "milvus":
		ns := Namespace(userID, algoName)
		return h.milvusConnector.LoadFromDB(ctx, ns)
	default:
		return h.loadJSON(userID, algoName)
	}
}

// SetMilvusConnector 注入 Milvus 连接器（P7 使用）。
// 对齐 Python MemoryPersistenceHelper.set_milvus_connector(connector)。
func (h *MemoryPersistenceHelper) SetMilvusConnector(conn MilvusConnector) {
	h.milvusConnector = conn
}

// ResolvedType 获取解析后的后端类型。
// 对齐 Python MemoryPersistenceHelper.resolved_type 属性。
func (h *MemoryPersistenceHelper) ResolvedType() string {
	return h.resolvedType
}

// PersistType 获取持久化类型配置。
func (h *MemoryPersistenceHelper) PersistType() string {
	return h.persistType
}

// PersistPath 获取路径模板配置。
func (h *MemoryPersistenceHelper) PersistPath() string {
	return h.persistPath
}

// MilvusHost 获取 Milvus 主机配置。
func (h *MemoryPersistenceHelper) MilvusHost() string {
	return h.milvusHost
}

// MilvusPort 获取 Milvus 端口配置。
func (h *MemoryPersistenceHelper) MilvusPort() int {
	return h.milvusPort
}

// MilvusCollection 获取 Milvus 集合名配置。
func (h *MemoryPersistenceHelper) MilvusCollection() string {
	return h.milvusCollection
}

// String 实现 Stringer 接口。
// 对齐 Python MemoryPersistenceHelper.__repr__()。
func (h *MemoryPersistenceHelper) String() string {
	return fmt.Sprintf("MemoryPersistenceHelper(persist_type=%s, persist_path=%s)", h.persistType, h.persistPath)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resolveBackend 惰性探测后端类型。
// 对齐 Python MemoryPersistenceHelper 构造时同步探测，Go 改为惰性避免阻塞。
func (h *MemoryPersistenceHelper) resolveBackend() {
	h.resolveOnce.Do(func() {
		switch h.persistType {
		case "auto":
			if h.milvusConnector != nil {
				if h.probeMilvus() {
					h.resolvedType = "milvus"
					logger.Info(logComponent).Str("resolved_type", "milvus").Msg("auto mode detected Milvus reachable")
					return
				}
			} else if h.milvusHost != "" {
				// 自动创建 MilvusConnectorImpl 并注入
				conn := NewMilvusConnectorImpl(
					WithConnectorHost(h.milvusHost),
					WithConnectorPort(h.milvusPort),
					WithConnectorCollection(h.milvusCollection),
				)
				h.milvusConnector = conn
				if h.probeMilvus() {
					h.resolvedType = "milvus"
					logger.Info(logComponent).Str("resolved_type", "milvus").Msg("auto mode detected Milvus reachable (auto-creating connector)")
					return
				}
			}
			h.resolvedType = "json"
			logger.Warn(logComponent).Str("persist_type", h.persistType).Msg("Milvus unreachable, falling back to JSON backend")
		case "milvus":
			h.resolvedType = "milvus"
		default:
			h.resolvedType = "json"
		}
	})
}

// probeMilvus 探测 Milvus 可达性。
// 对齐 Python: 尝试连接 Milvus，成功则可达，异常则回退 JSON。
// 使用 Ping 探测连接，而非 Exists("__probe__") 这种非语义化的方式。
func (h *MemoryPersistenceHelper) probeMilvus() bool {
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("panic", r).Msg("panic during Milvus probe")
		}
	}()

	// 使用带超时的 context，防止 gRPC 连接在无 Milvus 服务时无限阻塞
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	// 对齐 Python: try MilvusConnector.ping() → success; except → fail
	ok := h.milvusConnector.Ping(ctx)
	if !ok {
		logger.Warn(logComponent).Msg("Milvus probe failed")
		return false
	}
	return true
}

// jsonPath 根据模板生成 JSON 文件路径。
// 对齐 Python _json_path(user_id, algo_name)，替换 {user_id} 和 {algo_name} 占位符。
func (h *MemoryPersistenceHelper) jsonPath(userID, algoName string) string {
	p := h.persistPath
	p = strings.ReplaceAll(p, "{user_id}", userID)
	p = strings.ReplaceAll(p, "{algo_name}", algoName)
	return p
}

// saveJSON 保存到 JSON 文件（合并已有数据）。
// 对齐 Python _save_json(user_id, algo_name, nodes_dict)。
// 先加载已有文件，合并 via dict.update（upsert 语义），再写回。
func (h *MemoryPersistenceHelper) saveJSON(userID, algoName string, nodesDict map[string]any) error {
	path := h.jsonPath(userID, algoName)

	existing := make(map[string]any)
	if h.jsonConnector.Exists(path) {
		loaded, err := h.jsonConnector.LoadFromFile(path)
		if err != nil {
			// 对齐 Python: _save_json 无 try/except，load_from_file 抛异常即中断
			// （json_file_connector.load_from_file 记 error 后 raise）。
			// 继续写入会用本批数据整文件覆盖，静默丢失该 user+algo 全部历史记忆。
			logger.Error(logComponent).Str("path", path).Err(err).Msg("failed to load existing JSON")
			return fmt.Errorf("加载已有 JSON 失败(%s): %w", path, err)
		}
		existing = loaded
	}

	// 合并（upsert 语义），对齐 Python dict.update(nodes_dict)
	for k, v := range nodesDict {
		existing[k] = v
	}

	if err := h.jsonConnector.SaveToFile(path, existing); err != nil {
		return fmt.Errorf("保存 JSON 失败: %w", err)
	}

	logger.Info(logComponent).
		Str("path", path).
		Int("count", len(nodesDict)).
		Str("algo", algoName).
		Msg("memory persisted to JSON")
	return nil
}

// loadJSON 从 JSON 文件加载。
// 对齐 Python _load_json(user_id, algo_name)。
// 文件不存在时返回空 dict。
func (h *MemoryPersistenceHelper) loadJSON(userID, algoName string) (map[string]any, error) {
	path := h.jsonPath(userID, algoName)
	if !h.jsonConnector.Exists(path) {
		return map[string]any{}, nil
	}
	data, err := h.jsonConnector.LoadFromFile(path)
	if err != nil {
		return nil, fmt.Errorf("加载 JSON 失败: %w", err)
	}
	logger.Info(logComponent).
		Str("path", path).
		Int("count", len(data)).
		Str("algo", algoName).
		Msg("memory loaded from JSON")
	return data, nil
}
