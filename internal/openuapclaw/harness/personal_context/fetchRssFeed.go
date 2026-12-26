// RSS/Atom feed 抓取 provider（整件）。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/rss_feed.py（一比一移植，
// 558 行：RssFeedFetchService + 模块级助手）。
package personal_context

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	xhtml "golang.org/x/net/html"
)

// ──────────────────────────── 常量 ────────────────────────────

// rssBatchSize 批大小。Python: rss_feed.py:30 _BATCH_SIZE
const rssBatchSize = 20

// rssDefaultMaxItems 单 run 默认上限。Python: rss_feed.py:31
const rssDefaultMaxItems = 20

// rssMaxRedirects 最大重定向次数。Python: rss_feed.py:32
const rssMaxRedirects = 5

// rssMaxResponseBytes 响应体上限（16MiB）。Python: rss_feed.py:33
const rssMaxResponseBytes = 16 * 1024 * 1024

// rssMaxRawBytes 原始快照上限（2MiB）。Python: rss_feed.py:34
const rssMaxRawBytes = 2 * 1024 * 1024

// rssMaxContentChars 内容字符上限。Python: rss_feed.py:35
const rssMaxContentChars = 2_000_000

// rssMaxTextFieldChars 文本字段上限。Python: rss_feed.py:36
const rssMaxTextFieldChars = 4_096

// rssRequestTimeoutSeconds 请求超时。Python: rss_feed.py:37
const rssRequestTimeoutSeconds = 30

// rssUserAgent 请求 UA。Python: rss_feed.py:38 _USER_AGENT
const rssUserAgent = "openjiuwen-personal-context/1.0"

// ──────────────────────────── 全局变量 ────────────────────────────

// rssUnsafeXMLDeclarationPattern 危险 XML 声明（DOCTYPE/ENTITY）。
// Python: rss_feed.py:39 _UNSAFE_XML_DECLARATION
var rssUnsafeXMLDeclarationPattern = regexp.MustCompile(`(?i)<!\s*(?:DOCTYPE|ENTITY)\b`)

// ──────────────────────────── 结构体 ────────────────────────────

// RssFeedFetchService 读取一个 HTTPS RSS/Atom feed（免登录、无持久 cookie）。
// Python: rss_feed.py:41-42 RssFeedFetchService
type RssFeedFetchService struct {
	config *PersonalContextFetchServiceConfig
	home   string
}

// rssElement XML 元素树节点（ElementTree.Element 等价最小面）。
type rssElement struct {
	// Tag 本地化前的原始标签名
	Tag string
	// Attrs 属性表
	Attrs map[string]string
	// Children 子元素
	Children []*rssElement
	// Text 元素直接文本（不含子元素）
	Text string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewRssFeedFetchService 缝1 工厂注册体。
func NewRssFeedFetchService(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
	return &RssFeedFetchService{config: config, home: home}, nil
}

// PrepareRun 返回一次 run 的完整内存候选列表。
// Python: rss_feed.py:53-90 prepare_run
func (s *RssFeedFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	_ = runID
	if err := rssValidateSelectionCursor(cursor); err != nil {
		return nil, err
	}
	feedURL, err := rssSourceURL(s.config)
	if err != nil {
		return nil, err
	}
	body, err := rssRequestFeed(ctx, feedURL)
	if err != nil {
		return nil, err
	}
	_, _, candidates, err := rssParseFeed(body, feedURL, s.config.TimeRange, runStartedAt)
	if err != nil {
		return nil, err
	}
	maxItems := rssDefaultMaxItems
	if s.config.MaxItemsPerRun != nil && *s.config.MaxItemsPerRun > 0 {
		maxItems = *s.config.MaxItemsPerRun
	}
	return SelectLatestCandidates(candidates, cursor, maxItems, includeFailed)
}

// Fetch 按候选顺序产出完整批次（纯内容转换，无网络）。
// Python: rss_feed.py:92-138 fetch
func (s *RssFeedFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	_ = runID
	var nextCursor map[string]any
	if cursor != nil {
		nextCursor = deepCopyMap(cursor)
	}
	if len(candidates) == 0 {
		return yield(&FetchBatch{BatchID: "batch-0", NextCursor: nextCursor})
	}
	for index := 0; index < len(candidates); index += rssBatchSize {
		end := index + rssBatchSize
		if end > len(candidates) {
			end = len(candidates)
		}
		chunk := candidates[index:end]
		items := make([]RawChangeItem, 0, len(chunk))
		successOffsets := make([]int, 0, len(chunk))
		failures := make([]map[string]any, 0)
		for offset, candidate := range chunk {
			itemRef, err := rssValidatedCandidateItemRef(candidate)
			if err != nil {
				// Python: except (TypeError, ValueError) → 记账
				failures = append(failures, map[string]any{
					"offset":   offset,
					"item_ref": itemRef,
					"code":     StatusCodeContextProactiveFetchExecutionError.Code(),
					"message":  "条目读取或解析失败",
				})
				continue
			}
			item, err := rssChangeItem(candidate)
			if err != nil {
				failures = append(failures, map[string]any{
					"offset":   offset,
					"item_ref": itemRef,
					"code":     StatusCodeContextProactiveFetchExecutionError.Code(),
					"message":  "条目读取或解析失败",
				})
				continue
			}
			items = append(items, *item)
			successOffsets = append(successOffsets, offset)
		}
		batch := &FetchBatch{
			BatchID:        fmt.Sprintf("batch-%d", index/rssBatchSize),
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

// CommitRun 提交运行（RSS provider 无临时状态。Python: rss_feed.py 无覆写 → base 空实现）。
func (s *RssFeedFetchService) CommitRun(ctx context.Context, runID string) error { return nil }

// AbortRun 中止运行（无临时状态，直接返回 nil）。
func (s *RssFeedFetchService) AbortRun(ctx context.Context, runID string) error { return nil }

// ──────────────────────────── 非导出函数 ────────────────────────────

// rssFetchError 抓取执行错误。Python: rss_feed.py:141-143 _fetch_error
func rssFetchError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// rssSourceURL 提取并归一化 feed_url。Python: rss_feed.py:145-150 _source_url
func rssSourceURL(config *PersonalContextFetchServiceConfig) (string, error) {
	value, _ := config.Source["feed_url"].(string)
	if strings.TrimSpace(value) == "" {
		return "", rssFetchError("RSS feed URL is invalid", nil)
	}
	normalized, err := rssNormalizeURL(strings.TrimSpace(value), "feed_url")
	if err != nil {
		return "", rssFetchError("RSS feed URL is invalid", err)
	}
	return normalized, nil
}

// rssNormalizeURL 强制 https、禁 userinfo/自定义端口。Python: rss_feed.py:152-165 _normalize_url
func rssNormalizeURL(value string, name string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return "", fmt.Errorf("%s must be an https URL", name)
	}
	if parsed.Scheme != "https" || parsed.Host == "" || parsed.Hostname() == "" {
		return "", fmt.Errorf("%s must be an https URL", name)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("%s must not contain userinfo", name)
	}
	if parsed.Port() != "" {
		return "", fmt.Errorf("%s must not contain a custom port", name)
	}
	normalized := url.URL{Scheme: "https", Host: parsed.Host, Path: parsed.Path, RawQuery: parsed.RawQuery}
	if normalized.Path == "" {
		normalized.Path = "/"
	}
	return normalized.String(), nil
}

// rssValidateSelectionCursor 游标仅允许 _selection。Python: rss_feed.py:167-172
func rssValidateSelectionCursor(cursor map[string]any) error {
	if cursor == nil {
		return nil
	}
	for key := range cursor {
		if key != "_selection" {
			return fmt.Errorf("RSS feed cursor contains unsupported fields")
		}
	}
	return nil
}

// rssRequestFeed 带重试预算的 feed 拉取。Python: rss_feed.py:174-188 _request_feed
func rssRequestFeed(ctx context.Context, feedURL string) ([]byte, error) {
	result, err := RetryProviderRead(func() ([]byte, error) {
		return rssRequestFeedOnce(ctx, feedURL)
	}, RetryReadOptions{
		Provider:      "rss_feed",
		OperationName: "feed_http_read",
		Classify: func(err error) string {
			if reason := ClassifyTransportError(err); reason != "" {
				return reason
			}
			return ClassifyPayloadError(err)
		},
	})
	if err != nil {
		return nil, rssFetchError("RSS feed request failed", err)
	}
	return result, nil
}

// rssRequestFeedOnce 单次拉取（手动重定向链，重定向目标同样 https 归一化校验）。
// Python: rss_feed.py:190-218 _request_feed_once
func rssRequestFeedOnce(ctx context.Context, feedURL string) ([]byte, error) {
	currentURL := feedURL
	httpClient := &http.Client{Timeout: rssRequestTimeoutSeconds * time.Second}
	for redirectCount := 0; redirectCount <= rssMaxRedirects; redirectCount++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, currentURL, nil)
		if err != nil {
			return nil, rssFetchError("RSS feed request failed", err)
		}
		req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml")
		req.Header.Set("User-Agent", rssUserAgent)
		response, err := httpClient.Do(req)
		if err != nil {
			return nil, rssFetchError("RSS feed request failed", err)
		}
		switch response.StatusCode {
		case 301, 302, 303, 307, 308:
			if redirectCount >= rssMaxRedirects {
				_ = response.Body.Close()
				return nil, rssFetchError("RSS feed redirected too many times", nil)
			}
			location := response.Header.Get("Location")
			_ = response.Body.Close()
			if strings.TrimSpace(location) == "" {
				return nil, rssFetchError("RSS feed redirect is invalid", nil)
			}
			next := resolveRelativeURL(currentURL, location)
			currentURL, err = rssNormalizeURL(next, "redirect target")
			if err != nil {
				return nil, rssFetchError("RSS feed redirect is invalid", err)
			}
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			return nil, &httpStatusError{status: response.StatusCode, err: fmt.Errorf("RSS feed returned an unsuccessful HTTP status %d: %s", response.StatusCode, truncateText(string(body), 128))}
		}
		body, err := rssReadResponseBody(response)
		_ = response.Body.Close()
		if err != nil {
			return nil, err
		}
		if len(body) == 0 {
			return nil, io.EOF // Python: EOFError("RSS feed response body is empty")
		}
		return body, nil
	}
	return nil, rssFetchError("RSS feed redirected too many times", nil)
}

// rssReadResponseBody 有界响应体读取。Python: rss_feed.py:220-257 _read_response_body
func rssReadResponseBody(response *http.Response) ([]byte, error) {
	if contentLength := response.Header.Get("Content-Length"); contentLength != "" {
		size, err := parsePositiveInt(contentLength)
		if err != nil {
			return nil, rssFetchError("RSS feed response size is invalid", err)
		}
		if size > rssMaxResponseBytes {
			return nil, rssFetchError("RSS feed response exceeds the size limit", nil)
		}
	}
	chunks := make([][]byte, 0, 16)
	total := 0
	buf := make([]byte, 64*1024)
	for {
		n, readErr := response.Body.Read(buf)
		if n > 0 {
			total += n
			if total > rssMaxResponseBytes {
				return nil, rssFetchError("RSS feed response exceeds the size limit", nil)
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

// rssParseFeed 解析 RSS/Atom 并产出候选（stable_id 去重取最新时间）。
// Python: rss_feed.py:259-311 _parse_feed
func rssParseFeed(body []byte, feedURL string, timeRange map[string]any, runStartedAt time.Time) (string, string, []map[string]any, error) {
	if rssUnsafeXMLDeclarationPattern.Match(body) {
		return "", "", nil, fmt.Errorf("RSS feed XML declarations are not allowed")
	}
	root, err := rssParseXML(body)
	if err != nil {
		return "", "", nil, fmt.Errorf("RSS feed XML is invalid")
	}

	rootName := rssLocalName(root.Tag)
	var feedType string
	var container *rssElement
	var entriesParent *rssElement
	var entryName string
	switch rootName {
	case "feed":
		feedType = "atom"
		container = root
		entriesParent = root
		entryName = "entry"
	case "rss", "rdf":
		feedType = "rss"
		container = rssFirstChild(root, "channel")
		if container == nil {
			container = root
		}
		if rootName == "rdf" {
			entriesParent = root
		} else {
			entriesParent = container
		}
		entryName = "item"
	default:
		return "", "", nil, fmt.Errorf("RSS feed root element is unsupported")
	}

	feedTitle := rssChildText(container, "title")
	entries := make([]*rssElement, 0)
	for _, child := range entriesParent.Children {
		if rssLocalName(child.Tag) == entryName {
			entries = append(entries, child)
		}
	}
	if len(entries) == 0 {
		return "", "", nil, fmt.Errorf("RSS feed contains no entries")
	}

	candidatesByID := map[string]map[string]any{}
	var order []string
	for _, entry := range entries {
		candidate, err := rssEntryCandidate(entry, feedType, feedTitle, feedURL, timeRange, runStartedAt)
		if err != nil {
			return "", "", nil, err
		}
		if candidate == nil {
			continue
		}
		stableID := candidateString(candidate, "stable_id")
		previous, exists := candidatesByID[stableID]
		if !exists {
			candidatesByID[stableID] = candidate
			order = append(order, stableID)
			continue
		}
		newer, _ := rssTimeValue(candidateString(candidate, "candidate_time"))
		older, _ := rssTimeValue(candidateString(previous, "candidate_time"))
		if newer >= older {
			candidatesByID[stableID] = candidate
		}
	}
	candidates := make([]map[string]any, 0, len(order))
	for _, id := range order {
		candidates = append(candidates, candidatesByID[id])
	}
	return feedType, feedTitle, candidates, nil
}

// rssEntryCandidate 单条目候选构造。Python: rss_feed.py:313-390 _entry_candidate
func rssEntryCandidate(entry *rssElement, feedType string, feedTitle string, feedURL string, timeRange map[string]any, runStartedAt time.Time) (map[string]any, error) {
	title := rssBoundedText(rssChildText(entry, "title"), "未命名条目")
	link := rssEntryLink(entry, feedURL)
	rawIdentifier := rssChildText(entry, "guid", "id")
	author := rssChildText(entry, "author", "creator")
	if author == "" {
		authorNode := rssFirstChild(entry, "author")
		if authorNode != nil {
			author = rssChildText(authorNode, "name")
		}
	}
	contentSource := rssChildText(entry, "encoded", "content", "description", "summary")
	content, contentTruncated := rssHTMLToText(contentSource)
	if content == "" {
		content = rssFallbackContent(title, link, feedURL)
	}
	truncated := contentTruncated || len(content) > rssMaxContentChars
	if len(content) > rssMaxContentChars {
		content = content[:rssMaxContentChars]
	}
	dates := rssDateValues(entry)
	var candidateTimeParsed time.Time
	timeValid := false
	for _, entry := range dates {
		if entry.parsed.After(candidateTimeParsed) {
			candidateTimeParsed = entry.parsed
		}
		timeValid = true
	}
	var candidateTime string
	if !timeValid {
		mode, _ := timeRange["mode"].(string)
		if mode != "all" {
			logger.Warn(logger.ComponentAgentCore).
				Str("title", title).Str("link", link).
				Msg("RSS feed entry has no usable published or updated time; skipping it")
			return nil, nil
		}
		candidateTime = "1970-01-01T00:00:00Z"
	} else {
		candidateTime = githubFormatCandidateTime(candidateTimeParsed)
	}
	inRange, err := CandidateInTimeRange(candidateTime, timeRange, runStartedAt)
	if err != nil {
		return nil, err
	}
	if !inRange {
		return nil, nil
	}

	identifier := rssStableIdentifier(firstNonEmpty(rawIdentifier, link, content))
	revisionPayload := map[string]any{
		"title": title, "link": link, "author": author, "content": content,
		"dates": rssDateTextPairs(dates),
	}
	revisionEncoded, err := json.Marshal(revisionPayload)
	if err != nil {
		return nil, rssFetchError("RSS candidate revision is invalid", err)
	}
	revisionSum := sha256.Sum256(revisionEncoded)
	revisionID := hex.EncodeToString(revisionSum[:])
	rawSnapshot := rssElementToXML(entry)
	if len(rawSnapshot) > rssMaxRawBytes {
		rawSnapshot = nil
	}
	publishedAt := rssDateText(dates, map[string]bool{"pubdate": true, "published": true, "date": true})
	updatedAt := rssDateText(dates, map[string]bool{"updated": true, "modified": true})
	entryID := rawIdentifier
	if entryID == "" {
		entryID = identifier
	}
	return map[string]any{
		"stable_id": identifier, "revision_id": revisionID,
		"candidate_time": candidateTime, "resource_lane": "entry", "locator": link,
		"title": title, "content": content, "raw_snapshot": rawSnapshot,
		"feed_url": feedURL, "feed_title": feedTitle,
		"entry_id": entryID, "author": author,
		"published_at": publishedAt, "updated_at": updatedAt,
		"content_type":      feedType,
		"content_truncated": truncated || len(content) >= rssMaxContentChars,
	}, nil
}

// rssChangeItem 候选 → RawChangeItem。Python: rss_feed.py:392-420 _change_item
func rssChangeItem(candidate map[string]any) (*RawChangeItem, error) {
	stableID, err := rssRequiredText(candidate, "stable_id")
	if err != nil {
		return nil, err
	}
	title := rssBoundedText(candidate["title"], stableID)
	content, err := rssRequiredText(candidate, "content")
	if err != nil {
		return nil, err
	}
	locator, err := rssRequiredText(candidate, "locator")
	if err != nil {
		return nil, err
	}
	feedURL, err := rssRequiredText(candidate, "feed_url")
	if err != nil {
		return nil, err
	}
	author := rssBoundedText(candidate["author"], "")
	feedTitle := rssBoundedText(candidate["feed_title"], feedURL)
	entryID := rssBoundedText(candidate["entry_id"], stableID)
	contentType := rssBoundedText(candidate["content_type"], "rss")
	var authorValue any
	if author != "" {
		authorValue = author
	}
	metadata := map[string]any{
		"platform":             "rss",
		"feed_url":             feedURL,
		"feed_title":           feedTitle,
		"entry_id":             entryID,
		"content_type":         contentType,
		"author":               authorValue,
		"published_at":         candidate["published_at"],
		"updated_at":           candidate["updated_at"],
		"content_truncated":    candidate["content_truncated"] == true,
		"raw_snapshot_omitted": candidate["raw_snapshot"] == nil,
	}
	return &RawChangeItem{
		LogicalID:   fmt.Sprintf("rss_feed:entry:%s", stableID),
		RevisionID:  mustRequiredText(candidate, "revision_id"),
		Operation:   "upsert",
		Title:       &title,
		Content:     &content,
		OriginalRef: locator,
		Metadata:    metadata,
		RawSnapshot: candidate["raw_snapshot"],
	}, nil
}

// rssValidatedCandidateItemRef 候选引用校验与哈希化。Python: rss_feed.py:422-439
func rssValidatedCandidateItemRef(candidate map[string]any) (string, error) {
	for _, fieldName := range []string{"stable_id", "revision_id", "candidate_time", "resource_lane", "locator", "content", "feed_url"} {
		if _, err := rssRequiredText(candidate, fieldName); err != nil {
			return "", err
		}
	}
	itemRef, err := rssRequiredText(candidate, "stable_id")
	if err != nil {
		return "", err
	}
	if len(itemRef) > 256 {
		return "", rssFetchError("RSS candidate stable ID is too long", nil)
	}
	if rssStableIDPattern.MatchString(itemRef) {
		return itemRef, nil
	}
	sum := sha256.Sum256([]byte(itemRef))
	return fmt.Sprintf("rss:%s", hex.EncodeToString(sum[:])[:24]), nil
}

// rssFirstChild 首个本地名为 name 的子元素。Python: rss_feed.py:441-446
func rssFirstChild(element *rssElement, name string) *rssElement {
	if element == nil {
		return nil
	}
	for _, child := range element.Children {
		if rssLocalName(child.Tag) == name {
			return child
		}
	}
	return nil
}

// rssChildText 首个命中名的拼接文本。Python: rss_feed.py:448-459 _child_text
func rssChildText(element *rssElement, names ...string) string {
	if element == nil {
		return ""
	}
	for _, name := range names {
		wanted := strings.ToLower(name)
		for _, child := range element.Children {
			if rssLocalName(child.Tag) != wanted {
				continue
			}
			text := strings.TrimSpace(rssCollectText(child))
			if text != "" {
				return text
			}
		}
	}
	return ""
}

// rssCollectText 递归拼接元素全部文本（itertext 等价）。
func rssCollectText(element *rssElement) string {
	var builder strings.Builder
	builder.WriteString(element.Text)
	for _, child := range element.Children {
		builder.WriteString(rssCollectText(child))
	}
	return builder.String()
}

// rssEntryLink 条目链接提取（href/文本 + scheme 白名单）。Python: rss_feed.py:461-477
func rssEntryLink(entry *rssElement, feedURL string) string {
	for _, child := range entry.Children {
		if rssLocalName(child.Tag) != "link" {
			continue
		}
		value := child.Attrs["href"]
		if value == "" {
			value = strings.TrimSpace(rssCollectText(child))
		}
		if value == "" {
			continue
		}
		candidate := resolveRelativeURL(feedURL, value)
		parsed, err := url.Parse(candidate)
		if err != nil {
			continue
		}
		scheme := strings.ToLower(parsed.Scheme)
		if (scheme != "http" && scheme != "https") || parsed.Hostname() == "" {
			continue
		}
		if parsed.User != nil {
			continue
		}
		normalized := url.URL{Scheme: scheme, Host: parsed.Host, Path: parsed.Path, RawQuery: parsed.RawQuery}
		if normalized.Path == "" {
			normalized.Path = "/"
		}
		return normalized.String()
	}
	return feedURL
}

// rssDateEntry 一条日期记录（名称、原文、解析值）。
type rssDateEntry struct {
	name   string
	value  string
	parsed time.Time
}

// rssDateValues 条目全部可解析日期。Python: rss_feed.py:479-490 _date_values
func rssDateValues(entry *rssElement) []rssDateEntry {
	result := make([]rssDateEntry, 0)
	for _, child := range entry.Children {
		name := rssLocalName(child.Tag)
		switch name {
		case "pubdate", "published", "updated", "modified", "date":
		default:
			continue
		}
		value := strings.TrimSpace(rssCollectText(child))
		parsed := rssParseDatetime(value)
		if parsed != nil {
			result = append(result, rssDateEntry{name: name, value: value, parsed: *parsed})
		}
	}
	return result
}

// rssParseDatetime ISO-8601 / RFC1123 双格式解析（无时区按 UTC）。
// Python: rss_feed.py:492-505 _parse_datetime
func rssParseDatetime(value string) *time.Time {
	if value == "" {
		return nil
	}
	// 首选 ISO-8601（Python datetime.fromisoformat，Z 归一）
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(value))
	if err != nil {
		// RFC822/RFC1123 等邮件日期形态（parsedate_to_datetime 等价）
		for _, layout := range []string{time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822, "Mon, 2 Jan 2006 15:04:05 -0700", "2006-01-02T15:04:05", "2006-01-02"} {
			if candidate, parseErr := time.Parse(layout, strings.TrimSpace(value)); parseErr == nil {
				parsed = candidate
				err = nil
				break
			}
		}
		if err != nil {
			return nil
		}
	}
	result := parsed.UTC()
	return &result
}

// rssDateText 按名称集合取首个日期原文（截断上限）。Python: rss_feed.py:507-512
func rssDateText(values []rssDateEntry, names map[string]bool) any {
	for _, entry := range values {
		if names[entry.name] {
			return truncateText(entry.value, rssMaxTextFieldChars)
		}
	}
	return nil
}

// rssDateTextPairs 调试用文本对（revision 载荷使用）。
func rssDateTextPairs(values []rssDateEntry) []map[string]any {
	pairs := make([]map[string]any, 0, len(values))
	for _, entry := range values {
		pairs = append(pairs, map[string]any{"name": entry.name, "value": entry.value})
	}
	return pairs
}

// rssHTMLToText HTML 剥离为纯文本（script/style 等剔除）。
// Python: rss_feed.py:514-523 _html_to_text（BeautifulSoup → x/net/html 等价）
func rssHTMLToText(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	document, err := xhtml.Parse(strings.NewReader(value))
	if err != nil {
		return "", false
	}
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

	var lines []string
	var collect func(node *xhtml.Node)
	collect = func(node *xhtml.Node) {
		if node.Type == xhtml.TextNode {
			text := strings.Join(strings.Fields(node.Data), " ")
			lines = append(lines, text)
			return
		}
		if node.Type == xhtml.ElementNode {
			switch strings.ToLower(node.Data) {
			case "p", "div", "br", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6":
				lines = append(lines, "\n")
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collect(child)
		}
	}
	collect(document)
	text := strings.Join(lines, "")
	merged := make([]string, 0)
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			merged = append(merged, trimmed)
		}
	}
	result := strings.Join(merged, "\n")
	truncated := len(result) > rssMaxContentChars
	if truncated {
		result = result[:rssMaxContentChars]
	}
	return strings.TrimSpace(result), truncated
}

// rssFallbackContent 空内容回退形态。Python: rss_feed.py:525-527
func rssFallbackContent(title string, link string, feedURL string) string {
	return fmt.Sprintf("# %s\n\n- Source: %s\n- Feed: %s\n", title, link, feedURL)
}

// rssStableIdentifier 稳定标识（空白归一化 + 超长哈希化）。
// Python: rss_feed.py:529-536 _stable_identifier
func rssStableIdentifier(value string) string {
	text := strings.Join(strings.Fields(value), " ")
	if text == "" {
		sum := sha256.Sum256([]byte("empty-rss-entry"))
		return hex.EncodeToString(sum[:])
	}
	if len(text) <= 256 {
		return text
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// rssRequiredText 必填字符串校验。Python: rss_feed.py:538-543
func rssRequiredText(candidate map[string]any, name string) (string, error) {
	value, ok := candidate[name].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("RSS candidate %s is invalid", name)
	}
	return strings.TrimSpace(value), nil
}

// mustRequiredText 校验通过后取值（校验失败由调用方先行处理）。
func mustRequiredText(candidate map[string]any, name string) string {
	value, _ := candidate[name].(string)
	return strings.TrimSpace(value)
}

// rssBoundedText 有界文本（回退值）。Python: rss_feed.py:545-548
func rssBoundedText(value any, fallback string) string {
	text := ""
	if value != nil {
		text = strings.TrimSpace(fmt.Sprintf("%v", value))
	}
	if text == "" {
		text = fallback
	}
	return truncateText(text, rssMaxTextFieldChars)
}

// rssLocalName 标签本地名（命名空间 + 前缀剥离）。
// Python: rss_feed.py:550-554 _local_name
func rssLocalName(tag string) string {
	name := tag
	if index := strings.LastIndex(name, "}"); index >= 0 {
		name = name[index+1:]
	}
	if index := strings.Index(name, ":"); index >= 0 {
		name = name[index+1:]
	}
	return strings.ToLower(name)
}

// rssTimeValue RFC3339 → 时间戳。Python: rss_feed.py:556-558 _time_value
func rssTimeValue(value string) (float64, error) {
	parsed, err := time.Parse(time.RFC3339, strings.Replace(value, "Z", "+00:00", 1))
	if err != nil {
		return 0, err
	}
	return float64(parsed.Unix()), nil
}

// rssParseXML 解析 XML 为最小元素树（禁 DOCTYPE/ENTITY 由上方正则先行把关）。
func rssParseXML(body []byte) (*rssElement, error) {
	decoder := xml.NewDecoder(bytes.NewReader(body))
	decoder.Strict = false
	var stack []*rssElement
	var root *rssElement
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch typed := token.(type) {
		case xml.StartElement:
			attrs := map[string]string{}
			for _, attr := range typed.Attr {
				attrs[rssLocalName(attr.Name.Local)] = attr.Value
			}
			element := &rssElement{Tag: typed.Name.Local, Attrs: attrs}
			if len(stack) == 0 {
				root = element
			} else {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, element)
			}
			stack = append(stack, element)
		case xml.CharData:
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				top.Text += string(typed)
			}
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if root == nil {
		return nil, fmt.Errorf("empty XML document")
	}
	return root, nil
}

// rssElementToXML 元素树回序列化（ElementTree.tostring 等价）。
func rssElementToXML(element *rssElement) []byte {
	var builder strings.Builder
	var write func(node *rssElement)
	write = func(node *rssElement) {
		builder.WriteString("<" + node.Tag)
		for key, value := range node.Attrs {
			fmt.Fprintf(&builder, ` %s="%s"`, key, xmlEscape(value))
		}
		builder.WriteString(">")
		builder.WriteString(xmlEscape(node.Text))
		for _, child := range node.Children {
			write(child)
		}
		builder.WriteString("</" + node.Tag + ">")
	}
	write(element)
	return []byte(builder.String())
}

// xmlEscape XML 文本/属性转义。
func xmlEscape(value string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return replacer.Replace(value)
}

// truncateText 按字节截断。
func truncateText(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}

// firstNonEmpty 多候选字符串取首个非空。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// rssStableIDPattern 稳定 ID 白名单形态。
// Python: rss_feed.py:436 re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._:-]{0,255}", item_ref)
var rssStableIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$`)
