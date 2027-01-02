package subagent_runtime

import (
	"sort"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionStateStore 父会话状态读写窄接口（*session.Session 满足）。
// Python: Session.get_state / update_state
type SessionStateStore interface {
	GetState(key state.StateKey) (any, error)
	UpdateState(data map[string]any)
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SubagentsKey 父会话检查点中的子代理命名空间键
	// Python: SUBAGENTS_KEY (persistence.py:13)
	SubagentsKey = "subagents"
	// DefaultSnapshotPageSize 快照默认分页大小
	// Python: DEFAULT_SNAPSHOT_PAGE_SIZE (persistence.py:14)
	DefaultSnapshotPageSize = 20
	// MaxTurnsPerInstance 单实例保留的最大轮次数
	// Python: MAX_TURNS_PER_INSTANCE (persistence.py:15)
	MaxTurnsPerInstance = 50
	// MaxActivitiesPerInstance 单实例保留的最大活动数
	// Python: MAX_ACTIVITIES_PER_INSTANCE (persistence.py:16)
	MaxActivitiesPerInstance = 50
)

// ──────────────────────────── 导出函数 ────────────────────────────

// EmptySubagentBucket 返回空的子代理命名空间桶。
// Python: empty_subagent_bucket (persistence.py:19)
func EmptySubagentBucket() map[string]any {
	return map[string]any{
		"records":    map[string]any{},
		"turns":      map[string]any{},
		"activities": map[string]any{},
		"revision":   0,
	}
}

// ReadSubagentBucket 读取子代理命名空间桶，缺失或类型不符时返回空桶。
// Python: read_subagent_bucket (persistence.py:25)
func ReadSubagentBucket(session SessionStateStore) map[string]any {
	if session == nil {
		return EmptySubagentBucket()
	}
	raw, _ := session.GetState(state.StringKey(SubagentsKey))
	bucket, ok := raw.(map[string]any)
	if !ok {
		return EmptySubagentBucket()
	}
	records := asAnyMap(bucket["records"])
	turns := asAnyMap(bucket["turns"])
	activities := asAnyMap(bucket["activities"])
	revision := 0
	if v, isInt := bucket["revision"].(int); isInt {
		revision = v
	} else {
		revision = asInt(bucket["revision"])
	}
	return map[string]any{
		"records":    records,
		"turns":      turns,
		"activities": activities,
		"revision":   revision,
	}
}

// MergeSubagentBucket 将 partial 浅合并进子代理命名空间（records/turns/activities 按 sid 合并）。
// Python: merge_subagent_bucket (persistence.py:43)
func MergeSubagentBucket(session SessionStateStore, partial map[string]any) {
	if session == nil {
		return
	}
	bucket := ReadSubagentBucket(session)
	for key, value := range partial {
		if key == "records" || key == "turns" || key == "activities" {
			if mergedIn, ok := value.(map[string]any); ok {
				merged := asAnyMap(bucket[key])
				for k, v := range mergedIn {
					merged[k] = v
				}
				bucket[key] = merged
				continue
			}
		}
		bucket[key] = value
	}
	session.UpdateState(map[string]any{SubagentsKey: bucket})
}

// MaxPersistedRecords 返回单个父会话可持久化的子代理记录上限。
// Python: max_persisted_records (persistence.py:66)
func MaxPersistedRecords(maxSubagents int) int {
	v := maxSubagents * 4
	if v < 40 {
		return 40
	}
	return v
}

// TrimPersistedBucket 执行记录 FIFO 裁剪与单实例轮次/活动上限裁剪。
// Python: trim_persisted_bucket (persistence.py:71)
func TrimPersistedBucket(
	records map[string]any,
	turns map[string]any,
	maxRecords int,
	maxTurnsPerInstance int,
	activities map[string]any,
	maxActivitiesPerInstance int,
) (map[string]any, map[string]any, map[string]any) {
	trimmedRecords := map[string]any{}
	for k, v := range records {
		trimmedRecords[k] = v
	}
	trimmedTurns := map[string]any{}
	for sid, items := range turns {
		if list, ok := items.([]any); ok {
			copied := make([]any, len(list))
			copy(copied, list)
			trimmedTurns[sid] = copied
		}
	}
	trimmedActivities := map[string]any{}
	for sid, items := range activities {
		if list, ok := items.([]any); ok {
			copied := make([]any, len(list))
			copy(copied, list)
			trimmedActivities[sid] = copied
		}
	}

	for sid, items := range trimmedTurns {
		list := items.([]any)
		if len(list) <= maxTurnsPerInstance {
			continue
		}
		trimmedTurns[sid] = append([]any(nil), list[len(list)-maxTurnsPerInstance:]...)
	}
	for sid, items := range trimmedActivities {
		list := items.([]any)
		if len(list) <= maxActivitiesPerInstance {
			continue
		}
		trimmedActivities[sid] = append([]any(nil), list[len(list)-maxActivitiesPerInstance:]...)
	}

	if len(trimmedRecords) <= maxRecords {
		return trimmedRecords, trimmedTurns, trimmedActivities
	}

	type kv struct {
		sid string
		raw any
		key float64
	}
	sorted := make([]kv, 0, len(trimmedRecords))
	for sid, raw := range trimmedRecords {
		sorted = append(sorted, kv{sid: sid, raw: raw, key: recordSortKey(raw)})
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].key < sorted[j].key })
	excess := len(sorted) - maxRecords
	for i := 0; i < excess; i++ {
		sid := sorted[i].sid
		delete(trimmedRecords, sid)
		delete(trimmedTurns, sid)
		delete(trimmedActivities, sid)
	}
	return trimmedRecords, trimmedTurns, trimmedActivities
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// recordSortKey 计算记录排序键（closed_at_ms → updated_at_ms → created_at_ms）。
// Python: _record_sort_key (persistence.py:113)
func recordSortKey(raw any) float64 {
	record, ok := raw.(map[string]any)
	if !ok {
		return 0
	}
	for _, key := range []string{"closed_at_ms", "updated_at_ms", "created_at_ms"} {
		if f, isFloat := rawFloat(record[key]); isFloat {
			return f
		}
	}
	return 0
}

// asAnyMap 将值规整为 map[string]any 副本，非 map 返回空 map。
func asAnyMap(value any) map[string]any {
	result := map[string]any{}
	if m, ok := value.(map[string]any); ok {
		for k, v := range m {
			result[k] = v
		}
	}
	return result
}

// rawFloat 仅接受数值类型（对齐 Python isinstance(x, (int, float))）。
func rawFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}
