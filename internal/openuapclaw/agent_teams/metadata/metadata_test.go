package metadata_test

import (
	"context"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/kv_cache"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/metadata"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
)

// ──────────────────────────── 结构体 ────────────────────────────

// fakeSessionFacade 用于测试的内存 SessionFacade 实现
type fakeSessionFacade struct {
	data map[string]any
}

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

func newFakeSessionFacade() *fakeSessionFacade {
	return &fakeSessionFacade{data: make(map[string]any)}
}

// GetAgentID 空桩（SessionFacade 15.24c 扩面：GetAgentID/GetTeamID）。
func (f *fakeSessionFacade) GetAgentID() string { return "" }

// GetTeamID 空桩（SessionFacade 15.24c 扩面）。
func (f *fakeSessionFacade) GetTeamID() string { return "" }

func (f *fakeSessionFacade) GetSessionID() string            { return "test-session" }
func (f *fakeSessionFacade) UpdateState(data map[string]any) { f.data = data }
func (f *fakeSessionFacade) GetState(key state.StateKey) (any, error) {
	return f.data[key.String()], nil
}
func (f *fakeSessionFacade) DumpState() map[string]any { return f.data }
func (f *fakeSessionFacade) WriteStream(_ context.Context, _ any) error {
	return nil
}
func (f *fakeSessionFacade) WriteCustomStream(_ context.Context, _ any) error {
	return nil
}
func (f *fakeSessionFacade) GetEnv(_ string, _ ...any) any { return nil }
func (f *fakeSessionFacade) Interact(_ context.Context, _ any) error {
	return nil
}

// ClearSession 清空会话状态。
func (f *fakeSessionFacade) ClearSession(_ context.Context) {}

// 编译时检查
var _ interfaces.SessionFacade = (*fakeSessionFacade)(nil)

// ──────────────────────────── 测试 ────────────────────────────

// TestReadTeamsBucket_空命名空间 测试空命名空间返回空 map
// Python: read_teams_bucket(session) 空时返回 {}
func TestReadTeamsBucket_空命名空间(t *testing.T) {
	sess := newFakeSessionFacade()
	result := metadata.ReadTeamsBucket(sess)
	assert.NotNil(t, result)
	assert.Empty(t, result)
}

// TestReadTeamNamespace_存在 测试读取已存在的 team 桶
// Python: read_team_namespace(session, team_name) 存在时返回 dict
func TestReadTeamNamespace_存在(t *testing.T) {
	sess := newFakeSessionFacade()
	sess.UpdateState(map[string]any{
		metadata.TeamsKey: map[string]any{
			"team1": map[string]any{"spec": "data", "db_state": "created"},
		},
	})
	result := metadata.ReadTeamNamespace(sess, "team1")
	assert.NotNil(t, result)
	assert.Equal(t, "data", result["spec"])
}

// TestReadTeamNamespace_不存在 测试读取不存在的 team 桶返回 nil
// Python: read_team_namespace(session, team_name) 不存在时返回 None
func TestReadTeamNamespace_不存在(t *testing.T) {
	sess := newFakeSessionFacade()
	result := metadata.ReadTeamNamespace(sess, "no_team")
	assert.Nil(t, result)
}

// TestReadTeamNamesInSession_正常 测试列出 session 中的 team 名
// Python: read_team_names_in_session(session) -> list[str]
func TestReadTeamNamesInSession_正常(t *testing.T) {
	sess := newFakeSessionFacade()
	sess.UpdateState(map[string]any{
		metadata.TeamsKey: map[string]any{
			"team1": map[string]any{},
			"team2": map[string]any{},
		},
	})
	names := metadata.ReadTeamNamesInSession(sess)
	assert.Len(t, names, 2)
	assert.Contains(t, names, "team1")
	assert.Contains(t, names, "team2")
}

// TestReadTeamDBState_正常 测试读取 db_state 字段
// Python: read_team_db_state(session, team_name) -> str | None
func TestReadTeamDBState_正常(t *testing.T) {
	sess := newFakeSessionFacade()
	sess.UpdateState(map[string]any{
		metadata.TeamsKey: map[string]any{
			"team1": map[string]any{metadata.TeamDBStateKey: "created"},
		},
	})
	result := metadata.ReadTeamDBState(sess, "team1")
	assert.Equal(t, "created", result)
}

// TestReadTeamDBState_不存在 测试 db_state 不存在时返回空字符串
// Python: read_team_db_state(session, team_name) 不存在时返回 None
func TestReadTeamDBState_不存在(t *testing.T) {
	sess := newFakeSessionFacade()
	result := metadata.ReadTeamDBState(sess, "no_team")
	assert.Equal(t, "", result)
}

// TestWriteTeamNamespace_覆盖 测试整体覆盖 team 桶
// Python: write_team_namespace(session, team_name, payload) 全量覆写
func TestWriteTeamNamespace_覆盖(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.WriteTeamNamespace(sess, "team1", map[string]any{"spec": "v1"})
	result := metadata.ReadTeamNamespace(sess, "team1")
	assert.Equal(t, "v1", result["spec"])

	metadata.WriteTeamNamespace(sess, "team1", map[string]any{"spec": "v2"})
	result = metadata.ReadTeamNamespace(sess, "team1")
	assert.Equal(t, "v2", result["spec"])
}

// TestMergeTeamNamespace_浅合并不覆盖无关key 测试浅合并保留其他 key
// Python: merge_team_namespace(session, team_name, partial) 浅合并
func TestMergeTeamNamespace_浅合并不覆盖无关key(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.WriteTeamNamespace(sess, "team1", map[string]any{"spec": "v1", "context": "c1"})
	metadata.MergeTeamNamespace(sess, "team1", map[string]any{"spec": "v2"})
	result := metadata.ReadTeamNamespace(sess, "team1")
	assert.Equal(t, "v2", result["spec"])
	assert.Equal(t, "c1", result["context"])
}

// TestMergeTeamNamespace_桶不存在时创建 测试合并到不存在的桶
// Python: merge_team_namespace(session, team_name, partial) 桶不存在时自动创建
func TestMergeTeamNamespace_桶不存在时创建(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.MergeTeamNamespace(sess, "team1", map[string]any{"spec": "v1"})
	result := metadata.ReadTeamNamespace(sess, "team1")
	assert.Equal(t, "v1", result["spec"])
}

// TestMergeTeamDBState_写入后读取 测试 db_state 写入和读取
// Python: merge_team_db_state(session, team_name, state) 写入后 read_team_db_state 读取
func TestMergeTeamDBState_写入后读取(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.MergeTeamDBState(sess, "team1", "created")
	result := metadata.ReadTeamDBState(sess, "team1")
	assert.Equal(t, "created", result)
}

// TestRemoveTeamNamespace_存在时删除 测试删除已存在的桶
// Python: remove_team_namespace(session, team_name) -> bool
func TestRemoveTeamNamespace_存在时删除(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.WriteTeamNamespace(sess, "team1", map[string]any{"spec": "v1"})
	removed := metadata.RemoveTeamNamespace(sess, "team1")
	assert.True(t, removed)
	assert.Nil(t, metadata.ReadTeamNamespace(sess, "team1"))
}

// TestRemoveTeamNamespace_不存在返回false 测试删除不存在的桶返回 false
// Python: remove_team_namespace(session, team_name) 不存在时返回 False
func TestRemoveTeamNamespace_不存在返回false(t *testing.T) {
	sess := newFakeSessionFacade()
	removed := metadata.RemoveTeamNamespace(sess, "no_team")
	assert.False(t, removed)
}

// TestWriteTeamNamespace_不共享调用方map 写入后修改 payload 不应影响已存储的桶
// Python: teams[team_name] = dict(payload) —— 浅拷贝
func TestWriteTeamNamespace_不共享调用方map(t *testing.T) {
	sess := newFakeSessionFacade()
	payload := map[string]any{"spec": "v1"}
	metadata.WriteTeamNamespace(sess, "team1", payload)

	// 调用方后续修改 payload
	payload["spec"] = "mutated"
	payload["extra"] = "added"

	result := metadata.ReadTeamNamespace(sess, "team1")
	assert.Equal(t, "v1", result["spec"])
	assert.NotContains(t, result, "extra")
}

// TestMergeTeamNamespace_不污染会话内桶 partial 不应直接写穿到会话状态
// Python: bucket = dict(teams.get(team_name) or {}) —— 浅拷贝后合并
func TestMergeTeamNamespace_不污染会话内桶(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.WriteTeamNamespace(sess, "team1", map[string]any{"a": 1})

	// 取出会话里的桶引用，合并后原引用不应被就地修改
	before := metadata.ReadTeamNamespace(sess, "team1")
	metadata.MergeTeamNamespace(sess, "team1", map[string]any{"b": 2})

	assert.NotContains(t, before, "b")
	after := metadata.ReadTeamNamespace(sess, "team1")
	assert.Equal(t, 2, after["b"])
}

// TestPendingResume_读写清 验证冷恢复标记的写入、读取与清除。
func TestPendingResume_读写清(t *testing.T) {
	sess := newFakeSessionFacade()

	_, ok := metadata.ReadPendingResume(sess, "team-a")
	assert.False(t, ok)

	metadata.MergePendingResume(sess, "team-a", map[string]any{"query": "任务"})
	got, ok := metadata.ReadPendingResume(sess, "team-a")
	assert.True(t, ok)
	assert.Equal(t, "任务", got["query"])

	assert.True(t, metadata.ClearPendingResume(sess, "team-a"))
	_, ok = metadata.ReadPendingResume(sess, "team-a")
	assert.False(t, ok)
	assert.False(t, metadata.ClearPendingResume(sess, "team-a"))
}

// TestPendingResume_非dict视为不存在 验证坏数据退化为“没有标记”。
func TestPendingResume_非dict视为不存在(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.MergeTeamNamespace(sess, "team-a", map[string]any{metadata.TeamPendingResumeKey: "bad"})
	_, ok := metadata.ReadPendingResume(sess, "team-a")
	assert.False(t, ok)
}

// TestReadMergeTeamCheckpoints 验证命名 checkpoint 索引的写入与读取。
// Python: read_team_checkpoints / merge_team_checkpoints (metadata.py:129-160)
func TestReadMergeTeamCheckpoints(t *testing.T) {
	sess := newFakeSessionFacade()

	// 缺失命名空间 → 不存在
	_, ok := metadata.ReadTeamCheckpoints(sess, "team-a")
	assert.False(t, ok)

	mapping := map[string]metadata.CheckpointRecord{
		"code-ready": {Count: 12, Description: "编码就绪", CreatedBy: "alice"},
	}
	metadata.MergeTeamCheckpoints(sess, "team-a", mapping)
	got, ok := metadata.ReadTeamCheckpoints(sess, "team-a")
	assert.True(t, ok)
	assert.Equal(t, mapping, got)

	// 覆盖写（merge_team_checkpoints 整表替换）
	mapping2 := map[string]metadata.CheckpointRecord{
		"review-pass": {Count: 30, CreatedBy: "bob"},
	}
	metadata.MergeTeamCheckpoints(sess, "team-a", mapping2)
	got, ok = metadata.ReadTeamCheckpoints(sess, "team-a")
	assert.True(t, ok)
	assert.Equal(t, mapping2, got)
}

// TestReadTeamCheckpoints_坏数据视为不存在 验证非 dict 命名空间/raw 退化为“没有索引”。
// Python: read_team_checkpoints (metadata.py:128-157)
func TestReadTeamCheckpoints_坏数据视为不存在(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.MergeTeamNamespace(sess, "team-a", map[string]any{metadata.TeamCheckpointsKey: "bad"})
	_, ok := metadata.ReadTeamCheckpoints(sess, "team-a")
	assert.False(t, ok)

	// raw 是 dict 但所有条目非法：Python 跳过非法条目返回空 dict（存在）。
	sess2 := newFakeSessionFacade()
	metadata.MergeTeamNamespace(sess2, "team-a", map[string]any{
		metadata.TeamCheckpointsKey: map[string]any{"x": "not-a-record"},
	})
	got, ok := metadata.ReadTeamCheckpoints(sess2, "team-a")
	assert.True(t, ok)
	assert.Empty(t, got)
}

// TestReadTeamCheckpoints_逐条容错与legacy归一 验证非法条目跳过继续、返回部分
// 结果，legacy 裸 int 收敛为固定结构，description/created_by 缺失或 null 归空串。
// Python: read_team_checkpoints (metadata.py:128-157)
func TestReadTeamCheckpoints_逐条容错与legacy归一(t *testing.T) {
	sess := newFakeSessionFacade()
	metadata.MergeTeamNamespace(sess, "team-a", map[string]any{
		metadata.TeamCheckpointsKey: map[string]any{
			"good": map[string]any{
				"count":       12,
				"description": "编码就绪",
				"created_by":  "alice",
			},
			"legacy":      7,
			"legacyFloat": float64(5),
			"badType":     "not-a-record",
			"missingCount": map[string]any{
				"description": "no count",
			},
			"fractionalCount": map[string]any{
				"count": 1.5,
			},
			"nullFields": map[string]any{
				"count":       3,
				"description": nil,
				"created_by":  nil,
			},
		},
	})
	got, ok := metadata.ReadTeamCheckpoints(sess, "team-a")
	assert.True(t, ok)
	assert.Equal(t, map[string]metadata.CheckpointRecord{
		"good":        {Count: 12, Description: "编码就绪", CreatedBy: "alice"},
		"legacy":      {Count: 7},
		"legacyFloat": {Count: 5},
		"nullFields":  {Count: 3},
	}, got)
}

// GetCacheIdentity 返回零值缓存身份（测试替身，不参与 KV 亲和）。
// Python: SessionFacade.get_cache_identity 的测试替身实现。
func (f *fakeSessionFacade) GetCacheIdentity() kv_cache.KVCacheIdentity {
	return kv_cache.KVCacheIdentity{}
}

// GetParentSessionID 返回空父会话（测试替身）。
func (f *fakeSessionFacade) GetParentSessionID() string { return "" }
