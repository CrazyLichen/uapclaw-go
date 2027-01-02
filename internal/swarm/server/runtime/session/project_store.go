package session

import (
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Project 项目实体（对应 projects.json 中单个项目记录）。
// Python: jiuwenswarm/server/runtime/session/project_store.py Project（:128-168）。
type Project struct {
	// ProjectID 项目唯一标识
	ProjectID string
	// Name 项目名称
	Name string
	// ProjectDir 项目目录
	ProjectDir string
	// Pinned 是否置顶
	Pinned bool
	// PinOrder 置顶顺序
	PinOrder int
	// Hidden 是否软删除（隐藏）
	Hidden bool
	// CreatedAt 创建时间戳
	CreatedAt float64
	// UpdatedAt 更新时间戳
	UpdatedAt float64
	// WorkMode 工作模式："code" 或 "work"；旧数据兜底为 "work"
	WorkMode string
	// Git Git 状态快照（由 ProjectGitService 写入，本模块不维护内容）
	Git map[string]any
}

// CronProjectBinding cron 任务的项目归属解析结果。
// Python: project_store.py CronProjectBinding（:170-181）。
type CronProjectBinding struct {
	// ProjectID 归属项目标识
	ProjectID string
	// WorkMode 生效工作模式
	WorkMode string
	// Error 错误信息（空串表示成功）
	Error string
	// Code 错误码
	Code string
	// Hidden 命中的项目是否隐藏
	Hidden bool
}

// ProjectValidationError 项目名称/目录校验错误（Python ValueError 等价）。
type ProjectValidationError struct {
	// Message 错误文案
	Message string
}

// ProjectDirConflict project_dir 与已有可见项目重复（Python ProjectDirConflict）。
type ProjectDirConflict struct {
	// ProjectDir 冲突目录
	ProjectDir string
}

// ProjectNameConflict name 与已有项目重复（Python ProjectNameConflict）。
type ProjectNameConflict struct {
	// Name 冲突名称
	Name string
}

// projectsEnvelope projects.json 文件外层结构。
type projectsEnvelope struct {
	// Version 文件版本
	Version int `json:"version"`
	// Projects 项目记录列表
	Projects []map[string]any `json:"projects"`
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// projectStoreVersion projects.json 版本号
	projectStoreVersion = 1
	// projectIDPrefix 项目 ID 前缀
	projectIDPrefix = "proj_"
	// projectIDHexLen 项目 ID 十六进制字符数
	projectIDHexLen = 8
	// projectFileLockSuffix 锁文件后缀
	projectFileLockSuffix = ".lock"
	// projectFileLockTimeout 文件锁获取超时
	projectFileLockTimeout = 10 * time.Second
	// projectDirNameMaxLen 目录名默认最大长度
	projectDirNameMaxLen = 80
	// projectNameMaxLen 校验允许的最大名称长度
	projectNameMaxLen = 200
)

// ──────────────────────────── 全局变量 ────────────────────────────

// projectsCache 项目注册表进程内缓存（对齐 _CACHE；cache_bust 强制读盘）。
var projectsCache []map[string]any

// projectsCacheMu 进程内缓存互斥锁（对齐 _CACHE_LOCK）。
var projectsCacheMu sync.Mutex

// agentRootOverride Agent 根目录测试注入点（对齐 Python 测试对
// get_agent_root_dir 的 monkeypatch；生产恒走 workspace.AgentRootDir）。
var agentRootOverride string

// projectDirIllegalChars 文件系统非法字符集合（Windows 禁止 + 跨平台一致拒绝）。
var projectDirIllegalChars = map[rune]bool{
	'<': true, '>': true, ':': true, '"': true, '/': true,
	'\\': true, '|': true, '?': true, '*': true,
}

// projectDirReservedNames Windows 保留设备名集合。
var projectDirReservedNames = buildReservedDirNames()

// ──────────────────────────── 导出函数 ────────────────────────────

// SetAgentRootOverride 设置 Agent 根目录测试注入点（传空串恢复默认）。
func SetAgentRootOverride(root string) {
	agentRootOverride = root
}

// InvalidateProjectCache 清空进程内缓存（测试/特殊场景使用；写操作会自动刷新缓存）。
// Python: project_store.py invalidate_cache（:1143-1147）。
func InvalidateProjectCache() {
	projectsCacheMu.Lock()
	projectsCache = nil
	projectsCacheMu.Unlock()
}

// ProjectFromDict dict → Project（对齐 Project.from_dict :150-168）。
func ProjectFromDict(d map[string]any) Project {
	gitRaw, _ := d["git"].(map[string]any)
	git := map[string]any{}
	for k, v := range gitRaw {
		git[k] = v
	}
	return Project{
		ProjectID:  pyStr(d["project_id"]),
		Name:       pyStr(d["name"]),
		ProjectDir: pyStr(d["project_dir"]),
		Pinned:     pyBool(d["pinned"]),
		PinOrder:   pyInt(d["pin_order"]),
		Hidden:     pyBool(d["hidden"]),
		CreatedAt:  pyFloat(d["created_at"]),
		UpdatedAt:  pyFloat(d["updated_at"]),
		WorkMode:   InferLegacyProjectWorkMode(d),
		Git:        git,
	}
}

// ToDict Project → dict（对齐 Project.to_dict asdict）。
func (p Project) ToDict() map[string]any {
	git := p.Git
	if git == nil {
		git = map[string]any{}
	}
	return map[string]any{
		"project_id":  p.ProjectID,
		"name":        p.Name,
		"project_dir": p.ProjectDir,
		"pinned":      p.Pinned,
		"pin_order":   p.PinOrder,
		"hidden":      p.Hidden,
		"created_at":  p.CreatedAt,
		"updated_at":  p.UpdatedAt,
		"work_mode":   p.WorkMode,
		"git":         git,
	}
}

// ListProjects 列出项目。includeHidden=false（默认）时排除已软删除项目。
// Python: project_store.py list_projects（:482-492）。
func ListProjects(includeHidden bool, cacheBust bool) []Project {
	var result []Project
	for _, p := range loadProjectsCache(cacheBust) {
		if !includeHidden {
			if hidden, _ := p["hidden"].(bool); hidden {
				continue
			}
		}
		result = append(result, ProjectFromDict(p))
	}
	return result
}

// GetProjectByID 按 project_id 查找项目（默认项目不入库，不会命中）。
// Python: project_store.py get_project_by_id（:307-315）。
func GetProjectByID(projectID string, cacheBust bool) *Project {
	for _, p := range loadProjectsCache(cacheBust) {
		if id, _ := p["project_id"].(string); id == projectID {
			proj := ProjectFromDict(p)
			return &proj
		}
	}
	return nil
}

// GetProjectByDir 按 project_dir 查找项目（全局路径匹配，不区分 work_mode）。
// Python: project_store.py get_project_by_dir（:317-331）。
func GetProjectByDir(projectDir string, cacheBust bool) *Project {
	for _, p := range loadProjectsCache(cacheBust) {
		if dir, _ := p["project_dir"].(string); dir == projectDir {
			proj := ProjectFromDict(p)
			return &proj
		}
	}
	return nil
}

// NormalizePathForMatch 路径规范化匹配（大小写不敏感 + 统一分隔符 + Clean）。
// Python: project_store.py _normalize_path_for_match（:334-340）。
func NormalizePathForMatch(path string) string {
	// 先统一分隔符再 Clean：Linux 的 filepath.Clean 不把反斜杠当分隔符
	normalized := strings.ReplaceAll(path, "\\", "/")
	normalized = filepath.Clean(normalized)
	return asciiLower(normalized)
}

// GetProjectByDirAndMode 按 (work_mode, normalized project_dir) 查找项目。
// Python: project_store.py get_project_by_dir_and_mode（:360-392）。
func GetProjectByDirAndMode(projectDir string, workMode string, cacheBust bool) *Project {
	mode := NormalizeWorkMode(workMode, DefaultWebWorkMode)
	if projectDir == "" {
		return nil
	}
	norm := NormalizePathForMatch(projectDir)
	for _, p := range loadProjectsCache(cacheBust) {
		pdir, _ := p["project_dir"].(string)
		if pdir == "" {
			continue
		}
		if normalizeProjectWorkMode(p) == mode && NormalizePathForMatch(pdir) == norm {
			proj := ProjectFromDict(p)
			return &proj
		}
	}
	return nil
}

// GetProjectByNameAndMode 按 (work_mode, name) 查找项目。
// Python: project_store.py get_project_by_name_and_mode（:395-418）。
func GetProjectByNameAndMode(name string, workMode string, cacheBust bool) *Project {
	mode := NormalizeWorkMode(workMode, DefaultWebWorkMode)
	for _, p := range loadProjectsCache(cacheBust) {
		pname, _ := p["name"].(string)
		if pname == name && normalizeProjectWorkMode(p) == mode {
			proj := ProjectFromDict(p)
			return &proj
		}
	}
	return nil
}

// ResolveSessionProjectBinding 校验并解析 session.create 的 project_id / project_dir 绑定关系。
// Python: project_store.py resolve_session_project_binding（:421-479）。
// 返回 (resolvedProjectID, resolvedProjectDir, errorMessage, code)。
func ResolveSessionProjectBinding(projectID string, projectDir string) (string, string, string, string) {
	// project_dir 非空时必须为绝对路径
	if projectDir != "" && !filepath.IsAbs(projectDir) {
		return "", "", "project_dir must be an absolute path", "BAD_REQUEST"
	}
	hasRealProjectID := projectID != "" && !IsDefaultProjectID(projectID)
	// 规则3: 仅传 project_dir 而无有效 project_id → 拒绝
	if projectDir != "" && !hasRealProjectID {
		return "", "", "project_dir requires a matching project_id", "BAD_REQUEST"
	}
	// 无有效 project_id → 默认项目（此处 project_dir 必为空）
	if !hasRealProjectID {
		return projectID, "", "", ""
	}
	proj := GetProjectByID(projectID, true)
	if proj == nil || proj.Hidden {
		return "", "", "project not found", "NOT_FOUND"
	}
	expectedDir := proj.ProjectDir
	if projectDir == "" {
		return projectID, expectedDir, "", ""
	}
	same := false
	if expectedDir != "" {
		same = NormalizePathForMatch(projectDir) == NormalizePathForMatch(expectedDir)
	}
	if !same {
		return "", "", "project_dir does not match the project's bound path", "BAD_REQUEST"
	}
	return projectID, expectedDir, "", ""
}

// ResolveCronProjectID cron 侧 (work_mode, project_dir) → project_id 解析。
// Python: project_store.py resolve_cron_project_id（:494-532）。
func ResolveCronProjectID(projectDir string, workMode string) (string, error) {
	mode := NormalizeWorkMode(workMode, DefaultWebWorkMode)
	projectDir = strings.TrimSpace(projectDir)
	if projectDir == "" {
		return "", nil
	}
	if !filepath.IsAbs(projectDir) {
		return "", &ProjectValidationError{Message: "project_dir must be an absolute path"}
	}
	norm := NormalizePathForMatch(projectDir)
	for _, p := range ListProjects(true, true) {
		pdir := p.ProjectDir
		if pdir == "" {
			continue
		}
		if p.WorkMode == mode && NormalizePathForMatch(pdir) == norm && !p.Hidden {
			return p.ProjectID, nil
		}
	}
	return "", nil
}

// ResolveCronProjectBinding 解析 cron 任务的项目归属。
// Python: project_store.py resolve_cron_project_binding（:535-630）。
func ResolveCronProjectBinding(projectID, projectDir, workMode any) CronProjectBinding {
	inputMode := strings.TrimSpace(pyStr(workMode))
	if inputMode == "" {
		inputMode = DefaultWebWorkMode
	}
	matchMode := NormalizeWorkMode(workMode, DefaultWebWorkMode)
	if !executionWorkModes[inputMode] {
		return CronProjectBinding{ProjectID: "", WorkMode: inputMode,
			Error: fmt.Sprintf("cron is not supported for work_mode: '%s'", inputMode), Code: "BAD_REQUEST"}
	}
	rawProjectID := strings.TrimSpace(pyStr(projectID))
	if rawProjectID == DefaultProjectIDWork || rawProjectID == DefaultProjectIDCode {
		wm := DefaultWebWorkMode
		if rawProjectID == DefaultProjectIDCode {
			wm = DefaultTuiWorkMode
		}
		return CronProjectBinding{ProjectID: rawProjectID, WorkMode: wm}
	}
	if rawProjectID != "" {
		proj := GetProjectByID(rawProjectID, true)
		if proj == nil {
			return CronProjectBinding{WorkMode: inputMode,
				Error: fmt.Sprintf("project not found: '%s'", rawProjectID), Code: "NOT_FOUND"}
		}
		if proj.Hidden {
			return CronProjectBinding{WorkMode: inputMode, Hidden: true,
				Error: fmt.Sprintf("project is hidden: '%s'", rawProjectID), Code: "NOT_FOUND"}
		}
		if !executionWorkModes[proj.WorkMode] {
			return CronProjectBinding{WorkMode: proj.WorkMode,
				Error: fmt.Sprintf("cron is not supported for work_mode: '%s'", proj.WorkMode), Code: "BAD_REQUEST"}
		}
		wm := proj.WorkMode
		if wm == "" {
			wm = DefaultWebWorkMode
		}
		return CronProjectBinding{ProjectID: rawProjectID, WorkMode: wm}
	}
	projectDirVal := strings.TrimSpace(pyStr(projectDir))
	resolvedProjectID, err := ResolveCronProjectID(projectDirVal, matchMode)
	if err != nil {
		return CronProjectBinding{WorkMode: inputMode, Error: err.Error(), Code: "BAD_REQUEST"}
	}
	if IsDefaultProjectID(resolvedProjectID) {
		resolvedProjectID = ResolveDefaultProjectID(inputMode)
		wm := DefaultWebWorkMode
		if resolvedProjectID == DefaultProjectIDCode {
			wm = DefaultTuiWorkMode
		}
		return CronProjectBinding{ProjectID: resolvedProjectID, WorkMode: wm}
	}
	resolvedWorkMode := inputMode
	if proj := GetProjectByID(resolvedProjectID, true); proj != nil {
		resolvedWorkMode = proj.WorkMode
		if resolvedWorkMode == "" {
			resolvedWorkMode = DefaultWebWorkMode
		}
		if !executionWorkModes[resolvedWorkMode] {
			return CronProjectBinding{WorkMode: resolvedWorkMode,
				Error: fmt.Sprintf("cron is not supported for work_mode: '%s'", resolvedWorkMode), Code: "BAD_REQUEST"}
		}
	}
	return CronProjectBinding{ProjectID: resolvedProjectID, WorkMode: resolvedWorkMode}
}

// ResolveCronProjectWorkMode 仅按 cron job 的 project_id 解析 work_mode。
// Python: project_store.py resolve_cron_project_work_mode（:633-638）。
func ResolveCronProjectWorkMode(projectID any, workMode string) CronProjectBinding {
	return ResolveCronProjectBinding(projectID, "", workMode)
}

// ResolveCronJobPatch 重解析 cron job patch 中的 work_mode / project_id / project_dir。
// Python: project_store.py resolve_cron_job_patch（:641-728）。
func ResolveCronJobPatch(patch map[string]any, existingWorkMode string,
	resolveWorkModeFn func(map[string]any, string) (string, string), channelID string) (map[string]any, error) {
	if resolveWorkModeFn == nil {
		resolveWorkModeFn = ResolveRequestWorkMode
	}
	// 剥离直接 patch 的 work_mode（设计明确拒绝独立字段）
	explicitWorkMode, hasExplicit := patch["work_mode"]
	delete(patch, "work_mode")
	explicitStr := pyStr(explicitWorkMode)
	if hasExplicit && strings.TrimSpace(explicitStr) != "" {
		wmVal, wmErr := resolveWorkModeFn(map[string]any{"work_mode": explicitWorkMode},
			orDefaultStr(channelID, "web"))
		if wmErr != "" {
			return nil, &ProjectValidationError{Message: fmt.Sprintf("invalid work_mode: '%s'", explicitStr)}
		}
		if _, hasDir := patch["project_dir"]; !hasDir {
			if _, hasID := patch["project_id"]; !hasID {
				return nil, &ProjectValidationError{
					Message: "work_mode cannot be patched alone; provide project_dir or project_id together"}
			}
		}
		effectiveWorkMode := wmVal
		return resolveCronJobPatchBinding(patch, effectiveWorkMode)
	}
	effectiveWorkMode := existingWorkMode
	if effectiveWorkMode == "" {
		effectiveWorkMode = DefaultWebWorkMode
	}
	return resolveCronJobPatchBinding(patch, effectiveWorkMode)
}

// GetProjectDirByID 根据 project_id 反查 project_dir。
// Python: project_store.py get_project_dir_by_id（:731-743）。
func GetProjectDirByID(projectID string) string {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return ""
	}
	for _, p := range ListProjects(true, true) {
		if p.ProjectID == pid {
			return p.ProjectDir
		}
	}
	return ""
}

// SanitizeProjectDirName 把任意名称清洗为安全的目录名（对齐 sanitize_project_dir_name :778-804）。
func SanitizeProjectDirName(name string, maxLen ...int) string {
	limit := projectDirNameMaxLen
	if len(maxLen) > 0 {
		limit = maxLen[0]
	}
	s := pyStr(name)
	foundLine := false
	for _, line := range splitLinesAny(s) {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			s = trimmed
			foundLine = true
			break
		}
	}
	if !foundLine {
		s = strings.TrimSpace(s)
	}
	// 控制字符替换为空格
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteRune(' ')
		} else {
			b.WriteRune(r)
		}
	}
	s = b.String()
	for ch := range projectDirIllegalChars {
		s = strings.ReplaceAll(s, string(ch), " ")
	}
	s = collapseSpaces(s)
	s = strings.Trim(s, " .")
	if runeLen(s) > limit {
		runes := []rune(s)
		s = string(runes[:limit])
		s = strings.TrimRight(s, " .")
	}
	upper := strings.TrimRight(strings.ToUpper(s), ".")
	if s == "" || allDotsOrSpaces(s) || projectDirReservedNames[upper] {
		return "project"
	}
	return s
}

// ValidateProjectDirName 校验项目名能否作为目录名，返回裁剪后的名称。
// Python: project_store.py validate_project_dir_name（:807-837）。
func ValidateProjectDirName(name string) (string, error) {
	s := strings.TrimSpace(pyStr(name))
	if s == "" {
		return "", &ProjectValidationError{Message: "project name is required"}
	}
	for _, r := range s {
		if r < 32 || r == 0x7f {
			return "", &ProjectValidationError{
				Message: "project name contains control characters (newlines/tabs) which are illegal in directory names"}
		}
	}
	badSet := map[rune]bool{}
	for _, r := range s {
		if projectDirIllegalChars[r] {
			badSet[r] = true
		}
	}
	if len(badSet) > 0 {
		chars := make([]rune, 0, len(badSet))
		for r := range badSet {
			chars = append(chars, r)
		}
		sort.Slice(chars, func(i, j int) bool { return chars[i] < chars[j] })
		var b strings.Builder
		for _, r := range chars {
			b.WriteRune(r)
		}
		return "", &ProjectValidationError{
			Message: "project name contains illegal characters for directory name: " + b.String()}
	}
	upper := strings.TrimRight(strings.ToUpper(s), ".")
	if projectDirReservedNames[upper] {
		return "", &ProjectValidationError{Message: "project name is a reserved device name: " + s}
	}
	if allDotsOrSpaces(s) {
		return "", &ProjectValidationError{Message: "project name must not be all dots or spaces"}
	}
	if runeLen(s) > projectNameMaxLen {
		return "", &ProjectValidationError{Message: "project name is too long for directory name (max 200)"}
	}
	return s, nil
}

// ResolveDefaultProjectDir 根据项目名 + work_mode 生成默认工作目录绝对路径。
// Python: project_store.py resolve_default_project_dir（:840-865）。
func ResolveDefaultProjectDir(name string, workMode string) (string, error) {
	dirName, err := ValidateProjectDirName(name)
	if err != nil {
		return "", err
	}
	mode := NormalizeWorkMode(workMode, DefaultWebWorkMode)
	return filepath.Join(projectAgentRoot(), "workspace", mode, dirName), nil
}

// CreateProject 新建项目并持久化（不做 project_dir 去重）。
// Python: project_store.py create_project（:868-900）。
func CreateProject(name string, projectDir string, workMode string) (Project, error) {
	mode := NormalizeWorkMode(workMode, DefaultWebWorkMode)
	return mutateProjects(func(projects *[]map[string]any) (Project, error) {
		now := projectNow()
		proj := Project{
			ProjectID:  genUniqueProjectID(*projects),
			Name:       name,
			ProjectDir: projectDir,
			CreatedAt:  now,
			UpdatedAt:  now,
			WorkMode:   mode,
		}
		*projects = append(*projects, proj.ToDict())
		return proj, nil
	}, false)
}

// CreateProjectChecked 原子创建或恢复项目，同一 work_mode 内检查目录和名称冲突。
// Python: project_store.py create_project_checked（:903-984）。
func CreateProjectChecked(name string, projectDir string, workMode string) (Project, bool, error) {
	if _, err := ValidateProjectDirName(name); err != nil {
		return Project{}, false, err
	}
	mode := NormalizeWorkMode(workMode, DefaultWebWorkMode)
	result, err := mutateProjects(func(projects *[]map[string]any) (projectCreationResult, error) {
		list := *projects
		pathMatchIdx := -1
		if projectDir != "" {
			normPD := NormalizePathForMatch(projectDir)
			for i, p := range list {
				pdir, _ := p["project_dir"].(string)
				if pdir == "" {
					continue
				}
				if normalizeProjectWorkMode(p) == mode && NormalizePathForMatch(pdir) == normPD {
					pathMatchIdx = i
					break
				}
			}
		}
		for i, p := range list {
			if i == pathMatchIdx {
				continue
			}
			if normalizeProjectWorkMode(p) != mode {
				continue
			}
			if pname, _ := p["name"].(string); pname == name {
				return projectCreationResult{}, &ProjectNameConflict{Name: name}
			}
		}
		if pathMatchIdx >= 0 {
			target := list[pathMatchIdx]
			if hidden, _ := target["hidden"].(bool); hidden {
				target["hidden"] = false
				target["name"] = name
				target["updated_at"] = projectNow()
				return projectCreationResult{Project: ProjectFromDict(target), Restored: true}, nil
			}
			return projectCreationResult{}, &ProjectDirConflict{ProjectDir: projectDir}
		}
		now := projectNow()
		proj := Project{
			ProjectID:  genUniqueProjectID(list),
			Name:       name,
			ProjectDir: projectDir,
			CreatedAt:  now,
			UpdatedAt:  now,
			WorkMode:   mode,
		}
		*projects = append(list, proj.ToDict())
		return projectCreationResult{Project: proj, Restored: false}, nil
	}, false)
	if err != nil {
		return Project{}, false, err
	}
	return result.Project, result.Restored, nil
}

// SaveProject 更新已有项目（upsert: 按 project_id 匹配，命中则替换，未命中则追加）。
// Python: project_store.py save_project（:987-1002）。
func SaveProject(project Project) (Project, error) {
	result, err := mutateProjects(func(projects *[]map[string]any) (Project, error) {
		d := project.ToDict()
		d["updated_at"] = projectNow()
		for i, p := range *projects {
			if id, _ := p["project_id"].(string); id == project.ProjectID {
				(*projects)[i] = d
				return project, nil
			}
		}
		*projects = append(*projects, d)
		return project, nil
	}, false)
	if err != nil {
		return Project{}, err
	}
	return result, nil
}

// RenameProject 原子地重命名项目（锁内完成名称冲突检测与写入）。
// Python: project_store.py rename_project（:1005-1039）。
func RenameProject(projectID string, name string) (*Project, error) {
	if _, err := ValidateProjectDirName(name); err != nil {
		return nil, err
	}
	return mutateProjects(func(projects *[]map[string]any) (*Project, error) {
		list := *projects
		targetIdx := -1
		for i, p := range list {
			if id, _ := p["project_id"].(string); id == projectID {
				targetIdx = i
				break
			}
		}
		if targetIdx < 0 {
			return nil, nil
		}
		target := list[targetIdx]
		targetMode := normalizeProjectWorkMode(target)
		for i, p := range list {
			if i == targetIdx {
				continue
			}
			if normalizeProjectWorkMode(p) != targetMode {
				continue
			}
			if pname, _ := p["name"].(string); pname == name {
				return nil, &ProjectNameConflict{Name: name}
			}
		}
		target["name"] = name
		target["updated_at"] = projectNow()
		proj := ProjectFromDict(target)
		return &proj, nil
	}, false)
}

// RestoreProject 原子地恢复已软删除项目（锁内完成名称冲突检测与恢复）。
// Python: project_store.py restore_project（:1042-1075）。
func RestoreProject(projectID string) (*Project, error) {
	return mutateProjects(func(projects *[]map[string]any) (*Project, error) {
		list := *projects
		targetIdx := -1
		for i, p := range list {
			if id, _ := p["project_id"].(string); id == projectID {
				targetIdx = i
				break
			}
		}
		if targetIdx < 0 {
			return nil, nil
		}
		target := list[targetIdx]
		if hidden, _ := target["hidden"].(bool); !hidden {
			return nil, nil
		}
		targetMode := normalizeProjectWorkMode(target)
		targetName, _ := target["name"].(string)
		for i, p := range list {
			if i == targetIdx {
				continue
			}
			if normalizeProjectWorkMode(p) != targetMode {
				continue
			}
			if pname, _ := p["name"].(string); pname == targetName {
				return nil, &ProjectNameConflict{Name: targetName}
			}
		}
		target["hidden"] = false
		target["updated_at"] = projectNow()
		proj := ProjectFromDict(target)
		return &proj, nil
	}, true)
}

// HideProject 原子地隐藏（软删除）项目；隐藏时自动取消置顶。
// Python: project_store.py hide_project（:1078-1102）。
func HideProject(projectID string) (*Project, error) {
	return mutateProjects(func(projects *[]map[string]any) (*Project, error) {
		list := *projects
		targetIdx := -1
		for i, p := range list {
			if id, _ := p["project_id"].(string); id == projectID {
				targetIdx = i
				break
			}
		}
		if targetIdx < 0 {
			return nil, nil
		}
		target := list[targetIdx]
		if hidden, _ := target["hidden"].(bool); hidden {
			return nil, nil
		}
		target["hidden"] = true
		if pinned, _ := target["pinned"].(bool); pinned {
			target["pinned"] = false
			target["pin_order"] = 0
		}
		target["updated_at"] = projectNow()
		proj := ProjectFromDict(target)
		return &proj, nil
	}, false)
}

// PurgeProject 物理移除项目（用于未提交事务回滚）。
// Python: project_store.py purge_project（:1105-1121）。
func PurgeProject(projectID string) (bool, error) {
	return mutateProjects(func(projects *[]map[string]any) (bool, error) {
		list := *projects
		originalCount := len(list)
		filtered := make([]map[string]any, 0, len(list))
		for _, p := range list {
			id, _ := p["project_id"].(string)
			if id != projectID {
				filtered = append(filtered, p)
			}
		}
		*projects = filtered
		return len(filtered) != originalCount, nil
	}, false)
}

// ReindexProjectPinOrders 对所有置顶项目紧凑重编号 1..N，非置顶项目置 pin_order=0。
// Python: project_store.py reindex_project_pin_orders（:1124-1140）。
func ReindexProjectPinOrders() error {
	_, err := mutateProjects(func(projects *[]map[string]any) (struct{}, error) {
		list := *projects
		pinned := make([]map[string]any, 0)
		for _, p := range list {
			if isPinned, _ := p["pinned"].(bool); isPinned {
				pinned = append(pinned, p)
			}
		}
		sort.SliceStable(pinned, func(i, j int) bool {
			return pyInt(pinned[i]["pin_order"]) < pyInt(pinned[j]["pin_order"])
		})
		for idx, p := range pinned {
			p["pin_order"] = idx + 1
			p["updated_at"] = projectNow()
		}
		for _, p := range list {
			if isPinned, _ := p["pinned"].(bool); !isPinned {
				p["pin_order"] = 0
			}
		}
		return struct{}{}, nil
	}, false)
	return err
}

// FindOrCreateCodeProjectForDir TUI 前置归属解析：按 work_mode="code" 查找/创建目录对应的 code 项目。
// Python: project_store.py find_or_create_code_project_for_dir（:1150-1203）。
func FindOrCreateCodeProjectForDir(projectDir string) (*Project, error) {
	pd := strings.TrimSpace(projectDir)
	if pd == "" || !filepath.IsAbs(pd) {
		return nil, nil
	}
	if proj := GetProjectByDirAndMode(pd, DefaultTuiWorkMode, true); proj != nil {
		return proj, nil
	}
	stripped := strings.TrimRight(pd, `/\`)
	name := "untitled"
	if stripped != "" {
		base := filepath.Base(stripped)
		if base != "" && base != "." && base != "/" {
			name = base
		}
	}
	proj, _, err := CreateProjectChecked(name, pd, DefaultTuiWorkMode)
	if err != nil {
		if isProjectNameConflict(err) {
			sum := sha1.Sum([]byte(pd))
			suffix := hex.EncodeToString(sum[:])[:6]
			proj, _, err = CreateProjectChecked(name+"-"+suffix, pd, DefaultTuiWorkMode)
		}
		if err != nil {
			return nil, err
		}
	}
	// TUI 会为当前工作目录隐式登记 code 项目（非显式创建），只刷新 Git 快照，不自动 git init。
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Debug(logComponent).Str("dir", pd).Interface("panic", r).
					Msg("ProjectStore git probe failed")
			}
		}()
		GetProjectGitService().Probe(&proj)
	}()
	return &proj, nil
}

// FindOrCreateCodeProjectForTuiParams 按 TUI session 参数解析/创建 code 项目。
// Python: project_store.py find_or_create_code_project_for_tui_params（:1206-1213）。
func FindOrCreateCodeProjectForTuiParams(params map[string]any) (*Project, error) {
	if params == nil {
		return nil, nil
	}
	candidate := pyStr(params["project_dir"])
	if strings.TrimSpace(candidate) == "" {
		candidate = pyStr(params["cwd"])
	}
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return nil, nil
	}
	return FindOrCreateCodeProjectForDir(candidate)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// projectCreationResult createProjectChecked 内部返回值。
type projectCreationResult struct {
	// Project 创建/恢复的项目
	Project Project
	// Restored 是否为恢复隐藏项目
	Restored bool
}

// Error ProjectValidationError 实现 error。
func (e *ProjectValidationError) Error() string { return e.Message }

// Error ProjectDirConflict 实现 error。
func (e *ProjectDirConflict) Error() string { return "project_dir already exists" }

// Error ProjectNameConflict 实现 error。
func (e *ProjectNameConflict) Error() string { return "project name already exists" }

// buildReservedDirNames 构造 Windows 保留设备名集合。
func buildReservedDirNames() map[string]bool {
	names := map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true}
	for i := 1; i < 10; i++ {
		names[fmt.Sprintf("COM%d", i)] = true
		names[fmt.Sprintf("LPT%d", i)] = true
	}
	return names
}

// projectAgentRoot 返回 Agent 根目录（测试注入优先）。
func projectAgentRoot() string {
	if agentRootOverride != "" {
		return agentRootOverride
	}
	return workspace.AgentRootDir()
}

// projectsFile projects.json 路径：Agent 根目录（与 sessions/ 同级）。
// Python: project_store.py _projects_file（:184-185）。
func projectsFile() string {
	return filepath.Join(projectAgentRoot(), "projects.json")
}

// projectNow 当前 UTC 时间戳（秒，浮点）。
// Python: project_store.py _now（:188-189）。
func projectNow() float64 {
	return float64(time.Now().UTC().UnixNano()) / 1e9
}

// genProjectID 生成 project_id：proj_ + 8 位 hex。
// Python: project_store.py _gen_project_id（:192-194）。
func genProjectID() string {
	buf := make([]byte, projectIDHexLen/2)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand 失败极罕见；退化为时间戳保证不返回空 ID
		return fmt.Sprintf("%s%08x", projectIDPrefix, uint32(time.Now().UnixNano()))
	}
	return projectIDPrefix + hex.EncodeToString(buf)
}

// genUniqueProjectID 生成不与现有 project_id 冲突的 ID（须在文件锁内调用）。
// Python: project_store.py _gen_unique_project_id（:756-765）。
func genUniqueProjectID(existingProjects []map[string]any) string {
	existingIDs := map[string]bool{}
	for _, p := range existingProjects {
		if id, _ := p["project_id"].(string); id != "" {
			existingIDs[id] = true
		}
	}
	newID := genProjectID()
	for existingIDs[newID] {
		newID = genProjectID()
	}
	return newID
}

// withProjectFileLock 跨进程文件锁（<data_path>.lock 伴生锁文件，数据文件原子替换不影响锁）。
// Python: project_store.py file_lock（:108-125）。
func withProjectFileLock(dataPath string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(dataPath), 0o755); err != nil {
		return err
	}
	lockPath := dataPath + projectFileLockSuffix
	handle, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = handle.Close() }()
	if info, statErr := handle.Stat(); statErr == nil && info.Size() == 0 {
		// Windows 需要至少 1 字节才能锁定
		_, _ = handle.Write([]byte{0})
		_ = handle.Sync()
	}
	_, _ = handle.Seek(0, 0)
	deadline := time.Now().Add(projectFileLockTimeout)
	for {
		locked, lockErr := tryLockProjectFile(handle)
		if lockErr != nil {
			return lockErr
		}
		if locked {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s", projectLockTimeoutMessage)
		}
		time.Sleep(projectLockPollInterval)
	}
	defer unlockProjectFile(handle)
	return fn()
}

// readDiskProjectsLocked 在文件锁内读取磁盘；文件缺失/损坏时返回空列表。
// Python: project_store.py _read_disk_locked（:197-211）。
func readDiskProjectsLocked(path string) []map[string]any {
	if _, err := os.Stat(path); err != nil {
		return []map[string]any{}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return []map[string]any{}
	}
	items, ok := doc["projects"].([]any)
	if !ok {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// writeDiskProjectsLocked 在文件锁内原子写入（tmp + rename + fsync 文件与父目录）。
// Python: project_store.py _write_disk_locked（:233-244）。
func writeDiskProjectsLocked(path string, projects []map[string]any) error {
	if projects == nil {
		projects = []map[string]any{}
	}
	envelope := projectsEnvelope{Version: projectStoreVersion, Projects: projects}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(envelope); err != nil {
		return err
	}
	data := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	tmpPath := path + ".tmp"
	handle, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := handle.Write(data); err != nil {
		_ = handle.Close()
		return err
	}
	if err := handle.Sync(); err != nil {
		_ = handle.Close()
		return err
	}
	if err := handle.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	fsyncDirectory(filepath.Dir(path))
	return nil
}

// mutateProjects 在文件锁保护下：重读磁盘 → 应用变更 → 原子写回 → 刷新缓存。
// Python: project_store.py _mutate（:249-264）。
func mutateProjects[T any](fn func(projects *[]map[string]any) (T, error), skipUnchanged bool) (T, error) {
	var zero T
	var result T
	path := projectsFile()
	err := withProjectFileLock(path, func() error {
		projects := readDiskProjectsLocked(path)
		var before string
		if skipUnchanged {
			raw, _ := json.Marshal(projects)
			before = string(raw)
		}
		res, fnErr := fn(&projects)
		if fnErr != nil {
			return fnErr
		}
		shouldWrite := !skipUnchanged
		if skipUnchanged {
			raw, _ := json.Marshal(projects)
			shouldWrite = string(raw) != before
		}
		if shouldWrite {
			if err := writeDiskProjectsLocked(path, projects); err != nil {
				return err
			}
		}
		projectsCacheMu.Lock()
		projectsCache = copyProjectList(projects)
		projectsCacheMu.Unlock()
		result = res
		return nil
	})
	if err != nil {
		return zero, err
	}
	return result, nil
}

// loadProjectsCache 读取缓存；cacheBust=true 强制读盘（跨进程同步场景）。
// Python: project_store.py _load_cache（:267-301），含 work_mode 惰性迁移写回。
func loadProjectsCache(cacheBust bool) []map[string]any {
	if !cacheBust {
		projectsCacheMu.Lock()
		if projectsCache != nil {
			out := copyProjectList(projectsCache)
			projectsCacheMu.Unlock()
			return out
		}
		projectsCacheMu.Unlock()
	}
	path := projectsFile()
	var raw []map[string]any
	err := withProjectFileLock(path, func() error {
		raw = readDiskProjectsLocked(path)
		changed := false
		for _, p := range raw {
			existingWm, ok := p["work_mode"].(string)
			if ok && supportedWorkModes[trimLower(existingWm)] {
				continue
			}
			p["work_mode"] = InferLegacyProjectWorkMode(p)
			changed = true
		}
		if changed {
			if writeErr := writeDiskProjectsLocked(path, raw); writeErr != nil {
				logger.Warn(logComponent).Err(writeErr).
					Msg("Project lazy migration write-back projects.json failed")
			}
		}
		return nil
	})
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("Project load cache failed")
		return []map[string]any{}
	}
	projectsCacheMu.Lock()
	projectsCache = copyProjectList(raw)
	projectsCacheMu.Unlock()
	return copyProjectList(raw)
}

// copyProjectList 复制项目列表（每项浅拷贝 map，对齐 Python [dict(p) for p in ...]）。
func copyProjectList(src []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(src))
	for _, p := range src {
		copied := make(map[string]any, len(p))
		for k, v := range p {
			copied[k] = v
		}
		out = append(out, copied)
	}
	return out
}

// normalizeProjectWorkMode 归一化 raw dict 中的 work_mode（旧数据缺失兜底 "work"）。
// Python: project_store.py _wm（:351-357）。
func normalizeProjectWorkMode(raw map[string]any) string {
	return NormalizeWorkMode(raw["work_mode"], DefaultWebWorkMode)
}

// resolveCronJobPatchBinding resolveCronJobPatch 的项目绑定重解析部分。
func resolveCronJobPatchBinding(patch map[string]any, effectiveWorkMode string) (map[string]any, error) {
	if _, hasDir := patch["project_dir"]; hasDir {
		// project_dir 存在时，project_id 必须由解析产生
		delete(patch, "project_id")
		rawDir := patch["project_dir"]
		pdVal := ""
		if s, ok := rawDir.(string); ok && strings.TrimSpace(s) != "" {
			pdVal = strings.TrimSpace(s)
		}
		binding := ResolveCronProjectBinding("", pdVal, effectiveWorkMode)
		if binding.Error != "" {
			return nil, &ProjectValidationError{Message: binding.Error}
		}
		patch["project_id"] = binding.ProjectID
		delete(patch, "project_dir")
		patch["work_mode"] = binding.WorkMode
		return patch, nil
	}
	if _, hasID := patch["project_id"]; hasID {
		rawID := patch["project_id"]
		pidVal := ""
		if s, ok := rawID.(string); ok {
			pidVal = strings.TrimSpace(s)
		}
		binding := ResolveCronProjectWorkMode(pidVal, effectiveWorkMode)
		if binding.Error != "" {
			return nil, &ProjectValidationError{Message: binding.Error}
		}
		patch["project_id"] = binding.ProjectID
		patch["work_mode"] = binding.WorkMode
		return patch, nil
	}
	return patch, nil
}

// splitLinesAny Python str.splitlines 等价（处理 \r\n / \r / \n）。
func splitLinesAny(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Split(s, "\n")
}

// collapseSpaces 折叠空白为单个空格（Python re.sub(r"\s+", " ", s)）。
func collapseSpaces(s string) string {
	var b strings.Builder
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteRune(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
}

// allDotsOrSpaces 判断字符串是否仅由点与空格组成。
func allDotsOrSpaces(s string) bool {
	for _, r := range s {
		if r != ' ' && r != '.' {
			return false
		}
	}
	return true
}

// runeLen 字符数（Python len）。
func runeLen(s string) int {
	return len([]rune(s))
}

// isProjectNameConflict 判断错误是否为 ProjectNameConflict。
func isProjectNameConflict(err error) bool {
	_, ok := err.(*ProjectNameConflict)
	return ok
}

// pyStr 对齐 Python str(v or "") 语义（nil → ""，字符串原样，其余转字符串）。
func pyStr(v any) string {
	switch n := v.(type) {
	case nil:
		return ""
	case string:
		return n
	case float64:
		return fmt.Sprintf("%v", n)
	case int:
		return fmt.Sprintf("%d", n)
	case int64:
		return fmt.Sprintf("%d", n)
	case bool:
		if n {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprint(v)
	}
}

// pyBool 对齐 Python bool(v)。
func pyBool(v any) bool {
	switch n := v.(type) {
	case bool:
		return n
	case string:
		return n != ""
	case float64:
		return n != 0
	case int:
		return n != 0
	}
	return v != nil
}

// pyInt 对齐 Python int(v)。
func pyInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		var parsed int
		_, _ = fmt.Sscanf(strings.TrimSpace(n), "%d", &parsed)
		return parsed
	}
	return 0
}

// pyFloat 对齐 Python float(v)。
func pyFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		var parsed float64
		_, _ = fmt.Sscanf(strings.TrimSpace(n), "%g", &parsed)
		return parsed
	}
	return 0
}

// orDefaultStr 空串回退默认值。
func orDefaultStr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
