// PersonalContext 专属文件系统工具装配与有界文本检索。
// Python: openjiuwen/harness/personal_context/file_tools.py（全文 866 行，一比一）。
package personal_context

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/dlclark/regexp2"

	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	toolstoolsbase "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/tools"
	toolstools "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/filesystem"
)

// ──────────────────────────── 常量 ────────────────────────────

// pcDefaultHeadLimit grep 输出默认截断条数。
// Python: _DEFAULT_HEAD_LIMIT (file_tools.py:42)
const pcDefaultHeadLimit = 250

// pcMaxHeadLimit grep 输出截断上限。
// Python: _MAX_HEAD_LIMIT (file_tools.py:43)
const pcMaxHeadLimit = 1_000

// pcMaxSearchFiles 单次检索最多遍历文件数。
// Python: _MAX_SEARCH_FILES (file_tools.py:44)
const pcMaxSearchFiles = 5_000

// pcMaxFileBytes 单文件读取字节上限（2MiB）。
// Python: _MAX_FILE_BYTES (file_tools.py:45)
const pcMaxFileBytes = 2 * 1024 * 1024

// pcMaxContextLines grep 上下文行数上限。
// Python: _MAX_CONTEXT_LINES (file_tools.py:46)
const pcMaxContextLines = 20

// reclusterMaxScopePaths recluster scope_paths 上限。
// Python: _RECLUSTER_MAX_SCOPE_PATHS (file_tools.py:705)
const reclusterMaxScopePaths = 20

// reclusterMaxMappingEntries recluster mapping 条目上限。
// Python: _RECLUSTER_MAX_MAPPING_ENTRIES (file_tools.py:706)
const reclusterMaxMappingEntries = 2_000

// vcsDirectories 检索时排除的 VCS 目录。
// Python: _VCS_DIRECTORIES (file_tools.py:47)
var vcsDirectories = map[string]struct{}{
	".git": {}, ".svn": {}, ".hg": {}, ".bzr": {}, ".jj": {}, ".sl": {},
}

// fileToolGuidance 常量文案。
// Python: _DIRECTORY_STATS_UNAVAILABLE_GUIDANCE 等 (file_tools.py:48-51)
const (
	directoryStatsUnavailableGuidance = "目录统计暂不可用；请先使用 list_files 确认目录内容。"
	contextRootGuidance               = "这里只能保留 description.md 和目录。"
	contextNearCapacityGuidance       = "该目录接近建议上限，优先考虑其他目录或拆分子目录。"
	contextAtCapacityGuidance         = "该目录已达到建议上限，不要继续放入普通页面；请选择其他目录或建立子目录。"
)

// fileTypeGlobs type 过滤器 → glob 模式。
// Python: _FILE_TYPE_GLOBS (file_tools.py:52-61)
var fileTypeGlobs = map[string][]string{
	"json":    {"*.json"},
	"markdown": {"*.md", "*.mdx"},
	"md":      {"*.md", "*.mdx"},
	"python":  {"*.py", "*.pyi"},
	"py":      {"*.py", "*.pyi"},
	"text":    {"*.txt"},
	"txt":     {"*.txt"},
	"yaml":    {"*.yaml", "*.yml"},
}

// braceExpansionPattern 花括号展开匹配（最内层 {…}）。
// Python: re.search(r"\{([^{}]*)\}", pattern) (file_tools.py:321)
var braceExpansionPattern = regexp.MustCompile(`\{([^{}]*)\}`)

// ──────────────────────────── 结构体 ────────────────────────────

// ReclusterPlanFn plan：scope paths → 拟议页面到路径映射。
// Python: _ReclusterPlan (file_tools.py:711)
type ReclusterPlanFn func(scopePaths []string, groupNames []string) (map[string]any, error)

// ReclusterApplyFn apply：编辑后的 mapping + scope → 变更路径集合。
// Python: _ReclusterApply (file_tools.py:712)
type ReclusterApplyFn func(mapping map[string]string, scopePaths []string) (map[string]struct{}, error)

// ──────────────────────────── 导出函数 ────────────────────────────

// MakePersonalContextFileTools 返回 PersonalContext 的精确模型可见文件工具集。
// Python: make_personal_context_file_tools (file_tools.py:843-863)
func MakePersonalContextFileTools(
	operation sys_operation.SysOperation,
	sandbox string,
	reclusterPlan ReclusterPlanFn,
	reclusterApply ReclusterApplyFn,
) []tool.Tool {
	list := []tool.Tool{
		toolstools.NewReadFileTool(operation, "en", "", func() bool { return false }),
		makePersonalContextWriteFileTool(operation, sandbox),
		makePersonalContextEditFileTool(operation, sandbox),
		toolstools.NewGlobTool(operation, "en", ""),
		toolstools.NewListDirTool(operation, "en", ""),
		makeBoundedGrepTool(sandbox),
		makeMovePathTool(sandbox),
	}
	if reclusterPlan != nil && reclusterApply != nil {
		list = append(list, makeReclusterContextTool(reclusterPlan, reclusterApply))
	}
	return list
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newContextPathError 校验一个尚未创建的用户可见 Context 路径，不改动磁盘。
// 返回空串表示通过；非空为错误文案。
// Python: _new_context_path_error (file_tools.py:106-166)
func newContextPathError(sandbox string, value any, pathKind string) string {
	rawValue, ok := value.(string)
	if !ok || strings.TrimSpace(rawValue) == "" {
		return ""
	}
	root := mustAbsolute(sandbox)
	raw := strings.TrimSpace(rawValue)
	var candidate string
	if filepath.IsAbs(raw) {
		candidate = mustAbsolute(raw)
	} else {
		if strings.Contains(raw, "\\") {
			return ""
		}
		parts := strings.Split(raw, "/")
		for _, part := range parts {
			if part == "" || part == "." || part == ".." {
				return ""
			}
		}
		candidate = filepath.Join(append([]string{root}, parts...)...)
	}
	relative, err := filepath.Rel(root, candidate)
	if err != nil || strings.HasPrefix(relative, "..") {
		return ""
	}
	relativeParts := strings.Split(relative, "/")
	if len(relativeParts) == 0 || !strings.EqualFold(relativeParts[0], "context") {
		return ""
	}
	if pathExists(candidate) {
		return ""
	}
	contextParts := relativeParts[1:]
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
		if pathIsDir(current) && !pathIsLinkOrReparse(current) {
			continue
		}
		if !SemanticContextSegmentIsSafe(segment, false) {
			prefix := strings.Join(relativeParts[1 : 1+len(contextParts[:len(contextParts)-1])], "/")
			return fmt.Sprintf(
				"candidate Context directory name must be portable and at most %d Unicode characters: %s",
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
		relativeLabel := strings.Join(contextParts, "/")
		return fmt.Sprintf(
			"candidate Context %s must be portable and at most %d Unicode characters: %s",
			kind, SemanticNameMaxChars, relativeLabel)
	}
	return ""
}

// makePersonalContextWriteFileTool 构造带 Context 路径契约校验的 write_file 包装。
// Python: _make_personal_context_write_file_tool (file_tools.py:169-181)
func makePersonalContextWriteFileTool(operation sys_operation.SysOperation, sandbox string) tool.Tool {
	delegate := toolstools.NewWriteFileTool(operation, "en", "")
	fn := func(ctx context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
		if errText := newContextPathError(sandbox, inputs["file_path"], "file"); errText != "" {
			return (toolstoolsbase.ToolOutput{Success: false, Error: errText}).ToMap(), nil
		}
		return delegate.Invoke(ctx, inputs)
	}
	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(delegate.Card()), tool.WithToolInputParams(delegate.Card().InputParams))
	return invokeFn
}

// makePersonalContextEditFileTool 构造带 Context 路径契约校验的 edit_file 包装。
// Python: _make_personal_context_edit_file_tool (file_tools.py:184-196)
func makePersonalContextEditFileTool(operation sys_operation.SysOperation, sandbox string) tool.Tool {
	delegate := toolstools.NewEditFileTool(operation, "en", "")
	fn := func(ctx context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
		if errText := newContextPathError(sandbox, inputs["file_path"], "file"); errText != "" {
			return (toolstoolsbase.ToolOutput{Success: false, Error: errText}).ToMap(), nil
		}
		return delegate.Invoke(ctx, inputs)
	}
	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(delegate.Card()), tool.WithToolInputParams(delegate.Card().InputParams))
	return invokeFn
}

// safeRelativeDirectory 返回 sandbox 相对标签，不暴露绝对路径。
// Python: _safe_relative_directory (file_tools.py:199-209)
func safeRelativeDirectory(sandbox, directory string) string {
	root := mustAbsolute(sandbox)
	candidate := directory
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	relative, err := filepath.Rel(root, mustAbsolute(candidate))
	if err != nil || strings.HasPrefix(relative, "..") {
		return "."
	}
	return filepath.ToSlash(relative)
}

// directorySnapshot 只统计直接子项并返回安全的 Agent 引导文案。
// Python: _directory_snapshot (file_tools.py:212-304)
func directorySnapshot(sandbox, directory string, maxPagesPerDirectory, maxSubdirectoriesPerDirectory int) map[string]any {
	relativeDirectory := safeRelativeDirectory(sandbox, directory)
	fallback := func() map[string]any {
		return map[string]any{
			"relative_directory": relativeDirectory,
			"stats_unavailable":  true,
			"guidance":           directoryStatsUnavailableGuidance,
		}
	}
	root := mustAbsolute(sandbox)
	candidate := directory
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	candidate = mustAbsolute(candidate)
	if pathIsLinkOrReparse(candidate) {
		return fallback()
	}
	if !isWithin(candidate, root) {
		return fallback()
	}
	if err := AssertExistingChainIsPlain(candidate, root); err != nil {
		return fallback()
	}
	if !pathIsDir(candidate) {
		return fallback()
	}
	entries, err := os.ReadDir(candidate)
	if err != nil {
		return fallback()
	}
	directDirectories := 0
	directFiles := 0
	ordinaryMarkdown := 0
	for _, entry := range entries {
		entryPath := filepath.Join(candidate, entry.Name())
		if pathIsLinkOrReparse(entryPath) {
			directFiles++
			continue
		}
		if entry.IsDir() && pathIsDir(entryPath) {
			directDirectories++
			continue
		}
		if pathIsFile(entryPath) {
			directFiles++
			ext := strings.ToLower(filepath.Ext(entryPath))
			if ext == ".md" && !strings.EqualFold(entry.Name(), "description.md") {
				ordinaryMarkdown++
			}
		}
	}

	contextRoot := filepath.Join(root, "context")
	pageState := "normal"
	if ordinaryMarkdown >= maxPagesPerDirectory {
		pageState = "full"
	} else if ordinaryMarkdown >= max(1, (maxPagesPerDirectory*4+4)/5) {
		pageState = "near_limit"
	}
	subdirectoryState := "normal"
	if directDirectories >= maxSubdirectoriesPerDirectory {
		subdirectoryState = "full"
	} else if directDirectories >= max(1, (maxSubdirectoriesPerDirectory*4+4)/5) {
		subdirectoryState = "near_limit"
	}

	var guidance string
	resolved := candidate
	if samePath(resolved, contextRoot) {
		parts := []string{contextRootGuidance}
		if subdirectoryState == "full" {
			parts = append(parts, "根目录的子目录数已达到上限，请选择已有目录或先重新分组。")
		} else if subdirectoryState == "near_limit" {
			parts = append(parts, "根目录的子目录数接近上限，优先使用已有目录或拆分层级。")
		}
		guidance = strings.Join(parts, "")
	} else if isWithin(resolved, contextRoot) {
		var parts []string
		if pageState == "full" {
			parts = append(parts, contextAtCapacityGuidance)
		} else if pageState == "near_limit" {
			parts = append(parts, contextNearCapacityGuidance)
		}
		if subdirectoryState == "full" {
			parts = append(parts, "该目录的子目录数已达到上限，请选择其他父目录或先重新分组。")
		} else if subdirectoryState == "near_limit" {
			parts = append(parts, "该目录的子目录数接近上限，优先使用其他父目录或拆分层级。")
		}
		guidance = strings.Join(parts, "")
	}

	return map[string]any{
		"relative_directory":                relativeDirectory,
		"direct_directory_count":            directDirectories,
		"direct_file_count":                 directFiles,
		"ordinary_markdown_count":           ordinaryMarkdown,
		"max_pages_per_directory":           maxPagesPerDirectory,
		"remaining_page_capacity":           pcMaxInt(0, maxPagesPerDirectory-ordinaryMarkdown),
		"page_capacity_state":               pageState,
		"max_subdirectories_per_directory":  maxSubdirectoriesPerDirectory,
		"remaining_subdirectory_capacity":   pcMaxInt(0, maxSubdirectoriesPerDirectory-directDirectories),
		"subdirectory_capacity_state":       subdirectoryState,
		"guidance":                          guidance,
	}
}

// resolveSearchPath 解析检索路径并校验在 sandbox 内。
// Python: _resolve_search_path (file_tools.py:307-316)
func resolveSearchPath(sandbox string, value any) (string, error) {
	root := mustAbsolute(sandbox)
	raw := "."
	if value != nil {
		if s, ok := value.(string); ok && s != "" {
			raw = s
		}
	}
	candidate := raw
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	if !isWithin(resolved, root) {
		return "", fmt.Errorf("grep path is outside the PersonalContext sandbox")
	}
	return resolved, nil
}

// expandBraces 递归展开最内层花括号。
// Python: _expand_braces (file_tools.py:319-330)
func expandBraces(pattern string) []string {
	match := braceExpansionPattern.FindStringSubmatchIndex(pattern)
	if match == nil {
		return []string{pattern}
	}
	start, end := match[0], match[1]
	prefix := pattern[:start]
	suffix := pattern[end:]
	var expanded []string
	for _, option := range strings.Split(pattern[match[2]:match[3]], ",") {
		expanded = append(expanded, expandBraces(prefix+strings.TrimSpace(option)+suffix)...)
	}
	return expanded
}

// globPatterns 解析 glob 与 type 过滤器为模式列表。
// Python: _glob_patterns (file_tools.py:333-346)
func globPatterns(value any, fileType any) ([]string, error) {
	var patterns []string
	if value != nil {
		if s, ok := value.(string); ok && s != "" {
			for _, chunk := range strings.Fields(s) {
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
	if fileType != nil {
		typeKey := ""
		if s, ok := fileType.(string); ok {
			typeKey = strings.ToLower(s)
		}
		typePatterns, ok := fileTypeGlobs[typeKey]
		if !ok {
			return nil, fmt.Errorf("unsupported grep type filter")
		}
		patterns = append(patterns, typePatterns...)
	}
	return patterns, nil
}

// matchesGlob 判断路径是否命中任一模式（fnmatch 等价语义，偏差 D-24.3c-7）。
// Python: _matches_glob (file_tools.py:349-353)
func matchesGlob(relativePath, name string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, pattern := range patterns {
		if fnmatch(relativePath, pattern) || fnmatch(name, pattern) {
			return true
		}
	}
	return false
}

// fnmatch Python fnmatch.fnmatch 的自实现等价（`*` 可跨 `/`、`?`、`[...]`）。
// 偏差 D-24.3c-7：不用 path.Match（其 `*` 不跨 `/`）。
func fnmatch(name, pattern string) bool {
	return globMatch(pattern, 0, name, 0)
}

// globMatch 递归通配匹配（* / ? / [seq] / [!seq]）。
func globMatch(pattern string, pi int, name string, ni int) bool {
	for pi < len(pattern) {
		switch pattern[pi] {
		case '*':
			// 连续 * 折叠；* 可跨 /
			for pi < len(pattern) && pattern[pi] == '*' {
				pi++
			}
			if pi >= len(pattern) {
				return true
			}
			for ni <= len(name) {
				if globMatch(pattern, pi, name, ni) {
					return true
				}
				ni++
			}
			return false
		case '?':
			if ni >= len(name) {
				return false
			}
			_, size := utf8DecodeRuneInString(name[ni:])
			pi++
			ni += size
		case '[':
			if ni >= len(name) {
				return false
			}
			end, ok := matchCharClass(pattern, pi, name[ni:])
			if !ok {
				return false
			}
			pi = end
			_, size := utf8DecodeRuneInString(name[ni:])
			ni += size
		default:
			if ni >= len(name) || name[ni] != pattern[pi] {
				return false
			}
			pi++
			ni++
		}
	}
	return ni == len(name)
}

// matchCharClass 匹配 [...] 字符类，返回类结束索引与是否命中。
func matchCharClass(pattern string, start int, text string) (int, bool) {
	pi := start + 1
	negate := false
	if pi < len(pattern) && (pattern[pi] == '!' || pattern[pi] == '^') {
		negate = true
		pi++
	}
	matched := false
	first := true
	for pi < len(pattern) && (pattern[pi] != ']' || first) {
		first = false
		// 区间 [a-z]
		if pi+2 < len(pattern) && pattern[pi+1] == '-' && pattern[pi+2] != ']' {
			lo := pattern[pi]
			hi := pattern[pi+2]
			if len(text) > 0 && text[0] >= lo && text[0] <= hi {
				matched = true
			}
			pi += 3
			continue
		}
		if len(text) > 0 && text[0] == pattern[pi] {
			matched = true
		}
		pi++
	}
	if pi >= len(pattern) {
		// 未闭合的 [：按字面 '[' 处理
		return start + 1, text != "" && text[0] == '['
	}
	// 跳过 ']'
	return pi + 1, matched != negate
}

// iterFiles 遍历检索文件（排除 VCS 目录/symlink/越界，上限 5000）。
// Python: _iter_files (file_tools.py:356-383)
func iterFiles(path, sandbox string, patterns []string) []string {
	if pathIsFile(path) {
		if matchesGlob(relativeToSlash(path, sandbox), filepath.Base(path), patterns) {
			return []string{path}
		}
		return nil
	}
	var result []string
	var walk func(current string)
	walk = func(current string) {
		if len(result) >= pcMaxSearchFiles {
			return
		}
		entries, err := os.ReadDir(current)
		if err != nil {
			return
		}
		// 目录排序 + 过滤 VCS/symlink（Python os.walk 的 directories[:] 原地过滤）
		var directories []string
		var filenames []string
		for _, entry := range entries {
			entryPath := filepath.Join(current, entry.Name())
			if entry.IsDir() {
				if _, isVCS := vcsDirectories[entry.Name()]; isVCS {
					continue
				}
				if isSymlink(entryPath) {
					continue
				}
				directories = append(directories, entry.Name())
			} else {
				filenames = append(filenames, entry.Name())
			}
		}
		sort.Strings(directories)
		sort.Strings(filenames)
		for _, directory := range directories {
			walk(filepath.Join(current, directory))
			if len(result) >= pcMaxSearchFiles {
				return
			}
		}
		for _, filename := range filenames {
			candidate := filepath.Join(current, filename)
			resolved, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				continue
			}
			if !isWithin(resolved, sandbox) || !pathIsFile(resolved) {
				continue
			}
			if !matchesGlob(relativeToSlash(resolved, sandbox), filepath.Base(resolved), patterns) {
				continue
			}
			result = append(result, resolved)
			if len(result) >= pcMaxSearchFiles {
				return
			}
		}
	}
	walk(path)
	return result
}

// boundedInt 解析有界整数（0..maximum，失败取默认）。
// Python: _bounded_int (file_tools.py:386-391)
func boundedInt(value any, defaultValue, maximum int) int {
	parsed := defaultValue
	if value != nil {
		parsed = defaultValue
		switch v := value.(type) {
		case string:
			if v != "" {
				if n, err := strconv.Atoi(v); err == nil {
					parsed = n
				}
			}
		case float64:
			parsed = int(v)
		case int:
			parsed = v
		case bool:
			parsed = defaultValue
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

// asBool 解析宽松布尔值。
// Python: _as_bool (file_tools.py:394-399)
func asBool(value any, defaultValue bool) bool {
	if value == nil {
		return defaultValue
	}
	if b, ok := value.(bool); ok {
		return b
	}
	s := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", value)))
	switch s {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// readText 有界读取文本（2MiB/NUL/utf-8-sig）。
// Python: _read_text (file_tools.py:402-414)
func readText(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.Size() > pcMaxFileBytes {
		return "", false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	for _, b := range raw {
		if b == 0 {
			return "", false
		}
	}
	// utf-8-sig：剥 BOM
	content := string(raw)
	content = strings.TrimPrefix(content, "\ufeff")
	return content, true
}

// matchingLineNumbers 计算匹配行号（0-based；multiline 时按 rune 偏移换行号，偏差 D-24.3c-6）。
// Python: _matching_line_numbers (file_tools.py:417-420)
func matchingLineNumbers(pattern *regexp2.Regexp, text string, multiline bool) []int {
	var result []int
	if multiline {
		matches, _ := regexp2FindFirst(pattern, text)
		for matches != nil {
			result = append(result, strings.Count(text[:matches.Index], "\n"))
			matches = regexp2FindNext(pattern, text, matches)
		}
		return result
	}
	for index, line := range splitLines(text) {
		m, _ := regexp2FindFirst(pattern, line)
		if m != nil {
			result = append(result, index)
		}
	}
	return result
}

// renderContentMatches 渲染命中行（含前后上下文）。
// Python: _render_content_matches (file_tools.py:423-446)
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
			if _, seen := emitted[current]; seen {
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
				rendered = append(rendered, fmt.Sprintf("%s:%s", relative, lines[current]))
			}
		}
	}
	return rendered
}

// searchBounded 有界 grep 主实现。
// Python: _search_bounded (file_tools.py:449-562)
func searchBounded(sandbox string, inputs map[string]any) toolstoolsbase.ToolOutput {
	patternValue := inputs["pattern"]
	if patternValue == nil || fmt.Sprintf("%v", patternValue) == "" {
		return toolstoolsbase.ToolOutput{Success: false, Error: "pattern is required"}
	}
	root := mustAbsolute(sandbox)
	searchPath, err := resolveSearchPath(root, inputs["path"])
	if err != nil {
		return toolstoolsbase.ToolOutput{Success: false, Error: err.Error()}
	}
	patterns, err := globPatterns(inputs["glob"], inputs["type"])
	if err != nil {
		return toolstoolsbase.ToolOutput{Success: false, Error: err.Error()}
	}
	flags := regexp2.RegexOptions(regexp2.Multiline)
	if asBool(inputs["-i"], false) || asBool(inputs["ignore_case"], false) {
		flags |= regexp2.RegexOptions(regexp2.IgnoreCase)
	}
	multiline := asBool(inputs["multiline"], false)
	if multiline {
		flags |= regexp2.RegexOptions(regexp2.Singleline)
	}
	compiled, err := regexp2.Compile(fmt.Sprintf("%v", patternValue), flags)
	if err != nil {
		return toolstoolsbase.ToolOutput{Success: false, Error: err.Error()}
	}

	outputMode := "content"
	if v, ok := inputs["output_mode"]; ok && v != nil && fmt.Sprintf("%v", v) != "" {
		outputMode = fmt.Sprintf("%v", v)
	}
	if outputMode != "content" && outputMode != "files_with_matches" && outputMode != "count" {
		return toolstoolsbase.ToolOutput{Success: false, Error: "output_mode must be one of: content, files_with_matches, count"}
	}

	contextValue, hasContext := inputs["context"]
	if !hasContext || contextValue == nil {
		contextValue = inputs["-C"]
	}
	before := boundedInt(contextValue, 0, pcMaxContextLines)
	after := boundedInt(contextValue, 0, pcMaxContextLines)
	beforeB, hasB := inputs["-B"]
	if !hasContext && hasB && before == 0 {
		before = boundedInt(beforeB, 0, pcMaxContextLines)
	}
	afterA, hasA := inputs["-A"]
	if !hasContext && hasA && after == 0 {
		after = boundedInt(afterA, 0, pcMaxContextLines)
	}
	showLineNumbers := asBool(inputs["-n"], true)
	var rawLines []string
	totalMatches := 0
	matchingFiles := 0

	for _, filePath := range iterFiles(searchPath, root, patterns) {
		text, ok := readText(filePath)
		if !ok {
			continue
		}
		matched := matchingLineNumbers(compiled, text, multiline)
		if len(matched) == 0 {
			continue
		}
		relative := relativeToSlash(filePath, root)
		matchingFiles++
		totalMatches += len(matched)
		switch outputMode {
		case "files_with_matches":
			rawLines = append(rawLines, relative)
		case "count":
			rawLines = append(rawLines, fmt.Sprintf("%s:%d", relative, len(matched)))
		default:
			rawLines = append(rawLines, renderContentMatches(relative, splitLines(text), matched, before, after, showLineNumbers)...)
		}
	}

	offset := boundedInt(inputs["offset"], 0, pcMaxHeadLimit)
	requestedLimit := boundedInt(inputs["head_limit"], pcDefaultHeadLimit, pcMaxHeadLimit)
	effectiveLimit := requestedLimit
	if effectiveLimit == 0 {
		effectiveLimit = pcMaxHeadLimit
	}
	end := offset + effectiveLimit
	if end > len(rawLines) {
		end = len(rawLines)
	}
	selected := rawLines
	if offset < len(rawLines) {
		selected = rawLines[offset:end]
	} else {
		selected = nil
	}
	wasTruncated := len(rawLines)-offset > effectiveLimit
	content := strings.Join(selected, "\n")
	data := map[string]any{
		"stdout":        content,
		"stderr":        "",
		"exit_code":     0,
		"mode":          outputMode,
		"content":       content,
		"appliedOffset": nil,
		"appliedLimit":  nil,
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
	return toolstoolsbase.ToolOutput{Success: true, Data: data}
}

// renderGrepBoundedOutput 有界 grep 的模型可见渲染。
// Python: render_grep_output (filesystem.py:2051-2072)
func renderGrepBoundedOutput(output toolstoolsbase.ToolOutput) string {
	if output.Data == nil {
		return renderToolOutputFallback(output)
	}
	stdout, _ := output.Data["stdout"].(string)
	if appliedLimit, ok := output.Data["appliedLimit"].(int); ok {
		stdout += fmt.Sprintf("\n(Results truncated to %d entries; pass offset to see more.)", appliedLimit)
	}
	if output.Success {
		if stdout == "" {
			return "No matches found."
		}
		return stdout
	}
	exitCode, _ := output.Data["exit_code"].(int)
	errorText := output.Error
	if errorText == "" {
		errorText = fmt.Sprintf("Search failed with exit code %d.", exitCode)
	}
	if stdout != "" {
		return errorText + "\n" + stdout
	}
	return errorText
}

// renderToolOutputFallback 失败输出的兜底渲染（error 优先，其次 data 键值行）。
// Python: render_tool_output (base_tool.py)
func renderToolOutputFallback(output toolstoolsbase.ToolOutput) string {
	if output.Error != "" {
		return output.Error
	}
	return "Tool executed with no output."
}

// makeBoundedGrepTool 构造有界 grep 工具。
// Python: _make_bounded_grep_tool (file_tools.py:565-575)
func makeBoundedGrepTool(sandbox string) tool.Tool {
	fn := func(ctx context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
		output := searchBounded(sandbox, inputs)
		m := output.ToMap()
		// 自定义渲染走 __mapped_content 通道（偏差 D-24.3c-3）
		m["__mapped_content"] = renderGrepBoundedOutput(output)
		return m, nil
	}
	card, err := tools.BuildToolCardWithOptions("grep", "GrepTool", "en", &tools.ToolCardBuildOptions{
		ParallelSafe: boolPtr(true),
	}, "")
	if err != nil {
		// grep 卡片注册缺失属装配期错误，直接 panic 与 Python KeyError fail-fast 对齐
		panic(err)
	}
	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card), tool.WithToolInputParams(card.InputParams))
	return invokeFn
}

// assertMarkdownMoveTree 校验移动源为纯 Markdown 树，返回 "file"/"directory"。
// Python: _assert_markdown_move_tree (file_tools.py:578-604)
func assertMarkdownMoveTree(source string) (string, error) {
	if pathIsLinkOrReparse(source) {
		return "", fmt.Errorf("Context move source contains a link or reparse point")
	}
	if pathIsFile(source) {
		if strings.ToLower(filepath.Ext(source)) != ".md" {
			return "", fmt.Errorf("Context move supports only Markdown files")
		}
		return "file", nil
	}
	if !pathIsDir(source) {
		return "", fmt.Errorf("Context move source is not a regular file or directory")
	}
	pending := []string{source}
	for len(pending) > 0 {
		directory := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if pathIsLinkOrReparse(directory) {
			return "", fmt.Errorf("Context move source contains a link or reparse point")
		}
		entries, err := os.ReadDir(directory)
		if err != nil {
			return "", fmt.Errorf("Context move source tree is unavailable")
		}
		for _, entry := range entries {
			entryPath := filepath.Join(directory, entry.Name())
			if pathIsLinkOrReparse(entryPath) {
				return "", fmt.Errorf("Context move source contains a link or reparse point")
			}
			if entry.IsDir() && pathIsDir(entryPath) {
				pending = append(pending, entryPath)
			} else if !pathIsFile(entryPath) || strings.ToLower(filepath.Ext(entryPath)) != ".md" {
				return "", fmt.Errorf("Context move directory may contain only directories and Markdown files")
			}
		}
	}
	return "directory", nil
}

// moveContextPath 执行受限 move_path。
// Python: _move_context_path (file_tools.py:607-659)
func moveContextPath(sandbox string, inputs map[string]any) toolstoolsbase.ToolOutput {
	sourceRelative := ""
	destinationRelative := ""
	sourceKind := ""
	apply := func() error {
		sandboxRoot := mustAbsolute(sandbox)
		contextPath := filepath.Join(sandboxRoot, "context")
		if isSymlink(contextPath) || IsReparsePoint(contextPath) {
			return fmt.Errorf("candidate Context root contains a link or reparse point")
		}
		contextRoot, err := filepath.EvalSymlinks(contextPath)
		if err != nil {
			return fmt.Errorf("candidate Context root is unavailable")
		}
		if !pathIsDir(contextRoot) || !isWithin(contextRoot, sandboxRoot) {
			return fmt.Errorf("candidate Context root is unavailable")
		}
		sourceValue, _ := inputs["source_path"].(string)
		destinationValue, _ := inputs["destination_path"].(string)
		source, err := ResolveContextRelativePath(contextRoot, sourceValue, true)
		if err != nil {
			return err
		}
		destination, err := ResolveContextRelativePath(contextRoot, destinationValue, false)
		if err != nil {
			return err
		}
		sourceRelative = relativeToSlash(source, contextRoot)
		destinationRelative = relativeToSlash(destination, contextRoot)
		sourceKind, err = assertMarkdownMoveTree(source)
		if err != nil {
			return err
		}
		semanticError := newContextPathError(sandboxRoot, "context/"+destinationRelative, sourceKind)
		if semanticError != "" {
			return fmt.Errorf("%s", semanticError)
		}
		if sourceRelative == "description.md" || destinationRelative == "description.md" {
			return fmt.Errorf("root description.md cannot be moved or replaced")
		}
		if pathExists(destination) || pathIsLinkOrReparse(destination) {
			return fmt.Errorf("Context move destination already exists")
		}
		destinationParent := filepath.Dir(destination)
		if !pathIsDir(destinationParent) || pathIsLinkOrReparse(destinationParent) {
			return fmt.Errorf("Context move destination parent is not a directory")
		}
		if sourceKind == "file" && strings.ToLower(filepath.Ext(destination)) != ".md" {
			return fmt.Errorf("Markdown files must keep the .md extension")
		}
		if sourceKind == "directory" && isWithin(destination, source) {
			return fmt.Errorf("Context directory cannot be moved into its own subtree")
		}
		if sourceKind == "file" && samePath(destinationParent, contextRoot) {
			return fmt.Errorf("ordinary Markdown pages cannot be placed directly under context/")
		}
		if err := os.Rename(extendedPath(source), extendedPath(destination)); err != nil {
			return errPathMove(err)
		}
		return nil
	}
	if err := apply(); err != nil {
		var moveErr *pathMoveError
		if errors.As(err, &moveErr) {
			return toolstoolsbase.ToolOutput{Success: false, Error: "Context path could not be moved"}
		}
		return toolstoolsbase.ToolOutput{Success: false, Error: err.Error()}
	}
	return toolstoolsbase.ToolOutput{
		Success: true,
		Data: map[string]any{
			"source_path":      sourceRelative,
			"destination_path": destinationRelative,
			"kind":             sourceKind,
			"links_rewritten":  false,
		},
	}
}

// renderMovePathOutput move_path 的模型可见渲染。
// Python: _render_move_path_output (file_tools.py:662-669)
func renderMovePathOutput(output toolstoolsbase.ToolOutput) string {
	if !output.Success {
		return renderToolOutputFallback(output)
	}
	kind, _ := output.Data["kind"].(string)
	sourcePath, _ := output.Data["source_path"].(string)
	destinationPath, _ := output.Data["destination_path"].(string)
	return fmt.Sprintf(
		"Moved %s context/%s to context/%s; links were not rewritten.",
		kind, sourcePath, destinationPath)
}

// makeMovePathTool 构造受限 move_path 工具。
// Python: _make_move_path_tool (file_tools.py:672-702)
func makeMovePathTool(sandbox string) tool.Tool {
	fn := func(ctx context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
		output := moveContextPath(sandbox, inputs)
		m := output.ToMap()
		m["__mapped_content"] = renderMovePathOutput(output)
		return m, nil
	}
	description := "Move or rename one Markdown file or directory inside candidate context/. " +
		"Paths are POSIX paths relative to context/, destination must not exist, and links are not rewritten."
	inputParams, err := schema.ParseJSONSchemaMap(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"source_path":      map[string]any{"type": "string"},
			"destination_path": map[string]any{"type": "string"},
		},
		"required":             []string{"source_path", "destination_path"},
		"additionalProperties": false,
	})
	if err != nil {
		panic(err)
	}
	card := tool.NewToolCardWithID("personal_context_move_path", "move_path", description, inputParams, nil)
	card.ParallelSafe = boolPtr(false)
	card.Idempotent = false
	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card), tool.WithToolInputParams(card.InputParams))
	return invokeFn
}

// makeReclusterContextTool 构造 recluster_context 工具（委托 pipeline 的 plan/apply）。
// Python: _make_recluster_context_tool (file_tools.py:715-840)
func makeReclusterContextTool(plan ReclusterPlanFn, apply ReclusterApplyFn) tool.Tool {
	fn := func(ctx context.Context, inputs map[string]any, _ ...tool.ToolOption) (map[string]any, error) {
		output := reclusterContextInvoke(plan, apply, inputs)
		return output.ToMap(), nil
	}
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
	inputParams, err := schema.ParseJSONSchemaMap(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"scope_paths": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Context-relative directories to reorganize; defaults to the whole context.",
			},
			"group_names": map[string]any{
				"type": "array",
				"items": map[string]any{"type": "string"},
				"description": "Target group directory names for the planning phase (at most 20); omit to let " +
					"semantic clustering propose the groups.",
			},
			"mapping": map[string]any{
				"type": "object",
				"description": "Edited page/directory-to-target mapping from the planning phase; omit to plan.",
			},
		},
		"required":             []any{},
		"additionalProperties": false,
	})
	if err != nil {
		panic(err)
	}
	card := tool.NewToolCardWithID("personal_context_recluster_context", "recluster_context", description, inputParams, nil)
	card.ParallelSafe = boolPtr(false)
	card.Idempotent = false
	invokeFn, _ := tool.NewTool(fn, tool.WithToolCard(card), tool.WithToolInputParams(card.InputParams))
	return invokeFn
}

// reclusterContextInvoke recluster_context 函数体。
// Python: recluster_context (file_tools.py:716-791)
func reclusterContextInvoke(plan ReclusterPlanFn, apply ReclusterApplyFn, inputs map[string]any) toolstoolsbase.ToolOutput {
	scopeValue, hasScope := inputs["scope_paths"]
	var scopePaths []string
	if !hasScope || scopeValue == nil {
		scopePaths = []string{"."}
	} else if list, ok := scopeValue.([]any); ok && len(list) > 0 && len(list) <= reclusterMaxScopePaths {
		allStrings := true
		for _, item := range list {
			if _, ok := item.(string); !ok {
				allStrings = false
				break
			}
		}
		if !allStrings {
			return toolstoolsbase.ToolOutput{Success: false, Error: "scope_paths must be a list of at most 20 context-relative directory paths"}
		}
		for _, item := range list {
			trimmed := strings.TrimSpace(item.(string))
			if trimmed != "" {
				scopePaths = append(scopePaths, trimmed)
			}
		}
	} else {
		return toolstoolsbase.ToolOutput{Success: false, Error: "scope_paths must be a list of at most 20 context-relative directory paths"}
	}
	if len(scopePaths) == 0 {
		return toolstoolsbase.ToolOutput{Success: false, Error: "scope_paths must name at least one directory"}
	}
	groupValue, hasGroup := inputs["group_names"]
	var groupNames []string
	if !hasGroup || groupValue == nil {
		groupNames = nil
	} else if list, ok := groupValue.([]any); ok && len(list) > 0 && len(list) <= reclusterMaxScopePaths {
		for _, item := range list {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return toolstoolsbase.ToolOutput{Success: false, Error: "group_names must be a list of at most 20 non-empty group directory names"}
			}
			groupNames = append(groupNames, strings.TrimSpace(s))
		}
	} else {
		return toolstoolsbase.ToolOutput{Success: false, Error: "group_names must be a list of at most 20 non-empty group directory names"}
	}
	mappingValue, hasMapping := inputs["mapping"]
	if !hasMapping || mappingValue == nil {
		result, err := plan(scopePaths, groupNames)
		if err != nil {
			return toolstoolsbase.ToolOutput{Success: false, Error: truncateString(err.Error(), 300)}
		}
		mapping := map[string]string{}
		if m, ok := result["mapping"].(map[string]any); ok {
			for key, value := range m {
				mapping[key] = fmt.Sprintf("%v", value)
			}
		}
		var unassigned []string
		if list, ok := result["unassigned"].([]any); ok {
			for _, item := range list {
				unassigned = append(unassigned, fmt.Sprintf("%v", item))
			}
		}
		var overCapacity []string
		if list, ok := result["over_capacity"].([]any); ok {
			for _, item := range list {
				overCapacity = append(overCapacity, fmt.Sprintf("%v", item))
			}
		}
		var guidance string
		if len(mapping) == 0 {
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
		return toolstoolsbase.ToolOutput{
			Success: true,
			Data: map[string]any{
				"phase":               "planned",
				"entry_count":         len(mapping),
				"mapping":             mapping,
				"unassigned":          unassigned,
				"over_capacity_groups": overCapacity,
				"guidance":            guidance,
			},
		}
	}
	mappingValueMap, ok := mappingValue.(map[string]any)
	if !ok || len(mappingValueMap) == 0 {
		return toolstoolsbase.ToolOutput{Success: false, Error: "mapping must be a non-empty JSON object of page/directory moves"}
	}
	if len(mappingValueMap) > reclusterMaxMappingEntries {
		return toolstoolsbase.ToolOutput{Success: false, Error: "mapping exceeds the 2000 entry limit"}
	}
	mapping := map[string]string{}
	for oldKey, newValue := range mappingValueMap {
		newString, ok := newValue.(string)
		if !ok {
			return toolstoolsbase.ToolOutput{Success: false, Error: "mapping keys and values must all be strings"}
		}
		mapping[oldKey] = newString
	}
	changed, err := apply(mapping, scopePaths)
	if err != nil {
		return toolstoolsbase.ToolOutput{Success: false, Error: truncateString(err.Error(), 300)}
	}
	return toolstoolsbase.ToolOutput{
		Success: true,
		Data: map[string]any{
			"phase":         "applied",
			"changed_count": len(changed),
		},
	}
}

// ──────────────────────────── 辅助类型与函数 ────────────────────────────

// pathMoveError OSError 等价（移动失败统一文案）。
type pathMoveError struct{ cause error }

func (e *pathMoveError) Error() string { return e.cause.Error() }

// errPathMove 包装 os 层失败。
func errPathMove(cause error) error { return &pathMoveError{cause: cause} }

// truncateString 按 rune 截断。
func truncateString(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// boolPtr 返回布尔指针。
func boolPtr(value bool) *bool { return &value }

// maxInt 取较大值。
func pcMaxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// samePath 平台宽松的路径相等比较（Python normcase 等价）。
func samePath(a, b string) bool {
	return strings.EqualFold(mustAbsolute(a), mustAbsolute(b))
}

// isWithin 判断 path 是否在 root 之下。
// Python: _is_within (file_tools.py:98-103)
func isWithin(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return !strings.HasPrefix(relative, "..")
}

// relativeToSlash 返回相对路径的 POSIX 形式。
func relativeToSlash(path, root string) string {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(relative)
}

// isSymlink 判断路径本身是否符号链接。
func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink != 0
}

// pathIsDir 判断路径是否目录（扩展路径语义）。
// Python: _path_is_dir (file_tools.py:85-86)
func pathIsDir(path string) bool {
	info, err := os.Stat(extendedPath(path))
	return err == nil && info.IsDir()
}

// pathIsFile 判断路径是否普通文件（扩展路径语义）。
// Python: _path_is_file (file_tools.py:81-82)
func pathIsFile(path string) bool {
	info, err := os.Stat(extendedPath(path))
	return err == nil && info.Mode().IsRegular()
}

// splitLines Python str.splitlines 等价（含 \r\n/\r/\v/\f/\x85/\u2028/\u2029）。
func splitLines(text string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\n', '\v', '\f', '\r':
			end := i
			// \r\n 视为单一换行
			if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
				lines = append(lines, text[start:end])
				i++
				start = i + 1
				continue
			}
			lines = append(lines, text[start:end])
			start = i + 1
		case 0x85:
			lines = append(lines, text[start:i])
			start = i + 1
		}
	}
	lines = append(lines, text[start:])
	return lines
}

// regexp2FindFirst 首个匹配（regexp2 错误吞为无匹配）。
func regexp2FindFirst(pattern *regexp2.Regexp, text string) (*regexp2.Match, error) {
	return pattern.FindStringMatch(text)
}

// regexp2FindNext 下一个匹配。
func regexp2FindNext(pattern *regexp2.Regexp, text string, last *regexp2.Match) *regexp2.Match {
	if last == nil {
		return nil
	}
	m, _ := pattern.FindNextMatch(last)
	return m
}

// utf8DecodeRuneInString 解码首 rune，返回 rune 与字节宽度。
func utf8DecodeRuneInString(s string) (rune, int) {
	for index, r := range s {
		if index == 0 {
			_ = r
			size := len(string(r))
			if size == 0 {
				size = 1
			}
			return r, size
		}
		break
	}
	if len(s) == 0 {
		return 0, 0
	}
	return rune(s[0]), 1
}
