package symphony

// service_web.go 构建日志/进度/缓存键/web 载荷段（一比一对齐 service.py
// 1453-2426 模块级函数与类——Python 单文件段落归属，偏差 新-c）。

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// ──────────────────────────── 常量 ────────────────────────────

// GraphStatusCacheTTLSeconds 状态缓存 TTL（对齐 service.py:1885）。
const GraphStatusCacheTTLSeconds = 60.0

// buildLogReadChunkBytes tail 读取块（对齐 service.py:1887）。
const buildLogReadChunkBytes = 64 * 1024

// buildLogFilename 构建日志文件名。
const buildLogFilename = "build_log.jsonl"

// graphManifestFilename manifest 文件名（token usage 源）。
const graphManifestFilename = "graph_manifest.json"

// 缓存扫描资源上限（对齐 service.py:1600-1605）。
const (
	maxCacheScanDirectories    = 50000
	maxCacheDirectoryEntries   = 20000
	maxCacheEntrypoints        = 10000
	maxCacheAssetFilesPerSkill = 10000
	maxCacheAssetFiles         = 100000
)

// buildStageLabels 构建阶段标签（对齐 service.py:1453，逐条拷贝）。
var buildStageLabels = map[string]string{
	"update.start":                      "开始构建技能总谱",
	"model.probe.start":                 "测试主模型连接",
	"model.probe.done":                  "主模型连接测试通过",
	"update.cancel_requested":           "正在取消技能总谱构建",
	"update.cancelled":                  "技能总谱构建已取消",
	"scan.start":                        "扫描技能目录",
	"scan.done":                         "技能目录扫描完成",
	"diff.done":                         "计算技能变更",
	"fingerprint.reuse":                 "复用技能指纹",
	"fingerprint.parse.start":           "解析技能指纹",
	"fingerprint.extract.start":         "提取技能指纹",
	"fingerprint.normalize.start":       "规范化技能指纹",
	"fingerprint.done":                  "技能指纹处理完成",
	"artifact.fingerprints.write.start": "写入技能指纹文件",
	"artifact.fingerprints.write.done":  "技能指纹文件写入完成",
	"graph.build.start":                 "构建技能关系图",
	"graph.registry.start":              "注册技能节点",
	"graph.registry.done":               "技能节点注册完成",
	"graph.candidates.start":            "生成候选关系",
	"graph.candidates.done":             "候选关系生成完成",
	"graph.resolve.start":               "解析候选关系",
	"graph.resolve.progress":            "解析候选关系",
	"graph.resolve.done":                "候选关系解析完成",
	"graph.materialize.start":           "生成总谱结构",
	"graph.materialize.done":            "总谱结构生成完成",
	"graph.lookup.start":                "构建总谱检索结构",
	"graph.lookup.done":                 "总谱检索结构构建完成",
	"graph.build.done":                  "技能关系图构建完成",
	"artifact.graph.write.start":        "写入总谱文件",
	"artifact.graph.write.done":         "总谱文件写入完成",
	"state.write.start":                 "写入总谱状态",
	"state.write.done":                  "总谱状态写入完成",
	"update.failed":                     "总谱构建失败",
	"update.done":                       "总谱构建完成",
}

// buildStageProgress 构建阶段进度（对齐 service.py:1500，逐条拷贝）。
var buildStageProgress = map[string]int{
	"update.start":                      3,
	"model.probe.start":                 5,
	"model.probe.done":                  7,
	"update.cancel_requested":           100,
	"update.cancelled":                  100,
	"scan.start":                        8,
	"scan.done":                         14,
	"diff.done":                         20,
	"artifact.fingerprints.write.start": 52,
	"artifact.fingerprints.write.done":  55,
	"graph.build.start":                 58,
	"graph.registry.start":              63,
	"graph.registry.done":               65,
	"graph.candidates.start":            66,
	"graph.candidates.done":             70,
	"graph.resolve.start":               72,
	"graph.resolve.done":                84,
	"graph.materialize.start":           86,
	"graph.materialize.done":            88,
	"graph.lookup.start":                90,
	"graph.lookup.done":                 92,
	"graph.build.done":                  94,
	"artifact.graph.write.start":        95,
	"artifact.graph.write.done":         96,
	"state.write.start":                 98,
	"state.write.done":                  99,
	"update.failed":                     100,
	"update.done":                       100,
}

// 敏感词集（对齐 service.py:1590-1636）。
var (
	excludedCacheDirectoryNames = stringSet(".cache", ".git", ".hg", ".mypy_cache", ".pytest_cache", ".ruff_cache", ".svn", ".tox", ".venv", ".ssh", "__pycache__", "cache", "caches", "credential", "credentials", "key", "keys", "node_modules", "private_keys", "secret", "secrets")
	sensitiveDirectoryTokens    = stringSet("credential", "credentials", "key", "keys", "password", "passwords", "private", "secret", "secrets", "token", "tokens")
	sensitiveFileTokens         = stringSet("credential", "credentials", "key", "keys", "password", "private", "secret", "secrets", "token", "tokens")
	keyMaterialSuffixes         = stringSet(".der", ".jks", ".key", ".keystore", ".p12", ".pem", ".pfx", ".pkcs12", ".ppk", ".pub")
	sensitiveExactFilenames     = stringSet(".netrc", ".npmrc", ".pypirc", "authorized_keys", "id_dsa", "id_ecdsa", "id_ed25519", "id_rsa")
)

// ──────────────────────────── 结构体 ────────────────────────────

// FileStamp 文件身份（对齐 service.py:1577 _FileStamp）。
type FileStamp struct {
	MtimeNs int64
	CtimeNs int64
	Size    int64
	Inode   uint64
	Device  uint64
}

// GraphStatusCacheKey 状态缓存键（对齐 service.py:1889）。
type GraphStatusCacheKey struct {
	SkillsRoot      string
	GraphDir        string
	MaxDepth        *int
	ConfigDigest    string
	SkillsDigest    string
	GraphDirStamp   *FileStamp
	PointerStamp    *FileStamp
	ArtifactStamps  []*FileStamp
	BuildRunsDigest string
}

// Equal 键等价（dataclass frozen == 承载）。
func (k *GraphStatusCacheKey) Equal(other *GraphStatusCacheKey) bool {
	if k == nil || other == nil {
		return k == other
	}
	if k.SkillsRoot != other.SkillsRoot || k.GraphDir != other.GraphDir ||
		k.ConfigDigest != other.ConfigDigest || k.SkillsDigest != other.SkillsDigest ||
		k.BuildRunsDigest != other.BuildRunsDigest {
		return false
	}
	if (k.MaxDepth == nil) != (other.MaxDepth == nil) {
		return false
	}
	if k.MaxDepth != nil && *k.MaxDepth != *other.MaxDepth {
		return false
	}
	return stampsEqual(k.GraphDirStamp, other.GraphDirStamp) &&
		stampsEqual(k.PointerStamp, other.PointerStamp) &&
		stampsEqualSlice(k.ArtifactStamps, other.ArtifactStamps)
}

// metadataBudget 元数据扫描预算（对齐 service.py:1686）。
type metadataBudget struct {
	directories int
	entrypoints int
	files       int
}

// metadataScanLimitExceeded 预算超限哨兵（对齐 service.py:1695）。
var errMetadataScanLimitExceeded = fmt.Errorf("metadata scan limit exceeded")

// ──────────────────────────── 导出函数 ────────────────────────────

// PathStamp 文件身份（对齐 service.py:1589 _path_stamp；不可得回 nil）。
func PathStamp(path string) *FileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	// Python st_ctime_ns/st_ino/st_dev 为 POSIX stat 字段——Go 跨平台无 portable
	// 承载（缓存键只需本机自洽），以 mtime/size 等价字段承载（语言层偏差登记）
	return &FileStamp{
		MtimeNs: info.ModTime().UnixNano(),
		Size:    info.Size(),
	}
}

// SkillsMetadataDigest 技能资产元数据哈希（对齐 service.py:1805；
// 不读文件内容，entrypoint 按 max_depth，资产递归全集）。
func SkillsMetadataDigest(root string, maxDepth *int) string {
	digest := sha256.New()
	digest.Write([]byte("skills-metadata-v1\x00"))
	rootInfo, err := os.Lstat(root)
	if err != nil {
		digest.Write([]byte("missing"))
		return hex.EncodeToString(digest.Sum(nil))
	}
	if cacheIsLinkStat(rootInfo) || !rootInfo.IsDir() {
		digest.Write([]byte("missing"))
		return hex.EncodeToString(digest.Sum(nil))
	}
	budget := &metadataBudget{}
	skillRoots, rootsErr := discoverSkillRoots(root, maxDepth, budget)
	if rootsErr != nil {
		// Python 上抛由调用方吞——digest 段按原文捕获 OSError 后……原文直接不捕获
		// （_graph_status_cache_key 无 try）；照原文上抛态以 missing 承载
		digest.Write([]byte("missing"))
		return hex.EncodeToString(digest.Sum(nil))
	}
	for _, skillRoot := range skillRoots {
		digest.Write([]byte(skillRoot))
		digest.Write([]byte{0})
		files, _ := collectSkillAssetFiles(skillRoot, budget)
		limited := false
		for _, item := range files {
			digest.Write([]byte(item.relativePath))
			digest.Write([]byte{0})
			writeStampFields(digest, item.info)
			digest.Write([]byte{0})
		}
		if limited {
			digest.Write([]byte("limited"))
		}
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// BuildRunsDigest 构建运行目录与断点哈希（对齐 service.py:1857）。
func BuildRunsDigest(graphDir string) string {
	digest := sha256.New()
	runsRoot := BuildRunsDir(graphDir)
	entries, err := os.ReadDir(runsRoot)
	if err != nil {
		digest.Write([]byte("missing"))
		return hex.EncodeToString(digest.Sum(nil))
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		runDir := filepath.Join(runsRoot, name)
		digest.Write([]byte(name))
		digest.Write([]byte{0})
		digest.Write([]byte(fmt.Sprintf("%v", PathStamp(runDir))))
		digest.Write([]byte{0})
		digest.Write([]byte(fmt.Sprintf("%v", PathStamp(filepath.Join(runDir, "checkpoint.json")))))
		digest.Write([]byte{0})
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// GraphStatusCacheKeyOf 构建状态缓存键（对齐 service.py:1901）。
func GraphStatusCacheKeyOf(config *swarmcommon.SymphonyConfig, skillsRoot, graphDir string) *GraphStatusCacheKey {
	maxDepth := config.Fingerprint.Scan.MaxDepth
	artifactDir := ""
	if GraphExists(graphDir) {
		artifactDir = ResolveGraphArtifactDir(graphDir)
	}
	artifactStamps := []*FileStamp{}
	if artifactDir != "" {
		artifactStamps = []*FileStamp{
			PathStamp(filepath.Join(artifactDir, "graph.json")),
			PathStamp(filepath.Join(artifactDir, GraphStateFilename)),
			PathStamp(filepath.Join(artifactDir, fingerprint.FingerprintArtifactFilename)),
		}
	}
	return &GraphStatusCacheKey{
		SkillsRoot:      skillsRoot,
		GraphDir:        graphDir,
		MaxDepth:        maxDepth,
		ConfigDigest:    StableIdentitySha256(configRepr(config)),
		SkillsDigest:    SkillsMetadataDigest(skillsRoot, maxDepth),
		GraphDirStamp:   PathStamp(graphDir),
		PointerStamp:    PathStamp(filepath.Join(graphDir, CurrentPointerFilename)),
		ArtifactStamps:  artifactStamps,
		BuildRunsDigest: BuildRunsDigest(graphDir),
	}
}

// TailLines 读取文件尾至多 limit 行（对齐 service.py:1941）。
func TailLines(path string, limit int) ([]string, error) {
	handle, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = handle.Close() }()
	position, seekErr := handle.Seek(0, 2)
	if seekErr != nil {
		return nil, seekErr
	}
	chunks := [][]byte{}
	newlineCount := 0
	for position > 0 && newlineCount <= limit {
		readSize := int64(buildLogReadChunkBytes)
		if position < readSize {
			readSize = position
		}
		position -= readSize
		if _, err := handle.Seek(position, 0); err != nil {
			return nil, err
		}
		chunk := make([]byte, readSize)
		if _, err := handle.Read(chunk); err != nil {
			return nil, err
		}
		chunks = append(chunks, chunk)
		newlineCount += strings.Count(string(chunk), "\n")
	}
	// 反转拼回
	var data []byte
	for i := len(chunks) - 1; i >= 0; i-- {
		data = append(data, chunks[i]...)
	}
	if position > 0 {
		firstNewline := indexByte(data, '\n')
		if firstNewline >= 0 {
			data = data[firstNewline+1:]
		}
	}
	return strings.Split(string(data), "\n"), nil
}

// ComposeGraphStatusPayload 缓存图事实 + 实时构建进度合并（对齐 service.py:1965）。
func ComposeGraphStatusPayload(graphPayload map[string]any, graphDir string) map[string]any {
	payload := map[string]any{}
	for key, value := range graphPayload {
		payload[key] = value
	}
	for key, value := range BuildLogPayload(graphDir, 80) {
		payload[key] = value
	}
	PreferBuildFailureDetail(payload)
	return payload
}

// BuildLogPayload 构建日志载荷（对齐 service.py:1976）。
func BuildLogPayload(graphDir string, limit int) map[string]any {
	entries := ReadBuildLog(graphDir, limit)
	tokenUsage := BuildTokenUsagePayload(graphDir, entries)
	buildProgress := BuildProgress(entries)
	if len(tokenUsage) > 0 {
		buildProgress["llm_token_usage"] = tokenUsage
	}
	payload := map[string]any{
		"build_log":       entries,
		"build_progress":  buildProgress,
		"llm_token_usage": tokenUsage,
	}
	buildError := strings.TrimSpace(pyStrOf(buildProgress["detail"]))
	if buildProgress["status"] == "error" && buildError != "" {
		payload["build_error"] = buildError
	}
	return payload
}

// ReadBuildLog 读 JSONL 尾部（对齐 service.py:1994）。
func ReadBuildLog(graphDir string, limit int) []map[string]any {
	logPath := filepath.Join(graphDir, buildLogFilename)
	if _, err := os.Stat(logPath); err != nil {
		return []map[string]any{}
	}
	lineLimit := limit
	if lineLimit < 1 {
		lineLimit = 1
	}
	lines, err := TailLines(logPath, lineLimit)
	if err != nil {
		return []map[string]any{}
	}
	if len(lines) > lineLimit {
		lines = lines[len(lines)-lineLimit:]
	}
	entries := []map[string]any{}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var payload map[string]any
		if jsonUnmarshalInto([]byte(line), &payload) != nil {
			continue
		}
		if payload["stage"] == nil || pyStrOf(payload["stage"]) == "" {
			continue
		}
		entries = append(entries, NormalizeBuildLogEntry(payload))
	}
	return entries
}

// RepairInterruptedBuildLog 收编孤儿 running 日志（对齐 service.py:2014）。
func RepairInterruptedBuildLog(graphDir string) bool {
	if BuildProgress(ReadBuildLog(graphDir, 80))["status"] != "running" {
		return false
	}
	logger := NewBuildProcessLogger(filepath.Join(graphDir, buildLogFilename), nil)
	logger.Record("update.cancelled", map[string]any{"reason": "process_interrupted"})
	return true
}

// NormalizeBuildLogEntry 归一日志条目（对齐 service.py:2028）。
func NormalizeBuildLogEntry(payload map[string]any) map[string]any {
	stage := pyStrOf(payload["stage"])
	entry := map[string]any{}
	for key, value := range payload {
		entry[key] = value
	}
	entry["stage"] = stage
	if label, exists := buildStageLabels[stage]; exists {
		entry["label"] = label
	} else {
		entry["label"] = stage
	}
	ClampBuildLogCount(entry)
	return entry
}

// ClampBuildLogCount 进度计数钳制（对齐 service.py:2037）。
func ClampBuildLogCount(entry map[string]any) {
	currentRaw, hasCurrent := entry["current"]
	totalRaw, hasTotal := entry["total"]
	if !hasCurrent || !hasTotal {
		return
	}
	total, totalOK := parseIntValue(totalRaw)
	current, currentOK := parseIntValue(currentRaw)
	if !totalOK || !currentOK {
		return
	}
	if total <= 0 {
		return
	}
	entry["total"] = total
	entry["current"] = maxInt0(current)
	if current > total {
		entry["current"] = total
	}
}

// BuildProgress 进度形态（对齐 service.py:2051）。
func BuildProgress(entries []map[string]any) map[string]any {
	if len(entries) == 0 {
		return map[string]any{"stage": "idle", "label": "暂无构建日志", "percent": 0, "status": "idle"}
	}
	latest := LatestEffectiveBuildLogEntry(entries)
	stage := pyStrOf(latest["stage"])
	status := "running"
	switch stage {
	case "update.done":
		if latest["success"] == false {
			status = "error"
		} else {
			status = "success"
		}
	case "update.failed":
		status = "error"
	case "update.cancelled":
		status = "cancelled"
	}
	current := any(nil)
	total := any(nil)
	if stage == "graph.resolve.progress" {
		if c, tot, ok := GraphResolveCandidateCounts(latest); ok {
			current, total = c, tot
		}
	}
	progress := map[string]any{
		"stage":   stage,
		"label":   pyStrOf(orDefaultAny(latest["label"], orDefaultAny(buildStageLabels[stage], stage))),
		"percent": BuildStagePercent(stage, latest, entries),
		"status":  status,
		"current": current,
		"total":   total,
		"ts":      latest["ts"],
	}
	if status == "error" {
		if detail := BuildFailureDetail(latest); detail != "" {
			progress["detail"] = detail
		}
		if errText := strings.TrimSpace(pyStrOf(latest["error"])); errText != "" {
			progress["error"] = errText
		}
	}
	return progress
}

// BuildFailureDetail 失败详情（对齐 service.py:2095 附近语义：detail→error）。
func BuildFailureDetail(entry map[string]any) string {
	detail := strings.TrimSpace(pyStrOf(entry["detail"]))
	if detail != "" {
		return detail
	}
	return strings.TrimSpace(pyStrOf(entry["error"]))
}

// PreferBuildFailureDetail 失败详情上提（对齐 service.py:2103）。
func PreferBuildFailureDetail(payload map[string]any) {
	progress, isMap := payload["build_progress"].(map[string]any)
	if !isMap || progress["status"] != "error" {
		return
	}
	detail := strings.TrimSpace(pyStrOf(orDefaultAny(payload["build_error"], progress["detail"])))
	if detail != "" {
		payload["detail"] = detail
	}
}

// LatestEffectiveBuildLogEntry 最近终态条目（对齐 service.py:2112）。
func LatestEffectiveBuildLogEntry(entries []map[string]any) map[string]any {
	if len(entries) == 0 {
		return map[string]any{}
	}
	finalStages := map[string]bool{"update.done": true, "update.failed": true, "update.cancelled": true}
	for i := len(entries) - 1; i >= 0; i-- {
		if finalStages[pyStrOf(entries[i]["stage"])] {
			return entries[i]
		}
	}
	return entries[len(entries)-1]
}

// BuildTokenUsagePayload 用量载荷（对齐 service.py:2133：running 用实时，
// 其余 artifact/manifest 三源回落）。
func BuildTokenUsagePayload(graphDir string, entries []map[string]any) map[string]any {
	status := BuildProgress(entries)["status"]
	if status == "running" {
		current := GetLLMTokenUsageSummary()
		if HasTokenUsage(current) {
			return current
		}
		return map[string]any{}
	}
	artifactDir := ""
	if GraphExists(graphDir) {
		artifactDir = ResolveGraphArtifactDir(graphDir)
	}
	sources := []map[string]any{ReadManifestTokenUsage(graphDir)}
	if artifactDir != "" {
		sources = append(sources, ReadJSONTokenUsage(filepath.Join(artifactDir, "llm_token_usage.json")))
	}
	sources = append(sources, ReadJSONTokenUsage(filepath.Join(graphDir, "llm_token_usage.json")))
	for _, usage := range sources {
		if HasTokenUsage(usage) {
			return usage
		}
	}
	return map[string]any{}
}

// HasTokenUsage 是否有效用量（对齐 service.py:2222）。
func HasTokenUsage(usage map[string]any) bool {
	total, isMap := usage["total"].(map[string]any)
	if !isMap {
		return false
	}
	tokens, _ := parseIntValue(total["total_tokens"])
	return tokens > 0
}

// ReadManifestTokenUsage manifest 用量（对齐 service.py:2168）。
func ReadManifestTokenUsage(graphDir string) map[string]any {
	payload, err := ReadJSONFile(filepath.Join(ResolveGraphArtifactDir(graphDir), graphManifestFilename))
	if err != nil {
		return map[string]any{}
	}
	llm, isMap := payload["llm"].(map[string]any)
	if !isMap {
		return map[string]any{}
	}
	usage, isUsage := llm["token_usage"].(map[string]any)
	if !isUsage {
		return map[string]any{}
	}
	return usage
}

// ReadJSONTokenUsage JSON 用量文件（对齐 service.py:2187）。
func ReadJSONTokenUsage(path string) map[string]any {
	payload, err := ReadJSONFile(path)
	if err != nil {
		return map[string]any{}
	}
	return payload
}

// StartingBuildProgress 起始进度（对齐 service.py:1491）。
func StartingBuildProgress() map[string]any {
	return map[string]any{
		"stage":   "update.start",
		"label":   buildStageLabels["update.start"],
		"percent": buildStageProgress["update.start"],
		"status":  "running",
	}
}

// BuildStagePercent 阶段进度（对齐 service.py:2205）。
func BuildStagePercent(stage string, entry map[string]any, entries []map[string]any) int {
	if stage == "graph.resolve.progress" {
		return GraphResolvePercent(entries)
	}
	if stage == "fingerprint.done" {
		return 48
	}
	if strings.HasPrefix(stage, "fingerprint.") {
		return ProgressBetween(entry, 24, 48)
	}
	if percent, exists := buildStageProgress[stage]; exists {
		return percent
	}
	return 0
}

// GraphResolvePercent 候选解析进度（对齐 service.py:2218）。
func GraphResolvePercent(entries []map[string]any) int {
	type countsPair struct{ current, total int }
	var candidateProgress []countsPair
	for _, candidate := range entries {
		if pyStrOf(candidate["stage"]) == "graph.resolve.progress" {
			if current, total, ok := GraphResolveCandidateCounts(candidate); ok {
				candidateProgress = append(candidateProgress, countsPair{current, total})
			}
		}
	}
	if len(candidateProgress) > 0 {
		best := candidateProgress[0]
		for _, item := range candidateProgress[1:] {
			if float64(item.current)/float64(item.total) > float64(best.current)/float64(best.total) {
				best = item
			}
		}
		return ProgressBetween(map[string]any{"current": best.current, "total": best.total}, 72, 84)
	}
	var completed []countsPair
	for _, candidate := range entries {
		if pyStrOf(candidate["stage"]) != "graph.resolve.progress" {
			continue
		}
		matcherEvent := pyStrOf(candidate["matcher_event"])
		if matcherEvent != "batch_done" && matcherEvent != "matching_done" {
			continue
		}
		current, _ := parseIntValue(candidate["current"])
		total, _ := parseIntValue(candidate["total"])
		completed = append(completed, countsPair{current, total})
	}
	if len(completed) == 0 {
		return 72
	}
	maxCurrent := 0
	for _, item := range completed {
		if item.current > maxCurrent {
			maxCurrent = item.current
		}
	}
	return ProgressBetween(map[string]any{"current": maxCurrent, "total": maxCurrent}, 72, 84)
}

// GraphResolveCandidateCounts 候选计数（对齐 service.py:2313；total≤0 → 不可用）。
func GraphResolveCandidateCounts(entry map[string]any) (int, int, bool) {
	current, currentOK := parseIntValue(entry["completed_candidate_count"])
	if !currentOK {
		current = 0
	}
	total, totalOK := parseIntValue(entry["total_candidate_count"])
	if !totalOK {
		total = 0
	}
	if total <= 0 {
		return 0, 0, false
	}
	if current > total {
		current = total
	}
	if current < 0 {
		current = 0
	}
	return current, total, true
}

// ProgressBetween 区间进度（对齐 service.py:2326）。
func ProgressBetween(entry map[string]any, start, end int) int {
	current, currentOK := parseIntValue(entry["current"])
	if !currentOK {
		current = 0
	}
	total, totalOK := parseIntValue(entry["total"])
	if !totalOK {
		total = 0
	}
	if total <= 0 {
		return start
	}
	ratio := float64(current) / float64(total)
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	return int(float64(start) + float64(end-start)*ratio + 0.5)
}

// ──────────────────────────── 结构体（日志器/分发器） ────────────────────────────

// OrderedProgressDispatcher 有序进度分发器（对齐 service.py:2296 起
// _OrderedProgressDispatcher；asyncio worker → goroutine+channel，D-16.6a-1 同族）。
type OrderedProgressDispatcher struct {
	mu       sync.Mutex
	callback func(map[string]any)
	queue    chan map[string]any
	done     chan struct{}
	workerOn bool
	workerWG sync.WaitGroup
}

// NewOrderedProgressDispatcher 构造。
func NewOrderedProgressDispatcher(callback func(map[string]any)) *OrderedProgressDispatcher {
	return &OrderedProgressDispatcher{callback: callback, queue: make(chan map[string]any, 256), done: make(chan struct{})}
}

// Start 启动 worker（对齐 start）。
func (d *OrderedProgressDispatcher) Start() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.callback != nil && !d.workerOn {
		d.workerOn = true
		d.workerWG.Add(1)
		go d.run()
	}
}

// Enqueue 入队（对齐 enqueue；无 worker 静默）。
func (d *OrderedProgressDispatcher) Enqueue(event map[string]any) {
	d.mu.Lock()
	accepting := d.workerOn
	d.mu.Unlock()
	if !accepting {
		return
	}
	select {
	case d.queue <- event:
	default:
	}
}

// run worker 主循环（对齐 _run）。
func (d *OrderedProgressDispatcher) run() {
	defer d.workerWG.Done()
	for {
		select {
		case event, ok := <-d.queue:
			if !ok || event == nil {
				return
			}
			func() {
				defer func() { _ = recover() }()
				d.callback(event)
			}()
		case <-d.done:
			return
		}
	}
}

// Close 排空后停止（对齐 close：先 queue.join 再停 worker）。
func (d *OrderedProgressDispatcher) Close() {
	for {
		select {
		case event := <-d.queue:
			if event == nil {
				continue
			}
			func() {
				defer func() { _ = recover() }()
				d.callback(event)
			}()
			continue
		default:
		}
		break
	}
	d.mu.Lock()
	if d.workerOn {
		close(d.done)
		d.workerOn = false
	}
	d.mu.Unlock()
	d.workerWG.Wait()
}

// Abort 立即停止（对齐 abort——Go channel 语义下与 Close 等价，余队列丢弃）。
func (d *OrderedProgressDispatcher) Abort() {
	for {
		select {
		case <-d.queue:
		default:
			d.Close()
			return
		}
	}
}

// BuildProcessLogger 构建进程 JSONL 日志器（对齐 service.py:2427）。
type BuildProcessLogger struct {
	path     string
	progress *OrderedProgressDispatcher
}

// NewBuildProcessLogger 构造。
func NewBuildProcessLogger(path string, progress *OrderedProgressDispatcher) *BuildProcessLogger {
	return &BuildProcessLogger{path: path, progress: progress}
}

// Reset 清空日志（对齐 reset）。
func (l *BuildProcessLogger) Reset() {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(l.path, []byte(""), 0o644)
}

// Record 追加一条（对齐 record：ts + json.dumps + INFO 日志 + progress 转发）。
func (l *BuildProcessLogger) Record(stage string, details map[string]any) {
	payload := map[string]any{"ts": time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00"), "stage": stage}
	for key, value := range details {
		payload[key] = value
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return
	}
	if encoded, err := jsonMarshalNoEscape(payload); err == nil {
		f, openErr := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if openErr == nil {
			_, _ = f.Write(append(encoded, '\n'))
			_ = f.Close()
		}
	}
	logger.Info(logger.ComponentAgentCore).Str("stage", stage).Str("details", compactDetails(details)).Msg("SymphonyBuild")
	if l.progress != nil {
		event := map[string]any{"event": stage}
		for key, value := range details {
			event[key] = value
		}
		l.progress.Enqueue(event)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// stringSet 字符串集合。
func stringSet(items ...string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item] = true
	}
	return out
}

// parseIntValue int 解析（swarm/common symphony_config 同族——本包承载）。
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

// compactDetails 紧凑详情（对齐 service.py:2469 _compact_details）。
func compactDetails(details map[string]any) string {
	if len(details) == 0 {
		return "{}"
	}
	rendered, err := jsonMarshalNoEscape(details)
	if err != nil {
		return "{}"
	}
	if len(rendered) <= 500 {
		return string(rendered)
	}
	return string(rendered[:497]) + "..."
}

// cacheNameTokens 名称 token 集（对齐 service.py:1647 _cache_name_tokens）。
func cacheNameTokens(name string) map[string]bool {
	normalized := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return '_'
	}, name)
	tokens := map[string]bool{}
	for _, token := range strings.Split(normalized, "_") {
		if token != "" {
			tokens[token] = true
		}
	}
	return tokens
}

// CacheExcludesDirectory 目录排除（对齐 service.py:1654）。
func CacheExcludesDirectory(name string) bool {
	lowered := strings.ToLower(name)
	if lowered == ".env" || strings.HasPrefix(lowered, ".env.") || lowered == ".envrc" {
		return true
	}
	if excludedCacheDirectoryNames[lowered] || strings.HasSuffix(lowered, ".cache") {
		return true
	}
	for token := range cacheNameTokens(name) {
		if sensitiveDirectoryTokens[token] {
			return true
		}
	}
	return false
}

// CacheExcludesFile 文件排除（对齐 service.py:1662）。
func CacheExcludesFile(name string) bool {
	lowered := strings.ToLower(name)
	if lowered == ".env" || strings.HasPrefix(lowered, ".env.") || lowered == ".envrc" {
		return true
	}
	if lowered == ".git" || lowered == "__pycache__" || lowered == "cache" {
		return true
	}
	ext := filepath.Ext(lowered)
	stem := strings.TrimSuffix(lowered, ext)
	if sensitiveExactFilenames[lowered] || keyMaterialSuffixes[ext] {
		return true
	}
	if strings.HasSuffix(lowered, ".pyc") || strings.HasSuffix(lowered, ".pyo") {
		return true
	}
	for token := range cacheNameTokens(stem) {
		if sensitiveFileTokens[token] {
			return true
		}
	}
	return false
}

// cacheIsLinkStat 链接判定（对齐 service.py:1680；Go 无 Windows attributes 承载）。
func cacheIsLinkStat(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

// readMetadataEntries 目录项扫描（对齐 service.py:1706；排序 (casefold, name)）。
func readMetadataEntries(directory string, budget *metadataBudget) ([]metadataEntry, error) {
	if budget.directories >= maxCacheScanDirectories {
		return nil, errMetadataScanLimitExceeded
	}
	budget.directories++
	osEntries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	if len(osEntries) >= maxCacheDirectoryEntries {
		return nil, errMetadataScanLimitExceeded
	}
	entries := []metadataEntry{}
	for _, entry := range osEntries {
		info, statErr := entry.Info()
		if statErr != nil {
			continue
		}
		entries = append(entries, metadataEntry{name: entry.Name(), path: filepath.Join(directory, entry.Name()), info: info})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := strings.ToLower(entries[i].name), strings.ToLower(entries[j].name)
		if a != b {
			return a < b
		}
		return entries[i].name < entries[j].name
	})
	return entries, nil
}

// metadataEntry 目录项。
type metadataEntry struct {
	name   string
	path   string
	info   os.FileInfo
	depth  int
	prefix string
}

// discoverSkillRoots 发现技能根（对齐 service.py:1728；SKILL.md 父目录集，
// casefold 相对路径排序）。
func discoverSkillRoots(root string, maxDepth *int, budget *metadataBudget) ([]string, error) {
	rootPath := root
	type pendingItem struct {
		path  string
		depth int
	}
	pending := []pendingItem{{rootPath, 0}}
	roots := map[string]bool{}
	for len(pending) > 0 {
		item := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		entries, err := readMetadataEntries(item.path, budget)
		if err != nil {
			if item.path == rootPath {
				return nil, err
			}
			continue
		}
		subdirectories := []metadataEntry{}
		for _, entry := range entries {
			if cacheIsLinkStat(entry.info) {
				continue
			}
			if entry.info.Mode().IsRegular() && entry.name == "SKILL.md" {
				budget.entrypoints++
				if budget.entrypoints > maxCacheEntrypoints {
					return nil, errMetadataScanLimitExceeded
				}
				roots[filepath.Dir(entry.path)] = true
				continue
			}
			if entry.info.IsDir() && !CacheExcludesDirectory(entry.name) {
				if maxDepth == nil || item.depth < *maxDepth {
					subdirectories = append(subdirectories, metadataEntry{name: entry.name, path: entry.path, depth: item.depth + 1})
				}
			}
		}
		for i := len(subdirectories) - 1; i >= 0; i-- {
			pending = append(pending, pendingItem{path: subdirectories[i].path, depth: subdirectories[i].depth})
		}
	}
	ordered := make([]string, 0, len(roots))
	for rootDir := range roots {
		ordered = append(ordered, rootDir)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := strings.ToLower(cacheRelativePath(ordered[i], rootPath)), strings.ToLower(cacheRelativePath(ordered[j], rootPath))
		if a != b {
			return a < b
		}
		return ordered[i] < ordered[j]
	})
	return ordered, nil
}

// skillAssetFile 技能资产文件。
type skillAssetFile struct {
	relativePath string
	info         os.FileInfo
}

// collectSkillAssetFiles 收集技能资产（对齐 service.py:1767；资产不受 max_depth
// 限制；超限截断 limited）。
func collectSkillAssetFiles(skillRoot string, budget *metadataBudget) ([]skillAssetFile, bool) {
	type pendingItem struct {
		directory string
		prefix    string
	}
	pending := []pendingItem{{skillRoot, ""}}
	files := []skillAssetFile{}
	limited := false
	for len(pending) > 0 {
		item := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		entries, err := readMetadataEntries(item.directory, budget)
		if err != nil {
			continue
		}
		subdirectories := []metadataEntry{}
		for _, entry := range entries {
			relativePath := entry.name
			if item.prefix != "" {
				relativePath = item.prefix + "/" + entry.name
			}
			if entry.info.IsDir() {
				if !CacheExcludesDirectory(entry.name) {
					subdirectories = append(subdirectories, metadataEntry{name: entry.name, path: entry.path, depth: 0, prefix: relativePath})
				}
				continue
			}
			if !entry.info.Mode().IsRegular() || CacheExcludesFile(entry.name) {
				continue
			}
			budget.files++
			if budget.files > maxCacheAssetFiles {
				return nil, true
			}
			files = append(files, skillAssetFile{relativePath: relativePath, info: entry.info})
			if len(files) > maxCacheAssetFilesPerSkill {
				limited = true
				sort.SliceStable(files, func(i, j int) bool {
					a, b := strings.ToLower(files[i].relativePath), strings.ToLower(files[j].relativePath)
					if a != b {
						return a < b
					}
					return files[i].relativePath < files[j].relativePath
				})
				return files, limited
			}
		}
		for i := len(subdirectories) - 1; i >= 0; i-- {
			pending = append(pending, pendingItem{directory: subdirectories[i].path, prefix: subdirectories[i].prefix})
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		a, b := strings.ToLower(files[i].relativePath), strings.ToLower(files[j].relativePath)
		if a != b {
			return a < b
		}
		return files[i].relativePath < files[j].relativePath
	})
	return files, limited
}

// cacheRelativePath 相对路径（对齐 service.py:1699）。
func cacheRelativePath(path, root string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.Base(path)
	}
	return filepath.ToSlash(rel)
}

// writeStampFields stamp 字段写哈希（digest 辅助）。
func writeStampFields(digest interface{ Write([]byte) (int, error) }, info os.FileInfo) {
	digest.Write([]byte(fmt.Sprintf("%v", info.ModTime().UnixNano())))
	digest.Write([]byte{0})
	digest.Write([]byte(fmt.Sprintf("%v", info.Size())))
	digest.Write([]byte{0})
}

// stampsEqual 单 stamp 等价。
func stampsEqual(a, b *FileStamp) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	return *a == *b
}

// stampsEqualSlice stamp 切片等价。
func stampsEqualSlice(a, b []*FileStamp) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !stampsEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

// configRepr 配置 repr（对齐 repr(config)——Go 以 canonical identity 值承载）。
func configRepr(config *swarmcommon.SymphonyConfig) any {
	return config
}

// indexByte 字节查找。
func indexByte(data []byte, target byte) int {
	for i, b := range data {
		if b == target {
			return i
		}
	}
	return -1
}
