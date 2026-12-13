package turn

import (
	"context"
	"fmt"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
)

// fakeTurnSession 测试用会话桩（内存 state）。
type fakeTurnSession struct {
	stateMap map[string]any
	commits  int
}

func newFakeTurnSession() *fakeTurnSession {
	return &fakeTurnSession{stateMap: map[string]any{}}
}

func (f *fakeTurnSession) GetState(key state.StateKey) (any, error) {
	v, ok := f.stateMap[key.String()]
	if !ok {
		return nil, fmt.Errorf("state %s not found", key.String())
	}
	return v, nil
}

func (f *fakeTurnSession) UpdateState(data map[string]any) {
	for k, v := range data {
		f.stateMap[k] = v
	}
}

func (f *fakeTurnSession) Commit(_ context.Context) error {
	f.commits++
	return nil
}

func TestTurnIdentity_序列化往返(t *testing.T) {
	identity := TurnIdentity{TurnID: "abc123", TurnNumber: 3}
	restored := TurnIdentityFromDict(identity.ToDict())
	if restored == nil || restored.TurnID != "abc123" || restored.TurnNumber != 3 {
		t.Fatalf("往返失真: %+v", restored)
	}
}

func TestTurnIdentity_畸形快照按缺席处理(t *testing.T) {
	cases := []any{
		nil,
		"not a dict",
		map[string]any{},
		map[string]any{turnIDField: "", turnNumberField: 1},
		map[string]any{turnIDField: "x"},                       // 缺 number
		map[string]any{turnIDField: "x", turnNumberField: 0},   // number < 1
		map[string]any{turnIDField: "x", turnNumberField: "2"}, // number 非数字
	}
	for i, c := range cases {
		if got := TurnIdentityFromDict(c); got != nil {
			t.Fatalf("case %d: 期望 nil, 得 %+v", i, got)
		}
	}
	// JSON 往返后 number 可能是 float64/int64，应收敛还原。
	if got := TurnIdentityFromDict(map[string]any{turnIDField: "x", turnNumberField: float64(2)}); got == nil || got.TurnNumber != 2 {
		t.Fatalf("float64 number 未还原: %+v", got)
	}
}

func TestSessionTurnTracker_新轮自增(t *testing.T) {
	sess := newFakeTurnSession()
	tracker := NewSessionTurnTracker()

	first := tracker.Resolve(sess, false)
	second := tracker.Resolve(sess, false)
	if first.TurnID == second.TurnID {
		t.Fatal("两个新轮的 turn_id 不应相同")
	}
	if first.TurnNumber != 1 || second.TurnNumber != 2 {
		t.Fatalf("序号应 1 起自增: got %d/%d", first.TurnNumber, second.TurnNumber)
	}
	if tracker.Current().TurnNumber != 2 {
		t.Fatalf("Current 应为最近一次解析: %+v", tracker.Current())
	}
}

func TestSessionTurnTracker_续轮复用身份(t *testing.T) {
	sess := newFakeTurnSession()
	tracker := NewSessionTurnTracker()
	first := tracker.Resolve(sess, false)

	resumed := tracker.Resolve(sess, true)
	if resumed.TurnID != first.TurnID || resumed.TurnNumber != first.TurnNumber {
		t.Fatalf("续轮应复用身份: got %+v want %+v", resumed, first)
	}
}

func TestSessionTurnTracker_无已知身份时续轮开新轮(t *testing.T) {
	tracker := NewSessionTurnTracker() // 无 session 无内存身份
	resolved := tracker.Resolve(nil, true)
	if resolved.TurnID == "" || resolved.TurnNumber != 1 {
		t.Fatalf("空 tracker 续轮应退化开新轮: %+v", resolved)
	}
}

func TestSessionTurnTracker_持久化恢复(t *testing.T) {
	sess := newFakeTurnSession()
	tracker := NewSessionTurnTracker()
	first := tracker.Resolve(sess, false)
	tracker.Sync(sess)
	if sess.commits != 1 {
		t.Fatalf("Sync 应 Commit 一次: %d", sess.commits)
	}

	// 新 tracker（模拟重建的适配器）从 session state 恢复身份。
	reborn := NewSessionTurnTracker()
	continues := reborn.Resolve(sess, true)
	if continues.TurnID != first.TurnID || continues.TurnNumber != first.TurnNumber {
		t.Fatalf("重建适配器续轮应恢复身份: got %+v want %+v", continues, first)
	}
	// 新消息在恢复身份之上自增。
	fresh := reborn.Resolve(sess, false)
	if fresh.TurnNumber != first.TurnNumber+1 {
		t.Fatalf("恢复后新消息应自增: got %d want %d", fresh.TurnNumber, first.TurnNumber+1)
	}
}

func TestSessionTurnTracker_同步无身份为no_op(t *testing.T) {
	sess := newFakeTurnSession()
	tracker := NewSessionTurnTracker()
	tracker.Sync(sess)
	if sess.commits != 0 {
		t.Fatal("无身份时 Sync 不应 Commit")
	}
}
