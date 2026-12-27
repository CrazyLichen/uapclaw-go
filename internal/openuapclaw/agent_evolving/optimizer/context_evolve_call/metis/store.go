package metis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MetisMemoryDelta 一次演进 pass 的输出：演进后的知识库 + 本轮新增 ID。
// Tip 整理采用失效-追加，因此 State 为权威；NewTipIDs/NewToolIDs 只报告本轮新增。
// Python: store.py:42 MetisMemoryDelta
type MetisMemoryDelta struct {
	// UserID 用户作用域标识
	UserID string
	// TaskID 本轮任务标识
	TaskID string
	// State 演进后的完整工作状态
	State *EvolveState
	// NewTipIDs 本轮新增的 Tip ID
	NewTipIDs []string
	// NewToolIDs 本轮新增的 Tool ID
	NewToolIDs []string
}

// userMemory 单个用户的持久化记忆状态。
// Python: store.py:55 _UserMemory
type userMemory struct {
	tips          []Tip
	tools         []*CodeTool
	recentQueries []string
}

// MetisMemoryStore 按用户隔离的 Metis 任务记忆库，支持可选 JSON 持久化。
// 默认快照路径 ./memories/metis/<user_id>.json；persistDir=nil 时为纯内存。
// Python: store.py:65 MetisMemoryStore
type MetisMemoryStore struct {
	// persistDir 快照目录（nil 或空串表示纯内存）
	persistDir *string
	// mu 保护 users map 与持久化
	mu sync.Mutex
	// users user_id -> 内存状态
	users map[string]*userMemory
}

// MetisMemoryStoreOption 构造选项函数。
type MetisMemoryStoreOption func(*MetisMemoryStore)

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 本包日志组件常量。
const logComponent = logger.ComponentAgentCore

// MetisAlgorithmID 算法身份唯一来源（记录与优化器共用）。
// Python: store.py:38 METIS_ALGORITHM_ID = "metis"
const MetisAlgorithmID = "metis"

const (
	// snapshotVersion 快照格式版本。
	// Python: store.py:34 _SNAPSHOT_VERSION = 2
	snapshotVersion = 2
	// defaultPersistDir 默认快照目录。
	defaultPersistDir = "./memories/metis"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// userIDSafeRe 用户标识路径安全化正则。
// Python: store.py:31 _USER_ID_SAFE_RE = re.compile(r"[^A-Za-z0-9_.-]+")
var userIDSafeRe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// 编译期校验满足 ContextStore 契约。
var _ contracts.ContextStore = (*MetisMemoryStore)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewMetisMemoryStore 创建 Metis 记忆库（默认持久化到 ./memories/metis）。
// Python: MetisMemoryStore(persist_dir="./memories/metis")
func NewMetisMemoryStore(opts ...MetisMemoryStoreOption) *MetisMemoryStore {
	defaultDir := defaultPersistDir
	store := &MetisMemoryStore{
		persistDir: &defaultDir,
		users:      map[string]*userMemory{},
	}
	for _, opt := range opts {
		opt(store)
	}
	return store
}

// WithPersistDir 设置快照目录（nil 表示纯内存模式）。
func WithPersistDir(dir *string) MetisMemoryStoreOption {
	return func(s *MetisMemoryStore) {
		if dir == nil {
			s.persistDir = nil
			return
		}
		cp := *dir
		s.persistDir = &cp
	}
}

// LoadState 加载某一用户工作状态深拷贝，供一次演进 pass 修改。
// 为满足 ContextStore 契约返回 any（实际为 *EvolveState）。
// Python: store.py:93 load_state
func (s *MetisMemoryStore) LoadState(_ context.Context, userID string) (any, error) {
	return s.LoadStateTyped(userID)
}

// LoadStateTyped 加载某一用户工作状态深拷贝（强类型便捷入口）。
// Python: store.py:93 load_state
func (s *MetisMemoryStore) LoadStateTyped(userID string) (*EvolveState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mem := s.ensureLoadedLocked(userID)
	return &EvolveState{
		Tips:          CloneTips(mem.tips),
		Tools:         CloneCodeTools(mem.tools),
		RecentQueries: append([]string(nil), mem.recentQueries...),
	}, nil
}

// LoadCandidates 返回完整存活 Tip 与全部 Tool 的深拷贝，供 Manager 选择。
// Python: store.py:103 load_candidates
func (s *MetisMemoryStore) LoadCandidates(_ context.Context, userID string) ([]Tip, []*CodeTool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mem := s.ensureLoadedLocked(userID)
	live := make([]Tip, 0, len(mem.tips))
	for _, tip := range mem.tips {
		if tip != nil && !tip.Base().IsInvalidated {
			live = append(live, CloneTip(tip))
		}
	}
	return live, CloneCodeTools(mem.tools), nil
}

// Commit 应用一次演进记录的增量并持久化结果。
// Python: store.py:116 commit
func (s *MetisMemoryStore) Commit(_ context.Context, record contracts.ContextEvolveRecord) error {
	if record.Algorithm != MetisAlgorithmID {
		return exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg(fmt.Sprintf(
				"MetisMemoryStore.commit rejects records from algorithm %q", record.Algorithm)),
		)
	}
	delta, ok := record.Payload.(*MetisMemoryDelta)
	if !ok || delta == nil {
		return exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg(fmt.Sprintf(
				"MetisMemoryStore.commit expects a MetisMemoryDelta payload, got %T", record.Payload)),
		)
	}
	if record.ScopeID != delta.UserID {
		return exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg(fmt.Sprintf(
				"record scope_id %q does not match delta user_id %q", record.ScopeID, delta.UserID)),
		)
	}
	if delta.State == nil {
		return exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg("MetisMemoryStore.commit delta state is nil"),
		)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	mem := s.ensureLoadedLocked(delta.UserID)
	mem.tips = CloneTips(delta.State.Tips)
	mem.tools = CloneCodeTools(delta.State.Tools)
	mem.recentQueries = append([]string(nil), delta.State.RecentQueries...)

	if err := s.persistLocked(delta.UserID, mem); err != nil {
		return err
	}
	logger.Info(logComponent).
		Str("user_id", delta.UserID).
		Int("tips", len(mem.tips)).
		Int("tools", len(mem.tools)).
		Int("new_count", len(delta.NewTipIDs)+len(delta.NewToolIDs)).
		Msg("[MetisMemoryStore] commit")
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// persistDirEnabled 判断是否启用持久化（统一处理 nil 与空串）。
func (s *MetisMemoryStore) persistDirEnabled() bool {
	return s.persistDir != nil && *s.persistDir != ""
}

// snapshotPath 返回某用户快照文件路径（未启用持久化返回空串）。
// Python: store.py:148 _snapshot_path
func (s *MetisMemoryStore) snapshotPath(userID string) string {
	if !s.persistDirEnabled() {
		return ""
	}
	safe := userIDSafeRe.ReplaceAllString(userID, "_")
	if safe == "" {
		safe = "default"
	}
	return filepath.Join(*s.persistDir, safe+".json")
}

// ensureLoadedLocked 返回指定用户内存状态，首次访问时从磁盘加载。
// 调用方须持有 s.mu。
// Python: store.py:153 _ensure_loaded
func (s *MetisMemoryStore) ensureLoadedLocked(userID string) *userMemory {
	if mem, ok := s.users[userID]; ok && mem != nil {
		return mem
	}
	mem := &userMemory{}
	if path := s.snapshotPath(userID); path != "" {
		raw, err := os.ReadFile(path)
		if err == nil {
			var data map[string]any
			if parseErr := json.Unmarshal(raw, &data); parseErr != nil {
				logger.Warn(logComponent).
					Err(parseErr).
					Str("user_id", userID).
					Msg("[MetisMemoryStore] failed to load snapshot")
			} else {
				tipsRaw, _ := data["tips"].([]any)
				for _, item := range tipsRaw {
					if m, ok := item.(map[string]any); ok {
						mem.tips = append(mem.tips, TipFromDict(m))
					}
				}
				toolsRaw, _ := data["tools"].([]any)
				for _, item := range toolsRaw {
					if m, ok := item.(map[string]any); ok {
						mem.tools = append(mem.tools, ToolFromDict(m))
					}
				}
				if recentRaw, ok := data["recent_queries"].([]any); ok {
					for _, item := range recentRaw {
						mem.recentQueries = append(mem.recentQueries, toString(item))
					}
				}
			}
		} else if !os.IsNotExist(err) {
			logger.Warn(logComponent).
				Err(err).
				Str("user_id", userID).
				Msg("[MetisMemoryStore] failed to load snapshot")
		}
	}
	s.users[userID] = mem
	return mem
}

// persistLocked 将用户记忆库写入快照文件（未启用持久化时跳过）。
// 调用方须持有 s.mu。
// Python: store.py:169 _persist
func (s *MetisMemoryStore) persistLocked(userID string, mem *userMemory) error {
	path := s.snapshotPath(userID)
	if path == "" {
		return nil
	}
	tipDicts := make([]map[string]any, 0, len(mem.tips))
	for _, tip := range mem.tips {
		tipDicts = append(tipDicts, TipToDict(tip))
	}
	toolDicts := make([]map[string]any, 0, len(mem.tools))
	for _, tool := range mem.tools {
		toolDicts = append(toolDicts, ToolToDict(tool))
	}
	data := map[string]any{
		"version":        snapshotVersion,
		"tips":           tipDicts,
		"tools":          toolDicts,
		"recent_queries": append([]string(nil), mem.recentQueries...),
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(data); err != nil {
		return err
	}
	payload := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, payload, 0o644)
}
