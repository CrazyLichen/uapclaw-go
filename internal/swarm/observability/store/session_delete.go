// 产品 Session 删除的进程内轨迹生命周期。
// Python: jiuwenswarm/observability/session_delete.py 全量。
package store

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

const sessionDeleteLogComponent = logger.ComponentChannel

// ──────────────────────────── 常量 ────────────────────────────

// maxCommittedTombstones 保留的已提交墓碑数，用于拒收已删除会话的迟到记录。
// 迟到记录在删除后数秒内到达，因此只需最近若干个；prepared 状态永不淘汰。
// Python: session_delete.py:20-22。
const maxCommittedTombstones = 1024

// ──────────────────────────── 结构体 ────────────────────────────

// deleteState 删除状态枚举。Python: _DeleteState :28-32。
type deleteState int

// 删除状态。
const (
	deleteStatePrepared deleteState = iota
	deleteStateCommitted
)

// TrajectorySessionDeleteBackend 能原子删除一个 Session 的存储后端。
// Python: session_delete.py:24-37 Protocol。
type TrajectorySessionDeleteBackend interface {
	// BeginSessionDelete 进程墓碑安装后排空 Session 写者
	BeginSessionDelete(sessionID string) error
	// AbortSessionDelete 产品删除失败后恢复 Session 写者
	AbortSessionDelete(sessionID string) error
	// CommitSessionDelete 关闭并删除 Session 拥有的全部数据库文件
	CommitSessionDelete(sessionID string) error
}

// TrajectorySessionDeleteLifecycle 把 Session 墓碑与可选的路由存储后端协调起来。
// 进程墓碑先于后端排空安装，因此删除期间或之后到达的记录无法重开 Session
// 数据库。abort 总是移除该墓碑，即使后端回滚自身报错。无后端时（轨迹 runtime
// 惰性启动，UI store 关闭时不存在），commit 仍删除 Session 的数据库文件——
// 它们来自更早的运行。Python: session_delete.py:40-60。
type TrajectorySessionDeleteLifecycle struct {
	mu             sync.RWMutex
	backend        TrajectorySessionDeleteBackend
	databaseRoot   *string
	states         map[string]deleteState
	stateOrder     *list.List
	operationLocks map[string]*sessionOperation
}

// sessionOperation 每 session 的操作锁与持有/等待者计数。
type sessionOperation struct {
	mu    sync.Mutex
	users int
}

// NewTrajectorySessionDeleteLifecycle 构造。
func NewTrajectorySessionDeleteLifecycle() *TrajectorySessionDeleteLifecycle {
	return &TrajectorySessionDeleteLifecycle{
		states:         map[string]deleteState{},
		stateOrder:     list.New(),
		operationLocks: map[string]*sessionOperation{},
	}
}

// SetBackend 替换活动的路由存储后端，不清除墓碑。Python: :62-66。
func (l *TrajectorySessionDeleteLifecycle) SetBackend(backend TrajectorySessionDeleteBackend) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.backend = backend
}

// SetDatabaseRoot 记住会话数据库所在，供无后端删除使用；runtime 关停后仍保留
// ——文件比 runtime 长寿。Python: :68-73。
func (l *TrajectorySessionDeleteLifecycle) SetDatabaseRoot(databaseRoot string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if databaseRoot == "" {
		l.databaseRoot = nil
	} else {
		l.databaseRoot = &databaseRoot
	}
}

// Begin 安装墓碑并同步排空 Session 后端。Python: :75-89 begin。
func (l *TrajectorySessionDeleteLifecycle) Begin(sessionID string) error {
	resolved, err := requireSessionID(sessionID)
	if err != nil {
		return err
	}
	release := l.enterOperation(resolved)
	defer release()
	l.mu.Lock()
	if _, exists := l.states[resolved]; exists {
		l.mu.Unlock()
		return nil
	}
	l.states[resolved] = deleteStatePrepared
	l.stateOrder.PushBack(resolved)
	backend := l.backend
	l.mu.Unlock()
	if backend != nil {
		if err := backend.BeginSessionDelete(resolved); err != nil {
			l.mu.Lock()
			delete(l.states, resolved)
			l.removeFromOrder(resolved)
			l.mu.Unlock()
			logger.Error(sessionDeleteLogComponent).Err(err).Str("session_id", resolved).
				Msg("[trajectory] session delete begin failed")
			return err
		}
	}
	return nil
}

// Abort 回滚 prepared 删除并允许 Session 再次写入。Python: :91-105 abort。
func (l *TrajectorySessionDeleteLifecycle) Abort(sessionID string) error {
	resolved, err := requireSessionID(sessionID)
	if err != nil {
		return err
	}
	release := l.enterOperation(resolved)
	defer release()
	l.mu.Lock()
	if l.states[resolved] != deleteStatePrepared {
		l.mu.Unlock()
		return nil
	}
	backend := l.backend
	l.mu.Unlock()
	// abort 总是移除墓碑，即使后端回滚自身报错。
	if backend != nil {
		_ = backend.AbortSessionDelete(resolved)
	}
	l.mu.Lock()
	delete(l.states, resolved)
	l.removeFromOrder(resolved)
	l.mu.Unlock()
	return nil
}

// Commit 删除 Session 存储并在成功后保留墓碑。Python: :107-124 commit。
func (l *TrajectorySessionDeleteLifecycle) Commit(sessionID string) error {
	resolved, err := requireSessionID(sessionID)
	if err != nil {
		return err
	}
	release := l.enterOperation(resolved)
	defer release()
	l.mu.Lock()
	if l.states[resolved] == deleteStateCommitted {
		l.mu.Unlock()
		return nil
	}
	l.states[resolved] = deleteStatePrepared
	l.stateOrder.PushBack(resolved)
	backend := l.backend
	databaseRoot := l.databaseRoot
	l.mu.Unlock()
	if backend != nil {
		if err := backend.CommitSessionDelete(resolved); err != nil {
			l.mu.Unlock()
			logger.Error(sessionDeleteLogComponent).Err(err).Str("session_id", resolved).
				Msg("[trajectory] session delete commit failed")
			l.mu.Lock()
			return err
		}
	} else {
		deleteSessionDatabase(resolved, databaseRoot)
	}
	l.mu.Lock()
	l.states[resolved] = deleteStateCommitted
	l.evictCommittedTombstones()
	l.mu.Unlock()
	return nil
}

// AcceptsRecords 新记录是否可为该 Session 路由。Python: :126-133。
func (l *TrajectorySessionDeleteLifecycle) AcceptsRecords(sessionID string) bool {
	resolved := strings.TrimSpace(sessionID)
	if resolved == "" {
		return false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	_, tombstoned := l.states[resolved]
	return !tombstoned
}

// enterOperation 每 session 操作锁（带计数，无人需要即移除）。
// Python: :135-158 _operation。
func (l *TrajectorySessionDeleteLifecycle) enterOperation(sessionID string) func() {
	l.mu.Lock()
	operation, ok := l.operationLocks[sessionID]
	if !ok {
		operation = &sessionOperation{}
		l.operationLocks[sessionID] = operation
	}
	operation.users++
	l.mu.Unlock()
	operation.mu.Lock()
	return func() {
		operation.mu.Unlock()
		l.mu.Lock()
		operation.users--
		if operation.users <= 1 {
			if operation.users == 0 {
				delete(l.operationLocks, sessionID)
			} else {
				l.operationLocks[sessionID] = operation
			}
		} else {
			l.operationLocks[sessionID] = operation
		}
		l.mu.Unlock()
	}
}

// evictCommittedTombstones 淘汰最旧的已提交墓碑（prepared 永不淘汰）。
// Python: :160-167。
func (l *TrajectorySessionDeleteLifecycle) evictCommittedTombstones() {
	var committed []string
	for element := l.stateOrder.Front(); element != nil; element = element.Next() {
		sessionID := element.Value.(string)
		if l.states[sessionID] == deleteStateCommitted {
			committed = append(committed, sessionID)
		}
	}
	excess := len(committed) - maxCommittedTombstones
	if excess <= 0 {
		return
	}
	for _, sessionID := range committed[:excess] {
		delete(l.states, sessionID)
		l.removeFromOrder(sessionID)
	}
}

// removeFromOrder 从顺序表移除条目。
func (l *TrajectorySessionDeleteLifecycle) removeFromOrder(sessionID string) {
	for element := l.stateOrder.Front(); element != nil; element = element.Next() {
		if element.Value.(string) == sessionID {
			l.stateOrder.Remove(element)
			return
		}
	}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// 全局生命周期单例。Python: trajectory_session_delete_lifecycle :190。
var trajectorySessionDeleteLifecycle = NewTrajectorySessionDeleteLifecycle()

// SetTrajectorySessionDeleteBackend 把活动路由轨迹存储接到 Session 删除。
// Python: :192-195。
func SetTrajectorySessionDeleteBackend(backend TrajectorySessionDeleteBackend) {
	trajectorySessionDeleteLifecycle.SetBackend(backend)
}

// SetTrajectorySessionDatabaseRoot 记录会话数据库位置供无后端删除。
// Python: :197-200。
func SetTrajectorySessionDatabaseRoot(databaseRoot string) {
	trajectorySessionDeleteLifecycle.SetDatabaseRoot(databaseRoot)
}

// BeginTrajectorySessionDelete 准备删除一个 Session 的轨迹存储。
// Python: :202-204。
func BeginTrajectorySessionDelete(sessionID string) error {
	return trajectorySessionDeleteLifecycle.Begin(sessionID)
}

// AbortTrajectorySessionDelete 放弃一个 Session 轨迹存储的删除。
// Python: :206-208。
func AbortTrajectorySessionDelete(sessionID string) error {
	return trajectorySessionDeleteLifecycle.Abort(sessionID)
}

// CommitTrajectorySessionDelete 提交一个 Session 轨迹存储的删除。
// Python: :210-212。
func CommitTrajectorySessionDelete(sessionID string) error {
	return trajectorySessionDeleteLifecycle.Commit(sessionID)
}

// TrajectorySessionAcceptsRecords Session 是否未被删除墓碑标记。
// Python: :214-216。
func TrajectorySessionAcceptsRecords(sessionID string) bool {
	return trajectorySessionDeleteLifecycle.AcceptsRecords(sessionID)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// deleteSessionDatabase 删除一个 Session 的数据库文件。Python: :169-176。
func deleteSessionDatabase(sessionID string, databaseRoot *string) {
	root := ""
	if databaseRoot != nil {
		root = *databaseRoot
	} else {
		root = config.LoadTrajectoryStoreSettings(nil).DatabasePath
	}
	for _, candidate := range databaseFiles(SessionDatabasePath(root, sessionID)) {
		_ = os.Remove(candidate)
	}
}

// requireSessionID 校验非空规范化 session id。Python: :178-182。
func requireSessionID(sessionID string) (string, error) {
	resolved := strings.TrimSpace(sessionID)
	if resolved == "" {
		return "", errors.New("session_id is required")
	}
	return resolved, nil
}

// SessionDatabasePath 返回一个会话拥有的防穿越 SQLite 路径。
// session id 只作哈希输入，路径不含用户可控成分。Python: config.py:87-105。
func SessionDatabasePath(databaseRoot, sessionID string) string {
	normalized := strings.TrimSpace(sessionID)
	digest := sha256.Sum256([]byte(normalized))
	hexed := hex.EncodeToString(digest[:])
	return filepath.Join(databaseRoot, hexed[:2], hexed+".sqlite3")
}

// _ 消除未使用导入。
var _ = errors.New
