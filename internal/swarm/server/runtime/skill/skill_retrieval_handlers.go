package skill

// skill_retrieval_handlers.go 对齐 skill_manager.py:1874-2244 的检索五 handler
// （status/index_build/index_cancel/search/tree）与 SkillTaxonomyRuntime 装配
// （_skill_retrieval_records/_skill_taxonomy_runtime/_skill_retrieval_mode）。

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/discovery"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony/skill_retrieval"
)

// SkillRetrievalDeps harness tools 层能力依赖（批四拍板：显式构造期注入，
// 替代批三 D-L12 包级 hook——依赖关系可 grep、无全局可变状态）。装配方
// （interface.go 等）经 tools.WireSkillRetrievalDeps(sm) 注入；nil 时检索
// 面按禁用降级（IsEnabled=false 形态，不会 panic）。
type SkillRetrievalDeps struct {
	// IsEnabled 检索开关判定
	IsEnabled func(configBase map[string]any) bool
	// ArtifactRoot 索引产物根
	ArtifactRoot func(configBase map[string]any) string
	// ResolveStrategy 策略四态推导
	ResolveStrategy func(enabled bool, candidateScale, layout, indexState string) string
	// NewSearchToolkit 检索工具箱构造（skill_index 消费面）
	NewSearchToolkit func(skillDirs []string, disabledSkills func() []string) (SkillIndexRunner, error)
}

// SkillIndexRunner skill_index 检索面（tools.SkillRetrievalToolkit.SkillIndex
// 的消费切片）。
type SkillIndexRunner interface {
	// SkillIndex 执行检索指令
	SkillIndex(arguments map[string]any) (discovery.SkillDCICommandResult, error)
}

// depsIsEnabled 依赖 nil 安全读（nil → 禁用降级）。
func (sm *SkillManager) depsIsEnabled() bool {
	if sm.RetrievalDeps == nil || sm.RetrievalDeps.IsEnabled == nil {
		return false
	}
	return sm.RetrievalDeps.IsEnabled(nil)
}

// depsArtifactRoot 依赖 nil 安全读。
func (sm *SkillManager) depsArtifactRoot() string {
	if sm.RetrievalDeps == nil || sm.RetrievalDeps.ArtifactRoot == nil {
		return ""
	}
	return sm.RetrievalDeps.ArtifactRoot(nil)
}

// depsResolveStrategy 依赖 nil 安全读（nil → flat 降级）。
func (sm *SkillManager) depsResolveStrategy(enabled bool, candidateScale, layout, indexState string) string {
	if sm.RetrievalDeps == nil || sm.RetrievalDeps.ResolveStrategy == nil {
		return ""
	}
	return sm.RetrievalDeps.ResolveStrategy(enabled, candidateScale, layout, indexState)
}

// depsNewSearchToolkit 依赖 nil 安全读。
func (sm *SkillManager) depsNewSearchToolkit(skillDirs []string, disabledSkills func() []string) (SkillIndexRunner, error) {
	if sm.RetrievalDeps == nil || sm.RetrievalDeps.NewSearchToolkit == nil {
		return nil, fmt.Errorf("skill retrieval deps not wired")
	}
	return sm.RetrievalDeps.NewSearchToolkit(skillDirs, disabledSkills)
}

// ──────────────────────────── 非导出函数（装配） ────────────────────────────

// skillRetrievalRecords live enabled 清单（对齐 _skill_retrieval_records）。
func (sm *SkillManager) skillRetrievalRecords() []discovery.SkillRecord {
	disabledSet := map[string]bool{}
	for _, name := range sm.ListExecutionDisabledSkills() {
		disabledSet[name] = true
	}
	inventory, err := discovery.ScanSkillDirectories(
		[]string{sm.skillsDir}, sm.ListExecutionDisabledSkills(), sm.skillSourcesByName())
	if err != nil {
		return nil
	}
	records := []discovery.SkillRecord{}
	for _, record := range inventory.Items {
		if !disabledSet[record.WorkerID] {
			records = append(records, record)
		}
	}
	return records
}

// skillSourcesByName 来源映射（Python skill_sources_from_manager(manager) 的
// manager 侧切片：Go tools.SkillSourcesFromManagerProxy 形态的本地承载）。
func (sm *SkillManager) skillSourcesByName() map[string]string {
	// Python: {record.worker_id: record.source} live 映射——manager 扫描实现
	inventory, err := discovery.ScanSkillDirectories([]string{sm.skillsDir}, nil, nil)
	if err != nil {
		return nil
	}
	sources := map[string]string{}
	for _, record := range inventory.Items {
		sources[record.WorkerID] = record.Source
	}
	return sources
}

// skillTaxonomyRuntime runtime 装配（对齐 _skill_taxonomy_runtime）。
func (sm *SkillManager) skillTaxonomyRuntime(recordsProvider func() []discovery.SkillRecord) (*skillretrieval.SkillTaxonomyRuntime, error) {
	if recordsProvider == nil {
		recordsProvider = sm.skillRetrievalRecords
	}
	return skillretrieval.NewSkillTaxonomyRuntime(recordsProvider,
		sm.depsArtifactRoot(), nil)
}

// skillRetrievalMode 检索模式（对齐 _skill_retrieval_mode：raw mode 非格即
// "flat"，缺省 "auto"）。
func (sm *SkillManager) skillRetrievalMode(configBase map[string]any) string {
	cfg := configBase
	if cfg == nil {
		cfg = map[string]any{}
	}
	symphony, _ := cfg["symphony"].(map[string]any)
	retrieval, _ := symphony["skill_retrieval"].(map[string]any)
	raw := "auto"
	if retrieval != nil {
		if v, ok := retrieval["mode"].(string); ok {
			raw = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if raw == "" {
		raw = "auto"
	}
	if raw == "flat" {
		return "flat"
	}
	return "auto"
}

// ──────────────────────────── 导出函数（五 handler） ────────────────────────────

// HandleSkillsRetrievalStatus 状态查询（对齐 handle_skills_retrieval_status：
// flat/indexed 双目录 + runtime status + session_profile 覆写 + 策略推导）。
func (sm *SkillManager) HandleSkillsRetrievalStatus(ctx context.Context, params map[string]any) (map[string]any, error) {
	sessionProfile, _ := params["_session_profile"].(map[string]any)
	disabled := map[string]bool{}
	for _, name := range sm.ListExecutionDisabledSkills() {
		disabled[name] = true
	}
	inventory, err := discovery.ScanSkillDirectories([]string{sm.skillsDir}, nil, sm.skillSourcesByName())
	if err != nil {
		return nil, err
	}
	visibleDocuments := []discovery.SkillRecord{}
	for _, record := range inventory.Items {
		if !disabled[record.WorkerID] {
			visibleDocuments = append(visibleDocuments, record)
		}
	}
	configuredEnabled := sm.depsIsEnabled()
	enabled := configuredEnabled
	// flat 视图快照形态：Python SkillFS(use_existing_index=False).prompt_snapshot()
	// 的 candidate_scale 切片——Go 侧 budget 判定经 small 阈值（12 条内全量）
	candidateScale := "large"
	if len(visibleDocuments) <= 12 {
		candidateScale = "small"
	}
	runtime, err := sm.skillTaxonomyRuntime(func() []discovery.SkillRecord { return visibleDocuments })
	if err != nil {
		return nil, err
	}
	buildStatus := runtime.Status("")
	artifact := discovery.SkillFSArtifact{Layout: "flat", IndexState: "missing"}
	layout := artifact.Layout
	indexState := artifact.IndexState
	searchableCount := len(visibleDocuments)
	profileScope := "default"
	profileSessionID := ""
	profileModelName := ""
	pinnedIndexRevision := ""
	estimatedCandidateTokens := 0
	candidateBudgetTokens := 0
	profileRecoveryError := ""
	if sessionProfile != nil {
		profileScope = "session"
		profileSessionID = pyStrAnySM(sessionProfile["session_id"])
		profileModelName = pyStrAnySM(sessionProfile["model_name"])
		pinnedIndexRevision = pyStrAnySM(sessionProfile["pinned_index_revision"])
		enabled = configuredEnabled && pyBoolAnySM(sessionProfile["enabled"])
		if v, ok := sessionProfile["candidate_scale"].(string); ok && (v == "small" || v == "large") {
			candidateScale = v
		}
		if v := pyIntAnySM(sessionProfile["estimated_candidate_tokens"]); v > 0 && v > estimatedCandidateTokens {
			estimatedCandidateTokens = v
		}
		if v := pyIntAnySM(sessionProfile["candidate_budget_tokens"]); v >= 1 && (candidateBudgetTokens == 0 || v > candidateBudgetTokens) {
			candidateBudgetTokens = v
		}
		if v, ok := sessionProfile["layout"].(string); ok && (v == "flat" || v == "tree") {
			layout = v
		}
		if v, ok := sessionProfile["index_state"].(string); ok {
			switch v {
			case "missing", "fresh", "stale", "not-required":
				indexState = v
			}
		}
		if v := pyIntAnySM(sessionProfile["searchable_count"]); v >= 0 {
			searchableCount = v
		}
		profileRecoveryError = pyStrAnySM(sessionProfile["profile_recovery_error"])
	} else {
		// models.defaults 默认项 model_name
		cfg := map[string]any{}
		models, _ := cfg["models"].(map[string]any)
		defaults, _ := models["defaults"].([]any)
		for _, item := range defaults {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			client, _ := entry["model_client_config"].(map[string]any)
			if isDefaultTrueSM(entry) || profileModelName == "" {
				profileModelName = pyStrAnySM(client["model_name"])
			}
			if isDefaultTrueSM(entry) {
				break
			}
		}
	}
	publicIndexState := indexState
	if enabled && candidateScale == "small" {
		publicIndexState = "not-required"
	}
	requestedStrategy := ""
	if sessionProfile != nil {
		requestedStrategy = pyStrAnySM(sessionProfile["effective_strategy"])
	}
	effectiveStrategy := "legacy"
	if enabled {
		if containsStr([]string{"small_full", "large_flat", "indexed", "indexed_stale"}, requestedStrategy) {
			effectiveStrategy = requestedStrategy
		} else {
			effectiveStrategy = sm.depsResolveStrategy(true, candidateScale, layout, publicIndexState)
		}
	}
	buildSupported := configuredEnabled && candidateScale == "large"
	buildState, _ := buildStatus["build"].(map[string]any)
	if buildState == nil {
		buildState = map[string]any{}
	}
	logs, _ := buildState["logs"].([]any)
	if len(logs) > 50 {
		logs = logs[len(logs)-50:]
	}
	installedCount := len(inventory.Items)
	return map[string]any{
		"enabled":                    enabled,
		"index_enabled":              enabled,
		"mode":                       sm.skillRetrievalMode(nil),
		"candidate_scale":            candidateScale,
		"estimated_candidate_tokens": estimatedCandidateTokens,
		"candidate_budget_tokens":    candidateBudgetTokens,
		"effective_strategy":         effectiveStrategy,
		"layout":                     layout,
		"index_state":                publicIndexState,
		"index_required":             false,
		"index_recommended":          false,
		"build_supported":            buildSupported,
		"build_status":               pyStrAnySM(buildState["status"]),
		"build_stage":                pyStrAnySM(buildState["stage"]),
		"build_progress":             pyFloatAnySM(buildState["progress"]),
		"build_message":              pyStrAnySM(buildState["message"]),
		"build_error":                pyStrAnySM(buildState["error"]),
		"build_id":                   pyStrAnySM(buildState["build_id"]),
		"build_logs":                 logs,
		"index_exists":               buildStatus["index_exists"],
		"fresh":                      buildStatus["fresh"],
		"indexed_count":              pyIntAnySM(buildStatus["indexed_count"]),
		"installed_count":            installedCount,
		"installed_enabled_count":    len(visibleDocuments),
		"searchable_count":           searchableCount,
		"tool_name":                  "skill_index",
		"profile_scope":              profileScope,
		"profile_session_id":         profileSessionID,
		"profile_model_name":         profileModelName,
		"pinned_index_revision":      pinnedIndexRevision,
		"profile_recovery_error":     profileRecoveryError,
	}, nil
}

// HandleSkillsRetrievalIndexBuild 显式构建（对齐 handle_skills_retrieval_index_build：
// 开关/规模双闸 + force 解析 + runtime start_build）。
func (sm *SkillManager) HandleSkillsRetrievalIndexBuild(ctx context.Context, params map[string]any) (map[string]any, error) {
	status, err := sm.HandleSkillsRetrievalStatus(ctx, params)
	if err != nil {
		return nil, err
	}
	if !sm.depsIsEnabled() {
		return map[string]any{
			"success":            false,
			"error_code":         "skill_retrieval_disabled",
			"effective_strategy": "legacy",
			"build_status":       status["build_status"],
			"detail":             "Enable Skill retrieval before building its taxonomy.",
		}, nil
	}
	if status["candidate_scale"] == "small" {
		return map[string]any{
			"success":            false,
			"error_code":         "skill_index_not_needed",
			"effective_strategy": "small_full",
			"build_status":       status["build_status"],
			"detail": "The complete Skill metadata snapshot fits below the configured " +
				"threshold; no taxonomy build is needed.",
		}, nil
	}
	rawForce := params["force"]
	force := false
	switch v := rawForce.(type) {
	case bool:
		force = v
	case string:
		force = containsStr([]string{"1", "true", "yes", "on"}, strings.ToLower(strings.TrimSpace(v)))
	}
	runtime, err := sm.skillTaxonomyRuntime(nil)
	if err != nil {
		return nil, err
	}
	payload := runtime.StartBuild(force)
	data, _ := payload["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	return map[string]any{
		"success":            payload["success"],
		"background":         payload["success"],
		"mode":               sm.skillRetrievalMode(nil),
		"effective_strategy": status["effective_strategy"],
		"build_status":       pyStrOr(data["state"], "running"),
		"build_id":           pyStrAnySM(data["build_id"]),
		"detail":             pyStrAnySM(payload["result"]),
	}, nil
}

// HandleSkillsRetrievalIndexCancel 取消构建（对齐 handle_skills_retrieval_index_cancel：
// 清理性操作不随开关拦截）。
func (sm *SkillManager) HandleSkillsRetrievalIndexCancel(ctx context.Context, params map[string]any) (map[string]any, error) {
	buildID := strings.TrimSpace(pyStrAnySM(params["build_id"]))
	runtime, err := sm.skillTaxonomyRuntime(nil)
	if err != nil {
		return nil, err
	}
	payload := runtime.Cancel(buildID)
	data, _ := payload["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	return map[string]any{
		"success":      payload["success"],
		"mode":         sm.skillRetrievalMode(nil),
		"build_status": pyStrOr(data["state"], "idle"),
		"build_id":     pyStrAnySM(data["build_id"]),
		"detail":       pyStrAnySM(payload["result"]),
	}, nil
}

// HandleSkillsRetrievalSearch 检索（对齐 handle_skills_retrieval_search：经
// directory toolkit skill_index 检索链）。
func (sm *SkillManager) HandleSkillsRetrievalSearch(ctx context.Context, params map[string]any) (map[string]any, error) {
	query := strings.TrimSpace(pyStrAnySM(params["query"]))
	if query == "" {
		return map[string]any{
			"success": false,
			"mode":    sm.skillRetrievalMode(nil),
			"detail":  "query must not be empty",
			"matches": []map[string]any{},
		}, nil
	}
	toolkit, err := sm.depsNewSearchToolkit([]string{sm.skillsDir}, sm.ListExecutionDisabledSkills)
	if err != nil {
		return nil, err
	}
	// 错误经由 detailed["error"] 判定成功位，此处显式忽略
	commandResult, _ := toolkit.SkillIndex(map[string]any{
		"operation": "search",
		"query":     query,
		"paths":     []string{"/"},
		"match":     "content",
		"result":    "files",
		"pipeline":  []map[string]any{{"operation": "limit", "lines": 10}},
	})
	detailed := commandResult.DetailedOutput
	if detailed == nil {
		detailed = map[string]any{}
	}
	_, hasError := detailed["error"]
	return map[string]any{
		"success":         !hasError,
		"mode":            sm.skillRetrievalMode(nil),
		"query":           query,
		"result":          fmt.Sprintf("%v", commandResult),
		"detailed_output": detailed,
	}, nil
}

// HandleSkillsRetrievalTree 树视图 RPC 关闭（对齐 handle_skills_retrieval_tree：
// legacy 形态恒不支持）。
func (sm *SkillManager) HandleSkillsRetrievalTree(ctx context.Context, params map[string]any) (map[string]any, error) {
	return map[string]any{
		"success":        false,
		"mode":           sm.skillRetrievalMode(nil),
		"unsupported":    true,
		"tree_supported": false,
		"nodes":          []map[string]any{},
	}, nil
}

// ──────────────────────────── 助手 ────────────────────────────

// pyStrAnySM any → string（skill 包内）。
func pyStrAnySM(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// pyStrOr or 默认。
func pyStrOr(v any, def string) string {
	if s := pyStrAnySM(v); s != "" {
		return s
	}
	return def
}

// pyBoolAnySM bool 提取。
func pyBoolAnySM(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "1"
	}
	return false
}

// pyIntAnySM int 提取。
func pyIntAnySM(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case float64:
		return int(t)
	}
	return 0
}

// pyFloatAnySM float 提取。
func pyFloatAnySM(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	}
	return 0.0
}

// isDefaultTrueSM is_default 判定。
func isDefaultTrueSM(entry map[string]any) bool {
	v, ok := entry["is_default"]
	if !ok {
		return false
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

// containsStr 包含判定。
func containsStr(list []string, item string) bool {
	for _, s := range list {
		if s == item {
			return true
		}
	}
	return false
}

// ensure sort 引用（build_logs 切片操作保留）。
var _ = sort.Strings
