package skill

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	otelcommon "github.com/uapclaw/uapclaw-go/internal/common/otel"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	swruntimesymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	mcpstate "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/mcp"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill/skillpack"
	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 常量 ────────────────────────────

// SkillManager 技能管理器，对应 skills.* 请求方法
// Python: jiuwenswarm/server/runtime/skill/skill_manager.py SkillManager
type SkillManager struct {
	// mu 状态读写锁
	mu sync.RWMutex
	// RetrievalDeps harness tools 层检索能力依赖（构造期经
	// tools.WireSkillRetrievalDeps 显式注入；nil → 检索面禁用降级）
	RetrievalDeps *SkillRetrievalDeps
	// agentRoot Agent 根目录
	agentRoot string
	// skillsDir 技能目录
	skillsDir string
	// marketplaceDir marketplace 目录
	marketplaceDir string
	// stateFile 状态文件路径
	stateFile string
	// state 内存状态
	state map[string]any
	// skillnetInstallJobs SkillNet 异步安装任务
	skillnetInstallJobs map[string]map[string]any
	// skillnetInstallCompleteHook 安装成功落盘后回调
	skillnetInstallCompleteHook func(ctx context.Context) error
	// symphonyService 进程级 Symphony 应用服务（16.11a；对齐 Python
	// skill_manager.py 按需 get_swarm_symphony_service 进程单例消费）
	symphonyService *swruntimesymphony.SwarmSymphonyService
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// skillErrInvalidPkg 无效包体（对齐 Python ERROR_SKILL_INVALID_PACKAGE）。
	skillErrInvalidPkg = "SKILL_INVALID_PACKAGE"
	// skillErrFileTooLarge 上传包超限（对齐 Python ERROR_SKILL_FILE_TOO_LARGE）。
	skillErrFileTooLarge = "SKILL_FILE_TOO_LARGE"
	// skillErrAlreadyExists 同名已存在（对齐 Python ERROR_SKILL_ALREADY_EXISTS）。
	skillErrAlreadyExists = "SKILL_ALREADY_EXISTS"
	// skillZipMaxUploadBytes 上传包大小上限 50 MiB（对齐 Python _SKILL_ZIP_MAX_UPLOAD_BYTES）。
	skillZipMaxUploadBytes = 50 * 1024 * 1024
)

const (
	// evolutionFilename 演化记录文件名
	evolutionFilename = "evolutions.json"
	// skillnetDownloadTimeoutEnv SkillNet 下载超时环境变量
	skillnetDownloadTimeoutEnv = "SKILLNET_DOWNLOAD_TIMEOUT"
	// skillnetMaxRetriesEnv SkillNet 最大重试环境变量
	skillnetMaxRetriesEnv = "SKILLNET_MAX_RETRIES"
	// teamSkillsHubBaseURLEnv TeamSkillsHub 基础 URL 环境变量
	teamSkillsHubBaseURLEnv = "TEAM_SKILLS_HUB_BASE_URL"
	// teamSkillsHubTimeoutEnv TeamSkillsHub 超时环境变量
	teamSkillsHubTimeoutEnv = "TEAM_SKILLS_HUB_TIMEOUT"
	// teamSkillsHubAllowedHostsEnv TeamSkillsHub 下载白名单环境变量
	teamSkillsHubAllowedHostsEnv = "TEAM_SKILLS_HUB_ALLOWED_DOWNLOAD_HOSTS"
	// teamSkillsHubDefaultBaseURL TeamSkillsHub 默认基础 URL
	teamSkillsHubDefaultBaseURL = "https://teamskills.openjiuwen.com"
	// teamSkillsHubDefaultTimeout TeamSkillsHub 默认超时秒数
	teamSkillsHubDefaultTimeout = 60
	// teamSkillsHubInstallFailedKey 安装失败的 i18n 键
	// Python: "skills.teamskillshub.errors.installFailed"
	teamSkillsHubInstallFailedKey = "skills.teamskillshub.errors.installFailed"
	// teamSkillsHubSearchFailedKey 搜索失败的 i18n 键
	// Python: "skills.teamskillshub.errors.searchFailed"
	teamSkillsHubSearchFailedKey = "skills.teamskillshub.errors.searchFailed"
	// teamSkillsHubDetailMaxRunes detail 截断长度（rune 计数，对齐 Python str[:500]）
	teamSkillsHubDetailMaxRunes = 500
)

// ──────────────────────────── 全局变量 ────────────────────────────
var (
	// errNotImplemented 后续补充方法未实现错误
	errNotImplemented = errors.New("功能尚未实现")
	// skillnetDownloadTimeout SkillNet 下载超时秒数
	skillnetDownloadTimeout = envInt(skillnetDownloadTimeoutEnv, 60)
	// skillnetMaxRetries SkillNet 最大重试次数
	skillnetMaxRetries = envInt(skillnetMaxRetriesEnv, 3)
	// teamSkillsHubAllowedHostDefaults TeamSkillsHub 下载白名单默认值
	teamSkillsHubAllowedHostDefaults = []string{
		"openjiuwen-market.obs.*.myhuaweicloud.com",
		"127.0.0.1",
		"localhost",
	}
)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewSkillManager 创建新的 SkillManager 实例
// Python: SkillManager.__init__(workspace_dir)
func NewSkillManager(workspaceDir string) *SkillManager {
	sm := &SkillManager{
		skillnetInstallJobs: make(map[string]map[string]any),
	}

	if workspaceDir != "" {
		sm.agentRoot = workspaceDir
		sm.skillsDir = filepath.Join(workspaceDir, "skills")
		sm.marketplaceDir = filepath.Join(sm.skillsDir, "_marketplace")
		sm.stateFile = filepath.Join(sm.skillsDir, "skills_state.json")
	} else {
		sm.agentRoot = workspace.AgentRootDir()
		sm.skillsDir = workspace.AgentSkillsDir()
		sm.marketplaceDir = filepath.Join(sm.skillsDir, "_marketplace")
		sm.stateFile = GetStateFile()
	}

	// 确保技能目录存在
	if err := os.MkdirAll(sm.skillsDir, 0o755); err != nil {
		logger.Warn(logComponent).Err(err).Str("path", sm.skillsDir).Msg("failed to create skill directory")
	}

	sm.state = sm.loadState()
	// Python: self._normalize_state(state) — 规范化 state，确保类型正确
	sm.normalizeState()
	// Python: __init__ 末尾调用 _register_unmanaged_local_skills——把手拷入
	// skills 目录、未经安装流程登记的本地技能补登记到 local_skills，使其与
	// "导入本地技能"完全等价（可展示/卸载/查看详情/禁用）。
	sm.registerUnmanagedLocalSkills()
	return sm
}

// SetSkillnetInstallCompleteHook 设置安装成功落盘后回调（通常为重载 Agent 实例）
// Python: SkillManager.set_skillnet_install_complete_hook(hook)
func (sm *SkillManager) SetSkillnetInstallCompleteHook(hook func(ctx context.Context) error) {
	sm.skillnetInstallCompleteHook = hook
}

// SetSymphonyService 注入进程级 Symphony 服务（16.11a 装配缝）。
func (sm *SkillManager) SetSymphonyService(service *swruntimesymphony.SwarmSymphonyService) {
	sm.symphonyService = service
}

// HasPendingSkillnetInstall 检查是否有 pending 的 SkillNet 安装任务。
// Python: SkillManager 中检查 _skillnet_install_jobs 是否有 pending 状态的任务
func (sm *SkillManager) HasPendingSkillnetInstall() bool {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	for _, job := range sm.skillnetInstallJobs {
		if toString(job["status"]) == "pending" {
			return true
		}
	}
	return false
}

// HandleSkillsList 返回所有可用 skill（本地 + marketplace 中未安装的）
// Python: SkillManager.handle_skills_list(params)
func (sm *SkillManager) HandleSkillsList(ctx context.Context, params map[string]any) (map[string]any, error) {
	refreshMarketplaces := toBool(params["refresh_marketplaces"])
	if refreshMarketplaces {
		if err := sm.syncMarketplaceRepos(ctx); err != nil {
			logger.Warn(logComponent).Err(err).Msg("failed to sync marketplace repository")
		}
	}

	// Python: 每次列举前补登记手拷未登记的本地技能（非企业路径同步执行），
	// 使其无需重启 server、刷新"我的技能"即可显示（与导入本地技能一致）。
	sm.registerUnmanagedLocalSkills()
	local := sm.scanLocalSkills()
	builtin := sm.scanBuiltinSkills()
	marketplace := sm.scanMarketplaceSkills()

	out := map[string]any{
		"skills": append(append(local, builtin...), marketplace...),
	}

	if toBool(params["with_installed"]) {
		installed, _ := sm.HandleSkillsInstalled(ctx, params)
		if plugins, ok := installed["plugins"]; ok {
			out["plugins"] = plugins
		} else {
			out["plugins"] = []any{}
		}
	}
	return out, nil
}

// HandleSkillsInstalled 返回已安装的 marketplace 插件列表
// Python: SkillManager.handle_skills_installed(params)
func (sm *SkillManager) HandleSkillsInstalled(ctx context.Context, params map[string]any) (map[string]any, error) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	rawPlugins := sm.GetInstalledPlugins()
	plugins := make([]map[string]any, 0, len(rawPlugins))
	for _, p := range rawPlugins {
		p = sm.normalizePlugin(p)
		name := toString(p["name"])
		marketplace := toString(p["marketplace"])
		spec := name
		if marketplace != "" {
			spec = name + "@" + marketplace
		}
		plugin := map[string]any{
			"plugin_name":  name,
			"marketplace":  marketplace,
			"spec":         spec,
			"version":      toString(p["version"]),
			"installed_at": toString(p["installed_at"]),
			"git_commit":   toString(p["commit"]),
			"enabled":      GetSkillEnabled(sm.state, name),
			"skills":       []string{name},
		}
		plugins = append(plugins, plugin)
	}
	return map[string]any{"plugins": plugins}, nil
}

// HandleSkillsGet 获取单个 skill 详情
// Python: SkillManager.handle_skills_get(params)
func (sm *SkillManager) HandleSkillsGet(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := strings.TrimSpace(toString(params["name"]))
	if name == "" {
		return nil, fmt.Errorf("缺少参数: name")
	}
	var requestedVersion *string
	if versionValue, hasVersion := params["version"]; hasVersion && versionValue != nil {
		versionText := toString(versionValue)
		trimmed := strings.TrimSpace(versionText)
		if trimmed == "" {
			return nil, fmt.Errorf("version 为空时请传 null")
		}
		requestedVersion = &trimmed
	}

	sm.mu.RLock()
	defer sm.mu.RUnlock()

	if skillDir := sm.resolveLocalSkillDir(name); skillDir != "" {
		return sm.buildSkillGetPayload(skillDir, name, requestedVersion)
	}

	// 在 marketplace 目录中查找
	if dirExists(sm.marketplaceDir) {
		entries, _ := os.ReadDir(sm.marketplaceDir)
		for _, repoEntry := range entries {
			if !repoEntry.IsDir() {
				continue
			}
			repoDir := filepath.Join(sm.marketplaceDir, repoEntry.Name())
			meta, err := sm.findSkillInDir(repoDir, name, repoEntry.Name())
			if err == nil {
				return meta, nil
			}
		}
	}

	return nil, NewRPCError(ErrCodeNotFound, fmt.Sprintf("未找到 skill: %s", name))
}

// SkillsDir 返回技能目录路径
func (sm *SkillManager) SkillsDir() string {
	return sm.skillsDir
}

// HandleSkillsToggle 切换已安装本地 skill 的 enabled 状态
// Python: SkillManager.handle_skills_toggle(params)
func (sm *SkillManager) HandleSkillsToggle(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := toString(params["name"])
	enabledVal, hasEnabled := params["enabled"]

	if name == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name"}, nil
	}
	if !hasEnabled {
		return map[string]any{"success": false, "detail": "缺少参数: enabled (bool)"}, nil
	}
	enabled := toBool(enabledVal)

	safeName, err := safePathName(name, "skill")
	if err != nil {
		logRejectedName("skills.toggle", "skill", name, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	if toBool(params["dry_run"]) {
		parents := skillpack.ReferencingSkillpacks(sm.skillsDir, safeName)
		if parents == nil {
			parents = []string{}
		}
		return map[string]any{
			"success":           true,
			"name":              safeName,
			"enabled":           enabled,
			"parent_skillpacks": parents,
		}, nil
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	skillDir := sm.resolveLocalSkillDir(safeName)
	isPack := skillpack.IsSkillpack(skillDir)
	affected := skillpack.ReferencingSkillpacks(sm.skillsDir, safeName)
	if isPack && skillDir != "" {
		if _, errLoad := skillpack.LoadSkillpack(skillDir, safeName); errLoad != nil {
			return nil, NewRPCError(ErrCodeInvalidMetadata, errLoad.Error())
		}
	}
	if enabled && skillDir != "" {
		if detail := sm.skillpackEnableBlockedDetail(skillDir, isPack, safeName); detail != "" {
			return map[string]any{"success": false, "detail": detail}, nil
		}
	}
	sm.SetSkillEnabled(safeName, enabled)
	result := map[string]any{
		"success": true,
		"name":    safeName,
		"enabled": enabled,
		"config":  map[string]any{"enabled": enabled},
		"detail":  "配置已更新；下次 reload / rebuild / 新会话后执行面生效。",
	}
	if isPack && skillDir != "" {
		if errProject := sm.applySkillpackProjection(result, skillDir, false, safeName); errProject != nil {
			return nil, NewRPCError(ErrCodeInvalidMetadata, errProject.Error())
		}
	}
	if len(affected) > 0 {
		logger.Info(logComponent).
			Str("member", safeName).
			Str("affected", fmt.Sprintf("%v", sm.skillpackImpacts(affected))).
			Msg("[SkillPack] member state changed")
	}
	return result, nil
}

// HandleSkillsEvolutionStatus 检查某个 skill 是否存在 evolutions.json
// Python: SkillManager.handle_skills_evolution_status(params)
func (sm *SkillManager) HandleSkillsEvolutionStatus(ctx context.Context, params map[string]any) (map[string]any, error) {
	// 参数校验：必须给 skill 名，并且名字要能用做目录名
	name := trimSpace(toString(params["name"]))
	if name == "" {
		return nil, fmt.Errorf("缺少参数: name")
	}
	safeName, err := safePathName(name, "skill")
	if err != nil {
		logRejectedName("skills.evolution.status", "skill", name, err)
		return nil, fmt.Errorf("%s", err.Error())
	}
	if guardErr := sm.ensureSkillpackOperationSupported(safeName, "skills.evolution.status"); guardErr != nil {
		return nil, guardErr
	}

	sm.mu.RLock()
	defer sm.mu.RUnlock()

	// 读取已有的 evolutions.json，读不到就用一份默认空壳
	evoPath := sm.getSkillEvolutionPath(safeName)
	exists := evoPath != "" && fileExists(evoPath)
	return map[string]any{"name": safeName, "exists": exists}, nil
}

// HandleSkillsEvolutionGet 获取某个 skill 的 evolutions.json 内容
// Python: SkillManager.handle_skills_evolution_get(params)
func (sm *SkillManager) HandleSkillsEvolutionGet(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := trimSpace(toString(params["name"]))
	if name == "" {
		return nil, fmt.Errorf("缺少参数: name")
	}
	safeName, err := safePathName(name, "skill")
	if err != nil {
		logRejectedName("skills.evolution.get", "skill", name, err)
		return nil, fmt.Errorf("%s", err.Error())
	}
	if guardErr := sm.ensureSkillpackOperationSupported(safeName, "skills.evolution.get"); guardErr != nil {
		return nil, guardErr
	}

	sm.mu.RLock()
	defer sm.mu.RUnlock()

	evoPath := sm.getSkillEvolutionPath(safeName)
	if evoPath == "" || !fileExists(evoPath) {
		return map[string]any{
			"name":       safeName,
			"exists":     false,
			"valid":      true,
			"skill_id":   safeName,
			"version":    "1.0.0",
			"updated_at": "",
			"entries":    []any{},
		}, nil
	}

	data, err := os.ReadFile(evoPath)
	if err != nil {
		logger.Warn(logComponent).Str("skill", safeName).Err(err).Msg("failed to read evolutions.json")
		return map[string]any{
			"name":       safeName,
			"exists":     true,
			"valid":      false,
			"detail":     "evolutions.json 格式错误或读取失败",
			"skill_id":   safeName,
			"version":    "1.0.0",
			"updated_at": "",
			"entries":    []any{},
		}, nil
	}

	var evoData map[string]any
	if err := json.Unmarshal(data, &evoData); err != nil {
		logger.Warn(logComponent).Str("skill", safeName).Err(err).Msg("failed to parse evolutions.json")
		return map[string]any{
			"name":       safeName,
			"exists":     true,
			"valid":      false,
			"detail":     "evolutions.json 格式错误或读取失败",
			"skill_id":   safeName,
			"version":    "1.0.0",
			"updated_at": "",
			"entries":    []any{},
		}, nil
	}

	result := map[string]any{
		"name":   safeName,
		"exists": true,
		"valid":  true,
	}
	for k, v := range evoData {
		result[k] = v
	}
	return result, nil
}

// HandleSkillsEvolutionSave 保存某个 skill 的 evolutions.json 条目列表
// Python: SkillManager.handle_skills_evolution_save(params)
func (sm *SkillManager) HandleSkillsEvolutionSave(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := trimSpace(toString(params["name"]))
	if name == "" {
		return nil, fmt.Errorf("缺少参数: name")
	}
	safeName, err := safePathName(name, "skill")
	if err != nil {
		logRejectedName("skills.evolution.save", "skill", name, err)
		return nil, fmt.Errorf("%s", err.Error())
	}
	if guardErr := sm.ensureSkillpackOperationSupported(safeName, "skills.evolution.save"); guardErr != nil {
		return nil, guardErr
	}

	// 加锁后确认这个 skill 存在，再动文件
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if sm.resolveLocalSkillDir(safeName) == "" {
		return nil, fmt.Errorf("未找到 skill: %s", safeName)
	}

	// entries 必须是数组，且每一项都要有 id 与 change.content
	entriesVal, ok := params["entries"]
	if !ok {
		return nil, fmt.Errorf("参数 entries 必须是数组")
	}
	entries, ok := toSliceOfAny(entriesVal)
	if !ok {
		return nil, fmt.Errorf("参数 entries 必须是数组")
	}

	normalizedEntries := make([]map[string]any, 0, len(entries))
	for idx, item := range entries {
		itemMap, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("entries[%d] 必须是对象", idx)
		}
		entryID := trimSpace(toString(itemMap["id"]))
		if entryID == "" {
			return nil, fmt.Errorf("entries[%d].id 不能为空", idx)
		}
		change, _ := itemMap["change"].(map[string]any)
		if change == nil {
			return nil, fmt.Errorf("entries[%d].change.content 必须是字符串", idx)
		}
		content, _ := change["content"].(string)
		if content == "" {
			return nil, fmt.Errorf("entries[%d].change.content 必须是字符串", idx)
		}
		normalizedEntries = append(normalizedEntries, itemMap)
	}

	evoPath := sm.getSkillEvolutionPath(safeName)
	if evoPath == "" {
		return nil, fmt.Errorf("未找到 skill: %s", safeName)
	}

	// 读取已有文件或创建新的
	evoFile := map[string]any{
		"skill_id":   safeName,
		"version":    "1.0.0",
		"entries":    []any{},
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	}
	if fileExists(evoPath) {
		data, err := os.ReadFile(evoPath)
		if err == nil {
			var existing map[string]any
			if json.Unmarshal(data, &existing) == nil {
				evoFile = existing
			}
		}
	}

	evoFile["entries"] = normalizedEntries
	evoFile["updated_at"] = time.Now().UTC().Format(time.RFC3339)
	if evoFile["skill_id"] == nil || evoFile["skill_id"] == "" {
		evoFile["skill_id"] = safeName
	}

	// 整体覆盖写回，并回填更新时间与 skill_id
	if err := os.MkdirAll(filepath.Dir(evoPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建目录失败: %w", err)
	}
	data, _ := json.MarshalIndent(evoFile, "", "  ")
	if err := os.WriteFile(evoPath, data, 0o644); err != nil {
		return nil, fmt.Errorf("写入 evolutions.json 失败: %w", err)
	}

	return map[string]any{
		"success":     true,
		"name":        safeName,
		"entry_count": len(normalizedEntries),
		"updated_at":  evoFile["updated_at"],
	}, nil
}

// HandleSkillsGraphBuild 触发技能图谱后台构建（Python: handle_skills_graph_build）。
func (sm *SkillManager) HandleSkillsGraphBuild(ctx context.Context, params map[string]any) (map[string]any, error) {
	if sm.symphonyService == nil {
		return map[string]any{"success": false, "detail": "Symphony service is not initialized"}, nil
	}
	rawForce := params["force"]
	force := false
	if text, ok := rawForce.(string); ok {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "1", "true", "yes", "on":
			force = true
		}
	} else {
		force = toBool(rawForce)
	}
	return sm.symphonyService.StartRefreshGraph(ctx, force), nil
}

// HandleSkillsGraphStatus 查询技能图谱构建状态（Python: handle_skills_graph_status）。
func (sm *SkillManager) HandleSkillsGraphStatus(ctx context.Context, params map[string]any) (map[string]any, error) {
	_ = params
	if sm.symphonyService == nil {
		return map[string]any{"success": false, "detail": "Symphony service is not initialized"}, nil
	}
	return sm.symphonyService.GraphStatus(ctx)
}

// HandleSkillsGraphGet 读取公开技能图谱载荷（Python: handle_skills_graph_get）。
func (sm *SkillManager) HandleSkillsGraphGet(ctx context.Context, params map[string]any) (map[string]any, error) {
	_ = params
	if sm.symphonyService == nil {
		return map[string]any{"success": false, "detail": "Symphony service is not initialized"}, nil
	}
	return sm.symphonyService.Graph(ctx), nil
}

// HandleSkillsGraphCancel 取消在途技能图谱构建（Python: handle_skills_graph_cancel）。
func (sm *SkillManager) HandleSkillsGraphCancel(ctx context.Context, params map[string]any) (map[string]any, error) {
	_ = params
	if sm.symphonyService == nil {
		return map[string]any{"success": false, "detail": "Symphony service is not initialized"}, nil
	}
	return sm.symphonyService.CancelBuild(ctx), nil
}

// HandleSkillsExperienceList 列出留存经验候选（Python: handle_skills_experience_list）。
func (sm *SkillManager) HandleSkillsExperienceList(ctx context.Context, params map[string]any) (map[string]any, error) {
	_ = params
	if sm.symphonyService == nil {
		return map[string]any{"success": false, "detail": "Symphony service is not initialized"}, nil
	}
	return sm.symphonyService.ListExperienceCandidates(ctx), nil
}

// HandleSkillsExperienceRequest 重开指定候选审批卡（Python: handle_skills_experience_request）。
func (sm *SkillManager) HandleSkillsExperienceRequest(ctx context.Context, params map[string]any) (map[string]any, error) {
	if sm.symphonyService == nil {
		return map[string]any{"success": false, "detail": "Symphony service is not initialized"}, nil
	}
	allowed := map[string]bool{
		"recipe_id": true, "recipe_version": true, "_session_id": true, "_channel_id": true,
	}
	for key := range params {
		if !allowed[key] {
			return map[string]any{"success": false, "reason": "invalid_parameters"}, nil
		}
	}
	recipeID, recipeVersion, err := swruntimesymphony.ParseRecipeReference(params["recipe_id"], params["recipe_version"])
	if err != nil {
		return map[string]any{"success": false, "reason": err.Error()}, nil
	}
	return sm.symphonyService.RequestExperienceCandidate(
		ctx,
		recipeID,
		recipeVersion,
		toString(params["_session_id"]),
		toString(params["_channel_id"]),
	), nil
}

// HandleSkillsMarketplaceList 列出已配置的 marketplace 源
// Python: SkillManager.handle_skills_marketplace_list(params)
func (sm *SkillManager) HandleSkillsMarketplaceList(ctx context.Context, params map[string]any) (map[string]any, error) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	marketplaces := sm.getMarketplaces()
	result := make([]map[string]any, 0, len(marketplaces))
	for _, m := range marketplaces {
		item := map[string]any{
			"name":    toString(m["name"]),
			"url":     toString(m["url"]),
			"enabled": toBoolWithDefault(m["enabled"], true),
		}
		if v, ok := m["install_location"]; ok {
			item["install_location"] = v
		}
		if v, ok := m["last_updated"]; ok {
			item["last_updated"] = v
		}
		result = append(result, item)
	}
	return map[string]any{"marketplaces": result}, nil
}

// HandleSkillsInstall 安装 marketplace 中的 skill
// Python: SkillManager.handle_skills_install(params)
func (sm *SkillManager) HandleSkillsInstall(ctx context.Context, params map[string]any) (map[string]any, error) {
	spec := toString(params["spec"])
	force := toBool(params["force"])

	if spec == "" {
		return map[string]any{"success": false, "detail": "缺少参数: spec"}, nil
	}

	if !strings.Contains(spec, "@") {
		safeName, err := safePathName(spec, "skill")
		if err != nil {
			logRejectedName("skills.install", "skill", spec, err)
			return map[string]any{"success": false, "detail": err.Error()}, nil
		}
		builtinDir := getBuiltinSkillsDir()
		builtinPath := filepath.Join(builtinDir, safeName)
		if dirExists(builtinPath) {
			return sm.HandleSkillsInstallBuiltin(ctx, map[string]any{"name": safeName})
		}
		return map[string]any{"success": false, "detail": "spec 格式应为 skill@marketplace，内置技能可直接使用名称安装"}, nil
	}

	lastAt := strings.LastIndex(spec, "@")
	pluginName := spec[:lastAt]
	marketplaceName := spec[lastAt+1:]

	if pluginName == "" || marketplaceName == "" {
		return map[string]any{"success": false, "detail": "plugin 或 marketplace 名称为空"}, nil
	}

	safePlugin, err := safePathName(pluginName, "plugin")
	if err != nil {
		logRejectedName("skills.install", "plugin/marketplace", spec, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	safeMarket, err := safePathName(marketplaceName, "marketplace")
	if err != nil {
		logRejectedName("skills.install", "plugin/marketplace", spec, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	if safeMarket == "builtin" {
		return sm.HandleSkillsInstallBuiltin(ctx, map[string]any{"name": safePlugin})
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	// 查找 marketplace 配置
	var marketplace map[string]any
	for _, m := range sm.getMarketplaces() {
		if toString(m["name"]) == safeMarket {
			marketplace = m
			break
		}
	}
	if marketplace == nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到 marketplace: %s", safeMarket)}, nil
	}

	gitURL := toString(marketplace["url"])
	if gitURL == "" {
		return map[string]any{"success": false, "detail": fmt.Sprintf("marketplace %s 缺少 url", safeMarket)}, nil
	}

	// marketplace 安装逻辑（git clone + copy）
	repoDir := filepath.Join(sm.marketplaceDir, safeMarket)
	if !dirExists(repoDir) {
		if err := sm.gitClone(ctx, gitURL, repoDir); err != nil {
			return map[string]any{"success": false, "detail": fmt.Sprintf("git clone 失败: %s", gitURL)}, nil
		}
	} else {
		sm.gitPull(ctx, repoDir)
	}

	// 在仓库中查找 plugin 目录
	pluginSrc := filepath.Join(repoDir, "skills", safePlugin)
	if !dirExists(pluginSrc) {
		pluginSrc = repoDir // 兼容单 skill 模式
	}
	if !dirExists(pluginSrc) {
		return map[string]any{"success": false, "detail": fmt.Sprintf("在 marketplace 仓库中未找到 plugin: %s", safePlugin)}, nil
	}

	mdPath := sm.tryFindSkillFile(pluginSrc)
	if mdPath == "" {
		return map[string]any{"success": false, "detail": fmt.Sprintf("plugin %s 缺少 SKILL.md", safePlugin)}, nil
	}

	// 复制到本地 skills 目录（使用 safeChildPath 防止路径遍历）
	dest, err := safeChildPath(sm.skillsDir, safePlugin, "skill")
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	if dirExists(dest) {
		if !force {
			return map[string]any{"success": false, "detail": fmt.Sprintf("skill %s 已存在", safePlugin)}, nil
		}
		if err := safeRmtree(dest); err != nil {
			logger.Warn(logComponent).Err(err).Str("path", dest).Msg("failed to remove existing skill directory")
		}
	}
	if err := copyDir(pluginSrc, dest); err != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("安装失败: %s", err)}, nil
	}

	// 解析元数据并记录
	meta := sm.parseSkillMD(sm.tryFindSkillFile(dest))
	commitHash := sm.gitGetCommit(repoDir)
	sm.AddInstalledPlugin(map[string]any{
		"name":         safePlugin,
		"marketplace":  safeMarket,
		"version":      toString(meta["version"]),
		"commit":       commitHash,
		"source":       safeMarket,
		"installed_at": time.Now().UTC().Format(time.RFC3339),
	})
	sm.refreshAgentDataIndexes()
	// saveState 已在 AddInstalledPlugin 内调用，此处不再冗余（对齐 Python: _add_installed_plugin 自身 _save_state）

	return map[string]any{"success": true}, nil
}

// HandleSkillsInstallBuiltin 安装内置技能
// Python: SkillManager.handle_skills_install_builtin(params)
func (sm *SkillManager) HandleSkillsInstallBuiltin(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := toString(params["name"])
	if name == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name"}, nil
	}
	safeName, err := safePathName(name, "skill")
	if err != nil {
		logRejectedName("skills.install_builtin", "skill", name, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	builtinDir := getBuiltinSkillsDir()
	if !dirExists(builtinDir) {
		return map[string]any{"success": false, "detail": "内置技能目录不存在"}, nil
	}

	src := filepath.Join(builtinDir, safeName)
	if !dirExists(src) {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到内置技能: %s", safeName)}, nil
	}

	dest, err := safeChildPath(sm.skillsDir, safeName, "skill")
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	if dirExists(dest) {
		return map[string]any{"success": false, "detail": fmt.Sprintf("技能 %s 已经安装", safeName)}, nil
	}

	if err := copyDir(src, dest); err != nil {
		logger.Error(logComponent).Err(err).Msg("failed to install built-in skill")
		return map[string]any{"success": false, "detail": fmt.Sprintf("安装失败: %s", err)}, nil
	}

	meta := sm.parseSkillMD(sm.tryFindSkillFile(dest))
	sm.mu.Lock()
	sm.AddInstalledPlugin(map[string]any{
		"name":         safeName,
		"marketplace":  "builtin",
		"version":      toString(meta["version"]),
		"commit":       "",
		"source":       "builtin",
		"installed_at": time.Now().UTC().Format(time.RFC3339),
	})
	sm.refreshAgentDataIndexes()
	// saveState 已在 AddInstalledPlugin 内调用，此处不再冗余
	sm.mu.Unlock()

	return map[string]any{"success": true}, nil
}

// HandleSkillsUninstall 卸载技能
// Python: SkillManager.handle_skills_uninstall(params)
func (sm *SkillManager) HandleSkillsUninstall(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := toString(params["name"])
	if name == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name"}, nil
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	safeName, nameErr := safePathName(name, "skill")
	if nameErr != nil {
		// name 含不安全字符（如 /）时，从 local_skills 的 origin 里取 slug 定位目录。
		// 记录本身仍按原始 name 删除——state 里的键就是原始 name。
		slug := sm.lookupSkillSlugByName(name)
		if slug == "" {
			logRejectedName("skills.uninstall", "skill", name, nameErr)
			return map[string]any{"success": false, "detail": nameErr.Error()}, nil
		}
		resolved, slugErr := safePathName(slug, "skill")
		if slugErr != nil {
			logRejectedName("skills.uninstall", "skill", name, nameErr)
			return map[string]any{"success": false, "detail": nameErr.Error()}, nil
		}
		safeName = resolved
	}

	dest := sm.resolveLocalSkillDir(safeName)
	if dest == "" {
		if candidate, errCandidate := safeChildPath(sm.skillsDir, safeName, "skill"); errCandidate == nil && dirExists(candidate) {
			dest = candidate
		}
	}
	if dest == "" || !dirExists(dest) {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到技能: %s", safeName)}, nil
	}
	affectedSkillpacks := skillpack.ReferencingSkillpacks(sm.skillsDir, safeName)

	// 内置技能保护（对齐 Python SkillManager.handle_skills_uninstall 的 is_builtin_skill 检查，
	// skill_manager.py:9599-9616）：isBuiltinSkill 内部已做 resolve() 后同一物理路径判定，
	// 此处不需再比一次 Abs——Abs 不解析软链，反而会漏判软链形式的内置技能。
	builtinDir := getBuiltinSkillsDir()
	if builtinDir != "" {
		if isBuiltin, _ := sm.isBuiltinSkill(safeName, builtinDir); isBuiltin {
			return map[string]any{"success": false, "detail": "内置技能不允许删除"}, nil
		}
	}

	memberBackup := sm.captureContainerMemberBackup(safeName, dest)
	if err := safeRmtree(dest); err != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("卸载失败: %s", err)}, nil
	}

	// 按原始 name 删除记录：state 里的键就是安装时写入的 name（可能是含 / 的脏值）
	sm.removeInstalledPlugin(name)
	sm.removeLocalSkill(name)
	sm.removeSkillConfig(name)
	sm.refreshAgentDataIndexes()
	if len(affectedSkillpacks) > 0 {
		logger.Info(logComponent).
			Str("member", safeName).
			Str("affected", fmt.Sprintf("%v", sm.skillpackImpacts(affectedSkillpacks))).
			Msg("[SkillPack] member uninstalled")
	}

	return map[string]any{"success": true, "name": name, "restorable": memberBackup != ""}, nil
}

// HandleSkillsImportLocal 导入本地技能
// Python: SkillManager.handle_skills_import_local(params)
func (sm *SkillManager) HandleSkillsImportLocal(ctx context.Context, params map[string]any) (map[string]any, error) {
	path := toString(params["path"])
	if path == "" {
		return map[string]any{"success": false, "detail": "缺少参数: path"}, nil
	}

	// URL 检测分支（对齐 Python: import_local 支持远程 URL 下载）
	if isHTTPDownloadTarget(path) {
		checksumSHA256 := toString(params["checksum_sha256"])
		result, err := importSkillFromRemoteArchive(ctx, sm, path, toBool(params["force"]), checksumSHA256)
		if err != nil {
			return map[string]any{"success": false, "detail": fmt.Sprintf("远程下载失败: %s", err.Error())}, nil
		}
		return result, nil
	}

	name := toString(params["name"])
	force := toBool(params["force"])

	absPath, err := filepath.Abs(path)
	if err != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("路径无效: %s", path)}, nil
	}

	// 单文件导入分支（对齐 Python: _import_local_from_path is_file 分支）
	if !dirExists(absPath) && fileExists(absPath) {
		meta := sm.parseSkillMD(absPath)
		if meta == nil {
			return map[string]any{"success": false, "detail": "无法解析 skill 文件"}, nil
		}
		rawSkillName := toString(meta["name"])
		if rawSkillName == "" {
			rawSkillName = strings.TrimSuffix(filepath.Base(absPath), filepath.Ext(absPath))
		}
		safeSkillName, err := safePathName(rawSkillName, "skill")
		if err != nil {
			logRejectedName("skills.import_local", "skill", rawSkillName, err)
			return map[string]any{"success": false, "detail": err.Error()}, nil
		}

		sm.mu.Lock()
		defer sm.mu.Unlock()

		dest, err := safeChildPath(sm.skillsDir, safeSkillName, "skill")
		if err != nil {
			return map[string]any{"success": false, "detail": err.Error()}, nil
		}
		if dirExists(dest) {
			if !force {
				return map[string]any{"success": false, "detail": fmt.Sprintf("技能 %s 已存在", safeSkillName)}, nil
			}
			if err := safeRmtree(dest); err != nil {
				logger.Warn(logComponent).Err(err).Str("path", dest).Msg("failed to remove existing skill directory")
			}
		}
		// 创建目标目录并复制文件
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return map[string]any{"success": false, "detail": fmt.Sprintf("创建目录失败: %s", err)}, nil
		}
		destFile := filepath.Join(dest, filepath.Base(absPath))
		if err := copyFile(absPath, destFile); err != nil {
			return map[string]any{"success": false, "detail": fmt.Sprintf("复制文件失败: %s", err)}, nil
		}

		sm.addLocalSkill(map[string]any{
			"name":         safeSkillName,
			"origin":       absPath,
			"source":       "local",
			"installed_at": time.Now().UTC().Format(time.RFC3339),
		})
		sm.refreshAgentDataIndexes()

		return map[string]any{"success": true, "skill": map[string]any{"name": safeSkillName}}, nil
	}

	if !dirExists(absPath) {
		return map[string]any{"success": false, "detail": fmt.Sprintf("路径不存在: %s", absPath)}, nil
	}

	mdPath := sm.tryFindSkillFile(absPath)
	if mdPath == "" {
		return map[string]any{"success": false, "detail": "目录中未找到 SKILL.md"}, nil
	}
	if _, errAssert := sm.assertSkillPackageSafe(absPath, false, false); errAssert != nil {
		result := map[string]any{"success": false, "detail": errAssert.Error()}
		var rpcErr *RPCError
		if errors.As(errAssert, &rpcErr) {
			result["code"] = rpcErr.Code
		}
		return result, nil
	}

	meta := sm.parseSkillMD(mdPath)
	skillName := name
	if skillName == "" {
		skillName = toString(meta["name"])
	}
	if skillName == "" {
		skillName = filepath.Base(absPath)
	}

	safeSkillName, err := safePathName(skillName, "skill")
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	dest, err := safeChildPath(sm.skillsDir, safeSkillName, "skill")
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	if dirExists(dest) {
		if !force {
			return map[string]any{"success": false, "detail": fmt.Sprintf("技能 %s 已存在", safeSkillName)}, nil
		}
		if err := safeRmtree(dest); err != nil {
			logger.Warn(logComponent).Err(err).Str("path", dest).Msg("failed to remove existing skill directory")
		}
	}

	if err := copyDir(absPath, dest); err != nil {
		return map[string]any{"success": false, "detail": fmt.Sprintf("导入失败: %s", err)}, nil
	}

	sm.addLocalSkill(map[string]any{
		"name":         safeSkillName,
		"origin":       absPath,
		"source":       "local",
		"installed_at": time.Now().UTC().Format(time.RFC3339),
	})
	sm.refreshAgentDataIndexes()

	return map[string]any{"success": true, "name": safeSkillName}, nil
}

// HandleSkillsMarketplaceAdd 添加 marketplace
// Python: SkillManager.handle_skills_marketplace_add(params)
func (sm *SkillManager) HandleSkillsMarketplaceAdd(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := toString(params["name"])
	rawURL := toString(params["url"])
	if name == "" || rawURL == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name 或 url"}, nil
	}

	safeName, err := safePathName(name, "marketplace")
	if err != nil {
		logRejectedName("skills.marketplace.add", "marketplace", name, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	marketplaces := sm.getMarketplaces()
	for _, m := range marketplaces {
		if toString(m["name"]) == safeName {
			return map[string]any{"success": false, "detail": fmt.Sprintf("marketplace %s 已存在", safeName)}, nil
		}
	}

	marketplaces = append(marketplaces, map[string]any{
		"name":    safeName,
		"url":     rawURL,
		"enabled": false, // 新增源默认禁用（对齐 Python: enabled=False，避免未经确认就触发远程同步）
	})
	sm.state["marketplaces"] = marketplaces
	sm.saveState()

	return map[string]any{"success": true, "name": safeName}, nil
}

// HandleSkillsMarketplaceRemove 移除 marketplace
// Python: SkillManager.handle_skills_marketplace_remove(params)
func (sm *SkillManager) HandleSkillsMarketplaceRemove(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := toString(params["name"])
	if name == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name"}, nil
	}

	safeName, err := safePathName(name, "marketplace")
	if err != nil {
		logRejectedName("skills.marketplace.remove", "marketplace", name, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	marketplaces := sm.getMarketplaces()
	var filtered []map[string]any
	found := false
	for _, m := range marketplaces {
		if toString(m["name"]) == safeName {
			found = true
			continue
		}
		filtered = append(filtered, m)
	}
	if !found {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到 marketplace: %s", safeName)}, nil
	}

	sm.state["marketplaces"] = filtered
	sm.saveState()

	// 删除本地缓存目录（对齐 Python: safeRmtree(repo_dir)）
	repoDir := filepath.Join(sm.marketplaceDir, safeName)
	if dirExists(repoDir) {
		_ = safeRmtree(repoDir)
	}

	return map[string]any{"success": true, "name": safeName}, nil
}

// HandleSkillsMarketplaceToggle 切换 marketplace 的 enabled 状态
// Python: SkillManager.handle_skills_marketplace_toggle(params)
func (sm *SkillManager) HandleSkillsMarketplaceToggle(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := toString(params["name"])
	enabled := toBool(params["enabled"])
	if name == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name"}, nil
	}

	safeName, err := safePathName(name, "marketplace")
	if err != nil {
		logRejectedName("skills.marketplace.toggle", "marketplace", name, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	marketplaces := sm.getMarketplaces()
	found := false
	for _, m := range marketplaces {
		if toString(m["name"]) == safeName {
			m["enabled"] = enabled
			found = true
			break
		}
	}
	if !found {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到 marketplace: %s", safeName)}, nil
	}

	sm.state["marketplaces"] = marketplaces
	// 操作成功后，更新 marketplace_last_updated（对齐 Python: _set_marketplace_last_updated）
	sm.setMarketplaceLastUpdated()
	sm.saveState()

	// 启用/禁用时处理本地缓存
	repoDir := filepath.Join(sm.marketplaceDir, safeName)
	if enabled {
		// 启用时：同步远程仓库（对齐 Python: git pull 或 git clone）
		if dirExists(repoDir) {
			_ = gitPull(ctx, repoDir)
		} else {
			// 查找 marketplace URL
			var repoURL string
			for _, m := range marketplaces {
				if toString(m["name"]) == safeName {
					repoURL = toString(m["url"])
					break
				}
			}
			if repoURL != "" {
				_ = gitClone(ctx, repoURL, repoDir)
			}
		}
	} else {
		// 禁用时：删除本地缓存（对齐 Python: safeRmtree）
		if dirExists(repoDir) {
			_ = safeRmtree(repoDir)
		}
	}

	return map[string]any{"success": true, "name": safeName, "enabled": enabled}, nil
}

// HandleSkillsSkillnetSearch 在线搜索 SkillNet 技能
// Python: SkillManager.handle_skills_skillnet_search(params)
func (sm *SkillManager) HandleSkillsSkillnetSearch(ctx context.Context, params map[string]any) (map[string]any, error) {
	// ⤵️ 回填: SkillNet 搜索尚未实现
	// 代理环境变量上下文（对齐 Python: _skillnet_network_context）
	restore := skillnetNetworkContext()
	defer restore()

	query := trimSpace(toString(params["q"]))
	if query == "" {
		return map[string]any{"success": false, "detail": "缺少参数: q"}, nil
	}

	// SkillNet 需要外部 API，后续补充
	return map[string]any{"success": false, "detail": errNotImplemented.Error()}, errNotImplemented
}

// HandleSkillsSkillnetInstall 从 SkillNet URL 异步安装
// Python: SkillManager.handle_skills_skillnet_install(params)
func (sm *SkillManager) HandleSkillsSkillnetInstall(ctx context.Context, params map[string]any) (map[string]any, error) {
	// 代理环境变量上下文（对齐 Python: _skillnet_network_context）
	restore := skillnetNetworkContext()
	defer restore()

	skillURL := trimSpace(toString(params["url"]))
	if skillURL == "" {
		return map[string]any{"success": false, "detail": "缺少参数: url"}, nil
	}

	installID := generateUUID()
	sm.mu.Lock()
	sm.skillnetInstallJobs[installID] = map[string]any{"status": "pending"}
	sm.mu.Unlock()

	// 异步设置 job 为 failed（对齐 Python: SkillNet 安装尚未实现）
	go func() {
		time.Sleep(100 * time.Millisecond) // 确保调用方获取到 pending 状态
		job := sm.GetInstallJob(installID)
		if job != nil {
			job["status"] = "failed"
			job["detail"] = "SkillNet 安装尚未实现 ⤵️"
			sm.SetSkillnetInstallJob(installID, job)
		}
	}()

	return map[string]any{
		"success":    true,
		"pending":    true,
		"install_id": installID,
	}, nil
}

// HandleSkillsSkillnetInstallStatus 查询 SkillNet 异步安装状态
// Python: SkillManager.handle_skills_skillnet_install_status(params)
func (sm *SkillManager) HandleSkillsSkillnetInstallStatus(ctx context.Context, params map[string]any) (map[string]any, error) {
	installID := trimSpace(toString(params["install_id"]))
	if installID == "" {
		return map[string]any{"success": false, "detail": "缺少参数: install_id"}, nil
	}

	sm.mu.RLock()
	job, ok := sm.skillnetInstallJobs[installID]
	sm.mu.RUnlock()

	if !ok {
		return map[string]any{
			"success":    false,
			"detail":     "安装会话已过期，请重新点击安装。",
			"detail_key": "skills.skillNet.errors.sessionExpired",
		}, nil
	}

	status := toString(job["status"])
	switch status {
	case "pending":
		return map[string]any{"success": true, "status": "pending"}, nil
	case "failed":
		out := map[string]any{
			"success": false,
			"status":  "failed",
			"detail":  toStringWithDefault(job["detail"], "安装失败"),
		}
		if v, ok := job["detail_key"]; ok {
			out["detail_key"] = v
		}
		if v, ok := job["detail_params"]; ok {
			out["detail_params"] = v
		}
		return out, nil
	default: // "done"
		return map[string]any{
			"success": true,
			"status":  "done",
			"skill":   job["skill"],
		}, nil
	}
}

// SetSkillnetInstallJob 设置 SkillNet 安装任务（测试辅助方法）
func (sm *SkillManager) SetSkillnetInstallJob(installID string, job map[string]any) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.skillnetInstallJobs[installID] = job
}

// GetInstallJob 获取指定安装任务（测试辅助方法）
func (sm *SkillManager) GetInstallJob(installID string) map[string]any {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	job, ok := sm.skillnetInstallJobs[installID]
	if !ok {
		return nil
	}
	// 返回副本以避免外部修改
	cp := make(map[string]any, len(job))
	for k, v := range job {
		cp[k] = v
	}
	return cp
}

// GetInstallJobIDs 获取所有安装任务 ID（测试辅助方法）
func (sm *SkillManager) GetInstallJobIDs() []string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	ids := make([]string, 0, len(sm.skillnetInstallJobs))
	for id := range sm.skillnetInstallJobs {
		ids = append(ids, id)
	}
	return ids
}

// HandleSkillsSkillnetEvaluate 使用 SkillNet 评估
// Python: SkillManager.handle_skills_skillnet_evaluate(params)
func (sm *SkillManager) HandleSkillsSkillnetEvaluate(ctx context.Context, params map[string]any) (map[string]any, error) {
	// ⤵️ 回填: SkillNet 评估尚未实现
	// 代理环境变量上下文（对齐 Python: _skillnet_network_context）
	restore := skillnetNetworkContext()
	defer restore()

	skillURL := trimSpace(toString(params["url"]))
	if skillURL == "" {
		return map[string]any{"success": false, "detail": "缺少参数: url"}, nil
	}
	return map[string]any{"success": false, "detail": errNotImplemented.Error()}, errNotImplemented
}

// HandleSkillsClawhubGetToken 获取 ClawHub CLI token（已掩码）
// Python: SkillManager.handle_skills_clawhub_get_token(params)
func (sm *SkillManager) HandleSkillsClawhubGetToken(ctx context.Context, params map[string]any) (map[string]any, error) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	token := sm.getClawhubToken()
	return map[string]any{
		"success":   true,
		"token":     maskClawhubToken(token),
		"has_token": token != "",
	}, nil
}

// HandleSkillsClawhubSetToken 设置 ClawHub CLI token
// Python: SkillManager.handle_skills_clawhub_set_token(params)
func (sm *SkillManager) HandleSkillsClawhubSetToken(ctx context.Context, params map[string]any) (map[string]any, error) {
	token := trimSpace(toString(params["token"]))

	sm.mu.Lock()
	defer sm.mu.Unlock()

	sm.SetClawhubToken(token)
	sm.saveState()

	return map[string]any{
		"success": true,
		"token":   maskClawhubToken(token),
	}, nil
}

// HandleSkillsClawhubSearch 从 ClawHub 搜索技能
// Python: SkillManager.handle_skills_clawhub_search(params)
func (sm *SkillManager) HandleSkillsClawhubSearch(ctx context.Context, params map[string]any) (map[string]any, error) {
	query := trimSpace(toString(params["q"]))
	if query == "" {
		return map[string]any{"success": false, "detail": "缺少参数: q"}, nil
	}

	token := sm.getClawhubToken()
	if token == "" {
		return map[string]any{"success": false, "detail": "ClawHub token 未配置", "detail_key": "skills.clawhub.errors.tokenNotConfigured"}, nil
	}

	limit := 10
	if v, ok := params["limit"]; ok {
		if n, err := strconv.Atoi(toString(v)); err == nil && n > 0 {
			limit = n
		}
	}

	// 构建请求 URL（支持环境变量覆盖）
	clawhubBaseURL := envString("CLAWHUB_BASE_URL", "https://clawhub.ai")
	reqURL, _ := url.Parse(clawhubBaseURL + "/api/v1/search")
	q := reqURL.Query()
	q.Set("q", query)
	q.Set("limit", strconv.Itoa(limit))
	reqURL.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	req.Header.Set("Authorization", "Bearer "+token)

	client := &http.Client{
		Transport: otelcommon.WrapTransport(http.DefaultTransport), Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return map[string]any{"success": false, "detail": "网络请求失败: " + err.Error(), "detail_key": "skills.clawhub.errors.searchFailed"}, nil
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return map[string]any{"success": false, "detail": fmt.Sprintf("ClawHub API 返回状态码: %d", resp.StatusCode), "detail_key": "skills.clawhub.errors.httpError"}, nil
	}

	var data map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return map[string]any{"success": false, "detail": "JSON 解析失败: " + err.Error(), "detail_key": "skills.clawhub.errors.searchFailed"}, nil
	}

	// 映射结果字段
	rawResults, ok := toSliceOfAny(data["results"])
	if !ok {
		return map[string]any{"success": true, "query": query, "count": 0, "skills": []map[string]any{}}, nil
	}

	var skills []map[string]any
	for _, item := range rawResults {
		if m, ok := item.(map[string]any); ok {
			skills = append(skills, map[string]any{
				"slug":         toString(m["slug"]),
				"display_name": toString(m["displayName"]),
				"summary":      toString(m["summary"]),
				"version":      toString(m["version"]),
				"updated_at":   m["updatedAt"],
			})
		}
	}

	return map[string]any{"success": true, "query": query, "count": len(skills), "skills": skills}, nil
}

// HandleSkillsClawhubDownload 从 ClawHub 下载并安装技能
// Python: SkillManager.handle_skills_clawhub_download(params)
func (sm *SkillManager) HandleSkillsClawhubDownload(ctx context.Context, params map[string]any) (map[string]any, error) {
	slug, err := safePathName(params["slug"], "skill")
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	token := sm.getClawhubToken()
	if token == "" {
		return map[string]any{"success": false, "detail": "ClawHub token 未配置", "detail_key": "skills.clawhub.errors.tokenNotConfigured"}, nil
	}

	force := toBoolWithDefault(params["force"], false)
	destDir := filepath.Join(sm.skillsDir, slug)
	if dirExists(destDir) && !force {
		return map[string]any{"success": false, "detail": fmt.Sprintf("技能 %s 已存在，使用 force=true 覆盖", slug)}, nil
	}

	// 构建请求 URL（支持环境变量覆盖）
	clawhubBaseURL := envString("CLAWHUB_BASE_URL", "https://clawhub.ai")
	reqURL, _ := url.Parse(clawhubBaseURL + "/api/v1/download")
	q := reqURL.Query()
	q.Set("slug", slug)
	if v := toString(params["version"]); v != "" {
		q.Set("version", v)
	}
	if v := toString(params["tag"]); v != "" {
		q.Set("tag", v)
	}
	reqURL.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	req.Header.Set("Authorization", "Bearer "+token)

	client := &http.Client{
		Transport: otelcommon.WrapTransport(http.DefaultTransport), Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return map[string]any{"success": false, "detail": "网络请求失败: " + err.Error()}, nil
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return map[string]any{"success": false, "detail": fmt.Sprintf("ClawHub API 返回状态码: %d", resp.StatusCode)}, nil
	}

	// 读取 ZIP 内容
	zipBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return map[string]any{"success": false, "detail": "读取响应失败: " + err.Error()}, nil
	}

	// 解压到临时目录
	tmpDir, err := os.MkdirTemp("", "jiuwenswarm_clawhub_")
	if err != nil {
		return map[string]any{"success": false, "detail": "创建临时目录失败: " + err.Error()}, nil
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if err := safeExtractZIPBytesToDir(zipBytes, tmpDir); err != nil {
		return map[string]any{"success": false, "detail": "ZIP 解压失败: " + err.Error()}, nil
	}

	// 定位 SKILL.md（递归搜索，对齐 Python _locate_skill_dir）
	skillDir := sm.locateSkillDir(tmpDir)
	if skillDir == "" {
		return map[string]any{"success": false, "detail": "下载内容不完整，未找到 SKILL.md"}, nil
	}
	skillFile := sm.tryFindSkillFile(skillDir)
	meta := sm.parseSkillMD(skillFile)
	if meta == nil {
		return map[string]any{"success": false, "detail": "无法解析下载的技能文件"}, nil
	}
	skillName := toString(meta["name"])
	if skillName == "" {
		skillName = slug
	}

	// 安装到 skillsDir
	finalDest := filepath.Join(sm.skillsDir, skillName)
	if dirExists(finalDest) {
		if force {
			_ = safeRmtree(finalDest)
		} else {
			return map[string]any{"success": false, "detail": fmt.Sprintf("技能 %s 已存在", skillName)}, nil
		}
	}
	// 定位 SKILL.md 所在的目录（可能是子目录）
	skillSrcDir := skillDir
	if err := copyDir(skillSrcDir, finalDest); err != nil {
		return map[string]any{"success": false, "detail": "安装失败: " + err.Error()}, nil
	}

	// 记录安装信息
	sm.mu.Lock()
	sm.addLocalSkill(map[string]any{
		"name":         skillName,
		"origin":       "clawhub:" + slug,
		"source":       "clawhub",
		"installed_at": time.Now().Format(time.RFC3339),
	})
	sm.AddInstalledPlugin(map[string]any{
		"name":         skillName,
		"marketplace":  "clawhub",
		"source":       "clawhub",
		"version":      toString(meta["version"]), // 从 SKILL.md meta 获取
		"commit":       "",                        // Python: 默认空
		"installed_at": time.Now().Format(time.RFC3339),
	})
	// saveState 已在 AddInstalledPlugin 内调用，此处不再冗余
	sm.mu.Unlock()

	sm.refreshAgentDataIndexes()

	return map[string]any{
		"success": true,
		"skill":   map[string]any{"name": skillName, "source": "clawhub"},
	}, nil
}

// HandleSkillsTeamSkillsHubInfo 查询 Team Skills Hub 技能版本详情
// Python: SkillManager.handle_skills_team_skills_hub_info(params)
func (sm *SkillManager) HandleSkillsTeamSkillsHubInfo(ctx context.Context, params map[string]any) (map[string]any, error) {
	assetID := trimSpace(toString(params["asset_id"]))
	if assetID == "" {
		return map[string]any{"success": false, "detail": "缺少参数: asset_id"}, nil
	}
	baseURL := trimSpace(toString(params["market_url"]))
	version := trimSpace(toString(params["version"]))
	if version == "" {
		return map[string]any{"success": false, "detail": "缺少参数: version"}, nil
	}

	queryParams := url.Values{}
	if version != "" {
		queryParams.Set("version", version)
	}

	data, err := sm.teamSkillsHubHTTPGet(ctx, "/api/v1/artifacts/"+assetID, queryParams, 0, baseURL)
	if err != nil {
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}
	return map[string]any{"success": true, "asset_id": assetID, "version": version, "data": data}, nil
}

// HandleSkillsTeamSkillsHubInit 初始化 TeamSkills 模板目录
// Python: SkillManager.handle_skills_team_skills_hub_init(params)
//
// path/output 只接受 skills 目录内的相对路径：这两个参数直接来自 web/TUI RPC，
// 旧实现 filepath.Join(output, name) 无边界校验，可让调用方在 /etc 等任意位置
// 创建目录树（实测 output="/etc" 会真的写出 /etc/s1）。
func (sm *SkillManager) HandleSkillsTeamSkillsHubInit(ctx context.Context, params map[string]any) (map[string]any, error) {
	nameRaw := trimSpace(toString(params["name"]))
	if nameRaw == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name"}, nil
	}
	name, err := safePathName(nameRaw, "skill")
	if err != nil {
		logRejectedName("skills.teamskillshub.init", "skill", nameRaw, err)
		return map[string]any{"success": false, "detail": err.Error()}, nil
	}

	// path 为主参数；output 为兼容别名，走同一套校验
	parentRaw := trimSpace(toString(params["path"]))
	if parentRaw == "" {
		parentRaw = trimSpace(toString(params["output"]))
	}

	skillType := strings.ToLower(trimSpace(toString(params["skill_type"])))
	if skillType == "" {
		skillType = strings.ToLower(trimSpace(toString(params["plugin_type"])))
	}
	if skillType == "" {
		skillType = strings.ToLower(trimSpace(toString(params["type"])))
	}
	if skillType == "" {
		skillType = "teamskills"
	}
	if skillType != "teamskills" && skillType != "skill" {
		return map[string]any{"success": false, "detail": "type 仅支持: teamskills 或 skill"}, nil
	}
	force := toBool(params["force"])

	// ── path 边界收敛：仅允许 skills 目录内的相对路径 ──
	parentDir := pathutil.ResolveSymlinksLenient(sm.skillsDir)
	if parentRaw != "" {
		if parentRaw == "~" || strings.HasPrefix(parentRaw, "~/") || strings.HasPrefix(parentRaw, `~\`) {
			return map[string]any{"success": false, "detail": "path 仅支持相对路径（限制在 skills 目录内）"}, nil
		}
		if filepath.IsAbs(parentRaw) || isWindowsAbsPath(parentRaw) {
			return map[string]any{"success": false, "detail": "path 仅支持相对路径（限制在 skills 目录内）"}, nil
		}
		parentDir = pathutil.ResolveSymlinksLenient(filepath.Join(sm.skillsDir, parentRaw))
	}
	skillsRoot := pathutil.ResolveSymlinksLenient(sm.skillsDir)
	if !pathutil.IsPathWithin(skillsRoot, parentDir) {
		return map[string]any{"success": false, "detail": "path 越界：仅允许在 skills 目录内创建"}, nil
	}
	if !dirExists(parentDir) {
		return map[string]any{"success": false, "detail": fmt.Sprintf("path 不是有效目录: %s", parentDir)}, nil
	}

	// target 双保险：name 已由 safePathName 归一，再确认拼出的路径仍在 skills 内
	dirPath := filepath.Join(parentDir, name)
	if !pathutil.IsPathWithin(skillsRoot, pathutil.ResolveSymlinksLenient(dirPath)) {
		return map[string]any{"success": false, "detail": "目标路径越界：仅允许在 skills 目录内创建"}, nil
	}

	// ── 已存在处理 ──
	if dirExists(dirPath) {
		if !force {
			return map[string]any{"success": false, "detail": fmt.Sprintf("目标目录非空: %s（如需覆盖请传 force=true）", dirPath)}, nil
		}
		if err := safeRmtree(dirPath); err != nil {
			return map[string]any{"success": false, "detail": "清理目标目录失败: " + err.Error()}, nil
		}
	}

	// 创建目录结构
	if err := os.MkdirAll(filepath.Join(dirPath, "tools"), 0o755); err != nil {
		return map[string]any{"success": false, "detail": "创建目录失败: " + err.Error()}, nil
	}
	if err := os.MkdirAll(filepath.Join(dirPath, "data"), 0o755); err != nil {
		return map[string]any{"success": false, "detail": "创建目录失败: " + err.Error()}, nil
	}

	// 写入 SKILL.md 骨架
	skillContent := buildSkillScaffold(name, skillType)
	if err := os.WriteFile(filepath.Join(dirPath, "SKILL.md"), []byte(skillContent), 0o644); err != nil {
		return map[string]any{"success": false, "detail": "写入 SKILL.md 失败: " + err.Error()}, nil
	}

	return map[string]any{"success": true, "path": dirPath}, nil
}

// HandleSkillsTeamSkillsHubValidate 校验 TeamSkills 目录结构与 SKILL.md 内容
// Python: SkillManager.handle_skills_team_skills_hub_validate(params)
func (sm *SkillManager) HandleSkillsTeamSkillsHubValidate(ctx context.Context, params map[string]any) (map[string]any, error) {
	dirPath := trimSpace(toString(params["path"]))
	if dirPath == "" {
		return map[string]any{"success": false, "detail": "缺少参数: path"}, nil
	}

	var errs []string
	if !dirExists(dirPath) {
		return map[string]any{"success": false, "detail": "目录不存在"}, nil
	}

	skillFile := sm.tryFindSkillFile(dirPath)
	if skillFile == "" {
		return map[string]any{"success": true, "valid": false, "errors": []string{"缺少 SKILL.md 文件"}}, nil
	}

	meta := sm.parseSkillMD(skillFile)
	if meta == nil {
		return map[string]any{"success": true, "valid": false, "errors": []string{"SKILL.md 解析失败"}}, nil
	}

	if toString(meta["name"]) == "" {
		errs = append(errs, "SKILL.md 缺少 name 字段")
	}
	if toString(meta["description"]) == "" {
		errs = append(errs, "SKILL.md 缺少 description 字段")
	}

	// skill_type 判断 + teamskills roles 校验（对齐 Python: handle_skills_team_skills_hub_validate）
	skillType := strings.ToLower(trimSpace(toString(params["skill_type"])))
	if skillType == "" {
		skillType = strings.ToLower(trimSpace(toString(params["plugin_type"])))
	}
	if skillType == "" {
		skillType = strings.ToLower(trimSpace(toString(params["type"])))
	}
	if skillType != "teamskills" && skillType != "skill" {
		// 推断 skill_type（对齐 Python: kind=="team-skill" → teamskills）
		if strings.ToLower(trimSpace(toString(meta["kind"]))) == "team-skill" {
			skillType = "teamskills"
		} else {
			skillType = "skill"
		}
	}

	if skillType == "teamskills" {
		// roles 完整校验（对齐 Python: frontmatter roles 必须是非空列表，至少 2 项有效 id）
		roles, _ := meta["roles"].([]any)
		if len(roles) == 0 {
			errs = append(errs, "frontmatter `roles` must be a non-empty list")
		} else {
			var roleIDs []string
			for i, role := range roles {
				roleMap, ok := role.(map[string]any)
				if !ok {
					errs = append(errs, fmt.Sprintf("roles[%d] must be an object", i))
					continue
				}
				roleID := trimSpace(toString(roleMap["id"]))
				if roleID == "" {
					errs = append(errs, fmt.Sprintf("roles[%d] missing required field `id`", i))
					continue
				}
				roleIDs = append(roleIDs, roleID)
			}
			if len(roleIDs) < 2 {
				errs = append(errs, "frontmatter `roles` must list at least 2 entries with valid `id`")
			} else {
				// 检查重复 id
				seen := make(map[string]bool)
				for _, id := range roleIDs {
					if seen[id] {
						errs = append(errs, "frontmatter `roles` must not repeat the same `id`")
						break
					}
					seen[id] = true
				}
			}
		}
	}

	if len(errs) > 0 {
		detail := "校验失败"
		if skillType == "teamskills" {
			detail = "TeamSkills roles 校验失败"
		}
		return map[string]any{"success": false, "detail": detail, "errors": errs}, nil
	}
	return map[string]any{
		"success":    true,
		"path":       dirPath,
		"skill_file": skillFile,
		"skill_type": skillType,
		"name":       trimSpace(toString(meta["name"])),
		"warnings":   []string{},
	}, nil
}

// HandleSkillsTeamSkillsHubPack 将 TeamSkills 目录打包为 zip
// Python: SkillManager.handle_skills_team_skills_hub_pack(params)
func (sm *SkillManager) HandleSkillsTeamSkillsHubPack(ctx context.Context, params map[string]any) (map[string]any, error) {
	dirPath := trimSpace(toString(params["path"]))
	if dirPath == "" {
		return map[string]any{"success": false, "detail": "缺少参数: path"}, nil
	}
	if !dirExists(dirPath) {
		return map[string]any{"success": false, "detail": "目录不存在"}, nil
	}

	output := trimSpace(toString(params["output"]))
	if output == "" {
		output = dirPath + ".zip"
	}

	// 排除的目录
	excludeDirs := map[string]bool{".git": true, "__pycache__": true, "node_modules": true}

	outFile, err := os.Create(output)
	if err != nil {
		return map[string]any{"success": false, "detail": "创建 ZIP 文件失败: " + err.Error()}, nil
	}
	defer func() { _ = outFile.Close() }()

	zipWriter := zip.NewWriter(outFile)
	err = filepath.Walk(dirPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dirPath, path)
		if rel == "." {
			return nil
		}
		// 检查排除目录
		parts := strings.Split(rel, string(filepath.Separator))
		for _, p := range parts {
			if excludeDirs[p] {
				if info.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if info.IsDir() {
			return nil
		}
		w, err := zipWriter.Create(rel)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	})
	_ = zipWriter.Close()
	_ = outFile.Close()

	if err != nil {
		return map[string]any{"success": false, "detail": "打包失败: " + err.Error()}, nil
	}

	fi, _ := os.Stat(output)
	var size int64
	if fi != nil {
		size = fi.Size()
	}
	return map[string]any{"success": true, "zip_path": output, "size": size}, nil
}

// HandleSkillsTeamSkillsHubSearch 从 Team Skills Hub 搜索技能
// Python: SkillManager.handle_skills_team_skills_hub_search(params)
func (sm *SkillManager) HandleSkillsTeamSkillsHubSearch(ctx context.Context, params map[string]any) (map[string]any, error) {
	query := trimSpace(toString(params["q"]))
	baseURL := trimSpace(toString(params["market_url"]))

	// 构建查询参数
	queryParams := url.Values{}
	if query != "" {
		queryParams.Set("search_keyword", query)
	}
	if v := trimSpace(toString(params["search_asset_id"])); v != "" {
		queryParams.Set("asset_id", v)
	}
	if v := trimSpace(toString(params["search_asset_type"])); v != "" {
		queryParams.Set("asset_type", v)
	}
	if v := trimSpace(toString(params["search_publisher_id"])); v != "" {
		queryParams.Set("publisher_id", v)
	}
	if v := trimSpace(toString(params["skill_type"])); v != "" {
		queryParams.Set("plugin_type", v)
	} else if v := trimSpace(toString(params["plugin_type"])); v != "" {
		queryParams.Set("plugin_type", v)
	}
	if v := trimSpace(toString(params["author"])); v != "" {
		queryParams.Set("publisher_name", v)
	}
	if v := trimSpace(toString(params["order_by"])); v != "" {
		queryParams.Set("order_by", v)
	} else {
		queryParams.Set("order_by", "install_count")
	}
	if v, ok := params["desc"]; ok {
		queryParams.Set("desc", toString(v))
	} else {
		queryParams.Set("desc", "true")
	}

	// 分页参数
	pageSize := 20
	if v, ok := params["limit"]; ok {
		if n, err := strconv.Atoi(toString(v)); err == nil && n > 0 && n <= 100 {
			pageSize = n
		}
	} else if v, ok := params["page_size"]; ok {
		if n, err := strconv.Atoi(toString(v)); err == nil && n > 0 && n <= 100 {
			pageSize = n
		}
	}
	queryParams.Set("page_size", strconv.Itoa(pageSize))

	if v := trimSpace(toString(params["page"])); v != "" {
		queryParams.Set("page", v)
	} else {
		queryParams.Set("page", "1")
	}

	data, err := sm.teamSkillsHubHTTPGet(ctx, "/api/v1/plugins", queryParams, 0, baseURL)
	if err != nil {
		// 对齐 Python: except 分支返回 detail + detail_key
		return map[string]any{
			"success":    false,
			"detail":     truncateDetailRunes(err.Error(), teamSkillsHubDetailMaxRunes),
			"detail_key": teamSkillsHubSearchFailedKey,
		}, nil
	}

	// 映射结果字段
	rawItems, ok := toSliceOfAny(data["items"])
	if !ok {
		return map[string]any{"success": true, "query": query, "count": 0, "skills": []map[string]any{}}, nil
	}

	var skills []map[string]any
	for _, item := range rawItems {
		if m, ok := item.(map[string]any); ok {
			assetID := toString(m["asset_id"])
			name := toString(m["name"])
			if name == "" {
				name = assetID
			}
			displayName := toString(m["display_name"])
			if displayName == "" {
				displayName = name
			}
			skills = append(skills, map[string]any{
				"asset_id":     assetID,
				"name":         name,
				"display_name": displayName,
				"summary":      toString(m["short_desc"]),
				"version":      toString(m["latest_version"]),
				"updated_at":   m["update_time"],
			})
		}
	}

	return map[string]any{"success": true, "query": query, "count": len(skills), "skills": skills}, nil
}

// HandleSkillsTeamSkillsHubInstall 从 Team Skills Hub 安装技能
// Python: SkillManager.handle_skills_team_skills_hub_install(params)
func (sm *SkillManager) HandleSkillsTeamSkillsHubInstall(ctx context.Context, params map[string]any) (map[string]any, error) {
	assetID := trimSpace(toString(params["asset_id"]))
	if assetID == "" {
		return map[string]any{"success": false, "detail": "缺少参数: asset_id"}, nil
	}

	baseURL := trimSpace(toString(params["market_url"]))
	force := toBoolWithDefault(params["force"], false)
	version := trimSpace(toString(params["version"]))
	output := trimSpace(toString(params["output"]))

	// 获取 artifact 元数据
	queryParams := url.Values{}
	if version != "" {
		queryParams.Set("version", version)
	}
	data, err := sm.teamSkillsHubHTTPGet(ctx, "/api/v1/artifacts/"+assetID, queryParams, 0, baseURL)
	if err != nil {
		return installFailedResult("获取 artifact 元数据失败: " + err.Error()), nil
	}

	downloadURL := toString(data["download_url"])
	checksumSHA256 := toString(data["checksum_sha256"])

	if downloadURL == "" {
		return map[string]any{"success": false, "detail": "marketplace 未返回 download_url"}, nil
	}

	// 白名单校验
	if err := sm.assertTeamSkillsHubDownloadURLAllowed(downloadURL); err != nil {
		return installFailedResult("下载 URL 校验失败: " + err.Error()), nil
	}

	// 下载并校验
	zipBytes, err := sm.downloadZipAndVerify(ctx, downloadURL, checksumSHA256)
	if err != nil {
		return installFailedResult("下载校验失败: " + err.Error()), nil
	}

	// 解压到临时目录
	tmpDir, err := os.MkdirTemp("", "jiuwenswarm_team_skills_hub_")
	if err != nil {
		return map[string]any{"success": false, "detail": "创建临时目录失败: " + err.Error()}, nil
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if err := safeExtractZIPBytesToDir(zipBytes, tmpDir); err != nil {
		return installFailedResult("ZIP 解压失败: " + err.Error()), nil
	}

	// 定位 SKILL.md（递归搜索，对齐 Python _locate_skill_dir）
	skillDir := sm.locateSkillDir(tmpDir)
	if skillDir == "" {
		return map[string]any{"success": false, "detail": "ZIP 中未找到 SKILL.md"}, nil
	}
	skillFile := sm.tryFindSkillFile(skillDir)
	meta := sm.parseSkillMD(skillFile)
	if meta == nil {
		return map[string]any{"success": false, "detail": "SKILL.md 解析失败"}, nil
	}
	skillName := toString(meta["name"])
	if skillName == "" {
		skillName = assetID
	}
	productVersion := strings.TrimSpace(toString(data["version"]))
	if productVersion == "" {
		productVersion = strings.TrimSpace(toString(meta["version"]))
	}
	if productVersion == "" {
		return map[string]any{
			"success":    false,
			"detail":     "marketplace 未返回可用版本号",
			"detail_key": "skills.teamskillshub.errors.installFailed",
		}, nil
	}

	// 安装到目标目录
	var finalDest string
	if output != "" {
		finalDest = filepath.Join(output, skillName)
	} else {
		finalDest = filepath.Join(sm.skillsDir, skillName)
	}
	if dirExists(finalDest) && !force {
		// 对齐 Python: f"技能 {skill_name} 已安装"（普通返回，不带 detail_key）
		return map[string]any{"success": false, "detail": fmt.Sprintf("技能 %s 已安装", skillName)}, nil
	}
	if dirExists(finalDest) {
		_ = safeRmtree(finalDest)
	}
	if err := sm.writeTeamSkillsHubFirstCopy(skillDir, finalDest, assetID, productVersion); err != nil {
		return installFailedResult("安装失败: " + err.Error()), nil
	}

	// 记录安装信息（非自定义 output 时）
	if output == "" {
		sm.mu.Lock()
		sm.addLocalSkill(map[string]any{
			"name":         skillName,
			"origin":       "teamskillshub:" + assetID,
			"source":       "teamskillshub",
			"installed_at": time.Now().Format(time.RFC3339),
		})
		sm.AddInstalledPlugin(map[string]any{
			"name":         skillName,
			"marketplace":  "teamskillshub",
			"version":      productVersion, // 来自 artifact/meta 的产品版本
			"commit":       "",             // TeamSkillsHub 安装无 git commit
			"source":       "teamskillshub",
			"installed_at": time.Now().Format(time.RFC3339),
		})
		// saveState 已在 AddInstalledPlugin 内调用，此处不再冗余
		sm.mu.Unlock()
		sm.refreshAgentDataIndexes()
	}

	return map[string]any{
		"success": true,
		"skill":   map[string]any{"name": skillName, "source": "teamskillshub", "asset_id": assetID, "path": finalDest},
	}, nil
}

// HandleSkillsTeamSkillsHubPublish 发布 TeamSkills
// Python: SkillManager.handle_skills_team_skills_hub_publish(params)
//
// 步骤（对齐 Python: _prepare_teamskills_publish_zip 规范化后上传）：
//  1. 认证校验（token 或 system_token，二选一）
//  2. 从 path/file 构建 plugin.yaml + 规范化 ZIP
//  3. 计算 SHA256 校验和
//  4. 上传到 TeamSkills Hub
func (sm *SkillManager) HandleSkillsTeamSkillsHubPublish(ctx context.Context, params map[string]any) (map[string]any, error) {
	// 认证（对齐 Python: _resolve_teamskills_hub_auth）
	auth, authErr := resolveTeamSkillsHubAuth(params)
	if authErr != "" {
		return map[string]any{"success": false, "detail": authErr}, nil
	}

	pluginVersion := trimSpace(toString(params["version"]))
	if pluginVersion == "" {
		return map[string]any{"success": false, "detail": "缺少参数: version"}, nil
	}

	pluginID := trimSpace(toString(params["skill_id"]))
	versionDesc := trimSpace(toString(params["version_desc"]))
	force := toBool(params["force"])

	pathRaw := trimSpace(toString(params["path"]))
	fileRaw := trimSpace(toString(params["file"]))
	if pathRaw == "" && fileRaw == "" {
		return map[string]any{"success": false, "detail": "缺少参数: path 或 file"}, nil
	}

	// 构建规范化 ZIP（对齐 Python: _prepare_teamskills_publish_zip）
	zipData, checksumSHA256, err := buildTeamskillsPublishZipFromPath(pathRaw, fileRaw, pluginVersion)
	if err != nil {
		return map[string]any{"success": false, "detail": "构建发布 ZIP 失败: " + err.Error()}, nil
	}

	baseURL := trimSpace(toString(params["market_url"]))
	if baseURL == "" {
		baseURL = envString(teamSkillsHubBaseURLEnv, teamSkillsHubDefaultBaseURL)
	}

	// 构建 multipart/form-data 上传
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", "teamskills_publish_normalized.zip")
	if err != nil {
		return map[string]any{"success": false, "detail": "构建上传请求失败: " + err.Error()}, nil
	}
	if _, err := part.Write(zipData); err != nil {
		return map[string]any{"success": false, "detail": "写入上传数据失败: " + err.Error()}, nil
	}

	// 补全 form 字段（对齐 Python: _teamskills_hub_publish_request data 参数）
	_ = writer.WriteField("force", fmt.Sprintf("%t", force))
	_ = writer.WriteField("version_desc", versionDesc)
	_ = writer.WriteField("plugin_version", pluginVersion)
	if pluginID != "" {
		_ = writer.WriteField("plugin_id", pluginID)
	}

	_ = writer.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/plugins", body)
	if err != nil {
		return map[string]any{"success": false, "detail": "构建请求失败: " + err.Error()}, nil
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-Checksum-SHA256", checksumSHA256)

	// 设置认证头（对齐 Python: _teamskills_hub_publish_request headers）
	if token, ok := auth["system_token"]; ok {
		req.Header.Set("X-System-Token", token)
	} else if token, ok := auth["token"]; ok {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	client := &http.Client{
		Transport: otelcommon.WrapTransport(http.DefaultTransport), Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return map[string]any{"success": false, "detail": "上传失败: " + err.Error()}, nil
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return map[string]any{"success": false, "detail": fmt.Sprintf("API 返回状态码: %d", resp.StatusCode)}, nil
	}

	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return map[string]any{"success": false, "detail": "JSON 解析失败: " + err.Error()}, nil
	}

	// 对齐 Python: 返回 skill_id、name、version
	var responseData map[string]any
	if d, ok := result["data"].(map[string]any); ok {
		responseData = d
	}
	skillID := toString(responseData["asset_id"])
	if skillID == "" {
		skillID = toString(responseData["plugin_id"])
	}
	if skillID == "" {
		skillID = pluginID
	}
	name := toString(responseData["name"])
	version := toString(responseData["version"])
	if version == "" {
		version = pluginVersion
	}

	return map[string]any{"success": true, "skill_id": skillID, "name": name, "version": version, "checksum_sha256": checksumSHA256}, nil
}

// HandleSkillsTeamSkillsHubDelete 删除 TeamSkills
// Python: SkillManager.handle_skills_team_skills_hub_delete(params)
func (sm *SkillManager) HandleSkillsTeamSkillsHubDelete(ctx context.Context, params map[string]any) (map[string]any, error) {
	skillID := trimSpace(toString(params["skill_id"]))
	if skillID == "" {
		return map[string]any{"success": false, "detail": "缺少参数: skill_id"}, nil
	}

	// 认证（对齐 Python: _resolve_teamskills_hub_auth）
	auth, authErr := resolveTeamSkillsHubAuth(params)
	if authErr != "" {
		return map[string]any{"success": false, "detail": authErr}, nil
	}

	version := trimSpace(toString(params["version"]))
	if version == "" {
		version = "all"
	}

	baseURL := trimSpace(toString(params["market_url"]))
	if baseURL == "" {
		baseURL = envString(teamSkillsHubBaseURLEnv, teamSkillsHubDefaultBaseURL)
	}

	reqURL := baseURL + "/api/v1/plugins/" + url.PathEscape(skillID) + "/versions/" + url.PathEscape(version)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, reqURL, nil)
	if err != nil {
		return map[string]any{"success": false, "detail": "构建请求失败: " + err.Error()}, nil
	}

	// 设置认证头（对齐 Python: _teamskills_hub_delete_request）
	if token, ok := auth["system_token"]; ok {
		req.Header.Set("X-System-Token", token)
	} else if token, ok := auth["token"]; ok {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	client := &http.Client{
		Transport: otelcommon.WrapTransport(http.DefaultTransport), Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return map[string]any{"success": false, "detail": "删除失败: " + err.Error()}, nil
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return map[string]any{"success": false, "detail": fmt.Sprintf("API 返回状态码: %d", resp.StatusCode)}, nil
	}

	return map[string]any{"success": true, "skill_id": skillID, "version": version}, nil
}

// HandlePluginsList 列出已安装的插件
// Python: SkillManager.handle_plugins_list(params) → 同 handle_skills_installed
func (sm *SkillManager) HandlePluginsList(ctx context.Context, params map[string]any) (map[string]any, error) {
	return sm.HandleSkillsInstalled(ctx, params)
}

// HandlePluginsInstall 安装插件
// Python: SkillManager.handle_plugins_install(params)
func (sm *SkillManager) HandlePluginsInstall(ctx context.Context, params map[string]any) (map[string]any, error) {
	return sm.HandleSkillsInstall(ctx, params)
}

// HandlePluginsUninstall 卸载插件
// Python: SkillManager.handle_plugins_uninstall(params)
func (sm *SkillManager) HandlePluginsUninstall(ctx context.Context, params map[string]any) (map[string]any, error) {
	return sm.HandleSkillsUninstall(ctx, params)
}

// HandlePluginsEnable 启用插件
// Python: handle_plugins_enable(params) (skill_manager.py L3809-3818)
func (sm *SkillManager) HandlePluginsEnable(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := toString(params["name"])
	if name == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name"}, nil
	}
	sm.mu.Lock()
	ok := sm.setPluginEnabled(name, true)
	sm.mu.Unlock()
	if !ok {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到插件: %s", name)}, nil
	}
	return map[string]any{"success": true, "detail": fmt.Sprintf("插件 %s 已启用，请执行 /reload-plugins 使其生效", name)}, nil
}

// HandlePluginsDisable 禁用插件
// Python: handle_plugins_disable(params) (skill_manager.py L3820-3829)
func (sm *SkillManager) HandlePluginsDisable(ctx context.Context, params map[string]any) (map[string]any, error) {
	name := toString(params["name"])
	if name == "" {
		return map[string]any{"success": false, "detail": "缺少参数: name"}, nil
	}
	sm.mu.Lock()
	ok := sm.setPluginEnabled(name, false)
	sm.mu.Unlock()
	if !ok {
		return map[string]any{"success": false, "detail": fmt.Sprintf("未找到插件: %s", name)}, nil
	}
	return map[string]any{"success": true, "detail": fmt.Sprintf("插件 %s 已禁用，请执行 /reload-plugins 使其生效", name)}, nil
}

// HandlePluginsReload 重载插件：根据 enabled 状态物理移动技能目录，然后统计摘要。
// Python: handle_plugins_reload(params) (skill_manager.py L3504-3553)
func (sm *SkillManager) HandlePluginsReload(ctx context.Context, params map[string]any) (map[string]any, error) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	// 规范化所有插件记录
	allPlugins := sm.GetInstalledPlugins()
	for _, p := range allPlugins {
		sm.normalizePlugin(p)
	}
	sm.saveState()

	// 根据 enabled 状态物理移动技能目录
	disabledCache := filepath.Join(sm.skillsDir, "_disabled_plugins")

	for _, p := range allPlugins {
		name := toString(p["name"])
		if name == "" {
			continue
		}
		skillDir := filepath.Join(sm.skillsDir, name)
		cachedDir := filepath.Join(disabledCache, name)

		enabled := true
		if v, ok := p["enabled"]; ok {
			if b, ok := v.(bool); ok {
				enabled = b
			}
		}

		if enabled {
			// 启用状态：从 disabled 缓存恢复
			cachedInfo, _ := os.Stat(cachedDir)
			skillInfo, _ := os.Stat(skillDir)
			if cachedInfo != nil && skillInfo == nil {
				_ = os.MkdirAll(disabledCache, 0o755)
				_ = os.Rename(cachedDir, skillDir)
			}
		} else {
			// 禁用状态：移动到 disabled 缓存
			skillInfo, _ := os.Stat(skillDir)
			if skillInfo != nil {
				_ = os.MkdirAll(disabledCache, 0o755)
				cachedInfo, _ := os.Stat(cachedDir)
				if cachedInfo != nil {
					_ = os.RemoveAll(cachedDir)
				}
				_ = os.Rename(skillDir, cachedDir)
			}
		}
	}

	sm.refreshAgentDataIndexes()

	// 统计
	var enabledPlugins, disabledPlugins []map[string]any
	for _, p := range allPlugins {
		enabled := true
		if v, ok := p["enabled"]; ok {
			if b, ok := v.(bool); ok {
				enabled = b
			}
		}
		if enabled {
			enabledPlugins = append(enabledPlugins, p)
		} else {
			disabledPlugins = append(disabledPlugins, p)
		}
	}

	totalSkills := 0
	for _, p := range enabledPlugins {
		skills, _ := p["skills"].([]any)
		if len(skills) == 0 {
			if p["name"] != nil {
				skills = []any{p["name"]}
			}
		}
		totalSkills += len(skills)
	}

	result := map[string]any{
		"success":        true,
		"plugins_count":  len(enabledPlugins),
		"disabled_count": len(disabledPlugins),
		"skills_count":   totalSkills,
		"detail":         fmt.Sprintf("Reloaded: %d plugins · %d skills", len(enabledPlugins), totalSkills),
	}
	if len(disabledPlugins) > 0 {
		result["detail"] = fmt.Sprintf("Reloaded: %d plugins · %d skills (%d disabled)",
			len(enabledPlugins), totalSkills, len(disabledPlugins))
	}

	return result, nil
}

// GetInstalledPlugins 获取已安装插件列表
// Python: SkillManager._get_installed_plugins()
func (sm *SkillManager) GetInstalledPlugins() []map[string]any {
	raw, ok := sm.state["installed_plugins"]
	if !ok {
		return nil
	}
	// normalizeState 后 state 中 installed_plugins 类型为 []map[string]any
	return anySliceToMapSlice(raw)
}

// AddInstalledPlugin 添加已安装插件记录
// Python: SkillManager._add_installed_plugin(plugin)
func (sm *SkillManager) AddInstalledPlugin(plugin map[string]any) {
	// Python: plugin = self._normalize_plugin(plugin) — 补全 enabled=True
	plugin = sm.normalizePlugin(plugin)
	plugins := sm.GetInstalledPlugins()
	// 如果已存在同名插件，替换
	name := toString(plugin["name"])
	for i, p := range plugins {
		if toString(p["name"]) == name {
			plugins[i] = plugin
			sm.state["installed_plugins"] = plugins
			// Python: self._save_state()
			sm.saveState()
			return
		}
	}
	plugins = append(plugins, plugin)
	sm.state["installed_plugins"] = plugins
	// Python: self._save_state()
	sm.saveState()
}

// AddLocalSkill 添加本地技能记录（外部接口，自带锁保护）
func (sm *SkillManager) AddLocalSkill(skill map[string]any) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.addLocalSkill(skill)
}

// GetLocalSkills 返回本地技能列表
// Python: SkillManager.get_local_skills()
func (sm *SkillManager) GetLocalSkills() []map[string]any {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	raw, ok := sm.state["local_skills"]
	if !ok {
		return []map[string]any{}
	}
	result := anySliceToMapSlice(raw)
	if result == nil {
		return []map[string]any{}
	}
	return result
}

// SetClawhubToken 设置 ClawHub token
// Python: SkillManager._set_clawhub_token(token)
// SetClawhubToken 设置 ClawHub CLI token。
// Python: state.setdefault("clawhub", {})["token"] = token
func (sm *SkillManager) SetClawhubToken(token string) {
	clawhub, ok := sm.state["clawhub"].(map[string]any)
	if !ok {
		clawhub = make(map[string]any)
		sm.state["clawhub"] = clawhub
	}
	clawhub["token"] = strings.TrimSpace(token)
	sm.saveState()
}

// GetSkillMeta 从本地技能目录读取解析后的 SKILL.md 元数据
// Python: SkillManager.get_skill_meta(skill_name)
func (sm *SkillManager) GetSkillMeta(name string) map[string]any {
	skillDir := sm.resolveLocalSkillDir(name)
	if skillDir == "" {
		return nil
	}
	skillFile := sm.tryFindSkillFile(skillDir)
	if skillFile == "" {
		return nil
	}
	meta := sm.parseSkillMD(skillFile)
	if meta == nil {
		return nil
	}
	meta["skill_dir"] = skillDir
	meta["skill_file"] = skillFile
	return meta
}

// IsBuiltinSkill 判断技能是否为内置技能。
// Python: SkillManager.is_builtin_skill(skill_name) (skill_manager.py:9599)
//
// 与内部 isBuiltinSkill 同一语义（skillsDir/<name> 与 builtinDir/<name> 指向同一实体），
// 此处只做参数取值，判定逻辑收敛到一处。
func (sm *SkillManager) IsBuiltinSkill(name string) bool {
	if name == "" {
		return false
	}
	builtinDir := getBuiltinSkillsDir()
	if builtinDir == "" {
		return false
	}
	isBuiltin, _ := sm.isBuiltinSkill(name, builtinDir)
	return isBuiltin
}

// GetSkillEnabled 读取技能的 enabled 标志，默认为 true（向后兼容）。
// Python: SkillManager.get_skill_enabled(skill_name)
func (sm *SkillManager) GetSkillEnabled(name string) bool {
	return GetSkillEnabled(sm.state, name)
}

// SetSkillEnabled 将技能的 enabled 标志持久化到 state 中。
// Python: set_skill_enabled 修改后立即 _save_state()
func (sm *SkillManager) SetSkillEnabled(name string, enabled bool) {
	SetSkillEnabled(sm.state, name, enabled)
	sm.saveState()
}

// ReloadState 从 skills_state.json 重新加载内存状态。
// Python: SkillManager.reload_state（skill_manager.py）：__init__ 加载一次
// 之后内存缓存；外部流程（如 MCP 连接器经独立 SkillManager 实例写
// skill_configs）落盘后本实例的 state 仍是旧值——检索现查禁用名单前调本
// 方法重载，保证磁盘最新值生效。
func (sm *SkillManager) ReloadState() {
	sm.state = sm.loadState()
}

// McpSkillsDirs 待扫描的 MCP 捆绑技能目录。
// Python: SkillManager._mcp_skills_dirs（skill_manager.py:9341-9352，静态
// 方法→Go 挂 manager 的包级委托）：state.json 连接记录逐个取
// <workspace>/mcp/skills/<name>/，磁盘存在才返回。Go 包级委托到 mcp 状态存储。
func (sm *SkillManager) McpSkillsDirs() []map[string]string {
	return mcpstate.ConnectedMcpSkillDirs()
}

// ListDisabledSkills 从 skill_configs 中返回已禁用的技能名称列表（排序）。
// Python: SkillManager.list_disabled_skills()
func (sm *SkillManager) ListDisabledSkills() []string {
	base := ListDisabledSkills(sm.state)
	base = append(base, sm.unavailableSkillpacks()...)
	return sortedUniqueStrings(base)
}

// ListExecutionDisabledSkills 返回当前已安装的已禁用技能名称列表。
// Python: SkillManager.list_execution_disabled_skills()
func (sm *SkillManager) ListExecutionDisabledSkills() []string {
	base := ListExecutionDisabledSkills(sm.state)
	base = append(base, sm.unavailableSkillpacks()...)
	return sortedUniqueStrings(base)
}

// HandleSkillsImportUpload 导入浏览器上传的本地 zip 技能包。
// Python: SkillManager.handle_skills_import_upload(params)（skill_manager.py:5178）。
// 仅接受 .zip；overwrite=false 且同名已存在时返回 SKILL_ALREADY_EXISTS。
func (sm *SkillManager) HandleSkillsImportUpload(ctx context.Context, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	pathStr := toString(params["path"])
	overwrite := parseSkillOverwrite(params["overwrite"])
	if pathStr == "" {
		return skillUploadFailure(skillErrInvalidPkg, "缺少上传文件 path")
	}

	src := pathStr
	abs, err := filepath.Abs(src)
	if err != nil {
		return skillUploadFailure(skillErrInvalidPkg, "上传文件不存在: "+pathStr)
	}
	if resolved, resErr := filepath.EvalSymlinks(abs); resErr == nil {
		abs = resolved
	}
	if !fileExists(abs) {
		return skillUploadFailure(skillErrInvalidPkg, "上传文件不存在: "+pathStr)
	}
	nameLower := strings.ToLower(filepath.Base(abs))
	if strings.HasSuffix(nameLower, ".skill") || strings.HasSuffix(nameLower, ".skill.zip") {
		return skillUploadFailure(skillErrInvalidPkg, "仅接受 .zip 文件")
	}
	if !strings.HasSuffix(nameLower, ".zip") {
		return skillUploadFailure(skillErrInvalidPkg, "仅接受 .zip 文件")
	}

	if info, statErr := os.Stat(abs); statErr != nil {
		return skillUploadFailure(skillErrInvalidPkg, "上传文件不存在: "+pathStr)
	} else if info.Size() > skillZipMaxUploadBytes {
		return skillUploadFailure(skillErrFileTooLarge,
			fmt.Sprintf("上传包超过限制（%d 字节）", skillZipMaxUploadBytes))
	}

	// 对齐 Python: tempfile.TemporaryDirectory(prefix="jiuwenswarm_import_upload_")
	tmpDir, err := os.MkdirTemp("", "jiuwenswarm_import_upload_")
	if err != nil {
		return skillUploadFailure(skillErrInvalidPkg, "创建导入临时目录失败: "+err.Error())
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if err := extractZIP(abs, tmpDir); err != nil {
		return skillUploadFailure(skillErrInvalidPkg, "解压上传包失败: "+err.Error())
	}

	// 对齐 Python: _extract_skill_package_file + _assert_skill_package_safe——
	// zip 根可能是技能目录本身（SKILL.md 在包内一级），向下定位含 SKILL.md 的目录。
	skillDir := findSkillMDPath(tmpDir)
	if skillDir == "" {
		return skillUploadFailure(skillErrInvalidPkg, "包内未找到 SKILL.md，不是有效 Skill 包")
	}
	if _, errAssert := sm.assertSkillPackageSafe(skillDir, false, false); errAssert != nil {
		code := skillErrInvalidPkg
		var rpcErr *RPCError
		if errors.As(errAssert, &rpcErr) && rpcErr.Code != "" {
			code = rpcErr.Code
		}
		return skillUploadFailure(code, errAssert.Error())
	}

	// 对齐 Python: _install_imported_skill_dir(force=overwrite, origin="file-api:upload",
	// conflict_code=SKILL_ALREADY_EXISTS)——目录导入语义与 import_local 目录分支一致。
	mdPath := sm.tryFindSkillFile(skillDir)
	meta := sm.parseSkillMD(mdPath)
	rawSkillName := toString(meta["name"])
	safeSkillName, err := safePathName(rawSkillName, "skill")
	if err != nil {
		logRejectedName("skills.import_upload", "skill", rawSkillName, err)
		return skillUploadFailure(skillErrInvalidPkg, err.Error())
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()
	dest, err := safeChildPath(sm.skillsDir, safeSkillName, "skill")
	if err != nil {
		return skillUploadFailure(skillErrInvalidPkg, err.Error())
	}
	if dirExists(dest) && !overwrite {
		return skillUploadFailure(skillErrAlreadyExists,
			fmt.Sprintf("skill %s 已存在，需确认覆盖", safeSkillName))
	}
	if dirExists(dest) {
		if err := safeRmtree(dest); err != nil {
			logger.Warn(logComponent).Err(err).Str("path", dest).Msg("failed to remove existing skill directory")
			return skillUploadFailure(skillErrInvalidPkg, "覆盖旧目录失败: "+err.Error())
		}
	}
	if err := copyDir(skillDir, dest); err != nil {
		return skillUploadFailure(skillErrInvalidPkg, "导入失败: "+err.Error())
	}

	sm.addLocalSkill(map[string]any{
		"name":         safeSkillName,
		"origin":       "file-api:upload",
		"source":       "local",
		"installed_at": time.Now().UTC().Format(time.RFC3339),
	})
	sm.refreshAgentDataIndexes()

	logger.Info(logComponent).
		Str("skill", safeSkillName).
		Str("origin", "file-api:upload").
		Str("dest", dest).
		Bool("overwrite", overwrite).
		Msg("import_upload done")

	return map[string]any{
		"success": true,
		"skill": map[string]any{
			"name":           safeSkillName,
			"source":         "local",
			"workspace_path": dest,
		},
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// skillUploadFailure 组装 skills.import_upload 失败 payload（带稳定 code，
// 对齐 Python SkillRpcError 经 dispatcher 透传 code 的线上形态）。
func skillUploadFailure(code, detail string) (map[string]any, error) {
	return map[string]any{"success": false, "detail": detail, "code": code}, nil
}

// findSkillMDPath 在解压目录内（含自身与子目录）定位 SKILL.md 所在目录。
// 对齐 Python: _extract_skill_package_file 的包根识别（zip 根或包内一级目录）。
func findSkillMDPath(root string) string {
	if fileExists(filepath.Join(root, "SKILL.md")) {
		return root
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() {
			sub := filepath.Join(root, entry.Name())
			if fileExists(filepath.Join(sub, "SKILL.md")) {
				return sub
			}
		}
	}
	return ""
}

// parseSkillOverwrite 对齐 Python _parse_overwrite：bool 直取；字符串按
// {"1","true","yes","on"} 判真。
func parseSkillOverwrite(raw any) bool {
	if b, ok := raw.(bool); ok {
		return b
	}
	switch strings.ToLower(strings.TrimSpace(toString(raw))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// resolveTeamSkillsHubAuth 从 params 解析 TeamSkillsHub 认证信息。
// 返回认证 map（含 token 或 system_token）和错误字符串。
// Python: SkillManager._resolve_teamskills_hub_auth(params)
func resolveTeamSkillsHubAuth(params map[string]any) (map[string]string, string) {
	token := trimSpace(toString(params["token"]))
	systemToken := trimSpace(toString(params["system_token"]))
	hasUser := token != ""
	hasSystem := systemToken != ""
	if hasUser == hasSystem {
		return nil, "请且仅请提供一种鉴权：token 或 system_token"
	}
	if hasSystem {
		return map[string]string{"system_token": systemToken}, ""
	}
	return map[string]string{"token": token}, ""
}

// normalizeState 规范化状态，确保所有 key 有默认值且类型正确。
// Python: SkillManager._normalize_state(state) (skill_manager.py)
func (sm *SkillManager) normalizeState() {
	existing := sm.collectExistingLocalSkillNames()
	NormalizeState(sm.state, existing)
}

// collectExistingLocalSkillNames 扫描 skillsDir 下所有非 _ 开头的子目录，
// 在每个子目录中查找 skill 文件并解析 name 字段，返回 name 集合。
// Python: SkillManager._collect_existing_local_skill_names() (skill_manager.py)
func (sm *SkillManager) collectExistingLocalSkillNames() map[string]bool {
	names := make(map[string]bool)
	entries, err := os.ReadDir(sm.skillsDir)
	if err != nil {
		return names
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		childDir := filepath.Join(sm.skillsDir, entry.Name())
		mdPath := sm.tryFindSkillFile(childDir)
		if mdPath == "" {
			continue
		}
		meta := sm.parseSkillMD(mdPath)
		if meta == nil {
			continue
		}
		// Python: name = str(meta.get("name") or child.name).strip()
		name := trimSpace(toString(meta["name"]))
		if name == "" {
			name = entry.Name()
		}
		if name != "" {
			names[name] = true
		}
	}
	return names
}

// setPluginEnabled 设置插件的启用/禁用状态。
// Python: _set_plugin_enabled(name, enabled) (skill_manager.py L3778-3790)
// 修改后立即 _save_state（对齐 Python）
func (sm *SkillManager) setPluginEnabled(name string, enabled bool) bool {
	plugins, _ := sm.state["installed_plugins"].([]map[string]any)
	if plugins == nil {
		return false
	}
	for _, p := range plugins {
		if toString(p["name"]) == name {
			p["enabled"] = enabled
			sm.saveState()
			return true
		}
	}
	return false
}

// getMirrorSkillsDirs 返回需要镜像同步的 skills 目录（对齐 Python: _get_mirror_skills_dirs）。
// Go 二进制等价 Python package 安装模式，始终返回空切片。
// ⤵️ 回填: 如未来需要源码开发模式支持，需补全 mirror 路径逻辑。
func (sm *SkillManager) getMirrorSkillsDirs() []string {
	return []string{} // Go 二进制 = 包安装模式，无 mirror 目录
}

// resolveBuiltinSkillPath 定位内置源目录中对应 name 的技能目录，返回空串表示未找到。
//
// 两段式查找（对齐 Python SkillManager._uninstall_skill_body，skill_manager.py:4855-4872）：
//  1. 先按名直接拼 `<builtinDir>/<name>`，存在即命中（覆盖目录名与技能名一致的常态）；
//  2. 否则遍历 `<builtinDir>` 的子目录，解析每个技能的 SKILL.md 取 name 字段比对
//     （覆盖目录名与 SKILL.md 里 name 不一致的情况）。
//
// `"skill"` 在 Python `_safe_child_path(base, name, label)` 里是 **label** 参数，不是路径段。
// Go 侧早期实现误当路径段拼成 `<entry>/skill/SKILL.md`，导致真实内置技能（单层
// `<name>/SKILL.md`）永远匹配不上。
func (sm *SkillManager) resolveBuiltinSkillPath(name, builtinDir string) string {
	// ① Python: direct_builtin = _safe_child_path(builtin_dir, name, "skill")
	if direct, err := safeChildPath(builtinDir, name, "skill"); err == nil && dirExists(direct) {
		return direct
	}
	// ② Python: for child in builtin_dir.iterdir() ... _try_find_skill_file(child)
	entries, err := os.ReadDir(builtinDir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		child := filepath.Join(builtinDir, entry.Name())
		// Python: md = self._try_find_skill_file(child) —— 目录内递归找 SKILL.md
		mdPath := sm.tryFindSkillFile(child)
		if mdPath == "" {
			continue
		}
		meta, _ := parseSKILLMd(mdPath)
		if meta == nil {
			continue
		}
		if metaName, ok := meta["name"].(string); ok && metaName == name {
			return child
		}
	}
	return ""
}

// isBuiltinSkill 检查技能是否为内置技能，返回 (是否内置, 内置源中的技能目录)。
//
// 对齐 Python SkillManager._uninstall_skill_body 的内置保护段（skill_manager.py:4855-4874）：
// 先在内置源中定位同名技能（resolveBuiltinSkillPath），再比较 `skillsDir/<name>` 与
// 该内置目录 resolve() 后是否为**同一物理路径**——即只有内置技能被软链/安装到用户目录、
// 两边指向同一实体时才认定为内置。
func (sm *SkillManager) isBuiltinSkill(skillName, builtinDir string) (bool, string) {
	if skillName == "" || builtinDir == "" {
		return false, ""
	}
	builtinPath := sm.resolveBuiltinSkillPath(skillName, builtinDir)
	if builtinPath == "" {
		return false, ""
	}
	// Python: dest = self._resolve_local_skill_dir(name)
	dest, destErr := safeChildPath(sm.skillsDir, skillName, "skill")
	if destErr != nil || !dirExists(dest) {
		return false, ""
	}
	// Python: if dest.resolve() == builtin_skill_path.resolve()
	if pathutil.ResolveSymlinksLenient(dest) != pathutil.ResolveSymlinksLenient(builtinPath) {
		return false, ""
	}
	return true, builtinPath
}

// parseSKILLMd 解析 SKILL.md 文件返回元数据（包级函数，用于内置技能检查等场景）。
func parseSKILLMd(path string) (map[string]any, error) {
	if !fileExists(path) {
		return nil, fmt.Errorf("文件不存在: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	content := string(data)
	meta := make(map[string]any)
	if strings.HasPrefix(content, "---") {
		end := strings.Index(content[3:], "---")
		if end >= 0 {
			frontmatter := content[3 : 3+end]
			meta = parseYAMLFrontmatter(frontmatter)
		}
	}
	return meta, nil
}

// loadState 从文件加载状态
// Python: SkillManager._load_state()
func (sm *SkillManager) loadState() map[string]any {
	data, err := os.ReadFile(sm.stateFile)
	if err != nil {
		return make(map[string]any)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		logger.Warn(logComponent).Err(err).Msg("failed to parse skill state file, using empty state")
		return make(map[string]any)
	}
	return state
}

// saveState 将状态保存到文件
// Python: SkillManager._save_state()
func (sm *SkillManager) saveState() {
	data, err := json.MarshalIndent(sm.state, "", "  ")
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("failed to serialize skill state")
		return
	}
	if err := os.MkdirAll(filepath.Dir(sm.stateFile), 0o755); err != nil {
		logger.Error(logComponent).Err(err).Msg("failed to create skill state directory")
		return
	}
	if err := os.WriteFile(sm.stateFile, data, 0o644); err != nil {
		logger.Error(logComponent).Err(err).Msg("failed to save skill state file")
	}
}

// getMarketplaces 获取 marketplace 配置列表
// Python: SkillManager._get_marketplaces()
func (sm *SkillManager) getMarketplaces() []map[string]any {
	raw, ok := sm.state["marketplaces"]
	if !ok {
		return nil
	}
	return anySliceToMapSlice(raw)
}

// setMarketplaceLastUpdated 更新 marketplace_last_updated 为当前 Unix 时间戳
// Python: SkillManager._set_marketplace_last_updated()
func (sm *SkillManager) setMarketplaceLastUpdated() {
	sm.state["marketplace_last_updated"] = time.Now().Unix()
}

// removeInstalledPlugin 移除已安装插件记录
// Python: SkillManager._remove_installed_plugin(name)
// 修改后 _save_state
func (sm *SkillManager) removeInstalledPlugin(name string) {
	plugins := sm.GetInstalledPlugins()
	var filtered []map[string]any
	for _, p := range plugins {
		if toString(p["name"]) != name {
			filtered = append(filtered, p)
		}
	}
	sm.state["installed_plugins"] = filtered
	sm.saveState()
}

// removeLocalSkill 移除本地技能记录
// Python: SkillManager._remove_local_skill(name)
// 修改后 _save_state
func (sm *SkillManager) removeLocalSkill(name string) {
	local, ok := sm.state["local_skills"].([]map[string]any)
	if !ok {
		return
	}
	var filtered []map[string]any
	for _, s := range local {
		if toString(s["name"]) != name {
			filtered = append(filtered, s)
		}
	}
	sm.state["local_skills"] = filtered
	sm.saveState()
}

// addLocalSkill 添加本地技能记录（内部方法，调用者需持有锁）
// Python: SkillManager._add_local_skill(skill)
// 同名技能替换而非追加，修改后 _save_state
func (sm *SkillManager) addLocalSkill(skill map[string]any) {
	local, _ := sm.state["local_skills"].([]map[string]any)
	if local == nil {
		local = []map[string]any{}
	}
	skillName := toString(skill["name"])
	for i, s := range local {
		if toString(s["name"]) == skillName {
			local[i] = skill
			sm.state["local_skills"] = local
			sm.saveState()
			return
		}
	}
	local = append(local, skill)
	sm.state["local_skills"] = local
	sm.saveState()
}

// normalizePlugin 规范化插件记录
// Python: SkillManager._normalize_plugin(p)
func (sm *SkillManager) normalizePlugin(p map[string]any) map[string]any {
	// Python: _normalize_plugin：补全 enabled 字段
	if _, ok := p["enabled"]; !ok {
		p["enabled"] = true
	}
	return p
}

// getClawhubToken 获取 ClawHub token
// Python: SkillManager._get_clawhub_token()
// Python: state.get("clawhub", {}).get("token") or ""
func (sm *SkillManager) getClawhubToken() string {
	clawhub, ok := sm.state["clawhub"].(map[string]any)
	if !ok {
		return ""
	}
	token, ok := clawhub["token"].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(token)
}

// maskClawhubToken 掩码 ClawHub token
// Python: SkillManager._mask_clawhub_token(token)
func maskClawhubToken(token string) string {
	if token == "" {
		return ""
	}
	if len(token) <= 8 {
		return strings.Repeat("*", len(token))
	}
	return token[:4] + strings.Repeat("*", len(token)-8) + token[len(token)-4:]
}

// getSkillEvolutionPath 获取技能的演化记录文件路径
// Python: SkillManager._get_skill_evolution_path(skill_name)
func (sm *SkillManager) getSkillEvolutionPath(skillName string) string {
	localDir := sm.resolveLocalSkillDir(skillName)
	if localDir == "" {
		return ""
	}
	return filepath.Join(localDir, evolutionFilename)
}

// resolveLocalSkillDir 解析本地技能目录。
// Python: SkillManager._resolve_local_skill_dir(skill_name)
// 先尝试 skillsDir/skillName 直接路径，若不存在则遍历子目录通过 SKILL.md 的 name 字段匹配。
func (sm *SkillManager) resolveLocalSkillDir(skillName string) string {
	// 直接路径匹配
	candidate := filepath.Join(sm.skillsDir, skillName)
	if dirExists(candidate) {
		return candidate
	}
	// 回退：遍历子目录，通过 SKILL.md 的 name 字段匹配（对齐 Python）
	entries, err := os.ReadDir(sm.skillsDir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		childDir := filepath.Join(sm.skillsDir, entry.Name())
		if skillpack.IsContainerSkillpack(childDir) {
			if memberDir := skillpack.FindContainerMemberDir(childDir, skillName); memberDir != "" {
				return memberDir
			}
			continue
		}
		mdPath := sm.tryFindSkillFile(childDir)
		if mdPath == "" {
			continue
		}
		meta := sm.parseSkillMD(mdPath)
		if meta != nil {
			if toString(meta["name"]) == skillName {
				return childDir
			}
		}
	}
	return ""
}

// resolveSkillSource 确定技能来源
// Python: SkillManager._resolve_skill_source(skill_name)
func (sm *SkillManager) resolveSkillSource(skillName string) string {
	plugins := sm.GetInstalledPlugins()
	for _, p := range plugins {
		if toString(p["name"]) == skillName {
			return toString(p["marketplace"])
		}
	}
	return "local"
}

// scanLocalSkills 扫描本地技能目录
// Python: SkillManager._scan_local_skills()
func (sm *SkillManager) scanLocalSkills() []map[string]any {
	skills := make([]map[string]any, 0)
	entries, err := os.ReadDir(sm.skillsDir)
	if err != nil {
		return skills
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		meta := sm.scanOneSkillDir(filepath.Join(sm.skillsDir, entry.Name()), "")
		if meta != nil {
			skills = append(skills, meta)
		}
	}
	return skills
}

// registerUnmanagedLocalSkills 补登记手拷入 skills 目录、未经任何安装流程登记的本地技能。
// Python: SkillManager._register_unmanaged_local_skills（skill_manager.py）。
//
// 此类技能在 installed_plugins / local_skills 中均无记录：前端不会把它算进
// "我的技能"，也无法像导入技能一样卸载/禁用/查看详情。补一条 local_skills
// 记录（形状与 import_local 写入的一致）使其完全等价。内置技能（用户目录下
// 与内置目录同名的文件夹）刻意排除，避免改变其来源/行为。登记名使用目录名。
// Go 无企业版分支（Python 的 is_enterprise 路径），只对齐单机版语义。
func (sm *SkillManager) registerUnmanagedLocalSkills() {
	// Python 单线程 async；Go 侧并发调用点（skills.list 与导入链路并发）以 sm.mu
	// 互斥保护 state 读写，与 HandleSkillsImportLocal 等持锁调用 addLocalSkill 对齐。
	sm.mu.Lock()
	defer sm.mu.Unlock()

	entries, err := os.ReadDir(sm.skillsDir)
	if err != nil {
		return
	}

	registered := GetRegisteredSkillNames(sm.state)
	builtinDir := getBuiltinSkillsDir()
	builtinExists := builtinDir != "" && dirExists(builtinDir)
	changed := false

	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		child := filepath.Join(sm.skillsDir, entry.Name())
		if sm.tryFindSkillFile(child) == "" {
			continue
		}
		meta := sm.parseSkillMD(sm.tryFindSkillFile(child))
		if meta == nil {
			continue
		}
		name := entry.Name()
		if name == "" || registered[name] {
			continue
		}
		// 排除内置技能（用户目录下与 builtin 目录同名的文件夹），避免改变其来源/行为。
		if builtinExists && dirExists(filepath.Join(builtinDir, name)) {
			continue
		}
		sm.addLocalSkill(map[string]any{
			"name":   name,
			"origin": "local",
			"source": "local",
		})
		registered[name] = true
		changed = true
	}

	if changed {
		// Python: if changed: self._refresh_agent_data_indexes()
		sm.refreshAgentDataIndexes()
	}
}

// collectSkillMDPaths 递归收集目录树下所有技能定义文件路径（SKILL.md/skill.md/Skill.md）。
// 跳过 `_` 前缀目录（marketplace/state 等）与隐藏目录；已命中技能文件的目录不再下钻
// （技能内部资源目录不含嵌套技能）。
func collectSkillMDPaths(root string) []string {
	var out []string
	if !dirExists(root) {
		return out
	}
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		lower := strings.ToLower(d.Name())
		if lower == "skill.md" {
			out = append(out, path)
			return filepath.SkipDir
		}
		return nil
	})
	return out
}

// scanBuiltinSkills 扫描内置技能目录
// Python: SkillManager._scan_builtin_skills()
func (sm *SkillManager) scanBuiltinSkills() []map[string]any {
	builtinDir := getBuiltinSkillsDir()
	if !dirExists(builtinDir) {
		return nil
	}
	var skills []map[string]any
	entries, err := os.ReadDir(builtinDir)
	if err != nil {
		return skills
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		childPath := filepath.Join(builtinDir, entry.Name())
		mdPath := sm.tryFindSkillFile(childPath)
		if mdPath == "" {
			continue
		}
		meta := sm.parseSkillMD(mdPath)
		if meta != nil {
			name := toString(meta["name"])
			meta["source"] = "builtin"
			meta["is_builtin"] = true
			meta["is_builtin_source"] = true
			if name != "" {
				enabled := GetSkillEnabled(sm.state, name)
				meta["enabled"] = enabled
				// Python: payload["config"] = {"enabled": enabled}
				meta["config"] = map[string]any{"enabled": enabled}
			}
			skills = append(skills, meta)
		}
	}
	return skills
}

// scanMarketplaceSkills 扫描 marketplace 技能
// Python: SkillManager._scan_marketplace_skills()
func (sm *SkillManager) scanMarketplaceSkills() []map[string]any {
	if !dirExists(sm.marketplaceDir) {
		return nil
	}
	var skills []map[string]any
	repoEntries, err := os.ReadDir(sm.marketplaceDir)
	if err != nil {
		return skills
	}
	for _, repoEntry := range repoEntries {
		if !repoEntry.IsDir() {
			continue
		}
		repoDir := filepath.Join(sm.marketplaceDir, repoEntry.Name())
		pluginEntries, err := os.ReadDir(repoDir)
		if err != nil {
			continue
		}
		for _, pluginEntry := range pluginEntries {
			if !pluginEntry.IsDir() {
				continue
			}
			pluginDir := filepath.Join(repoDir, pluginEntry.Name())
			mdPath := sm.tryFindSkillFile(pluginDir)
			if mdPath == "" {
				continue
			}
			meta := sm.parseSkillMD(mdPath)
			if meta != nil {
				meta["source"] = repoEntry.Name()
				meta["marketplace"] = repoEntry.Name()
				meta["is_builtin"] = false
				meta["is_builtin_source"] = false
				name := toString(meta["name"])
				if name != "" {
					enabled := GetSkillEnabled(sm.state, name)
					meta["enabled"] = enabled
					// Python: payload["config"] = {"enabled": enabled}
					meta["config"] = map[string]any{"enabled": enabled}
				}
				skills = append(skills, meta)
			}
		}
	}
	return skills
}

// tryFindSkillFile 在目录中查找 SKILL.md 文件
// Python: SkillManager._try_find_skill_file(directory)
func (sm *SkillManager) tryFindSkillFile(dir string) string {
	candidates := []string{"SKILL.md", "skill.md", "Skill.md"}
	for _, name := range candidates {
		path := filepath.Join(dir, name)
		if fileExists(path) {
			return path
		}
	}
	return ""
}

// locateSkillDir 定位包含 SKILL.md 的目录（优先当前目录，再向下递归）
// Python: SkillManager._locate_skill_dir(path)
func (sm *SkillManager) locateSkillDir(dir string) string {
	// 优先在当前目录直接查找
	if f := sm.tryFindSkillFile(dir); f != "" {
		return filepath.Dir(f)
	}
	// 递归搜索子目录（匹配 Python 的 rglob("SKILL.md")）
	var found string
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || found != "" {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		lower := strings.ToLower(d.Name())
		if lower == "skill.md" {
			found = filepath.Dir(path)
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// parseSkillMD 解析 SKILL.md 文件的 frontmatter 和 body
// Python: SkillManager._parse_skill_md(path)
func (sm *SkillManager) parseSkillMD(path string) map[string]any {
	if path == "" || !fileExists(path) {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	content := string(data)

	// 解析 YAML frontmatter
	meta := make(map[string]any)
	if strings.HasPrefix(content, "---") {
		end := strings.Index(content[3:], "---")
		if end >= 0 {
			frontmatter := content[3 : 3+end]
			meta = parseYAMLFrontmatter(frontmatter)
			meta["body"] = strings.TrimSpace(content[3+end+3:])
			meta["path"] = path
		}
	}
	return meta
}

// findSkillInDir 在指定目录下查找技能详情
func (sm *SkillManager) findSkillInDir(dir, name, marketplaceName string) (map[string]any, error) {
	// 递归收集（与 scanLocalSkills 同口径，支持嵌套目录）
	for _, mdPath := range collectSkillMDPaths(dir) {
		meta := sm.parseSkillMD(mdPath)
		if meta == nil || toString(meta["name"]) != name {
			continue
		}
		childPath := filepath.Dir(mdPath)
		// 字段转换以符合前端期望
		if body, ok := meta["body"]; ok {
			meta["content"] = body
			delete(meta, "body")
		}
		if p, ok := meta["path"]; ok {
			meta["file_path"] = p
			delete(meta, "path")
		}
		if marketplaceName != "" {
			meta["source"] = marketplaceName
			meta["marketplace"] = marketplaceName
			meta["is_builtin"] = false
			meta["is_builtin_source"] = false
		} else {
			source := sm.resolveSkillSource(name)
			meta["source"] = source
			// Python: 根据 source 判断 is_builtin/is_builtin_source
			isBuiltin := source == "builtin"
			meta["is_builtin"] = isBuiltin
			meta["is_builtin_source"] = isBuiltin
		}
		meta["has_evolutions"] = fileExists(filepath.Join(childPath, evolutionFilename))
		enabled := GetSkillEnabled(sm.state, name)
		meta["enabled"] = enabled
		// Python: payload["config"] = {"enabled": enabled}
		meta["config"] = map[string]any{"enabled": enabled}
		return meta, nil
	}
	return nil, fmt.Errorf("未找到 skill: %s", name)
}

// syncMarketplaceRepos 同步 marketplace 仓库
// Python: SkillManager._sync_marketplace_repos()
func (sm *SkillManager) syncMarketplaceRepos(ctx context.Context) error {
	for _, m := range sm.getMarketplaces() {
		if !toBoolWithDefault(m["enabled"], true) {
			continue
		}
		name := toString(m["name"])
		url := toString(m["url"])
		repoDir := filepath.Join(sm.marketplaceDir, name)
		if dirExists(repoDir) {
			sm.gitPull(ctx, repoDir)
		} else {
			if err := sm.gitClone(ctx, url, repoDir); err != nil {
				logger.Warn(logComponent).Err(err).Str("url", url).Str("dir", repoDir).Msg("failed to sync marketplace repository git clone")
			}
		}
	}
	return nil
}

// gitClone 执行 git clone（委托给 git_ops.go 中的包级函数）。
func (sm *SkillManager) gitClone(ctx context.Context, url, dir string) error {
	return gitClone(ctx, url, dir)
}

// gitPull 执行 git pull（委托给 git_ops.go 中的包级函数）。
func (sm *SkillManager) gitPull(ctx context.Context, dir string) {
	_ = gitPull(ctx, dir)
}

// gitGetCommit 获取当前 commit hash（委托给 git_ops.go 中的包级函数）。
func (sm *SkillManager) gitGetCommit(dir string) string {
	hash, _ := gitGetCommit(dir)
	return hash
}

// safePathName 校验路径名称安全性
// Python: _safe_path_name(value, label)
func safePathName(value any, label string) (string, error) {
	raw := trimSpace(toString(value))
	if raw == "" {
		return "", fmt.Errorf("无效的 %s 名称", label)
	}
	if raw == "." || raw == ".." {
		return "", fmt.Errorf("无效的 %s 名称: %s", label, raw)
	}
	if strings.Contains(raw, "/") || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("无效的 %s 名称: %s", label, raw)
	}
	if filepath.IsAbs(raw) {
		return "", fmt.Errorf("无效的 %s 名称: %s", label, raw)
	}
	return raw, nil
}

// logRejectedName 记录被拒绝的无效名称
// Python: _log_rejected_name(operation, label, value, exc)
func logRejectedName(operation, label string, value any, exc error) {
	logger.Warn(logComponent).
		Str("operation", operation).
		Str("label", label).
		Str("value", toString(value)).
		Err(exc).
		Msg("rejected invalid name")
}

// getBuiltinSkillsDir 获取内置技能目录。
//
// 内置技能永远是「随发布包分发」的只读源目录，与 SkillManager 的 skillsDir
// （可能是隔离 workspace）无关——两者只在 isBuiltinSkill 里做路径比较。
//
// Python: common/utils.py:2388 get_builtin_skills_dir()
//
//	primary  = package_root/resources/agent/workspace/skills
//	fallback = package_root/resources/agent/skills   （不检查存在性，交由调用方判定）
//
// Go 二进制无 package_root 概念，用 pathutil.ResourcesDir() 的磁盘三级回退
// （UAPCLAW_RESOURCES_DIR → 可执行文件同目录 → 当前工作目录）等价替代
// Python 的 Path(__file__) 反推。测试用 t.Setenv(pathutil.EnvResourcesDir, ...) 覆盖。
func getBuiltinSkillsDir() string {
	resDir, err := pathutil.ResourcesDir()
	if err != nil {
		return ""
	}
	// Python: primary_path = package_root / "resources" / "agent" / "workspace" / "skills"
	primary := filepath.Join(resDir, "agent", "workspace", "skills")
	if dirExists(primary) {
		return primary
	}
	// Python: fallback_path = package_root / "resources" / "agent" / "skills"
	return filepath.Join(resDir, "agent", "skills")
}

// dirExists 检查目录是否存在
func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// fileExists 检查文件是否存在
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// copyDir 递归复制目录
func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}

// copyFile 复制单个文件
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// generateUUID 生成 UUID
func generateUUID() string {
	// Python: uuid.uuid4()，使用 crypto/rand 生成标准 UUIDv4 格式
	var uuid [16]byte
	_, _ = rand.Read(uuid[:])
	// 设置版本 4 和变体位
	uuid[6] = (uuid[6] & 0x0f) | 0x40 // 版本4
	uuid[8] = (uuid[8] & 0x3f) | 0x80 // 变体10
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		uuid[0:4], uuid[4:6], uuid[6:8], uuid[8:10], uuid[10:16])
}

// envInt 从环境变量读取整数，带默认值
func envInt(key string, defaultVal int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := fmt.Sscanf(v, "%d", new(int)); err == nil && n == 1 {
			var result int
			fmt.Sscanf(v, "%d", &result)
			return result
		}
	}
	return defaultVal
}

// envString 从环境变量读取字符串，带默认值
func envString(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

// parseYAMLFrontmatter 解析 YAML frontmatter（使用 gopkg.in/yaml.v3 完整解析）。
// Python: yaml.safe_load(frontmatter)，补全默认字段和 tags/allowed_tools 类型转换。
func parseYAMLFrontmatter(text string) map[string]any {
	result := make(map[string]any)
	// 使用 yaml.v3 解析（对齐 Python: yaml.safe_load）
	if err := yaml.Unmarshal([]byte(text), &result); err != nil {
		// 解析失败时回退到逐行解析
		return parseYAMLFrontmatterFallback(text)
	}
	// 补全默认字段（对齐 Python: tags 默认空列表, allowed_tools 默认空列表）
	if _, ok := result["tags"]; !ok {
		result["tags"] = []any{}
	}
	if _, ok := result["allowed_tools"]; !ok {
		result["allowed_tools"] = []any{}
	}
	return result
}

// parseYAMLFrontmatterFallback 逐行解析 YAML frontmatter（yaml.v3 解析失败时回退）
func parseYAMLFrontmatterFallback(text string) map[string]any {
	result := make(map[string]any)
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colonIdx := strings.Index(line, ":")
		if colonIdx < 0 {
			continue
		}
		key := strings.TrimSpace(line[:colonIdx])
		val := strings.TrimSpace(line[colonIdx+1:])
		// 去除引号
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		result[key] = val
	}
	return result
}

// toBoolWithDefault 将 any 转为 bool，带默认值
func toBoolWithDefault(v any, defaultVal bool) bool {
	if v == nil {
		return defaultVal
	}
	switch val := v.(type) {
	case bool:
		return val
	case nil:
		return defaultVal
	default:
		return toBool(v)
	}
}

// toStringWithDefault 将 any 转为 string，带默认值
func toStringWithDefault(v any, defaultVal string) string {
	s := toString(v)
	if s == "" {
		return defaultVal
	}
	return s
}

// mapSliceToAny 将 []map[string]any 转为 []any，保持 JSON 兼容性
func mapSliceToAny(items []map[string]any) []any {
	result := make([]any, len(items))
	for i, m := range items {
		result[i] = m
	}
	return result
}

// safeExtractZIPBytesToDir 安全解压 ZIP 字节到目标目录（防 Zip Slip）
// Python: SkillManager._safe_extract_zip_bytes_to_dir(zip_bytes, dest_dir)
func safeExtractZIPBytesToDir(zipBytes []byte, destDir string) error {
	reader, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return fmt.Errorf("ZIP 读取失败: %w", err)
	}

	for _, f := range reader.File {
		// Zip Slip 防护：检查解压路径不超出目标目录
		targetPath := filepath.Join(destDir, f.Name)
		relPath, err := filepath.Rel(destDir, targetPath)
		if err != nil {
			return fmt.Errorf("路径解析失败: %w", err)
		}
		if strings.HasPrefix(relPath, "..") {
			return fmt.Errorf("zip slip 检测：路径 %q 超出目标目录", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(targetPath, f.Mode()); err != nil {
				return err
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}

		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			return readErr
		}
		if err := os.WriteFile(targetPath, data, f.Mode()); err != nil {
			return err
		}
	}
	return nil
}

// teamSkillsHubHTTPGet 向 TeamSkillsHub 发送 GET 请求
// Python: SkillManager._team_skills_hub_http_get_data(path, params, timeout, base_url)
func (sm *SkillManager) teamSkillsHubHTTPGet(ctx context.Context, path string, params url.Values, timeout int, baseURL string) (map[string]any, error) {
	if baseURL == "" {
		baseURL = envString(teamSkillsHubBaseURLEnv, teamSkillsHubDefaultBaseURL)
	}
	if timeout <= 0 {
		timeout = envInt(teamSkillsHubTimeoutEnv, teamSkillsHubDefaultTimeout)
	}

	reqURL, _ := url.Parse(baseURL + path)
	if params != nil {
		reqURL.RawQuery = params.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("构建请求失败: %w", err)
	}

	client := &http.Client{
		Transport: otelcommon.WrapTransport(http.DefaultTransport), Timeout: time.Duration(timeout) * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("网络请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("API 返回状态码: %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("JSON 解析失败: %w", err)
	}

	// 检查业务状态码
	code, _ := payload["code"].(float64)
	if int(code) != 200 {
		return nil, fmt.Errorf("API 业务错误，code=%v, detail=%v", code, payload["detail"])
	}

	data, _ := payload["data"].(map[string]any)
	return data, nil
}

// installFailedResult 构造 TeamSkillsHub 安装失败响应（detail + detail_key）。
// 对齐 Python: except Exception as exc → {"success": False, "detail": str(exc)[:500],
// "detail_key": "skills.teamskillshub.errors.installFailed"}
func installFailedResult(detail string) map[string]any {
	return map[string]any{
		"success":    false,
		"detail":     truncateDetailRunes(detail, teamSkillsHubDetailMaxRunes),
		"detail_key": teamSkillsHubInstallFailedKey,
	}
}

// truncateDetailRunes 按 rune 截断 detail，避免 CJK 被字节切断。
// 对齐 Python: str(exc)[:500]
func truncateDetailRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

// assertTeamSkillsHubDownloadURLAllowed 校验下载 URL 主机名是否在白名单中
// Python: SkillManager._assert_team_skills_hub_download_url_allowed(download_url)
func (sm *SkillManager) assertTeamSkillsHubDownloadURLAllowed(downloadURL string) error {
	parsed, err := url.Parse(downloadURL)
	if err != nil {
		return fmt.Errorf("URL 解析失败: %w", err)
	}
	host := parsed.Hostname()

	// 获取白名单
	allowedHosts := teamSkillsHubAllowedHostDefaults
	if envHosts := os.Getenv(teamSkillsHubAllowedHostsEnv); envHosts != "" {
		allowedHosts = strings.Split(envHosts, ",")
	}

	for _, pattern := range allowedHosts {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if matchHost(host, pattern) {
			return nil
		}
	}
	return fmt.Errorf("下载 URL 主机名 %q 不在白名单中", host)
}

// matchHost 检查主机名是否匹配模式（支持 * 单段通配，对齐 Python _team_skills_hub_host_matches_rule）
// 例如 "openjiuwen-market.obs.*.myhuaweicloud.com" 匹配 "openjiuwen-market.obs.cn-north-4.myhuaweicloud.com"
func matchHost(host, pattern string) bool {
	if pattern == "*" {
		return true
	}
	// 后缀匹配（对齐 Python: rule.startswith(".") → host.endswith(rule)）
	if strings.HasPrefix(pattern, ".") {
		return strings.HasSuffix(host, pattern)
	}
	// 前缀通配 *.example.com → 只匹配子域名 foo.example.com，不匹配裸域名 example.com
	// Python: 段数必须相同，*.example.com 有 3 段，example.com 只有 2 段，不匹配
	if strings.HasPrefix(pattern, "*.") {
		suffix := pattern[2:]
		if strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	// 按段逐段匹配（对齐 Python：段数必须相同，* 匹配任意单段）
	hostParts := strings.Split(host, ".")
	patternParts := strings.Split(pattern, ".")
	if len(hostParts) != len(patternParts) {
		return false
	}
	for i := range hostParts {
		if patternParts[i] == "*" {
			continue
		}
		if hostParts[i] != patternParts[i] {
			return false
		}
	}
	return true
}

// downloadZipAndVerify 下载 ZIP 并校验完整性
// Python: SkillManager._download_zip_and_verify(download_url, checksum_sha256)
func (sm *SkillManager) downloadZipAndVerify(ctx context.Context, downloadURL, checksumSHA256 string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, fmt.Errorf("构建请求失败: %w", err)
	}

	client := &http.Client{
		Transport: otelcommon.WrapTransport(http.DefaultTransport), Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载返回状态码: %d", resp.StatusCode)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}

	// 校验：非空
	if len(data) == 0 {
		return nil, fmt.Errorf("下载内容为空")
	}

	// 校验：ZIP 魔数（PK）
	if len(data) < 2 || data[0] != 'P' || data[1] != 'K' {
		return nil, fmt.Errorf("下载内容不是有效的 ZIP 文件")
	}

	// 校验：SHA256（如果提供了 checksum）
	if checksumSHA256 != "" {
		hash := sha256.Sum256(data)
		actual := hex.EncodeToString(hash[:])
		if !strings.EqualFold(actual, checksumSHA256) {
			return nil, fmt.Errorf("SHA256 校验失败: 期望 %s, 实际 %s", checksumSHA256, actual)
		}
	}

	// 校验：ZIP 完整性
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		return nil, fmt.Errorf("ZIP 完整性校验失败: %w", err)
	}

	return data, nil
}

// buildSkillScaffold 生成 SKILL.md 骨架。
// teamskills 类型需要 kind 与 roles 两段：下游 validate 按 kind 判定技能类别，
// 按 roles 生成团队成员；缺了任一项，建出来的目录通不过校验。
func buildSkillScaffold(name, skillType string) string {
	if skillType == "teamskills" {
		return "---\n" +
			"name: " + name + "\n" +
			"description: \"\"\n" +
			"version: \"1.0.0\"\n" +
			"kind: team-skill\n" +
			"roles:\n" +
			"  - id: role_01\n" +
			"    purpose: role_01_purpose\n" +
			"  - id: role_02\n" +
			"    purpose: role_02_purpose\n" +
			"---\n"
	}
	return fmt.Sprintf("---\nname: %s\ndescription: \"\"\nversion: \"1.0.0\"\n---\n", name)
}

// isWindowsAbsPath 判断是否 Windows 绝对路径（含盘符或 UNC）。
// 跨平台判定：Linux 上 filepath.IsAbs 不认 "C:\\"，但配置可能来自
// Windows 客户端，仍需拦下。
func isWindowsAbsPath(p string) bool {
	if len(p) >= 2 && p[1] == ':' {
		return true
	}
	return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//")
}

// lookupSkillSlugByName 按原始 name 从 local_skills 记录里取目录 slug。
// 历史安装可能写入含 / 的 name，而目录名用的是扁平化 slug（origin 形如
// "teamskillshub:<slug>"）。卸载时按 name 定位不到目录，需要靠它兜底。
// 找不到时返回空串，由调用方按原错误拒绝。
// 调用方必须已持有 sm.mu。
func (sm *SkillManager) lookupSkillSlugByName(name string) string {
	local, ok := sm.state["local_skills"].([]map[string]any)
	if !ok {
		return ""
	}
	for _, record := range local {
		if toString(record["name"]) != name {
			continue
		}
		origin := toString(record["origin"])
		if idx := strings.LastIndex(origin, ":"); idx >= 0 && idx < len(origin)-1 {
			return origin[idx+1:]
		}
		return ""
	}
	return ""
}
