package artifacts

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// ──────────────────────────── 常量 ────────────────────────────

// GraphArtifacts 迁移规划器消费的内部兼容视图。
// 对齐 artifacts.py:25
type GraphArtifacts struct {
	// GraphDir 图谱根目录
	GraphDir string
	// Manifest 构建清单
	Manifest map[string]any
	// Skills 能力列表
	Skills []map[string]any
	// Graph 图谱（nodes/edges）
	Graph map[string]any
	// Lookup 查询表
	Lookup map[string]any
	// IoNameVocab IO 名称词表
	IoNameVocab map[string]any
}

// SkillByID 返回 id→能力字典（对齐 artifacts.py:36 GraphArtifacts.skill_by_id；
// 空 id 剔除，16.6a 批一 planning 层消费）。
func (a *GraphArtifacts) SkillByID() map[string]map[string]any {
	out := make(map[string]map[string]any, len(a.Skills))
	for _, item := range a.Skills {
		id, _ := item["id"].(string)
		if id == "" {
			continue
		}
		out[id] = item
	}
	return out
}

// GraphArtifactStore 版本化、原子的图谱工件存储。
// 对齐 artifacts.py:40
type GraphArtifactStore struct {
	// root 存储根目录
	root string
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// schemaVersion 工件 schema 版本（对齐 artifacts.py:19 SCHEMA_VERSION）
	schemaVersion = "1.0"
	// supportedSchemaMajor 支持的 schema 主版本（对齐 artifacts.py:20）
	supportedSchemaMajor = 1
	// mutationRequestsSchema 变更台账 schema（对齐 artifacts.py:21）
	mutationRequestsSchema = "Symphony-graph-mutation-requests-v1"
	// publishLockTimeout 发布锁等待上限，秒（对齐 artifacts.py:43 FileLock(timeout=30)）
	publishLockTimeout = 30 * time.Second
)

// ──────────────────────────── 全局变量 ────────────────────────────
// versionPattern 工件版本合法字符（对齐 artifacts.py:102 正则）
var versionPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewGraphArtifactStore 构造存储（对齐 __init__：发布锁文件 .publish.lock 由方法内 flock 使用）
func NewGraphArtifactStore(root string) *GraphArtifactStore {
	return &GraphArtifactStore{root: root}
}

// Status 返回当前工件状态（对齐 artifacts.py:45）
func (s *GraphArtifactStore) Status(expectedSnapshot map[string]any, building bool) (*GraphArtifactStatus, error) {
	current, err := s.readCurrent()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &GraphArtifactStatus{Exists: false, Fresh: false, Building: building}, nil
		}
		return nil, err
	}
	payload, err := s.Read("")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &GraphArtifactStatus{Exists: false, Fresh: false, Building: building}, nil
		}
		return nil, err
	}
	snapshot, _ := payload["source_snapshot"].(map[string]any)
	version := strOrEmpty(current["version"])
	generatedAt := strOrEmpty(payload["generated_at"])
	schema := strOrEmpty(payload["schema_version"])
	fresh := expectedSnapshot == nil || mapEqual(snapshot, expectedSnapshot)
	return &GraphArtifactStatus{
		Exists:        true,
		Fresh:         fresh,
		Version:       version,
		GeneratedAt:   generatedAt,
		SchemaVersion: schema,
		Building:      building,
	}, nil
}

// Read 读取指定版本（空串取当前版本）的工件载荷（对齐 artifacts.py:66）
func (s *GraphArtifactStore) Read(version string) (map[string]any, error) {
	if version == "" {
		current, err := s.readCurrent()
		if err != nil {
			return nil, err
		}
		version = strOrEmpty(current["version"])
	}
	path, err := s.artifactPath(version)
	if err != nil {
		return nil, err
	}
	payload, err := readJSON(path)
	if err != nil {
		return nil, err
	}
	if err := validateSchema(payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// CurrentArtifact 解析已发布版本但不加载完整图谱（对齐 artifacts.py:75）
func (s *GraphArtifactStore) CurrentArtifact() (*GraphBuildResult, error) {
	current, err := s.readCurrent()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	version := strOrEmpty(current["version"])
	path, err := s.artifactPath(version)
	if err != nil {
		return nil, err
	}
	if !isFile(path) {
		return nil, fmt.Errorf("Missing Symphony graph artifact: %s", path)
	}
	return &GraphBuildResult{
		Version:     version,
		GraphPath:   path,
		GeneratedAt: strOrEmpty(current["generated_at"]),
	}, nil
}

// CurrentVersion 返回当前激活的不可变图谱版本，无则空（对齐 artifacts.py:114）
func (s *GraphArtifactStore) CurrentVersion() (string, error) {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return "", err
	}
	return withPublishLockVal(s.root, func() (string, error) {
		return s.currentVersionUnlocked()
	})
}

// Stage 物化一个不可变版本但不切换 current.json（对齐 artifacts.py:121）
func (s *GraphArtifactStore) Stage(payload map[string]any, version string, reuseExisting bool) (*GraphBuildResult, error) {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return nil, err
	}
	var result *GraphBuildResult
	_, err := withPublishLockVal(s.root, func() (*GraphBuildResult, error) {
		runs := filepath.Join(s.root, ".build_runs")
		versions := filepath.Join(s.root, "versions")
		if err := os.MkdirAll(runs, 0o755); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(versions, 0o755); err != nil {
			return nil, err
		}
		versionDir := filepath.Join(versions, version)
		if _, err := os.Stat(versionDir); err == nil {
			if !reuseExisting {
				return nil, fmt.Errorf("Symphony graph version already exists: %s", version)
			}
			existing, err := readJSON(filepath.Join(versionDir, "graph.json"))
			if err != nil {
				return nil, err
			}
			if !sameStagedMutation(existing, payload) {
				return nil, raiseError(exception.StatusComponentSymphonyBuildStateInvalid,
					"graph version "+version+" already exists with different content",
					map[string]any{"mutation_code": "request_id_conflict", "version": version})
			}
			result = &GraphBuildResult{
				Version:     version,
				GraphPath:   filepath.Join(versionDir, "graph.json"),
				GeneratedAt: strOrEmpty(existing["generated_at"]),
			}
			return result, nil
		}
		runDir := filepath.Join(runs, fmt.Sprintf("%s-%s", version, uuidHex()))
		if err := os.Mkdir(runDir, 0o755); err != nil {
			return nil, err
		}
		if err := writeJSONAtomic(filepath.Join(runDir, "graph.json"), payload); err != nil {
			return nil, err
		}
		if err := os.Rename(runDir, versionDir); err != nil {
			return nil, err
		}
		result = &GraphBuildResult{
			Version:     version,
			GraphPath:   filepath.Join(versionDir, "graph.json"),
			GeneratedAt: strOrEmpty(payload["generated_at"]),
		}
		return result, nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Activate 原子地将已暂存版本切换为当前（对齐 artifacts.py:162）
func (s *GraphArtifactStore) Activate(artifact *GraphBuildResult) (*GraphBuildResult, error) {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return nil, err
	}
	out, err := withPublishLockVal(s.root, func() (*GraphBuildResult, error) {
		return s.activateUnlocked(artifact)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ActivateIfCurrent 仅当无其他构建者发布过时激活（对齐 artifacts.py:169）
func (s *GraphArtifactStore) ActivateIfCurrent(artifact *GraphBuildResult, expectedVersion string) (*GraphBuildResult, error) {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return nil, err
	}
	out, err := withPublishLockVal(s.root, func() (*GraphBuildResult, error) {
		currentVersion, err := s.currentVersionUnlocked()
		if err != nil {
			return nil, err
		}
		if currentVersion != expectedVersion {
			return nil, raiseError(exception.StatusComponentSymphonyBuildStateInvalid,
				"graph version changed before publish",
				map[string]any{
					"mutation_code":          "stale_graph_version",
					"expected_graph_version": expectedVersion,
					"current_graph_version":  currentVersion,
				})
		}
		return s.activateUnlocked(artifact)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReadMutationRequest 按幂等键读取已发布的变更结果（对齐 artifacts.py:192）
func (s *GraphArtifactStore) ReadMutationRequest(requestID string) (map[string]any, error) {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return nil, err
	}
	record, err := withPublishLockVal(s.root, func() (map[string]any, error) {
		records, err := s.readMutationRequests()
		if err != nil {
			return nil, err
		}
		if raw, ok := records[requestID]; ok {
			if m, ok := raw.(map[string]any); ok {
				return m, nil
			}
		}
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	return record, nil
}

// RecordMutationRequest 原子持久化一条成功变更的幂等记录（对齐 artifacts.py:201）
func (s *GraphArtifactStore) RecordMutationRequest(requestID string, requestDigest string, result map[string]any) error {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return err
	}
	return withPublishLockErr(s.root, func() error {
		records, err := s.readMutationRequests()
		if err != nil {
			return err
		}
		if existing, ok := records[requestID]; ok {
			if m, ok := existing.(map[string]any); ok {
				if strOrEmpty(m["request_digest"]) != requestDigest {
					return raiseError(exception.StatusComponentSymphonyBuildStateInvalid,
						"request_id already refers to a different graph mutation",
						map[string]any{"mutation_code": "request_id_conflict", "request_id": requestID})
				}
			}
		}
		records[requestID] = map[string]any{
			"request_digest": requestDigest,
			"result":         result,
		}
		return writeJSONAtomic(filepath.Join(s.root, "mutation_requests.json"),
			map[string]any{"schema_version": mutationRequestsSchema, "records": records})
	})
}

// Publish 无取消语义调用方的同步兼容助手（对齐 artifacts.py:268）
func (s *GraphArtifactStore) Publish(payload map[string]any, version string) (*GraphBuildResult, error) {
	staged, err := s.Stage(payload, version, false)
	if err != nil {
		return nil, err
	}
	return s.Activate(staged)
}

// LoadGraphArtifacts 加载图谱工件为内部兼容视图（对齐 artifacts.py:279）
func LoadGraphArtifacts(root string, version string) (*GraphArtifacts, error) {
	store := NewGraphArtifactStore(root)
	payload, err := store.Read(version)
	if err != nil {
		return nil, err
	}
	rawCapabilities, _ := payload["capabilities"].([]any)
	capabilities := make([]map[string]any, 0, len(rawCapabilities))
	for _, item := range rawCapabilities {
		capability, ok := item.(map[string]any)
		if !ok {
			continue
		}
		copied := make(map[string]any, len(capability))
		for k, v := range capability {
			copied[k] = v
		}
		if copied["id"] == nil || copied["id"] == "" {
			copied["id"] = copied["capability_id"]
		}
		if copied["type"] == nil || copied["type"] == "" {
			copied["type"] = copied["capability_type"]
		}
		capabilities = append(capabilities, copied)
	}
	rawNodes, _ := payload["nodes"].([]any)
	rawEdges, _ := payload["edges"].([]any)
	rawLookupAny, _ := payload["lookup"].(map[string]any)
	var rawLookup map[string]any
	if rawLookupAny != nil {
		rawLookup = rawLookupAny
	}
	rawConfig, _ := payload["config"].(map[string]any)
	rawVocab := payload["io_name_vocab"]
	var vocab map[string]any
	if m, ok := rawVocab.(map[string]any); ok {
		vocab = m
	}
	return &GraphArtifacts{
		GraphDir:    root,
		Manifest:    rawConfig,
		Skills:      capabilities,
		Graph:       map[string]any{"nodes": rawNodes, "edges": rawEdges},
		Lookup:      rawLookup,
		IoNameVocab: vocab,
	}, nil
}

// FilterDisabledGraphArtifacts 按 disabled 能力过滤工件视图（对齐 artifacts.py:296）
func FilterDisabledGraphArtifacts(artifacts *GraphArtifacts, disabledCapabilityNames []string) *GraphArtifacts {
	disabled := map[string]bool{}
	for _, item := range disabledCapabilityNames {
		if n := normalizeRef(item); n != "" {
			disabled[n] = true
		}
	}
	if len(disabled) == 0 {
		return artifacts
	}
	disabledIDs := map[string]bool{}
	for _, item := range artifacts.Skills {
		if disabled[normalizeRef(mapStr(item, "id"))] || disabled[normalizeRef(mapStr(item, "name"))] {
			disabledIDs[strOrEmpty(item["id"])] = true
		}
	}
	skills := make([]map[string]any, 0, len(artifacts.Skills))
	for _, item := range artifacts.Skills {
		if !disabledIDs[strOrEmpty(item["id"])] {
			skills = append(skills, item)
		}
	}
	rawNodes, _ := artifacts.Graph["nodes"].([]any)
	rawEdges, _ := artifacts.Graph["edges"].([]any)
	edges := make([]any, 0, len(rawEdges))
	for _, item := range rawEdges {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if disabledIDs[nodeID(m["source"])] || disabledIDs[nodeID(m["target"])] {
			continue
		}
		edges = append(edges, item)
	}
	nodes := make([]any, 0, len(rawNodes))
	for _, item := range rawNodes {
		m, ok := item.(map[string]any)
		if ok && disabledIDs[nodeID(m["id"])] {
			continue
		}
		nodes = append(nodes, item)
	}
	lookupAny := filterLookup(artifacts.Lookup, disabledIDs)
	var lookup map[string]any
	if m, ok := lookupAny.(map[string]any); ok {
		lookup = m
	}
	return &GraphArtifacts{
		GraphDir:    artifacts.GraphDir,
		Manifest:    artifacts.Manifest,
		Skills:      skills,
		Graph:       map[string]any{"nodes": nodes, "edges": edges},
		Lookup:      lookup,
		IoNameVocab: artifacts.IoNameVocab,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// activateUnlocked 已持锁的激活实现（对齐 artifacts.py:229）
func (s *GraphArtifactStore) activateUnlocked(artifact *GraphBuildResult) (*GraphBuildResult, error) {
	if !isFile(artifact.GraphPath) {
		return nil, fmt.Errorf("Missing staged Symphony graph artifact: %s", artifact.GraphPath)
	}
	current := map[string]any{
		"schema_version": schemaVersion,
		"version":        artifact.Version,
		"generated_at":   artifact.GeneratedAt,
		"artifact":       fmt.Sprintf("versions/%s/graph.json", artifact.Version),
	}
	if err := writeJSONAtomic(filepath.Join(s.root, "current.json"), current); err != nil {
		return nil, err
	}
	return artifact, nil
}

// currentVersionUnlocked 已持锁的当前版本读取（对齐 artifacts.py:241）
func (s *GraphArtifactStore) currentVersionUnlocked() (string, error) {
	current, err := s.readCurrent()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return strOrEmpty(current["version"]), nil
}

// readMutationRequests 读取幂等台账记录（对齐 artifacts.py:248）
func (s *GraphArtifactStore) readMutationRequests() (map[string]any, error) {
	path := filepath.Join(s.root, "mutation_requests.json")
	if !isFile(path) {
		return map[string]any{}, nil
	}
	payload, err := readJSON(path)
	if err != nil {
		return nil, raiseError(exception.StatusComponentSymphonyArtifactReadCallFailed,
			"graph mutation idempotency index is unreadable", nil, withCause(err))
	}
	if strOrEmpty(payload["schema_version"]) != mutationRequestsSchema {
		return nil, raiseError(exception.StatusComponentSymphonyBuildStateInvalid,
			"graph mutation idempotency index schema is unsupported", nil)
	}
	records, _ := payload["records"].(map[string]any)
	if records == nil {
		records = map[string]any{}
	}
	return records, nil
}

// readCurrent 读取 current.json 并校验 schema（对齐 artifacts.py:273）
func (s *GraphArtifactStore) readCurrent() (map[string]any, error) {
	current, err := readJSON(filepath.Join(s.root, "current.json"))
	if err != nil {
		return nil, err
	}
	if err := validateSchema(current); err != nil {
		return nil, err
	}
	return current, nil
}

// artifactPath 版本对应的工件路径（对齐 artifacts.py:98）
func (s *GraphArtifactStore) artifactPath(version string) (string, error) {
	if version == "" || version == "." || version == ".." || !versionPattern.MatchString(version) {
		return "", fmt.Errorf("Invalid Symphony graph artifact version.")
	}
	path := filepath.Join(s.root, "versions", version, "graph.json")
	rootAbs, err := filepath.Abs(s.root)
	if err != nil {
		return "", err
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("Symphony graph artifact must remain inside its root.")
	}
	return path, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// CurrentVersionOrEmpty 忽略读取错误的当前版本（对齐 Python self._store.current_version() 宽松取值）
func (s *GraphArtifactStore) CurrentVersionOrEmpty() string {
	version, _ := s.CurrentVersion()
	return version
}

// filterLookup 递归裁剪 lookup 中指向 disabled 节点的键与列表项（对齐 artifacts.py:326）
func filterLookup(value any, disabled map[string]bool) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			if disabled[nodeID(key)] {
				continue
			}
			out[key] = filterLookup(item, disabled)
		}
		return out
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			if disabled[nodeID(item)] {
				continue
			}
			out = append(out, filterLookup(item, disabled))
		}
		return out
	default:
		return value
	}
}

// nodeID 剥离 skill:/capability: 前缀（对齐 artifacts.py:334 removeprefix 链）
func nodeID(value any) string {
	text := strOrEmpty(value)
	text = strings.TrimPrefix(text, "skill:")
	text = strings.TrimPrefix(text, "capability:")
	return text
}

// normalizeRef 归一化引用名（对齐 artifacts.py:339）
func normalizeRef(value any) string {
	text := nodeID(value)
	text = strings.ToLower(strings.TrimSpace(text))
	var b strings.Builder
	for _, r := range text {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// validateSchema 校验 schema 主版本（对齐 artifacts.py:343）
func validateSchema(payload map[string]any) error {
	version := strOrEmpty(payload["schema_version"])
	majorStr := version
	if idx := strings.Index(version, "."); idx >= 0 {
		majorStr = version[:idx]
	}
	var major int
	if _, err := fmt.Sscanf(majorStr, "%d", &major); err != nil {
		return fmt.Errorf("Invalid Symphony graph schema_version: %q", version)
	}
	if major != supportedSchemaMajor {
		return fmt.Errorf("Unsupported Symphony graph schema major version: %d", major)
	}
	return nil
}

// readJSON 读取 JSON 对象文件（对齐 artifacts.py:353）
func readJSON(path string) (map[string]any, error) {
	if !isFile(path) {
		return nil, fmt.Errorf("Missing Symphony graph artifact: %s %w", path, fs.ErrNotExist)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("Symphony graph artifact must be an object: %s", path)
	}
	if payload == nil {
		return nil, fmt.Errorf("Symphony graph artifact must be an object: %s", path)
	}
	return payload, nil
}

// writeJSONAtomic 原子写 JSON（临时文件 + rename，对齐 artifacts.py:362）
func writeJSONAtomic(path string, payload map[string]any) error {
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	temporary := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.%s.tmp", filepath.Base(path), uuidHex()))
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// sameStagedMutation 判断已暂存工件与请求是否同一变更（对齐 artifacts.py:368）
func sameStagedMutation(existing, requested map[string]any) bool {
	existingMutation, ok1 := existing["mutation"].(map[string]any)
	requestedMutation, ok2 := requested["mutation"].(map[string]any)
	if !ok1 || !ok2 {
		return false
	}
	return strOrEmpty(existingMutation["request_id"]) == strOrEmpty(requestedMutation["request_id"]) &&
		strOrEmpty(existingMutation["request_digest"]) == strOrEmpty(requestedMutation["request_digest"])
}

// withPublishLockErr 发布锁内执行无返回闭包（对齐 FileLock(timeout=30)：flock 非阻塞重试至超时）
func withPublishLockErr(root string, fn func() error) error {
	lockPath := filepath.Join(root, ".publish.lock")
	deadline := time.Now().Add(publishLockTimeout)
	var file *os.File
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return err
		}
		if err := flockTryNonBlocking(int(f.Fd())); err == nil {
			file = f
			break
		}
		_ = f.Close()
		if time.Now().After(deadline) {
			return fmt.Errorf("publish lock timeout: %s", lockPath)
		}
		time.Sleep(100 * time.Millisecond)
	}
	defer func() {
		_ = flockUnlock(int(file.Fd()))
		_ = file.Close()
	}()
	return fn()
}

// withPublishLockVal 发布锁内执行带值闭包（对齐 withPublishLockErr 的泛型形态）
func withPublishLockVal[T any](root string, fn func() (T, error)) (T, error) {
	var zero T
	var out T
	err := withPublishLockErr(root, func() error {
		v, err := fn()
		if err == nil {
			out = v
		}
		return err
	})
	if err != nil {
		return zero, err
	}
	return out, nil
}

// uuidHex 无连字符 UUID（对齐 Python uuid4().hex）
func uuidHex() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")
}

// isFile 路径存在且为普通文件
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// strOrEmpty any 转 string，nil/非串为空（对齐 Python str(...) 宽松语义的安全子集）
func strOrEmpty(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

// mapStr 取 map 的 string 字段
func mapStr(m map[string]any, key string) string {
	return strOrEmpty(m[key])
}

// mapEqual 两 map 键值全等（浅层，对齐 Python dict ==）
func mapEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || fmt.Sprint(v) != fmt.Sprint(bv) {
			return false
		}
	}
	return true
}

// withCause 异常选项适配
func withCause(err error) exception.ErrorOption {
	return exception.WithCause(err)
}

// raiseError 统一 Symphony 异常构造（对齐 errors.raise_error / raise_error：
// Go 采用返回 error 约定，调用点直接 return；details 摊平为 WithDetails）
func raiseError(status exception.StatusCode, reason string, details map[string]any, opts ...exception.ErrorOption) error {
	allOpts := make([]exception.ErrorOption, 0, len(opts)+2)
	allOpts = append(allOpts, exception.WithMsg(reason))
	if details != nil {
		allOpts = append(allOpts, exception.WithDetails(details))
	}
	allOpts = append(allOpts, opts...)
	return exception.BuildError(status, allOpts...)
}
