package metadata

import (
	"fmt"
	"math"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
)

// ──────────────────────────── 常量 ────────────────────────────

// CheckpointRecord 命名 checkpoint 索引记录——只存下标不存消息内容。
// Python: _named_checkpoints 值形态 {count, description, created_by}
// （team_agent.py:1790-1794）；镜像到 session state 时的序列化形态。
type CheckpointRecord struct {
	Count       int    `json:"count"`
	Description string `json:"description"`
	CreatedBy   string `json:"created_by"`
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// TeamsKey session state 中 teams 命名空间的顶层 key
	// Python: TEAMS_KEY = "teams"
	TeamsKey = "teams"
	// TeamDBStateKey 桶内 db_state 字段 key
	// Python: TEAM_DB_STATE_KEY = "db_state"
	TeamDBStateKey = "db_state"
	// TeamDBStatePendingCreate DB 表待创建
	// Python: TEAM_DB_STATE_PENDING_CREATE = "pending_create"
	TeamDBStatePendingCreate = "pending_create"
	// TeamDBStateCreated DB 表已创建
	// Python: TEAM_DB_STATE_CREATED = "created"
	TeamDBStateCreated = "created"
	// TeamDBStateCleaned DB 表已清理
	// Python: TEAM_DB_STATE_CLEANED = "cleaned"
	TeamDBStateCleaned = "cleaned"
	// TeamPendingResumeKey 冷恢复标记在 per-team 命名空间中的键
	// Python: TEAM_PENDING_RESUME_KEY = "pending_resume"（metadata.py L41）
	TeamPendingResumeKey = "pending_resume"
	// TeamCheckpointsKey 命名 checkpoint 索引在 per-team 命名空间中的键
	// Python: TEAM_CHECKPOINTS_KEY = "checkpoints"（metadata.py L43）
	TeamCheckpointsKey = "checkpoints"
)

// ──────────────────────────── 导出函数 ────────────────────────────
// ReadTeamsBucket 读取整个 teams 命名空间，空时返回空 map（不返回 nil）。
// 对齐 Python 返回 {} 而非 None。
// Python: read_teams_bucket(session) -> dict[str, dict[str, Any]]
func ReadTeamsBucket(sess interfaces.SessionFacade) map[string]map[string]any {
	teamsAny, _ := sess.GetState(state.StringKey(TeamsKey))
	if teamsAny == nil {
		return map[string]map[string]any{}
	}
	teamsMap, ok := teamsAny.(map[string]any)
	if !ok {
		return map[string]map[string]any{}
	}
	result := make(map[string]map[string]any, len(teamsMap))
	for k, v := range teamsMap {
		if bucket, ok := v.(map[string]any); ok {
			result[k] = bucket
		}
	}
	return result
}

// ReadTeamNamespace 读取单个 team 桶，不存在时返回 nil。
// Python: read_team_namespace(session, team_name) -> dict | None
func ReadTeamNamespace(sess interfaces.SessionFacade, teamName string) map[string]any {
	bucket := ReadTeamsBucket(sess)[teamName]
	if bucket == nil {
		return nil
	}
	return bucket
}

// ReadTeamNamesInSession 列出 session 中已持久化的 team 名。
// Python: read_team_names_in_session(session) -> list[str]
func ReadTeamNamesInSession(sess interfaces.SessionFacade) []string {
	teams := ReadTeamsBucket(sess)
	names := make([]string, 0, len(teams))
	for k := range teams {
		names = append(names, k)
	}
	return names
}

// ReadPendingResume 读取冷恢复标记；缺失/非 dict 返回不存在。
// Python: read_pending_resume (metadata.py L102-110)
func ReadPendingResume(sess interfaces.SessionFacade, teamName string) (map[string]any, bool) {
	bucket := ReadTeamNamespace(sess, teamName)
	if bucket == nil {
		return nil, false
	}
	value, ok := bucket[TeamPendingResumeKey].(map[string]any)
	if !ok {
		return nil, false
	}
	return copyMap(value), true
}

// MergePendingResume 记录冷恢复标记。
// Python: merge_pending_resume (metadata.py L113-115)
func MergePendingResume(sess interfaces.SessionFacade, teamName string, payload map[string]any) {
	MergeTeamNamespace(sess, teamName, map[string]any{TeamPendingResumeKey: copyMap(payload)})
}

// ClearPendingResume 删除冷恢复标记，返回是否真的删掉。
// Python: clear_pending_resume (metadata.py L118-125)
func ClearPendingResume(sess interfaces.SessionFacade, teamName string) bool {
	teams := ReadTeamsBucket(sess)
	bucket, ok := teams[teamName]
	if !ok {
		return false
	}
	if _, exists := bucket[TeamPendingResumeKey]; !exists {
		return false
	}
	delete(bucket, TeamPendingResumeKey)
	teams[teamName] = bucket
	sess.UpdateState(map[string]any{TeamsKey: teams})
	return true
}

// ReadTeamDBState 读取 db_state 字段值，不存在时返回空字符串。
// Python: read_team_db_state(session, team_name) -> str | None
func ReadTeamDBState(sess interfaces.SessionFacade, teamName string) string {
	bucket := ReadTeamNamespace(sess, teamName)
	if bucket == nil {
		return ""
	}
	value, ok := bucket[TeamDBStateKey]
	if !ok {
		return ""
	}
	strVal, ok := value.(string)
	if !ok {
		return ""
	}
	return strVal
}

// WriteTeamNamespace 整体覆盖某 team 桶。
// Python: write_team_namespace(session, team_name, payload) -> None
func WriteTeamNamespace(sess interfaces.SessionFacade, teamName string, payload map[string]any) {
	teams := readTeamsBucketMutable(sess)
	// Python: teams[team_name] = dict(payload) —— 浅拷贝，避免调用方后续修改影响已存储状态
	teams[teamName] = copyMap(payload)
	sess.UpdateState(map[string]any{TeamsKey: teams})
}

// MergeTeamNamespace 浅合并 partial 到某 team 桶，key 覆盖同名，不动其他。
// Python: merge_team_namespace(session, team_name, partial) -> None
func MergeTeamNamespace(sess interfaces.SessionFacade, teamName string, partial map[string]any) {
	teams := readTeamsBucketMutable(sess)
	bucketAny, ok := teams[teamName]
	var bucket map[string]any
	if !ok || bucketAny == nil {
		bucket = make(map[string]any)
	} else if bucketMap, ok := bucketAny.(map[string]any); ok {
		// 深拷贝桶，避免修改原始数据
		bucket = copyMap(bucketMap)
	} else {
		bucket = make(map[string]any)
	}
	for k, v := range partial {
		bucket[k] = v
	}
	teams[teamName] = bucket
	sess.UpdateState(map[string]any{TeamsKey: teams})
}

// MergeTeamDBState 通过 MergeTeamNamespace 写入 db_state 字段。
// Python: merge_team_db_state(session, team_name, state) -> None
func MergeTeamDBState(sess interfaces.SessionFacade, teamName string, dbState string) {
	MergeTeamNamespace(sess, teamName, map[string]any{TeamDBStateKey: dbState})
}

// RemoveTeamNamespace 删除 team 桶，返回是否实际删除。
// Python: remove_team_namespace(session, team_name) -> bool
func RemoveTeamNamespace(sess interfaces.SessionFacade, teamName string) bool {
	teams := readTeamsBucketMutable(sess)
	if _, exists := teams[teamName]; !exists {
		return false
	}
	delete(teams, teamName)
	sess.UpdateState(map[string]any{TeamsKey: teams})
	return true
}

// ReadTeamCheckpoints 读取 per-team 命名空间中的命名 checkpoint 索引。
// 桶缺失或 checkpoints 非 dict 返回不存在；逐条容错：非法条目跳过继续、
// 返回部分结果，legacy 裸 int 收敛为 {count, "", ""}。
// Python: read_team_checkpoints (metadata.py:128-157)
func ReadTeamCheckpoints(sess interfaces.SessionFacade, teamName string) (map[string]CheckpointRecord, bool) {
	bucket := ReadTeamNamespace(sess, teamName)
	if bucket == nil {
		return nil, false
	}
	raw, ok := bucket[TeamCheckpointsKey].(map[string]any)
	if !ok {
		return nil, false
	}
	out := make(map[string]CheckpointRecord, len(raw))
	for name, v := range raw {
		rec, ok := decodeCheckpointRecord(v)
		if !ok {
			continue
		}
		out[name] = rec
	}
	return out, true
}

// MergeTeamCheckpoints 记录/整表覆盖命名 checkpoint 索引。
// Python: merge_team_checkpoints (metadata.py:158-160)——
// merge_team_namespace(session, team_name, {TEAM_CHECKPOINTS_KEY: dict(mapping)})
func MergeTeamCheckpoints(sess interfaces.SessionFacade, teamName string, mapping map[string]CheckpointRecord) {
	values := make(map[string]any, len(mapping))
	for name, rec := range mapping {
		values[name] = rec
	}
	MergeTeamNamespace(sess, teamName, map[string]any{TeamCheckpointsKey: values})
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// readTeamsBucketMutable 读取 teams 命名空间的可变副本。
// 对齐 Python：read → mutate → write back 模式需要可变副本。
func readTeamsBucketMutable(sess interfaces.SessionFacade) map[string]any {
	teamsAny, _ := sess.GetState(state.StringKey(TeamsKey))
	if teamsAny == nil {
		return make(map[string]any)
	}
	teamsMap, ok := teamsAny.(map[string]any)
	if !ok {
		return make(map[string]any)
	}
	return copyMap(teamsMap)
}

// copyMap 浅拷贝 map[string]any。
func copyMap(m map[string]any) map[string]any {
	result := make(map[string]any, len(m))
	for k, v := range m {
		result[k] = v
	}
	return result
}

// decodeCheckpointRecord 把 session state 中的记录值还原为 CheckpointRecord。
// 对齐 Python metadata.py:146-155：legacy 裸 int 收敛为
// {count:int, description:"", created_by:""}；dict 必须含整数 count，
// description/created_by 经 str(value or "") 归一；其余形态返回 false 由
// 调用方跳过（部分结果继续返回）。
func decodeCheckpointRecord(v any) (CheckpointRecord, bool) {
	switch value := v.(type) {
	case CheckpointRecord:
		return value, true
	case *CheckpointRecord:
		if value == nil {
			return CheckpointRecord{}, false
		}
		return *value, true
	case map[string]any:
		rawCount, exists := value["count"]
		if !exists {
			return CheckpointRecord{}, false
		}
		count, ok := checkpointInt(rawCount)
		if !ok {
			return CheckpointRecord{}, false
		}
		return CheckpointRecord{
			Count:       count,
			Description: checkpointString(value["description"]),
			CreatedBy:   checkpointString(value["created_by"]),
		}, true
	default:
		if count, ok := checkpointInt(v); ok {
			return CheckpointRecord{Count: count}, true
		}
		return CheckpointRecord{}, false
	}
}

// checkpointInt 解析整数形态：Python isinstance(int) 的 Go 等价，兼容 session
// state JSON 往返产生的整值 float64（Go 侧数字无 JSON int 类型）。
func checkpointInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

// checkpointString 对齐 Python str(value or "")：nil/空串归空串，其余转字符串。
func checkpointString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
