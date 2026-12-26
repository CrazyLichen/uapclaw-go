// Windows Microsoft Edge 书签抓取 provider（整件）。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/browser_bookmarks.py
// （一比一移植，679 行）。
package personal_context

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// bookmarksBatchSize 批大小。Python: browser_bookmarks.py:33
const bookmarksBatchSize = 20

// bookmarksDefaultMaxItems 单 run 默认上限。Python: browser_bookmarks.py:34
const bookmarksDefaultMaxItems = 20

// bookmarksPageTimeoutSeconds 页面抓取超时。Python: browser_bookmarks.py:35
const bookmarksPageTimeoutSeconds = 8.0

// bookmarksMaxPageChars 页面正文字符上限。Python: browser_bookmarks.py:36
const bookmarksMaxPageChars = 12_000

// bookmarksMaxFileBytes 书签文件大小上限。Python: browser_bookmarks.py:37
const bookmarksMaxFileBytes = 16 * 1024 * 1024

// bookmarksMaxPageResponseBytes 页面响应上限。Python: browser_bookmarks.py:38
const bookmarksMaxPageResponseBytes = 4 * 1024 * 1024

// bookmarksPageChunkSize 页面流式块大小。Python: browser_bookmarks.py:39
const bookmarksPageChunkSize = 64 * 1024

// bookmarksMaxPageRedirects 页面重定向上限。Python: browser_bookmarks.py:40
const bookmarksMaxPageRedirects = 5

// bookmarksPageUserAgent 页面抓取 UA。Python: browser_bookmarks.py:41-45
const bookmarksPageUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) " +
	"AppleWebKit/537.36 (KHTML, like Gecko) " +
	"Chrome/126.0 Safari/537.36 PersonalContextBrowserBookmarks/1.0"

// bookmarksMaxIDChars / TitleChars / URLChars / FolderChars / DateAddedChars
// Python: browser_bookmarks.py:46-50
const (
	bookmarksMaxIDChars        = 256
	bookmarksMaxTitleChars     = 4_096
	bookmarksMaxURLChars       = 4_096
	bookmarksMaxFolderChars    = 4_096
	bookmarksMaxDateAddedChars = 128
)

// ──────────────────────────── 全局变量 ────────────────────────────

// bookmarksRootNames 顶层根显示名。Python: browser_bookmarks.py:51-55 _ROOT_NAMES
var bookmarksRootNames = map[string]string{
	"bookmark_bar": "收藏夹栏",
	"other":        "其他书签",
	"synced":       "移动设备书签",
}

// bookmarksURLRedactPattern 错误详情 URL 掩码。Python: browser_bookmarks.py:70-72
var bookmarksURLRedactPattern = regexp.MustCompile(`https?://\S+`)

// ──────────────────────────── 结构体 ────────────────────────────

// BrowserBookmarksFetchService 读取 Windows Edge 书签与可选的有界公开页面文本。
// Python: browser_bookmarks.py:515-517 BrowserBookmarksFetchService
type BrowserBookmarksFetchService struct {
	config *PersonalContextFetchServiceConfig
	home   string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewBrowserBookmarksFetchService 缝1 工厂注册体。
func NewBrowserBookmarksFetchService(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
	return &BrowserBookmarksFetchService{config: config, home: home}, nil
}

// PrepareRun 返回一次 run 的完整内存候选列表。
// Python: browser_bookmarks.py:518-586 prepare_run（六步一比一）
func (s *BrowserBookmarksFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	_ = runID
	if err := bookmarksValidateSelectionCursor(cursor); err != nil {
		return nil, err
	}
	bookmarksPath, profile, filters, includeSubfolders, fetchPageContent, err := bookmarksSourceValues(s.config)
	if err != nil {
		return nil, err
	}
	payload, err := RetryProviderRead(func() (any, error) {
		return bookmarksReadFile(bookmarksPath)
	}, RetryReadOptions{
		Provider:      "browser_bookmarks",
		OperationName: "bookmarks_file_read",
		Classify: func(err error) string {
			if reason := ClassifyFileError(err); reason != "" {
				return reason
			}
			return ClassifyPayloadError(err)
		},
	})
	if err != nil {
		return nil, bookmarksFetchError("Edge Bookmarks preparation failed", err)
	}
	bookmarks, err := bookmarksReadTree(payload)
	if err != nil {
		return nil, err
	}
	current := map[string]map[string]any{}
	for _, bookmark := range bookmarks {
		if !bookmarksFolderMatches(bookmark["folder_path"], filters, includeSubfolders) {
			continue
		}
		logicalID := bookmarksLogicalID(bookmark["url"])
		fingerprint := bookmarksCanonicalFingerprint(bookmark["title"], bookmark["url"], bookmark["folder_path"], bookmark["date_added"])
		candidateTime := bookmarksCandidateTime(bookmark["date_added"])
		if candidateTime == "" {
			// 与其他 provider 同规则：过滤 run 丢弃无时间条目；无过滤 run 保留
			// 显式「未知，按最旧」标记；告警保持跳过可见而非静默空 run。
			mode, _ := s.config.TimeRange["mode"].(string)
			if mode != "all" {
				logger.Warn(logger.ComponentAgentCore).
					Str("bookmark_id", bookmark["bookmark_id"]).
					Msg("browser_bookmarks bookmark has no usable date_added; skipping it")
				continue
			}
			candidateTime = feishuEpoch
		}
		candidate := map[string]any{
			"stable_id": logicalID, "revision_id": fingerprint,
			"candidate_time": candidateTime, "resource_lane": "bookmark",
			"locator": bookmark["url"], "bookmark": bookmark,
			"profile": profile, "fetch_page_content": fetchPageContent,
		}
		inRange, rangeErr := CandidateInTimeRange(candidateTime, s.config.TimeRange, runStartedAt)
		if rangeErr != nil {
			return nil, rangeErr
		}
		if inRange {
			current[logicalID] = candidate
		}
	}
	values := make([]map[string]any, 0, len(current))
	for _, value := range current {
		values = append(values, value)
	}
	maxItems := bookmarksDefaultMaxItems
	if s.config.MaxItemsPerRun != nil && *s.config.MaxItemsPerRun > 0 {
		maxItems = *s.config.MaxItemsPerRun
	}
	return SelectLatestCandidates(values, cursor, maxItems, includeFailed)
}

// Fetch 按候选顺序产出完整批次（可选页面抓取，失败降级 warning 态）。
// Python: browser_bookmarks.py:588-658 fetch
func (s *BrowserBookmarksFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	_ = runID
	var nextCursor map[string]any
	if cursor != nil {
		nextCursor = deepCopyMap(cursor)
	}
	if len(candidates) == 0 {
		return yield(&FetchBatch{BatchID: "batch-0", NextCursor: nextCursor})
	}
	for batchIndex := 0; batchIndex < len(candidates); batchIndex += bookmarksBatchSize {
		end := batchIndex + bookmarksBatchSize
		if end > len(candidates) {
			end = len(candidates)
		}
		chunk := candidates[batchIndex:end]
		items := make([]RawChangeItem, 0, len(chunk))
		successOffsets := make([]int, 0, len(chunk))
		failures := make([]map[string]any, 0)
		for offset, candidate := range chunk {
			bookmark, profile, fetchPageContent, itemRef, err := bookmarksValidatedCandidate(candidate)
			if err != nil {
				return err
			}
			page := map[string]any{
				"status": "disabled", "final_url": nil, "title": nil,
				"description": nil, "text": nil, "error": nil,
			}
			if fetchPageContent && bookmarksIsFetchableURL(bookmark["url"]) {
				fetched, fetchErr := bookmarksFetchPageContent(ctx, bookmark["url"])
				if fetchErr != nil {
					page = map[string]any{"status": "warning", "error": bookmarksSafeError(fetchErr)}
				} else {
					page = fetched
				}
			} else if fetchPageContent {
				page = map[string]any{
					"status": "skipped", "final_url": nil, "title": nil,
					"description": nil, "text": nil, "error": "unsupported URL scheme",
				}
			}
			item, itemErr := bookmarksChangeItem(bookmark, profile, page)
			if itemErr != nil {
				failures = append(failures, map[string]any{
					"offset": offset, "item_ref": itemRef,
					"code":    StatusCodeContextProactiveFetchExecutionError.Code(),
					"message": "条目读取或解析失败",
				})
				continue
			}
			items = append(items, *item)
			successOffsets = append(successOffsets, offset)
		}
		batch := &FetchBatch{
			BatchID:        fmt.Sprintf("batch-%d", batchIndex/bookmarksBatchSize),
			Items:          items,
			AttemptedCount: len(chunk),
			SuccessOffsets: successOffsets,
			Failures:       failures,
			NextCursor:     nextCursor,
		}
		if err := yield(batch); err != nil {
			return err
		}
	}
	return nil
}

// CommitRun 提交运行（书签 provider 无临时状态。Python: 无覆写 → base 空实现）。
func (s *BrowserBookmarksFetchService) CommitRun(ctx context.Context, runID string) error { return nil }

// AbortRun 中止运行（无临时状态，直接返回 nil）。
func (s *BrowserBookmarksFetchService) AbortRun(ctx context.Context, runID string) error { return nil }

// ──────────────────────────── 非导出函数 ────────────────────────────

// bookmarksFileError 文件执行错误。Python: browser_bookmarks.py:62-64
func bookmarksFileError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFileExecutionError, opts...)
}

// bookmarksFetchError 抓取执行错误。Python: browser_bookmarks.py:66-68
func bookmarksFetchError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// bookmarksSafeError 错误详情脱敏。Python: browser_bookmarks.py:70-73 _safe_error
func bookmarksSafeError(err error) string {
	message := bookmarksURLRedactPattern.ReplaceAllString(err.Error(), "<redacted-url>")
	compact := strings.Join(strings.Fields(message), " ")
	if compact == "" {
		return fmt.Sprintf("%T", err)
	}
	if len(compact) > 512 {
		return compact[:512]
	}
	return compact
}

// bookmarksCanonicalFingerprint 组合指纹。Python: browser_bookmarks.py:75-77
func bookmarksCanonicalFingerprint(values ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(values, "\n")))
	return hex.EncodeToString(sum[:])
}

// bookmarksLogicalID 逻辑标识。Python: browser_bookmarks.py:79-82
func bookmarksLogicalID(rawURL string) string {
	normalized := rawURL
	if parsed := bookmarksNormalizeURL(rawURL); parsed != "" {
		normalized = parsed
	} else {
		normalized = strings.TrimSpace(rawURL)
	}
	sum := sha256.Sum256([]byte(normalized))
	return fmt.Sprintf("browser_bookmarks:edge:%s", hex.EncodeToString(sum[:]))
}

// bookmarksNormalizeURL 安全 URL 归一化（拒绝畸形/带凭据 URL）。
// Python: browser_bookmarks.py:84-106 _normalize_bookmark_url
func bookmarksNormalizeURL(value string) string {
	text := strings.TrimSpace(value)
	parsed, err := url.Parse(text)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme == "http" || scheme == "https" {
		if parsed.Hostname() == "" || parsed.User != nil {
			return ""
		}
		host := strings.ToLower(parsed.Hostname())
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		// 非默认端口保留（Python: not ((http and 80) or (https and 443))）
		port := parsed.Port()
		isDefaultPort := (scheme == "http" && port == "80") || (scheme == "https" && port == "443")
		if port != "" && !isDefaultPort {
			host = host + ":" + port
		}
		path := parsed.Path
		if path == "" {
			path = "/"
		}
		result := scheme + "://" + host + path
		if parsed.RawQuery != "" {
			result += "?" + parsed.RawQuery
		}
		return result
	}
	if scheme == "" {
		return ""
	}
	return parsed.String()
}

// bookmarksRedactUserinfoURL 带凭据 URL 哈希化。Python: browser_bookmarks.py:108-117
func bookmarksRedactUserinfoURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.User == nil {
		return ""
	}
	sum := sha256.Sum256([]byte(rawURL))
	return "redacted-url:" + hex.EncodeToString(sum[:])
}

// bookmarksNormalizeFolderPath 文件夹路径归一（反斜杠 + 收藏栏别名）。
// Python: browser_bookmarks.py:119-126 _normalize_folder_path
func bookmarksNormalizeFolderPath(value any) (string, error) {
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("bookmark folder path must be a string")
	}
	parts := make([]string, 0)
	for _, part := range strings.Split(strings.ReplaceAll(text, "\\", "/"), "/") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) > 0 && parts[0] == "收藏栏" {
		parts[0] = bookmarksRootNames["bookmark_bar"]
	}
	return strings.Join(parts, "/"), nil
}

// bookmarksFolderMatches 文件夹过滤。Python: browser_bookmarks.py:128-135
func bookmarksFolderMatches(path string, filters []string, includeSubfolders bool) bool {
	if len(filters) == 0 {
		return true
	}
	normalized, err := bookmarksNormalizeFolderPath(path)
	if err != nil {
		return false
	}
	for _, folder := range filters {
		if normalized == folder || (includeSubfolders && strings.HasPrefix(normalized, folder+"/")) {
			return true
		}
	}
	return false
}

// bookmarksDateSortValue date_added 数值化（非法 -1）。Python: browser_bookmarks.py:137-142
func bookmarksDateSortValue(value string) int64 {
	var parsed int64
	if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &parsed); err != nil {
		return -1
	}
	return parsed
}

// bookmarksCandidateTime 1601 纪元微秒 → RFC3339（读不出回空）。
// Python: browser_bookmarks.py:144-156 _bookmark_candidate_time
func bookmarksCandidateTime(value string) string {
	microseconds := bookmarksDateSortValue(value)
	if microseconds < 0 {
		return ""
	}
	epoch := time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC)
	// time.Duration 上限 ~292 年，1601 纪元秒数直乘仍会溢出 → Unix 秒算术
	seconds := microseconds / 1_000_000
	nanos := (microseconds % 1_000_000) * 1000
	return githubFormatCandidateTime(time.Unix(epoch.Unix()+seconds, nanos))
}

// bookmarksBoundedText 有界文本（可回退）。Python: browser_bookmarks.py:158-167
func bookmarksBoundedText(value any, name string, limit int, fallback string) (string, error) {
	if value == nil {
		if fallback != "" || fallback == "" && name == "" {
			return fallback, nil
		}
		return fallback, nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("bookmark %s must be a string", name)
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", fmt.Errorf("bookmark %s must be a non-empty string", name)
	}
	if len(trimmed) > limit {
		return "", fmt.Errorf("bookmark %s exceeds the size limit", name)
	}
	return text, nil
}

// bookmarksSourceValues 源配置解析。Python: browser_bookmarks.py:169-202
// （bookmarks_path 默认值已在 config.go 归一化时回填——挂账④ 已回收）
func bookmarksSourceValues(config *PersonalContextFetchServiceConfig) (string, string, []string, bool, bool, error) {
	source := config.Source
	if source == nil {
		return "", "", nil, false, false, bookmarksFetchError("browser bookmarks source is invalid", nil)
	}
	rawPath, _ := source["bookmarks_path"].(string)
	if strings.TrimSpace(rawPath) == "" {
		return "", "", nil, false, false, bookmarksFetchError("browser bookmarks path is missing", nil)
	}
	expanded := localFilesExpandUser(rawPath)
	bookmarksPath, err := filepath.Abs(expanded)
	if err != nil || !filepath.IsAbs(rawPath) {
		return "", "", nil, false, false, bookmarksFetchError("browser bookmarks path must be absolute", nil)
	}
	profile := candidateString(source, "profile")
	if profile == "" {
		profile = "Default"
	}
	filters := make([]string, 0)
	rawFilters, _ := source["bookmark_folder_paths"].([]any)
	for _, item := range rawFilters {
		text, ok := item.(string)
		if !ok {
			return "", "", nil, false, false, bookmarksFetchError("bookmark folder path is invalid",
				fmt.Errorf("bookmark folder path must be a string"))
		}
		for _, path := range bookmarksFolderSplitPattern.Split(text, -1) {
			filterPath, normErr := bookmarksNormalizeFolderPath(path)
			if normErr != nil {
				return "", "", nil, false, false, bookmarksFetchError("bookmark folder path is invalid", normErr)
			}
			if filterPath != "" && !containsString(filters, filterPath) {
				filters = append(filters, filterPath)
			}
		}
	}
	includeSubfolders, subOK := source["include_subfolders"].(bool)
	fetchPageContent, pageOK := source["fetch_page_content"].(bool)
	if !subOK || !pageOK {
		return "", "", nil, false, false, bookmarksFetchError("bookmark boolean options are invalid", nil)
	}
	return bookmarksPath, strings.TrimSpace(profile), filters, includeSubfolders, fetchPageContent, nil
}

// bookmarksReadFile 有界读取 Edge Bookmarks JSON。Python: browser_bookmarks.py:204-217
func bookmarksReadFile(path string) (any, error) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return nil, bookmarksFileError("Edge Bookmarks file is missing", nil)
	}
	if info.Size() > bookmarksMaxFileBytes {
		return nil, bookmarksFileError("Edge Bookmarks file exceeds the size limit", nil)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, bookmarksFileError("Edge Bookmarks file could not be read", err)
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, bookmarksFileError("Edge Bookmarks file is not valid JSON", err)
	}
	return payload, nil
}

// bookmarksReadTree 遍历 roots 树产出书签平表。Python: browser_bookmarks.py:265-287
func bookmarksReadTree(payload any) ([]map[string]string, error) {
	root, ok := payload.(map[string]any)
	if !ok {
		return nil, bookmarksFileError("Edge Bookmarks JSON root is invalid", nil)
	}
	roots, ok := root["roots"].(map[string]any)
	if !ok || len(roots) == 0 {
		return nil, bookmarksFileError("Edge Bookmarks JSON has no valid roots", nil)
	}
	result := make([]map[string]string, 0)
	// map 迭代无序 → 按键名排序保持确定性（Python dict 保序插入；Go 补排序）
	rootKeys := make([]string, 0, len(roots))
	for key := range roots {
		rootKeys = append(rootKeys, key)
	}
	for i := 1; i < len(rootKeys); i++ {
		for j := i; j > 0 && rootKeys[j] < rootKeys[j-1]; j-- {
			rootKeys[j], rootKeys[j-1] = rootKeys[j-1], rootKeys[j]
		}
	}
	for _, key := range rootKeys {
		rootNode, ok := roots[key].(map[string]any)
		if !ok {
			return nil, bookmarksFileError("Edge Bookmarks root is invalid", nil)
		}
		rootName := candidateString(rootNode, "name")
		if rootName == "" {
			rootName = bookmarksRootNames[key]
		}
		if rootName == "" {
			rootName = key
		}
		node := rootNode
		if _, hasName := node["name"]; !hasName {
			copied := deepCopyMap(rootNode)
			copied["name"] = rootName
			node = copied
		}
		if err := bookmarksWalkNode(node, nil, &result); err != nil {
			return nil, bookmarksFileError("Edge Bookmarks tree structure is invalid", err)
		}
	}
	return result, nil
}

// bookmarksWalkNode 递归收集 folder/url 节点。Python: browser_bookmarks.py:223-263
func bookmarksWalkNode(node map[string]any, folders []string, output *[]map[string]string) error {
	nodeType := candidateString(node, "type")
	if nodeType == "folder" {
		children, ok := node["children"].([]any)
		if !ok {
			return fmt.Errorf("bookmark folder must contain children")
		}
		name := candidateString(node, "name")
		childFolders := folders
		if strings.TrimSpace(name) != "" {
			childFolders = append(append([]string{}, folders...), strings.TrimSpace(name))
		}
		for _, childAny := range children {
			child, ok := childAny.(map[string]any)
			if !ok {
				return fmt.Errorf("bookmark node must be an object")
			}
			if err := bookmarksWalkNode(child, childFolders, output); err != nil {
				return err
			}
		}
		return nil
	}
	if nodeType != "url" {
		return fmt.Errorf("bookmark node type is invalid")
	}
	bookmarkID, err := bookmarksBoundedText(node["id"], "ID", bookmarksMaxIDChars, "")
	if err != nil {
		return err
	}
	rawURL, err := bookmarksBoundedText(node["url"], "URL", bookmarksMaxURLChars, "")
	if err != nil {
		return err
	}
	redactedURL := bookmarksRedactUserinfoURL(rawURL)
	normalizedURL := bookmarksNormalizeURL(rawURL)
	finalURL := rawURL
	if redactedURL != "" {
		finalURL = redactedURL
	} else if normalizedURL != "" {
		finalURL = normalizedURL
	}
	title, err := bookmarksBoundedText(node["name"], "title", bookmarksMaxTitleChars, finalURL)
	if err != nil {
		return err
	}
	if title == "" {
		title = finalURL
	}
	folderParts := make([]string, 0)
	for _, part := range folders {
		if part != "" {
			folderParts = append(folderParts, part)
		}
	}
	folderPath := strings.Join(folderParts, "/")
	if len(folderPath) > bookmarksMaxFolderChars {
		return fmt.Errorf("bookmark folder path exceeds the size limit")
	}
	dateAddedRaw, exists := node["date_added"]
	if !exists || dateAddedRaw == nil || dateAddedRaw == true || dateAddedRaw == false {
		return fmt.Errorf("bookmark date_added is invalid")
	}
	dateAddedText := fmt.Sprintf("%v", dateAddedRaw)
	if len(strings.TrimSpace(dateAddedText)) > bookmarksMaxDateAddedChars {
		return fmt.Errorf("bookmark date_added exceeds the size limit")
	}
	displayTitle := title
	if displayTitle == "" {
		displayTitle = finalURL
	}
	*output = append(*output, map[string]string{
		"bookmark_id": bookmarkID,
		"title":       displayTitle,
		"url":         finalURL,
		"folder_path": folderPath,
		"date_added":  dateAddedText,
	})
	return nil
}

// bookmarksValidateSelectionCursor 游标仅允许 _selection。Python: browser_bookmarks.py:289-294
func bookmarksValidateSelectionCursor(cursor map[string]any) error {
	if cursor == nil {
		return nil
	}
	for key := range cursor {
		if key != "_selection" {
			return fmt.Errorf("browser bookmarks cursor contains unsupported fields")
		}
	}
	return nil
}

// bookmarksPageValue 页面字段读取。Python: browser_bookmarks.py:296-300
func bookmarksPageValue(page map[string]any, name string) any {
	if page == nil {
		return nil
	}
	return page[name]
}

// bookmarksPageMarkdown 书签 markdown 组装。Python: browser_bookmarks.py:302-330
func bookmarksPageMarkdown(bookmark map[string]string, page map[string]any) string {
	lines := []string{
		fmt.Sprintf("# %s", bookmark["title"]),
		"",
		"- Browser: Microsoft Edge",
		fmt.Sprintf("- Folder: %s", orString(bookmark["folder_path"], "(root)")),
		fmt.Sprintf("- URL: %s", bookmark["url"]),
		fmt.Sprintf("- Added At: %s", orString(bookmark["date_added"], "(missing)")),
	}
	status := "disabled"
	if raw := bookmarksPageValue(page, "status"); raw != nil {
		status = fmt.Sprintf("%v", raw)
	}
	if status == "ok" || status == "warning" || status == "skipped" {
		lines = append(lines, "", "## Web Page", "", fmt.Sprintf("- Fetch Status: %s", status))
		for _, pair := range []struct{ label, key string }{
			{"Final URL", "final_url"}, {"Page Title", "title"}, {"Page Description", "description"},
		} {
			if value := bookmarksPageValue(page, pair.key); value != nil {
				lines = append(lines, fmt.Sprintf("- %s: %s", pair.label, truncateText(fmt.Sprintf("%v", value), 2048)))
			}
		}
		if value := bookmarksPageValue(page, "error"); value != nil {
			lines = append(lines, fmt.Sprintf("- Page fetch warning: %s", truncateText(fmt.Sprintf("%v", value), 512)))
		}
		if text, ok := bookmarksPageValue(page, "text").(string); ok && strings.TrimSpace(text) != "" {
			lines = append(lines, "", "## Extracted Text", "", truncateText(text, bookmarksMaxPageChars))
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// bookmarksChangeItem 书签 → RawChangeItem。Python: browser_bookmarks.py:332-392
func bookmarksChangeItem(bookmark map[string]string, profile string, page map[string]any) (*RawChangeItem, error) {
	logicalID := bookmarksLogicalID(bookmark["url"])
	fingerprint := bookmarksCanonicalFingerprint(bookmark["title"], bookmark["url"], bookmark["folder_path"], bookmark["date_added"])
	pageStatus := "disabled"
	if raw := bookmarksPageValue(page, "status"); raw != nil {
		pageStatus = fmt.Sprintf("%v", raw)
	}
	metadata := map[string]any{
		"bookmark_id":       bookmark["bookmark_id"],
		"profile":           profile,
		"title":             bookmark["title"],
		"url":               bookmark["url"],
		"folder_path":       bookmark["folder_path"],
		"date_added":        bookmark["date_added"],
		"page_fetch_status": pageStatus,
	}
	for _, pair := range []struct{ name, key string }{
		{"final_url", "page_final_url"}, {"title", "page_title"},
		{"description", "page_description"}, {"error", "page_fetch_error"},
	} {
		if value, ok := bookmarksPageValue(page, pair.name).(string); ok && value != "" {
			metadata[pair.key] = truncateText(value, 512)
		}
	}
	title := bookmark["title"]
	content := bookmarksPageMarkdown(bookmark, page)
	return &RawChangeItem{
		LogicalID:   logicalID,
		RevisionID:  fingerprint,
		Operation:   "upsert",
		Title:       &title,
		Content:     &content,
		OriginalRef: bookmark["url"],
		Metadata:    metadata,
	}, nil
}

// bookmarksExtractPage HTML 提取（标题/description/article 正文）。
// Python: browser_bookmarks.py:394-423 _extract_page
func bookmarksExtractPage(htmlText string, finalURL string) map[string]any {
	document, err := xhtml.Parse(strings.NewReader(htmlText))
	if err != nil || document == nil {
		return map[string]any{
			"status": "ok", "final_url": finalURL, "title": nil,
			"description": nil, "text": nil, "error": nil,
		}
	}
	var title, description string
	textRoot := document
	var remove func(node *xhtml.Node)
	remove = func(node *xhtml.Node) {
		var next *xhtml.Node
		for child := node.FirstChild; child != nil; child = next {
			next = child.NextSibling
			if child.Type == xhtml.ElementNode {
				switch strings.ToLower(child.Data) {
				case "script", "style", "noscript", "svg", "canvas":
					node.RemoveChild(child)
					continue
				}
			}
			remove(child)
		}
	}
	remove(document)
	var collect func(node *xhtml.Node)
	collect = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode {
			name := strings.ToLower(node.Data)
			switch name {
			case "title":
				if title == "" {
					title = strings.Join(strings.Fields(extractNodeText(node)), " ")
				}
			case "meta":
				var isDescription bool
				var content string
				for _, attr := range node.Attr {
					switch attr.Key {
					case "name":
						if attr.Val == "description" {
							isDescription = true
						}
					case "property":
						if attr.Val == "og:description" || attr.Val == "twitter:description" {
							isDescription = true
						}
					case "content":
						content = attr.Val
					}
				}
				if isDescription && description == "" {
					description = strings.Join(strings.Fields(content), " ")
				}
			case "article", "main", "body":
				if (name == "article" || name == "main" || name == "body") && textRoot == document {
					// Python: soup.find("article") or soup.find("main") or soup.body or soup
					textRoot = node
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collect(child)
		}
	}
	collect(document)
	var lines []string
	var walkText func(node *xhtml.Node)
	walkText = func(node *xhtml.Node) {
		if node.Type == xhtml.TextNode {
			lines = append(lines, strings.Join(strings.Fields(node.Data), " "))
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walkText(child)
		}
	}
	walkText(textRoot)
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		if line != "" {
			cleaned = append(cleaned, line)
		}
	}
	text := strings.Join(cleaned, "\n")
	resultTitle := truncateText(title, 512)
	resultDescription := truncateText(description, 2000)
	resultText := truncateText(text, bookmarksMaxPageChars)
	var titleAny, descriptionAny, textAny any
	if resultTitle != "" {
		titleAny = resultTitle
	}
	if resultDescription != "" {
		descriptionAny = resultDescription
	}
	if resultText != "" {
		textAny = resultText
	}
	return map[string]any{
		"status": "ok", "final_url": finalURL, "title": titleAny,
		"description": descriptionAny, "text": textAny, "error": nil,
	}
}

// extractNodeText 拼接节点全部文本。
func extractNodeText(node *xhtml.Node) string {
	var builder strings.Builder
	var walk func(n *xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.TextNode {
			builder.WriteString(n.Data)
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(node)
	return builder.String()
}

// bookmarksFetchPageContent 带重试预算的页面抓取。Python: browser_bookmarks.py:425-431
func bookmarksFetchPageContent(ctx context.Context, rawURL string) (map[string]any, error) {
	result, err := RetryProviderRead(func() (map[string]any, error) {
		return bookmarksFetchPageContentOnce(ctx, rawURL)
	}, RetryReadOptions{
		Provider:      "browser_bookmarks",
		OperationName: "page_http_read",
		Classify:      ClassifyTransportError,
	})
	return result, err
}

// bookmarksFetchPageContentOnce 单次页面抓取（重定向环检测 + Content-Type 白名单）。
// Python: browser_bookmarks.py:434-499 _fetch_page_content_once
func bookmarksFetchPageContentOnce(ctx context.Context, rawURL string) (map[string]any, error) {
	parsed, err := url.Parse(rawURL)
	scheme := ""
	if err == nil {
		scheme = strings.ToLower(parsed.Scheme)
	}
	if (scheme != "http" && scheme != "https") || parsed.Hostname() == "" {
		return map[string]any{
			"status": "skipped", "final_url": nil, "title": nil,
			"description": nil, "text": nil, "error": "unsupported URL scheme",
		}, nil
	}
	if parsed.User != nil {
		return map[string]any{
			"status": "skipped", "final_url": nil, "title": nil,
			"description": nil, "text": nil, "error": "URL credentials are not allowed",
		}, nil
	}
	httpClient := &http.Client{
		Timeout: time.Duration(bookmarksPageTimeoutSeconds * float64(time.Second)),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse // 手动重定向链（allow_redirects=False）
		},
	}
	currentURL := bookmarksNormalizeURL(rawURL)
	if currentURL == "" {
		currentURL = rawURL
	}
	visited := map[string]bool{currentURL: true}
	for redirectCount := 0; redirectCount <= bookmarksMaxPageRedirects; redirectCount++ {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, currentURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("User-Agent", bookmarksPageUserAgent)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		response, doErr := httpClient.Do(req)
		if doErr != nil {
			return nil, doErr
		}
		switch response.StatusCode {
		case 301, 302, 303, 307, 308:
			if redirectCount >= bookmarksMaxPageRedirects {
				_ = response.Body.Close()
				return nil, fmt.Errorf("page has too many redirects")
			}
			location := response.Header.Get("Location")
			_ = response.Body.Close()
			if strings.TrimSpace(location) == "" {
				return nil, fmt.Errorf("page redirect is missing a target")
			}
			redirectURL := resolveRelativeURL(currentURL, strings.TrimSpace(location))
			if !bookmarksIsFetchableURL(redirectURL) {
				return nil, fmt.Errorf("page redirect target is not allowed")
			}
			normalizedRedirect := bookmarksNormalizeURL(redirectURL)
			if normalizedRedirect == "" {
				return nil, fmt.Errorf("page redirect target is not allowed")
			}
			if visited[normalizedRedirect] {
				return nil, fmt.Errorf("page redirect loop detected")
			}
			visited[normalizedRedirect] = true
			currentURL = normalizedRedirect
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			return nil, &httpStatusError{status: response.StatusCode, err: fmt.Errorf("page returned an unsuccessful HTTP status %d", response.StatusCode)}
		}
		contentType := strings.ToLower(response.Header.Get("Content-Type"))
		if contentType != "" && !strings.HasPrefix(contentType, "text/") &&
			!strings.Contains(contentType, "html") && !strings.Contains(contentType, "xml") {
			_ = response.Body.Close()
			return nil, fmt.Errorf("page content type is not text or HTML")
		}
		body, readErr := bookmarksReadResponseBody(response)
		_ = response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		finalURL := currentURL
		return bookmarksExtractPage(string(body), finalURL), nil
	}
	return nil, fmt.Errorf("page has too many redirects")
}

// bookmarksReadResponseBody 有界页面响应读取。Python: browser_bookmarks.py:355-392
func bookmarksReadResponseBody(response *http.Response) ([]byte, error) {
	if contentLength := response.Header.Get("Content-Length"); contentLength != "" {
		size, parseErr := parsePositiveInt(contentLength)
		if parseErr != nil {
			return nil, fmt.Errorf("page response has an invalid size")
		}
		if size > bookmarksMaxPageResponseBytes {
			return nil, fmt.Errorf("page response exceeds the size limit")
		}
	}
	chunks := make([][]byte, 0, 16)
	total := 0
	buf := make([]byte, bookmarksPageChunkSize)
	for {
		n, readErr := response.Body.Read(buf)
		if n > 0 {
			total += n
			if total > bookmarksMaxPageResponseBytes {
				return nil, fmt.Errorf("page response exceeds the size limit")
			}
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			chunks = append(chunks, chunk)
		}
		if readErr == io.EOF {
			return bytes.Join(chunks, nil), nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

// bookmarksIsFetchableURL 可抓取 URL 判定。Python: browser_bookmarks.py:501-513
func bookmarksIsFetchableURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return (scheme == "http" || scheme == "https") && parsed.Hostname() != "" &&
		parsed.User == nil && bookmarksNormalizeURL(rawURL) != ""
}

// bookmarksValidatedCandidate 候选校验。Python: browser_bookmarks.py:660-679
func bookmarksValidatedCandidate(candidate map[string]any) (map[string]string, string, bool, string, error) {
	// Python: dict[str, str] 形态（PrepareRun 平表直存）
	rawBookmark, ok := candidate["bookmark"].(map[string]string)
	if !ok {
		return nil, "", false, "", bookmarksFetchError("bookmark candidate has no source item", nil)
	}
	bookmark := rawBookmark
	for _, fieldName := range []string{"bookmark_id", "title", "url", "folder_path", "date_added"} {
		if strings.TrimSpace(bookmark[fieldName]) == "" {
			return nil, "", false, "", bookmarksFetchError("bookmark candidate source item is invalid", nil)
		}
	}
	profile, ok := candidate["profile"].(string)
	if !ok || strings.TrimSpace(profile) == "" {
		return nil, "", false, "", bookmarksFetchError("bookmark candidate profile is invalid", nil)
	}
	fetchPageContent, ok := candidate["fetch_page_content"].(bool)
	if !ok {
		return nil, "", false, "", bookmarksFetchError("bookmark candidate page setting is invalid", nil)
	}
	itemRef, ok := candidate["stable_id"].(string)
	if !ok || strings.TrimSpace(itemRef) == "" || len(itemRef) > 256 {
		return nil, "", false, "", bookmarksFetchError("bookmark candidate stable ID is invalid", nil)
	}
	return bookmark, profile, fetchPageContent, itemRef, nil
}

// bookmarksFolderSplitPattern 文件夹过滤器分隔（中英文逗号）。Python: browser_bookmarks.py:184
var bookmarksFolderSplitPattern = regexp.MustCompile(`[,，]`)
