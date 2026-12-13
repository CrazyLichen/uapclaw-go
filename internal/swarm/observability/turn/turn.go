// Package turn 提供会话轨迹轮次身份（SessionTurnTracker）。
//
// 一次轨迹轮（turn）= 一个完整 ReAct 循环：循环启动时开启、循环吐出最终
// 文本答案时关闭。循环存活期间到达的用户输入不开新轮——HITL resume
// （ask_user / 权限 / 确认）回答的是 agent 自己提出的问题，循环从阻塞点
// 继续；steer 折入进行中的轮次。
//
// 其余每个入站请求都开新轮，包括把用户文本带进忙碌会话的请求：
// supplement 与 cancel 会放弃正在运行的循环（丢弃未完成的步骤）再运行新
// 消息，被中断的循环永远到不了最终答案，后续消息自起新循环。
//
// 因为 HITL resume 在新 trace 中运行，一个 turn 可能活得比开启它的 trace
// 更久。身份因此挂在 session 上而非任何一条 root span 上，
// uapclaw.turn.id 是下游把同一轮的多条 trace 拼回一起的锚。
//
// 判定"请求是否续接当前轮"需要本模块不持有的运行时状态，由调用方裁决
// 后传入；本模块只保存由此推出的身份。
//
// 文件目录：
//
//	turn/
//	├── doc.go    # 包文档
//	└── turn.go  # TurnIdentity + SessionTurnTracker
//
// 对应 Python 代码：jiuwenswarm/observability/turn.py（全文 182 行，一文件一模块）。
package turn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
)

// ──────────────────────────── 常量 ────────────────────────────

// SessionStateKey 保存轮次身份序列化快照的 session state 键。加命名空间
// 前缀避免与 harness 自身的 deepagent 状态块冲突。
// Python: SESSION_STATE_KEY = "trajectory_turn"（turn.py:43）。
const SessionStateKey = "trajectory_turn"

// turnIDField TurnIdentity.to_dict 的 turn_id 字段名。
// Python: _TURN_ID_FIELD（turn.py:45）。
const turnIDField = "turn_id"

// turnNumberField TurnIdentity.to_dict 的 turn_number 字段名。
// Python: _TURN_NUMBER_FIELD（turn.py:46）。
const turnNumberField = "turn_number"

// ──────────────────────────── 结构体 ────────────────────────────

// TurnSession 轮次身份持久化所需的会话能力（Python 经 duck typing 探测，
// Go 收窄为窄接口，同 goal.GoalSession 口径）。
type TurnSession interface {
	// GetState 读取状态
	GetState(key state.StateKey) (any, error)
	// UpdateState 写入状态
	UpdateState(data map[string]any)
	// Commit 显式提交到检查点
	Commit(ctx context.Context) error
}

// TurnIdentity 一个轨迹轮的身份。
//
// TurnID 每条承载本轮片段的 trace 共享的稳定标识；HITL resume 跨 trace
// 边界复用它。TurnNumber 会话内 1 起的轮次序号。
//
// Python: TurnIdentity dataclass（turn.py:51-71）。
type TurnIdentity struct {
	// TurnID 跨 trace 的轮次稳定标识
	TurnID string
	// TurnNumber 会话内 1 起序号
	TurnNumber int
}

// ToDict 序列化为 session state 可持久化的 map。
// Python: TurnIdentity.to_dict（turn.py:73-85）。
func (t TurnIdentity) ToDict() map[string]any {
	return map[string]any{
		turnIDField:     t.TurnID,
		turnNumberField: t.TurnNumber,
	}
}

// TurnIdentityFromDict 从 ToDict 产物还原；畸形快照一律按"无身份"处理
// （退化成开新轮）而不是让请求失败。
// Python: TurnIdentity.from_dict（turn.py:87-111）。
func TurnIdentityFromDict(data any) *TurnIdentity {
	dict, ok := data.(map[string]any)
	if !ok {
		return nil
	}
	turnID := ""
	if v, ok := dict[turnIDField].(string); ok {
		turnID = strings.TrimSpace(v)
	}
	// JSON 往返后 int 可能变成 int64 / float64，统一收敛。
	rawNumber := dict[turnNumberField]
	number := 0
	switch n := rawNumber.(type) {
	case int:
		number = n
	case int64:
		number = int(n)
	case float64:
		if n != float64(int(n)) {
			return nil
		}
		number = int(n)
	default:
		return nil
	}
	if turnID == "" || number < 1 {
		return nil
	}
	return &TurnIdentity{TurnID: turnID, TurnNumber: number}
}

// SessionTurnTracker 解析入站请求归属的轨迹轮。
//
// 每个 session 作用域的适配器持有一个。内存副本服务 HITL resume：agent
// 阻塞等问询期间适配器存活，身份随取随用；session state 副本是持久副本，
// 覆盖活得比适配器更久的 resume——重载的会话、或回放一轮的 rewind。
//
// Python: SessionTurnTracker（turn.py:113-182）。
type SessionTurnTracker struct {
	mu      sync.Mutex
	current *TurnIdentity
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSessionTurnTracker 构造空 tracker。Python: __init__（turn.py:131-133）。
func NewSessionTurnTracker() *SessionTurnTracker {
	return &SessionTurnTracker{}
}

// Current 返回最近解析出的轮次身份（可能为 nil）。
// Python: current property（turn.py:135-140）。
func (t *SessionTurnTracker) Current() *TurnIdentity {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.current
}

// Resolve 为即将打开 root span 的请求解析所属轮次。
//
// continuesTurn 表示该请求续接已在运行的 ReAct 循环而不是新开一个——
// HITL resume，或折入进行中轮次的 steer。该判定由调用方负责；本类型只
// 保存它隐含的身份。
//
// Python: resolve（turn.py:142-172）。
func (t *SessionTurnTracker) Resolve(session TurnSession, continuesTurn bool) TurnIdentity {
	t.mu.Lock()
	known := t.current
	t.mu.Unlock()
	if known == nil {
		known = load(session)
	}
	if continuesTurn && known != nil {
		// 请求续接的循环就是正在跑的循环——同一轮、新 trace。
		// 重新暂存，让 Sync 即使在本 tracker 未读 Session 就解析出身份时
		// 也能对内存副本做检查点。
		t.mu.Lock()
		t.current = known
		t.mu.Unlock()
		persist(session, *known)
		return *known
	}
	previousNumber := 0
	if known != nil {
		previousNumber = known.TurnNumber
	}
	resolved := TurnIdentity{TurnID: newTurnID(), TurnNumber: previousNumber + 1}
	t.mu.Lock()
	t.current = &resolved
	t.mu.Unlock()
	persist(session, resolved)
	return resolved
}

// Sync 在会话可用后持久化并检查点已解析的轮次。
//
// 全新消息在会话存在前就解析轮次，resolve 时的写盘是 no-op；运行拿到
// session 后调用本方法补上缺口。UpdateState 只改活着的 Session；
// Commit 才能让重建的适配器恢复计数。
//
// Python: sync（turn.py:174-194）。
func (t *SessionTurnTracker) Sync(session TurnSession) {
	t.mu.Lock()
	current := t.current
	t.mu.Unlock()
	if current == nil {
		return
	}
	if !persist(session, *current) {
		return
	}
	if err := session.Commit(context.Background()); err != nil {
		logger.Debug(logger.ComponentChannel).
			Err(err).
			Msg("[Trajectory] turn state commit failed")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// load 读取持久化身份；任何失败按"缺席"处理。
// Python: SessionTurnTracker._load（turn.py:196-205）。
func load(session TurnSession) *TurnIdentity {
	if session == nil {
		return nil
	}
	raw, err := session.GetState(state.StringKey(SessionStateKey))
	if err != nil {
		// 任何失败按"缺席"处理（Python try/except 同款），不区分缺键与读错误。
		logger.Debug(logger.ComponentChannel).
			Err(err).
			Msg("[Trajectory] turn state read failed")
		return nil
	}
	return TurnIdentityFromDict(raw)
}

// persist 尽力把身份暂存进 session state。
//
// 为一个观测计数器让整个请求失败不划算，所以本方法绝不向上抛错。
// Python: SessionTurnTracker._persist（turn.py:207-220）。
func persist(session TurnSession, identity TurnIdentity) bool {
	if session == nil {
		return false
	}
	session.UpdateState(map[string]any{SessionStateKey: identity.ToDict()})
	return true
}

// newTurnID 生成轮次稳定标识（Python uuid4().hex 等价物）。
func newTurnID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		logger.Warn(logger.ComponentChannel).
			Err(err).
			Msg("[Trajectory] turn id generation failed")
		return ""
	}
	return hex.EncodeToString(b[:])
}
