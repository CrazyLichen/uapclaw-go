// Package flow 的 store 文件：证据追加与配方/能力包的版本化文件存储。
//
// 对齐 Python：openjiuwen/symphony/flow/store.py（398 行，一比一）。
package flow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// ──────────────────────────── 常量 ────────────────────────────

// EvidenceFilename 证据文件名（对齐 store.py:20）。
const EvidenceFilename = "evidence.jsonl"

// RecipesDirName 配方目录名（对齐 store.py:21）。
const RecipesDirName = "recipes"

// PackagesDirName 能力包目录名（对齐 store.py:22）。
const PackagesDirName = "packages"

// CurrentFilename current 指针文件名（对齐 store.py:23）。
const CurrentFilename = "current.json"

// CurrentStateFilename current 状态文件名（对齐 store.py:24）。
const CurrentStateFilename = "current_state.json"

// AcknowledgementsFilename 候选完成确认文件名（对齐 store.py:25）。
const AcknowledgementsFilename = "candidate_completion_acknowledgements.json"

// DistillationStateFilename 蒸馏水位文件名（对齐 store.py:26）。
const DistillationStateFilename = "distillation_state.json"

// ReviewsDirName 评审目录名（对齐 store.py:27）。
const ReviewsDirName = "reviews"

// recipeIDPattern recipe 标识形态（对齐 store.py:29，\Z→^$）。
var recipeIDPattern = regexp.MustCompile(`^recipe_[0-9a-f]{12}$`)

// packageIDPattern 能力包标识形态（对齐 store.py:30）。
var packageIDPattern = regexp.MustCompile(`^cap-[0-9a-f]{12}$`)

// reviewIDPattern 评审标识形态（对齐 store.py:31）。
var reviewIDPattern = regexp.MustCompile(`^review_[0-9a-f]{12}$`)

// pathSegmentPattern 路径段形态（对齐 store.py:32）。
var pathSegmentPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ──────────────────────────── 结构体 ────────────────────────────

// FlowStore 文件存储：evidence.jsonl（追加、trace_id 幂等）与 recipes/<id>/vN.json（对齐 store.py:35）。
type FlowStore struct {
	// Root 存储根目录（resolve 后）
	Root string
	// lock 读写锁（Python RLock；Go 调用链无重入，Mutex 等价）
	lock sync.Mutex
}

// NewFlowStore 构造并确保根目录存在（对齐 store.py:38）。
func NewFlowStore(flowDir string) *FlowStore {
	root, _ := resolvePath(flowDir)
	_ = os.MkdirAll(root, 0o755)
	return &FlowStore{Root: root}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// EvidencePath 证据文件路径（对齐 store.py:45）。
func (s *FlowStore) EvidencePath() string {
	return filepath.Join(s.Root, EvidenceFilename)
}

// AppendEvidence 按 trace_id 幂等追加；已存在时返回 False（对齐 store.py:48）。
func (s *FlowStore) AppendEvidence(evidence *RecipeEvidence) bool {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.findEvidenceLocked(evidence.TraceID) != nil {
		return false
	}
	payload := evidence.ToDict()
	if payload["ingested_at"] == "" {
		payload["ingested_at"] = UtcNowISO()
	}
	line, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	handle, err := os.OpenFile(s.EvidencePath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	defer func() { _ = handle.Close() }()
	_, _ = handle.Write(append(line, '\n'))
	return true
}

// ReadEvidence 读取全部证据（对齐 store.py:61）。
func (s *FlowStore) ReadEvidence() []*RecipeEvidence {
	path := s.EvidencePath()
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return []*RecipeEvidence{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return []*RecipeEvidence{}
	}
	records := []*RecipeEvidence{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(line), &payload); err != nil {
			continue
		}
		records = append(records, RecipeEvidenceFromDict(payload))
	}
	return records
}

// FindEvidence 按 trace_id 查找（对齐 store.py:79）。
func (s *FlowStore) FindEvidence(traceID string) *RecipeEvidence {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.findEvidenceLocked(traceID)
}

// EvidenceFingerprint 已受理证据内容的稳定指纹（对齐 store.py:85）。
func (s *FlowStore) EvidenceFingerprint(records []*RecipeEvidence) string {
	accepted := records
	if accepted == nil {
		accepted = s.ReadEvidence()
	}
	items := []any{}
	for _, item := range accepted {
		if item.Outcome != OutcomeSuccess {
			continue
		}
		items = append(items, map[string]any{
			"trace_id": item.TraceID,
			"query":    item.Query,
			"outcome":  item.Outcome,
			"graph":    item.Graph,
		})
	}
	return ContentHash(items)
}

// ReadDistillationFingerprint 读取最近成功蒸馏的水位（对齐 store.py:102）。
func (s *FlowStore) ReadDistillationFingerprint() string {
	data, err := os.ReadFile(filepath.Join(s.Root, DistillationStateFilename))
	if err != nil {
		return ""
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		return ""
	}
	fingerprint, _ := value["evidence_fingerprint"].(string)
	return fingerprint
}

// SaveDistillationFingerprint 原子持久化蒸馏水位（对齐 store.py:112）。
func (s *FlowStore) SaveDistillationFingerprint(fingerprint string) {
	atomicWriteJSON(filepath.Join(s.Root, DistillationStateFilename), map[string]any{
		"evidence_fingerprint": fingerprint,
		"updated_at":           UtcNowISO(),
	})
}

// RecipeDir 配方目录（对齐 store.py:122）。
func (s *FlowStore) RecipeDir(recipeID string) (string, error) {
	if _, err := validateIdentifier(recipeID, recipeIDPattern, "recipe_id"); err != nil {
		return "", err
	}
	return safeChild(s.Root, RecipesDirName, recipeID)
}

// RecipeVersionPath 配方版本文件路径（对齐 store.py:126）。
func (s *FlowStore) RecipeVersionPath(recipeID string, version int) (string, error) {
	if version < 1 {
		return "", errors.New("recipe version must be a positive integer")
	}
	dir, err := s.RecipeDir(recipeID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, fmt.Sprintf("v%d.json", version)), nil
}

// RecipeCurrentPath current 指针路径（对齐 store.py:131）。
func (s *FlowStore) RecipeCurrentPath(recipeID string) (string, error) {
	dir, err := s.RecipeDir(recipeID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, CurrentFilename), nil
}

// RecipeCurrentStatePath current 状态路径（对齐 store.py:134）。
func (s *FlowStore) RecipeCurrentStatePath(recipeID string) (string, error) {
	dir, err := s.RecipeDir(recipeID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, CurrentStateFilename), nil
}

// SaveRecipe 写入不可变版本文件并刷新 current 指针（对齐 store.py:137）。
func (s *FlowStore) SaveRecipe(recipe *ExperienceRecipe) (*ExperienceRecipe, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	dir, err := s.RecipeDir(recipe.RecipeID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	versionPath, err := s.RecipeVersionPath(recipe.RecipeID, recipe.Version)
	if err != nil {
		return nil, err
	}
	atomicWriteJSON(versionPath, recipe.ToDict())
	if err := s.saveRecipeCurrent(recipe); err != nil {
		return nil, err
	}
	return recipe, nil
}

// UpdateRecipeCurrent 刷新可变 quality/provenance 状态，不建新版本（对齐 store.py:149）。
func (s *FlowStore) UpdateRecipeCurrent(recipe *ExperienceRecipe) (*ExperienceRecipe, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	dir, err := s.RecipeDir(recipe.RecipeID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := s.saveRecipeCurrent(recipe); err != nil {
		return nil, err
	}
	return recipe, nil
}

// ReadRecipe 读取配方：version 指定读版本文件，否则 current_state→版本文件降序（对齐 store.py:168）。
func (s *FlowStore) ReadRecipe(recipeID string, version int) *ExperienceRecipe {
	var candidates []string
	if version > 0 {
		path, err := s.RecipeVersionPath(recipeID, version)
		if err != nil {
			return nil
		}
		candidates = []string{path}
	} else {
		currentState, err := s.RecipeCurrentStatePath(recipeID)
		if err != nil {
			return nil
		}
		candidates = append([]string{currentState}, s.recipeVersionFiles(recipeID)...)
	}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(data, &payload); err != nil {
			continue
		}
		return ExperienceRecipeFromDict(payload)
	}
	return nil
}

// ListRecipeIDs 列出全部配方标识（对齐 store.py:194）。
func (s *FlowStore) ListRecipeIDs() []string {
	recipesRoot := filepath.Join(s.Root, RecipesDirName)
	entries, err := os.ReadDir(recipesRoot)
	if err != nil {
		return []string{}
	}
	recipeIDs := []string{}
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(recipesRoot, name)
		info, infoErr := os.Stat(full)
		if infoErr != nil || !info.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !recipeIDPattern.MatchString(name) {
			continue
		}
		if len(s.recipeVersionFiles(name)) > 0 {
			recipeIDs = append(recipeIDs, name)
		}
	}
	sort.Strings(recipeIDs)
	return recipeIDs
}

// PackagePath 能力包 JSON 路径（对齐 store.py:223）。
func (s *FlowStore) PackagePath(packageID string) (string, error) {
	if _, err := validateIdentifier(packageID, packageIDPattern, "package_id"); err != nil {
		return "", err
	}
	return safeChild(s.Root, PackagesDirName, packageID+".json")
}

// SavePackage 持久化能力包 JSON（对齐 store.py:227）。
func (s *FlowStore) SavePackage(pkg map[string]any) (string, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	path, err := s.PackagePath(stringOrEmpty(pkg["package_id"]))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	atomicWriteJSON(path, pkg)
	return path, nil
}

// SaveReview 持久化评审 JSON（对齐 store.py:234）。
func (s *FlowStore) SaveReview(review map[string]any) (string, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	packageID := stringOrEmpty(review["package_id"])
	reviewID := stringOrEmpty(review["review_id"])
	if _, err := validateIdentifier(packageID, packageIDPattern, "package_id"); err != nil {
		return "", err
	}
	if _, err := validateIdentifier(reviewID, reviewIDPattern, "review_id"); err != nil {
		return "", err
	}
	path, err := safeChild(s.Root, ReviewsDirName, packageID, reviewID+".json")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	atomicWriteJSON(path, review)
	return path, nil
}

// ReadReviews 读取某包全部评审（对齐 store.py:245）。
func (s *FlowStore) ReadReviews(packageID string) []map[string]any {
	if _, err := validateIdentifier(packageID, packageIDPattern, "package_id"); err != nil {
		return []map[string]any{}
	}
	directory, err := safeChild(s.Root, ReviewsDirName, packageID)
	if err != nil {
		return []map[string]any{}
	}
	entries, dirErr := os.ReadDir(directory)
	if dirErr != nil {
		return []map[string]any{}
	}
	reviews := []map[string]any{}
	names := []string{}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".json" {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		data, readErr := os.ReadFile(filepath.Join(directory, name))
		if readErr != nil {
			continue
		}
		var value map[string]any
		if json.Unmarshal(data, &value) != nil {
			continue
		}
		reviews = append(reviews, value)
	}
	return reviews
}

// CandidateAcknowledgementsPath 候选确认文件路径（对齐 store.py:263）。
func (s *FlowStore) CandidateAcknowledgementsPath() string {
	return filepath.Join(s.Root, AcknowledgementsFilename)
}

// AcknowledgeCandidate 持久化 recipe_id+version 完成确认（对齐 store.py:266）。
func (s *FlowStore) AcknowledgeCandidate(recipeID string, version int) bool {
	if _, err := validateIdentifier(recipeID, recipeIDPattern, "recipe_id"); err != nil {
		return false
	}
	if version < 1 {
		return false
	}
	key := fmt.Sprintf("%s:v%d", recipeID, version)
	s.lock.Lock()
	defer s.lock.Unlock()
	path := s.CandidateAcknowledgementsPath()
	keys := readAckKeys(path)
	if _, exists := keys[key]; exists {
		return false
	}
	keys[key] = struct{}{}
	atomicWriteJSON(path, sortedAckKeys(keys))
	return true
}

// ReleaseCandidate 移除确认以便候选再次提供（对齐 store.py:289）。
func (s *FlowStore) ReleaseCandidate(recipeID string, version int) bool {
	if _, err := validateIdentifier(recipeID, recipeIDPattern, "recipe_id"); err != nil {
		return false
	}
	if version < 1 {
		return false
	}
	key := fmt.Sprintf("%s:v%d", recipeID, version)
	s.lock.Lock()
	defer s.lock.Unlock()
	path := s.CandidateAcknowledgementsPath()
	keys := readAckKeys(path)
	if _, exists := keys[key]; !exists {
		return false
	}
	delete(keys, key)
	atomicWriteJSON(path, sortedAckKeys(keys))
	return true
}

// IsCandidateAcknowledged 候选是否已确认（对齐 store.py:312）。
func (s *FlowStore) IsCandidateAcknowledged(recipeID string, version int) bool {
	if _, err := validateIdentifier(recipeID, recipeIDPattern, "recipe_id"); err != nil {
		return false
	}
	if version < 1 {
		return false
	}
	key := fmt.Sprintf("%s:v%d", recipeID, version)
	s.lock.Lock()
	defer s.lock.Unlock()
	keys := readAckKeys(s.CandidateAcknowledgementsPath())
	_, exists := keys[key]
	return exists
}

// ReadPackage 读取单个能力包（对齐 store.py:327）。
func (s *FlowStore) ReadPackage(packageID string) map[string]any {
	path, err := s.PackagePath(packageID)
	if err != nil {
		return nil
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		return nil
	}
	var payload map[string]any
	if json.Unmarshal(data, &payload) != nil {
		return nil
	}
	return payload
}

// ListPackages 列出全部能力包（对齐 store.py:334）。
func (s *FlowStore) ListPackages() []map[string]any {
	packagesRoot := filepath.Join(s.Root, PackagesDirName)
	entries, err := os.ReadDir(packagesRoot)
	if err != nil {
		return []map[string]any{}
	}
	names := []string{}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			continue
		}
		stem := strings.TrimSuffix(entry.Name(), ".json")
		if filepath.Ext(entry.Name()) != ".json" || !packageIDPattern.MatchString(stem) {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	output := []map[string]any{}
	for _, name := range names {
		data, readErr := os.ReadFile(filepath.Join(packagesRoot, name))
		if readErr != nil {
			continue
		}
		var payload map[string]any
		if json.Unmarshal(data, &payload) != nil {
			continue
		}
		output = append(output, payload)
	}
	return output
}

// ArtifactDir 能力包产物目录：packages/<package_id>/<target_kind>（对齐 store.py:354）。
func (s *FlowStore) ArtifactDir(packageID, targetKind string) (string, error) {
	if _, err := validateIdentifier(packageID, packageIDPattern, "package_id"); err != nil {
		return "", err
	}
	if _, err := validateIdentifier(targetKind, pathSegmentPattern, "target_kind"); err != nil {
		return "", err
	}
	return safeChild(s.Root, PackagesDirName, packageID, targetKind)
}

// FileSha256 文件内容 sha256 指纹（对齐 store.py:360）。
func FileSha256(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return ContentHash(decodeUTF8Replace(data))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// saveRecipeCurrent 写 current_state + current 指针（对齐 store.py:157）。
func (s *FlowStore) saveRecipeCurrent(recipe *ExperienceRecipe) error {
	currentStatePath, err := s.RecipeCurrentStatePath(recipe.RecipeID)
	if err != nil {
		return err
	}
	atomicWriteJSON(currentStatePath, recipe.ToDict())
	currentPath, err := s.RecipeCurrentPath(recipe.RecipeID)
	if err != nil {
		return err
	}
	atomicWriteJSON(currentPath, map[string]any{
		"recipe_id":  recipe.RecipeID,
		"version":    recipe.Version,
		"updated_at": UtcNowISO(),
	})
	return nil
}

// findEvidenceLocked 锁内查找（调用方须已持锁）。
func (s *FlowStore) findEvidenceLocked(traceID string) *RecipeEvidence {
	for _, item := range s.ReadEvidence() {
		if item.TraceID == traceID {
			return item
		}
	}
	return nil
}

// recipeVersionFiles 版本文件路径降序（对齐 store.py:208）。
func (s *FlowStore) recipeVersionFiles(recipeID string) []string {
	dir, err := s.RecipeDir(recipeID)
	if err != nil {
		return []string{}
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		return []string{}
	}
	files := []string{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, "v") && strings.HasSuffix(name, ".json") && isAllDigits(name[1:len(name)-5]) {
			files = append(files, filepath.Join(dir, name))
		}
	}
	sort.Slice(files, func(i, j int) bool {
		numI := versionNumberOf(files[i])
		numJ := versionNumberOf(files[j])
		return numI > numJ
	})
	return files
}

// atomicWriteJSON 目标目录内原子替换 JSON 文件（对齐 store.py:365）。
func atomicWriteJSON(path string, value any) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	// ensure_ascii=False + indent=2 等价：SetEscapeHTML(false) 关闭 <>& 转义，去尾部换行
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	writeErr := encoder.Encode(value)
	if writeErr == nil {
		_, writeErr = tmp.Write(bytes.TrimRight(buffer.Bytes(), "\n"))
	}
	if writeErr == nil {
		writeErr = tmp.Sync()
	}
	closeErr := tmp.Close()
	if writeErr == nil && closeErr == nil {
		if os.Rename(tmpName, path) == nil {
			return
		}
	}
	_ = os.Remove(tmpName)
}

// validateIdentifier 标识校验（对齐 store.py:384）。
func validateIdentifier(value string, pattern *regexp.Regexp, fieldName string) (string, error) {
	if !pattern.MatchString(value) {
		return "", fmt.Errorf("invalid %s", fieldName)
	}
	return value, nil
}

// safeChild 解析子路径并拒绝路径逃逸与逃逸符号链接（对齐 store.py:391）。
func safeChild(root string, parts ...string) (string, error) {
	base, err := resolvePath(root)
	if err != nil {
		return "", err
	}
	candidate, err := resolvePath(filepath.Join(append([]string{base}, parts...)...))
	if err != nil {
		return "", err
	}
	rel, relErr := filepath.Rel(base, candidate)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("storage path escapes flow root")
	}
	return candidate, nil
}

// resolvePath 路径 resolve：绝对化 + 既有前缀符号链接展开（对齐 Python Path.resolve）。
func resolvePath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, evalErr := filepath.EvalSymlinks(absolute)
	if evalErr == nil {
		return resolved, nil
	}
	// 不存在尾段：对最深存在祖先做 EvalSymlinks，剩余段按字面拼接（Python resolve 同语义）
	dir, base := filepath.Split(filepath.Clean(absolute))
	ancestor, ancestorErr := filepath.EvalSymlinks(filepath.Clean(dir))
	if ancestorErr != nil {
		return absolute, nil
	}
	return filepath.Join(ancestor, base), nil
}

// readAckKeys 读确认键集合（对齐 acknowledge/release/is 三方法的共享读取段）。
func readAckKeys(path string) map[string]struct{} {
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]struct{}{}
	}
	var value []any
	if json.Unmarshal(data, &value) != nil {
		return map[string]struct{}{}
	}
	keys := map[string]struct{}{}
	for _, item := range value {
		keys[stringOrEmpty(item)] = struct{}{}
	}
	return keys
}

// sortedAckKeys 键集合排序输出（对齐 sorted(keys)）。
func sortedAckKeys(keys map[string]struct{}) []string {
	items := make([]string, 0, len(keys))
	for key := range keys {
		items = append(items, key)
	}
	sort.Strings(items)
	return items
}

// isAllDigits 全数字判定（vN.json 名解析）。
func isAllDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// versionNumberOf 从路径提取版本号（排序键）。
func versionNumberOf(path string) int {
	name := filepath.Base(path)
	number, _ := strconv.Atoi(name[1 : len(name)-5])
	return number
}

// decodeUTF8Replace 字节→字符串（无效字节以 U+FFFD 替换，对齐 errors="replace"）。
func decodeUTF8Replace(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	return strings.ToValidUTF8(string(data), "\uFFFD")
}
