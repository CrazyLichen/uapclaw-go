package diagnosis

// ──────────────────────────── 导入 ────────────────────────────

import (
	"os"
	"path/filepath"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 结构体 ────────────────────────────

// WorkflowConfig 诊断工作流自有配置（独立文件 diagnosis_workflow.yaml，spec 31.3 §5
// 2026-11-30 拍板）。内容边界：诊断域自有参数进本文件（组件清单/轮数/未来 31.4-31.8
// 节点级阈值）；LLM/embedding 配置**不进不镜像**——视觉模型 → config.yaml models.vision，
// 漏斗② embedder → 知识库检索域配置同源。
type WorkflowConfig struct {
	// GuidanceRoundsLimit 引导轮数上限（开放式卡与判别式引导合并计数）
	GuidanceRoundsLimit int `yaml:"guidance_rounds_limit"`
	// Funnel 组件归属漏斗参数
	Funnel FunnelConfig `yaml:"funnel"`
	// Components 静态组件清单（冷启动兜底；库内聚合并集在图装配时叠加）
	Components []ComponentConfig `yaml:"components"`
	// QueryRewrite 查询改写模式（spec 31.4 §4.2：auto=判别规则说了算；
	// on=恒改写；off=永不触发——纯确定性人工退路）
	QueryRewrite RewriteMode `yaml:"query_rewrite"`
}

// ──────────────────────────── 枚举 ────────────────────────────

// RewriteMode 查询改写模式（spec 31.4 §4.2）
type RewriteMode string

const (
	// RewriteModeAuto 判别规则触发（默认）
	RewriteModeAuto RewriteMode = "auto"
	// RewriteModeOn 恒改写（除单向）
	RewriteModeOn RewriteMode = "on"
	// RewriteModeOff 永不改写
	RewriteModeOff RewriteMode = "off"
)

// defaultRewriteMode 默认改写模式
const defaultRewriteMode = RewriteModeAuto

// FunnelConfig 漏斗②阈值（默认 0.80/0.10 保守值；以真实库日志回调校准，spec §5 校准纪律）
type FunnelConfig struct {
	// MatchThreshold top1 cosine 绝对阈值（宁可 abstain 进卡，不可错归属）
	MatchThreshold float64 `yaml:"match_threshold"`
	// MatchMargin top1−top2 最小间距（间距不足=歧义，不判）
	MatchMargin float64 `yaml:"match_margin"`
}

// ComponentConfig 静态组件条目（name/aliases 精确匹配；description 供漏斗②向量化与卡片展示）
type ComponentConfig struct {
	// Name 组件名
	Name string `yaml:"name"`
	// Aliases 别名表（运维口语惯用称呼，精确匹配用）
	Aliases []string `yaml:"aliases"`
	// Description 组件职责描述
	Description string `yaml:"description"`
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// workflowConfigFileName 配置文件名（与 config.yaml 同目录）
	workflowConfigFileName = "diagnosis_workflow.yaml"
	// defaultGuidanceRoundsLimit 默认轮数上限（2026-11-29 拍板默认 2）
	defaultGuidanceRoundsLimit = 2
	// defaultMatchThreshold 默认 top1 阈值
	defaultMatchThreshold = 0.80
	// defaultMatchMargin 默认 top1-top2 间距
	defaultMatchMargin = 0.10
)

// logComponent 日志组件标识
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 导出函数 ────────────────────────────

// ConfigDir 返回诊断配置所在目录（与 config.yaml 同目录，permissions 域惯例：
// UAPCLAW_CONFIG_DIR env 优先，缺省 ~/.uapclaw）。
func ConfigDir() string {
	if dir := os.Getenv("UAPCLAW_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".uapclaw"
	}
	return filepath.Join(home, ".uapclaw")
}

// LoadWorkflowConfig 从配置目录加载诊断工作流配置；缺文件/缺段 → 全默认值
// （轮数 2 / 阈值 0.80 / 0.10 / 空静态清单），不阻塞启动。解析失败 Warn 回落默认。
func LoadWorkflowConfig(dir string) *WorkflowConfig {
	cfg := &WorkflowConfig{
		GuidanceRoundsLimit: defaultGuidanceRoundsLimit,
		Funnel:              FunnelConfig{MatchThreshold: defaultMatchThreshold, MatchMargin: defaultMatchMargin},
		QueryRewrite:        defaultRewriteMode,
	}
	if dir == "" {
		return cfg
	}
	raw, err := os.ReadFile(filepath.Join(dir, workflowConfigFileName))
	if err != nil {
		logger.Info(logComponent).Msg("diagnosis workflow config not found, using defaults")
		return cfg
	}
	var loaded WorkflowConfig
	if err := yaml.Unmarshal(raw, &loaded); err != nil {
		logger.Warn(logComponent).Err(err).Msg("diagnosis workflow config parse failed, using defaults")
		return cfg
	}
	if loaded.GuidanceRoundsLimit > 0 {
		cfg.GuidanceRoundsLimit = loaded.GuidanceRoundsLimit
	}
	if loaded.Funnel.MatchThreshold > 0 {
		cfg.Funnel.MatchThreshold = loaded.Funnel.MatchThreshold
	}
	if loaded.Funnel.MatchMargin > 0 {
		cfg.Funnel.MatchMargin = loaded.Funnel.MatchMargin
	}
	cfg.Components = loaded.Components
	if loaded.QueryRewrite != "" {
		cfg.QueryRewrite = loaded.QueryRewrite
	}
	return cfg
}
