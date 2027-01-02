package store

import (
	"sort"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// projectStats 项目统计口径（session_count / last_message_at / last_user_message_at）。
// 仅统计该项目的非置顶普通会话（cron_id 为空、channel=web）。
type projectStats struct {
	// SessionCount 会话数
	SessionCount int
	// LastMessageAt 最近消息时间（nil 表示无）
	LastMessageAt any
	// LastUserMessageAt 最近用户消息时间（nil 表示无）
	LastUserMessageAt any
}

// Triple Python 风格 (payload, error, code) 三元组。
type Triple struct {
	// Payload 成功载荷
	Payload map[string]any
	// Error 错误信息（空串表示成功）
	Error string
	// Code 错误码
	Code string
}

// projectInfoConfig 选项载体。
type projectInfoConfig struct {
	// defaultID 默认项目 ID（非空时按默认项目形状输出）
	defaultID string
	// stats 统计载荷
	stats map[string]any
}

// ──────────────────────────── 枚举 ────────────────────────────
// triple 内部别名。
type triple = Triple

// ProjectInfoOption ProjectInfoPayload 函数式选项（对齐 Python 关键字参数）。
type ProjectInfoOption func(*projectInfoConfig)

// ──────────────────────────── 导出函数 ────────────────────────────
// AttributeSessionProject 返回会话归属的项目 ID：已移除项目返回 ""（调用方跳过），
// 无归属回退默认项目（work_mode=code → default_code，否则 default）。
// Python: project_queries.py attribute_session_project（:40-56）。
func AttributeSessionProject(metadata map[string]any, visibleProjectIDs, removedProjectIDs map[string]bool) string {
	projectID := stringFromAny(metadata["project_id"])
	if projectID != "" {
		if visibleProjectIDs[projectID] {
			return projectID
		}
		if removedProjectIDs[projectID] {
			return ""
		}
	}
	if stringFromAny(metadata["work_mode"]) == swarmsession.WorkModeCode {
		return swarmsession.DefaultProjectIDCode
	}
	return swarmsession.DefaultProjectIDWork
}

// LoadProjectList 构造 Web 项目列表视图（含默认项目与统计，已排序）。
// Python: project_queries.py load_project_list（:415-491）。
func LoadProjectList(params map[string]any) triple {
	filterValue := strings.TrimSpace(stringFromAny(params["filter"]))
	if filterValue == "" {
		filterValue = "all"
	}
	if filterValue != "all" && filterValue != "pinned" && filterValue != "unpinned" {
		filterValue = "all"
	}
	includeHidden := boolFromAny(params["include_hidden"])
	var workMode string
	if wm, isStr := params["work_mode"].(string); isStr && trimLower(wm) != "" {
		candidate := trimLower(wm)
		if !swarmsession.IsSupportedWorkMode(candidate) {
			return triple{Error: "invalid work_mode: " + pythonsem.PyRepr(candidate), Code: "BAD_REQUEST"}
		}
		workMode = candidate
	}

	allProjects := swarmsession.ListProjects(true, true)
	var projects []swarmsession.Project
	for _, p := range allProjects {
		if workMode != "" && orDefault(p.WorkMode, swarmsession.WorkModeWeb) != workMode {
			continue
		}
		projects = append(projects, p)
	}
	// 偏差登记（spec §9）：Python 在 work_mode=design 时调用 sync_design_display_names
	// 用画布标题回填项目/会话显示名；Go 侧 design 子系统（画布图存储）尚未移植，
	// 此步保持 no-op，design 项目按其已存 name 返回。
	visibleProjectIDs, removedProjectIDs := splitProjectIDs(allProjects)
	stats := map[string]*projectStats{}

	statsFor := func(projectID string) *projectStats {
		if s, ok := stats[projectID]; ok {
			return s
		}
		s := &projectStats{}
		stats[projectID] = s
		return s
	}

	for _, session := range CollectAllSessionsMetadata() {
		if stringFromAny(session["channel_id"]) != "web" ||
			boolFromAny(session["pinned"]) || stringFromAny(session["cron_id"]) != "" {
			continue
		}
		owner := AttributeSessionProject(session, visibleProjectIDs, removedProjectIDs)
		if owner == "" {
			continue
		}
		entry := statsFor(owner)
		entry.SessionCount++
		absorbTimestamps(entry, session)
	}

	zero := &projectStats{}

	item := func(project *swarmsession.Project, defaultID string) map[string]any {
		if defaultID != "" {
			return ProjectInfoPayload(nil, WithDefaultID(defaultID), WithStats(statsValue(stats, defaultID, zero)))
		}
		st := zero
		if !project.Hidden {
			st = stats[project.ProjectID]
			if st == nil {
				st = zero
			}
		}
		return ProjectInfoPayload(project, WithStats(statsToAny(st)))
	}

	var defaultItems []map[string]any
	appendDefault := func(defaultID string) {
		defaultItems = append(defaultItems, item(nil, defaultID))
	}
	if workMode == "" || workMode == swarmsession.WorkModeWeb || workMode == swarmsession.WorkModeDesign {
		appendDefault(swarmsession.DefaultProjectIDWork)
	}
	if workMode == "" || workMode == swarmsession.WorkModeCode {
		appendDefault(swarmsession.DefaultProjectIDCode)
	}

	projectAt := func(i int) *swarmsession.Project { return &projects[i] }
	pickVisible := func(p swarmsession.Project) bool { return includeHidden || !p.Hidden }

	var result []map[string]any
	switch filterValue {
	case "pinned":
		for i := range projects {
			if projects[i].Pinned {
				result = append(result, item(projectAt(i), ""))
			}
		}
		sortByPinOrder(result)
	case "unpinned":
		for i := range projects {
			if !projects[i].Pinned && pickVisible(projects[i]) {
				result = append(result, item(projectAt(i), ""))
			}
		}
		sortByUserSortDesc(result)
		result = append(result, defaultItems...)
	default:
		var pinned, unpinned []map[string]any
		for i := range projects {
			if projects[i].Pinned && pickVisible(projects[i]) {
				pinned = append(pinned, item(projectAt(i), ""))
			}
		}
		for i := range projects {
			if !projects[i].Pinned && pickVisible(projects[i]) {
				unpinned = append(unpinned, item(projectAt(i), ""))
			}
		}
		sortByPinOrder(pinned)
		sortByUserSortDesc(unpinned)
		result = append(append(pinned, unpinned...), defaultItems...)
	}
	return triple{Payload: map[string]any{"projects": result}}
}

// LoadProjectInfo 项目详情（含统计）。
// Python: project_queries.py load_project_info（:164-200）。
func LoadProjectInfo(params map[string]any) triple {
	projectID := strings.TrimSpace(stringFromAny(params["project_id"]))
	if projectID == "" {
		return triple{Error: "project_id is required", Code: "BAD_REQUEST"}
	}
	allProjects := swarmsession.ListProjects(true, true)
	visibleProjectIDs, removedProjectIDs := splitProjectIDs(allProjects)
	stats := &projectStats{}
	for _, session := range CollectAllSessionsMetadata() {
		if stringFromAny(session["channel_id"]) != "web" ||
			boolFromAny(session["pinned"]) || stringFromAny(session["cron_id"]) != "" {
			continue
		}
		if AttributeSessionProject(session, visibleProjectIDs, removedProjectIDs) != projectID {
			continue
		}
		stats.SessionCount++
		absorbTimestamps(stats, session)
	}
	if swarmsession.IsDefaultProjectID(projectID) {
		info := ProjectInfoPayload(nil, WithDefaultID(projectID), WithStats(statsToAny(stats)))
		return triple{Payload: mergeProjectTopLevel(info)}
	}
	includeHidden := boolFromAny(params["include_hidden"])
	project := swarmsession.GetProjectByID(projectID, true)
	if project == nil || (project.Hidden && !includeHidden) {
		return triple{Error: "project not found", Code: "NOT_FOUND"}
	}
	info := ProjectInfoPayload(project, WithStats(statsToAny(stats)))
	return triple{Payload: mergeProjectTopLevel(info)}
}

// LoadPinnedSessions 置顶会话列表（Web 投影）。
// Python: project_queries.py load_pinned_sessions（:202-225）。
func LoadPinnedSessions() triple {
	allProjects := swarmsession.ListProjects(true, true)
	_, removedProjectIDs := splitProjectIDs(allProjects)
	var pinned []map[string]any
	for _, session := range CollectAllSessionsMetadata() {
		channelID := stringFromAny(session["channel_id"])
		if !boolFromAny(session["pinned"]) {
			continue
		}
		if channelID != "web" && (channelID != "__cron__" || stringFromAny(session["cron_id"]) == "") {
			continue
		}
		if removedProjectIDs[stringFromAny(session["project_id"])] {
			continue
		}
		pinned = append(pinned, session)
	}
	sort.SliceStable(pinned, func(i, j int) bool {
		return intFromAny(pinned[i]["pin_order"]) < intFromAny(pinned[j]["pin_order"])
	})
	out := make([]any, 0, len(pinned))
	for _, session := range pinned {
		out = append(out, ToSessionInfo(session))
	}
	return triple{Payload: map[string]any{"sessions": out}}
}

// LoadProjectSessions 项目下的非置顶普通会话列表。
// Python: project_queries.py load_project_sessions（:293-325）。
func LoadProjectSessions(params map[string]any, _userID string) triple {
	projectID := strings.TrimSpace(stringFromAny(params["project_id"]))
	if projectID == "" {
		return triple{Error: "project_id is required", Code: "BAD_REQUEST"}
	}
	limit, offset := parsePage(params)
	allProjects := swarmsession.ListProjects(true, true)
	visibleProjectIDs, removedProjectIDs := splitProjectIDs(allProjects)
	if !swarmsession.IsDefaultProjectID(projectID) {
		project := swarmsession.GetProjectByID(projectID, true)
		if project == nil || project.Hidden {
			return triple{Error: "project not found", Code: "NOT_FOUND"}
		}
	}
	var matched []map[string]any
	for _, session := range CollectAllSessionsMetadata() {
		if boolFromAny(session["pinned"]) || stringFromAny(session["cron_id"]) != "" ||
			stringFromAny(session["channel_id"]) != "web" {
			continue
		}
		if AttributeSessionProject(session, visibleProjectIDs, removedProjectIDs) != projectID {
			continue
		}
		if !sessionMatchesRequestedWorkMode(session, params["work_mode"]) {
			continue
		}
		matched = append(matched, session)
	}
	sortByLastUserMessageDesc(matched)
	total := len(matched)
	page := pageSlice(matched, offset, limit)
	out := make([]any, 0, len(page))
	for _, session := range page {
		out = append(out, ToSessionInfo(session))
	}
	return triple{Payload: map[string]any{"sessions": out, "total": total}}
}

// LoadProjectCronSessions 项目 cron 执行会话列表。
// Python: project_queries.py load_project_cron_sessions（:327-413），
// 含存量 team 会话按目录名回填 cron_id/project_id 的自愈路径。
func LoadProjectCronSessions(params map[string]any, _userID string) triple {
	projectID := strings.TrimSpace(stringFromAny(params["project_id"]))
	if projectID == "" {
		return triple{Error: "project_id is required", Code: "BAD_REQUEST"}
	}
	cronID := strings.TrimSpace(stringFromAny(params["cron_id"]))
	limit, offset := parsePage(params)
	allProjects := swarmsession.ListProjects(true, true)
	visibleProjectIDs, removedProjectIDs := splitProjectIDs(allProjects)
	if !swarmsession.IsDefaultProjectID(projectID) {
		project := swarmsession.GetProjectByID(projectID, true)
		if project == nil || project.Hidden {
			return triple{Error: "project not found", Code: "NOT_FOUND"}
		}
	}
	var matched []map[string]any
	for _, session := range CollectAllSessionsMetadata() {
		if boolFromAny(session["pinned"]) {
			continue
		}
		storedCronID := stringFromAny(session["cron_id"])
		sessionID := stringFromAny(session["session_id"])
		// 兜底：目录名符合 cron_*_{job_id} 约定但元数据缺 cron_id 的存量 team
		// 执行会话。命中即回写 cron_id 自愈（sync 首次锁定语义只写空值），
		// project_id 必须随 cron_id 一并回写，否则第二次查询起会话两头都看不到。
		nameMatched := cronID != "" && storedCronID == "" && CronSessionMatchesJob(sessionID, cronID)
		if nameMatched {
			// 已有项目归属必须继续参与过滤；只有未绑定项目才迁移。
			if trimLower(stringFromAny(session["project_id"])) != "" && !cronSessionProjectMatches(
				session, projectID, visibleProjectIDs, removedProjectIDs, cronID) {
				continue
			}
			SyncSessionRequestMetadataBackfill(sessionID, cronID, projectID)
			session = cloneMap(session)
			session["cron_id"] = cronID
		} else if storedCronID == "" {
			continue
		}
		if cronID != "" && stringFromAny(session["cron_id"]) != cronID {
			continue
		}
		if !nameMatched && !cronSessionProjectMatches(session, projectID, visibleProjectIDs, removedProjectIDs, cronID) {
			continue
		}
		matched = append(matched, session)
	}
	sortByLastUserMessageDesc(matched)
	total := len(matched)
	page := pageSlice(matched, offset, limit)
	out := make([]any, 0, len(page))
	for _, session := range page {
		out = append(out, ToSessionInfo(session))
	}
	return triple{Payload: map[string]any{"sessions": out, "total": total}}
}

// ResolveCronBindingControl 控制面 cron 项目绑定解析。
// Python: project_queries.py resolve_cron_binding（:227-243）。
func ResolveCronBindingControl(params map[string]any, channelID string) triple {
	workMode, errCode := swarmsession.ResolveRequestWorkMode(params, orDefault(channelID, "web"))
	if errCode != "" {
		return triple{Error: "invalid work_mode: " + pythonsem.PyRepr(params["work_mode"]), Code: "BAD_REQUEST"}
	}
	binding := swarmsession.ResolveCronProjectBinding(params["project_id"], params["project_dir"], workMode)
	if binding.Error != "" {
		code := orDefault(binding.Code, "BAD_REQUEST")
		return triple{Error: binding.Error, Code: code}
	}
	return triple{Payload: map[string]any{"project_id": binding.ProjectID, "work_mode": binding.WorkMode}}
}

// ProjectInfoPayload 项目 info 序列化（对齐 Web 契约）。
// Python: project_queries.py project_info_payload（:88-155）。
func ProjectInfoPayload(project *swarmsession.Project, opts ...ProjectInfoOption) map[string]any {
	cfg := projectInfoConfig{}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.stats == nil {
		cfg.stats = map[string]any{
			"session_count": 0, "last_message_at": nil, "last_user_message_at": nil,
		}
	}
	gitDefaults := map[string]any{
		"enabled": false, "repo_root": "", "initialized_by_jiuwenswarm": false,
		"detected_at": float64(0), "status": "disabled", "branch": "",
		"error": "", "error_code": "", "hint": "", "is_dirty": false,
	}
	var rawGit map[string]any
	if project != nil {
		if len(project.Git) > 0 {
			rawGit = project.Git
		}
	}
	git := gitDefaults
	if rawGit != nil {
		git = map[string]any{}
		for k, v := range gitDefaults {
			git[k] = v
		}
		for k, v := range rawGit {
			git[k] = v
		}
	}
	if cfg.defaultID != "" {
		wm := swarmsession.WorkModeWeb
		if cfg.defaultID == swarmsession.DefaultProjectIDCode {
			wm = swarmsession.WorkModeCode
		}
		return map[string]any{
			"project_id": cfg.defaultID, "name": "默认项目", "project_dir": "",
			"pinned": false, "pin_order": 0, "is_default": true, "hidden": false,
			"lifecycle_operation": nil, "execution_blocked": false, "stop_pending": false,
			"work_mode": wm, "git": git,
			"session_count":        cfg.stats["session_count"],
			"last_message_at":      cfg.stats["last_message_at"],
			"last_user_message_at": cfg.stats["last_user_message_at"],
			"created_at":           float64(0), "updated_at": float64(0),
		}
	}
	projection, _ := LifecycleProjectionForProject(project.ProjectID)
	workMode := orDefault(project.WorkMode, swarmsession.WorkModeWeb)
	return map[string]any{
		"project_id": project.ProjectID, "name": project.Name,
		"project_dir": project.ProjectDir, "pinned": project.Pinned,
		"pin_order": project.PinOrder, "is_default": false, "hidden": project.Hidden,
		"lifecycle_operation": projection["lifecycle_operation"],
		"execution_blocked":   projection["execution_blocked"],
		"stop_pending":        projection["stop_pending"],
		"work_mode":           workMode, "git": git,
		"session_count":        cfg.stats["session_count"],
		"last_message_at":      cfg.stats["last_message_at"],
		"last_user_message_at": cfg.stats["last_user_message_at"],
		"created_at":           project.CreatedAt, "updated_at": project.UpdatedAt,
	}
}

// WithDefaultID 指定默认项目 ID。
func WithDefaultID(id string) ProjectInfoOption {
	return func(c *projectInfoConfig) { c.defaultID = id }
}

// WithStats 指定统计载荷。
func WithStats(stats map[string]any) ProjectInfoOption {
	return func(c *projectInfoConfig) { c.stats = stats }
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// splitProjectIds拆分 (visible, removed) 项目 ID 集合。
// Python: project_queries.py split_project_ids（:157-162）。
func splitProjectIDs(projects []swarmsession.Project) (map[string]bool, map[string]bool) {
	visible := map[string]bool{}
	removed := map[string]bool{}
	for _, p := range projects {
		if p.Hidden {
			removed[p.ProjectID] = true
		} else {
			visible[p.ProjectID] = true
		}
	}
	return visible, removed
}

// cronSessionProjectMatches cron 会话与所查项目匹配判定。
// Python: project_queries.py cron_session_project_matches（:60-86）：
// 两个虚拟默认项目在带 cron_id 时视为同一桶。
func cronSessionProjectMatches(session map[string]any, projectID string,
	visibleProjectIDs, removedProjectIDs map[string]bool, cronID string) bool {
	actual := AttributeSessionProject(session, visibleProjectIDs, removedProjectIDs)
	if actual == projectID {
		return true
	}
	return cronID != "" && swarmsession.IsDefaultProjectID(projectID) &&
		(actual == swarmsession.DefaultProjectIDWork || actual == swarmsession.DefaultProjectIDCode)
}

// parsePage 宽松分页解析（Python _parse_page :245-267）。
// 支持 int（排除 bool）、整数值 float64、去空白后全 ASCII 数字的字符串。
func parsePage(params map[string]any) (int, int) {
	limit := 0
	hasLimit := false
	switch v := params["limit"].(type) {
	case float64:
		if v == float64(int(v)) {
			limit, hasLimit = int(v), true
		}
	case int:
		limit, hasLimit = v, true
	case string:
		candidate := strings.TrimSpace(v)
		if isASCIIDigits(candidate) {
			if n, err := strconv.Atoi(candidate); err == nil {
				limit, hasLimit = n, true
			}
		}
	}
	offset := 0
	switch v := params["offset"].(type) {
	case float64:
		if v == float64(int(v)) {
			offset = int(v)
		}
	case int:
		offset = v
	case string:
		candidate := strings.TrimSpace(v)
		if isASCIIDigits(candidate) {
			if n, err := strconv.Atoi(candidate); err == nil {
				offset = n
			}
		}
	}
	if hasLimit && limit < 1 {
		limit = 1
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// lastUserMessageTs 最近用户消息排序键（无可用时间戳排最后）。
// Python: project_queries.py _last_user_message_ts（:269-276）。
func lastUserMessageTs(session map[string]any) float64 {
	if v, ok := numericAny(session["last_user_message_at"]); ok {
		return v
	}
	return 0
}

// sessionMatchesRequestedWorkMode 会话是否落在调用方 work_mode 内。
// Python: project_queries.py _session_matches_requested_work_mode（:278-291）：
// 默认项目共享，不过滤会混入 design 画布与 work 会话。
func sessionMatchesRequestedWorkMode(session map[string]any, rawWorkMode any) bool {
	raw, ok := rawWorkMode.(string)
	if !ok || trimLower(raw) == "" {
		return true
	}
	requested := trimLower(raw)
	if !swarmsession.IsSupportedWorkMode(requested) {
		return true
	}
	actual := trimLower(orDefault(stringFromAny(session["work_mode"]), swarmsession.WorkModeWeb))
	return actual == requested
}

// absorbTimestamps 吸收会话的 last_message_at / last_user_message_at 最大值。
func absorbTimestamps(stats *projectStats, session map[string]any) {
	for key, target := range map[string]*any{
		"last_message_at":      &stats.LastMessageAt,
		"last_user_message_at": &stats.LastUserMessageAt,
	} {
		if v, ok := numericAny(session[key]); ok {
			if cur, curOK := numericAny(*target); !curOK || v > cur {
				*target = v
			}
		}
	}
}

// statsValue 取项目统计（无则 zero），转 any 载荷。
func statsValue(stats map[string]*projectStats, projectID string, zero *projectStats) map[string]any {
	s := zero
	if v, ok := stats[projectID]; ok {
		s = v
	}
	return statsToAny(s)
}

// statsToAny 统计结构 → 载荷。
func statsToAny(s *projectStats) map[string]any {
	return map[string]any{
		"session_count": s.SessionCount, "last_message_at": s.LastMessageAt,
		"last_user_message_at": s.LastUserMessageAt,
	}
}

// mergeProjectTopLevel {project: info, **info}（对齐 Python {"project": info, **info}）。
func mergeProjectTopLevel(info map[string]any) map[string]any {
	out := map[string]any{"project": info}
	for k, v := range info {
		out[k] = v
	}
	return out
}

// sortByPinOrder 按 pin_order 升序。
func sortByPinOrder(items []map[string]any) {
	sort.SliceStable(items, func(i, j int) bool {
		return intFromAny(items[i]["pin_order"]) < intFromAny(items[j]["pin_order"])
	})
}

// sortByUserSortDesc 按 last_user_message_at 降序。
func sortByUserSortDesc(items []map[string]any) {
	sort.SliceStable(items, func(i, j int) bool {
		return lastUserMessageTs(items[i]) > lastUserMessageTs(items[j])
	})
}

// sortByLastUserMessageDesc 会话列表按 last_user_message_at 降序（reverse=True）。
func sortByLastUserMessageDesc(items []map[string]any) {
	sort.SliceStable(items, func(i, j int) bool {
		return lastUserMessageTs(items[i]) > lastUserMessageTs(items[j])
	})
}

// pageSlice 分页切片（limit<=0 表示不截断，对齐 Python page 语义）。
func pageSlice(items []map[string]any, offset, limit int) []map[string]any {
	if offset > len(items) {
		offset = len(items)
	}
	end := len(items)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return items[offset:end]
}

// cloneMap 浅拷贝会话元数据。
func cloneMap(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// isASCIIDigits 判断去空白后的字符串是否为非空 ASCII 数字串。
// Python: str.strip().isdigit() 的常用 ASCII 面（分页参数场景）。
func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
