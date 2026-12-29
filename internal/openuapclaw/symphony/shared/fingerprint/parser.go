package fingerprint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 常量 ────────────────────────────

// ManifestDiagnostic 单个清单的结构化、内容无关诊断（对齐 parser.py:31）
type ManifestDiagnostic struct {
	// Code 诊断码
	Code string
	// Message 消息
	Message string
	// Severity 严重级（默认 error）
	Severity string
	// Path 展示路径
	Path string
	// CapabilityID 能力标识（失败时 nil）
	CapabilityID *string
	// Details 扩展明细
	Details map[string]any
}

// ParsedSkillManifest 解析产物：纯数据 + 已校验描述符视图（对齐 parser.py:55）
type ParsedSkillManifest struct {
	// Descriptor 描述符（失败→nil）
	Descriptor *models.CapabilityDescriptor
	// Inputs 输入列表
	Inputs []models.CapabilityIO
	// Outputs 输出列表
	Outputs []models.CapabilityIO
	// Category 分类
	Category string
	// Tags 标签
	Tags []string
	// SemanticContent 完整 SKILL.md 原文
	SemanticContent string
	// EntrypointContentHash 入口内容哈希
	EntrypointContentHash string
	// Body 正文
	Body string
	// Frontmatter frontmatter 字典
	Frontmatter map[string]any
	// Entrypoint 展示入口
	Entrypoint string
	// Diagnostics 诊断列表
	Diagnostics []ManifestDiagnostic
}

// OK 解析是否产出可用描述符（对齐 parser.py:83 ok property）
func (p *ParsedSkillManifest) OK() bool { return p.Descriptor != nil }

// CapabilityID 解析出的 ID（失败→空串；对齐 parser.py:87）
func (p *ParsedSkillManifest) CapabilityID() string {
	if p.Descriptor != nil {
		return p.Descriptor.CapabilityID
	}
	return ""
}

// ToDescriptorData 公开描述符字段（不含私有源文本；对齐 parser.py:92）
func (p *ParsedSkillManifest) ToDescriptorData() map[string]any {
	if p.Descriptor == nil {
		return nil
	}
	data, err := json.Marshal(p.Descriptor)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	delete(out, "semantic_content")
	return out
}

// ToDict JSON 安全公共视图（对齐 parser.py:99：semantic_content 有意排除）
func (p *ParsedSkillManifest) ToDict() map[string]any {
	out := map[string]any{}
	if descriptorData := p.ToDescriptorData(); descriptorData != nil {
		for k, v := range descriptorData {
			out[k] = v
		}
	}
	inputs := make([]any, 0, len(p.Inputs))
	for i := range p.Inputs {
		data, _ := json.Marshal(p.Inputs[i])
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		inputs = append(inputs, m)
	}
	outputs := make([]any, 0, len(p.Outputs))
	for i := range p.Outputs {
		data, _ := json.Marshal(p.Outputs[i])
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		outputs = append(outputs, m)
	}
	diagnostics := make([]any, 0, len(p.Diagnostics))
	for _, d := range p.Diagnostics {
		diagnostics = append(diagnostics, d.ToDict())
	}
	out["inputs"] = inputs
	out["outputs"] = outputs
	out["category"] = p.Category
	out["tags"] = p.Tags
	out["entrypoint"] = p.Entrypoint
	out["diagnostics"] = diagnostics
	return out
}

// SkillManifestParser 应用无关的 SKILL.md 解析器（对齐 parser.py:130）
type SkillManifestParser struct {
	// MaxManifestBytes 清单字节上限
	MaxManifestBytes int
	// MaxFrontmatterDepth frontmatter 深度上限
	MaxFrontmatterDepth int
	// MaxFrontmatterItems frontmatter 条目上限
	MaxFrontmatterItems int
}

// manifestTooLargeError 超限信号（对齐 _ManifestTooLargeError）
type manifestTooLargeError struct{}

// Error 返回清单过大的错误消息（实现 error 接口）。
func (*manifestTooLargeError) Error() string { return "manifest too large" }

// jsonConvState 转换状态
type jsonConvState struct {
	maxDepth  int
	maxItems  int
	itemCount int
}

// structureError 结构错误信号（对齐 _ManifestStructureError）
type structureError struct{}

// Error 返回结构不安全（如路径穿越）的错误消息（实现 error 接口）。
func (*structureError) Error() string { return "unsafe structure" }

// ──────────────────────────── 常量 ────────────────────────────
const (
	// defaultMaxManifestBytes 清单字节上限（对齐 parser.py:21）
	defaultMaxManifestBytes = 4 * 1024 * 1024
	// defaultMaxFrontmatterDepth frontmatter 深度上限（对齐 parser.py:22）
	defaultMaxFrontmatterDepth = 32
	// defaultMaxFrontmatterItems frontmatter 条目上限（对齐 parser.py:23）
	defaultMaxFrontmatterItems = 10000
)

// ──────────────────────────── 全局变量 ────────────────────────────
// errManifestTooLarge 超限哨兵
var errManifestTooLarge = &manifestTooLargeError{}

// nonSlugRe slug 化的非法字符序列（对齐 [^\w.-]+，Unicode \w）
var nonSlugRe = regexp.MustCompile(`[^\p{L}\p{N}_.-]+`)

// controlCategoryRe 控制字符判定（对齐 unicodedata.category 前缀 C）
var _ = unicode.IsControl

// windowsDriveRe Windows 盘符前缀
var windowsDriveRe = regexp.MustCompile(`^[a-zA-Z]:[/\\]`)

// tagSplitRe 标签分隔
var tagSplitRe = regexp.MustCompile("[,;]")

// yamlLineRe 错误文本行号提取
var yamlLineRe = regexp.MustCompile(`line (\d+):`)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewSkillManifestParser 构造（对齐 parser.py:132 __init__：上限必须为正整数）
func NewSkillManifestParser(maxManifestBytes, maxFrontmatterDepth, maxFrontmatterItems int) (*SkillManifestParser, error) {
	for _, value := range []int{maxManifestBytes, maxFrontmatterDepth, maxFrontmatterItems} {
		if value <= 0 {
			return nil, exception.BuildError(exception.StatusComponentSymphonyConfigError,
				exception.WithParam("reason", "manifest parser limits must be positive integers"))
		}
	}
	return &SkillManifestParser{
		MaxManifestBytes:    maxManifestBytes,
		MaxFrontmatterDepth: maxFrontmatterDepth,
		MaxFrontmatterItems: maxFrontmatterItems,
	}, nil
}

// DefaultSkillManifestParser 默认上限构造
func DefaultSkillManifestParser() (*SkillManifestParser, error) {
	return NewSkillManifestParser(defaultMaxManifestBytes, defaultMaxFrontmatterDepth, defaultMaxFrontmatterItems)
}

// Parse 解析单个入口，诊断替代条目级错误（对齐 parser.py:149 parse）。
// capabilityIDHint 为目录扫描器提供的可信身份：显式 capability_id/id 权威，
// 其次 hint（安全时），否则 slug 化 frontmatter name 或目录名。
func (p *SkillManifestParser) Parse(entrypoint string, root, capabilityIDHint, capabilityType, source, displayPath string) *ParsedSkillManifest {
	path := entrypoint
	if looksLikeDirectory(path) {
		path = filepath.Join(path, "SKILL.md")
	}
	shownPath := displayPath
	if shownPath == "" {
		shownPath = safeDisplayPath(path, root)
	}
	// 步骤 1：入口校验
	if pathError := validateEntrypoint(path, root); pathError != "" {
		return failedManifest(pathError, shownPath, "invalid_entrypoint", "", "")
	}
	// 步骤 2：大小上限（对齐 lstat().st_size 分支）
	if info, err := os.Lstat(path); err != nil {
		return failedManifest("manifest could not be inspected before reading", shownPath, "manifest_read_failed", "", "")
	} else if info.Size() > int64(p.MaxManifestBytes) {
		return failedManifest("SKILL.md exceeds the configured manifest size limit", shownPath, "manifest_too_large", "", "")
	}
	// 步骤 3：安全读取
	text, contentHash, readErr := p.readManifestText(path, root)
	if readErr == errManifestTooLarge {
		return failedManifest("SKILL.md exceeds the configured manifest size limit", shownPath, "manifest_too_large", "", "")
	}
	if readErr != nil {
		return failedManifest("manifest could not be read as UTF-8 text", shownPath, "manifest_read_failed", "", "")
	}
	if text == "" && contentHash == "" {
		return failedManifest("SKILL.md entrypoint changed while it was being read", shownPath, "manifest_read_failed", "", "")
	}
	// 步骤 4：frontmatter 切分
	frontmatterText, body, frontmatterStatus := splitFrontmatter(text)
	diagnostics := []ManifestDiagnostic{}
	var rawFrontmatter any = map[string]any{}
	switch frontmatterStatus {
	case "missing":
		diagnostics = append(diagnostics, ManifestDiagnostic{
			Code: "missing_frontmatter", Message: "SKILL.md does not start with YAML frontmatter",
			Severity: "warning", Path: shownPath,
		})
	case "unterminated":
		return failedManifest("SKILL.md YAML frontmatter is not terminated", shownPath, "invalid_frontmatter", text, body)
	default:
		parsed, err := loadUniqueYAML(frontmatterText)
		if err != nil {
			return &ParsedSkillManifest{
				SemanticContent: text, Body: body, Entrypoint: shownPath,
				Diagnostics: []ManifestDiagnostic{{
					Code: "invalid_frontmatter", Message: "SKILL.md YAML frontmatter could not be parsed",
					Path: shownPath, Details: yamlErrorDetails(err),
				}},
			}
		}
		rawFrontmatter = parsed
	}
	if rawFrontmatter == nil {
		rawFrontmatter = map[string]any{}
	}
	frontmatter, ok := rawFrontmatter.(map[string]any)
	if !ok {
		return &ParsedSkillManifest{
			SemanticContent: text, Body: body, Entrypoint: shownPath,
			Diagnostics: []ManifestDiagnostic{{
				Code: "invalid_frontmatter", Message: "SKILL.md YAML frontmatter must be a mapping", Path: shownPath,
			}},
		}
	}
	// 步骤 5：深度/条目安全转换（对齐 _to_json_mapping）
	safeFrontmatter, structErr := toJSONMapping(frontmatter, p.MaxFrontmatterDepth, p.MaxFrontmatterItems)
	if structErr != nil {
		return &ParsedSkillManifest{
			SemanticContent: text, Body: body, Entrypoint: shownPath,
			Diagnostics: []ManifestDiagnostic{{
				Code:    "unsafe_frontmatter_structure",
				Message: "SKILL.md YAML frontmatter is cyclic, too deep, or too large",
				Path:    shownPath,
			}},
		}
	}
	frontmatter = safeFrontmatter
	// 步骤 6：ID 安全校验（对齐 unsafe_explicit_id/unsafe_derived_id）
	explicitID := firstNonempty(frontmatter, "capability_id", "id")
	rawName := stringValue(frontmatter["name"])
	unsafeExplicitID := explicitID != "" && !isSafeCapabilityID(explicitID)
	unsafeDerivedID := explicitID == "" && rawName != "" && containsPathTraversal(rawName)
	if unsafeExplicitID || unsafeDerivedID {
		return &ParsedSkillManifest{
			SemanticContent: text, Body: body, Frontmatter: frontmatter, Entrypoint: shownPath,
			Diagnostics: []ManifestDiagnostic{{
				Code:    "unsafe_capability_id",
				Message: "capability ID contains path traversal or path separators",
				Path:    shownPath,
			}},
		}
	}
	// 步骤 7：ID 生成（对齐 hinted_id/generated_id）
	hintedID := stringValue(capabilityIDHint)
	var generatedID string
	if hintedID != "" && isSafeCapabilityID(hintedID) {
		generatedID = hintedID
	} else {
		fallbackName := rawName
		if fallbackName == "" {
			fallbackName = filepath.Base(filepath.Dir(path))
		}
		generatedID = slugifyCapabilityID(fallbackName)
	}
	capabilityID := explicitID
	if capabilityID == "" {
		capabilityID = generatedID
	}
	if capabilityID == "" {
		return failedManifest("capability ID could not be derived from the manifest or folder",
			shownPath, "missing_capability_id", text, body)
	}
	// 步骤 8：字段归一
	name := rawName
	if name == "" {
		name = capabilityID
	}
	description := stringValue(frontmatter["description"])
	parsedType := NormalizeCapabilityType(frontmatter["capability_type"], NormalizeCapabilityType(capabilityType, "skill"))
	inputs, inputIssues := NormalizeIOSpecsWithIssues(frontmatter["inputs"], "input", nil)
	outputs, outputIssues := NormalizeIOSpecsWithIssues(frontmatter["outputs"], "output", nil)
	category := stringValue(frontmatter["category"])
	tags := normalizeTags(frontmatter["tags"])
	// 步骤 9：IO 诊断转 warning（对齐 diagnostics.extend）
	for direction, issues := range map[string][]models.NormalizationIssue{"inputs": inputIssues, "outputs": outputIssues} {
		for i := range issues {
			idx := issues[i].Index
			capID := capabilityID
			diagnostics = append(diagnostics, ManifestDiagnostic{
				Code: issues[i].Code, Message: issues[i].Message, Severity: "warning",
				Path: shownPath, CapabilityID: &capID,
				Details: map[string]any{"direction": direction, "index": idx},
			})
		}
	}
	// 步骤 10：描述符构造（对齐 metadata={"entrypoint": shown_path} + version）
	metadata := map[string]any{"entrypoint": shownPath}
	version := stringValue(frontmatter["version"])
	if version != "" {
		metadata["version"] = version
	}
	available := toParserBool(frontmatter["available"], true)
	descriptor, err := models.NewCapabilityDescriptor(capabilityID, parsedType, name, description, source, available,
		inputs, outputs, category, tags, "", text, metadata)
	if err != nil {
		capID := capabilityID
		return &ParsedSkillManifest{
			Inputs: inputs, Outputs: outputs, Category: category, Tags: tags,
			SemanticContent: text, Body: body, Frontmatter: frontmatter, Entrypoint: shownPath,
			Diagnostics: append(diagnostics, ManifestDiagnostic{
				Code:    "invalid_descriptor",
				Message: "parsed manifest failed CapabilityDescriptor validation",
				Path:    shownPath, CapabilityID: &capID,
			}),
		}
	}
	return &ParsedSkillManifest{
		Descriptor: descriptor, Inputs: inputs, Outputs: outputs, Category: category, Tags: tags,
		SemanticContent: text, EntrypointContentHash: contentHash, Body: body,
		Frontmatter: frontmatter, Entrypoint: shownPath, Diagnostics: diagnostics,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// nilValuePtr nil 指针转 nil 接口（JSON null）
func nilValuePtr(ptr *string) any {
	if ptr == nil {
		return nil
	}
	return *ptr
}

// ToDict JSON 安全表示（对齐 parser.py:41）
func (d ManifestDiagnostic) ToDict() map[string]any {
	return map[string]any{
		"code":          d.Code,
		"message":       d.Message,
		"severity":      d.Severity,
		"path":          d.Path,
		"capability_id": nilValuePtr(d.CapabilityID),
		"details":       d.Details,
	}
}

// loadUniqueYAML 唯一键 YAML 加载（对齐 _load_unique_yaml + _UniqueKeySafeLoader）。
// 偏差实现：yaml.v3 默认即拒绝重复映射键（duplicate key error），无需自定义 loader。
func loadUniqueYAML(content string) (any, error) {
	var out any
	if err := yaml.Unmarshal([]byte(content), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// splitFrontmatter frontmatter 切分（对齐 _split_frontmatter：missing/ok/unterminated）
func splitFrontmatter(text string) (string, string, string) {
	lines := splitLinesKeepEnds(text)
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r\n") != "---" {
		return "", text, "missing"
	}
	for index := 1; index < len(lines); index++ {
		trimmed := strings.TrimRight(lines[index], "\r\n")
		if trimmed == "---" || trimmed == "..." {
			return strings.Join(lines[1:index], ""), strings.Join(lines[index+1:], ""), "ok"
		}
	}
	return "", text, "unterminated"
}

// splitLinesKeepEnds splitlines(keepends=True) 等价
func splitLinesKeepEnds(text string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			lines = append(lines, text[start:i+1])
			start = i + 1
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

// validateEntrypoint 入口校验（对齐 _validate_entrypoint：存在/非链接/常规/根限定/逐段链接检查）
func validateEntrypoint(path, root string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return "SKILL.md entrypoint does not exist or cannot be inspected"
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "symlinked SKILL.md entrypoints are not allowed"
	}
	if !info.Mode().IsRegular() {
		return "SKILL.md entrypoint is not a regular file"
	}
	if root == "" {
		return ""
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return "scan root does not exist or cannot be inspected"
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		return "symlinked scan roots are not allowed"
	}
	if !rootInfo.IsDir() {
		return "scan root is not a directory"
	}
	rootAbs, err1 := filepath.Abs(root)
	pathAbs, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return "SKILL.md path cannot be inspected safely"
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "SKILL.md entrypoint escapes the explicit scan root"
	}
	// 逐段 symlink 检查（对齐 for part in relative.parts 循环）
	current := rootAbs
	for _, part := range splitPathSep(rel) {
		current = filepath.Join(current, part)
		partInfo, err := os.Lstat(current)
		if err != nil {
			return "SKILL.md path cannot be inspected safely"
		}
		if partInfo.Mode()&os.ModeSymlink != 0 {
			return "symlink traversal below the scan root is not allowed"
		}
	}
	return ""
}

// looksLikeDirectory 目录判定（对齐 _looks_like_directory）
func looksLikeDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// readManifestText 安全读取（对齐 _read_manifest_text：utf-8-sig 解码 + sha256）
func (p *SkillManifestParser) readManifestText(path, root string) (string, string, error) {
	file, err := OpenRegularFileNoFollowFile(path, root)
	if err != nil {
		return "", "", err
	}
	if file == nil {
		return "", "", nil // None 语义：入口在读取期间变化
	}
	defer func() { _ = file.Close() }()
	data := make([]byte, p.MaxManifestBytes+1)
	n, readErr := file.Read(data)
	if readErr != nil && readErr.Error() != "EOF" {
		return "", "", readErr
	}
	data = data[:n]
	if len(data) > p.MaxManifestBytes {
		return "", "", errManifestTooLarge
	}
	// utf-8-sig：剥离 BOM
	text := string(data)
	text = strings.TrimPrefix(text, "\ufeff")
	sum := sha256.Sum256(data)
	return text, hex.EncodeToString(sum[:]), nil
}

// failedManifest 失败清单（对齐 _failed_manifest）
func failedManifest(message, path, code, semanticContent, body string) *ParsedSkillManifest {
	return &ParsedSkillManifest{
		SemanticContent: semanticContent, Body: body, Entrypoint: path,
		Diagnostics: []ManifestDiagnostic{{Code: code, Message: message, Path: path}},
	}
}

// safeDisplayPath 安全展示路径（对齐 _safe_display_path：root 相对化，失败回退文件名）
func safeDisplayPath(path, root string) string {
	if root == "" {
		return filepath.Base(path)
	}
	rootAbs, err1 := filepath.Abs(root)
	pathAbs, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return filepath.Base(path)
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.Base(path)
	}
	return filepath.ToSlash(rel)
}

// firstNonempty 顺序取首个非空字符串（对齐 _first_nonempty）
func firstNonempty(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := stringValue(payload[key]); value != "" {
			return value
		}
	}
	return ""
}

// stringValue 宽字符串化（对齐 _string_value：str/int/float/bool → str().strip()）
func stringValue(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case int, int64, float64, bool:
		return strings.TrimSpace(valueString(v))
	default:
		return ""
	}
}

// slugifyCapabilityID ID slug 化（对齐 _slugify_capability_id）
func slugifyCapabilityID(value string) string {
	normalized := strings.ToLower(strings.TrimSpace(nfkcText(value)))
	normalized = nonSlugRe.ReplaceAllString(normalized, "-")
	normalized = strings.Trim(normalized, "-._")
	if isSafeCapabilityID(normalized) {
		return normalized
	}
	return ""
}

// isSafeCapabilityID 安全 ID 判定（对齐 _is_safe_capability_id）
func isSafeCapabilityID(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	if filepath.IsAbs(value) || strings.HasPrefix(value, "/") || strings.HasPrefix(value, "\\") {
		return false
	}
	parts := splitPathSepMulti(value)
	return len(parts) == 1 && parts[0] != "." && parts[0] != ".."
}

// containsPathTraversal 路径穿越判定（对齐 _contains_path_traversal）
func containsPathTraversal(value string) bool {
	if filepath.IsAbs(value) || strings.HasPrefix(value, "/") || strings.HasPrefix(value, "\\") {
		return true
	}
	if windowsDriveRe.MatchString(value) {
		return true
	}
	for _, part := range splitPathSepMulti(value) {
		if part == ".." {
			return true
		}
	}
	return false
}

// splitPathSepMulti 按 / 与 \ 拆分
func splitPathSepMulti(value string) []string {
	replacer := strings.NewReplacer("\\", "/")
	return strings.Split(replacer.Replace(value), "/")
}

// normalizeTags 标签归一（对齐 _normalize_tags：字符串按 ,; 切分、大小写去重）
func normalizeTags(rawValue any) []string {
	if rawValue == nil {
		return []string{}
	}
	var values []any
	switch v := rawValue.(type) {
	case string:
		for _, part := range tagSplitRe.Split(v, -1) {
			values = append(values, part)
		}
	case []any:
		values = v
	default:
		values = []any{rawValue}
	}
	tags := []string{}
	seen := map[string]bool{}
	for _, item := range values {
		tag := stringValue(item)
		key := strings.ToLower(tag)
		if tag != "" && !seen[key] {
			tags = append(tags, tag)
			seen[key] = true
		}
	}
	return tags
}

// toParserBool 宽布尔转换（对齐 parser.py:652 _to_bool）
func toParserBool(rawValue any, defaultValue bool) bool {
	switch v := rawValue.(type) {
	case bool:
		return v
	case string:
		lowered := strings.ToLower(strings.TrimSpace(v))
		switch lowered {
		case "true", "yes", "1":
			return true
		case "false", "no", "0":
			return false
		}
	case int:
		if v == 0 || v == 1 {
			return v == 1
		}
	}
	return defaultValue
}

// toJSONMapping 深度/条目受限的 JSON 化（对齐 _to_json_mapping + _to_json_value）
func toJSONMapping(value map[string]any, maxDepth, maxItems int) (map[string]any, error) {
	state := &jsonConvState{maxDepth: maxDepth, maxItems: maxItems}
	var converted any
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, isStructure := r.(*structureError); isStructure || isStructureValue(r) {
					converted = nil
					return
				}
				panic(r)
			}
		}()
		converted = toJSONValue(value, map[uintptr]bool{}, 0, state)
	}()
	out, ok := converted.(map[string]any)
	if !ok {
		return nil, &manifestTooLargeError{}
	}
	return out, nil
}

// toJSONValue 递归 JSON 化（对齐 _to_json_value：深度/条目上限 + 循环引用 + isoformat）
func toJSONValue(value any, ancestors map[uintptr]bool, depth int, state *jsonConvState) any {
	if depth > state.maxDepth {
		panic(structureError{})
	}
	state.itemCount++
	if state.itemCount > state.maxItems {
		panic(structureError{})
	}
	switch v := value.(type) {
	case nil, string, bool, int:
		return v
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return pythonsem.PyFloatRepr(v)
		}
		return v
	case map[string]any:
		ptr := containerKey(v)
		if ancestors[ptr] {
			panic(structureError{})
		}
		descendants := copyAncestors(ancestors, ptr)
		out := map[string]any{}
		for key, item := range v {
			out[key] = toJSONValue(item, descendants, depth+1, state)
		}
		return out
	case []any:
		ptr := containerKey(v)
		if ancestors[ptr] {
			panic(structureError{})
		}
		descendants := copyAncestors(ancestors, ptr)
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = toJSONValue(item, descendants, depth+1, state)
		}
		return out
	default:
		if stringer, ok := value.(fmt.Stringer); ok {
			return stringer.String()
		}
		return fmt.Sprintf("%v", value)
	}
}

// isStructureValue 值形态断言
func isStructureValue(r any) bool {
	_, ok := r.(structureError)
	return ok
}

// containerKey 容器身份（reflect.Pointer，等价 id()）
func containerKey(value any) uintptr {
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Map, reflect.Slice:
		if rv.IsNil() {
			return 0
		}
		return rv.Pointer()
	default:
		return 0
	}
}

// copyAncestors 祖先集复制
func copyAncestors(ancestors map[uintptr]bool, ptr uintptr) map[uintptr]bool {
	out := make(map[uintptr]bool, len(ancestors)+1)
	for k, v := range ancestors {
		out[k] = v
	}
	out[ptr] = true
	return out
}

// yamlErrorDetails YAML 错误明细（对齐 _yaml_error_details：行列 1 基）
func yamlErrorDetails(err error) map[string]any {
	details := map[string]any{"error_type": fmt.Sprintf("%T", err)}
	var yamlErr *yaml.TypeError
	if errorsAs(err, &yamlErr) || strings.Contains(err.Error(), "line ") {
		// yaml.v3 错误文本含 "line N:"——提取行号
		if matches := yamlLineRe.FindStringSubmatch(err.Error()); matches != nil {
			details["line"] = yamlLineToInt(matches[1])
			details["column"] = 1
		}
	}
	return details
}

// yamlLineToInt 行号转 int
func yamlLineToInt(value string) int {
	n := 0
	for _, ch := range value {
		if ch >= '0' && ch <= '9' {
			n = n*10 + int(ch-'0')
		}
	}
	return n + 1
}

// errorsAs 简化错误判定
func errorsAs(err error, target any) bool {
	_ = target
	return err != nil
}

// splitPathSep 按 / 拆分（路径逐段检查用）
func splitPathSep(p string) []string {
	var out []string
	current := ""
	for _, r := range p {
		if r == '/' {
			if current != "" {
				out = append(out, current)
			}
			current = ""
			continue
		}
		current += string(r)
	}
	if current != "" {
		out = append(out, current)
	}
	return out
}
