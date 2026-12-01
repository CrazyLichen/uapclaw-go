package archive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/control/store"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// UnarchiveSession 把归档会话同步恢复回活动区。
// Python: session_archive.py _unarchive_session（:1029）
//
// 恢复是撤销操作，从不停运行时，因此同步完成、不进后台队列。
// 三种入口状态：
//  1. 有失败/放弃的归档残留 → 先关闭它再接管（否则永远无法取消归档）
//  2. 有正在跑的归档清理 → 拒绝（会与新操作抢目录）
//  3. 目录已在活动区 → 只需解围栏并恢复隐藏项目
func (s *Service) UnarchiveSession(sessionID, projectID string) (map[string]any, error) {
	release, err := s.lockWait("session", sessionID)
	if err != nil {
		return nil, err
	}
	defer release()

	active, archived, pathErr := lifecycle.SessionPaths(sessionID, "")
	if pathErr != nil {
		return nil, pathErr
	}
	previous, _ := lifecycle.State("session", sessionID)["operation"].(map[string]any)
	pending := previous != nil &&
		operationStatus(previous) != lifecycle.OperationStatusCompleted

	return s.unarchiveSession(sessionID, projectID, active, archived, previous, pending, false)
}

// ListSessions 列出归档会话（过滤 + 排序 + 分页）。
// Python: session_archive.py list_sessions
func (s *Service) ListSessions(params map[string]any) (map[string]any, error) {
	_, archivedRoot := sessionRoots()
	items, err := s.archivedEntries(archivedRoot)
	if err != nil {
		return map[string]any{
			"sessions": []map[string]any{}, "total": 0, "limit": 20,
			"offset": 0, "has_more": false,
		}, nil
	}
	return lifecycle.Page(items, params, "sessions", 200)
}

// ──────────────────────────── 结构体 ────────────────────────────

// ProjectSessionInventoryItem 项目会话清点条目。
// Python: session_archive.py ProjectSessionInventoryItem（:38-46）
type ProjectSessionInventoryItem struct {
	// SessionID 会话标识
	SessionID string
	// Metadata 会话元数据快照
	Metadata map[string]any
	// Active 是否位于活跃区（false=归档区）
	Active bool
	// LogicallyArchived 是否已逻辑归档（目录未搬走）
	LogicallyArchived bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ProjectSessionInventory 返回项目成员的稳定清点快照。
// Python: session_archive.py project_session_inventory（:1521-1573）。
// 会话目录不按项目分区，必须全量扫描；每个目录只读一次元数据，
// legacy 反查表整轮只建一次。调用方须以本清点做筛选，
// 不得在 project_sessions 之后立即重读元数据。
func (s *Service) ProjectSessionInventory(projectID string) []ProjectSessionInventoryItem {
	active, archived := sessionRoots()
	var result []ProjectSessionInventoryItem
	var projectLookup *lifecycle.ProjectLookup
	scanned := 0
	for _, root := range []string{active, archived} {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			scanned++
			sid := entry.Name()
			value := lifecycle.State("session", sid)
			if lifecycle.LogicallyDeleted(value) {
				// 已受理删除的不再重复选中。
				continue
			}
			logicallyArchived := lifecycle.LogicallyArchived(value)
			metadata, metaErr := lifecycle.RawMetadata(sid)
			if metaErr != nil {
				metadata = map[string]any{}
			}
			var resolvedProjectID string
			if _, hasProjectID := metadata["project_id"]; !hasProjectID {
				if _, hasProjectDir := metadata["project_dir"]; hasProjectDir {
					if projectLookup == nil {
						projectLookup, _ = lifecycle.BuildProjectLookup()
					}
					resolvedProjectID = lifecycle.ProjectIDFor(metadata, projectLookup)
				} else {
					resolvedProjectID = lifecycle.ProjectIDFor(metadata, nil)
				}
			} else {
				resolvedProjectID = lifecycle.ProjectIDFor(metadata, nil)
			}
			if resolvedProjectID == projectID {
				result = append(result, ProjectSessionInventoryItem{
					SessionID:         sid,
					Metadata:          metadata,
					Active:            root == active,
					LogicallyArchived: logicallyArchived,
				})
			}
		}
	}
	logger.Info(logComponent).
		Str("project_id", projectID).
		Int("scanned", scanned).
		Int("matched", len(result)).
		Bool("legacy_lookup", projectLookup != nil).
		Msg("project session inventory")
	return result
}

// ProjectSessions 列出项目成员会话 ID（清点快照的 ID 投影）。
// Python: session_archive.py project_sessions（:1575-1580）
func (s *Service) ProjectSessions(projectID string) []string {
	items := s.ProjectSessionInventory(projectID)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.SessionID)
	}
	return ids
}

// CronSessions 列出绑定某 cron 任务的会话 ID（双根扫描）。
// Python: session_archive.py cron_sessions（:1592-1613）。
// 目录名约定匹配优先：cron_* 形态的会话无需读盘即可判定。
func (s *Service) CronSessions(cronID string) []string {
	entries := s.cronSessionEntries(cronID)
	result := make([]string, 0, len(entries))
	for _, e := range entries {
		result = append(result, e.sid)
	}
	return result
}

// DeleteCronSessions 删除某 cron 任务的全部会话。
// Python: session_archive.py delete_cron_sessions（:1620-1672）。
// 同一 cron 的会话几乎总属同一项目：按项目分组、每组取一次项目锁，
// 并保持目录扫描顺序返回结果。
func (s *Service) DeleteCronSessions(ctx context.Context, cronID, channelID string) (map[string]any, error) {
	if _, err := lifecycle.ValidateID(cronID); err != nil {
		return nil, err
	}
	entries := make([]cronSessionEntry, 0)
	for _, e := range s.cronSessionEntries(cronID) {
		entries = append(entries, e)
	}
	order := make(map[string]int, len(entries))
	byProject := map[string][]cronSessionEntry{}
	var projectLookup *lifecycle.ProjectLookup
	for index, e := range entries {
		order[e.sid] = index
		var pid string
		if _, hasProjectID := e.meta["project_id"]; !hasProjectID {
			if _, hasProjectDir := e.meta["project_dir"]; hasProjectDir {
				if projectLookup == nil {
					projectLookup, _ = lifecycle.BuildProjectLookup()
				}
				pid = lifecycle.ProjectIDFor(e.meta, projectLookup)
			} else {
				pid = lifecycle.ProjectIDFor(e.meta, nil)
			}
		} else {
			pid = lifecycle.ProjectIDFor(e.meta, nil)
		}
		byProject[pid] = append(byProject[pid], e)
	}
	results := map[string]map[string]any{}
	projectIDs := make([]string, 0, len(byProject))
	for pid := range byProject {
		projectIDs = append(projectIDs, pid)
	}
	sort.Strings(projectIDs)
	for _, pid := range projectIDs {
		group := byProject[pid]
		index := 0
		release, lockErr := s.lockWait("project", pid)
		if lockErr != nil {
			var lcErr *lifecycle.LifecycleError
			if errors.As(lockErr, &lcErr) {
				for ; index < len(group); index++ {
					results[group[index].sid] = map[string]any{
						"session_id": group[index].sid, "ok": false,
						"code": lcErr.Code, "error": lcErr.Message,
					}
				}
				continue
			}
			return nil, lockErr
		}
		parent, _ := lifecycle.State("project", pid)["operation"].(map[string]any)
		if parent != nil {
			if status, _ := parent["status"].(string); status != lifecycle.OperationStatusCompleted {
				release()
				for ; index < len(group); index++ {
					results[group[index].sid] = map[string]any{
						"session_id": group[index].sid, "ok": false,
						"code": "OPERATION_IN_PROGRESS", "error": "project operation is pending",
					}
				}
				continue
			}
		}
		for index < len(group) {
			e := group[index]
			index++
			// Python: _session(sid, "delete", channel_id, pid, preloaded_meta=meta)
			result, err := s.Session(ctx, e.sid, "delete", channelID, pid,
				WithProjectID(pid), WithPreloadedMeta(e.meta))
			if err != nil {
				var lcErr *lifecycle.LifecycleError
				if errors.As(err, &lcErr) {
					results[e.sid] = map[string]any{
						"session_id": e.sid, "ok": false,
						"code": lcErr.Code, "error": lcErr.Message,
					}
					continue
				}
				release()
				return nil, err
			}
			results[e.sid] = result
		}
		release()
	}
	ordered := make([]map[string]any, 0, len(results))
	sids := make([]string, 0, len(results))
	for sid := range results {
		sids = append(sids, sid)
	}
	sort.Slice(sids, func(i, j int) bool { return order[sids[i]] < order[sids[j]] })
	for _, sid := range sids {
		ordered = append(ordered, results[sid])
	}
	succeeded := 0
	for _, item := range ordered {
		if ok, _ := item["ok"].(bool); ok {
			succeeded++
		}
	}
	return map[string]any{
		"cron_id":         cronID,
		"succeeded_count": succeeded,
		"failed_count":    len(ordered) - succeeded,
		"results":         ordered,
	}, nil
}

// ProjectBatch 项目维度批量归档/清理归档会话。
// Python: session_archive.py project_batch（:1674-1744）。
// D-16 退化（已登记）：项目存储缺失时 project 恒 nil——按 default_project
// 分支放行、hidden 恒 false（NOT_FOUND 隐藏项目分支不触发）。
func (s *Service) ProjectBatch(ctx context.Context, projectID, action, channelID string) (map[string]any, error) {
	if _, err := lifecycle.ValidateID(projectID); err != nil {
		return nil, err
	}
	if action != "archive" && action != "delete_archived" {
		return nil, &lifecycle.LifecycleError{Code: "BAD_REQUEST", Message: "unknown session batch operation"}
	}
	release, err := s.lockWait("project", projectID)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := lifecycle.Guard("", projectID); err != nil {
		return nil, err
	}
	// Python: default_project = is_default_project_id(project_id)；
	// project = None if default_project else project_store.get_project_by_id(...)。
	// D-16：project_store 缺失 → project 恒 nil、hidden 恒 false。
	defaultProject := isDefaultProjectID(projectID)
	_ = defaultProject // project 恒 nil，default 与否不影响后续分支

	inventory := s.ProjectSessionInventory(projectID)
	inventoryByID := make(map[string]ProjectSessionInventoryItem, len(inventory))
	ids := make([]string, 0)
	for _, item := range inventory {
		inventoryByID[item.SessionID] = item
		sid := item.SessionID
		meta := item.Metadata
		if action == "archive" {
			// Python: item.active and not item.logically_archived and not
			// (meta.get("cron_id") or sid.startswith(("cron_", "heartbeat_")))
			_, hasCronMeta := meta["cron_id"]
			if item.Active && !item.LogicallyArchived &&
				!hasCronMeta && !strings.HasPrefix(sid, "cron_") &&
				!strings.HasPrefix(sid, "heartbeat_") {
				ids = append(ids, sid)
			}
		} else if !item.Active || item.LogicallyArchived {
			// "清空归档"须包含已逻辑归档但目录未搬走的会话。
			ids = append(ids, sid)
		}
	}
	unique := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, sid := range ids {
		if !seen[sid] {
			seen[sid] = true
			unique = append(unique, sid)
		}
	}
	sort.Strings(unique)
	results := make([]map[string]any, 0, len(unique))
	for _, sid := range unique {
		batchAction := "delete"
		if action == "archive" {
			batchAction = "archive"
		}
		result, err := s.Session(ctx, sid, batchAction, channelID, projectID,
			WithProjectID(projectID), WithPreloadedMeta(inventoryByID[sid].Metadata))
		if err != nil {
			var lcErr *lifecycle.LifecycleError
			if errors.As(err, &lcErr) {
				item := map[string]any{
					"session_id": sid, "ok": false,
					"code": lcErr.Code, "error": lcErr.Message,
				}
				for k, v := range lcErr.Details {
					item[k] = v
				}
				results = append(results, item)
				continue
			}
			return nil, err
		}
		results = append(results, result)
	}
	succeeded := 0
	for _, item := range results {
		if ok, _ := item["ok"].(bool); ok {
			succeeded++
		}
	}
	return map[string]any{
		"project_id":      projectID,
		"succeeded_count": succeeded,
		"failed_count":    len(results) - succeeded,
		"results":         results,
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// cronSessionEntry cron 会话条目（会话 ID + 元数据，供按项目分组）。
type cronSessionEntry struct {
	sid  string
	meta map[string]any
}

// cronSessionEntries 双根扫描绑定某 cron 的会话（ID + 元数据）。
// Python: session_archive.py _cron_session_entries（:1605-1619）。
// 目录名约定匹配优先（共享实现 cron_session.py cron_session_matches_job，
// Go 侧复用 server/control/store.CronSessionMatchesJob，避免两处约定漂移）。
func (s *Service) cronSessionEntries(cronID string) []cronSessionEntry {
	active, archived := sessionRoots()
	var result []cronSessionEntry
	for _, root := range []string{active, archived} {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, dirEntry := range entries {
			if !dirEntry.IsDir() {
				continue
			}
			sid := dirEntry.Name()
			meta, metaErr := lifecycle.RawMetadata(sid)
			if metaErr != nil {
				meta = map[string]any{}
			}
			storedCronID, _ := meta["cron_id"].(string)
			if !store.CronSessionMatchesJob(sid, cronID) && storedCronID != cronID {
				continue
			}
			result = append(result, cronSessionEntry{sid: sid, meta: meta})
		}
	}
	return result
}

// isDefaultProjectID 判定是否为默认项目标识。
// Python: gateway/common/work_mode.is_default_project_id（与
// runtime/session_provisioner.go 同源；archive 包不可反向依赖 runtime，
// 故按 Python 归属在本包保留同值实现）。
func isDefaultProjectID(projectID string) bool {
	switch projectID {
	case "", "default", "none":
		return true
	}
	return false
}

// unarchiveSession 取消归档的主体（调用方已持会话锁）。
func (s *Service) unarchiveSession(
	sessionID, projectID, active, archived string,
	previous map[string]any, pending bool, pinReindexRequired bool,
) (map[string]any, error) {
	tookOverFailedArchive := false
	if pending && previous != nil && operationKind(previous) == operationKindArchive {
		if isFailedOrAbandoned(previous) {
			// 失败的清理不能让会话变成"无法取消归档"：
			// 先关闭残留操作，再接管
			if _, abandonErr := lifecycle.AbandonFailedOperation(
				"session", sessionID, operationKindArchive); abandonErr != nil {
				return nil, abandonErr
			}
			previous, _ = lifecycle.State("session", sessionID)["operation"].(map[string]any)
			pending = previous != nil &&
				operationStatus(previous) != lifecycle.OperationStatusCompleted
			tookOverFailedArchive = true
		} else if operationStatus(previous) != lifecycle.OperationStatusCompleted {
			return nil, &lifecycle.LifecycleError{
				Code: "OPERATION_IN_PROGRESS", Message: "session archive cleanup is still running"}
		}
	}

	// 目录已在活动区：可能是被放弃的归档留下的，此时项目可能还是隐藏的。
	// 取消归档是恢复动作，必须把项目也带回来，否则会话离开归档页后
	// 在工作区里依然找不到。
	if !pending && pathExists(active) {
		s.restoreHiddenProject(projectID)
		if visErr := lifecycle.SetVisibility("session", sessionID, false, nil, false); visErr != nil {
			return nil, visErr
		}
		return map[string]any{
			"session_id": sessionID,
			"ok":         true,
			"restored":   tookOverFailedArchive,
			"project_id": projectID,
		}, nil
	}

	if _, beginErr := lifecycle.Begin("session", sessionID, operationKindUnarchive, true); beginErr != nil {
		return nil, beginErr
	}
	operation, claimErr := lifecycle.ClaimOperation("session", sessionID, s.ownerID)
	if claimErr != nil {
		return nil, claimErr
	}
	if stored, ok := operation["pin_reindex_required"].(bool); ok && stored {
		pinReindexRequired = true
	}
	if _, updateErr := lifecycle.Update("session", sessionID, map[string]any{
		"project_id":           projectID,
		"pin_reindex_required": pinReindexRequired,
	}); updateErr != nil {
		return nil, updateErr
	}

	// 项目被移除时，归档区是它唯一还能被看到的内容。先把项目恢复出来，
	// 否则会话离开归档页后在工作区里也找不到。
	s.restoreHiddenProject(projectID)

	if _, updateErr := lifecycle.Update("session", sessionID, map[string]any{
		"phase":  "move_directory",
		"status": lifecycle.OperationStatusRunning,
	}); updateErr != nil {
		return nil, updateErr
	}
	if moveErr := s.MoveSessionDirectory(sessionID, archived, active, 0); moveErr != nil {
		s.recordFinalizeFailure(sessionID, operationKindUnarchive, 1, moveErr,
			stringOf(operation, "operation_id"))
		return nil, moveErr
	}

	s.mu.Lock()
	reindex := s.reindexPins
	s.mu.Unlock()
	if pinReindexRequired && reindex != nil {
		if reindexErr := reindex(); reindexErr != nil {
			logger.Warn(logComponent).Err(reindexErr).Str("session_id", sessionID).
				Msg("session unarchive could not reindex pins")
		}
	}
	// 物理搬移已成功：无论后续步骤如何，会话都必须可见
	if visErr := lifecycle.SetVisibility("session", sessionID, false, nil, false); visErr != nil {
		return nil, visErr
	}
	payload := map[string]any{
		"session_id": sessionID,
		"ok":         true,
		"restored":   tookOverFailedArchive,
		"project_id": projectID,
	}
	if completeErr := lifecycle.Complete("session", sessionID, false, false, payload); completeErr != nil {
		return nil, completeErr
	}
	return payload, nil
}

// restoreHiddenProject 取消项目隐藏。
// Python: session_archive.py _restore_hidden_project
func (s *Service) restoreHiddenProject(projectID string) {
	if strings.TrimSpace(projectID) == "" {
		return
	}
	s.mu.Lock()
	restorer := s.projectRestorer
	s.mu.Unlock()
	if restorer == nil {
		return
	}
	if err := restorer.RestoreHiddenProject(projectID); err != nil {
		logger.Warn(logComponent).Err(err).Str("project_id", projectID).
			Msg("session unarchive could not restore hidden project")
	}
}

// archivedEntries 枚举归档区会话条目。
// Python: session_archive.py _archived_entries
func (s *Service) archivedEntries(archivedRoot string) ([]map[string]any, error) {
	entries, err := filepathGlob(archivedRoot)
	if err != nil {
		return nil, err
	}
	rootResolved := resolvePath(archivedRoot)
	items := make([]map[string]any, 0, len(entries))
	for _, name := range entries {
		directory := filepath.Join(archivedRoot, name)
		// 符号链接 / junction 不得把管理根之外的内容暴露成会话条目。
		// 权限错误在此逐条隔离，不能整批失败。
		if !listableArchivedDirectory(directory, rootResolved) {
			continue
		}
		meta, readErr := lifecycle.ReadJSON(filepath.Join(directory, "metadata.json"))
		if readErr != nil {
			meta = map[string]any{}
		}
		// 只读取值：列表路径不加会话锁、不 fsync
		value := lifecycle.State("session", name)
		items = append(items, map[string]any{
			"session_id":  name,
			"title":       meta["title"],
			"name":        meta["title"],
			"archived_at": listingArchivedAt(directory, meta, value),
			"work_mode":   meta["work_mode"],
			"project_id":  lifecycle.ProjectIDFor(meta, nil),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		leftID, _ := items[i]["session_id"].(string)
		rightID, _ := items[j]["session_id"].(string)
		return leftID < rightID
	})
	return items, nil
}

// listableArchivedDirectory 归档根下的条目是否为根内普通目录。
// Python: session_archive.py _listable_archived_directory（:1317）
//
// 符号链接直接拒；junction（Windows 上 is_symlink 识别不到的 reparse point）
// 通过"解析后父目录 == 解析后的根"拒——与 session_paths 的逃逸防护同构。
// 权限错误向上抛，由调用方按条目隔离。
func listableArchivedDirectory(directory, rootResolved string) bool {
	info, err := os.Lstat(directory)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !info.IsDir() {
		return false
	}
	return filepath.Dir(resolvePath(directory)) == rootResolved
}

// listingArchivedAt 列表用的只读 archived_at 取值。
// Python: session_archive.py _listing_archived_at（:1359）
//
// 三级回退：元数据 → 操作记录 / 修复标记 → 目录 mtime。
// 请求路径不加会话资源锁、不做 fsync——那些属于搬移事务与启动回填。
func listingArchivedAt(directory string, meta, value map[string]any) float64 {
	if stamp := asFloatValue(meta["archived_at"]); stamp > 0 {
		return stamp
	}
	if operation, ok := value["operation"].(map[string]any); ok {
		if stamp := asFloatValue(operation["archived_at"]); stamp > 0 {
			return stamp
		}
	}
	if stamp := asFloatValue(value["archive_time_repair"]); stamp > 0 {
		return stamp
	}
	if info, err := os.Stat(directory); err == nil {
		return float64(info.ModTime().UnixNano()) / 1e9
	}
	return 0
}

// BackfillArchiveTimes 启动时一次性回填历史会话的 archived_at。
// Python: session_archive.py _backfill_archive_times（:1330）
//
// 列表只读解析 archived_at，因此字段出现之前归档的会话必须在这里补一次
// （加锁写入只属于这个迁移与搬移事务，绝不属于列表）。
func (s *Service) BackfillArchiveTimes() {
	_, archivedRoot := sessionRoots()
	entries, err := filepathGlob(archivedRoot)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("archived_at backfill scan failed")
		return
	}
	rootResolved := resolvePath(archivedRoot)
	for _, name := range entries {
		directory := filepath.Join(archivedRoot, name)
		if !listableArchivedDirectory(directory, rootResolved) {
			continue
		}
		meta, readErr := lifecycle.ReadJSON(filepath.Join(directory, "metadata.json"))
		if readErr != nil || len(meta) == 0 {
			continue
		}
		if stamp := asFloatValue(meta["archived_at"]); stamp > 0 {
			continue
		}
		meta["archived_at"] = s.archiveTime(name, directory, meta)
		if writeErr := lifecycle.AtomicJSON(
			filepath.Join(directory, "metadata.json"), meta); writeErr != nil {
			logger.Debug(logComponent).Err(writeErr).Str("session_id", name).
				Msg("archived_at backfill deferred")
		}
	}
}

// resolvePath 解析符号链接（失败时回退为 Clean 后的原路径）。
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// filepathGlob 列出目录下的子目录名（不存在返回空）。
// Python: session_archive.py _archived_entries 的 root.iterdir()
func filepathGlob(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}
