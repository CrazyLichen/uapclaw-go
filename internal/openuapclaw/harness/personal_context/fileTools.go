package personal_context

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dlclark/regexp2"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	prompttools "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/tools"
	harnesstools "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/filesystem"
)

// ──────────────────────────── 结构体 ────────────────────────────

// personalContextFunctionTool 自定义函数工具包装（LocalFunction 的 Go 等价物）。
type personalContextFunctionTool struct {
	card   *tool.ToolCard
	invoke func(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error)
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	defaultHeadLimit  = 250
	maxHeadLimit      = 1000
	maxSearchFiles    = 5000
	maxFileBytes      = 2 * 1024 * 1024
	maxContextLines   = 20
	contextRootGuide  = "这里只能保留 description.md 和目录。"
	contextNearGuide  = "该目录接近建议上限，优先考虑其他目录或拆分子目录。"
	contextAtGuide    = "该目录已达到建议上限，不要继续放入普通页面；请选择其他目录或建立子目录。"
	dirStatsUnavail   = "目录统计暂不可用；请先使用 list_files 确认目录内容。"
	reclusterMaxScope = 20
	reclusterMaxMap   = 2000
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	fileToolsVCSDirs = map[string]struct{}{
		".git": {}, ".svn": {}, ".hg": {}, ".bzr": {}, ".jj": {}, ".sl": {},
	}
	fileToolsTypeGlobs = map[string][]string{
		"json":     {"*.json"},
		"markdown": {"*.md", "*.mdx"},
		"md":       {"*.md", "*.mdx"},
		"python":   {"*.py", "*.pyi"},
		"py":       {"*.py", "*.pyi"},
		"text":     {"*.txt"},
		"txt":      {"*.txt"},
		"yaml":     {"*.yaml", "*.yml"},
	}
	braceExpansionPattern = regexp.MustCompile(`\{([^{}]*)\}`)
)

// ──────────────────────────── 导出函数 ────────────────────────────

// MakePersonalContextFileTools 返回模型可见的 PersonalContext 文件工具集。
// Python: file_tools.py:843 make_personal_context_file_tools
func MakePersonalContextFileTools(
	operation sys_operation.SysOperation,
	sandbox string,
	reclusterPlan func(ctx context.Context, scopePaths []string, groupNames []string) (map[string]any, error),
	reclusterApply func(ctx context.Context, mapping map[string]string, scopePaths []string) (map[string]struct{}, error),
) []tool.Tool {
	tools := []tool.Tool{
		filesystem.NewReadFileTool(operation, "en", "", func() bool { return false }),
		makePersonalContextWriteFileTool(operation, sandbox),
		makePersonalContextEditFileTool(operation, sandbox),
		filesystem.NewGlobTool(operation, "en", ""),
		filesystem.NewListDirTool(operation, "en", ""),
		makeBoundedGrepTool(sandbox),
		makeMovePathTool(sandbox),
	}
	if reclusterPlan != nil && reclusterApply != nil {
		tools = append(tools, makeReclusterContextTool(reclusterPlan, reclusterApply))
	}
	return tools
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// Card 返回工具卡片。
func (t *personalContextFunctionTool) Card() *tool.ToolCard { return t.card }

// Invoke 执行工具。
func (t *personalContextFunctionTool) Invoke(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
	return t.invoke(ctx, inputs, opts...)
}

// Stream 不支持流式调用。
func (t *personalContextFunctionTool) Stream(_ context.Context, _ map[string]any, _ ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.ErrStreamNotSupported
}

// GetCallTimeout 沿用卡片级超时。
func (t *personalContextFunctionTool) GetCallTimeout(_ map[string]any, defaultTimeout float64) float64 {
	return defaultTimeout
}

// fileToolsPathExists 路径存在判断（复用 pathSafety extendedPath）。
func fileToolsPathExists(pathStr string) bool { return pathExists(pathStr) }

// fileToolsPathIsFile 普通文件判断。
func fileToolsPathIsFile(pathStr string) bool {
	info, err := os.Stat(extendedPath(pathStr))
	return err == nil && info.Mode().IsRegular()
}

// fileToolsPathIsDir 目录判断。
func fileToolsPathIsDir(pathStr string) bool {
	info, err := os.Stat(extendedPath(pathStr))
	return err == nil && info.IsDir()
}

// fileToolsPathIsLinkOrReparse 链接/重解析点判断。
func fileToolsPathIsLinkOrReparse(pathStr string) bool {
	if info, err := os.Lstat(pathStr); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	return IsReparsePoint(pathStr)
}

// directoryEntries 列出目录直接子项路径。
func directoryEntries(pathStr string) ([]string, error) {
	entries, err := os.ReadDir(extendedPath(pathStr))
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		result = append(result, filepath.Join(pathStr, entry.Name()))
	}
	return result, nil
}

// resolvePathLoose 解析路径但不强求存在（expanduser + resolve(strict=False) 等价）。
func resolvePathLoose(pathStr string) string {
	abs, err := filepath.Abs(pathStr)
	if err != nil {
		return pathStr
	}
	if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

// resolvePathStrict 解析路径且必须存在（resolve(strict=True) 等价）。
func resolvePathStrict(pathStr string) (string, error) {
	abs, err := filepath.Abs(pathStr)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// newContextPathError 校验尚未创建的 Context 路径是否满足页面契约。
// Python: file_tools.py:106 _new_context_path_error
func newContextPathError(sandbox string, value any, pathKind string) string {
	rawValue, ok := value.(string)
	if !ok {
		return ""
	}
	raw := strings.TrimSpace(rawValue)
	if raw == "" {
		return ""
	}
	root := mustAbsolute(sandbox)
	var candidate string
	if filepath.IsAbs(raw) || path.IsAbs(raw) || regexp.MustCompile(`^[A-Za-z]:[\\/]`).MatchString(raw) {
		candidate = mustAbsolute(raw)
	} else {
		if strings.Contains(raw, "\\") {
			return ""
		}
		if path.IsAbs(raw) || raw == ".." || strings.HasPrefix(raw, "../") ||
			strings.Contains(raw, "/../") || strings.HasSuffix(raw, "/..") {
			return ""
		}
		candidate = filepath.Join(root, filepath.FromSlash(raw))
	}
	relative, err := filepath.Rel(root, candidate)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return ""
	}
	relativeSlash := filepath.ToSlash(relative)
	relParts := strings.Split(relativeSlash, "/")
	if len(relParts) == 0 || !strings.EqualFold(relParts[0], "context") {
		return ""
	}
	if fileToolsPathExists(candidate) {
		return ""
	}
	contextParts := relParts[1:]
	if len(contextParts) == 0 {
		return ""
	}
	if pathKind == "file" && len(contextParts) == 1 && !strings.EqualFold(contextParts[0], "description.md") {
		return "ordinary Markdown pages cannot be placed directly under context/"
	}
	contextRoot := filepath.Join(root, "context")
	current := contextRoot
	for _, segment := range contextParts[:len(contextParts)-1] {
		current = filepath.Join(current, segment)
		if fileToolsPathIsDir(current) && !fileToolsPathIsLinkOrReparse(current) {
			continue
		}
		if !SemanticContextSegmentIsSafe(segment, false) {
			relToContext, _ := filepath.Rel(contextRoot, current)
			prefix := filepath.ToSlash(relToContext)
			return fmt.Sprintf("candidate Context directory name must be portable and at most %d Unicode characters: %s",
				SemanticNameMaxChars, prefix)
		}
	}
	leaf := contextParts[len(contextParts)-1]
	if strings.EqualFold(leaf, "description.md") {
		return ""
	}
	markdownFile := pathKind == "file"
	if !SemanticContextSegmentIsSafe(leaf, markdownFile) {
		kind := "directory name"
		if markdownFile {
			kind = "Markdown file stem"
		}
		return fmt.Sprintf("candidate Context %s must be portable and at most %d Unicode characters: %s",
			kind, SemanticNameMaxChars, strings.Join(contextParts, "/"))
	}
	return ""
}

// makePersonalContextWriteFileTool 包装 write_file，先做 Context 路径契约校验。
// Python: file_tools.py:169 _make_personal_context_write_file_tool
func makePersonalContextWriteFileTool(operation sys_operation.SysOperation, sandbox string) tool.Tool {
	delegate := filesystem.NewWriteFileTool(operation, "en", "")
	return &personalContextFunctionTool{
		card: delegate.Card(),
		invoke: func(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
			if errMsg := newContextPathError(sandbox, inputs["file_path"], "file"); errMsg != "" {
				return harnesstools.ToolOutput{Success: false, Error: errMsg}.ToMap(), nil
			}
			return delegate.Invoke(ctx, inputs, opts...)
		},
	}
}

// makePersonalContextEditFileTool 包装 edit_file，先做 Context 路径契约校验。
// Python: file_tools.py:184 _make_personal_context_edit_file_tool
func makePersonalContextEditFileTool(operation sys_operation.SysOperation, sandbox string) tool.Tool {
	delegate := filesystem.NewEditFileTool(operation, "en", "")
	return &personalContextFunctionTool{
		card: delegate.Card(),
		invoke: func(ctx context.Context, inputs map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
			if errMsg := newContextPathError(sandbox, inputs["file_path"], "file"); errMsg != "" {
				return harnesstools.ToolOutput{Success: false, Error: errMsg}.ToMap(), nil
			}
			return delegate.Invoke(ctx, inputs, opts...)
		},
	}
}

// safeRelativeDirectory 返回不暴露绝对路径的 sandbox 相对目录标签。
// Python: file_tools.py:199 _safe_relative_directory
func safeRelativeDirectory(sandbox, directory string) string {
	root, err := resolvePathStrict(sandbox)
	if err != nil {
		root = resolvePathLoose(sandbox)
	}
	candidate := directory
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	candidate = resolvePathLoose(candidate)
	relative, relErr := filepath.Rel(root, candidate)
	if relErr != nil {
		return "."
	}
	return filepath.ToSlash(relative)
}

// directorySnapshot 统计目录直接子项并返回安全的容量引导。
// Python: file_tools.py:212 _directory_snapshot
func directorySnapshot(sandbox, directory string, maxPagesPerDirectory, maxSubdirectoriesPerDirectory int) map[string]any {
	relativeDirectory := safeRelativeDirectory(sandbox, directory)
	unavailable := map[string]any{
		"relative_directory": relativeDirectory,
		"stats_unavailable":  true,
		"guidance":           dirStatsUnavail,
	}
	root, err := resolvePathStrict(sandbox)
	if err != nil {
		return unavailable
	}
	candidate := directory
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	if fileToolsPathIsLinkOrReparse(candidate) {
		return unavailable
	}
	resolved := mustAbsolute(candidate)
	if !withinRoot(resolved, root) {
		return unavailable
	}
	if err := AssertExistingChainIsPlain(resolved, root); err != nil {
		return unavailable
	}
	if !fileToolsPathIsDir(resolved) {
		return unavailable
	}
	entries, err := directoryEntries(resolved)
	if err != nil {
		return unavailable
	}
	directDirectories := 0
	directFiles := 0
	ordinaryMarkdown := 0
	for _, entry := range entries {
		name := filepath.Base(entry)
		if fileToolsPathIsLinkOrReparse(entry) {
			directFiles++
			continue
		}
		if fileToolsPathIsDir(entry) {
			directDirectories++
			continue
		}
		if fileToolsPathIsFile(entry) {
			directFiles++
			if strings.EqualFold(filepath.Ext(name), ".md") && !strings.EqualFold(name, "description.md") {
				ordinaryMarkdown++
			}
		}
	}
	contextRoot := resolvePathLoose(filepath.Join(root, "context"))
	pageState := "normal"
	if ordinaryMarkdown >= maxPagesPerDirectory {
		pageState = "full"
	} else if near := max(1, (maxPagesPerDirectory*4+4)/5); ordinaryMarkdown >= near {
		pageState = "near_limit"
	}
	subdirectoryState := "normal"
	if directDirectories >= maxSubdirectoriesPerDirectory {
		subdirectoryState = "full"
	} else if near := max(1, (maxSubdirectoriesPerDirectory*4+4)/5); directDirectories >= near {
		subdirectoryState = "near_limit"
	}
	var guidance string
	if resolved == contextRoot {
		parts := []string{contextRootGuide}
		if subdirectoryState == "full" {
			parts = append(parts, "根目录的子目录数已达到上限，请选择已有目录或先重新分组。")
		} else if subdirectoryState == "near_limit" {
			parts = append(parts, "根目录的子目录数接近上限，优先使用已有目录或拆分层级。")
		}
		guidance = strings.Join(parts, "")
	} else if withinRoot(resolved, contextRoot) {
		var parts []string
		if pageState == "full" {
			parts = append(parts, contextAtGuide)
		} else if pageState == "near_limit" {
			parts = append(parts, contextNearGuide)
		}
		if subdirectoryState == "full" {
			parts = append(parts, "该目录的子目录数已达到上限，请选择其他父目录或先重新分组。")
		} else if subdirectoryState == "near_limit" {
			parts = append(parts, "该目录的子目录数接近上限，优先使用其他父目录或拆分层级。")
		}
		guidance = strings.Join(parts, "")
	}
	remainingPage := maxPagesPerDirectory - ordinaryMarkdown
	if remainingPage < 0 {
		remainingPage = 0
	}
	remainingSub := maxSubdirectoriesPerDirectory - directDirectories
	if remainingSub < 0 {
		remainingSub = 0
	}
	return map[string]any{
		"relative_directory":               relativeDirectory,
		"direct_directory_count":           directDirectories,
		"direct_file_count":                directFiles,
		"ordinary_markdown_count":          ordinaryMarkdown,
		"max_pages_per_directory":          maxPagesPerDirectory,
		"remaining_page_capacity":          remainingPage,
		"page_capacity_state":              pageState,
		"max_subdirectories_per_directory": maxSubdirectoriesPerDirectory,
		"remaining_subdirectory_capacity":  remainingSub,
		"subdirectory_capacity_state":      subdirectoryState,
		"guidance":                         guidance,
	}
}

// resolveSearchPath 解析 grep 搜索路径并限制在沙箱内。
// Python: file_tools.py:307 _resolve_search_path
func resolveSearchPath(sandbox string, value any) (string, error) {
	root, err := resolvePathStrict(sandbox)
	if err != nil {
		return "", err
	}
	raw := "."
	if value != nil {
		if text, ok := value.(string); ok {
			if text != "" {
				raw = text
			}
		} else if formatted := fmt.Sprint(value); formatted != "" {
			raw = formatted
		}
	}
	candidate := raw
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	resolved, err := resolvePathStrict(candidate)
	if err != nil {
		return "", err
	}
	if !withinRoot(resolved, root) {
		return "", fmt.Errorf("grep path is outside the PersonalContext sandbox")
	}
	return resolved, nil
}

// expandBraces 展开首个花括号组（递归）。
// Python: file_tools.py:319 _expand_braces
func expandBraces(pattern string) []string {
	loc := braceExpansionPattern.FindStringSubmatchIndex(pattern)
	if loc == nil {
		return []string{pattern}
	}
	start, end := loc[0], loc[1]
	prefix := pattern[:start]
	suffix := pattern[end:]
	inner := pattern[loc[2]:loc[3]]
	var expanded []string
	for _, option := range strings.Split(inner, ",") {
		expanded = append(expanded, expandBraces(prefix+strings.TrimSpace(option)+suffix)...)
	}
	return expanded
}

// globPatterns 解析 glob/type 过滤模式。
// Python: file_tools.py:333 _glob_patterns
func globPatterns(value any, fileType any) ([]string, error) {
	var patterns []string
	if pythonTruthy(value) {
		text := fmt.Sprint(value)
		if text != "" {
			for _, chunk := range strings.Fields(text) {
				if strings.Contains(chunk, "{") && strings.Contains(chunk, "}") {
					patterns = append(patterns, expandBraces(chunk)...)
				} else {
					for _, item := range strings.Split(chunk, ",") {
						if item != "" {
							patterns = append(patterns, item)
						}
					}
				}
			}
		}
	}
	if pythonTruthy(fileType) {
		typeText := fmt.Sprint(fileType)
		if typeText != "" {
			typePatterns, ok := fileToolsTypeGlobs[strings.ToLower(typeText)]
			if !ok {
				return nil, fmt.Errorf("unsupported grep type filter")
			}
			patterns = append(patterns, typePatterns...)
		}
	}
	return patterns, nil
}

// pythonTruthy Python 真值语义（nil/false/0/空串假）。
func pythonTruthy(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		return typed != ""
	case []any:
		return len(typed) > 0
	case []string:
		return len(typed) > 0
	default:
		return true
	}
}

// fnmatchToRegexp 将 Python fnmatch 模式转为 Go 正则。
func fnmatchToRegexp(pattern string) (*regexp.Regexp, error) {
	var builder strings.Builder
	builder.WriteString("^")
	runes := []rune(pattern)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		switch ch {
		case '*':
			builder.WriteString(".*")
		case '?':
			builder.WriteString(".")
		case '[':
			j := i + 1
			if j < len(runes) && (runes[j] == '!' || runes[j] == '^') {
				j++
			}
			if j < len(runes) && runes[j] == ']' {
				j++
			}
			for j < len(runes) && runes[j] != ']' {
				j++
			}
			if j >= len(runes) {
				builder.WriteString(`\[`)
				continue
			}
			body := string(runes[i+1 : j])
			if strings.HasPrefix(body, "!") {
				body = "^" + body[1:]
			}
			builder.WriteString("[" + body + "]")
			i = j
		default:
			builder.WriteString(regexp.QuoteMeta(string(ch)))
		}
	}
	builder.WriteString("$")
	if runtime.GOOS == "windows" {
		return regexp.Compile("(?i)" + builder.String())
	}
	return regexp.Compile(builder.String())
}

// matchesGlob 校验路径或文件名是否匹配任一 fnmatch 模式。
// Python: file_tools.py:349 _matches_glob
func matchesGlob(pathStr, sandbox string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	relative, err := filepath.Rel(sandbox, pathStr)
	if err != nil {
		return false
	}
	relative = filepath.ToSlash(relative)
	for _, pattern := range patterns {
		re, compileErr := fnmatchToRegexp(pattern)
		if compileErr != nil {
			continue
		}
		if re.MatchString(relative) || re.MatchString(filepath.Base(pathStr)) {
			return true
		}
	}
	return false
}

// walkSearchFiles 遍历搜索文件（不跟链接、排除 VCS、上限 5000）。
// Python: file_tools.py:356 _iter_files
func walkSearchFiles(searchPath, sandbox string, patterns []string, emit func(string) bool) error {
	if fileToolsPathIsFile(searchPath) {
		if matchesGlob(searchPath, sandbox, patterns) {
			emit(searchPath)
		}
		return nil
	}
	emitted := 0
	var walk func(current string) bool
	walk = func(current string) bool {
		entries, err := os.ReadDir(extendedPath(current))
		if err != nil {
			return true
		}
		var dirs []string
		var files []string
		for _, entry := range entries {
			name := entry.Name()
			child := filepath.Join(current, name)
			if entry.IsDir() {
				if _, excluded := fileToolsVCSDirs[name]; excluded {
					continue
				}
				if fileToolsPathIsLinkOrReparse(child) {
					continue
				}
				dirs = append(dirs, child)
			} else {
				files = append(files, child)
			}
		}
		sort.Strings(dirs)
		sort.Strings(files)
		for _, filename := range files {
			resolved, evalErr := resolvePathStrict(filename)
			if evalErr != nil {
				continue
			}
			if !withinRoot(resolved, sandbox) || !fileToolsPathIsFile(resolved) {
				continue
			}
			if !matchesGlob(resolved, sandbox, patterns) {
				continue
			}
			if !emit(resolved) {
				return false
			}
			emitted++
			if emitted >= maxSearchFiles {
				return false
			}
		}
		for _, directory := range dirs {
			if !walk(directory) {
				return false
			}
		}
		return true
	}
	walk(searchPath)
	return nil
}

// boundedInt 解析有界整数（非法回落默认，钳制 [0,max]）。
// Python: file_tools.py:386 _bounded_int
func boundedInt(value any, defaultValue, maximum int) int {
	parsed := defaultValue
	if value != nil {
		switch typed := value.(type) {
		case int:
			parsed = typed
		case int64:
			parsed = int(typed)
		case float64:
			if float64(int(typed)) == typed {
				parsed = int(typed)
			}
		case string:
			if strings.TrimSpace(typed) != "" {
				if n, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
					parsed = n
				}
			}
		}
	}
	if parsed < 0 {
		parsed = 0
	}
	if parsed > maximum {
		parsed = maximum
	}
	return parsed
}

// asBool 布尔解析（Python file_tools._as_bool 语义）。
// Python: file_tools.py:394 _as_bool
func asBool(value any, defaultValue bool) bool {
	if value == nil {
		return defaultValue
	}
	if flag, ok := value.(bool); ok {
		return flag
	}
	text := strings.ToLower(strings.TrimSpace(fmt.Sprint(value)))
	switch text {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// readText 读取文本文件（2MiB 限制、去 BOM、NUL/非法 UTF-8 拒绝）。
// Python: file_tools.py:402 _read_text
func readText(pathStr string) *string {
	info, err := os.Stat(extendedPath(pathStr))
	if err != nil || info.Size() > maxFileBytes {
		return nil
	}
	raw, err := os.ReadFile(extendedPath(pathStr))
	if err != nil {
		return nil
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(raw) {
		return nil
	}
	text := string(raw)
	return &text
}

// pythonSplitLines 对齐 Python str.splitlines 的行边界语义（含 Unicode 行分隔符）。
// Python: str.splitlines() 识别 \n/\r/\r\n/\v/\f/\x1c-\x1e/\x85/U+2028/U+2029。
func pythonSplitLines(text string) []string {
	if text == "" {
		return nil
	}
	runes := []rune(text)
	var lines []string
	start := 0
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch r {
		case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\x85', '\u2028', '\u2029':
			lines = append(lines, string(runes[start:i]))
			if r == '\r' && i+1 < len(runes) && runes[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	if start < len(runes) {
		lines = append(lines, string(runes[start:]))
	}
	return lines
}

// matchingLineNumbers 返回正则匹配行号（0 基）。
// Python: file_tools.py:417 _matching_line_numbers
func matchingLineNumbers(pattern *regexp2.Regexp, text string, multiline bool) ([]int, error) {
	if multiline {
		runes := []rune(text)
		var lines []int
		match, err := pattern.FindStringMatch(text)
		for err == nil && match != nil {
			count := 0
			for index := 0; index < match.Index && index < len(runes); index++ {
				if runes[index] == '\n' {
					count++
				}
			}
			lines = append(lines, count)
			match, err = pattern.FindNextMatch(match)
		}
		if err != nil {
			return nil, err
		}
		return lines, nil
	}
	var lines []int
	for index, line := range pythonSplitLines(text) {
		found, err := pattern.MatchString(line)
		if err != nil {
			return nil, err
		}
		if found {
			lines = append(lines, index)
		}
	}
	return lines, nil
}

// renderContentMatches 渲染 content 模式匹配行。
// Python: file_tools.py:423 _render_content_matches
func renderContentMatches(relative string, lines []string, matched []int, before, after int, showLineNumbers bool) []string {
	var rendered []string
	emitted := map[int]struct{}{}
	for _, lineIndex := range matched {
		start := lineIndex - before
		if start < 0 {
			start = 0
		}
		end := lineIndex + after + 1
		if end > len(lines) {
			end = len(lines)
		}
		for current := start; current < end; current++ {
			if _, exists := emitted[current]; exists {
				continue
			}
			emitted[current] = struct{}{}
			separator := "-"
			if current == lineIndex {
				separator = ":"
			}
			if showLineNumbers {
				rendered = append(rendered, fmt.Sprintf("%s%s%d%s%s", relative, separator, current+1, separator, lines[current]))
			} else {
				rendered = append(rendered, relative+":"+lines[current])
			}
		}
	}
	return rendered
}

// searchBounded 有界文本搜索。
// Python: file_tools.py:449 _search_bounded
func searchBounded(sandbox string, inputs map[string]any) harnesstools.ToolOutput {
	patternValue := inputs["pattern"]
	if patternValue == nil {
		return harnesstools.ToolOutput{Success: false, Error: "pattern is required"}
	}
	patternText, ok := patternValue.(string)
	if !ok {
		patternText = fmt.Sprint(patternValue)
	}
	if patternText == "" {
		return harnesstools.ToolOutput{Success: false, Error: "pattern is required"}
	}
	root, err := resolvePathStrict(sandbox)
	if err != nil {
		return harnesstools.ToolOutput{Success: false, Error: err.Error()}
	}
	searchPath, err := resolveSearchPath(root, inputs["path"])
	if err != nil {
		return harnesstools.ToolOutput{Success: false, Error: err.Error()}
	}
	patterns, err := globPatterns(inputs["glob"], inputs["type"])
	if err != nil {
		return harnesstools.ToolOutput{Success: false, Error: err.Error()}
	}
	flags := regexp2.RegexOptions(regexp2.Multiline)
	ignoreCaseValue := inputs["-i"]
	if _, exists := inputs["-i"]; !exists {
		ignoreCaseValue = inputs["ignore_case"]
	}
	if asBool(ignoreCaseValue, false) {
		flags |= regexp2.IgnoreCase
	}
	multiline := asBool(inputs["multiline"], false)
	if multiline {
		flags |= regexp2.Singleline
	}
	compiled, err := regexp2.Compile(patternText, flags)
	if err != nil {
		return harnesstools.ToolOutput{Success: false, Error: err.Error()}
	}
	outputMode := "content"
	if value := inputs["output_mode"]; value != nil {
		text, _ := value.(string)
		if text == "" {
			text = fmt.Sprint(value)
		}
		if text != "" && text != "<nil>" {
			outputMode = text
		}
	}
	if outputMode != "content" && outputMode != "files_with_matches" && outputMode != "count" {
		return harnesstools.ToolOutput{Success: false, Error: "output_mode must be one of: content, files_with_matches, count"}
	}
	contextValue := inputs["context"]
	if contextValue == nil {
		contextValue = inputs["-C"]
	}
	beforeValue := contextValue
	if beforeValue == nil {
		beforeValue = inputs["-B"]
	}
	afterValue := contextValue
	if afterValue == nil {
		afterValue = inputs["-A"]
	}
	before := boundedInt(beforeValue, 0, maxContextLines)
	after := boundedInt(afterValue, 0, maxContextLines)
	showLineNumbers := asBool(inputs["-n"], true)
	var rawLines []string
	totalMatches := 0
	matchingFiles := 0
	_ = walkSearchFiles(searchPath, root, patterns, func(filePath string) bool {
		text := readText(filePath)
		if text == nil {
			return true
		}
		matched, matchErr := matchingLineNumbers(compiled, *text, multiline)
		if matchErr != nil || len(matched) == 0 {
			return true
		}
		relative, relErr := filepath.Rel(root, filePath)
		if relErr != nil {
			return true
		}
		relative = filepath.ToSlash(relative)
		matchingFiles++
		totalMatches += len(matched)
		switch outputMode {
		case "files_with_matches":
			rawLines = append(rawLines, relative)
		case "count":
			rawLines = append(rawLines, fmt.Sprintf("%s:%d", relative, len(matched)))
		default:
			rawLines = append(rawLines, renderContentMatches(relative, pythonSplitLines(*text), matched,
				before, after, showLineNumbers)...)
		}
		return true
	})
	offset := boundedInt(inputs["offset"], 0, maxHeadLimit)
	requestedLimit := boundedInt(inputs["head_limit"], defaultHeadLimit, maxHeadLimit)
	effectiveLimit := requestedLimit
	if effectiveLimit == 0 {
		effectiveLimit = maxHeadLimit
	}
	if offset > len(rawLines) {
		offset = len(rawLines)
	}
	end := offset + effectiveLimit
	if end > len(rawLines) {
		end = len(rawLines)
	}
	selected := rawLines[offset:end]
	wasTruncated := len(rawLines)-offset > effectiveLimit
	content := strings.Join(selected, "\n")
	data := map[string]any{
		"stdout":        content,
		"stderr":        "",
		"exit_code":     0,
		"mode":          outputMode,
		"content":       content,
		"appliedLimit":  nil,
		"appliedOffset": nil,
	}
	if len(rawLines) == 0 {
		data["exit_code"] = 1
	}
	if offset != 0 {
		data["appliedOffset"] = offset
	}
	if wasTruncated {
		data["appliedLimit"] = effectiveLimit
	}
	switch outputMode {
	case "content":
		data["filenames"] = []string{}
		data["numFiles"] = matchingFiles
		data["numLines"] = len(selected)
		data["count"] = len(selected)
	case "count":
		data["filenames"] = []string{}
		data["numFiles"] = matchingFiles
		data["numMatches"] = totalMatches
		data["count"] = totalMatches
	default:
		data["filenames"] = selected
		data["numFiles"] = len(selected)
		data["count"] = len(selected)
	}
	return harnesstools.ToolOutput{Success: true, Data: data}
}

// renderGrepOutput grep 结果模型可见文本渲染。
// Python: filesystem.py:2051 render_grep_output
func renderGrepOutput(output harnesstools.ToolOutput) string {
	if output.Data == nil {
		if output.Success {
			if content, ok := output.Data["content"].(string); ok && content != "" {
				return content
			}
			return "(empty result)"
		}
		if output.Error != "" {
			return output.Error
		}
		return "(empty failure)"
	}
	matches, _ := output.Data["stdout"].(string)
	if output.Data["appliedLimit"] != nil {
		limit := output.Data["appliedLimit"]
		matches += fmt.Sprintf("\n(Results truncated to %v entries; pass offset to see more.)", limit)
	}
	if output.Success {
		if matches == "" {
			return "No matches found."
		}
		return matches
	}
	errorText := output.Error
	if errorText == "" {
		errorText = fmt.Sprintf("Search failed with exit code %v.", output.Data["exit_code"])
	}
	if matches != "" {
		return errorText + "\n" + matches
	}
	return errorText
}

// makeBoundedGrepTool 构造有界 grep 工具。
// Python: file_tools.py:565 _make_bounded_grep_tool
func makeBoundedGrepTool(sandbox string) tool.Tool {
	card, _ := prompttools.BuildToolCard("grep", "GrepTool", "en", nil, "")
	parallelSafe := true
	if card != nil {
		card.ParallelSafe = &parallelSafe
	}
	return &personalContextFunctionTool{
		card: card,
		invoke: func(_ context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
			output := searchBounded(sandbox, inputs)
			result := output.ToMap()
			result["__mapped_content"] = renderGrepOutput(output)
			return result, nil
		},
	}
}

// assertMarkdownMoveTree 校验移动源是 Markdown 文件或只含 Markdown 的目录树。
// Python: file_tools.py:578 _assert_markdown_move_tree
func assertMarkdownMoveTree(source string) (string, error) {
	if fileToolsPathIsLinkOrReparse(source) {
		return "", fmt.Errorf("Context move source contains a link or reparse point")
	}
	if fileToolsPathIsFile(source) {
		if !strings.EqualFold(filepath.Ext(source), ".md") {
			return "", fmt.Errorf("Context move supports only Markdown files")
		}
		return "file", nil
	}
	if !fileToolsPathIsDir(source) {
		return "", fmt.Errorf("Context move source is not a regular file or directory")
	}
	pending := []string{source}
	for len(pending) > 0 {
		directory := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if fileToolsPathIsLinkOrReparse(directory) {
			return "", fmt.Errorf("Context move source contains a link or reparse point")
		}
		entries, err := directoryEntries(directory)
		if err != nil {
			return "", fmt.Errorf("Context move source tree is unavailable")
		}
		for _, entry := range entries {
			if fileToolsPathIsLinkOrReparse(entry) {
				return "", fmt.Errorf("Context move source contains a link or reparse point")
			}
			if fileToolsPathIsDir(entry) {
				pending = append(pending, entry)
			} else if !fileToolsPathIsFile(entry) || !strings.EqualFold(filepath.Ext(entry), ".md") {
				return "", fmt.Errorf("Context move directory may contain only directories and Markdown files")
			}
		}
	}
	return "directory", nil
}

// moveContextPath 在 context/ 内移动或重命名单个 Markdown 文件/目录。
// Python: file_tools.py:607 _move_context_path
func moveContextPath(sandbox string, inputs map[string]any) harnesstools.ToolOutput {
	sandboxRoot, err := resolvePathStrict(sandbox)
	if err != nil {
		return harnesstools.ToolOutput{Success: false, Error: "Context path could not be moved"}
	}
	contextPath := filepath.Join(sandboxRoot, "context")
	if fileToolsPathIsLinkOrReparse(contextPath) {
		return harnesstools.ToolOutput{Success: false, Error: "candidate Context root contains a link or reparse point"}
	}
	contextRoot, err := resolvePathStrict(contextPath)
	if err != nil || !fileToolsPathIsDir(contextRoot) || !withinRoot(contextRoot, sandboxRoot) {
		return harnesstools.ToolOutput{Success: false, Error: "candidate Context root is unavailable"}
	}
	sourceValue, _ := inputs["source_path"].(string)
	destinationValue, _ := inputs["destination_path"].(string)
	source, err := ResolveContextRelativePath(contextRoot, sourceValue, true)
	if err != nil {
		return harnesstools.ToolOutput{Success: false, Error: err.Error()}
	}
	destination, err := ResolveContextRelativePath(contextRoot, destinationValue, false)
	if err != nil {
		return harnesstools.ToolOutput{Success: false, Error: err.Error()}
	}
	sourceRel, _ := filepath.Rel(contextRoot, source)
	destRel, _ := filepath.Rel(contextRoot, destination)
	sourceRelative := filepath.ToSlash(sourceRel)
	destinationRelative := filepath.ToSlash(destRel)
	sourceKind, err := assertMarkdownMoveTree(source)
	if err != nil {
		return harnesstools.ToolOutput{Success: false, Error: err.Error()}
	}
	if semanticError := newContextPathError(sandboxRoot, "context/"+destinationRelative, sourceKind); semanticError != "" {
		return harnesstools.ToolOutput{Success: false, Error: semanticError}
	}
	if sourceRelative == "description.md" || destinationRelative == "description.md" {
		return harnesstools.ToolOutput{Success: false, Error: "root description.md cannot be moved or replaced"}
	}
	if fileToolsPathExists(destination) || fileToolsPathIsLinkOrReparse(destination) {
		return harnesstools.ToolOutput{Success: false, Error: "Context move destination already exists"}
	}
	destinationParent := filepath.Dir(destination)
	if !fileToolsPathIsDir(destinationParent) || fileToolsPathIsLinkOrReparse(destinationParent) {
		return harnesstools.ToolOutput{Success: false, Error: "Context move destination parent is not a directory"}
	}
	if sourceKind == "file" && !strings.EqualFold(filepath.Ext(destination), ".md") {
		return harnesstools.ToolOutput{Success: false, Error: "Markdown files must keep the .md extension"}
	}
	if sourceKind == "directory" && withinRoot(destination, source) {
		return harnesstools.ToolOutput{Success: false, Error: "Context directory cannot be moved into its own subtree"}
	}
	if sourceKind == "file" && filepath.Clean(destinationParent) == filepath.Clean(contextRoot) {
		return harnesstools.ToolOutput{Success: false, Error: "ordinary Markdown pages cannot be placed directly under context/"}
	}
	if err := os.Rename(extendedPath(source), extendedPath(destination)); err != nil {
		return harnesstools.ToolOutput{Success: false, Error: "Context path could not be moved"}
	}
	return harnesstools.ToolOutput{Success: true, Data: map[string]any{
		"source_path":      sourceRelative,
		"destination_path": destinationRelative,
		"kind":             sourceKind,
		"links_rewritten":  false,
	}}
}

// renderMovePathOutput move_path 结果渲染。
// Python: file_tools.py:662 _render_move_path_output
func renderMovePathOutput(output harnesstools.ToolOutput) string {
	if !output.Success {
		if output.Error != "" {
			return output.Error
		}
		return "(empty failure)"
	}
	kind, _ := output.Data["kind"].(string)
	source, _ := output.Data["source_path"].(string)
	destination, _ := output.Data["destination_path"].(string)
	return fmt.Sprintf("Moved %s context/%s to context/%s; links were not rewritten.", kind, source, destination)
}

// makeMovePathTool 构造 move_path 工具。
// Python: file_tools.py:672 _make_move_path_tool
func makeMovePathTool(sandbox string) tool.Tool {
	inputParams, _ := cschema.ParseJSONSchemaMap(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"source_path":      map[string]any{"type": "string"},
			"destination_path": map[string]any{"type": "string"},
		},
		"required":             []any{"source_path", "destination_path"},
		"additionalProperties": false,
	})
	card := tool.NewToolCardWithID("personal_context_move_path", "move_path",
		"Move or rename one Markdown file or directory inside candidate context/. "+
			"Paths are POSIX paths relative to context/, destination must not exist, and links are not rewritten.",
		inputParams, nil)
	parallelFalse := false
	card.ParallelSafe = &parallelFalse
	card.Idempotent = false
	return &personalContextFunctionTool{
		card: card,
		invoke: func(_ context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
			output := moveContextPath(sandbox, inputs)
			result := output.ToMap()
			result["__mapped_content"] = renderMovePathOutput(output)
			return result, nil
		},
	}
}

// truncateRunes 按字符截断（Python str[:n] 语义）。
func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// toStringMap 将 map[string]any 映射转为 map[string]string。
func toStringMap(value any) (map[string]string, bool) {
	switch typed := value.(type) {
	case map[string]string:
		copied := make(map[string]string, len(typed))
		for key, item := range typed {
			copied[key] = item
		}
		return copied, true
	case map[string]any:
		copied := make(map[string]string, len(typed))
		for key, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			copied[key] = text
		}
		return copied, true
	default:
		return nil, false
	}
}

// makeReclusterContextTool 构造 recluster_context 工具。
// Python: file_tools.py:715 _make_recluster_context_tool
func makeReclusterContextTool(
	plan func(ctx context.Context, scopePaths []string, groupNames []string) (map[string]any, error),
	apply func(ctx context.Context, mapping map[string]string, scopePaths []string) (map[string]struct{}, error),
) tool.Tool {
	invoke := func(ctx context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
		var scopePaths []string
		scopeValue, scopePresent := inputs["scope_paths"]
		if !scopePresent || scopeValue == nil {
			scopePaths = []string{"."}
		} else {
			var rawItems []any
			switch typed := scopeValue.(type) {
			case []any:
				rawItems = typed
			case []string:
				rawItems = make([]any, len(typed))
				for index, item := range typed {
					rawItems[index] = item
				}
			default:
				return harnesstools.ToolOutput{Success: false,
					Error: "scope_paths must be a list of at most 20 context-relative directory paths"}.ToMap(), nil
			}
			if len(rawItems) == 0 || len(rawItems) > reclusterMaxScope {
				return harnesstools.ToolOutput{Success: false,
					Error: "scope_paths must be a list of at most 20 context-relative directory paths"}.ToMap(), nil
			}
			for _, rawItem := range rawItems {
				text, ok := rawItem.(string)
				if !ok {
					return harnesstools.ToolOutput{Success: false,
						Error: "scope_paths must be a list of at most 20 context-relative directory paths"}.ToMap(), nil
				}
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					scopePaths = append(scopePaths, trimmed)
				}
			}
			if len(scopePaths) == 0 {
				return harnesstools.ToolOutput{Success: false,
					Error: "scope_paths must name at least one directory"}.ToMap(), nil
			}
		}
		var groupNames []string
		if groupValue, present := inputs["group_names"]; present && groupValue != nil {
			var rawItems []any
			switch typed := groupValue.(type) {
			case []any:
				rawItems = typed
			case []string:
				rawItems = make([]any, len(typed))
				for index, item := range typed {
					rawItems[index] = item
				}
			default:
				return harnesstools.ToolOutput{Success: false,
					Error: "group_names must be a list of at most 20 non-empty group directory names"}.ToMap(), nil
			}
			if len(rawItems) == 0 || len(rawItems) > reclusterMaxScope {
				return harnesstools.ToolOutput{Success: false,
					Error: "group_names must be a list of at most 20 non-empty group directory names"}.ToMap(), nil
			}
			for _, rawItem := range rawItems {
				text, ok := rawItem.(string)
				if !ok || strings.TrimSpace(text) == "" {
					return harnesstools.ToolOutput{Success: false,
						Error: "group_names must be a list of at most 20 non-empty group directory names"}.ToMap(), nil
				}
				groupNames = append(groupNames, strings.TrimSpace(text))
			}
		}
		mappingValue, mappingPresent := inputs["mapping"]
		if !mappingPresent || mappingValue == nil {
			result, err := plan(ctx, scopePaths, groupNames)
			if err != nil {
				return harnesstools.ToolOutput{Success: false, Error: truncateRunes(err.Error(), 300)}.ToMap(), nil
			}
			rawMapping, _ := result["mapping"].(map[string]string)
			if rawMapping == nil {
				if generic, ok := toStringMap(result["mapping"]); ok {
					rawMapping = generic
				} else {
					rawMapping = map[string]string{}
				}
			}
			rawMappingAny := map[string]any{}
			for key, item := range rawMapping {
				rawMappingAny[key] = item
			}
			unassigned := stringSliceValue(result["unassigned"])
			overCapacity := stringSliceValue(result["over_capacity"])
			var guidance string
			if len(rawMappingAny) == 0 {
				guidance = "选定范围内可整理的项目过少或无需调整。"
			} else {
				guidance = "审查并按需修改 mapping（键保持不动，仅调整目标路径；不带 .md 后缀的键值对表示整目录移动，" +
					"其页面与 description.md 会一起迁移），再用 mapping 参数调用本工具以原子应用。"
				if len(unassigned) > 0 {
					guidance += " unassigned 中的条目与任何组都不足够相关，已留在原处；可将它们手动加入 mapping。"
				}
				if len(overCapacity) > 0 {
					guidance += " over_capacity_groups 中的组预计超出容量，请先拆分或改名再应用。"
				}
			}
			return harnesstools.ToolOutput{Success: true, Data: map[string]any{
				"phase":                "planned",
				"entry_count":          len(rawMappingAny),
				"mapping":              rawMappingAny,
				"unassigned":           unassigned,
				"over_capacity_groups": overCapacity,
				"guidance":             guidance,
			}}.ToMap(), nil
		}
		var entryCount int
		switch typed := mappingValue.(type) {
		case map[string]any:
			entryCount = len(typed)
		case map[string]string:
			entryCount = len(typed)
		default:
			return harnesstools.ToolOutput{Success: false,
				Error: "mapping must be a non-empty JSON object of page/directory moves"}.ToMap(), nil
		}
		if entryCount == 0 {
			return harnesstools.ToolOutput{Success: false,
				Error: "mapping must be a non-empty JSON object of page/directory moves"}.ToMap(), nil
		}
		if entryCount > reclusterMaxMap {
			return harnesstools.ToolOutput{Success: false,
				Error: "mapping exceeds the 2000 entry limit"}.ToMap(), nil
		}
		mappingMap, ok := toStringMap(mappingValue)
		if !ok {
			return harnesstools.ToolOutput{Success: false,
				Error: "mapping keys and values must all be strings"}.ToMap(), nil
		}
		changed, err := apply(ctx, mappingMap, scopePaths)
		if err != nil {
			return harnesstools.ToolOutput{Success: false, Error: truncateRunes(err.Error(), 300)}.ToMap(), nil
		}
		return harnesstools.ToolOutput{Success: true, Data: map[string]any{
			"phase":         "applied",
			"changed_count": len(changed),
		}}.ToMap(), nil
	}
	inputParams, _ := cschema.ParseJSONSchemaMap(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"scope_paths": map[string]any{
				"type": "array", "items": map[string]any{"type": "string"},
				"description": "Context-relative directories to reorganize; defaults to the whole context.",
			},
			"group_names": map[string]any{
				"type": "array", "items": map[string]any{"type": "string"},
				"description": "Target group directory names for the planning phase (at most 20); omit to let semantic clustering propose the groups.",
			},
			"mapping": map[string]any{
				"type":        "object",
				"description": "Edited page/directory-to-target mapping from the planning phase; omit to plan.",
			},
		},
		"required":             []any{},
		"additionalProperties": false,
	})
	description := "Reorganize Context pages and whole directories under selected scope directories. Call without " +
		"mapping to compute a proposed JSON mapping: keys are page paths or directory paths directly " +
		"under a scope, values are their targets (a directory value moves the whole directory, its " +
		"pages and description.md included). Pass group_names to dictate the target groups yourself — " +
		"a name matching an in-scope directory files peers into that existing directory, any other " +
		"name creates a new group directory; items matching no group stay put and are listed under " +
		"unassigned, and groups projected to exceed capacity are listed under over_capacity_groups. " +
		"Without group_names, semantic clustering proposes the groups. Review and edit the JSON (keep " +
		"keys unchanged, adjust only target paths), then call again with the edited mapping to apply " +
		"all moves atomically with links and description.md navigation rewritten. Use it to regroup " +
		"content when directory capacity validation requires a new hierarchy."
	card := tool.NewToolCardWithID("personal_context_recluster_context", "recluster_context", description, inputParams, nil)
	parallelFalse := false
	card.ParallelSafe = &parallelFalse
	card.Idempotent = false
	return &personalContextFunctionTool{card: card, invoke: invoke}
}

// stringSliceValue 将 any 转为 []string（兼容 []string/[]any）。
func stringSliceValue(value any) []string {
	switch typed := value.(type) {
	case []string:
		copied := make([]string, len(typed))
		copy(copied, typed)
		return copied
	case []any:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				result = append(result, text)
			} else {
				result = append(result, fmt.Sprint(item))
			}
		}
		return result
	default:
		return []string{}
	}
}
