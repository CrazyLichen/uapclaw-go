package skillretrieval

// runtime.go 对齐 jiuwenswarm runtime/symphony/skill_retrieval/runtime.py
// （154 行）：Symphony 公开 taxonomy 构建 SDK 的应用适配薄壳——把 Swarm live
// Skill 记录、模型配置与产物路径投影到 build/status/cancel 三面。discovery
// 本体仍归 discovery 包（Python 注释语义）。
//
// 消费点（Python 同向）：toolkits._start_background_index_build（批三接线）、
// skill_manager._skill_taxonomy_runtime 三 handler、interface_deep 消息装配。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/agent"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/discovery"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RecordsProvider live Skill 记录提供器（对齐 RecordsProvider Callable）。
type RecordsProvider func() []discovery.SkillRecord

// SkillTaxonomyRuntime Swarm 配置到 Symphony 索引运行时的绑定（对齐
// SkillTaxonomyRuntime）。
type SkillTaxonomyRuntime struct {
	// recordsProvider 记录提供器
	recordsProvider RecordsProvider
	// indexRoot 索引根
	indexRoot string
	// configBase 配置基（nil=经 config.GetConfig 全局，Go 无全局单例由调用方传）
	configBase map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSkillTaxonomyRuntime 构造（对齐 __init__）。
func NewSkillTaxonomyRuntime(recordsProvider RecordsProvider, indexRoot string, configBase map[string]any) (*SkillTaxonomyRuntime, error) {
	expanded := expandUserT(indexRoot)
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return nil, err
	}
	return &SkillTaxonomyRuntime{
		recordsProvider: recordsProvider,
		indexRoot:       abs,
		configBase:      configBase,
	}, nil
}

// IndexRoot 索引根访问器（对齐 index_root 属性）。
func (r *SkillTaxonomyRuntime) IndexRoot() string { return r.indexRoot }

// StartBuild 许可的后台构建（对齐 start_build：空清单先拒——Core 空库存路径
// 不可刷新 taxonomy，先前可用索引不动）。
func (r *SkillTaxonomyRuntime) StartBuild(force bool) map[string]any {
	records := r.indexedRecords()
	if len(records) == 0 {
		return map[string]any{
			"success": false,
			"result":  "No enabled Skills are available for taxonomy construction.",
			"data":    map[string]any{"state": "failed", "build_id": ""},
			"error": map[string]any{
				"code":    "empty_inventory",
				"message": "No enabled Skills are available.",
			},
		}
	}
	return r.toolkit(true, records).BuildIndexAsync(nil, "", force, nil, nil, false)
}

// Status 构建状态（对齐 status）。
func (r *SkillTaxonomyRuntime) Status(buildID string) map[string]any {
	return r.toolkit(false, nil).LoadIndexStatus(buildID, false, false, false)
}

// Cancel 取消构建（对齐 cancel：records=() 空清单形态）。
func (r *SkillTaxonomyRuntime) Cancel(buildID string) map[string]any {
	return r.toolkit(false, []agent.SkillRecord{}).CancelBuild(buildID, false, 5.0)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// toolkit 工具箱装配（对齐 _toolkit：with_llm 决定 llm_config 注入）。
func (r *SkillTaxonomyRuntime) toolkit(withLLM bool, records []agent.SkillRecord) *agent.AgenticSkillRetrievalToolkit {
	if records == nil {
		records = r.indexedRecords()
	}
	var llmConfig *agent.LLMConfig
	if withLLM {
		llmConfig = r.llmConfig()
	}
	toolkit, _ := agent.NewAgenticSkillRetrievalToolkit(r.indexRoot, records, "", r.buildConfig(), nil, llmConfig, nil)
	return toolkit
}

// indexedRecords live 记录投影（对齐 _indexed_records：discovery.SkillRecord →
// IndexedSkillRecord 七键映射）。
func (r *SkillTaxonomyRuntime) indexedRecords() []agent.SkillRecord {
	providerRecords := r.recordsProvider()
	records := make([]agent.SkillRecord, 0, len(providerRecords))
	for _, record := range providerRecords {
		records = append(records, agent.SkillRecord{
			Name:        record.Name,
			Description: record.Description,
			WorkerID:    record.WorkerID,
			SkillMDPath: record.SkillFile,
			Enabled:     true,
			Metadata: map[string]any{
				"source":  record.Source,
				"version": record.Version,
				"author":  record.Author,
			},
			ContentHash: record.ContentHash,
		})
	}
	return records
}

// retrievalConfigMap skill_retrieval 子映射（对齐 _retrieval_config）。
func (r *SkillTaxonomyRuntime) retrievalConfigMap() map[string]any {
	// Python get_config() 全局兜底在 Go 无全局单例（toolkits 同款口径）：
	// configBase nil → 空表
	cfg := r.configBase
	if cfg == nil {
		cfg = map[string]any{}
	}
	symphony, _ := cfg["symphony"].(map[string]any)
	retrieval, _ := symphony["skill_retrieval"].(map[string]any)
	if retrieval == nil {
		return map[string]any{}
	}
	return retrieval
}

// buildConfig 构建配置（对齐 _build_config：字段白名单过滤 + 失败保护恒真）。
func (r *SkillTaxonomyRuntime) buildConfig() *agent.SkillIndexBuildConfig {
	buildCfg := agent.NewSkillIndexBuildConfig()
	raw, _ := r.retrievalConfigMap()["build"].(map[string]any)
	applyBuildConfigFields(buildCfg, raw)
	// 失败刷新永不摧毁先前可用 taxonomy
	buildCfg.PreservePreviousIndexOnFailure = true
	return buildCfg
}

// llmConfig LLM 配置（对齐 _llm_config：raw 四键 → 缺省模型回退（解析失败
// 走 Core 非严格构建器的确定性回退））。
func (r *SkillTaxonomyRuntime) llmConfig() *agent.LLMConfig {
	raw, _ := r.retrievalConfigMap()["llm"].(map[string]any)
	model := strings.TrimSpace(strOr2(raw["model"], raw["model_name"]))
	apiKey := strings.TrimSpace(strOr2(raw["api_key"], nil))
	baseURL := strings.TrimSpace(strOr2(raw["base_url"], raw["api_base"]))
	if model == "" || apiKey == "" || baseURL == "" {
		defaultModel := r.defaultSwarmModel()
		if model == "" {
			model = defaultModel.model
		}
		if apiKey == "" {
			apiKey = defaultModel.apiKey
		}
		if baseURL == "" {
			baseURL = defaultModel.baseURL
		}
	}
	var seed *int
	if rawSeed, ok := raw["seed"]; ok && rawSeed != nil {
		if intVal := pythonInt(rawSeed); intVal != nil {
			seed = intVal
		}
	}
	return &agent.LLMConfig{Model: model, APIKey: apiKey, BaseURL: baseURL, Seed: seed}
}

// ──────────────────────────── 辅助 ────────────────────────────

// currentConfigBase 当前配置基。
func (r *SkillTaxonomyRuntime) currentConfigBase() map[string]any {
	if r.configBase != nil {
		return r.configBase
	}
	return map[string]any{}
}

// swarmDefaultModel 缺省模型三元组（对齐 SwarmLLMConfig.from_default_model 的
// 消费切片：model/api_key/base_url；解析失败回退空三元组——Core 非严格构建器
// 有确定性 fallback，应用层不得在此失败）。
type swarmDefaultModel struct {
	model   string
	apiKey  string
	baseURL string
}

// defaultSwarmModel 缺省模型解析（对齐 from_default_model + from_model_entry
// 的消费切片：defaults 默认项 → model_client_config 三键）。
func (r *SkillTaxonomyRuntime) defaultSwarmModel() swarmDefaultModel {
	cfg := r.currentConfigBase()
	defaults := config.GetDefaultModels(cfg)
	if len(defaults) == 0 {
		return swarmDefaultModel{}
	}
	entry := defaults[0]
	for _, item := range defaults {
		if isDefaultTrue(item) {
			entry = item
			break
		}
	}
	clientConfig, _ := entry["model_client_config"].(map[string]any)
	requestConfig, _ := entry["model_config_obj"].(map[string]any)
	model := strings.TrimSpace(orStr3(
		mapGet(requestConfig, "model"), mapGet(requestConfig, "model_name"),
		mapGet(clientConfig, "model_name"), mapGet(clientConfig, "model")))
	apiKey := strings.TrimSpace(mapGet(clientConfig, "api_key"))
	baseURL := strings.TrimSpace(mapGet(clientConfig, "api_base"))
	return swarmDefaultModel{model: model, apiKey: apiKey, baseURL: baseURL}
}

// isDefaultTrue is_default 判定。
func isDefaultTrue(entry map[string]any) bool {
	v, ok := entry["is_default"]
	if !ok {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true") || t == "1"
	}
	return false
}

// mapGet map 键字符串。
func mapGet(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return pyStrAnyT(m[key])
}

// strOr2 双源 or。
func strOr2(primary, fallback any) string {
	if s := pyStrAnyT(primary); s != "" {
		return s
	}
	return pyStrAnyT(fallback)
}

// orStr3 多源 or。
func orStr3(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// pyStrAnyT any → string（nil 安全）。
func pyStrAnyT(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// applyBuildConfigFields 字段白名单过滤装配（对齐 allowed={item.name} 过滤 +
// SkillIndexBuildConfig(**values)：字符串/数值/布尔逐型赋值）。
func applyBuildConfigFields(buildCfg *agent.SkillIndexBuildConfig, raw map[string]any) {
	if raw == nil {
		return
	}
	assignString := func(key string, dst *string) {
		if v, ok := raw[key]; ok {
			*dst = strings.TrimSpace(pyStrAnyT(v))
		}
	}
	assignInt := func(key string, dst *int) {
		if v, ok := raw[key]; ok {
			if n := pythonInt(v); n != nil {
				*dst = *n
			}
		}
	}
	assignFloat := func(key string, dst *float64) {
		if v, ok := raw[key]; ok {
			switch t := v.(type) {
			case float64:
				*dst = t
			case int:
				*dst = float64(t)
			}
		}
	}
	assignBool := func(key string, dst *bool) {
		if v, ok := raw[key]; ok {
			switch t := v.(type) {
			case bool:
				*dst = t
			case string:
				*dst = t == "true" || t == "1" || t == "yes" || t == "on"
			}
		}
	}
	assignInt("max_depth", &buildCfg.MaxDepth)
	assignInt("branching_factor", &buildCfg.BranchingFactor)
	assignInt("max_workers", &buildCfg.MaxWorkers)
	assignInt("max_retries", &buildCfg.MaxRetries)
	assignFloat("request_timeout_seconds", &buildCfg.RequestTimeoutSeconds)
	assignFloat("total_timeout_seconds", &buildCfg.TotalTimeoutSeconds)
	assignInt("classification_batch_limit", &buildCfg.ClassificationBatchLimit)
	if v, ok := raw["root_categories"]; ok {
		buildCfg.RootCategories = v
	}
	assignBool("caching", &buildCfg.Caching)
	assignInt("context_window", &buildCfg.ContextWindow)
	assignInt("max_output_tokens", &buildCfg.MaxOutputTokens)
	assignInt("discovery_seed", &buildCfg.DiscoverySeed)
	assignBool("postprocess_enabled", &buildCfg.PostprocessEnabled)
	assignInt("postprocess_max_passes", &buildCfg.PostprocessMaxPasses)
	assignInt("postprocess_min_skills", &buildCfg.PostprocessMinSkills)
	assignBool("equivalence_enabled", &buildCfg.EquivalenceEnabled)
	assignInt("equivalence_max_groups_per_parent", &buildCfg.EquivalenceMaxGroupsPerParent)
	assignBool("equivalence_allow_singleton_groups", &buildCfg.EquivalenceAllowSingletonGroups)
	assignFloat("equivalence_min_lexical_similarity", &buildCfg.EquivalenceMinLexicalSimilarity)
	assignBool("deterministic_prompts", &buildCfg.DeterministicPrompts)
	assignString("prompt_fingerprint_version", &buildCfg.PromptFingerprintVersion)
	assignBool("cache_observability", &buildCfg.CacheObservability)
	assignBool("skill_profiles_enabled", &buildCfg.SkillProfilesEnabled)
	assignBool("skill_profile_select_rules_enabled", &buildCfg.SkillProfileSelectRulesEnabled)
	assignInt("skill_profile_batch_size", &buildCfg.SkillProfileBatchSize)
	assignInt("skill_profile_description_limit", &buildCfg.SkillProfileDescriptionLimit)
	assignInt("skill_profile_rule_limit", &buildCfg.SkillProfileRuleLimit)
	assignFloat("incremental_max_change_ratio", &buildCfg.IncrementalMaxChangeRatio)
	assignFloat("incremental_min_add_confidence", &buildCfg.IncrementalMinAddConfidence)
	assignFloat("incremental_min_add_confidence_margin", &buildCfg.IncrementalMinAddConfidenceMargin)
	assignFloat("incremental_branch_imbalance_ratio", &buildCfg.IncrementalBranchImbalanceRatio)
	assignBool("generate_tree_html", &buildCfg.GenerateTreeHTML)
	assignBool("preserve_previous_index_on_failure", &buildCfg.PreservePreviousIndexOnFailure)
	assignBool("strict_failure", &buildCfg.StrictFailure)
}

// pythonInt int 提取（Python int() 单键转换）。
func pythonInt(v any) *int {
	switch t := v.(type) {
	case int:
		return &t
	case float64:
		i := int(t)
		return &i
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n); err == nil {
			return &n
		}
	}
	return nil
}

// expandUserT ~ 展开。
func expandUserT(path string) string {
	if strings.HasPrefix(path, "~") {
		home := homeDirT()
		if home == "" {
			return path
		}
		return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
	}
	return path
}

// homeDirT HOME 读取。
func homeDirT() string { return os.Getenv("HOME") }
