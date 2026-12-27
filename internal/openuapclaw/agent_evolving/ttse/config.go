package ttse

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EmbeddingProvider 语义去重/向量检索所需的 embedding 接口（窄接口）。
// Python: openjiuwen/core/memory/lite/embeddings.py EmbeddingProvider
type EmbeddingProvider interface {
	// EmbedQuery 生成单条查询向量。
	EmbedQuery(ctx context.Context, text string) ([]float64, error)
	// EmbedDocuments 批量生成文档向量。
	EmbedDocuments(ctx context.Context, texts []string) ([][]float64, error)
	// ID 返回提供者标识（用于指纹回退）。
	ID() string
	// Model 返回模型名（用于指纹回退）。
	Model() string
}

// TTSEConfig TTSE rail 的全部配置项。
// 字段与 Python TTSEConfig dataclass 一一对应；通过 NewTTSEConfig 填充缺省值。
// Python: ttse/config.py TTSEConfig
type TTSEConfig struct {
	// StorePath 共享 FACT/TIP 经验库 JSON 路径（首次写入时创建父目录）。
	StorePath string
	// Embedding 可选 embedding provider（为空时 dedup 走子串、consult 走 BM25）。
	Embedding EmbeddingProvider
	// EmbeddingMaxRPS embedding API 每秒最大调用数（≤0 不节流）。
	EmbeddingMaxRPS float64
	// DedupThreshold 诱导去重余弦阈值。
	DedupThreshold float64
	// TrajCharBudget 诱导轨迹文本字符预算；≤0 表示不截断。
	TrajCharBudget int
	// InjectEnabled 是否注入目录指引并暴露 ttse_consult。
	InjectEnabled bool
	// EvolveEnabled 是否在每轮任务结束后诱导经验。
	EvolveEnabled bool
	// TrajectoryExportEnabled 是否导出 invoke 消息快照供 bench 后置打分（默认关）。
	TrajectoryExportEnabled bool
	// TrajectoryExportPath 导出 JSON 路径；空值回落环境变量。
	TrajectoryExportPath string
	// SuccessThreshold 判定成功阈值（显式分）。
	SuccessThreshold float64
	// InduceLLMPolicy 诱导/blame/synthesize/分类的 LLM 调用策略。
	InduceLLMPolicy llm_resilience.LLMInvokePolicy
	// BatchSize 诱导批量摊销：>1 时缓冲任务并每批一次 induce_batch。
	BatchSize int
	// BatchTrajBudget 批模式下单任务证据字符预算；≤0 不截断。
	BatchTrajBudget int
	// ConsultMaxChars consult 返回正文最大字符数。
	ConsultMaxChars int
	// ConsultMaxRules consult 每轨返回最大规则数。
	ConsultMaxRules int
	// ConsultTopK consult 每轨 top_k。
	ConsultTopK int
	// ConsultRetrieveMode 检索模式：hybrid | embed | bm25。
	ConsultRetrieveMode string
	// ConsultRRFK RRF 融合常数。
	ConsultRRFK int
	// InjectPersistMinSecs 注入时钟防抖落盘最小间隔（秒）。
	InjectPersistMinSecs float64
	// InjectPersistMinHits 注入时钟防抖落盘累计命中数。
	InjectPersistMinHits int
	// DetectMinToolCalls 触发判分前的最小工具调用数。
	DetectMinToolCalls int
	// DetectMaxOutputPaths 提取写路径上限。
	DetectMaxOutputPaths int
	// DetectFinalReplyChars Judge 输入最终回复截断字符数。
	DetectFinalReplyChars int
	// DetectLLMPolicy 一次性 Judge LLM 调用策略。
	DetectLLMPolicy llm_resilience.LLMInvokePolicy
	// DreamEnabled 是否启用周期 Auto-dream。
	DreamEnabled bool
	// DreamInterval 两次 dream 尝试间的非 follow-up 迭代数。
	DreamInterval int
	// DreamMinHours 距上次成功 dream 的最小小时数。
	DreamMinHours float64
	// DreamMinRules 规则数低于此值跳过 merge（prune/purge 仍执行）。
	DreamMinRules int
	// DreamSoftLo embedding 软聚类余弦下界。
	DreamSoftLo float64
	// DreamClusterMinSize 参与 merge 的最小簇大小。
	DreamClusterMinSize int
	// DreamMaxLLMMerges embedding 路径每轨每簇 merge LLM 调用上限。
	DreamMaxLLMMerges int
	// DreamMergeMaxRules 单簇送入 merge prompt 的最大规则数。
	DreamMergeMaxRules int
	// DreamCategoryMaxRules 无 embedding LLM 聚类每批最大规则数。
	DreamCategoryMaxRules int
	// DreamLLMClusterEnabled 无 embedding 时是否允许 LLM Phase1/Phase2 聚类。
	DreamLLMClusterEnabled bool
	// DreamTTLDays 超过该天数未被注入的规则被 prune。
	DreamTTLDays int
	// DreamPruneEnabled 是否启用 TTL prune。
	DreamPruneEnabled bool
	// DreamPurgeTipsEnabled 是否启用 LLM TIP 形态质量 purge。
	DreamPurgeTipsEnabled bool
	// DreamPurgeBatchSize 单次 purge 送入的最大未检查 TIP 数。
	DreamPurgeBatchSize int
	// DreamPurgeMaxChars 单次 purge 的累计字符预算。
	DreamPurgeMaxChars int
	// DreamStatePath 可选 dream-state.json 路径；空则按 store_path 推导。
	DreamStatePath string
	// DreamClustersPath 可选 dream-clusters.json 路径；空则按 store_path 推导。
	DreamClustersPath string
}

// ──────────────────────────── 枚举 ────────────────────────────

// ConsultRetrieveMode consult 检索模式。
type ConsultRetrieveMode string

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ConsultRetrieveHybrid BM25+embedding RRF 融合（默认）。
	ConsultRetrieveHybrid ConsultRetrieveMode = "hybrid"
	// ConsultRetrieveEmbed 优先 embedding ANN，失败回落 BM25。
	ConsultRetrieveEmbed ConsultRetrieveMode = "embed"
	// ConsultRetrieveBM25 仅 BM25 关键词排序。
	ConsultRetrieveBM25 ConsultRetrieveMode = "bm25"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTTSEConfig 返回填充缺省值的 TTSE 配置。
// 缺省值逐项对齐 Python TTSEConfig dataclass 字段缺省。
func NewTTSEConfig() *TTSEConfig {
	cfg := &TTSEConfig{
		StorePath:               ".ttse/bank.json",
		Embedding:               nil,
		EmbeddingMaxRPS:         4.0,
		DedupThreshold:          0.88,
		TrajCharBudget:          0,
		InjectEnabled:           true,
		EvolveEnabled:           true,
		TrajectoryExportEnabled: false,
		TrajectoryExportPath:    "",
		SuccessThreshold:        0.999,
		InduceLLMPolicy:         defaultInduceLLMPolicy(),
		BatchSize:               1,
		BatchTrajBudget:         0,
		ConsultMaxChars:         8000,
		ConsultMaxRules:         40,
		ConsultTopK:             8,
		ConsultRetrieveMode:     string(ConsultRetrieveHybrid),
		ConsultRRFK:             60,
		InjectPersistMinSecs:    30.0,
		InjectPersistMinHits:    16,
		DetectMinToolCalls:      5,
		DetectMaxOutputPaths:    20,
		DetectFinalReplyChars:   1500,
		DetectLLMPolicy:         defaultDetectLLMPolicy(),
		DreamEnabled:            true,
		DreamInterval:           20,
		DreamMinHours:           24.0,
		DreamMinRules:           8,
		DreamSoftLo:             0.72,
		DreamClusterMinSize:     2,
		DreamMaxLLMMerges:       15,
		DreamMergeMaxRules:      20,
		DreamCategoryMaxRules:   80,
		DreamLLMClusterEnabled:  true,
		DreamTTLDays:            90,
		DreamPruneEnabled:       true,
		DreamPurgeTipsEnabled:   true,
		DreamPurgeBatchSize:     100,
		DreamPurgeMaxChars:      16000,
		DreamStatePath:          "",
		DreamClustersPath:       "",
	}
	return cfg
}

// NormalizeConsultRetrieveMode 把 yaml/配置文本归一为 consult 检索模式。
// 未知/空值回落 hybrid。
// Python: config.py:29-34 normalize_consult_retrieve_mode
func NormalizeConsultRetrieveMode(value any) ConsultRetrieveMode {
	raw := strings.ToLower(strings.TrimSpace(anyToString(value)))
	switch ConsultRetrieveMode(raw) {
	case ConsultRetrieveHybrid:
		return ConsultRetrieveHybrid
	case ConsultRetrieveEmbed:
		return ConsultRetrieveEmbed
	case ConsultRetrieveBM25:
		return ConsultRetrieveBM25
	default:
		return ConsultRetrieveHybrid
	}
}

// ResolvedDreamStatePath 返回 dream-state.json 路径（默认与 bank 同目录）。
// Python: config.py:191-196 resolved_dream_state_path
func (c *TTSEConfig) ResolvedDreamStatePath() string {
	if c.DreamStatePath != "" {
		return c.DreamStatePath
	}
	dir := filepath.Dir(c.StorePath)
	if c.StorePath == "" || dir == "." {
		dir = ".ttse"
	}
	return filepath.Join(dir, "dream-state.json")
}

// ResolvedDreamClustersPath 返回 LLM 路径聚类缓存路径（默认 dream/ 子目录）。
// Python: config.py:198-203 resolved_dream_clusters_path
func (c *TTSEConfig) ResolvedDreamClustersPath() string {
	if c.DreamClustersPath != "" {
		return c.DreamClustersPath
	}
	dir := filepath.Dir(c.StorePath)
	if c.StorePath == "" || dir == "." {
		dir = ".ttse"
	}
	return filepath.Join(dir, "dream", "dream-clusters.json")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// defaultInduceLLMPolicy 返回诱导默认策略（Python GENERATE_RECORDS_LLM_POLICY 数值）。
func defaultInduceLLMPolicy() llm_resilience.LLMInvokePolicy {
	return llm_resilience.LLMInvokePolicy{
		AttemptTimeoutSecs: 150,
		TotalBudgetSecs:    300,
		MaxAttempts:        2,
		BackoffBaseSecs:    1.0,
		RetryEmptyResponse: true,
	}
}

// defaultDetectLLMPolicy 返回一次性判分 Judge 默认策略（30s/35s/1 attempt）。
func defaultDetectLLMPolicy() llm_resilience.LLMInvokePolicy {
	return llm_resilience.LLMInvokePolicy{
		AttemptTimeoutSecs: 30.0,
		TotalBudgetSecs:    35.0,
		MaxAttempts:        1,
		BackoffBaseSecs:    1.0,
		RetryEmptyResponse: true,
	}
}

// anyToString 模拟 Python str(value or "") 的宽松字符串化（仅配置标量使用）。
func anyToString(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}
