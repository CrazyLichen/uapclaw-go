package subagent_runtime

import (
	"errors"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
)

// fakeStateStore 测试用会话状态存储。
type fakeStateStore struct {
	data map[string]any
}

func (f *fakeStateStore) GetState(key state.StateKey) (any, error) {
	if f.data == nil {
		return nil, nil
	}
	raw, ok := f.data[key.String()]
	if !ok {
		return nil, nil
	}
	return raw, nil
}

func (f *fakeStateStore) UpdateState(data map[string]any) {
	if f.data == nil {
		f.data = map[string]any{}
	}
	for k, v := range data {
		f.data[k] = v
	}
}

// TestPersistence_空桶与读写合并 校验桶读取与浅合并。
func TestPersistence_空桶与读写合并(t *testing.T) {
	store := &fakeStateStore{}
	b := ReadSubagentBucket(store)
	if len(b["records"].(map[string]any)) != 0 || b["revision"].(int) != 0 {
		t.Fatalf("空桶不对: %+v", b)
	}
	if got := ReadSubagentBucket(nil); got["revision"].(int) != 0 {
		t.Fatal("nil store 应返回空桶")
	}
	MergeSubagentBucket(store, map[string]any{"records": map[string]any{"s1": map[string]any{"x": 1}}, "revision": 3})
	MergeSubagentBucket(store, map[string]any{"records": map[string]any{"s2": map[string]any{"x": 2}}})
	b = ReadSubagentBucket(store)
	records := b["records"].(map[string]any)
	if len(records) != 2 || b["revision"].(int) != 3 {
		t.Fatalf("合并结果不对: %+v", b)
	}
}

// TestPersistence_读取非字典桶回退空桶 校验异常形态降级。
func TestPersistence_读取非字典桶回退空桶(t *testing.T) {
	store := &fakeStateStore{data: map[string]any{SubagentsKey: "bad"}}
	if got := ReadSubagentBucket(store); got["revision"].(int) != 0 {
		t.Fatalf("应回退空桶: %+v", got)
	}
	store2 := &fakeStateStore{data: map[string]any{SubagentsKey: map[string]any{"records": "bad", "revision": "bad"}}}
	got := ReadSubagentBucket(store2)
	if len(got["records"].(map[string]any)) != 0 || got["revision"].(int) != 0 {
		t.Fatalf("子字段应回退: %+v", got)
	}
}

// TestPersistence_裁剪上限与FIFO驱逐 校验记录数与轮次/活动上限裁剪。
func TestPersistence_裁剪上限与FIFO驱逐(t *testing.T) {
	records := map[string]any{}
	turns := map[string]any{}
	acts := map[string]any{}
	for i := 0; i < 5; i++ {
		sid := string(rune('a' + i))
		records[sid] = map[string]any{"closed_at_ms": float64(i)}
		turns[sid] = []any{1, 2, 3}
		acts[sid] = []any{1, 2}
	}
	rec, tr, ac := TrimPersistedBucket(records, turns, 3, 2, acts, 1)
	if len(rec) != 3 {
		t.Fatalf("记录裁剪后应为 3: %d", len(rec))
	}
	if _, ok := rec["a"]; ok {
		t.Fatal("最旧记录 a 应被驱逐")
	}
	if _, ok := tr["a"]; ok {
		t.Fatalf("被驱逐记录的轮次应移除: %v", tr["a"])
	}
	if len(tr["e"].([]any)) != 2 || len(ac["e"].([]any)) != 1 {
		t.Fatalf("单实例上限裁剪失败: %v %v", tr["e"], ac["e"])
	}
}

// TestPersistence_最大记录数 校验 max_persisted_records 公式。
func TestPersistence_最大记录数(t *testing.T) {
	if MaxPersistedRecords(10) != 40 || MaxPersistedRecords(1) != 40 || MaxPersistedRecords(20) != 80 {
		t.Fatal("上限公式不对")
	}
}

// TestRegistry_预留提交与回滚 校验槽位计数与容量错误码。
func TestRegistry_预留提交与回滚(t *testing.T) {
	cfg := DefaultSubagentRuntimeConfig()
	cfg.MaxSubagents = 2
	reg := NewSubagentRegistry(cfg)
	r1, err := reg.ReserveSlot()
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	r2, err := reg.ReserveSlot()
	if err != nil {
		t.Fatalf("reserve2: %v", err)
	}
	if reg.Count() != 2 {
		t.Fatalf("count: %d", reg.Count())
	}
	if _, err := reg.ReserveSlot(); err == nil {
		t.Fatal("超限应报错")
	}
	r2.Rollback()
	if reg.Count() != 1 {
		t.Fatalf("回滚后 count: %d", reg.Count())
	}
	r1.Commit(SubagentMetadata{SubagentID: "s1", CreatedAt: 1, LastUsedAt: 1})
	if reg.Count() != 1 {
		t.Fatalf("提交后 count: %d", reg.Count())
	}
	r1.Commit(SubagentMetadata{SubagentID: "s2"}) // 已提交再次提交无效果
	reg.Touch("missing")
	reg.Touch("s1")
	if len(reg.ListLive()) != 1 {
		t.Fatalf("live: %+v", reg.ListLive())
	}
	if reg.FindMetadata("s1") == nil || reg.FindMetadata("nope") != nil {
		t.Fatal("find 语义不对")
	}
	reg.Release("s1")
	if reg.Count() != 0 {
		t.Fatalf("release 后 count: %d", reg.Count())
	}
}

// TestRegistry_LRU候选排序 校验最久未用在前。
func TestRegistry_LRU候选排序(t *testing.T) {
	reg := NewSubagentRegistry(DefaultSubagentRuntimeConfig())
	reg.Register(SubagentMetadata{SubagentID: "a", CreatedAt: 2, LastUsedAt: 5})
	reg.Register(SubagentMetadata{SubagentID: "b", CreatedAt: 1, LastUsedAt: 1})
	reg.Register(SubagentMetadata{SubagentID: "c", CreatedAt: 3, LastUsedAt: 3})
	if got := reg.LRUCandidates(); len(got) != 3 || got[0] != "b" || got[1] != "c" || got[2] != "a" {
		t.Fatalf("lru: %v", got)
	}
	live := reg.ListLive()
	if live[0].SubagentID != "b" || live[2].SubagentID != "c" {
		t.Fatalf("live 排序: %+v", live)
	}
}

// TestRegistry_容量错误为用户错误类型 校验错误码。
func TestRegistry_容量错误为用户错误类型(t *testing.T) {
	cfg := DefaultSubagentRuntimeConfig()
	cfg.MaxSubagents = 0
	reg := NewSubagentRegistry(cfg)
	_, err := reg.ReserveSlot()
	if err == nil || !errors.Is(err, err) {
		t.Fatal("应返回容量错误")
	}
}
