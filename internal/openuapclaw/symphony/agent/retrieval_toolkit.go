package agent

// retrieval_toolkit.go 对齐 retrieval_toolkit.py：AgenticSkillRetrievalToolkit
// ——索引构建状态机（同步/异步）、发布锁（Python portalocker → Go flock 文件
// 锁，偏差 D-L3）、检索面（branch_explore/peek，fragment 渲染 ⤴️16.5 降级）。

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	buildio "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/io"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/tree"
	buildworkflows "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/workflows"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common"
	commonprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common/prompts"
	searchartifacts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/search/artifacts"
	searchruntime "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/search/runtime"
	renderpkg "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/search/runtime/render"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 常量 ────────────────────────────

// 索引产物文件名（对齐模块级常量；TREE_INDEX/CATALOG/MANIFEST 复用 build 包）。
const (
	// ToolkitStateFilename 状态文件名
	ToolkitStateFilename = "state.json"
	// ToolkitCommitFilename 提交文件名
	ToolkitCommitFilename = "commit.json"
	// indexPublishLockFilename 发布锁文件名
	indexPublishLockFilename = ".skill-index.publish.lock"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SkillRecord 技能记录（对齐 SkillRecord frozen dataclass）。
type SkillRecord struct {
	// Name 名称
	Name string
	// Description 描述
	Description string
	// WorkerID 运行时标识
	WorkerID string
	// SkillMDPath SKILL.md 路径
	SkillMDPath string
	// Enabled 启用
	Enabled bool
	// Metadata 元数据
	Metadata map[string]any
	// Content 正文
	Content string
	// ContentHash 内容哈希
	ContentHash string
}

// ResolvedWorkerID 运行时标识解析（对齐 resolved_worker_id 属性：worker_id
// 或 name）。
func (r *SkillRecord) ResolvedWorkerID() string {
	return pyOrStr(r.WorkerID, r.Name)
}

// SkillIndexBuildConfig 构建配置（对齐 SkillIndexBuildConfig；字段全量默认
// 逐项对齐）。
type SkillIndexBuildConfig struct {
	MaxDepth                          int
	BranchingFactor                   int
	MaxWorkers                        int
	MaxRetries                        int
	RequestTimeoutSeconds             float64
	TotalTimeoutSeconds               float64
	ClassificationBatchLimit          int
	RootCategories                    any
	Caching                           bool
	ContextWindow                     int
	MaxOutputTokens                   int
	DiscoverySeed                     int
	PostprocessEnabled                bool
	PostprocessMaxPasses              int
	PostprocessMinSkills              int
	EquivalenceEnabled                bool
	EquivalenceMaxGroupsPerParent     int
	EquivalenceAllowSingletonGroups   bool
	EquivalenceMinLexicalSimilarity   float64
	DeterministicPrompts              bool
	PromptFingerprintVersion          string
	CacheObservability                bool
	SkillProfilesEnabled              bool
	SkillProfileSelectRulesEnabled    bool
	SkillProfileBatchSize             int
	SkillProfileDescriptionLimit      int
	SkillProfileRuleLimit             int
	IncrementalMaxChangeRatio         float64
	IncrementalMinAddConfidence       float64
	IncrementalMinAddConfidenceMargin float64
	IncrementalBranchImbalanceRatio   float64
	GenerateTreeHTML                  bool
	PreservePreviousIndexOnFailure    bool
	StrictFailure                     bool
}

// NewSkillIndexBuildConfig 默认值构造（对齐 dataclass 默认逐项）。
func NewSkillIndexBuildConfig() *SkillIndexBuildConfig {
	return &SkillIndexBuildConfig{
		MaxDepth:                          6,
		BranchingFactor:                   128,
		MaxWorkers:                        2,
		MaxRetries:                        2,
		RequestTimeoutSeconds:             420.0,
		ClassificationBatchLimit:          32,
		DiscoverySeed:                     42,
		PostprocessEnabled:                true,
		PostprocessMaxPasses:              1,
		PostprocessMinSkills:              6,
		EquivalenceMaxGroupsPerParent:     6,
		EquivalenceAllowSingletonGroups:   true,
		DeterministicPrompts:              true,
		PromptFingerprintVersion:          "v1",
		CacheObservability:                true,
		SkillProfileSelectRulesEnabled:    true,
		SkillProfileBatchSize:             48,
		SkillProfileDescriptionLimit:      140,
		SkillProfileRuleLimit:             120,
		IncrementalMaxChangeRatio:         0.25,
		IncrementalMinAddConfidence:       0.18,
		IncrementalMinAddConfidenceMargin: 0.04,
		IncrementalBranchImbalanceRatio:   3.0,
		PreservePreviousIndexOnFailure:    true,
	}
}

// LLMConfig LLM 配置（对齐 LLMConfig）。
type LLMConfig struct {
	// Model 模型名
	Model string
	// APIKey 鉴权密钥
	APIKey string
	// BaseURL 端点基址
	BaseURL string
	// Seed 种子
	Seed *int
	// Client 客户端（nil=按密钥构造）
	Client tree.ChatClient
}

// AgenticRetrievalConfig 检索配置（对齐 AgenticRetrievalConfig）。
type AgenticRetrievalConfig struct {
	// TopK 每层候选数
	TopK int
	// CompactCodesEnabled 紧凑码开关
	CompactCodesEnabled bool
	// FlattenTree 扁平树开关
	FlattenTree bool
	// MaxExposureDepth 暴露深度
	MaxExposureDepth int
	// ExposureThreshold 暴露阈值
	ExposureThreshold int
	// MaxTokens 生成上限
	MaxTokens int
	// RequestTimeoutSeconds 请求超时秒
	RequestTimeoutSeconds float64
	// IndexBuildToolName 构建工具名
	IndexBuildToolName string
	// BranchExploreToolName 探索工具名
	BranchExploreToolName string
	// BranchPeekToolName 查看工具名
	BranchPeekToolName string
}

// NewAgenticRetrievalConfig 默认值构造。
func NewAgenticRetrievalConfig() *AgenticRetrievalConfig {
	return &AgenticRetrievalConfig{
		TopK:                  10,
		MaxExposureDepth:      1,
		ExposureThreshold:     12,
		MaxTokens:             96,
		RequestTimeoutSeconds: 120.0,
		IndexBuildToolName:    "skill_index_build",
		BranchExploreToolName: "skill_branch_explore",
		BranchPeekToolName:    "skill_branch_peek",
	}
}

// BuildTask 异步构建任务（对齐 _BuildTask dataclass）。
type BuildTask struct {
	// CancelToken 取消令牌
	CancelToken *syncToken
	// BuildID 构建标识
	BuildID string
	// Done 完成信号
	Done chan struct{}
	// alive 存活标记
	alive func() bool
}

// syncToken 取消令牌（对齐 threading.Event）。
type syncToken struct {
	mu    sync.Mutex
	isSet bool
}

// Set 置位。
func (t *syncToken) Set() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.isSet = true
}

// IsSet 查询。
func (t *syncToken) IsSet() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.isSet
}

// IndexBuildPlan 构建计划（对齐 _IndexBuildPlan）。
type IndexBuildPlan struct {
	// Operation 操作（build/add/delete）
	Operation string
	// Records 记录集
	Records []SkillRecord
	// ResponseWorkerIDs 应答技能集
	ResponseWorkerIDs []string
}

// 构建任务表（对齐模块级 _TASKS/_TASKS_LOCK）。
var (
	tasks     = map[string]*BuildTask{}
	tasksLock sync.RWMutex
)

// SkillEntry 技能条目（对齐 _SkillEntry frozen dataclass）。
type SkillEntry struct {
	// Label 展示名
	Label string
	// Description 描述
	Description string
	// SkillMDPath SKILL.md 路径
	SkillMDPath string
}

// AgenticSkillRetrievalToolkit 检索工具箱（对齐 AgenticSkillRetrievalToolkit）。
type AgenticSkillRetrievalToolkit struct {
	// IndexRoot 索引根目录
	IndexRoot string
	// IndexDir 索引目录（index_root/index）
	IndexDir string

	buildConfig       *SkillIndexBuildConfig
	retrievalConfig   *AgenticRetrievalConfig
	llmConfig         *LLMConfig
	skills            []SkillRecord
	skillsDir         string
	visibleSkillNames map[string]bool
	loadedIndex       *searchartifacts.LoadedRetrieverIndex
	loadedGeneration  string
	filteredRoot      *common.RetrieverNode
	nodeByID          map[string]*common.RetrieverNode
	pathByID          map[string][]string
	statsByID         map[string]map[string]int
	catalogByPayload  map[string]searchartifacts.CatalogRecord
	// toolkitMu 实例内存态锁（批四对齐修正：Python 无实例锁、构建线程不持
	// 锁——本锁只护内存字段 skills/buildConfig/loadedIndex 等短临界区，绝不
	// 跨文件 IO/LLM 调用持有；状态文件写走 publish flock D-L9，任务表走
	// tasksLock）
	toolkitMu sync.Mutex
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewAgenticSkillRetrievalToolkit 构造（对齐 __init__）。
func NewAgenticSkillRetrievalToolkit(indexRoot string, skills []SkillRecord, skillsDir string, buildConfig *SkillIndexBuildConfig, retrievalConfig *AgenticRetrievalConfig, llmConfig *LLMConfig, visibleSkillNames []string) (*AgenticSkillRetrievalToolkit, error) {
	expanded := expandUser(indexRoot)
	absRoot, err := filepath.Abs(expanded)
	if err != nil {
		return nil, err
	}
	cfg := buildConfig
	if cfg == nil {
		cfg = NewSkillIndexBuildConfig()
	}
	rcfg := retrievalConfig
	if rcfg == nil {
		rcfg = NewAgenticRetrievalConfig()
	}
	lcfg := llmConfig
	if lcfg == nil {
		lcfg = &LLMConfig{}
	}
	var absSkillsDir string
	if skillsDir != "" {
		absSkillsDir, err = filepath.Abs(expandUser(skillsDir))
		if err != nil {
			return nil, err
		}
	}
	return &AgenticSkillRetrievalToolkit{
		IndexRoot:         absRoot,
		IndexDir:          filepath.Join(absRoot, "index"),
		buildConfig:       cfg,
		retrievalConfig:   rcfg,
		llmConfig:         lcfg,
		skills:            CoerceSkillRecords(skills),
		skillsDir:         absSkillsDir,
		visibleSkillNames: NormalizeVisibleSkillNamesSet(visibleSkillNames),
		nodeByID:          map[string]*common.RetrieverNode{},
		pathByID:          map[string][]string{},
		statsByID:         map[string]map[string]int{},
		catalogByPayload:  map[string]searchartifacts.CatalogRecord{},
	}, nil
}

// ScanSkillRecords 目录扫描（对齐 scan_skill_records：SKILL.md frontmatter →
// 记录；跳过不可读目录）。
func ScanSkillRecords(skillsDir string) []SkillRecord {
	root, err := filepath.Abs(expandUser(skillsDir))
	if err != nil {
		return nil
	}
	records := []SkillRecord{}
	entries, err := os.ReadDir(root)
	if err != nil {
		return records
	}
	var names []string
	for _, entry := range entries {
		info, statErr := os.Stat(filepath.Join(root, entry.Name()))
		if statErr == nil && info.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		skillDir := filepath.Join(root, name)
		skillFile := build.FindSkillFile(skillDir)
		if skillFile == "" {
			continue
		}
		frontmatter, body, contentHash, err := build.ReadSkillFile(skillFile, false)
		if err != nil {
			continue
		}
		dirsName := name
		fmName := strings.TrimSpace(pyStrAny(frontmatter["name"]))
		kitName := pyOrStr(fmName, dirsName)
		description := strings.TrimSpace(pyStrAny(frontmatter["description"]))
		if description == "" {
			description = build.FirstParagraph(body, 200)
		}
		metadata := map[string]any{}
		for k, v := range frontmatter {
			metadata[k] = v
		}
		records = append(records, SkillRecord{
			Name:        kitName,
			WorkerID:    dirsName,
			Description: description,
			SkillMDPath: skillFile,
			Enabled:     true,
			Metadata:    metadata,
			Content:     strings.TrimSpace(body),
			ContentHash: contentHash,
		})
	}
	return records
}

// CoerceSkillRecords 记录 coercion（对齐 _coerce_skill_records：dict → 记录）。
func CoerceSkillRecords(records []SkillRecord) []SkillRecord {
	return append([]SkillRecord(nil), records...)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resolveRecords 记录解析（对齐 _resolve_records：skills/skills_dir/实例态
// 回退链 + enabled/worker 过滤）。
func (t *AgenticSkillRetrievalToolkit) resolveRecords(skills []SkillRecord, skillsDir string) []SkillRecord {
	var records []SkillRecord
	switch {
	case skills != nil:
		records = CoerceSkillRecords(skills)
	case skillsDir != "":
		records = ScanSkillRecords(skillsDir)
	case t.skillsDir != "":
		records = ScanSkillRecords(t.skillsDir)
	case len(t.skills) > 0:
		records = append([]SkillRecord(nil), t.skills...)
	default:
		records = []SkillRecord{}
	}
	out := []SkillRecord{}
	for _, record := range records {
		if record.Enabled && record.ResolvedWorkerID() != "" {
			out = append(out, record)
		}
	}
	return out
}

// currentRecords 当前记录（对齐 _current_records）。
func (t *AgenticSkillRetrievalToolkit) currentRecords(refresh bool) []SkillRecord {
	if refresh && t.skillsDir != "" {
		t.skills = ScanSkillRecords(t.skillsDir)
	}
	out := []SkillRecord{}
	for _, record := range t.skills {
		if record.Enabled && record.ResolvedWorkerID() != "" {
			out = append(out, record)
		}
	}
	return out
}

// snapshotRecordSource 路径记录快照绑定（对齐 _snapshot_record_source：无哈希
// 路径记录读文件定哈希与 frontmatter 合并）。
func snapshotRecordSource(record SkillRecord) SkillRecord {
	if record.ContentHash != "" || record.SkillMDPath == "" {
		return record
	}
	path := expandUser(record.SkillMDPath)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return record
	}
	frontmatter, body, contentHash, err := build.ReadSkillFile(path, false)
	if err != nil {
		return record
	}
	metadata := map[string]any{}
	for k, v := range record.Metadata {
		metadata[k] = v
	}
	for k, v := range frontmatter {
		metadata[k] = v
	}
	name := strings.TrimSpace(pyStrAny(frontmatter["name"]))
	if name == "" {
		name = strings.TrimSpace(record.Name)
	}
	if name == "" {
		name = record.ResolvedWorkerID()
	}
	description := strings.TrimSpace(pyStrAny(frontmatter["description"]))
	if description == "" {
		description = strings.TrimSpace(record.Description)
	}
	if description == "" {
		description = build.FirstParagraph(body, 200)
	}
	return SkillRecord{
		Name:        name,
		Description: description,
		WorkerID:    record.WorkerID,
		SkillMDPath: record.SkillMDPath,
		Enabled:     record.Enabled,
		Metadata:    metadata,
		Content:     strings.TrimSpace(body),
		ContentHash: contentHash,
	}
}

// expandUser ~ 展开（Python Path.expanduser 等价）。
func expandUser(path string) string {
	if strings.HasPrefix(path, "~") {
		rest := strings.TrimPrefix(path, "~")
		rest = strings.TrimPrefix(rest, "/")
		home := os.Getenv("HOME")
		if home == "" {
			return path
		}
		return filepath.Join(home, rest)
	}
	return path
}

// pyStrAny any → string（nil 安全）。
func pyStrAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// pyStrMapAny map 键取 string。
func pyStrMapAny(m map[string]any, key string) string {
	return pyStrAny(m[key])
}

// nowISO 当前时刻（对齐 _now_iso：UTC isoformat）。
func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
}

// newBuildID 新构建标识（对齐 _new_build_id：uuid4）。
func newBuildID() string {
	return fmt.Sprintf("%d-%s", time.Now().UnixNano(), randomTokenHex8())
}

// coerceProgress 进度钳制（对齐 _coerce_progress）。
func coerceProgress(value any) float64 {
	switch v := value.(type) {
	case float64:
		if v < 0 {
			return 0
		}
		if v > 1 {
			return 1
		}
		return v
	case int:
		f := float64(v)
		if f < 0 {
			return 0
		}
		if f > 1 {
			return 1
		}
		return f
	case string:
		var f float64
		if _, err := fmt.Sscanf(v, "%g", &f); err == nil {
			return coerceProgress(f)
		}
	}
	return 0.0
}

// normalizeError 错误归一（对齐 _normalize_error）。
func normalizeError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// sha256Text 文本哈希（对齐 _sha256_text）。
func sha256Text(text string) string {
	return sha256Hex(text)
}

// statusMessage 状态文案（对齐 _status_message）。
func statusMessage(status string) string {
	switch status {
	case "idle":
		return "Skill index build is idle."
	case "running":
		return "Skill index build is running."
	case "success":
		return "Skill index build completed."
	case "failed":
		return "Skill index build failed."
	case "cancelled":
		return "Skill index build was cancelled."
	default:
		return fmt.Sprintf("Skill index build status: %s.", status)
	}
}

// indexUnavailableText 索引不可用文案（对齐 _index_unavailable_text：zh/en
// 分支，get_prompt 留待模板核对——此处文案逐字内嵌）。
func indexUnavailableText(reason, language string) string {
	if strings.HasPrefix(language, "zh") {
		return fmt.Sprintf("技能索引不可用：%s", reason)
	}
	return fmt.Sprintf("Skill index is unavailable: %s", reason)
}

// normalizeVisibleSkillNamesSet 可见集归一（对齐 _normalize_visible_skill_names：
// nil→nil 语义以 nil map 表达）。
func NormalizeVisibleSkillNamesSet(values []string) map[string]bool {
	if values == nil {
		return nil
	}
	out := map[string]bool{}
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" {
			out[trimmed] = true
		}
	}
	return out
}

// result 统一应答（对齐 _result）。
func toolkitResult(success bool, result string, data map[string]any, detailedOutput map[string]any, errPayload map[string]any) map[string]any {
	payload := map[string]any{"success": success, "result": result}
	if data != nil {
		payload["data"] = data
	}
	if detailedOutput != nil {
		payload["detailed_output"] = detailedOutput
	}
	if errPayload != nil {
		payload["error"] = errPayload
	}
	return payload
}

// emit 回调触发（对齐 _emit）。
func emit(callback func(map[string]any), payload map[string]any) {
	if callback != nil {
		callback(payload)
	}
}

// cancelCheckToken 取消检查（对齐 _cancel_check：Event/Callable 双形态）。
func cancelCheckToken(cancelToken *syncToken, callable func() bool) func() bool {
	switch {
	case cancelToken != nil:
		return cancelToken.IsSet
	case callable != nil:
		return func() bool { return callable() }
	default:
		return func() bool { return false }
	}
}

// buildCheck 阶段检查（对齐 _build_check：取消/总超时）。
func buildCheck(cancelCheck func() bool, started time.Time, totalTimeoutSeconds float64) func(string) error {
	return func(stage string) error {
		if cancelCheck() {
			return &SkillIndexBuildCancelledError{
				Msg: fmt.Sprintf("Skill index build cancelled at stage `%s`.", stage)}
		}
		if totalTimeoutSeconds > 0 && time.Since(started).Seconds() > totalTimeoutSeconds {
			return &SkillIndexBuildTimeoutError{
				Msg: fmt.Sprintf("Skill index build exceeded total timeout %.1fs at stage `%s`.",
					totalTimeoutSeconds, stage)}
		}
		return nil
	}
}

// buildIDMismatchResult 构建标识不符（对齐 _build_id_mismatch_result）。
func buildIDMismatchResult(requestedBuildID, activeBuildID string) map[string]any {
	return toolkitResult(false,
		fmt.Sprintf("Requested build id %q does not match the active build id %q.", requestedBuildID, activeBuildID),
		map[string]any{"build_id": activeBuildID, "state": "running"},
		nil, map[string]any{"code": "build_id_mismatch", "message": "build id mismatch"})
}

// skillRecordHash 记录哈希（对齐 _skill_record_hash：七键 JSON sort_keys）。
func skillRecordHash(record SkillRecord) string {
	payload := map[string]any{
		"name":          record.Name,
		"description":   record.Description,
		"worker_id":     record.ResolvedWorkerID(),
		"skill_md_path": record.SkillMDPath,
		"content":       record.Content,
		"content_hash":  record.ContentHash,
		"metadata":      record.Metadata,
	}
	encoded, _ := pyJSONMarshalSorted(payload)
	return sha256Text(encoded)
}

// recordHashes 记录哈希表（对齐 _record_hashes：按 worker 排序）。
func recordHashes(records []SkillRecord) map[string]string {
	hashes := map[string]string{}
	sortedRecords := append([]SkillRecord(nil), records...)
	sort.SliceStable(sortedRecords, func(i, j int) bool {
		return sortedRecords[i].ResolvedWorkerID() < sortedRecords[j].ResolvedWorkerID()
	})
	for _, record := range sortedRecords {
		hashes[record.ResolvedWorkerID()] = skillRecordHash(record)
	}
	return hashes
}

// sourceFileHashes 源文件哈希（对齐 _source_file_hashes：content_hash 优先 →
// 文件 sha256 → 记录哈希兜底）。
func sourceFileHashes(records []SkillRecord) map[string]string {
	hashes := map[string]string{}
	sortedRecords := append([]SkillRecord(nil), records...)
	sort.SliceStable(sortedRecords, func(i, j int) bool {
		return sortedRecords[i].ResolvedWorkerID() < sortedRecords[j].ResolvedWorkerID()
	})
	for _, record := range sortedRecords {
		value := strings.TrimSpace(record.ContentHash)
		if value == "" && record.SkillMDPath != "" {
			path := expandUser(record.SkillMDPath)
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				data, rerr := os.ReadFile(path)
				if rerr == nil {
					value = sha256Text(string(data))
				}
			}
		}
		if value == "" {
			value = skillRecordHash(record)
		}
		hashes[record.ResolvedWorkerID()] = value
	}
	return hashes
}

// indexFingerprint 索引指纹（对齐 _index_fingerprint：records+source_files+
// config 三键 JSON sort_keys sha256）。
func indexFingerprint(records []SkillRecord, config *SkillIndexBuildConfig, recordHashesMap, sourceFileHashesMap map[string]string) string {
	if recordHashesMap == nil || sourceFileHashesMap == nil {
		snapshots := make([]SkillRecord, 0, len(records))
		for _, record := range records {
			snapshots = append(snapshots, snapshotRecordSource(record))
		}
		recordHashesMap = recordHashes(snapshots)
		sourceFileHashesMap = sourceFileHashes(snapshots)
	}
	cfgPayload := map[string]any{
		"MaxDepth": config.MaxDepth, "BranchingFactor": config.BranchingFactor,
		"MaxWorkers": config.MaxWorkers, "MaxRetries": config.MaxRetries,
		"RequestTimeoutSeconds":    config.RequestTimeoutSeconds,
		"TotalTimeoutSeconds":      config.TotalTimeoutSeconds,
		"ClassificationBatchLimit": config.ClassificationBatchLimit,
		"Caching":                  config.Caching, "ContextWindow": config.ContextWindow,
		"MaxOutputTokens": config.MaxOutputTokens, "DiscoverySeed": config.DiscoverySeed,
		"PostprocessEnabled":                config.PostprocessEnabled,
		"PostprocessMaxPasses":              config.PostprocessMaxPasses,
		"PostprocessMinSkills":              config.PostprocessMinSkills,
		"EquivalenceEnabled":                config.EquivalenceEnabled,
		"EquivalenceMaxGroupsPerParent":     config.EquivalenceMaxGroupsPerParent,
		"EquivalenceAllowSingletonGroups":   config.EquivalenceAllowSingletonGroups,
		"EquivalenceMinLexicalSimilarity":   config.EquivalenceMinLexicalSimilarity,
		"DeterministicPrompts":              config.DeterministicPrompts,
		"PromptFingerprintVersion":          config.PromptFingerprintVersion,
		"CacheObservability":                config.CacheObservability,
		"SkillProfilesEnabled":              config.SkillProfilesEnabled,
		"SkillProfileSelectRulesEnabled":    config.SkillProfileSelectRulesEnabled,
		"SkillProfileBatchSize":             config.SkillProfileBatchSize,
		"SkillProfileDescriptionLimit":      config.SkillProfileDescriptionLimit,
		"SkillProfileRuleLimit":             config.SkillProfileRuleLimit,
		"IncrementalMaxChangeRatio":         config.IncrementalMaxChangeRatio,
		"IncrementalMinAddConfidence":       config.IncrementalMinAddConfidence,
		"IncrementalMinAddConfidenceMargin": config.IncrementalMinAddConfidenceMargin,
		"IncrementalBranchImbalanceRatio":   config.IncrementalBranchImbalanceRatio,
		"GenerateTreeHTML":                  config.GenerateTreeHTML,
		"PreservePreviousIndexOnFailure":    config.PreservePreviousIndexOnFailure,
		"StrictFailure":                     config.StrictFailure,
	}
	payload := map[string]any{
		"records":      recordHashesMap,
		"source_files": sourceFileHashesMap,
		"config":       cfgPayload,
	}
	encoded, _ := pyJSONMarshalSorted(payload)
	return sha256Text(encoded)
}

// recordsFingerprint 记录指纹（对齐 _records_fingerprint）。
func recordsFingerprint(records []SkillRecord) string {
	encoded, _ := pyJSONMarshalSorted(recordHashesAny(recordHashes(records)))
	return sha256Text(encoded)
}

// pyJSONMarshalSorted sort_keys 紧凑序列化（Python json.dumps(sort_keys=True)
// 等价：递归排序 map 键）。
func pyJSONMarshalSorted(payload any) (string, error) {
	sorted := sortJSONValue(payload)
	encoded, err := json.Marshal(sorted)
	return string(encoded), err
}

// sortJSONValue 递归键排序。
func sortJSONValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([][2]any, 0, len(v))
		for _, k := range keys {
			out = append(out, [2]any{k, sortJSONValue(v[k])})
		}
		return sortedMapRepr{items: out}
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sortJSONValue(item)
		}
		return out
	default:
		return value
	}
}

// sortedMapRepr 排序 map 的 JSON 序列化载体。
type sortedMapRepr struct{ items [][2]any }

// MarshalJSON 实现（键序保持插入序）。
func (s sortedMapRepr) MarshalJSON() ([]byte, error) {
	var sb strings.Builder
	sb.WriteString("{")
	for i, item := range s.items {
		if i > 0 {
			sb.WriteString(",")
		}
		key, err := json.Marshal(item[0])
		if err != nil {
			return nil, err
		}
		sb.Write(key)
		sb.WriteString(":")
		val, err := json.Marshal(item[1])
		if err != nil {
			return nil, err
		}
		sb.Write(val)
	}
	sb.WriteString("}")
	return []byte(sb.String()), nil
}

// isCompleteIndex 完整索引判定（对齐 _is_complete_index）。
func isCompleteIndex(indexDir string) bool {
	for _, filename := range []string{build.TreeIndexFilename, build.CatalogFilename, build.IndexManifestFilename} {
		if _, err := os.Stat(filepath.Join(indexDir, filename)); err != nil {
			return false
		}
	}
	return true
}

// readJSONObject JSON 对象读取（对齐 _read_json_object：失败空表）。
func readJSONObject(path string) map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil || payload == nil {
		return map[string]any{}
	}
	return payload
}

// cleanupIndex 索引清理（对齐 _cleanup_index：持发布锁删除）。
func (t *AgenticSkillRetrievalToolkit) cleanupIndex() {
	if err := os.MkdirAll(t.IndexRoot, 0o755); err != nil {
		return
	}
	t.withPublishLock(func() {
		os.RemoveAll(t.IndexDir)
	})
}

// withPublishLock 发布锁持有（portalocker.Lock(mode="a+",timeout=30) → Go
// flock 文件锁，偏差 D-L3）。
func (t *AgenticSkillRetrievalToolkit) withPublishLock(fn func()) {
	lockPath := filepath.Join(t.IndexRoot, indexPublishLockFilename)
	release, err := acquireFlock(lockPath, 30*time.Second)
	if err != nil {
		fn()
		return
	}
	defer release()
	fn()
}

// writeIndexCommit 提交落盘（对齐 _write_index_commit）。
func writeIndexCommit(indexDir string, state map[string]any) error {
	return fingerprint.AtomicWriteJSON(filepath.Join(indexDir, ToolkitCommitFilename), state)
}

// committedIndexState 提交态（对齐 _committed_index_state）。
func committedIndexState(buildID, fingerprintStr string, recordHashesMap, sourceFileHashesMap map[string]string) map[string]any {
	return map[string]any{
		"schema_version":     1,
		"build_id":           buildID,
		"fingerprint":        fingerprintStr,
		"indexed_count":      len(recordHashesMap),
		"record_hashes":      recordHashesMap,
		"source_file_hashes": sourceFileHashesMap,
		"committed_at":       nowISO(),
	}
}

// setFailedIndexState 失败态回填（对齐 _set_failed_index_state：保留/清空
// 分支 + attempted_fingerprint）。
func setFailedIndexState(state map[string]any, previousState map[string]any, previousIndexAvailable, previousIndexPreserved bool, attemptedFingerprint string) {
	if previousIndexAvailable && previousIndexPreserved {
		state["fingerprint"] = pyStrAny(previousState["fingerprint"])
		state["indexed_count"] = intFromAny(previousState["indexed_count"])
		state["record_hashes"] = mapCopyAny(previousState["record_hashes"])
		state["source_file_hashes"] = mapCopyAny(previousState["source_file_hashes"])
	} else {
		state["fingerprint"] = ""
		state["indexed_count"] = 0
		state["record_hashes"] = map[string]any{}
		state["source_file_hashes"] = map[string]any{}
	}
	state["attempted_fingerprint"] = attemptedFingerprint
	buildState, _ := state["build"].(map[string]any)
	if buildState == nil {
		buildState = map[string]any{}
	}
	buildState["attempted_fingerprint"] = attemptedFingerprint
	state["build"] = buildState
}

// buildState 构建态载荷（对齐 _build_state）。
func buildStatePayload(status, stage, message string, progress float64, buildID string, force bool, indexedCount int, fingerprintStr string, errStr string, recordHashesMap, sourceFileHashesMap map[string]any, finished bool, elapsedSeconds float64) map[string]any {
	now := nowISO()
	logs := []map[string]any{{
		"stage": stage, "status": status, "message": message, "time": now}}
	if recordHashesMap == nil {
		recordHashesMap = map[string]any{}
	}
	if sourceFileHashesMap == nil {
		sourceFileHashesMap = map[string]any{}
	}
	return map[string]any{
		"fingerprint":        fingerprintStr,
		"indexed_count":      indexedCount,
		"record_hashes":      recordHashesMap,
		"source_file_hashes": sourceFileHashesMap,
		"updated_at":         now,
		"build": map[string]any{
			"status": status, "stage": stage, "message": message, "error": errStr,
			"progress": coerceProgress(progress), "build_id": buildID, "force": force,
			"started_at": now, "updated_at": now,
			"finished_at":     finishedOrEmpty(finished, now),
			"elapsed_seconds": elapsedSeconds,
			"logs":            logs,
		},
	}
}

// finishedOrEmpty 完成时刻或空串。
func finishedOrEmpty(finished bool, now string) string {
	if finished {
		return now
	}
	return ""
}

// setCapabilityCategoryPaths 分类路径注入（对齐 _set_capability_category_paths）。
func setCapabilityCategoryPaths(state map[string]any, paths []map[string]any) {
	buildState, _ := state["build"].(map[string]any)
	if buildState == nil {
		buildState = map[string]any{}
	}
	buildState["capability_category_paths"] = paths
	state["build"] = buildState
}

// intFromAny int 提取。
func intFromAny(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case float64:
		return int(t)
	case string:
		var n int
		if _, err := fmt.Sscanf(t, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

// mapCopyAny map 拷贝。
func mapCopyAny(v any) map[string]any {
	m, _ := v.(map[string]any)
	out := map[string]any{}
	for k, val := range m {
		out[k] = val
	}
	return out
}

// copyTree 目录递归复制（shutil.copytree 等价；与 workflows 包内实现同语义）。
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}

// ──────────────────────────── 非导出函数（续） ────────────────────────────

// randomTokenHex8 随机标识段（Python uuid4 形态的可读化等价）。
func randomTokenHex8() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}

// sha256Hex 文本哈希。
func sha256Hex(text string) string {
	digest := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%x", digest)
}

// acquireFlock flock 文件锁（portalocker.Lock(mode="a+",timeout=30) 等价，
// 偏差 D-L3：Go 无 portalocker，用 syscall.Flock 排他锁 + 超时轮询）。
func acquireFlock(lockPath string, timeout time.Duration) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			release := func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				_ = file.Close()
			}
			return release, nil
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			return nil, fmt.Errorf("publish lock timeout: %s", lockPath)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ──────────────────────────── 错误哨兵 ────────────────────────────

// SkillIndexBuildCancelledError 构建取消（对齐 SkillIndexBuildCancelled）。
type SkillIndexBuildCancelledError struct{ Msg string }

// Error 实现 error。
func (e *SkillIndexBuildCancelledError) Error() string { return e.Msg }

// SkillIndexBuildTimeoutError 构建超时（对齐 SkillIndexBuildTimeout）。
type SkillIndexBuildTimeoutError struct{ Msg string }

// Error 实现 error。
func (e *SkillIndexBuildTimeoutError) Error() string { return e.Msg }

// ──────────────────────────── 导出函数（状态机） ────────────────────────────

// BuildIndex 同步构建（对齐 build_index 全流程：记录快照 → 指纹 → 复用判定
// → 严格失败校验 → 临时区计划构建 → 校验/提交/发布 → 状态落盘）。
func (t *AgenticSkillRetrievalToolkit) BuildIndex(skills []SkillRecord, skillsDir string, force bool, buildConfig *SkillIndexBuildConfig, llmConfig *LLMConfig, progressCallback func(map[string]any), cancelToken *syncToken, cancelCallable func() bool, buildIDArg string) map[string]any {
	// 锁对齐 Python（批四修正）：Python build_index 构建全程不持实例锁
	// （状态一致性由文件 flock + atomic_write_json 保证）——这里只在内存
	// 字段读写短临界区持锁，LLM 构建/状态文件段不持锁，Status 轮询不阻塞
	t.toolkitMu.Lock()
	records := []SkillRecord{}
	for _, record := range t.resolveRecords(skills, skillsDir) {
		records = append(records, snapshotRecordSource(record))
	}
	if skillsDir != "" {
		t.skillsDir = expandUser(skillsDir)
	}
	t.skills = append([]SkillRecord(nil), records...)
	buildCfg := t.buildConfig
	if buildConfig != nil {
		buildCfg = buildConfig
		t.buildConfig = buildCfg
	}
	llmCfg := t.llmConfig
	if llmConfig != nil {
		llmCfg = llmConfig
		t.llmConfig = llmCfg
	}
	t.toolkitMu.Unlock()
	started := time.Now()
	buildID := buildIDArg
	if buildID == "" {
		buildID = newBuildID()
	}
	recordHashesMap := recordHashes(records)
	sourceFileHashesMap := sourceFileHashes(records)
	fingerprintStr := indexFingerprint(records, buildCfg, recordHashesMap, sourceFileHashesMap)
	previousRootState := t.readState()
	previousIndexState := t.readCommittedIndexState(previousRootState)
	previousIndexAvailable := isCompleteIndex(t.IndexDir)
	_ = os.MkdirAll(t.IndexRoot, 0o755)

	if len(records) == 0 {
		if !buildCfg.PreservePreviousIndexOnFailure {
			t.cleanupIndex()
		}
		state := buildStatePayload("failed", "scan",
			"No enabled skills were provided.", 1.0, buildID, force, 0, fingerprintStr,
			"No enabled skills were provided.", nil, nil, true, 0)
		setFailedIndexState(state, previousIndexState, previousIndexAvailable,
			buildCfg.PreservePreviousIndexOnFailure, fingerprintStr)
		t.writeState(state, buildID, true, false)
		return toolkitResult(false, "Skill index build failed: no enabled skills were provided.", state, nil, nil)
	}

	if !force && t.isFresh(fingerprintStr) {
		state := buildStatePayload("success", "reuse",
			"Existing skill index is fresh; reused without rebuilding.", 1.0, buildID, force,
			len(records), fingerprintStr, "", recordHashesAny(recordHashesMap), sourceFileHashesAny(sourceFileHashesMap), true,
			time.Since(started).Seconds())
		t.writeState(state, buildID, true, false)
		return toolkitResult(true, fmt.Sprintf("Skill index is fresh. %d skills indexed.", len(records)), state, nil, nil)
	}

	cancelCheck := cancelCheckToken(cancelToken, cancelCallable)
	buildChecker := buildCheck(cancelCheck, started, buildCfg.TotalTimeoutSeconds)
	t.setRunningState(buildID, "prepare", "Preparing skill index build.", 0.05, force, len(records), fingerprintStr)
	emit(progressCallback, t.LoadIndexStatus("", true, false, false))
	if err := buildChecker("prepare"); err != nil {
		return t.cancelledOrFailedResult(err, buildID, started, fingerprintStr, force, buildCfg,
			previousIndexState, previousIndexAvailable)
	}

	if buildCfg.StrictFailure && !(llmCfg.Model != "" && (llmCfg.Client != nil || llmCfg.APIKey != "")) {
		errStr := "Skill index build requires a model and API key in strict failure mode."
		if !buildCfg.PreservePreviousIndexOnFailure {
			t.cleanupIndex()
		}
		state := buildStatePayload("failed", "llm_config", "Build LLM configuration is missing.", 1.0,
			buildID, force, 0, fingerprintStr, errStr, nil, nil, true, time.Since(started).Seconds())
		setFailedIndexState(state, previousIndexState, previousIndexAvailable,
			buildCfg.PreservePreviousIndexOnFailure, fingerprintStr)
		t.writeState(state, buildID, false, false)
		return toolkitResult(false, fmt.Sprintf("Skill index build failed: %s", errStr), map[string]any{
			"index_updated":            false,
			"previous_index_available": previousIndexAvailable,
			"previous_index_preserved": previousIndexAvailable && buildCfg.PreservePreviousIndexOnFailure,
		}, nil, map[string]any{"code": "llm_config_missing", "message": errStr})
	}

	tmpRoot, err := os.MkdirTemp("", "symphony-skill-index-")
	if err != nil {
		return t.failedBuildResult(normalizeError(err), buildID, started, fingerprintStr, force,
			0, buildCfg.PreservePreviousIndexOnFailure, previousIndexState, previousIndexAvailable)
	}
	defer os.RemoveAll(tmpRoot)
	itemJSONL := filepath.Join(tmpRoot, "skills.jsonl")
	baseIndexDir := filepath.Join(tmpRoot, "base-index")
	baseState := map[string]any{}
	if !force {
		baseState = t.snapshotIndexBase(baseIndexDir)
	}
	plan := t.selectBuildPlan(records, force, baseIndexDir, baseState)
	writeRecordsJSONL(plan.Records, itemJSONL)
	outputDir := filepath.Join(tmpRoot, "index")
	published := false
	committedState := map[string]any{}
	defer func() {}()
	// build 阶段
	t.setRunningState(buildID, "build", "Building skill tree index.", 0.2, force, len(records), fingerprintStr)
	emit(progressCallback, t.LoadIndexStatus("", true, false, false))
	if err := buildChecker("build"); err != nil {
		return t.cancelledOrFailedResult(err, buildID, started, fingerprintStr, force, buildCfg,
			previousIndexState, previousIndexAvailable)
	}
	config := toRetrievalBuildConfig(buildCfg, llmCfg)
	if previousIndexAvailable && buildCfg.PreservePreviousIndexOnFailure {
		// 成功的扁平回退不得在 LLM 失败后顶替可用分类树
		config.AllowFallbackTree = false
	}
	runErr := runIndexBuilder(plan.Operation, itemJSONL, outputDir, baseIndexDir, config)
	if runErr != nil && plan.Operation != "build" {
		// 增量失败 → 全量重建（对齐 except 分支）
		t.setRunningState(buildID, "build",
			"Incremental skill index build failed; rebuilding the full index.", 0.35, force, len(records), fingerprintStr)
		os.RemoveAll(outputDir)
		writeRecordsJSONL(records, itemJSONL)
		runErr = runIndexBuilder("build", itemJSONL, outputDir, baseIndexDir, config)
	}
	if runErr != nil {
		return t.failedBuildResult(normalizeError(runErr), buildID, started, fingerprintStr, force,
			0, buildCfg.PreservePreviousIndexOnFailure, previousIndexState, previousIndexAvailable)
	}
	if err := buildChecker("publish"); err != nil {
		return t.cancelledOrFailedResult(err, buildID, started, fingerprintStr, force, buildCfg,
			previousIndexState, previousIndexAvailable)
	}
	if !isCompleteIndex(outputDir) {
		return t.failedBuildResult("index artifacts are incomplete", buildID, started, fingerprintStr, force,
			0, buildCfg.PreservePreviousIndexOnFailure, previousIndexState, previousIndexAvailable)
	}
	capabilityCategoryPaths, err := loadCapabilityCategoryPaths(outputDir, plan.ResponseWorkerIDs)
	if err != nil {
		return t.failedBuildResult(normalizeError(err), buildID, started, fingerprintStr, force,
			0, buildCfg.PreservePreviousIndexOnFailure, previousIndexState, previousIndexAvailable)
	}
	if err := validateIndexWorkerIDs(outputDir, resolvedWorkerIDSet(records)); err != nil {
		return t.failedBuildResult(normalizeError(err), buildID, started, fingerprintStr, force,
			0, buildCfg.PreservePreviousIndexOnFailure, previousIndexState, previousIndexAvailable)
	}
	committedState = committedIndexState(buildID, fingerprintStr, recordHashesMap, sourceFileHashesMap)
	if err := writeIndexCommit(outputDir, committedState); err != nil {
		return t.failedBuildResult(normalizeError(err), buildID, started, fingerprintStr, force,
			0, buildCfg.PreservePreviousIndexOnFailure, previousIndexState, previousIndexAvailable)
	}
	t.setRunningState(buildID, "publish", "Publishing skill index.", 0.9, force, len(records), fingerprintStr)
	if err := t.publishIndex(outputDir, buildID); err != nil {
		if _, cancelled := err.(*SkillIndexBuildCancelledError); cancelled {
			return t.cancelledOrFailedResult(err, buildID, started, fingerprintStr, force, buildCfg,
				previousIndexState, previousIndexAvailable)
		}
		return t.failedBuildResult(normalizeError(err), buildID, started, fingerprintStr, force,
			0, buildCfg.PreservePreviousIndexOnFailure, previousIndexState, previousIndexAvailable)
	}
	published = true
	t.toolkitMu.Lock()
	t.clearLoadedIndex()
	t.toolkitMu.Unlock()
	elapsed := time.Since(started).Seconds()
	state := buildStatePayload("success", "success", "Skill index build completed.", 1.0, buildID, force,
		len(records), fingerprintStr, "", recordHashesAny(recordHashesMap), sourceFileHashesAny(sourceFileHashesMap), true, elapsed)
	setCapabilityCategoryPaths(state, capabilityCategoryPaths)
	t.writeState(state, buildID, false, false)
	_ = published
	return toolkitResult(true, fmt.Sprintf("Skill index build completed. %d skills indexed.", len(records)),
		map[string]any{
			"index_dir": t.IndexDir, "elapsed_seconds": elapsed,
			"capability_category_paths": capabilityCategoryPaths,
		}, nil, nil)
}

// cancelledOrFailedResult 取消/失败统一出口（_cancelled_result/_failed_build_result
// 双形态分流）。
func (t *AgenticSkillRetrievalToolkit) cancelledOrFailedResult(err error, buildID string, started time.Time, fingerprintStr string, force bool, buildCfg *SkillIndexBuildConfig, previousIndexState map[string]any, previousIndexAvailable bool) map[string]any {
	if _, isCancelled := err.(*SkillIndexBuildCancelledError); isCancelled {
		return t.cancelledResult(buildID, started, fingerprintStr)
	}
	return t.failedBuildResult(normalizeError(err), buildID, started, fingerprintStr, force,
		0, buildCfg.PreservePreviousIndexOnFailure, previousIndexState, previousIndexAvailable)
}

// BuildIndexAsync 异步构建（对齐 build_index_async：任务表登记 + goroutine）。
func (t *AgenticSkillRetrievalToolkit) BuildIndexAsync(skills []SkillRecord, skillsDir string, force bool, buildConfig *SkillIndexBuildConfig, llmConfig *LLMConfig, replaceRunning bool) map[string]any {
	key := t.IndexRoot
	tasksLock.Lock()
	defer tasksLock.Unlock()
	existing := tasks[key]
	cancelEvent := &syncToken{}
	buildID := newBuildID()
	activeBuildID := t.setQueuedState(buildID, force, replaceRunning)
	if activeBuildID != "" {
		return toolkitResult(true, "Skill index build is already running.",
			map[string]any{"build_id": activeBuildID, "state": "running"}, nil, nil)
	}
	if existing != nil && !isTaskDone(existing) {
		existing.CancelToken.Set()
	}
	task := &BuildTask{CancelToken: cancelEvent, BuildID: buildID, Done: make(chan struct{})}
	task.alive = func() bool {
		select {
		case <-task.Done:
			return false
		default:
			return true
		}
	}
	tasks[key] = task
	go func() {
		defer close(task.Done)
		defer func() {
			tasksLock.Lock()
			if tasks[key].BuildID == buildID {
				delete(tasks, key)
			}
			tasksLock.Unlock()
		}()
		t.BuildIndex(skills, skillsDir, force, buildConfig, llmConfig, nil, cancelEvent, nil, buildID)
	}()
	return toolkitResult(true, "Skill index build started.",
		map[string]any{"build_id": buildID, "state": "running"}, nil, nil)
}

// isTaskDone 任务完结判定。
func isTaskDone(task *BuildTask) bool {
	if task == nil {
		return true
	}
	if task.alive != nil {
		return !task.alive()
	}
	select {
	case <-task.Done:
		return true
	default:
		return false
	}
}

// CheckBuildStatus 构建状态查询（对齐 check_build_status）。
func (t *AgenticSkillRetrievalToolkit) CheckBuildStatus(buildID string, includeLogs, includeInventory, refreshInventory bool) map[string]any {
	status := t.LoadIndexStatus(buildID, includeLogs, includeInventory, refreshInventory)
	message := statusMessage(pyStrAny(status["status"]))
	if message == "" {
		message = statusMessage("idle")
	}
	return toolkitResult(true, statusMessage(pyStrAny(status["status"])), status, nil, nil)
}

// CancelBuild 取消构建（对齐 cancel_build：任务置位 + 状态改写 + 等待）。
func (t *AgenticSkillRetrievalToolkit) CancelBuild(buildID string, wait bool, timeoutSeconds float64) map[string]any {
	key := t.IndexRoot
	cancelled := false
	activeBuildID := ""
	tasksLock.Lock()
	task := tasks[key]
	if task != nil && !isTaskDone(task) {
		activeBuildID = task.BuildID
		if buildID != "" && buildID != activeBuildID {
			tasksLock.Unlock()
			return buildIDMismatchResult(buildID, activeBuildID)
		}
	}
	if isRunningBuildTask(task, buildID) {
		task.CancelToken.Set()
		cancelled = true
	}
	tasksLock.Unlock()
	state := t.readState()
	buildState, _ := state["build"].(map[string]any)
	if buildState == nil {
		buildState = map[string]any{}
	}
	persistedBuildID := pyStrAny(buildState["build_id"])
	if !cancelled && buildID != "" {
		if pyStrAny(buildState["status"]) == "running" && buildID != persistedBuildID {
			return buildIDMismatchResult(buildID, persistedBuildID)
		}
	}
	if cancelled || pyStrAny(buildState["status"]) == "running" {
		cancelled = true
		buildState["status"] = "cancelled"
		buildState["stage"] = "cancelled"
		buildState["message"] = "Skill index build cancellation requested."
		buildState["progress"] = 1.0
		buildState["finished_at"] = nowISO()
		buildState["capability_category_paths"] = []map[string]any{}
		state["build"] = buildState
		t.writeState(state, persistedBuildID, false, false)
	}
	if wait && cancelled {
		deadline := time.Now().Add(time.Duration(timeoutSeconds * float64(time.Second)))
		for time.Now().Before(deadline) {
			tasksLock.Lock()
			task := tasks[key]
			done := task == nil || isTaskDone(task)
			tasksLock.Unlock()
			if done {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	message := "No running skill index build."
	if cancelled {
		message = "Skill index build cancellation requested."
	}
	stateLabel := "idle"
	if cancelled {
		stateLabel = "cancelled"
	}
	buildIDOut := buildID
	if buildIDOut == "" {
		buildIDOut = pyStrAny(buildState["build_id"])
	}
	return toolkitResult(true, message,
		map[string]any{"state": stateLabel, "build_id": buildIDOut}, nil, nil)
}

// isRunningBuildTask 任务运行判定（对齐 _is_running_build_task）。
func isRunningBuildTask(task *BuildTask, buildID string) bool {
	if task == nil {
		return false
	}
	if isTaskDone(task) {
		return false
	}
	if buildID == "" {
		return true
	}
	return task.BuildID == buildID
}

// ──────────────────────────── 非导出函数（状态机内部） ────────────────────────────

// readState 状态读取（对齐 _read_state）。
func (t *AgenticSkillRetrievalToolkit) readState() map[string]any {
	return readJSONObject(filepath.Join(t.IndexRoot, ToolkitStateFilename))
}

// readCommittedIndexState 提交态读取（对齐 _read_committed_index_state：锁内
// 恢复 + commit 优先回退 state）。
func (t *AgenticSkillRetrievalToolkit) readCommittedIndexState(fallback map[string]any) map[string]any {
	_ = os.MkdirAll(t.IndexRoot, 0o755)
	t.withPublishLock(func() {
		RecoverIndexDirectoryUnlocked(t.IndexDir, false, nil)
	})
	commitPath := filepath.Join(t.IndexDir, ToolkitCommitFilename)
	if _, err := os.Stat(commitPath); err == nil {
		return readJSONObject(commitPath)
	}
	return mapCopyAny(fallback)
}

// writeState 状态写入（对齐 _write_state：锁内 expected_build_id 三态校验）。
func (t *AgenticSkillRetrievalToolkit) writeState(state map[string]any, expectedBuildID string, claim bool, progress bool) bool {
	_ = os.MkdirAll(t.IndexRoot, 0o755)
	payload := map[string]any{}
	for k, v := range state {
		payload[k] = v
	}
	payload["updated_at"] = nowISO()
	var result bool
	t.withPublishLock(func() {
		current := readJSONObject(filepath.Join(t.IndexRoot, ToolkitStateFilename))
		currentBuild, _ := current["build"].(map[string]any)
		if currentBuild == nil {
			currentBuild = map[string]any{}
		}
		currentBuildID := pyStrAny(currentBuild["build_id"])
		currentStatus := pyStrAny(currentBuild["status"])
		if expectedBuildID != "" {
			if claim {
				if currentStatus == "running" && currentBuildID != "" && currentBuildID != expectedBuildID {
					result = false
					return
				}
			} else if progress {
				if currentBuildID != expectedBuildID || currentStatus != "running" {
					result = false
					return
				}
			} else if currentBuildID != expectedBuildID {
				result = false
				return
			}
		}
		if err := fingerprint.AtomicWriteJSON(filepath.Join(t.IndexRoot, ToolkitStateFilename), payload); err != nil {
			result = false
			return
		}
		result = true
	})
	return result
}

// setRunningState 运行态（对齐 _set_running_state：日志截 40 条 + prepare
// claim 语义）。
func (t *AgenticSkillRetrievalToolkit) setRunningState(buildID, stage, message string, progress float64, force bool, indexedCount int, fingerprintStr string) {
	state := t.readState()
	previousBuild, _ := state["build"].(map[string]any)
	if previousBuild == nil {
		previousBuild = map[string]any{}
	}
	logs, _ := previousBuild["logs"].([]any)
	logs = append(logs, map[string]any{
		"stage": stage, "status": "running", "message": message, "time": nowISO()})
	if len(logs) > 40 {
		logs = logs[len(logs)-40:]
	}
	buildState := map[string]any{}
	for k, v := range previousBuild {
		buildState[k] = v
	}
	buildState["status"] = "running"
	buildState["stage"] = stage
	buildState["message"] = message
	buildState["error"] = ""
	buildState["progress"] = coerceProgress(progress)
	buildState["build_id"] = buildID
	buildState["force"] = force
	buildState["target_count"] = indexedCount
	startedAt := pyStrAny(previousBuild["started_at"])
	if startedAt == "" {
		startedAt = nowISO()
	}
	buildState["started_at"] = startedAt
	buildState["updated_at"] = nowISO()
	buildState["attempted_fingerprint"] = fingerprintStr
	buildState["capability_category_paths"] = []map[string]any{}
	buildState["logs"] = logs
	state["build"] = buildState
	state["attempted_fingerprint"] = fingerprintStr
	state["updated_at"] = nowISO()
	if !isCompleteIndex(t.IndexDir) {
		if _, ok := state["fingerprint"]; !ok {
			state["fingerprint"] = ""
		}
		if _, ok := state["indexed_count"]; !ok {
			state["indexed_count"] = 0
		}
	}
	t.writeState(state, buildID, stage == "prepare", stage != "prepare")
}

// setQueuedState 排队态（对齐 _set_queued_state：锁内完成态归并/活跃冲突
// 检测/排队写入；返回活跃 build_id 或空）。
func (t *AgenticSkillRetrievalToolkit) setQueuedState(buildID string, force bool, replaceRunning bool) string {
	_ = os.MkdirAll(t.IndexRoot, 0o755)
	var activeID string
	t.withPublishLock(func() {
		RecoverIndexDirectoryUnlocked(t.IndexDir, false, nil)
		state := readJSONObject(filepath.Join(t.IndexRoot, ToolkitStateFilename))
		previousBuild, _ := state["build"].(map[string]any)
		if previousBuild == nil {
			previousBuild = map[string]any{}
		}
		activeBuildID := pyStrAny(previousBuild["build_id"])
		committed := map[string]any{}
		if isCompleteIndex(t.IndexDir) {
			committed = readJSONObject(filepath.Join(t.IndexDir, ToolkitCommitFilename))
		}
		committedBuildID := pyStrAny(committed["build_id"])
		if pyStrAny(previousBuild["status"]) == "running" && activeBuildID != "" && activeBuildID == committedBuildID {
			previousBuild["status"] = "success"
			previousBuild["stage"] = "success"
			previousBuild["message"] = "Skill index build completed."
			previousBuild["error"] = ""
			previousBuild["progress"] = 1.0
			committedAt := pyStrAny(committed["committed_at"])
			if committedAt == "" {
				committedAt = nowISO()
			}
			previousBuild["finished_at"] = committedAt
			for _, key := range []string{"fingerprint", "indexed_count", "record_hashes", "source_file_hashes"} {
				if v, ok := committed[key]; ok {
					state[key] = v
				}
			}
		}
		if pyStrAny(previousBuild["status"]) == "running" && activeBuildID != "" {
			if activeBuildID != buildID && !replaceRunning {
				activeID = activeBuildID
				return
			}
		}
		now := nowISO()
		logs, _ := previousBuild["logs"].([]any)
		logs = append(logs, map[string]any{
			"stage": "queued", "status": "running", "message": "Skill index build is queued.", "time": now})
		if len(logs) > 40 {
			logs = logs[len(logs)-40:]
		}
		buildState := map[string]any{}
		for k, v := range previousBuild {
			buildState[k] = v
		}
		buildState["status"] = "running"
		buildState["stage"] = "queued"
		buildState["message"] = "Skill index build is queued."
		buildState["error"] = ""
		buildState["progress"] = 0.0
		buildState["build_id"] = buildID
		buildState["force"] = force
		buildState["started_at"] = now
		buildState["updated_at"] = now
		buildState["finished_at"] = ""
		buildState["capability_category_paths"] = []map[string]any{}
		buildState["logs"] = logs
		state["build"] = buildState
		state["updated_at"] = now
		_ = fingerprint.AtomicWriteJSON(filepath.Join(t.IndexRoot, ToolkitStateFilename), state)
		activeID = ""
	})
	return activeID
}

// markStartFailure 启动失败标记（对齐 _mark_start_failure）。
func (t *AgenticSkillRetrievalToolkit) markStartFailure(buildID, errStr string) {
	state := t.readState()
	buildState, _ := state["build"].(map[string]any)
	if buildState == nil {
		buildState = map[string]any{}
	}
	buildState["status"] = "failed"
	buildState["stage"] = "failed"
	buildState["message"] = "Skill index build thread could not be started."
	buildState["error"] = errStr
	buildState["progress"] = 1.0
	buildState["finished_at"] = nowISO()
	state["build"] = buildState
	t.writeState(state, buildID, false, false)
}

// cancelledResult 取消出口（对齐 _cancelled_result）。
func (t *AgenticSkillRetrievalToolkit) cancelledResult(buildID string, started time.Time, fingerprintStr string) map[string]any {
	state := t.readState()
	committed := t.readCommittedIndexState(state)
	previousBuild, _ := state["build"].(map[string]any)
	if previousBuild == nil {
		previousBuild = map[string]any{}
	}
	now := nowISO()
	buildState := map[string]any{}
	for k, v := range previousBuild {
		buildState[k] = v
	}
	buildState["status"] = "cancelled"
	buildState["stage"] = "cancelled"
	buildState["message"] = "Skill index build was cancelled."
	buildState["error"] = ""
	buildState["progress"] = 1.0
	buildState["build_id"] = buildID
	buildState["updated_at"] = now
	buildState["finished_at"] = now
	buildState["elapsed_seconds"] = time.Since(started).Seconds()
	buildState["attempted_fingerprint"] = fingerprintStr
	buildState["capability_category_paths"] = []map[string]any{}
	state["build"] = buildState
	state["attempted_fingerprint"] = fingerprintStr
	state["updated_at"] = now
	if isCompleteIndex(t.IndexDir) {
		for _, key := range []string{"fingerprint", "indexed_count", "record_hashes", "source_file_hashes"} {
			if v, ok := committed[key]; ok {
				state[key] = v
			}
		}
	} else {
		state["fingerprint"] = ""
		state["indexed_count"] = 0
		state["record_hashes"] = map[string]any{}
		state["source_file_hashes"] = map[string]any{}
	}
	t.writeState(state, buildID, false, false)
	return toolkitResult(false, "Skill index build was cancelled.", state, nil,
		map[string]any{"code": "cancelled", "message": "cancelled"})
}

// failedBuildResult 失败出口（对齐 _failed_build_result）。
func (t *AgenticSkillRetrievalToolkit) failedBuildResult(errStr, buildID string, started time.Time, fingerprintStr string, force bool, indexedCount int, preservePreviousIndex bool, previousState map[string]any, previousIndexAvailable bool) map[string]any {
	if previousState == nil {
		previousState = t.readState()
	}
	if !preservePreviousIndex {
		t.cleanupIndex()
	}
	state := buildStatePayload("failed", "failed", "Skill index build failed.", 1.0, buildID, force,
		indexedCount, fingerprintStr, errStr, nil, nil, true, time.Since(started).Seconds())
	setFailedIndexState(state, previousState, previousIndexAvailable, preservePreviousIndex, fingerprintStr)
	t.writeState(state, buildID, false, false)
	return toolkitResult(false, fmt.Sprintf("Skill index build failed: %s", errStr), map[string]any{
		"index_updated":            false,
		"previous_index_available": previousIndexAvailable,
		"previous_index_preserved": previousIndexAvailable && preservePreviousIndex,
	}, nil, map[string]any{"code": "build_failed", "message": errStr})
}

// hasRunningTask 活跃任务判定（对齐 _has_running_task）。
func (t *AgenticSkillRetrievalToolkit) hasRunningTask(buildID string) bool {
	tasksLock.Lock()
	defer tasksLock.Unlock()
	task := tasks[t.IndexRoot]
	return isRunningBuildTask(task, buildID)
}

// ──────────────────────────── 助手 ────────────────────────────

// recordHashesAny any 化。
func recordHashesAny(m map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// sourceFileHashesAny any 化。
func sourceFileHashesAny(m map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// resolvedWorkerIDSet worker 集合。
func resolvedWorkerIDSet(records []SkillRecord) map[string]bool {
	out := map[string]bool{}
	for _, record := range records {
		out[record.ResolvedWorkerID()] = true
	}
	return out
}

// pyOrStr or 默认（agent 包内）。
func pyOrStr(s, def string) string {
	if s != "" {
		return s
	}
	return def
}

// ──────────────────────────── 导出函数（运行时与检索面） ────────────────────────────

// IsFresh 指纹新鲜判定（对齐 _is_fresh）。
func (t *AgenticSkillRetrievalToolkit) IsFresh(fingerprintStr string) bool {
	return t.isFresh(fingerprintStr)
}

// isFresh 内部判定。
func (t *AgenticSkillRetrievalToolkit) isFresh(fingerprintStr string) bool {
	state := t.readCommittedIndexState(t.readState())
	return isCompleteIndex(t.IndexDir) && pyStrAny(state["fingerprint"]) == fingerprintStr
}

// LoadIndexStatus 状态装载（对齐 load_index_status；公开面持实例锁）。
func (t *AgenticSkillRetrievalToolkit) LoadIndexStatus(buildID string, includeLogs, includeInventory, refreshInventory bool) map[string]any {
	t.toolkitMu.Lock()
	defer t.toolkitMu.Unlock()
	return t.loadIndexStatusLocked(buildID, includeLogs, includeInventory, refreshInventory)
}

// loadIndexStatusLocked 锁内实现（公开 LoadIndexStatus 转发；调用方须持锁）。
func (t *AgenticSkillRetrievalToolkit) loadIndexStatusLocked(buildID string, includeLogs, includeInventory, refreshInventory bool) map[string]any {
	state := t.readState()
	buildState, _ := state["build"].(map[string]any)
	if buildState == nil {
		buildState = map[string]any{}
	}
	committed := t.readCommittedIndexState(state)
	indexExists := isCompleteIndex(t.IndexDir)
	if !indexExists {
		committed = map[string]any{}
	}
	committedBuildID := pyStrAny(committed["build_id"])
	if indexExists && pyStrAny(buildState["status"]) == "running" {
		if committedBuildID != "" && committedBuildID == pyStrAny(buildState["build_id"]) {
			committedAt := pyStrAny(committed["committed_at"])
			if committedAt == "" {
				committedAt = nowISO()
			}
			buildState["status"] = "success"
			buildState["stage"] = "success"
			buildState["message"] = "Skill index build completed."
			buildState["error"] = ""
			buildState["progress"] = 1.0
			buildState["finished_at"] = committedAt
			state["build"] = buildState
			for _, key := range []string{"fingerprint", "indexed_count", "record_hashes", "source_file_hashes"} {
				if v, ok := committed[key]; ok {
					state[key] = v
				}
			}
			t.writeState(state, committedBuildID, false, false)
		}
	}
	if !indexExists {
		state["indexed_count"] = 0
		if pyStrAny(buildState["status"]) == "success" {
			buildState["status"] = "idle"
			buildState["stage"] = "missing"
			buildState["message"] = "No usable skill index is available."
			buildState["error"] = ""
			buildState["progress"] = 0.0
			buildState["updated_at"] = nowISO()
			state["build"] = buildState
			state["fingerprint"] = ""
			t.writeState(state, pyStrAny(buildState["build_id"]), false, false)
		}
	}
	var capabilityCategoryPaths []map[string]any
	if pyStrAny(buildState["status"]) == "success" {
		if raw, ok := buildState["capability_category_paths"].([]map[string]any); ok {
			capabilityCategoryPaths = raw
		}
	}
	currentRecords := t.currentRecords(refreshInventory)
	currentFingerprint := indexFingerprint(currentRecords, t.buildConfig, nil, nil)
	statusValue := pyStrAny(buildState["status"])
	if statusValue == "" {
		statusValue = "idle"
	}
	status := map[string]any{
		"status":                    statusValue,
		"stage":                     pyStrAny(buildState["stage"]),
		"progress":                  coerceProgress(buildState["progress"]),
		"message":                   pyStrAny(buildState["message"]),
		"error":                     pyStrAny(buildState["error"]),
		"build_id":                  pyStrAny(buildState["build_id"]),
		"force":                     buildState["force"],
		"started_at":                pyStrAny(buildState["started_at"]),
		"finished_at":               pyStrAny(buildState["finished_at"]),
		"updated_at":                pyStrAny(buildState["updated_at"]),
		"elapsed_seconds":           pyFloatAny(buildState["elapsed_seconds"]),
		"index_dir":                 t.IndexDir,
		"index_exists":              indexExists,
		"fresh":                     indexExists && pyStrAny(committed["fingerprint"]) == currentFingerprint,
		"indexed_count":             committedIndexedCount(committed, indexExists),
		"fingerprint":               pyStrAny(committed["fingerprint"]),
		"capability_category_paths": capabilityCategoryPaths,
	}
	if includeLogs {
		status["logs"] = buildState["logs"]
	}
	if includeInventory {
		status["inventory"] = map[string]any{
			"count":       len(currentRecords),
			"fingerprint": recordsFingerprint(currentRecords),
		}
	}
	statusBuildID := pyStrAny(status["build_id"])
	if buildID != "" && statusBuildID != "" && buildID != statusBuildID {
		status["message"] = fmt.Sprintf("Latest build id is %s; requested %s.", statusBuildID, buildID)
	}
	return status
}

// committedIndexedCount 提交计数。
func committedIndexedCount(committed map[string]any, indexExists bool) int {
	if !indexExists {
		return 0
	}
	return intFromAny(committed["indexed_count"])
}

// pyFloatAny float 提取。
func pyFloatAny(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	}
	return 0.0
}

// LoadIndexTree 树大纲装载（对齐 load_index_tree：新鲜校验 + 发布锁装载 +
// 大纲渲染）。
func (t *AgenticSkillRetrievalToolkit) LoadIndexTree(language string, maxNodes int, validateFresh, refreshInventory bool) map[string]any {
	var errStr string
	if validateFresh {
		errStr = t.indexReadinessError(refreshInventory)
	}
	if errStr != "" {
		return toolkitResult(false, indexUnavailableText(errStr, language),
			map[string]any{"index_exists": isCompleteIndex(t.IndexDir), "tree": []map[string]any{}}, nil, nil)
	}
	var payload map[string]any
	t.withPublishLock(func() {
		RecoverIndexDirectoryUnlocked(t.IndexDir, false, nil)
		p, err := buildTreePresetLoader(filepath.Join(t.IndexDir, build.TreeIndexFilename))
		if err == nil {
			payload = p
		}
	})
	var nodes []map[string]any
	if raw, ok := payload["nodes"].([]any); ok {
		for _, item := range raw {
			if m, ok := item.(map[string]any); ok {
				nodes = append(nodes, m)
			}
		}
	}
	outline := renderTreeOutline(nodes, maxNodes)
	message := outline
	if message == "" {
		message = "Skill index tree is empty."
	}
	return toolkitResult(true, message,
		map[string]any{"index_exists": true, "tree": treePayload(nodes)}, nil, nil)
}

// BranchExplore 分支探索（对齐 branch_explore：检索面 ⤴️16.5 降级——provider
// fragment 为空占位，输出可用性受限文案 + 节点统计回退渲染）。
func (t *AgenticSkillRetrievalToolkit) BranchExplore(nodeIDs []string, visibleSkillNames []string, retrievalConfig *AgenticRetrievalConfig, maxExposureDepth *int) map[string]any {
	t.toolkitMu.Lock()
	defer t.toolkitMu.Unlock()
	if errStr := t.ensureRuntimeLocked(visibleSkillNames); errStr != "" {
		return toolkitResult(false, indexUnavailableText(normalizeErrorStr(errStr), "en"), nil, nil, nil)
	}
	nodes, errStr := t.resolveNodes(nodeIDs, false)
	if errStr != "" {
		return toolkitResult(false, errStr, nil, nil, nil)
	}
	for _, node := range nodes {
		if node.NodeID == "ROOT" {
			return toolkitResult(false,
				"`ROOT` is already summarized in the retrieval prompt. "+
					"Call `branch_explore` with a first-level category id.", nil, nil, nil)
		}
	}
	baseConfig := t.retrievalConfig
	if retrievalConfig != nil {
		baseConfig = retrievalConfig
	}
	config := *baseConfig
	if maxExposureDepth != nil {
		config.MaxExposureDepth = *maxExposureDepth
	}
	provider := &searchruntime.DefaultCurrentSubtreeProvider{
		Config:           progressiveConfig(&config),
		SubtreeItemCount: func(n *common.RetrieverNode) int { return t.nodeStats(n)["skill_count"] },
		Cache:            map[string]*searchruntime.CurrentSubtree{},
	}
	lines := []string{"# Skill Branch Explore", ""}
	steps := []map[string]any{}
	candidates := []map[string]any{}
	for index, node := range nodes {
		if index > 0 {
			lines = append(lines, "")
		}
		path := t.pathByID[node.NodeID]
		if len(path) == 0 {
			path = []string{"ROOT", node.NodeID}
		}
		depth := len(path) - 1
		if depth < 0 {
			depth = 0
		}
		subtree := provider.GetCurrentSubtree(&searchruntime.SearchCursor{
			Node: node, Depth: depth, BranchPath: path, TopK: config.TopK})
		// fragment 渲染 ⤴️16.5：降级为节点统计回退渲染
		t.renderPeekNode(lines, node)
		_ = subtree
		steps = append(steps, stepPayload("explore", node))
	}
	return toolkitResult(true, strings.Join(lines, "\n"), nil,
		map[string]any{"skill_tree": map[string]any{
			"query":      map[string]any{"tool": "branch_explore", "node_ids": nodeIDs},
			"steps":      steps,
			"candidates": candidates,
		}}, nil)
}

// BranchPeek 分支查看（对齐 branch_peek：节点统计渲染）。
func (t *AgenticSkillRetrievalToolkit) BranchPeek(nodeIDs []string, visibleSkillNames []string) map[string]any {
	t.toolkitMu.Lock()
	defer t.toolkitMu.Unlock()
	if errStr := t.ensureRuntimeLocked(visibleSkillNames); errStr != "" {
		return toolkitResult(false, indexUnavailableText(normalizeErrorStr(errStr), "en"), nil, nil, nil)
	}
	nodes, errStr := t.resolveNodes(nodeIDs, true)
	if errStr != "" {
		return toolkitResult(false, errStr, nil, nil, nil)
	}
	lines := []string{"# Skill Branch Peek", ""}
	steps := []map[string]any{}
	for index, node := range nodes {
		if index > 0 {
			lines = append(lines, "")
		}
		t.renderPeekNode(lines, node)
		steps = append(steps, stepPayload("peek", node))
	}
	return toolkitResult(true, strings.Join(lines, "\n"), nil,
		map[string]any{"skill_tree": map[string]any{
			"query":      map[string]any{"tool": "branch_peek", "node_ids": nodeIDs},
			"steps":      steps,
			"candidates": []map[string]any{},
		}}, nil)
}

// RenderRetrievalPrompt 检索提示词渲染（对齐 render_retrieval_prompt）。
func (t *AgenticSkillRetrievalToolkit) RenderRetrievalPrompt(language string, visibleSkillNames []string, maxChildren int) string {
	t.toolkitMu.Lock()
	defer t.toolkitMu.Unlock()
	if errStr := t.indexReadinessError(false); errStr != "" {
		return indexUnavailableText(errStr, language)
	}
	t.ensureRuntimeLocked(visibleSkillNames)
	if maxChildren < 1 {
		maxChildren = 30
	}
	key := "en"
	if strings.HasPrefix(language, "zh") {
		key = "zh"
	}
	prompt, err := commonprompts.GetPrompt(commonprompts.AgenticRetrievalYAML, "retrieval_prompt", key)
	if err != nil {
		prompt = ""
	}
	if t.filteredRoot == nil {
		return prompt
	}
	root := t.filteredRoot
	var sb strings.Builder
	sb.WriteString(prompt)
	if len(root.Items) > 0 {
		sb.WriteString("\n\n## Skills at root\n")
		for _, item := range root.Items {
			sb.WriteString(fmt.Sprintf("- `%s`: %s\n", item.ItemID, item.Description))
		}
	}
	childCount := 0
	if len(root.Children) > 0 {
		sb.WriteString("\n## Branches\n")
		for _, child := range root.Children {
			if childCount >= maxChildren {
				remaining := len(root.Children) - maxChildren
				sb.WriteString(fmt.Sprintf("- ... %d more branches\n", remaining))
				break
			}
			stats := t.nodeStats(&child)
			sb.WriteString(fmt.Sprintf("- `%s` (%d skills)\n", child.NodeID, stats["skill_count"]))
			childCount++
		}
	}
	return sb.String()
}

// UpdateSkills 技能集更新（对齐 update_skills）。
func (t *AgenticSkillRetrievalToolkit) UpdateSkills(skills []SkillRecord) {
	t.toolkitMu.Lock()
	defer t.toolkitMu.Unlock()
	t.skills = CoerceSkillRecords(skills)
}

// UpdateVisibleSkills 可见集更新（对齐 update_visible_skills）。
func (t *AgenticSkillRetrievalToolkit) UpdateVisibleSkills(visibleSkillNames []string) {
	t.toolkitMu.Lock()
	defer t.toolkitMu.Unlock()
	t.visibleSkillNames = NormalizeVisibleSkillNamesSet(visibleSkillNames)
}

// Close 资源清理（对齐 close：当前为空形态）。
func (t *AgenticSkillRetrievalToolkit) Close() error { return nil }

// ──────────────────────────── 非导出函数（运行时内部） ────────────────────────────

// ensureRuntime 运行时就绪（对齐 _ensure_runtime：发布锁内恢复/新鲜校验/
// 装载/过滤索引；错误串返回形态）。
func (t *AgenticSkillRetrievalToolkit) ensureRuntime(visibleSkillNames []string) string {
	return t.ensureRuntimeLocked(visibleSkillNames)
}

// ensureRuntimeLocked 锁内实现。
func (t *AgenticSkillRetrievalToolkit) ensureRuntimeLocked(visibleSkillNames []string) string {
	visible := NormalizeVisibleSkillNamesSet(visibleSkillNames)
	if visible == nil {
		visible = t.visibleSkillNames
	}
	records := t.currentRecords(false)
	expected := ""
	if len(records) > 0 {
		expected = indexFingerprint(records, t.buildConfig, nil, nil)
	}
	var errStr string
	t.withPublishLock(func() {
		RecoverIndexDirectoryUnlocked(t.IndexDir, false, nil)
		if !isCompleteIndex(t.IndexDir) {
			errStr = fmt.Sprintf("skill index is not complete: %s", t.IndexDir)
			return
		}
		commitPath := filepath.Join(t.IndexDir, ToolkitCommitFilename)
		var committed map[string]any
		if _, err := os.Stat(commitPath); err == nil {
			committed = readJSONObject(commitPath)
		} else {
			committed = t.readState()
		}
		if expected != "" && pyStrAny(committed["fingerprint"]) != expected {
			errStr = "Skill index is stale because skills or build settings changed."
			return
		}
		generation := pyStrAny(committed["build_id"])
		if generation == "" {
			generation = pyStrAny(committed["fingerprint"])
		}
		if t.loadedIndex != nil && sameVisibleSet(visible, t.visibleSkillNames) && generation == t.loadedGeneration {
			return
		}
		loaded, err := searchartifacts.LoadRetrieverIndex(t.IndexDir)
		if err != nil {
			errStr = normalizeErrorStr(err.Error())
			return
		}
		t.loadedIndex = loaded
		t.loadedGeneration = generation
		t.visibleSkillNames = visible
		catalogByPayload := map[string]searchartifacts.CatalogRecord{}
		for _, record := range loaded.CatalogRecords {
			catalogByPayload[record.Payload] = record
		}
		t.catalogByPayload = catalogByPayload
		t.filteredRoot = filterTree(&loaded.TreeRoot, catalogByPayload, visible)
		t.nodeByID = map[string]*common.RetrieverNode{}
		t.pathByID = map[string][]string{}
		t.statsByID = map[string]map[string]int{}
		t.indexNodes(t.filteredRoot, []string{"ROOT"})
	})
	return errStr
}

// sameVisibleSet 可见集等价。
func sameVisibleSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// indexReadinessError 就绪校验（对齐 _index_readiness_error）。
func (t *AgenticSkillRetrievalToolkit) indexReadinessError(refreshInventory bool) string {
	state := t.readCommittedIndexState(t.readState())
	if !isCompleteIndex(t.IndexDir) {
		return fmt.Sprintf("Skill index is missing or incomplete: %s", t.IndexDir)
	}
	records := t.currentRecords(refreshInventory)
	if len(records) == 0 {
		return ""
	}
	expected := indexFingerprint(records, t.buildConfig, nil, nil)
	if pyStrAny(state["fingerprint"]) != expected {
		return "Skill index is stale because skills or build settings changed."
	}
	return ""
}

// clearLoadedIndex 清装载（对齐 _clear_loaded_index）。
func (t *AgenticSkillRetrievalToolkit) clearLoadedIndex() {
	t.loadedIndex = nil
	t.loadedGeneration = ""
	t.filteredRoot = nil
	t.nodeByID = map[string]*common.RetrieverNode{}
	t.pathByID = map[string][]string{}
	t.statsByID = map[string]map[string]int{}
	t.catalogByPayload = map[string]searchartifacts.CatalogRecord{}
}

// indexNodes 节点索引（对齐 _index_nodes）。
func (t *AgenticSkillRetrievalToolkit) indexNodes(node *common.RetrieverNode, path []string) {
	t.nodeByID[node.NodeID] = node
	t.pathByID[node.NodeID] = path
	for i := range node.Children {
		t.indexNodes(&node.Children[i], append(append([]string(nil), path...), node.Children[i].NodeID))
	}
}

// resolveNodes 节点解析（对齐 _resolve_nodes：缺省 ROOT/未知报错）。
func (t *AgenticSkillRetrievalToolkit) resolveNodes(nodeIDs []string, defaultRoot bool) ([]*common.RetrieverNode, string) {
	normalized := []string{}
	for _, item := range nodeIDs {
		trimmed := strings.TrimSpace(item)
		if trimmed != "" {
			normalized = append(normalized, trimmed)
		}
	}
	if len(normalized) == 0 && defaultRoot {
		normalized = []string{"ROOT"}
	}
	if len(normalized) == 0 {
		return nil, "No branch node ids were provided."
	}
	nodes := []*common.RetrieverNode{}
	missing := []string{}
	for _, nodeID := range normalized {
		node := t.nodeByID[nodeID]
		if node == nil {
			missing = append(missing, nodeID)
		} else {
			nodes = append(nodes, node)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Sprintf("Unknown skill tree branch id(s): %s.", strings.Join(missing, ", "))
	}
	return nodes, ""
}

// nodeStats 节点统计（对齐 _node_stats：缓存递归）。
func (t *AgenticSkillRetrievalToolkit) nodeStats(node *common.RetrieverNode) map[string]int {
	if cached, ok := t.statsByID[node.NodeID]; ok {
		return cached
	}
	branchCount := 0
	skillCount := len(node.Items)
	for i := range node.Children {
		branchCount++
		branchCount += t.nodeStats(&node.Children[i])["branch_count"]
		skillCount += t.nodeStats(&node.Children[i])["skill_count"]
	}
	stats := map[string]int{"branch_count": branchCount, "skill_count": skillCount}
	t.statsByID[node.NodeID] = stats
	return stats
}

// renderPeekNode 节点渲染（对齐 _render_peek_node）。
func (t *AgenticSkillRetrievalToolkit) renderPeekNode(lines []string, node *common.RetrieverNode) {
	lines = append(lines, fmt.Sprintf("## Input Node: `%s`", node.NodeID))
	if len(node.Children) == 0 {
		lines = append(lines, "", "No child branches.")
		return
	}
	lines = append(lines, "")
	for i := range node.Children {
		child := &node.Children[i]
		stats := t.nodeStats(child)
		description := compactTextForToolkit(child.Description, 140)
		suffix := ""
		if description != "" {
			suffix = " - " + description
		}
		lines = append(lines, fmt.Sprintf("- `%s`%s (%d skills)", child.NodeID, suffix, stats["skill_count"]))
	}
}

// stepPayload 步骤载荷（对齐 _step_payload）。
func stepPayload(kind string, node *common.RetrieverNode) map[string]any {
	return map[string]any{
		"source":      kind,
		"node_id":     node.NodeID,
		"label":       node.Label,
		"description": compactTextForToolkit(node.Description, 180),
	}
}

// compactTextForToolkit 紧凑化（agent 包内；语义与 build.CompactText 相同）。
func compactTextForToolkit(text string, limit int) string {
	normalized := strings.Join(strings.Fields(text), " ")
	if len([]rune(normalized)) <= limit {
		return normalized
	}
	cut := limit - 3
	if cut < 0 {
		cut = 0
	}
	return strings.TrimRight(string([]rune(normalized)[:cut]), " \t\n\r") + "..."
}

// normalizeErrorStr 错误串归一。
func normalizeErrorStr(s string) string { return s }

// snapshotIndexBase 基线快照（对齐 _snapshot_index_base：锁内恢复+拷贝）。
func (t *AgenticSkillRetrievalToolkit) snapshotIndexBase(destinationDir string) map[string]any {
	_ = os.MkdirAll(t.IndexRoot, 0o755)
	var committed map[string]any
	t.withPublishLock(func() {
		RecoverIndexDirectoryUnlocked(t.IndexDir, false, nil)
		if !isCompleteIndex(t.IndexDir) {
			committed = map[string]any{}
			return
		}
		if err := copyTree(t.IndexDir, destinationDir); err != nil {
			committed = t.readState()
			return
		}
		commitPath := filepath.Join(destinationDir, ToolkitCommitFilename)
		if _, err := os.Stat(commitPath); err == nil {
			committed = readJSONObject(commitPath)
			return
		}
		committed = t.readState()
	})
	return committed
}

// selectBuildPlan 构建计划（对齐 _select_build_plan：force/哈希差分 →
// build/add/delete）。
func (t *AgenticSkillRetrievalToolkit) selectBuildPlan(records []SkillRecord, force bool, baseIndexDir string, committedState map[string]any) IndexBuildPlan {
	resolvedBaseDir := baseIndexDir
	if resolvedBaseDir == "" {
		resolvedBaseDir = t.IndexDir
	}
	if force || !isCompleteIndex(resolvedBaseDir) {
		return IndexBuildPlan{Operation: "build", Records: records}
	}
	state := committedState
	if state == nil {
		state = t.readCommittedIndexState(t.readState())
	}
	previousHashes, _ := state["record_hashes"].(map[string]any)
	if len(previousHashes) == 0 {
		return IndexBuildPlan{Operation: "build", Records: records}
	}
	currentHashes := recordHashes(records)
	previous := map[string]bool{}
	for id := range previousHashes {
		previous[id] = true
	}
	current := map[string]bool{}
	for id := range currentHashes {
		current[id] = true
	}
	var added, removed, changed []string
	for id := range current {
		if !previous[id] {
			added = append(added, id)
		} else if pyStrAny(previousHashes[id]) != currentHashes[id] {
			changed = append(changed, id)
		}
	}
	for id := range previous {
		if !current[id] {
			removed = append(removed, id)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	changedOrAdded := append(append([]string(nil), added...), changed...)
	sort.Strings(changedOrAdded)
	if len(changed) > 0 || (len(added) > 0 && len(removed) > 0) {
		return IndexBuildPlan{Operation: "build", Records: records, ResponseWorkerIDs: changedOrAdded}
	}
	if len(added) > 0 && len(removed) == 0 {
		addedRecords := []SkillRecord{}
		for _, record := range records {
			for _, id := range added {
				if record.ResolvedWorkerID() == id {
					addedRecords = append(addedRecords, record)
				}
			}
		}
		return IndexBuildPlan{Operation: "add", Records: addedRecords, ResponseWorkerIDs: added}
	}
	if len(removed) > 0 && len(added) == 0 {
		removedRecords := []SkillRecord{}
		for _, id := range removed {
			removedRecords = append(removedRecords, SkillRecord{Name: id, WorkerID: id})
		}
		return IndexBuildPlan{Operation: "delete", Records: removedRecords}
	}
	return IndexBuildPlan{Operation: "build", Records: records}
}

// publishIndex 索引发布（对齐 _publish_index：pending 拷贝 → 锁内状态校验 →
// staging/backup 三段替换 → 清理）。
func (t *AgenticSkillRetrievalToolkit) publishIndex(candidateDir, expectedBuildID string) error {
	parent := filepath.Dir(t.IndexDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	token := fmt.Sprintf("%d-%d-%d", os.Getpid(), os.Getpid(), time.Now().UnixNano())
	backup := filepath.Join(parent, fmt.Sprintf(".%s.backup-%s", filepath.Base(t.IndexDir), token))
	pending := filepath.Join(parent, fmt.Sprintf(".%s.pending-%s", filepath.Base(t.IndexDir), token))
	staging := filepath.Join(parent, fmt.Sprintf(".%s.staging-%s", filepath.Base(t.IndexDir), token))
	defer os.RemoveAll(pending)
	defer os.RemoveAll(staging)
	if err := copyTree(candidateDir, pending); err != nil {
		return err
	}
	var publishErr error
	t.withPublishLock(func() {
		current := readJSONObject(filepath.Join(parent, ToolkitStateFilename))
		buildState, _ := current["build"].(map[string]any)
		if buildState == nil {
			buildState = map[string]any{}
		}
		if pyStrAny(buildState["build_id"]) != expectedBuildID || pyStrAny(buildState["status"]) != "running" {
			publishErr = &SkillIndexBuildCancelledError{
				Msg: "Skill index build was superseded before publication."}
			return
		}
		if err := os.Rename(pending, staging); err != nil {
			publishErr = err
			return
		}
		if _, err := os.Stat(t.IndexDir); err == nil {
			if err := os.Rename(t.IndexDir, backup); err != nil {
				publishErr = err
				return
			}
		}
		if err := os.Rename(staging, t.IndexDir); err != nil {
			if _, err := os.Stat(backup); err == nil {
				if _, err := os.Stat(t.IndexDir); err != nil {
					_ = os.Rename(backup, t.IndexDir)
				}
			}
			publishErr = err
			return
		}
	})
	if publishErr == nil {
		os.RemoveAll(backup)
	}
	return publishErr
}

// RecoverIndexDirectoryUnlocked 目录恢复（对齐 _recover_index_directory_unlocked
// :2003-2037 全语义：replace_invalid/validator 参数 + (commit 存在, staging,
// mtime_ns) 三键降序排序；批三导出供 discovery 去重消费，D-16-4-2 回收）。
func RecoverIndexDirectoryUnlocked(indexDir string, replaceInvalid bool, validator func(string) bool) bool {
	if isCompleteIndex(indexDir) && !replaceInvalid {
		return false
	}
	parent := filepath.Dir(indexDir)
	name := filepath.Base(indexDir)
	var candidates []string
	for _, pattern := range []string{"." + name + ".staging-*", "." + name + ".backup-*"} {
		matches, _ := filepath.Glob(filepath.Join(parent, pattern))
		for _, path := range matches {
			valid := false
			if validator != nil {
				valid = validator(path)
			} else {
				valid = isCompleteIndex(path)
			}
			if info, err := os.Stat(path); err == nil && info.IsDir() && valid {
				candidates = append(candidates, path)
			}
		}
	}
	if len(candidates) == 0 {
		return false
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		// 排序键（对齐 :2025-2032）：(commit 存在, staging, mtime_ns) 降序
		ki := recoverSortKey(candidates[i])
		kj := recoverSortKey(candidates[j])
		for x := range ki {
			if ki[x] != kj[x] {
				return ki[x] > kj[x]
			}
		}
		return false
	})
	selected := candidates[0]
	if _, err := os.Stat(indexDir); err == nil {
		os.RemoveAll(indexDir)
	}
	return os.Rename(selected, indexDir) == nil
}

// recoverSortKey 排序键（commit is_file / staging / mtime_ns）。
func recoverSortKey(path string) []int {
	key := make([]int, 3)
	key[0] = boolToInt(fileExistsBool(filepath.Join(path, ToolkitCommitFilename)))
	key[1] = boolToInt(strings.Contains(filepath.Base(path), ".staging-"))
	if info, err := os.Stat(path); err == nil {
		key[2] = int(info.ModTime().UnixNano())
	}
	return key
}

// fileExistsBool 存在布尔。
func fileExistsBool(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ──────────────────────────── 包级助手（对齐模块级函数） ────────────────────────────

// writeRecordsJSONL 记录 JSONL（对齐 _write_records_jsonl：contentExtendParam
// 七键包装）。
func writeRecordsJSONL(records []SkillRecord, path string) error {
	lines := []string{}
	for _, record := range records {
		workerID := record.ResolvedWorkerID()
		contentHash := record.ContentHash
		if contentHash == "" {
			contentHash = skillRecordHash(record)
		}
		contentExtend := map[string]any{}
		for k, v := range record.Metadata {
			contentExtend[k] = v
		}
		contentExtend["skillId"] = workerID
		contentExtend["skillName"] = pyOrStr(record.Name, workerID)
		contentExtend["skillDesc"] = record.Description
		contentExtend["skillPath"] = record.SkillMDPath
		contentExtend["skillContent"] = record.Content
		contentExtend["contentHash"] = contentHash
		line, err := json.Marshal(map[string]any{"contentExtendParam": contentExtend})
		if err != nil {
			return err
		}
		lines = append(lines, string(line))
	}
	content := strings.Join(lines, "\n")
	if len(lines) > 0 {
		content += "\n"
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// runIndexBuilder 构建器调度（对齐 _run_index_builder：add/delete/build 三路
// item_jsonl 驱动）。
func runIndexBuilder(operation, itemJSONLPath, outputDir, baseIndexDir string, config *buildworkflows.BuildConfig) error {
	switch operation {
	case "add":
		_, err := buildworkflows.IndexBuilderAdd(nil, baseIndexDir, outputDir, "skill", config, nil, itemJSONLPath)
		return err
	case "delete":
		_, err := buildworkflows.IndexBuilderDelete(nil, baseIndexDir, outputDir, "skill", config, nil, itemJSONLPath)
		return err
	default:
		_, err := buildworkflows.IndexBuilderBuild([]string{}, outputDir, "skill", config, nil, itemJSONLPath)
		return err
	}
}

// toRetrievalBuildConfig 配置转换（对齐 _to_retrieval_build_config：全字段
// 映射 + allow_fallback_tree=not strict_failure）。
func toRetrievalBuildConfig(config *SkillIndexBuildConfig, llm *LLMConfig) *buildworkflows.BuildConfig {
	bc := buildworkflows.NewBuildConfig()
	bc.LLMClient = llm.Client
	bc.LLMModel = llm.Model
	bc.LLMAPIKey = llm.APIKey
	bc.LLMBaseURL = llm.BaseURL
	bc.LLMSeed = llm.Seed
	bc.TreeMaxDepth = config.MaxDepth
	bc.TreeBranchingFactor = config.BranchingFactor
	bc.TreeRootCategories = config.RootCategories
	bc.TreeMaxWorkers = config.MaxWorkers
	bc.TreeCaching = config.Caching
	bc.TreeNumRetries = config.MaxRetries
	bc.TreeTimeoutSeconds = config.RequestTimeoutSeconds
	bc.TreeClassifyBatchCap = config.ClassificationBatchLimit
	bc.TreeContextWindow = config.ContextWindow
	bc.TreeMaxOutputTokens = config.MaxOutputTokens
	bc.TreePostprocessEnabled = config.PostprocessEnabled
	bc.TreePostprocessMaxPasses = config.PostprocessMaxPasses
	bc.TreePostprocessMinSkills = config.PostprocessMinSkills
	bc.TreeEquivGroupingEnabled = config.EquivalenceEnabled
	bc.TreeEquivMaxGroupsPerParent = config.EquivalenceMaxGroupsPerParent
	bc.TreeEquivAllowSingletonGroups = config.EquivalenceAllowSingletonGroups
	bc.TreeEquivMinLexicalSimilarity = config.EquivalenceMinLexicalSimilarity
	bc.TreeDeterministicPrompts = config.DeterministicPrompts
	bc.TreeDiscoverySeed = config.DiscoverySeed
	bc.TreePromptFingerprintVersion = config.PromptFingerprintVersion
	bc.TreeCacheObservability = config.CacheObservability
	bc.TreeSkillProfilesEnabled = config.SkillProfilesEnabled
	bc.TreeSkillProfileSelectRulesEnabled = config.SkillProfileSelectRulesEnabled
	bc.TreeSkillProfileBatchSize = config.SkillProfileBatchSize
	bc.TreeSkillProfileDescriptionLimit = config.SkillProfileDescriptionLimit
	bc.TreeSkillProfileRuleLimit = config.SkillProfileRuleLimit
	bc.IncrementalMaxChangeRatio = config.IncrementalMaxChangeRatio
	bc.IncrementalMinAddConfidence = config.IncrementalMinAddConfidence
	bc.IncrementalMinAddConfidenceMargin = config.IncrementalMinAddConfidenceMargin
	bc.IncrementalBranchImbalanceRatio = config.IncrementalBranchImbalanceRatio
	bc.GenerateTreeHTML = config.GenerateTreeHTML
	bc.AllowFallbackTree = !config.StrictFailure
	return bc
}

// progressiveConfig 检索配置转换（对齐 _progressive_config：钳制映射）。
func progressiveConfig(config *AgenticRetrievalConfig) *searchruntime.ProgressiveRetrieverConfig {
	cfg := searchruntime.NewProgressiveRetrieverConfig()
	cfg.TopK = clampMinInt(config.TopK, 1)
	cfg.MaxTokens = clampMinInt(config.MaxTokens, 1)
	timeout := config.RequestTimeoutSeconds
	cfg.RequestTimeoutSeconds = &timeout
	cfg.CompactBoundaryCodesEnabled = config.CompactCodesEnabled
	cfg.FlattenFullTreeInPrompt = config.FlattenTree
	cfg.MaxExposureDepthPerCall = clampMinInt(config.MaxExposureDepth, 0)
	cfg.ExposureThreshold = clampMinInt(config.ExposureThreshold, 0)
	return cfg
}

// clampMinInt 下限钳制。
func clampMinInt(v, floor int) int {
	if v < floor {
		return floor
	}
	return v
}

// filterTree 可见树过滤（对齐 _filter_tree：五键可见判定 + 空枝剪除）。
func filterTree(root *common.RetrieverNode, catalogByPayload map[string]searchartifacts.CatalogRecord, visibleSkillNames map[string]bool) *common.RetrieverNode {
	if visibleSkillNames == nil {
		return root
	}
	itemVisible := func(item common.RetrieverItem) bool {
		values := []string{
			strings.TrimSpace(item.ItemID), strings.TrimSpace(item.Label), strings.TrimSpace(item.Payload),
		}
		if record, ok := catalogByPayload[item.Payload]; ok {
			values = append(values,
				strings.TrimSpace(record.WorkerID), strings.TrimSpace(record.Name),
				strings.TrimSpace(record.ChoiceID), strings.TrimSpace(record.Payload))
		}
		for _, value := range values {
			if value != "" && visibleSkillNames[value] {
				return true
			}
		}
		return false
	}
	var visit func(node *common.RetrieverNode) *common.RetrieverNode
	visit = func(node *common.RetrieverNode) *common.RetrieverNode {
		items := []common.RetrieverItem{}
		for _, item := range node.Items {
			if itemVisible(item) {
				items = append(items, item)
			}
		}
		var children []common.RetrieverNode
		for i := range node.Children {
			if child := visit(&node.Children[i]); child != nil {
				children = append(children, *child)
			}
		}
		if node.NodeID == "ROOT" || len(items) > 0 || len(children) > 0 {
			return &common.RetrieverNode{
				NodeID: node.NodeID, Label: node.Label, Description: node.Description,
				Children: children, Items: items,
			}
		}
		return nil
	}
	if filtered := visit(root); filtered != nil {
		return filtered
	}
	return &common.RetrieverNode{NodeID: "ROOT", Label: "ROOT"}
}

// loadCapabilityCategoryPaths 分类路径装载（对齐 _load_capability_category_paths：
// 去重请求/重复记录报错/缺失报错/空路径报错）。
func loadCapabilityCategoryPaths(indexDir string, workerIDs []string) ([]map[string]any, error) {
	requested := []string{}
	requestedSet := map[string]bool{}
	for _, rawWorkerID := range workerIDs {
		workerID := strings.TrimSpace(rawWorkerID)
		if workerID == "" || requestedSet[workerID] {
			continue
		}
		requested = append(requested, workerID)
		requestedSet[workerID] = true
	}
	if len(requested) == 0 {
		return []map[string]any{}, nil
	}
	recordsByWorkerID := map[string]searchartifacts.CatalogRecord{}
	duplicateWorkerIDs := map[string]bool{}
	loaded, err := searchartifacts.LoadRetrieverIndex(indexDir)
	if err != nil {
		return nil, err
	}
	for _, record := range loaded.CatalogRecords {
		workerID := strings.TrimSpace(record.WorkerID)
		if !requestedSet[workerID] {
			continue
		}
		if _, exists := recordsByWorkerID[workerID]; exists {
			duplicateWorkerIDs[workerID] = true
		}
		recordsByWorkerID[workerID] = record
	}
	if len(duplicateWorkerIDs) > 0 {
		ids := sortedKeysBool(duplicateWorkerIDs)
		if len(ids) > 5 {
			ids = ids[:5]
		}
		return nil, fmt.Errorf("built index contains duplicate catalog records for capability IDs: %s",
			strings.Join(ids, ", "))
	}
	var missing []string
	for _, workerID := range requested {
		if _, ok := recordsByWorkerID[workerID]; !ok {
			missing = append(missing, workerID)
		}
	}
	if len(missing) > 0 {
		if len(missing) > 5 {
			missing = missing[:5]
		}
		return nil, fmt.Errorf("built index is missing category paths for updated capability IDs: %s",
			strings.Join(missing, ", "))
	}
	paths := []map[string]any{}
	for _, workerID := range requested {
		var categoryPath []string
		for _, rawPart := range recordsByWorkerID[workerID].BranchPath {
			part := strings.TrimSpace(rawPart)
			if part != "" {
				categoryPath = append(categoryPath, part)
			}
		}
		if len(categoryPath) == 0 {
			return nil, fmt.Errorf("built index contains an empty category path for updated capability ID: %s", workerID)
		}
		paths = append(paths, map[string]any{"capability_id": workerID, "category_path": categoryPath})
	}
	return paths, nil
}

// validateIndexWorkerIDs worker 校验（对齐 _validate_index_worker_ids：逐行
// 解析/重复缺失报错/集合比对）。
func validateIndexWorkerIDs(indexDir string, expectedWorkerIDs map[string]bool) error {
	actual := map[string]bool{}
	data, err := os.ReadFile(filepath.Join(indexDir, build.CatalogFilename))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(line), &payload); err != nil || payload == nil {
			return fmt.Errorf("built index contains an invalid catalog record")
		}
		workerID := strings.TrimSpace(pyStrAny(pyFirstNonNilToolkit(payload["worker_id"], payload["skill_id"])))
		if workerID == "" || actual[workerID] {
			return fmt.Errorf("built index contains a missing or duplicate capability ID")
		}
		actual[workerID] = true
	}
	if len(actual) != len(expectedWorkerIDs) {
		return catalogMismatchError(actual, expectedWorkerIDs)
	}
	for id := range expectedWorkerIDs {
		if !actual[id] {
			return catalogMismatchError(actual, expectedWorkerIDs)
		}
	}
	return nil
}

// catalogMismatchError 差异文案（对齐 missing/unexpected 拼接）。
func catalogMismatchError(actual, expected map[string]bool) error {
	var missing, unexpected []string
	for id := range expected {
		if !actual[id] {
			missing = append(missing, id)
		}
	}
	for id := range actual {
		if !expected[id] {
			unexpected = append(unexpected, id)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	detail := []string{}
	if len(missing) > 0 {
		if len(missing) > 5 {
			missing = missing[:5]
		}
		detail = append(detail, fmt.Sprintf("missing: %s", strings.Join(missing, ", ")))
	}
	if len(unexpected) > 0 {
		if len(unexpected) > 5 {
			unexpected = unexpected[:5]
		}
		detail = append(detail, fmt.Sprintf("unexpected: %s", strings.Join(unexpected, ", ")))
	}
	suffix := ""
	if len(detail) > 0 {
		suffix = fmt.Sprintf(" (%s)", strings.Join(detail, "; "))
	}
	return fmt.Errorf("built index catalog does not match the requested Skill snapshot%s", suffix)
}

// pyFirstNonNilToolkit 首非 nil。
func pyFirstNonNilToolkit(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

// sortedKeysBool 键排序。
func sortedKeysBool(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// treePayload 树载荷（对齐 _tree_payload：父子映射 + cid 排序）。
func treePayload(nodes []map[string]any) []map[string]any {
	byParent := map[string][]map[string]any{}
	byCid := map[string]map[string]any{}
	for _, node := range nodes {
		cid := strings.TrimSpace(pyStrAny(node["cid"]))
		if cid == "" {
			continue
		}
		label := cid
		if idx := strings.LastIndex(cid, "."); idx >= 0 {
			label = cid[idx+1:]
		}
		parent := ""
		if idx := strings.LastIndex(cid, "."); idx >= 0 {
			parent = cid[:idx]
		}
		item := map[string]any{
			"id":          cid,
			"label":       label,
			"type":        pyStrAny(node["type"]),
			"description": pyStrAny(node["description"]),
			"worker_id":   pyStrAny(node["worker_id"]),
			"children":    []map[string]any{},
		}
		byCid[cid] = item
		byParent[parent] = append(byParent[parent], item)
	}
	for cid, item := range byCid {
		children := byParent[cid]
		sort.SliceStable(children, func(i, j int) bool {
			return pyStrAny(children[i]["id"]) < pyStrAny(children[j]["id"])
		})
		item["children"] = children
	}
	roots := byParent[""]
	sort.SliceStable(roots, func(i, j int) bool {
		return pyStrAny(roots[i]["id"]) < pyStrAny(roots[j]["id"])
	})
	return roots
}

// renderTreeOutline 大纲渲染（对齐 _render_tree_outline：层级缩进 + 截断）。
func renderTreeOutline(nodes []map[string]any, maxNodes int) string {
	byParent := map[string][]map[string]any{}
	for _, node := range nodes {
		cid := strings.TrimSpace(pyStrAny(node["cid"]))
		if cid == "" {
			continue
		}
		parent := ""
		if idx := strings.LastIndex(cid, "."); idx >= 0 {
			parent = cid[:idx]
		}
		byParent[parent] = append(byParent[parent], node)
	}
	var lines []string
	count := 0
	var visit func(parent string, depth int)
	visit = func(parent string, depth int) {
		children := byParent[parent]
		sort.SliceStable(children, func(i, j int) bool {
			return pyStrAny(children[i]["cid"]) < pyStrAny(children[j]["cid"])
		})
		for _, node := range children {
			if count >= maxNodes {
				return
			}
			count++
			cid := pyStrAny(node["cid"])
			label := cid
			if idx := strings.LastIndex(cid, "."); idx >= 0 {
				label = cid[idx+1:]
			}
			nodeType := pyStrAny(node["type"])
			marker := "- "
			if depth > 0 {
				marker = strings.Repeat("  ", depth) + "- "
			}
			worker := pyStrAny(node["worker_id"])
			suffix := ""
			if worker != "" {
				suffix = fmt.Sprintf(" -> `%s`", worker)
			}
			line := fmt.Sprintf("%s`%s` %s [%s]%s", marker, cid, label, nodeType, suffix)
			lines = append(lines, strings.TrimRight(line, " "))
			visit(cid, depth+1)
		}
	}
	visit("", 0)
	if count >= maxNodes {
		lines = append(lines, fmt.Sprintf("- ... truncated at %d nodes", maxNodes))
	}
	return strings.Join(lines, "\n")
}

// buildioLoadTreePreset io 转发。
func buildioLoadTreePreset(path string) (map[string]any, error) {
	return buildTreePresetLoader(path)
}

// buildTreePresetLoader 树预设装载转发（buildio.LoadTreePreset）。
func buildTreePresetLoader(path string) (map[string]any, error) {
	return buildio.LoadTreePreset(path)
}

// ──────────────────────────── 导出函数（检索面渲染，批三回填） ────────────────────────────

// RenderExploreFragment 探索片段渲染（对齐 _render_explore_fragment：候选
// resolutions 映射 + 子树渲染）。
func (t *AgenticSkillRetrievalToolkit) RenderExploreFragment(lines *[]string, node *common.RetrieverNode, fragment *searchruntime.ExposedFragment, candidates *[]map[string]any) {
	*lines = append(*lines, fmt.Sprintf("## Input Node: `%s`", node.NodeID), "")
	resolutions := map[string]*searchruntime.SelectableResolution{}
	for _, resolution := range fragment.CodeToResolution {
		if resolution.Item != nil {
			resolutions[resolution.CanonicalID] = resolution
		}
	}
	children := fragment.Root.Children
	if len(children) == 0 {
		*lines = append(*lines, "No exposed branches or visible skills.")
		return
	}
	t.renderExposedChildren(lines, children, resolutions, 3, candidates)
}

// renderExposedChildren 子树渲染（对齐 _render_exposed_children：终态条目
// 编号列表 + 分支标题递归）。
func (t *AgenticSkillRetrievalToolkit) renderExposedChildren(lines *[]string, children []renderpkg.ExposedNode, resolutions map[string]*searchruntime.SelectableResolution, level int, candidates *[]map[string]any) {
	var terminalChildren, branchChildren []renderpkg.ExposedNode
	for _, child := range children {
		if terminalResolution(child, resolutions) != nil {
			terminalChildren = append(terminalChildren, child)
		} else {
			branchChildren = append(branchChildren, child)
		}
	}
	if len(terminalChildren) > 0 {
		for index, child := range terminalChildren {
			resolution := terminalResolution(child, resolutions)
			entry := t.skillEntryFromExposed(child, resolution)
			entryMap := map[string]any{
				"label":         entry.Label,
				"description":   entry.Description,
				"skill_md_path": entry.SkillMDPath,
			}
			*candidates = append(*candidates, entryMap)
			*lines = append(*lines, fmt.Sprintf("%d. `%s`", index+1, entry.Label))
			if entry.Description != "" {
				*lines = append(*lines, fmt.Sprintf("   - Description: %s", entry.Description))
			}
			if entry.SkillMDPath != "" {
				*lines = append(*lines, fmt.Sprintf("   - SKILL.md: `%s`", entry.SkillMDPath))
			}
		}
		if len(branchChildren) > 0 {
			*lines = append(*lines, "")
		}
	}
	for _, child := range branchChildren {
		nodeID := child.SelectableCanonicalID
		if nodeID == "" {
			nodeID = child.CanonicalID
		}
		nodeID = strings.TrimSpace(nodeID)
		title := compactTextForToolkit(pyStrAny2(child.Label), 80)
		if title == "" {
			title = nodeID
		}
		header := fmt.Sprintf("%s `%s` %s", strings.Repeat("#", maxInt(3, level)), nodeID, title)
		*lines = append(*lines, strings.TrimRight(header, " "))
		description := compactTextForToolkit(child.Description, 180)
		if description != "" {
			*lines = append(*lines, "", description)
		}
		if len(child.Children) > 0 {
			*lines = append(*lines, "")
			t.renderExposedChildren(lines, child.Children, resolutions, level+1, candidates)
			*lines = append(*lines, "")
		}
	}
}

// terminalResolution 终态解析（对齐 _terminal_resolution：selectable/canonical
// 双键 + payload 回退）。
func terminalResolution(child renderpkg.ExposedNode, resolutions map[string]*searchruntime.SelectableResolution) *searchruntime.SelectableResolution {
	selectable := strings.TrimSpace(child.SelectableCanonicalID)
	if selectable == "" {
		selectable = strings.TrimSpace(child.CanonicalID)
	}
	if resolution, ok := resolutions[selectable]; ok {
		return resolution
	}
	for _, candidate := range resolutions {
		if candidate.Item != nil && strings.TrimSpace(candidate.Item.Payload) == selectable {
			return candidate
		}
	}
	return nil
}

// skillEntryFromExposed 条目提取（对齐 _skill_entry_from_exposed：catalog
// 元数据四源回退）。
func (t *AgenticSkillRetrievalToolkit) skillEntryFromExposed(child renderpkg.ExposedNode, resolution *searchruntime.SelectableResolution) SkillEntry {
	var item *common.RetrieverItem
	if resolution != nil {
		item = resolution.Item
	}
	payload := ""
	if item != nil {
		payload = item.Payload
	}
	if payload == "" {
		payload = child.CanonicalID
	}
	payload = strings.TrimSpace(payload)
	record := t.catalogByPayload[payload]
	metadata := map[string]any{}
	if record.Metadata != nil {
		for k, v := range record.Metadata {
			metadata[k] = v
		}
	}
	label := ""
	if record.Name != "" {
		label = record.Name
	}
	if label == "" && item != nil {
		label = item.Label
	}
	if label == "" && child.Label != "" {
		label = child.Label
	}
	if label == "" {
		label = payload
	}
	label = strings.TrimSpace(label)
	description := record.Description
	if description == "" && item != nil {
		description = item.Description
	}
	if description == "" && child.Description != "" {
		description = child.Description
	}
	description = strings.TrimSpace(description)
	skillMDPath := strings.TrimSpace(pyStrAny(metadata["skill_path"]))
	return SkillEntry{
		Label:       label,
		Description: firstDescriptionLine(description),
		SkillMDPath: skillMDPath,
	}
}

// pyStrAny2 any 字符串（test 段已有 pyStrAny 同名避免冲突的别名）。
func pyStrAny2(v any) string { return pyStrAny(v) }

// firstDescriptionLine 首行（对齐 _first_description_line：跳过选择规则行）。
func firstDescriptionLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		stripped := strings.TrimSpace(line)
		if stripped != "" && !strings.HasPrefix(stripped, "Select when:") && !strings.HasPrefix(stripped, "Don't select when:") {
			return stripped
		}
	}
	return ""
}

// maxInt 大值。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// boolToInt 布尔 0/1。
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
