package symphony

// adapter.go JiuwenSwarm 对公开 openjiuwen.symphony API 的适配器
// （一比一对齐 adapter.py 162 行）。

import (
	"context"
	"strings"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ScanResultCapabilityProvider 经 CapabilityProvider 暴露单个不可变 core 扫描结果
// （对齐 adapter.py:23）。
type ScanResultCapabilityProvider struct {
	// Result 扫描结果
	Result *fingerprint.ScanResult
}

// FingerprintArtifactCapabilityProvider 经 CapabilityProvider 暴露单个不可变
// 指纹工件（对齐 adapter.py:41；Python artifact.fingerprints 即 core
// CapabilityFingerprint 元组——Go 直取 models.FingerprintArtifact）。
type FingerprintArtifactCapabilityProvider struct {
	// Artifact 指纹工件
	Artifact *models.FingerprintArtifact
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Capabilities 能力列表（对齐 adapter.py:28 capabilities；Go 无 async——批一同步约定）。
func (p *ScanResultCapabilityProvider) Capabilities(ctx context.Context) ([]*models.CapabilityDescriptor, error) {
	return p.Result.Capabilities, nil
}

// SourceSnapshot 源快照（对齐 adapter.py:31；Go scanner 既有 SourceSnapshot 方法）。
func (p *ScanResultCapabilityProvider) SourceSnapshot(ctx context.Context) (*models.SourceSnapshot, error) {
	return p.Result.SourceSnapshot(), nil
}

// InventorySnapshot 原子库存（对齐 adapter.py:34）。
func (p *ScanResultCapabilityProvider) InventorySnapshot(ctx context.Context) (*models.SourceSnapshot, []*models.CapabilityDescriptor, error) {
	return p.Result.SourceSnapshot(), p.Result.Capabilities, nil
}

// InventoryFingerprints 指纹形态原子库存（adapter.py:53 以 Fingerprint 列表承载，
// 供 core 指纹服务直连）。
func (p *ScanResultCapabilityProvider) InventoryFingerprints(ctx context.Context) (*models.SourceSnapshot, []*models.CapabilityDescriptor, error) {
	return p.InventorySnapshot(ctx)
}

// Capabilities 能力列表（对齐 adapter.py:47；指纹工件形态）。
func (p *FingerprintArtifactCapabilityProvider) Capabilities(ctx context.Context) ([]*models.CapabilityFingerprint, error) {
	out := make([]*models.CapabilityFingerprint, 0, len(p.Artifact.Fingerprints))
	for i := range p.Artifact.Fingerprints {
		out = append(out, &p.Artifact.Fingerprints[i])
	}
	return out, nil
}

// SourceSnapshot 源快照（对齐 adapter.py:50）。
func (p *FingerprintArtifactCapabilityProvider) SourceSnapshot(ctx context.Context) (*models.SourceSnapshot, error) {
	return p.Artifact.SourceSnapshot, nil
}

// InventorySnapshot 原子库存（对齐 adapter.py:53）。
func (p *FingerprintArtifactCapabilityProvider) InventorySnapshot(ctx context.Context) (*models.SourceSnapshot, []*models.CapabilityFingerprint, error) {
	capabilities, err := p.Capabilities(ctx)
	if err != nil {
		return nil, nil, err
	}
	return p.Artifact.SourceSnapshot, capabilities, nil
}

// FingerprintSettingsFromSwarm 应用配置 → core 指纹契约（对齐 adapter.py:59；
// defaults 各缺省字段经 DefaultFingerprintSettings 承载——dataclass 默认语义）。
func FingerprintSettingsFromSwarm(config *swarmcommon.SymphonyConfig, llmConfig *LLMConfig) *fingerprint.FingerprintSettings {
	defaults := fingerprint.DefaultFingerprintSettings()
	extraction := config.Fingerprint.Extraction
	bodyLimit := defaults.BodyLimit
	if extraction.BodyLimit != nil {
		bodyLimit = *extraction.BodyLimit
	}
	signature := ""
	if llmConfig != nil {
		signature = LLMConfigSignature(llmConfig)
	}
	return &fingerprint.FingerprintSettings{
		EnableLLMExtraction:       llmConfig != nil,
		EnableLLMEvaluation:       false,
		BatchSize:                 extraction.BatchSize,
		MaxConcurrency:            extraction.Workers,
		BodyLimit:                 bodyLimit,
		LLMMaxTokens:              nil,
		LLMTimeout:                defaults.LLMTimeout,
		EvidenceTextLimit:         defaults.EvidenceTextLimit,
		CacheEnabled:              true,
		ExtractionProtocolVersion: defaults.ExtractionProtocolVersion,
		EvaluationProtocolVersion: defaults.EvaluationProtocolVersion,
		ConfigurationSignature:    signature,
	}
}

// CandidateIDsFromSkillIDs 技能 ID → 候选短名单（对齐 adapter.py:90；
// None→nil、非列表→空、去空去重保序）。
func CandidateIDsFromSkillIDs(value []string) []string {
	if value == nil {
		return nil
	}
	output := []string{}
	seen := map[string]bool{}
	for _, item := range value {
		candidateID := strings.TrimSpace(item)
		if candidateID != "" && !seen[candidateID] {
			output = append(output, candidateID)
			seen[candidateID] = true
		}
	}
	return output
}

// OrchestrationConfigFromSwarm swarm 配置 → 编排配置（对齐 adapter.py:99）。
func OrchestrationConfigFromSwarm(config *swarmcommon.SymphonyConfig, mode string) (*orchestration.OrchestrationConfig, error) {
	orchestrationCfg := config.Orchestration
	if mode == "" {
		mode = orchestrationCfg.Mode
	}
	return orchestration.NewOrchestrationConfig(
		mode,
		orchestrationCfg.TopK,
		orchestrationCfg.MaxDepth,
		orchestrationCfg.MinEdgeConfidence,
		swarmcommon.EvolutionFlowEnabled(config),
	)
}

// GraphBuildOrchestrationConfigFromSwarm 使用构建期关系阈值而不改规划策略
// （对齐 adapter.py:112）。
func GraphBuildOrchestrationConfigFromSwarm(config *swarmcommon.SymphonyConfig) (*orchestration.OrchestrationConfig, error) {
	orchestrationCfg := config.Orchestration
	return orchestration.NewOrchestrationConfig(
		orchestrationCfg.Mode,
		orchestrationCfg.TopK,
		orchestrationCfg.MaxDepth,
		config.Build.MinEdgeConfidence,
		swarmcommon.EvolutionFlowEnabled(config),
	)
}

// GraphConfigFromSwarm swarm 配置 → 图谱配置字典（对齐 adapter.py:121；
// dataclass asdict(build) 等价承载——Python BuildConfig 字段即该五键）。
func GraphConfigFromSwarm(config *swarmcommon.SymphonyConfig) map[string]any {
	build := config.Build
	return map[string]any{
		"workers":                           build.Workers,
		"batch_size":                        build.BatchSize,
		"max_candidates_per_skill_relation": build.MaxCandidatesPerSkillRelation,
		"require_consensus":                 build.RequireConsensus,
		"min_edge_confidence":               build.MinEdgeConfidence,
	}
}

// LLMConfigSignature 哈希全部影响 client 的设置且不保留敏感文本
// （对齐 adapter.py:151——即 identity_digest 转发）。
func LLMConfigSignature(config *LLMConfig) string {
	return config.IdentityDigest()
}

// ModelFromConfig 由配置构造模型（对齐 adapter.py:157）。
func ModelFromConfig(config *LLMConfig) (*corellm.Model, error) {
	return config.CreateModel()
}

// ModelResponseObserverFromConfig 由配置构造响应观察者（对齐 adapter.py:161）。
func ModelResponseObserverFromConfig(config *LLMConfig) func(response any, stage string, operation any) {
	return CreateModelResponseObserver(config)
}
