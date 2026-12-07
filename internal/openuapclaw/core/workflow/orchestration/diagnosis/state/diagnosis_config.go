package state

// ──────────────────────────── 导入 ────────────────────────────

import (
	"os"
	"path/filepath"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 结构体 ────────────────────────────

// WorkflowConfig 诊断工作流自有配置（独立文件 diagnosis_workflow.yaml，spec 31.3 §5
// 2026-11-30 拍板）。内容边界：诊断域自有参数进本文件（轮数/未来 31.4-31.8 节点级
// 阈值）；LLM/embedding 配置**不进不镜像**——视觉模型 → config.yaml models.vision。
// 2026-12-06 收窄勘误：组件清单/Funnel 阈值段退役（组件判定整体收窄，漏斗随改删）。
type WorkflowConfig struct {
	// GuidanceRoundsLimit 引导轮数上限（开放式卡与判别式引导合并计数）
	GuidanceRoundsLimit int `yaml:"guidance_rounds_limit"`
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

// ──────────────────────────── 常量 ────────────────────────────

const (
	// workflowConfigFileName 配置文件名（与 config.yaml 同目录）
	workflowConfigFileName = "diagnosis_workflow.yaml"
	// defaultGuidanceRoundsLimit 默认轮数上限（2026-11-29 拍板默认 2）
	defaultGuidanceRoundsLimit = 2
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
// （轮数 2），不阻塞启动。解析失败 Warn 回落默认。
func LoadWorkflowConfig(dir string) *WorkflowConfig {
	cfg := &WorkflowConfig{
		GuidanceRoundsLimit: defaultGuidanceRoundsLimit,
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
	if loaded.QueryRewrite != "" {
		cfg.QueryRewrite = loaded.QueryRewrite
	}
	return cfg
}
