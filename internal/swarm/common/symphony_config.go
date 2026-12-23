package common

// symphony_config.go Symphony 运行时配置（一比一对齐 jiuwenswarm/common/symphony_config.py 307 行；
// 2026-12-20 批二缺口拍板：整文件落）。
// 既有 internal/common/config/symphony.go 三开关函数为 16.x 期部分落点——本文件
// 为 Python 真相同名函数的完整承载，旧函数保留至消费方切换（规则 8 销账见计划表）。

import (
	"fmt"
	configutil "github.com/uapclaw/uapclaw-go/internal/common/config"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ──────────────────────────── 常量 ────────────────────────────

// 默认值族（对齐 symphony_config.py:12-31 逐条）。
const (
	DefaultFingerprintExtractionWorkers   = 1
	DefaultFingerprintExtractionBatchSize = 1
	DefaultFingerprintScanMaxDepthIsSet   = false // DEFAULT_FINGERPRINT_SCAN_MAX_DEPTH = None
	DefaultBuildWorkers                   = 1
	DefaultBuildMatcherBatchSize          = 12
	DefaultBuildMaxCandidatesPerSkillRel  = 32
	DefaultBuildRequireConsensus          = false
	DefaultBuildMinEdgeConfidence         = 0.5
	DefaultSymphonyEnabled                = false
	DefaultEvolutionEnabled               = false
	DefaultFlowMinSuccesses               = 3
	DefaultFlowMinPackSuccessRate         = 0.8
	DefaultOrchestrationMode              = "fast"
	DefaultOrchestrationTopK              = 3
	DefaultOrchestrationMaxDepth          = 4
	DefaultOrchestrationMinEdgeConfidence = 0.5
)

// ──────────────────────────── 结构体 ────────────────────────────

// SymphonyPathsConfig 路径配置（对齐 symphony_config.py:34）。
type SymphonyPathsConfig struct {
	// SkillsRoot 技能根目录
	SkillsRoot string
	// GraphDir 图谱目录
	GraphDir string
}

// FingerprintScanConfig 指纹扫描配置（对齐 symphony_config.py:40；max_depth None=未设）。
type FingerprintScanConfig struct {
	// MaxDepth 最大扫描深度（nil=未设）
	MaxDepth *int
}

// FingerprintExtractionConfig 指纹抽取配置（对齐 symphony_config.py:44）。
type FingerprintExtractionConfig struct {
	// Workers 并发数
	Workers int
	// BatchSize 批大小
	BatchSize int
	// BodyLimit 请求体上限（nil=默认）
	BodyLimit *int
}

// SymphonyFingerprintConfig 指纹配置（对齐 symphony_config.py:52）。
type SymphonyFingerprintConfig struct {
	// Scan 扫描
	Scan FingerprintScanConfig
	// Extraction 抽取
	Extraction FingerprintExtractionConfig
}

// SymphonyBuildConfig 构建配置（对齐 symphony_config.py:60）。
type SymphonyBuildConfig struct {
	// Workers 并发数
	Workers int
	// BatchSize matcher 批大小
	BatchSize int
	// MaxCandidatesPerSkillRelation 每关系候选上限
	MaxCandidatesPerSkillRelation int
	// RequireConsensus 是否共识双签
	RequireConsensus bool
	// MinEdgeConfidence 边置信度下限（构建期）
	MinEdgeConfidence float64
}

// SymphonyFlowDistillConfig Flow 沉淀开关与阈值（对齐 symphony_config.py:71）。
type SymphonyFlowDistillConfig struct {
	// Enabled 开关
	Enabled bool
	// MinSuccesses 最小成功次数（同时约束 Core 两个判级阶段）
	MinSuccesses int
	// MinPackSuccessRate 包成功率下限
	MinPackSuccessRate float64
}

// SymphonyEvolutionConfig 演化配置（对齐 symphony_config.py:80）。
type SymphonyEvolutionConfig struct {
	// Flow Flow 沉淀
	Flow SymphonyFlowDistillConfig
}

// SymphonyOrchestrationConfig 编排配置（对齐 symphony_config.py:95）。
type SymphonyOrchestrationConfig struct {
	// Mode 规划模式（fast/beam）
	Mode string
	// TopK 束宽
	TopK int
	// MaxDepth 最大深度
	MaxDepth int
	// MinEdgeConfidence 边置信度下限（规划期）
	MinEdgeConfidence float64
}

// SymphonyConfig 顶层（对齐 symphony_config.py:103）。
type SymphonyConfig struct {
	// Enabled 总开关
	Enabled bool
	// Paths 路径
	Paths SymphonyPathsConfig
	// Fingerprint 指纹
	Fingerprint SymphonyFingerprintConfig
	// Build 构建
	Build SymphonyBuildConfig
	// Evolution 演化
	Evolution SymphonyEvolutionConfig
	// Orchestration 编排
	Orchestration SymphonyOrchestrationConfig
}

// ──────────────────────────── 导出函数 ────────────────────────────

// EvolutionFlowEnabled 读 Flow 开关，兼容只设 evolution.enabled 的测试替身
// （对齐 symphony_config.py:84 evolution_flow_enabled）。
func EvolutionFlowEnabled(config any) bool {
	// Go 结构体消费方走类型断言；map 形态承载测试替身
	switch cfg := config.(type) {
	case *SymphonyConfig:
		return cfg.Evolution.Flow.Enabled
	case map[string]any:
		evolution := dictOrEmptyAny(cfg["evolution"])
		flow := dictOrEmptyAny(evolution["flow"])
		if _, exists := flow["enabled"]; exists {
			return pyBoolOf(flow["enabled"])
		}
		return pyBoolOf(evolution["enabled"])
	default:
		return false
	}
}

// LoadSymphonyConfig 读取并归一 config.yaml 的 symphony 段（对齐 symphony_config.py:110；
// config nil 时 Go 侧经 ConfigProvider 注入——语言层承载见 configProvider）。
func LoadSymphonyConfig(config map[string]any) (*SymphonyConfig, error) {
	if config == nil {
		configProviderMu.Lock()
		if configProvider == nil {
			configProvider = defaultConfigProvider
		}
		loader := configProvider
		configProviderMu.Unlock()
		loaded, err := loader()
		if err != nil {
			return nil, err
		}
		config = loaded
	}
	raw := dictOrEmptyAny(config["symphony"])
	return SymphonyConfigFromDict(raw), nil
}

// DefaultSymphonyConfig 默认配置（对齐 symphony_config.py:125）。
func DefaultSymphonyConfig() *SymphonyConfig {
	return SymphonyConfigFromDict(map[string]any{})
}

// SymphonyConfigFromDict 由字典构造（对齐 symphony_config.py:129
// symphony_config_from_dict，步骤顺序照搬）。
func SymphonyConfigFromDict(raw map[string]any) *SymphonyConfig {
	data := mappingAny(raw)
	paths := mappingAny(data["paths"])
	fingerprint := mappingAny(data["fingerprint"])
	scan := mappingAny(fingerprint["scan"])
	extraction := mappingAny(fingerprint["extraction"])
	build := mappingAny(data["build"])
	evolution := mappingAny(data["evolution"])
	flowCfg := mappingAny(evolution["flow"])
	flowEnabled := flowCfg["enabled"]
	if flowEnabled == nil {
		flowEnabled = evolution["enabled"]
	}
	orchestration := mappingAny(data["orchestration"])

	return &SymphonyConfig{
		Enabled: ResolveSymphonyEnabledFlag(data["enabled"]),
		Paths: SymphonyPathsConfig{
			SkillsRoot: ResolveConfigPath(paths["skills_root"], filepath.Join(AgentWorkspaceDirForSymphony(), "skills")),
			GraphDir:   ResolveConfigPath(paths["graph_dir"], filepath.Join(AgentWorkspaceDirForSymphony(), "symphony", "graph")),
		},
		Fingerprint: SymphonyFingerprintConfig{
			Scan: FingerprintScanConfig{
				MaxDepth: OptionalNonNegativeInt(scan["max_depth"], nil),
			},
			Extraction: FingerprintExtractionConfig{
				Workers:   PositiveInt(extraction["workers"], DefaultFingerprintExtractionWorkers),
				BatchSize: PositiveInt(extraction["batch_size"], DefaultFingerprintExtractionBatchSize),
				BodyLimit: OptionalBodyLimit(extraction["body_limit"], nil),
			},
		},
		Build: SymphonyBuildConfig{
			Workers:                       PositiveInt(build["workers"], DefaultBuildWorkers),
			BatchSize:                     PositiveInt(build["batch_size"], DefaultBuildMatcherBatchSize),
			MaxCandidatesPerSkillRelation: PositiveInt(build["max_candidates_per_skill_relation"], DefaultBuildMaxCandidatesPerSkillRel),
			RequireConsensus:              ConfigBool(build["require_consensus"], DefaultBuildRequireConsensus),
			MinEdgeConfidence:             ClampedFloat(build["min_edge_confidence"], DefaultBuildMinEdgeConfidence),
		},
		Evolution: SymphonyEvolutionConfig{
			Flow: SymphonyFlowDistillConfig{
				// enabled 移到 flow 下；旧配置（enabled 在 evolution 层）向后兼容
				Enabled:            ResolveSymphonyEvolutionEnabledFlag(flowEnabled),
				MinSuccesses:       PositiveInt(flowCfg["min_successes"], DefaultFlowMinSuccesses),
				MinPackSuccessRate: ClampedFloat(flowCfg["min_pack_success_rate"], DefaultFlowMinPackSuccessRate),
			},
		},
		Orchestration: SymphonyOrchestrationConfig{
			Mode:              OrchestrationMode(orchestration["mode"], DefaultOrchestrationMode),
			TopK:              PositiveInt(orchestration["top_k"], DefaultOrchestrationTopK),
			MaxDepth:          PositiveInt(orchestration["max_depth"], DefaultOrchestrationMaxDepth),
			MinEdgeConfidence: ClampedFloat(orchestration["min_edge_confidence"], DefaultOrchestrationMinEdgeConfidence),
		},
	}
}

// ResolveSymphonyEnabledFlag 解析显式开关或继承代码默认（对齐 symphony_config.py:232）。
func ResolveSymphonyEnabledFlag(value any) bool {
	return ConfigBool(value, DefaultSymphonyEnabled)
}

// ResolveSymphonyEvolutionEnabledFlag 解析显式演化开关或继承代码默认
// （对齐 symphony_config.py:237）。
func ResolveSymphonyEvolutionEnabledFlag(value any) bool {
	return ConfigBool(value, DefaultEvolutionEnabled)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// configProvider get_config 注入缝（Python from jiuwenswarm.common.config import
// get_config 的语言层承载）。生产缺省直读 config.yaml（与 legacyConfigMap/
// swarmLoadConfig 同款惯例——D-16.7-5.2 勘误后语义）；注入缝仅测试面使用
// （orchestration rail coverage / build chain 套件替换真身）。
// configProviderMu 保护注入缝的读写（22.10 批竞态防线）：后台构建 goroutine
// 与热重载/测试装配可能并发访问该全局。
var (
	configProvider   func() (map[string]any, error)
	configProviderMu sync.Mutex
)

// defaultConfigProvider 默认读取缝（D-16.7-5.2 勘误：原实现恒回空 map，导致
// symphony 工具集 invoke 期 IsEnabled(nil) 恒 false——Python load_symphony_config
// (None) 是 get_config() or {} 直读全局配置（symphony_config.py:112-118），非注入。
func defaultConfigProvider() (map[string]any, error) {
	c, err := configutil.New("", configutil.WithNormalize(configutil.NormalizeConfig))
	if err != nil {
		return map[string]any{}, err
	}
	return c.Load()
}

// AgentWorkspaceDirForSymphony 工作区目录（对齐 get_agent_workspace_dir；
// 真身 internal/common/workspace.AgentWorkspaceDir——防环经本包转发承载）。
func AgentWorkspaceDirForSymphony() string {
	if workspaceDirProvider != nil {
		return workspaceDirProvider()
	}
	return defaultWorkspaceDir()
}

// workspaceDirProvider 工作区目录注入缝。
var workspaceDirProvider func() string

// defaultWorkspaceDir 缺省工作区（cwd 对齐 Python Path.cwd() 家族缺省行为）。
func defaultWorkspaceDir() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	return dir
}

// mappingAny 非 dict 回空 dict（对齐 _mapping）。
func mappingAny(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// dictOrEmptyAny 同 mappingAny（evolution_flow_enabled 内局部形态）。
func dictOrEmptyAny(value any) map[string]any { return mappingAny(value) }

// pyBoolOf 等价 bool(value)。
func pyBoolOf(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	case int:
		return v != 0
	default:
		return value != nil
	}
}

// ResolveConfigPath 路径解析（对齐 _resolve_path：空回落 default.resolve()，
// 非空 expanduser().resolve()）。
func ResolveConfigPath(value any, defaultPath string) string {
	text := strings.TrimSpace(fmt.Sprintf("%v", value))
	if text == "" || text == "<nil>" {
		return absPath(defaultPath)
	}
	return absPath(expandUser(text))
}

// PositiveInt 正整数归一（对齐 _positive_int：解析失败回 default，max(1,·)）。
func PositiveInt(value any, defaultValue int) int {
	parsed, ok := parseIntValue(value)
	if !ok {
		return defaultValue
	}
	if parsed < 1 {
		return 1
	}
	return parsed
}

// OptionalNonNegativeInt 可选非负 int（对齐 _optional_non_negative_int）。
func OptionalNonNegativeInt(value any, defaultValue *int) *int {
	if value == nil || strings.TrimSpace(fmt.Sprintf("%v", value)) == "" {
		return defaultValue
	}
	parsed, ok := parseIntValue(value)
	if !ok {
		return defaultValue
	}
	if parsed < 0 {
		parsed = 0
	}
	return &parsed
}

// OptionalBodyLimit 可选 body 上限（对齐 _optional_body_limit：≤0 → nil）。
func OptionalBodyLimit(value any, defaultValue *int) *int {
	if value == nil || strings.TrimSpace(fmt.Sprintf("%v", value)) == "" {
		return defaultValue
	}
	parsed, ok := parseIntValue(value)
	if !ok {
		return defaultValue
	}
	if parsed > 0 {
		return &parsed
	}
	return nil
}

// ClampedFloat 钳制 [0,1] 浮点（对齐 _clamped_float）。
func ClampedFloat(value any, defaultValue float64) float64 {
	parsed, ok := parseFloatValue(value)
	if !ok {
		return defaultValue
	}
	if parsed < 0 {
		return 0
	}
	if parsed > 1 {
		return 1
	}
	return parsed
}

// ConfigBool 宽松布尔（对齐 _bool：bool 直取/None 回默认/1 true yes on/0 false no off）。
func ConfigBool(value any, defaultValue bool) bool {
	if v, ok := value.(bool); ok {
		return v
	}
	if value == nil {
		return defaultValue
	}
	text := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", value)))
	switch text {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return defaultValue
}

// OrchestrationMode 模式归一（对齐 _orchestration_mode：非法 raise 文案逐字）。
func OrchestrationMode(value any, defaultValue string) string {
	text := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", value)))
	if text == "" || text == "<nil>" {
		return defaultValue
	}
	if text == "fast" || text == "beam" {
		return text
	}
	panic(fmt.Sprintf("Unsupported Symphony orchestration mode: %v", value))
}

// parseIntValue int 解析（TypeError/ValueError → false）。
func parseIntValue(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	case string:
		var parsed int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &parsed); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

// parseFloatValue float 解析。
func parseFloatValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case string:
		var parsed float64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%g", &parsed); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

// absPath 绝对化（resolve() 承载）。
func absPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// expandUser ~ 展开（Path.expanduser 承载）。
func expandUser(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// ConfigProvider 读取当前配置读取缝（测试/装配面取值用）。
func ConfigProvider() (map[string]any, error) {
	configProviderMu.Lock()
	loader := configProvider
	configProviderMu.Unlock()
	if loader == nil {
		return nil, nil
	}
	return loader()
}

// SetSymphonyConfigLoader 注入 config.yaml 读取缝（对齐 load_symphony_config
// 内部 from jiuwenswarm.common.config import get_config 的语言层承载——
// server 侧装配时注入真身，未注入时回空配置）。
func SetSymphonyConfigLoader(loader func() (map[string]any, error)) {
	configProviderMu.Lock()
	defer configProviderMu.Unlock()
	configProvider = loader
}
