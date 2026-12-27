package symphony

// build_support.go 构建支撑段（一比一对齐 build.py:562-872 与 service.py
// 缓存/digest 段——归属按 Python 文件段落以注释标注）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	coresymphony "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/evaluation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	coreorchestration "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// ──────────────────────────── 常量 ────────────────────────────

// GraphSourceSchemaVersion 图源快照 schema（对齐 build.py:723）。
const GraphSourceSchemaVersion = "JiuwenSwarm-symphony-graph-source-v2"

// BuildCheckpointSchemaVersion 断点 schema（对齐 build.py:688）。
const BuildCheckpointSchemaVersion = "Symphony-build-checkpoint-v1"

// BuildProgressSkippedEvents 公开进度适配跳过事件（对齐 build.py:618-624）。
var buildProgressSkippedEvents = map[string]bool{
	"build_started": true, "build_published": true, "build_failed": true, "build_cancelled": true,
}

// ──────────────────────────── 结构体 ────────────────────────────

// BuildCheckpoint 构建断点（对齐 build.py:679 _BuildCheckpoint）。
type BuildCheckpoint struct {
	// RunDir 运行目录
	RunDir string
	// Path 断点文件路径
	Path string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewBuildCheckpoint 构造（对齐 build.py:680）。
func NewBuildCheckpoint(runDir string) *BuildCheckpoint {
	return &BuildCheckpoint{RunDir: runDir, Path: filepath.Join(runDir, "checkpoint.json")}
}

// Record 记录阶段（对齐 build.py:683 record；原子替换 + started_at 保留）。
func (c *BuildCheckpoint) Record(stage string, status string, details map[string]any) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
	payload := map[string]any{
		"schema_version": BuildCheckpointSchemaVersion,
		"run_id":         filepath.Base(c.RunDir),
		"stage":          stage,
		"status":         status,
		"updated_at":     now,
	}
	for key, value := range details {
		payload[key] = value
	}
	if _, statErr := os.Stat(c.Path); statErr == nil {
		var previous map[string]any
		if ReadJSONFileInto(c.Path, &previous) != nil {
			previous = map[string]any{}
		}
		if _, exists := payload["started_at"]; !exists {
			startedAt := pyStrOf(previous["started_at"])
			payload["started_at"] = orDefaultAny(startedAt, now)
		}
	} else {
		payload["started_at"] = now
	}
	if err := os.MkdirAll(c.RunDir, 0o755); err != nil {
		return
	}
	tmp := strings.TrimSuffix(c.Path, ".json") + ".json.tmp"
	if err := WriteJSONFile(tmp, payload); err != nil {
		return
	}
	_ = os.Rename(tmp, c.Path)
}

// Load 是否存在可续断点（语义入口，graph_storage.LatestIncompleteBuild 消费）。
func (c *BuildCheckpoint) Load() bool {
	_, err := os.Stat(c.Path)
	return err == nil
}

// IsRunning 断点是否 running（对齐 build.py:545 cancel_active_checkpoint 判定）。
func (c *BuildCheckpoint) IsRunning() bool {
	var payload map[string]any
	if ReadJSONFileInto(c.Path, &payload) != nil {
		return false
	}
	return pyStrOf(payload["status"]) == "running"
}

// RecordCancelled 标记取消（对齐 build.py:549）。
func (c *BuildCheckpoint) RecordCancelled(reason string) {
	c.Record("update.cancelled", "cancelled", map[string]any{"reason": reason})
}

// NewRunID 生成运行 ID（对齐 build.py:711 _new_run_id：时间戳-uuid12）。
func NewRunID() string {
	stamp := time.Now().UTC().Format("20060102150405")
	return fmt.Sprintf("%s-%s", stamp, hexToken()[:12])
}

// GraphSourceSnapshot 构建源快照（对齐 build.py:716 _graph_source_snapshot）。
func GraphSourceSnapshot(
	capabilities []map[string]any,
	currentHashes map[string]string,
	fingerprintArtifact *models.FingerprintArtifact,
	fingerprintSignature string,
	runtimeConfig *swarmcommon.SymphonyConfig,
	llmConfig *LLMConfig,
) map[string]any {
	sortedHashes := map[string]string{}
	keys := make([]string, 0, len(currentHashes))
	for key := range currentHashes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		sortedHashes[key] = currentHashes[key]
	}
	llmSha := ""
	if llmConfig != nil {
		llmSha = LLMConfigSignature(llmConfig)
	}
	var fingerprintSnapshot map[string]any
	if data, err := jsonMarshalNoEscape(fingerprintArtifact.SourceSnapshot); err == nil {
		var decoded map[string]any
		if jsonUnmarshalInto(data, &decoded) == nil {
			delete(decoded, "captured_at")
			fingerprintSnapshot = decoded
		}
	}
	return map[string]any{
		"schema_version":              GraphSourceSchemaVersion,
		"capabilities_sha256":         CapabilitiesSignature(capabilities),
		"current_hashes":              sortedHashes,
		"fingerprint_schema_version":  fingerprintArtifact.SchemaVersion,
		"fingerprint_source_snapshot": fingerprintSnapshot,
		"fingerprint_sha256":          fingerprintSignature,
		"fingerprint_config_sha256":   FingerprintConfigSignature(runtimeConfig),
		"graph_config":                GraphConfigFromSwarm(runtimeConfig),
		"llm_sha256":                  llmSha,
	}
}

// GraphStatusSourceSnapshot 状态判定源快照（对齐 build.py:743）。
func GraphStatusSourceSnapshot(
	capabilities []map[string]any,
	currentHashes map[string]string,
	runtimeConfig *swarmcommon.SymphonyConfig,
	llmConfig *LLMConfig,
	artifactSourceSnapshot map[string]any,
) map[string]any {
	fingerprintSha256 := pyStrOf(artifactSourceSnapshot["fingerprint_sha256"])
	llmSha256 := pyStrOf(artifactSourceSnapshot["llm_sha256"])
	if llmConfig != nil {
		fingerprintSha256 = FingerprintSettingsFromSwarm(runtimeConfig, llmConfig).Signature()
		llmSha256 = LLMConfigSignature(llmConfig)
	}
	sortedHashes := map[string]string{}
	keys := make([]string, 0, len(currentHashes))
	for key := range currentHashes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		sortedHashes[key] = currentHashes[key]
	}
	return map[string]any{
		"schema_version":              GraphSourceSchemaVersion,
		"capabilities_sha256":         CapabilitiesSignature(capabilities),
		"current_hashes":              sortedHashes,
		"fingerprint_schema_version":  pyStrOf(artifactSourceSnapshot["fingerprint_schema_version"]),
		"fingerprint_source_snapshot": orDefaultAny(artifactSourceSnapshot["fingerprint_source_snapshot"], map[string]any{}),
		"fingerprint_sha256":          fingerprintSha256,
		"fingerprint_config_sha256":   FingerprintConfigSignature(runtimeConfig),
		"graph_config":                GraphConfigFromSwarm(runtimeConfig),
		"llm_sha256":                  llmSha256,
	}
}

// CapabilitiesSignature 能力清单签名（对齐 build.py:778：按 capability_id/id
// 排序后 stable hash）。
func CapabilitiesSignature(capabilities []map[string]any) string {
	sorted := append([]map[string]any{}, capabilities...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a := pyStrOf(orDefaultAny(sorted[i]["capability_id"], sorted[i]["id"]))
		b := pyStrOf(orDefaultAny(sorted[j]["capability_id"], sorted[j]["id"]))
		return a < b
	})
	return StableHash(sorted)
}

// FingerprintConfigSignature 构建期指纹配置签名（对齐 build.py:789）。
func FingerprintConfigSignature(runtimeConfig *swarmcommon.SymphonyConfig) string {
	return FingerprintSettingsFromSwarm(runtimeConfig, nil).Signature()
}

// LogicalFingerprintCounts 源级复用计数（对齐 build.py:793；
// 不窥探 core 私有缓存）。返回 (reused, extracted)。
func LogicalFingerprintCounts(
	outputDir string,
	currentHashes map[string]string,
	activeEntries map[string]*GraphStateEntry,
	fingerprintSignature string,
	force bool,
) (int, int) {
	reuseAllowed := !force && PublishedFingerprintSignature(outputDir) == fingerprintSignature
	reusedCount := 0
	if reuseAllowed {
		for relativePath, contentHash := range currentHashes {
			entry, exists := activeEntries[relativePath]
			if !exists {
				continue
			}
			if entry.ContentHash == contentHash {
				reusedCount++
			}
		}
	}
	return reusedCount, len(currentHashes) - reusedCount
}

// PublishedFingerprintSignature 已发布指纹签名（对齐 build.py:817）。
func PublishedFingerprintSignature(outputDir string) string {
	if !GraphExists(outputDir) {
		return ""
	}
	runtime, err := coresymphony.NewSymphonyRuntime(outputDir, []any{}, nil, nil, nil, nil, nil, nil, nil, "default")
	if err != nil {
		return ""
	}
	payload, err := runtime.Orchestration().Read("")
	if err != nil {
		return ""
	}
	sourceSnapshot := payload["source_snapshot"]
	sourceMap, isMap := sourceSnapshot.(map[string]any)
	if !isMap {
		return ""
	}
	return pyStrOf(sourceMap["fingerprint_sha256"])
}

// RelationCacheCounts 关系缓存计数（对齐 build.py:838）。返回 (reused, resolved)。
func RelationCacheCounts(graphPayload map[string]any, force bool) (int, int) {
	edgeCount := lenOfAny(graphPayload["edges"])
	config := graphPayload["config"]
	configMap, isConfigMap := config.(map[string]any)
	var llm any
	if isConfigMap {
		llm = configMap["llm"]
	}
	llmMap, isLLMMap := llm.(map[string]any)
	var relationCache any
	if isLLMMap {
		relationCache = llmMap["relation_cache"]
	}
	relationCacheMap, isCacheMap := relationCache.(map[string]any)
	if !isCacheMap {
		return 0, edgeCount
	}
	reusedCount := NonnegativeInt(relationCacheMap["reused_count"], 0)
	resolvedCount := NonnegativeInt(relationCacheMap["resolved_count"], edgeCount)
	reused := reusedCount
	if force {
		reused = 0
	}
	return reused, resolvedCount
}

// NonnegativeInt 非负 int（对齐 build.py:860；失败回 fallback）。
func NonnegativeInt(value any, fallback int) int {
	switch v := value.(type) {
	case int:
		if v < 0 {
			return 0
		}
		return v
	case int64:
		if v < 0 {
			return 0
		}
		return int(v)
	case float64:
		if v < 0 {
			return 0
		}
		return int(v)
	case string:
		var parsed int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &parsed); err == nil {
			if parsed < 0 {
				return 0
			}
			return parsed
		}
	}
	return fallback
}

// StableHash 稳定哈希（对齐 build.py:867：sort_keys 紧凑 JSON + sha256）。
func StableHash(payload any) string {
	encoded := canonicalIdentityValue(payload)
	sum := sha256.Sum256([]byte(encoded))
	return hex.EncodeToString(sum[:])
}

// RecordBuildLog 记录构建日志（对齐 build.py:641 _record_build_log）。
func RecordBuildLog(buildLog func(stage string, details map[string]any), stage string, details map[string]any) {
	if buildLog != nil {
		buildLog(stage, details)
	}
}

// PublicProgressAdapter 公开进度适配（对齐 build.py:615；跳过四事件、
// graph.resolve.done 回填 graph_resolution）。
func PublicProgressAdapter(buildLog func(stage string, details map[string]any), graphResolution map[string]any) func(map[string]any) {
	if buildLog == nil && graphResolution == nil {
		return nil
	}
	return func(event map[string]any) {
		stage := pyStrOf(orDefaultAny(event["event"], "graph.progress"))
		if buildProgressSkippedEvents[stage] {
			return
		}
		details := map[string]any{}
		for key, value := range event {
			if key != "event" {
				details[key] = value
			}
		}
		if stage == "graph.resolve.done" && graphResolution != nil {
			for key := range graphResolution {
				delete(graphResolution, key)
			}
			for key, value := range details {
				graphResolution[key] = value
			}
		}
		RecordBuildLog(buildLog, stage, details)
	}
}

// CopyFingerprintArtifact 拷贝 core 规范指纹工件到未发布版本目录
// （对齐 build.py:655；缺失报错文案逐字）。
func CopyFingerprintArtifact(sourceDir, targetDir string) error {
	source := filepath.Join(sourceDir, fingerprint.FingerprintArtifactFilename)
	if _, err := os.Stat(source); err != nil {
		return fmt.Errorf("Missing core fingerprint artifact: %s", source)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(targetDir, fingerprint.FingerprintArtifactFilename), data, 0o644)
}

// CleanupPublishedBuildArtifacts 尽力清除发布前工件快照（对齐 build.py:664）。
func CleanupPublishedBuildArtifacts(artifactDir string) {
	if err := os.RemoveAll(artifactDir); err != nil && !os.IsNotExist(err) {
		// Python logger.warning —— 组件级日志
		fmt.Printf("[symphony] failed to clean published Symphony build artifacts: %s\n", artifactDir)
	}
}

// GraphStatusEntry 模块级入口（对齐 build.py:562 graph_status）。
func GraphStatus(
	skillsRoot, graphDir string,
	llmConfig *LLMConfig,
	symphonyConfig *swarmcommon.SymphonyConfig,
	runtimeFactory *GraphBuildRuntimeFactory,
) (*GraphStatusResult, error) {
	builder := NewSymphonyGraphBuilder(runtimeFactory, nil)
	return builder.Status(skillsRoot, graphDir, llmConfig, symphonyConfig)
}

// BuildGraphEntry 模块级入口（对齐 build.py:580 build_graph；workers del 语义照搬；
// CancelledError→cancel_active_checkpoint 由调用方 ctx 取消链承担）。
func BuildGraphEntry(
	ctx context.Context,
	skillsRoot, graphDir string,
	llmConfig *LLMConfig,
	force bool,
	buildLog func(stage string, details map[string]any),
	symphonyConfig *swarmcommon.SymphonyConfig,
	runtimeFactory *GraphBuildRuntimeFactory,
	resume bool,
	evaluationWindow *evaluation.EvaluationWindow,
) (*GraphBuildOutcome, error) {
	builder := NewSymphonyGraphBuilder(runtimeFactory, nil)
	result, err := builder.Build(ctx, skillsRoot, graphDir, llmConfig, force, buildLog, symphonyConfig, resume, evaluationWindow)
	builder.ClearActiveCheckpoint()
	return result, err
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newIdentityRuntime 身份判定用最小 runtime（对齐 build.py:203/231/826 的
// SymphonyRuntime(graph_artifact_root, capability_provider=(), model=None) 形态）。
func newIdentityRuntime(outputDir string) (*SymphonyRuntimeType, error) {
	return coresymphony.NewSymphonyRuntime(outputDir, []any{}, nil, nil, nil, nil, nil, nil, nil, "default")
}

// bucketAny 供 summary 的 defaultdict 承载（保留对齐）。
var _ = coreorchestration.FingerprintServiceLike(nil)

// lenOfAny 列表长度（Python len(edges or []) 语义——元素不必为 dict）。
func lenOfAny(raw any) int {
	switch items := raw.(type) {
	case []any:
		return len(items)
	case []map[string]any:
		return len(items)
	default:
		return 0
	}
}

// mapSliceAny any → []map 列承载（diagnostics 等需元素遍历场景）。
func mapSliceAny(raw any) []map[string]any {
	switch items := raw.(type) {
	case []map[string]any:
		return items
	case []any:
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return []map[string]any{}
	}
}
