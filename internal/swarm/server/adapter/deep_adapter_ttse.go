package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	commmem "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/memory"
)

// deep_adapter_ttse.go DeepAdapter TTSE 装配/热更新/清理/能力枚举面。
// Python: jiuwenswarm/server/runtime/agent_adapter/interface_deep.py:211-340,10263-10595。

// ──────────────────────────── 结构体 ────────────────────────────

// ttseEmbeddingConfig TTSE embedding 配置（api_key/base_url/model 均已 trim 且非空）。
// Python: common/config.py get_ttse_embedding_config
type ttseEmbeddingConfig struct {
	// APIKey embedding 服务密钥
	APIKey string
	// BaseURL embedding 服务基础地址
	BaseURL string
	// Model embedding 模型名
	Model string
}

// ttseAdapterCapabilitySource 包装真实 BaseAgent + SkillManager 的能力枚举源。
// 收口 24.5a D-24.5a-1：tools 走 AbilityManager.ListToolInfo，skills 走 SkillManager。
type ttseAdapterCapabilitySource struct {
	// adapter 所属 DeepAdapter（惰性读 instance/skillManager）
	adapter *DeepAdapter
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ttseDreamInterval Host 固定 dream 间隔（非 follow-up 迭代数）
	// Python: interface_deep.py:211 _TTSE_DREAM_INTERVAL
	ttseDreamInterval = 50
	// ttseDreamMinHours Host 固定 dream 最小间隔小时
	// Python: interface_deep.py:212 _TTSE_DREAM_MIN_HOURS
	ttseDreamMinHours = 24.0
	// ttseDreamTTLDays Host 固定 dream TTL 天数
	// Python: interface_deep.py:213 _TTSE_DREAM_TTL_DAYS
	ttseDreamTTLDays = 90
	// ttseCleanupWaitSecs Host 固定后台清理等待预算（秒）
	// Python: interface_deep.py:217 _TTSE_CLEANUP_WAIT_SECS
	ttseCleanupWaitSecs = 600.0
	// ttseInduceAttemptTimeoutSecs Host 固定诱导单次超时（秒）
	// Python: interface_deep.py:219 _TTSE_INDUCE_ATTEMPT_TIMEOUT_SECS
	ttseInduceAttemptTimeoutSecs = 300.0
	// ttseInduceTotalBudgetSecs Host 固定诱导总预算（秒）
	// Python: interface_deep.py:220 _TTSE_INDUCE_TOTAL_BUDGET_SECS
	ttseInduceTotalBudgetSecs = 300.0
	// ttseBankProfileWork work profile 经验库子目录
	ttseBankProfileWork = "work"
	// ttseBankProfileCode code profile 经验库子目录
	ttseBankProfileCode = "code"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ToolInfos 实现 ttse.CapabilitySource：枚举当前 AbilityManager 工具。
func (s *ttseAdapterCapabilitySource) ToolInfos(ctx context.Context) ([]ttse.CapabilityInfo, error) {
	if s == nil || s.adapter == nil || s.adapter.instance == nil {
		return nil, nil
	}
	am := s.adapter.instance.AbilityManager()
	if am == nil {
		return nil, nil
	}
	infos, err := am.ListToolInfo(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := make([]ttse.CapabilityInfo, 0, len(infos))
	for _, info := range infos {
		if info == nil {
			continue
		}
		out = append(out, ttse.CapabilityInfo{
			Name:        info.GetName(),
			Description: info.GetDescription(),
		})
	}
	return out, nil
}

// Skills 实现 ttse.CapabilitySource：枚举 SkillManager 技能列表。
func (s *ttseAdapterCapabilitySource) Skills(context.Context) ([]ttse.CapabilityInfo, error) {
	if s == nil || s.adapter == nil || s.adapter.skillManager == nil {
		return nil, nil
	}
	rows := s.adapter.skillManager.GetLocalSkills()
	out := make([]ttse.CapabilityInfo, 0, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		name := ttseFirstNonEmptyString(row["name"], row["skill_name"])
		if name == "" {
			continue
		}
		desc := ttseFirstNonEmptyString(row["description"], row["desc"])
		out = append(out, ttse.CapabilityInfo{Name: name, Description: desc})
	}
	return out, nil
}

// ResolveTTSERail 解析会话驻留 TTSE rail（必要时按配置 ensure 挂载）。
// Python: diagnosis/ttse_trigger.py:85-107 _resolve_rail + :50-72 _resident_adapter
func (d *DeepAdapter) ResolveTTSERail(ctx context.Context, sessionID string) *evolution.TTSERail {
	if d == nil {
		return nil
	}
	// 会话子适配器拥有该会话的运行时；有缓存 child 时以 child 为准（不再回退 root）。
	if child := d.getCachedSessionAdapter(sessionID); child != nil {
		if resolver, ok := child.(TTSERailResolver); ok {
			return resolver.ResolveTTSERail(ctx, sessionID)
		}
		return nil
	}
	if d.isCodeAgent {
		return nil
	}
	if rail := d.ttseRailSnapshot(); rail != nil {
		return rail
	}
	if d.instance == nil {
		return nil
	}
	if !ttseEnabledInConfig() {
		return nil
	}
	d.ensureTTSERailRegistered(ctx)
	return d.ttseRailSnapshot()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resolveTTSEModelName 解析 TTSE rail 使用的模型名（缺省回落 gpt-4）。
// Python: interface_deep.py:10301-10409 _build_ttse_rail 的 model_name 取值
func (d *DeepAdapter) resolveTTSEModelName() string {
	modelName := d.defaultModelNameSnapshot()
	if modelName != "" {
		return modelName
	}
	if v, ok := d.configCacheSnapshot()["model_name"].(string); ok && v != "" {
		return v
	}
	return "gpt-4"
}

// ttseEnabledInConfig 判断全局保存配置是否开启 TTSE 挂载。
// Python: diagnosis/ttse_trigger.py:74-83 _ttse_enabled_in_config（读 get_config()）
func ttseEnabledInConfig() bool {
	global := hookscfg.GetGlobalConfigForScope()
	if global == nil {
		return false
	}
	data, err := global.Load()
	if err != nil {
		return false
	}
	return coerceConfigBool(config.TtseConfig(data)["enabled"], false)
}

// updateTTSERail 热重载时就地更新 TTSE rail 的 LLM 与模型名。
// Python: interface_deep.py:12335-12345 _get_current_agent_rails 更新 _ttse_rail
func (d *DeepAdapter) updateTTSERail() {
	if d == nil {
		return
	}
	rail := d.ttseRailSnapshot()
	if rail == nil {
		return
	}
	rail.UpdateLLM(d.modelSnapshot(), d.resolveTTSEModelName())
}

// resolveTTSEConfig 合并全局 yaml react.ttse 与 runtime 覆盖（runtime 键胜出）。
// Python: interface_deep.py:291-308 _merge_ttse_config
func (d *DeepAdapter) resolveTTSEConfig(runtimeConfig map[string]any) map[string]any {
	base := d.configBaseSnapshot()
	if base == nil {
		base = runtimeConfig
	}
	merged := map[string]any{}
	for k, v := range config.TtseConfig(base) {
		merged[k] = v
	}
	runtime := runtimeConfig
	if runtime == nil {
		runtime = d.configCacheSnapshot()
	}
	for k, v := range config.TtseConfig(runtime) {
		merged[k] = v
	}
	return merged
}

// ttseEnabledFromMerged 判断合并后配置是否开启 TTSE。
func ttseEnabledFromMerged(merged map[string]any) bool {
	return coerceConfigBool(merged["enabled"], false)
}

// coerceConfigBool 读取配置布尔（对齐 Python coerce_config_bool）。
func coerceConfigBool(value any, fallback bool) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on", "enabled":
			return true
		case "0", "false", "no", "off", "disabled":
			return false
		}
		return fallback
	case float64:
		return v != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	default:
		return fallback
	}
}

// ttseBankRoot Deep profile 经验库根目录（workspace_dir，不落用户项目目录）。
// Python: interface_deep.py:10263-10266 _ttse_bank_root
func (d *DeepAdapter) ttseBankRoot() string {
	if d != nil && strings.TrimSpace(d.workspaceDir) != "" {
		return d.workspaceDir
	}
	return workspace.AgentWorkspaceDir()
}

// ttseBankPath Deep profile bank.json 路径 <root>/.ttse/work/bank.json。
// Python: interface_deep.py:10267-10273 _ttse_bank_path
func (d *DeepAdapter) ttseBankPath() string {
	return ttseBankPathForProfile(ttseBankProfileWork, d.ttseBankRoot())
}

// ttseBankPathForProfile 拼接 profile 隔离的 bank.json 路径。
func ttseBankPathForProfile(profile, root string) string {
	if strings.TrimSpace(root) == "" {
		root = workspace.AgentWorkspaceDir()
	}
	return filepath.Join(root, ".ttse", profile, "bank.json")
}

// codeTTSEBankRoot Code profile 经验库根（agent 数据区，非 project_dir）。
// Python: interface_code.py:2222-2224 _ttse_bank_root
func codeTTSEBankRoot(projectDir, agentWorkspaceDir string) string {
	_ = projectDir
	if strings.TrimSpace(agentWorkspaceDir) != "" {
		return agentWorkspaceDir
	}
	return workspace.AgentWorkspaceDir()
}

// ttseConsultKnobs 解析 live consult_top_k / consult_retrieve_mode。
// Python: interface_deep.py:10280-10299 _ttse_consult_knobs
func (d *DeepAdapter) ttseConsultKnobs(ttseCfg map[string]any) (int, ttse.ConsultRetrieveMode) {
	topK := intValueOr(ttseCfg["consult_top_k"], 8)
	if topK <= 0 {
		topK = 8
	}
	mode := ttse.NormalizeConsultRetrieveMode(anyStringValue(ttseCfg["consult_retrieve_mode"]))
	return topK, mode
}

// ttseConsultRRFK 解析 consult_rrf_k（缺失/非法/<=0 → 60）。
func ttseConsultRRFK(ttseCfg map[string]any) int {
	val := intValueOr(ttseCfg["consult_rrf_k"], 60)
	if val <= 0 {
		return 60
	}
	return val
}

// intValueOr 把任意数值或数字字符串转为 int，无法转换时回退 fallback。
func intValueOr(value any, fallback int) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case int32:
		return int(v)
	case float64:
		return int(v)
	case float32:
		return int(v)
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return parsed
		}
	}
	return fallback
}

// anyStringValue 把任意值按字符串取出（非字符串返回空串）。
func anyStringValue(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

// ttseFirstNonEmptyString 返回参数中第一个去空白后非空的字符串。
func ttseFirstNonEmptyString(values ...any) string {
	for _, value := range values {
		if s := anyStringValue(value); strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// getTTSEEmbeddingConfig 解析 react.ttse.embedding（其次顶层 ttse.embedding）。
// Python: common/config.py:397-413 get_ttse_embedding_config
func getTTSEEmbeddingConfig(config map[string]any) *ttseEmbeddingConfig {
	if config == nil {
		return nil
	}
	ttse := map[string]any(nil)
	if react, ok := config["react"].(map[string]any); ok {
		if section, ok := react["ttse"].(map[string]any); ok {
			ttse = section
		}
	}
	if ttse == nil {
		if section, ok := config["ttse"].(map[string]any); ok {
			ttse = section
		}
	}
	if ttse == nil {
		return nil
	}
	raw, ok := ttse["embedding"].(map[string]any)
	if !ok || raw == nil {
		return nil
	}
	apiKey := strings.TrimSpace(embeddingFieldString(raw["api_key"]))
	baseURL := strings.TrimSpace(embeddingFieldString(raw["base_url"]))
	model := strings.TrimSpace(embeddingFieldString(raw["model"]))
	if apiKey == "" || baseURL == "" || model == "" {
		return nil
	}
	return &ttseEmbeddingConfig{APIKey: apiKey, BaseURL: baseURL, Model: model}
}

// embeddingFieldString 把 embedding 配置字段按字符串取值（nil 为空串）。
func embeddingFieldString(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", value)
}

// ttseDreamKnobs 返回 Host dream 间隔与最小小时数（测试进程变量可覆盖）。
func ttseDreamKnobs() (int, float64) {
	if os.Getenv("OPENUAPCLAW_TTSE_TEST_DREAM") == "1" {
		return 1, 0
	}
	return ttseDreamInterval, ttseDreamMinHours
}

// buildTTSEEmbeddingProvider 按配置构造 OpenAI-compatible embedding provider（缺字段返回 nil）。
func buildTTSEEmbeddingProvider(merged map[string]any) ttse.EmbeddingProvider {
	embCfg := getTTSEEmbeddingConfig(map[string]any{"react": map[string]any{"ttse": merged}})
	if embCfg == nil {
		return nil
	}
	return commmem.NewOpenAICompatibleEmbeddingProvider(embCfg.APIKey, embCfg.Model, embCfg.BaseURL)
}

// buildTTSERail 为当前 adapter 构造 TTSERail（不注册；失败返回 nil）。
// Python: interface_deep.py:10301-10409 _build_ttse_rail
func (d *DeepAdapter) buildTTSERail(configSnapshot map[string]any) *evolution.TTSERail {
	if d == nil {
		return nil
	}
	llmModel := d.modelSnapshot()
	if llmModel == nil {
		logger.Warn(logComponent).Msg("[JiuWenSwarmDeepAdapter] TTSERail create skipped: model unavailable")
		return nil
	}
	if demandSpanProcessorOf() == nil {
		logger.Warn(logComponent).Msg("[JiuWenSwarmDeepAdapter] TTSERail create skipped: TrajectorySpanProcessor unavailable")
		return nil
	}
	merged := d.resolveTTSEConfig(configSnapshot)
	storePath := d.ttseBankPath()
	evolveEnabled := coerceConfigBool(merged["evolve_enabled"], true)
	injectEnabled := coerceConfigBool(merged["inject_enabled"], true)
	dreamEnabled := coerceConfigBool(merged["dream_enabled"], true)
	consultTopK, consultMode := d.ttseConsultKnobs(merged)
	consultRRFK := ttseConsultRRFK(merged)

	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = storePath
	cfg.EvolveEnabled = evolveEnabled
	cfg.InjectEnabled = injectEnabled
	cfg.DreamEnabled = dreamEnabled
	dreamInterval, dreamMinHours := ttseDreamKnobs()
	cfg.DreamInterval = dreamInterval
	cfg.DreamMinHours = dreamMinHours
	cfg.DreamTTLDays = ttseDreamTTLDays
	cfg.ConsultTopK = consultTopK
	cfg.ConsultRetrieveMode = string(consultMode)
	cfg.ConsultRRFK = consultRRFK
	embedding := buildTTSEEmbeddingProvider(merged)
	cfg.Embedding = embedding
	policy := cfg.InduceLLMPolicy
	policy.AttemptTimeoutSecs = ttseInduceAttemptTimeoutSecs
	policy.TotalBudgetSecs = ttseInduceTotalBudgetSecs
	policy.MaxAttempts = 2
	if policy.BackoffBaseSecs <= 0 {
		policy.BackoffBaseSecs = 1.0
	}
	cfg.InduceLLMPolicy = policy

	modelName := d.resolveTTSEModelName()
	rail := evolution.NewTTSERail(llmModel, modelName, cfg,
		evolution.WithTTSECapabilitySource(&ttseAdapterCapabilitySource{adapter: d}))
	logger.Info(logComponent).
		Str("store_path", storePath).
		Bool("evolve_enabled", evolveEnabled).
		Bool("inject_enabled", injectEnabled).
		Bool("has_embedding", embedding != nil).
		Msg("[JiuWenSwarmDeepAdapter] TTSERail create success")
	return rail
}

// syncTTSERailConfig 热更新 live TTSERail 的开关/路径/consult 参数（不重挂载）。
// Python: interface_deep.py:10411-10476 _sync_ttse_rail_config
func (d *DeepAdapter) syncTTSERailConfig(configSnapshot map[string]any) {
	rail := d.ttseRailSnapshot()
	if rail == nil {
		return
	}
	merged := d.resolveTTSEConfig(configSnapshot)
	evolveEnabled := coerceConfigBool(merged["evolve_enabled"], true)
	injectEnabled := coerceConfigBool(merged["inject_enabled"], true)
	dreamEnabled := coerceConfigBool(merged["dream_enabled"], true)
	consultTopK, consultMode := d.ttseConsultKnobs(merged)
	policy := rail.Config().InduceLLMPolicy
	policy.AttemptTimeoutSecs = ttseInduceAttemptTimeoutSecs
	policy.TotalBudgetSecs = ttseInduceTotalBudgetSecs
	policy.MaxAttempts = 2
	dreamInterval, dreamMinHours := ttseDreamKnobs()
	rc := evolution.TTSERuntimeConfig{
		StorePath:           d.ttseBankPath(),
		EvolveEnabled:       evolveEnabled,
		InjectEnabled:       injectEnabled,
		DreamEnabled:        dreamEnabled,
		DreamInterval:       dreamInterval,
		DreamMinHours:       dreamMinHours,
		DreamTTLDays:        ttseDreamTTLDays,
		ConsultTopK:         consultTopK,
		ConsultRetrieveMode: string(consultMode),
		ConsultRRFK:         ttseConsultRRFK(merged),
		InducePolicy:        policy,
	}
	rail.ApplyRuntimeConfig(rc)
	embedding := buildTTSEEmbeddingProvider(merged)
	if embedding != nil {
		current := rail.Config().Embedding
		if current == nil || current.ID() != embedding.ID() || current.Model() != embedding.Model() {
			rail.AttachEmbedding(embedding)
		}
	}
	logger.Info(logComponent).
		Str("store_path", rc.StorePath).
		Bool("evolve_enabled", evolveEnabled).
		Bool("inject_enabled", injectEnabled).
		Bool("has_embedding", embedding != nil || rail.Config().Embedding != nil).
		Msg("[JiuWenSwarmDeepAdapter] TTSERail config synced")
}

// ensureTTSERailRegistered 构建并注册 TTSERail；已存在则仅刷新配置。
// Python: interface_deep.py:10534-10548 _ensure_ttse_rail_registered
func (d *DeepAdapter) ensureTTSERailRegistered(ctx context.Context) {
	if d == nil || d.instance == nil {
		return
	}
	d.ttseRailLifecycleMu.Lock()
	defer d.ttseRailLifecycleMu.Unlock()
	if rail := d.ttseRailSnapshot(); rail != nil {
		d.syncTTSERailConfig(d.configCacheSnapshot())
		d.markTTSEConsultDirectExposure()
		return
	}
	rail := d.buildTTSERail(d.configCacheSnapshot())
	if rail == nil {
		return
	}
	if err := d.instance.RegisterRail(ctx, rail); err != nil {
		logger.Warn(logComponent).Err(err).Msg("[JiuWenSwarmDeepAdapter] TTSERail register failed")
		return
	}
	d.setTTSERail(rail)
	d.markTTSEConsultDirectExposure()
	logger.Info(logComponent).Msg("[JiuWenSwarmDeepAdapter] TTSERail registered for agent mode")
}

// unconfigureTTSERail 注销当前 TTSERail（失败仅告警，引用先清）。
// Python: interface_deep.py:10550-10563 _unconfigure_ttse_rail
func (d *DeepAdapter) unconfigureTTSERail(ctx context.Context) {
	if d == nil {
		return
	}
	d.ttseRailLifecycleMu.Lock()
	defer d.ttseRailLifecycleMu.Unlock()
	rail := d.ttseRailSnapshot()
	d.setTTSERail(nil)
	if d.instance == nil || rail == nil {
		return
	}
	if err := d.instance.UnregisterRail(ctx, rail); err != nil {
		logger.Warn(logComponent).Err(err).Msg("[JiuWenSwarmDeepAdapter] TTSERail unregister failed")
		return
	}
	logger.Info(logComponent).Msg("[JiuWenSwarmDeepAdapter] TTSERail unregistered")
}

// shouldEagerConsult 判断 TTSE inject 开且 progressive 曝光需要 DIRECT 固定。
// Python: interface_deep.py:311-319 _ttse_consult_should_be_eager
func (d *DeepAdapter) shouldEagerConsult(reactConfig map[string]any) bool {
	merged := d.resolveTTSEConfig(reactConfig)
	if !ttseEnabledFromMerged(merged) {
		return false
	}
	return coerceConfigBool(merged["inject_enabled"], true)
}

// markTTSEConsultDirectExposure 在 ProgressiveToolRail 下保持 ttse_consult 可见。
// Python: interface_deep.py:10478-10532 _mark_ttse_consult_direct_exposure
func (d *DeepAdapter) markTTSEConsultDirectExposure() {
	if d == nil || d.instance == nil || d.ttseRailSnapshot() == nil {
		return
	}
	base := d.configBaseSnapshot()
	cache := d.configCacheSnapshot()
	if !d.shouldEagerConsult(cache) {
		return
	}
	progressiveEnabled := config.ProgressiveToolEnabled(base)
	if !progressiveEnabled {
		progressiveEnabled = config.ProgressiveToolEnabled(cache)
	}
	if !progressiveEnabled {
		return
	}
	d.markTTSEOnAbilityManager(d.instance.AbilityManager())
}

// markTTSEOnAbilityManager 在 ability manager 中把 ttse_consult 卡曝光置为 DIRECT。
func (d *DeepAdapter) markTTSEOnAbilityManager(am agentinterfaces.AbilityManagerInterface) bool {
	if am == nil {
		return false
	}
	ability := am.Get(ttse.TTSEConsultToolName)
	if ability == nil {
		return false
	}
	card, ok := ability.(*tool.ToolCard)
	if !ok || card == nil {
		return false
	}
	card.Exposure = tool.ToolExposureDirect
	card.SetExposureDeclared(true)
	logger.Info(logComponent).
		Str("tool", ttse.TTSEConsultToolName).
		Msg("[JiuWenSwarmDeepAdapter] marked ttse_consult as DIRECT for progressive tools")
	return true
}

// cleanupTTSEBackgroundTasks 会话轮末等待后台 TTSE 归纳（drain）。
// Python: interface_deep.py:10565-10575 _cleanup_ttse_background_tasks
func (d *DeepAdapter) cleanupTTSEBackgroundTasks(ctx context.Context, requestID, sessionID string) {
	if d == nil {
		return
	}
	rail := d.ttseRailSnapshot()
	if rail == nil {
		return
	}
	if err := d.drainTTSERailBackgroundTasks(ctx, rail, ttseCleanupWaitSecs); err != nil {
		logger.Warn(logComponent).
			Err(err).
			Str("request_id", requestID).
			Str("session_id", sessionID).
			Msg("[JiuWenSwarmDeepAdapter] TTSE cleanup failed")
	}
}

// drainTTSERailBackgroundTasks 按 timeoutSecs 预算等待 TTSE 后台任务。
// Python: interface_deep.py:234-276 _drain_ttse_rail_background_tasks
func (d *DeepAdapter) drainTTSERailBackgroundTasks(ctx context.Context, rail *evolution.TTSERail, timeoutSecs float64) error {
	if rail == nil {
		return nil
	}
	if timeoutSecs < 0 {
		timeoutSecs = 0
	}
	return rail.DrainBackgroundTasks(ctx, time.Duration(timeoutSecs*float64(time.Second)))
}
