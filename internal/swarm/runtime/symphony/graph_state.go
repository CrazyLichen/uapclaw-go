package symphony

// graph_state.go Symphony 构建持久状态（一比一对齐 graph_state.py）。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 常量 ────────────────────────────

// GraphStateFilename 运行态文件名（对齐 graph_state.py:19 GRAPH_STATE_FILENAME）。
const GraphStateFilename = "graph_state.json"

// ──────────────────────────── 结构体 ────────────────────────────

// GraphStateEntry 单个技能目录的构建状态（对齐 graph_state.py:20）。
type GraphStateEntry struct {
	// SkillID 技能 ID
	SkillID string
	// RelativePath 相对路径
	RelativePath string
	// ContentHash 内容哈希
	ContentHash string
	// FingerprintHash 指纹哈希
	FingerprintHash string
	// Status 状态（默认 active）
	Status string
	// UpdatedAt 更新时间
	UpdatedAt string
}

// GraphState 可序列化的增量图谱状态（对齐 graph_state.py:55）。
type GraphState struct {
	// SchemaVersion schema 版本（默认 v2）
	SchemaVersion string
	// Skills 路径 → 条目
	Skills map[string]*GraphStateEntry
}

// GraphStateBuilder core 能力库存 → JiuwenSwarm 图谱状态映射（对齐 graph_state.py:102）。
type GraphStateBuilder struct{}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGraphStateEntry 构造条目（承载 dataclass 默认 status=active/updated_at=""）。
func NewGraphStateEntry() *GraphStateEntry {
	return &GraphStateEntry{Status: "active"}
}

// ToDict 投影（对齐 graph_state.py:28）。
func (e *GraphStateEntry) ToDict() map[string]any {
	return map[string]any{
		"skill_id":         e.SkillID,
		"relative_path":    e.RelativePath,
		"content_hash":     e.ContentHash,
		"fingerprint_hash": e.FingerprintHash,
		"status":           e.Status,
		"updated_at":       e.UpdatedAt,
	}
}

// GraphStateEntryFromDict 解析条目（对齐 graph_state.py:37；content_hash 兼容
// skill_md_sha256 旧键；status 缺省 active）。
func GraphStateEntryFromDict(payload map[string]any) *GraphStateEntry {
	return &GraphStateEntry{
		SkillID:         pyStrOf(payload["skill_id"]),
		RelativePath:    pyStrOf(payload["relative_path"]),
		ContentHash:     pyStrOf(orDefaultAny(payload["content_hash"], payload["skill_md_sha256"])),
		FingerprintHash: pyStrOf(payload["fingerprint_hash"]),
		Status:          pyStrOf(orDefaultAny(payload["status"], "active")),
		UpdatedAt:       pyStrOf(payload["updated_at"]),
	}
}

// NewGraphState 构造（承载 schema_version 默认 v2）。
func NewGraphState() *GraphState {
	return &GraphState{SchemaVersion: "Symphony-graph-state-v2", Skills: map[string]*GraphStateEntry{}}
}

// ActiveEntries 过滤 active 条目（对齐 graph_state.py:60）。
func (s *GraphState) ActiveEntries() map[string]*GraphStateEntry {
	out := map[string]*GraphStateEntry{}
	for entryPath, entry := range s.Skills {
		if entry.Status == "active" {
			out[entryPath] = entry
		}
	}
	return out
}

// ToDict 投影（对齐 graph_state.py:66；skills 键排序）。
func (s *GraphState) ToDict() map[string]any {
	keys := make([]string, 0, len(s.Skills))
	for key := range s.Skills {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	skills := map[string]any{}
	for _, key := range keys {
		skills[key] = s.Skills[key].ToDict()
	}
	return map[string]any{
		"schema_version": s.SchemaVersion,
		"skills":         skills,
	}
}

// GraphStateFromDict 解析（对齐 graph_state.py:76；relative_path 缺失回落键名；
// schema_version 缺省回 v1——注意 v2/v1 差异照原文）。
func GraphStateFromDict(payload map[string]any) *GraphState {
	rawSkills := dictOrEmpty(payload["skills"])
	skills := map[string]*GraphStateEntry{}
	for key, value := range rawSkills {
		valueMap, isMap := value.(map[string]any)
		if !isMap {
			continue
		}
		entry := GraphStateEntryFromDict(valueMap)
		relativePath := entry.RelativePath
		if relativePath == "" {
			relativePath = key
		}
		skills[relativePath] = &GraphStateEntry{
			SkillID:         entry.SkillID,
			RelativePath:    relativePath,
			ContentHash:     entry.ContentHash,
			FingerprintHash: entry.FingerprintHash,
			Status:          entry.Status,
			UpdatedAt:       entry.UpdatedAt,
		}
	}
	schemaVersion := pyStrOf(orDefaultAny(payload["schema_version"], "Symphony-graph-state-v1"))
	return &GraphState{SchemaVersion: schemaVersion, Skills: skills}
}

// CapabilityHashes 能力 → 内容哈希（对齐 graph_state.py:107）。
func (b *GraphStateBuilder) CapabilityHashes(capabilities []*models.CapabilityDescriptor) map[string]string {
	out := map[string]string{}
	for _, capability := range capabilities {
		out[b.RelativePath(capability)] = capability.ContentHash
	}
	return out
}

// NextState 增量构建下一状态（对齐 graph_state.py:112 next_state）。
func (b *GraphStateBuilder) NextState(
	capabilities []*models.CapabilityDescriptor,
	currentHashes map[string]string,
	fingerprintsByID map[string]*models.CapabilityFingerprint,
	oldState *GraphState,
	removedPaths []string,
) *GraphState {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
	entries := map[string]*GraphStateEntry{}
	for _, capability := range capabilities {
		relativePath := b.RelativePath(capability)
		fingerprint := fingerprintsByID[capability.CapabilityID]
		entries[relativePath] = &GraphStateEntry{
			SkillID:         fingerprint.CapabilityID,
			RelativePath:    relativePath,
			ContentHash:     currentHashes[relativePath],
			FingerprintHash: b.FingerprintHash(fingerprint),
			Status:          "active",
			UpdatedAt:       now,
		}
	}
	sortedRemoved := append([]string{}, removedPaths...)
	sort.Strings(sortedRemoved)
	for _, relativePath := range sortedRemoved {
		oldEntry, exists := oldState.Skills[relativePath]
		if !exists {
			continue
		}
		entries[relativePath] = &GraphStateEntry{
			SkillID:         oldEntry.SkillID,
			RelativePath:    relativePath,
			ContentHash:     oldEntry.ContentHash,
			FingerprintHash: oldEntry.FingerprintHash,
			Status:          "removed",
			UpdatedAt:       now,
		}
	}
	return &GraphState{SchemaVersion: "Symphony-graph-state-v2", Skills: entries}
}

// FingerprintHash 指纹图身份哈希（对齐 graph_state.py:139；
// json.dumps(ensure_ascii=False, sort_keys=True) + sha256）。
func (b *GraphStateBuilder) FingerprintHash(fingerprint *models.CapabilityFingerprint) string {
	payload, err := json.Marshal(fingerprint.GraphIdentityDict())
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// RelativePath 由 entrypoint 元数据推导相对目录（对齐 graph_state.py:145；
// 缺失报错文案逐字）。
func (b *GraphStateBuilder) RelativePath(capability *models.CapabilityDescriptor) string {
	entrypoint := ""
	if capability.Metadata != nil {
		entrypoint = pyStrOf(capability.Metadata["entrypoint"])
	}
	entrypoint = pyStrOf(orDefaultAny(entrypoint, ""))
	if entrypoint == "" {
		return ""
	}
	return path.Dir(entrypoint)
}

// LoadGraphState 读 graph_state.json，缺失回空状态（对齐 graph_state.py:157；
// 非法已发布图谱必须可从技能扫描重建——异常吞掉回空）。
func LoadGraphState(graphDir string) *GraphState {
	state, err := loadGraphStateStrict(graphDir)
	if err != nil {
		return NewGraphState()
	}
	return state
}

// WriteGraphState 稳定格式写 graph_state.json（对齐 graph_state.py:171；
// 写入目标为 graph_dir 直下——注意非 artifact 目录，照原文）。
func WriteGraphState(state *GraphState, graphDir string) error {
	if err := os.MkdirAll(graphDir, 0o755); err != nil {
		return err
	}
	return WriteJSONFile(filepath.Join(graphDir, GraphStateFilename), state.ToDict())
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadGraphStateStrict 严格读取（LoadGraphState 内部分支承载）。
func loadGraphStateStrict(graphDir string) (*GraphState, error) {
	artifactDir := ResolveGraphArtifactDir(graphDir)
	statePath := filepath.Join(artifactDir, GraphStateFilename)
	if _, statErr := os.Stat(statePath); statErr != nil {
		return nil, statErr
	}
	payload, err := ReadJSONFile(statePath)
	if err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, fmt.Errorf("graph state must be an object")
	}
	return GraphStateFromDict(payload), nil
}
