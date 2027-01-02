// Zhihu 专栏公开文章抓取 provider（整件，免登录无 cookie）。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/zhihu_reader.py
// （一比一移植，669 行）。
package personal_context

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// zhihuBatchSize 批大小。Python: zhihu_reader.py:37
const zhihuBatchSize = 20

// zhihuDefaultMaxItems 单 run 默认上限。Python: zhihu_reader.py:38
const zhihuDefaultMaxItems = 20

// zhihuMaxPages 分页上限。Python: zhihu_reader.py:39
const zhihuMaxPages = 100

// zhihuMaxResponseBytes 响应上限（16MiB）。Python: zhihu_reader.py:40
const zhihuMaxResponseBytes = 16 * 1024 * 1024

// zhihuMaxRawBytes 原始快照上限（2MiB）。Python: zhihu_reader.py:41
const zhihuMaxRawBytes = 2 * 1024 * 1024

// zhihuMaxContentChars 内容字符上限。Python: zhihu_reader.py:42
const zhihuMaxContentChars = 2_000_000

// zhihuMaxTextFieldChars 文本字段上限。Python: zhihu_reader.py:43
const zhihuMaxTextFieldChars = 4_096

// zhihuRequestTimeoutSeconds 请求超时。Python: zhihu_reader.py:44
const zhihuRequestTimeoutSeconds = 30

// zhihuUserAgent UA。Python: zhihu_reader.py:45
const zhihuUserAgent = "openjiuwen-personal-context/1.0"

// ──────────────────────────── 全局变量 ────────────────────────────

// zhihuErrorScopes 错误 scope 常量。Python: zhihu_reader.py:46-47
const (
	zhihuArticleScope = "article"
	zhihuSessionScope = "session"
)

// zhihuAPIBase 知乎 API 根地址（var：集成测试经 httptest 上游重写注入）。
// Python: zhihu_reader.py:229/:338 字面量 https://www.zhihu.com
var zhihuAPIBase = "https://www.zhihu.com"

// zhihuArticleIDPattern 文章 ID 形态。Python: zhihu_reader.py:483
var zhihuArticleIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// zhihuColumnIDPattern 专栏 ID 形态。Python: zhihu_reader.py:376
var zhihuColumnIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// zhihuBrLikePattern 换行类标签。Python: zhihu_reader.py:428
var zhihuBrLikePattern = regexp.MustCompile(`(?i)<(?:br\s*/?|/p|/div|/h[1-6]|/li)>`)

// zhihuTagPattern 其余标签。Python: zhihu_reader.py:429
var zhihuTagPattern = regexp.MustCompile(`<[^>]+>`)

// zhihuSpacesPattern 行内空白折叠。
var zhihuSpacesPattern = regexp.MustCompile(`[ \t]+`)

// ──────────────────────────── 结构体 ────────────────────────────

// ZhihuReaderFetchService 读取一个知乎专栏的公开文章（免登录无 cookie）。
// Python: zhihu_reader.py:116-118 ZhihuReaderFetchService
type ZhihuReaderFetchService struct {
	config *PersonalContextFetchServiceConfig
	home   string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewZhihuReaderFetchService 缝1 工厂注册体。
func NewZhihuReaderFetchService(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
	return &ZhihuReaderFetchService{config: config, home: home}, nil
}

// PrepareRun 返回一次 run 的完整内存候选列表。
// Python: zhihu_reader.py:119-169 prepare_run
func (s *ZhihuReaderFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	_ = runID
	if err := zhihuValidateSelectionCursor(cursor); err != nil {
		return nil, err
	}
	sourceURL, err := zhihuSourceURL(s.config)
	if err != nil {
		return nil, err
	}
	columnID, err := zhihuColumnID(sourceURL)
	if err != nil {
		return nil, err
	}
	maxItems := zhihuDefaultMaxItems
	if s.config.MaxItemsPerRun != nil && *s.config.MaxItemsPerRun > 0 {
		maxItems = *s.config.MaxItemsPerRun
	}
	// selected 闭包（Python: :141-152）
	selected := func(articles []map[string]any) ([]map[string]any, error) {
		filtered := make([]map[string]any, 0, len(articles))
		for _, article := range articles {
			candidate, err := zhihuCandidate(article, columnID, sourceURL, s.config.TimeRange, runStartedAt)
			if err != nil {
				return nil, err
			}
			if candidate != nil {
				filtered = append(filtered, candidate)
			}
		}
		return SelectLatestCandidates(filtered, cursor, maxItems, includeFailed)
	}
	articles, err := zhihuFetchArticleList(ctx, columnID, func(records []map[string]any) (bool, error) {
		selectedRecords, err := selected(records)
		if err != nil {
			return false, err
		}
		return len(selectedRecords) >= maxItems, nil
	})
	if err != nil {
		return nil, err
	}
	return selected(articles)
}

// Fetch 按候选顺序产出完整批次（逐文章正文拉取）。
// Python: zhihu_reader.py:171-225 fetch
func (s *ZhihuReaderFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	_ = runID
	sourceURL, err := zhihuSourceURL(s.config)
	if err != nil {
		return err
	}
	columnID, err := zhihuColumnID(sourceURL)
	if err != nil {
		return err
	}
	var nextCursor map[string]any
	if cursor != nil {
		nextCursor = deepCopyMap(cursor)
	}
	if len(candidates) == 0 {
		return yield(&FetchBatch{BatchID: "batch-0", NextCursor: nextCursor})
	}
	for index := 0; index < len(candidates); index += zhihuBatchSize {
		end := index + zhihuBatchSize
		if end > len(candidates) {
			end = len(candidates)
		}
		chunk := candidates[index:end]
		items := make([]RawChangeItem, 0, len(chunk))
		successOffsets := make([]int, 0, len(chunk))
		failures := make([]map[string]any, 0)
		for offset, candidate := range chunk {
			itemRef := zhihuCandidateItemRef(candidate, offset)
			article, articleID, validErr := zhihuValidatedArticleCandidate(candidate)
			if validErr != nil {
				if zhihuIsIsolatableArticleError(validErr) {
					failures = append(failures, zhihuArticleFailure(offset, itemRef))
					continue
				}
				return validErr
			}
			articleBody, rawSnapshot, updatedValue, contentTruncated, bodyErr := zhihuFetchArticleBody(ctx, article)
			if bodyErr != nil {
				if zhihuIsIsolatableArticleError(bodyErr) {
					failures = append(failures, zhihuArticleFailure(offset, itemRef))
					continue
				}
				return bodyErr
			}
			items = append(items, *zhihuChangeItem(article, articleID, columnID, sourceURL,
				articleBody, rawSnapshot, updatedValue, contentTruncated))
			successOffsets = append(successOffsets, offset)
		}
		batch := &FetchBatch{
			BatchID:        fmt.Sprintf("batch-%d", index/zhihuBatchSize),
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

// CommitRun 提交运行（zhihu provider 无临时状态。Python: 无覆写 → base 空实现）。
func (s *ZhihuReaderFetchService) CommitRun(ctx context.Context, runID string) error { return nil }

// AbortRun 中止运行（无临时状态，直接返回 nil）。
func (s *ZhihuReaderFetchService) AbortRun(ctx context.Context, runID string) error { return nil }

// ──────────────────────────── 非导出函数 ────────────────────────────

// zhihuFetchError 抓取执行错误。Python: zhihu_reader.py:667-669 _fetch_error
func zhihuFetchError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// zhihuScopedError 带 scope 详情的错误。Python: zhihu_reader.py:78-84
func zhihuScopedError(message string, scope string, cause error) error {
	opts := []exception.ErrorOption{
		exception.WithMsg(message),
		exception.WithDetails(map[string]any{"scope": scope}),
	}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// zhihuArticleError 文章级错误。Python: zhihu_reader.py:85-87
func zhihuArticleError(message string, cause error) error {
	return zhihuScopedError(message, zhihuArticleScope, cause)
}

// zhihuSessionError 会话级错误。Python: zhihu_reader.py:89-91
func zhihuSessionError(message string, cause error) error {
	return zhihuScopedError(message, zhihuSessionScope, cause)
}

// zhihuErrorScope 读取错误 scope。Python: zhihu_reader.py:93-96
func zhihuErrorScope(err error) any {
	var baseErr *exception.BaseError
	if !errorsAs(err, &baseErr) {
		return nil
	}
	details, ok := baseErr.Details().(map[string]any)
	if !ok {
		return nil
	}
	return details["scope"]
}

// zhihuIsIsolatableArticleError 会话级致命、文章级隔离。
// Python: zhihu_reader.py:98-105 _is_isolatable_article_error
func zhihuIsIsolatableArticleError(err error) bool {
	scope := zhihuErrorScope(err)
	if scope == anyString(zhihuSessionScope) {
		return false
	}
	return scope == anyString(zhihuArticleScope) || IsCandidateReadError(err)
}

// zhihuArticleFailure 失败记账。Python: zhihu_reader.py:107-114
func zhihuArticleFailure(offset int, itemRef string) map[string]any {
	return map[string]any{
		"offset": offset, "item_ref": itemRef,
		"code":    StatusCodeContextProactiveFetchExecutionError.Code(),
		"message": "条目读取或解析失败",
	}
}

// zhihuValidatedArticleCandidate 候选校验。Python: zhihu_reader.py:50-65
func zhihuValidatedArticleCandidate(candidate map[string]any) (map[string]any, string, error) {
	for _, fieldName := range []string{"stable_id", "revision_id", "candidate_time", "resource_lane", "locator"} {
		value, ok := candidate[fieldName].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, "", zhihuArticleError("Zhihu candidate is invalid", nil)
		}
	}
	rawArticle, ok := candidate["article"].(map[string]any)
	if !ok {
		return nil, "", zhihuArticleError("Zhihu candidate has no article metadata", nil)
	}
	article := rawArticle
	articleID := zhihuArticleID(article)
	if articleID == "" || articleID != candidateString(candidate, "stable_id") || len(articleID) > 256 {
		return nil, "", zhihuArticleError("Zhihu candidate has no stable ID", nil)
	}
	return article, articleID, nil
}

// zhihuCandidateItemRef 候选引用。Python: zhihu_reader.py:67-74
func zhihuCandidateItemRef(candidate map[string]any, offset int) string {
	if candidate != nil {
		for _, key := range []string{"stable_id", "locator"} {
			if value, ok := candidate[key].(string); ok && strings.TrimSpace(value) != "" {
				return truncateText(strings.TrimSpace(value), 256)
			}
		}
	}
	return fmt.Sprintf("zhihu-candidate-%d", offset)
}

// zhihuValidateSelectionCursor 游标仅允许 _selection。Python: zhihu_reader.py:278-283
func zhihuValidateSelectionCursor(cursor map[string]any) error {
	if cursor == nil {
		return nil
	}
	for key := range cursor {
		if key != "_selection" {
			return fmt.Errorf("Zhihu cursor contains unsupported fields")
		}
	}
	return nil
}

// zhihuCandidate 候选构造。Python: zhihu_reader.py:285-327 _candidate
func zhihuCandidate(article map[string]any, columnID string, sourceURL string, timeRange map[string]any, runStartedAt time.Time) (map[string]any, error) {
	articleID := zhihuArticleID(article)
	if articleID == "" {
		return nil, zhihuFetchError("Zhihu article has no stable ID", nil)
	}
	timestamp := zhihuEffectiveTimestamp(article)
	var candidateTime string
	if timestamp <= 0 {
		mode, _ := timeRange["mode"].(string)
		if mode != "all" {
			logger.Warn(logger.ComponentAgentCore).
				Str("article_id", articleID).
				Msg("Zhihu article has no usable published or updated time; skipping it")
			return nil, nil
		}
		candidateTime = feishuEpoch
	} else {
		candidateTime = githubFormatCandidateTime(time.Unix(int64(timestamp), 0))
	}
	inRange, err := CandidateInTimeRange(candidateTime, timeRange, runStartedAt)
	if err != nil {
		return nil, err
	}
	if !inRange {
		return nil, nil
	}
	updatedValue := zhihuUpdatedValue(article)
	updatedTimestamp := zhihuTimestampNumber(updatedValue)
	revisionID := ""
	if updatedValue != nil && updatedTimestamp > 0 {
		revisionID = fmt.Sprintf("%v", updatedValue)
	} else {
		sum := sha256.Sum256([]byte(zhihuCanonicalJSON(article)))
		revisionID = hex.EncodeToString(sum[:])
	}
	return map[string]any{
		"stable_id": articleID, "revision_id": revisionID,
		"candidate_time": candidateTime, "resource_lane": "article",
		"locator":    zhihuArticleURL(article, articleID),
		"article":    article,
		"column_id":  columnID,
		"source_url": sourceURL,
	}, nil
}

// zhihuFetchArticleList 分页拉取文章列表（id 去重 + 提前停止）。
// Python: zhihu_reader.py:228-275 _fetch_article_list
func zhihuFetchArticleList(ctx context.Context, columnID string, stopWhen func([]map[string]any) (bool, error)) ([]map[string]any, error) {
	listURL := fmt.Sprintf("%s/api/v4/columns/%s/articles", zhihuAPIBase, columnID)
	articles := make([]map[string]any, 0)
	articleIDs := map[string]bool{}
	offset := 0
	for page := 0; page < zhihuMaxPages; page++ {
		payload, err := zhihuRequestJSON(ctx, listURL, map[string]any{"limit": zhihuBatchSize, "offset": offset})
		if err != nil {
			return nil, err
		}
		pageArticles, isEnd, err := zhihuListPage(payload)
		if err != nil {
			return nil, err
		}
		if len(pageArticles) == 0 {
			return articles, nil
		}
		for _, article := range pageArticles {
			articleID := zhihuArticleID(article)
			if articleID != "" && articleIDs[articleID] {
				continue
			}
			if articleID != "" {
				articleIDs[articleID] = true
			}
			articles = append(articles, article)
		}
		stop, err := stopWhen(articles)
		if err != nil {
			return nil, err
		}
		if stop {
			return articles, nil
		}
		if isEnd {
			return articles, nil
		}
		offset += len(pageArticles)
	}
	return nil, zhihuFetchError("Zhihu article list pagination exceeded the limit", nil)
}

// zhihuFetchArticleBody 正文读取（inline 直取 or 文章接口二拉）。
// Python: zhihu_reader.py:330-358 _fetch_article_body
func zhihuFetchArticleBody(ctx context.Context, article map[string]any) (string, any, any, bool, error) {
	articleID := zhihuArticleID(article)
	inline := zhihuContentValue(article)
	if inline != "" {
		raw := []byte(zhihuCanonicalJSONCompact(article))
		content, truncated, _ := zhihuBoundedContent(inline)
		snapshot := any(nil)
		if len(raw) <= zhihuMaxRawBytes {
			snapshot = raw
		}
		return content, snapshot, zhihuUpdatedValue(article), truncated, nil
	}
	bodyURL := fmt.Sprintf("%s/api/v4/articles/%s", zhihuAPIBase, articleID)
	body, err := zhihuRequestBody(ctx, bodyURL, nil)
	if err != nil {
		return "", nil, nil, false, err
	}
	payload, err := zhihuJSONPayload(body)
	if err != nil {
		return "", nil, nil, false, err
	}
	record, err := zhihuUnwrapRecord(payload)
	if err != nil {
		return "", nil, nil, false, err
	}
	content := zhihuContentValue(record)
	if content == "" {
		return "", nil, nil, false, zhihuArticleError("Zhihu article body is unavailable", nil)
	}
	bounded, truncated, _ := zhihuBoundedContent(content)
	snapshot := any(nil)
	if len(body) <= zhihuMaxRawBytes {
		snapshot = body
	}
	updated := zhihuUpdatedValue(record)
	if updated == nil {
		updated = zhihuUpdatedValue(article)
	}
	return bounded, snapshot, updated, truncated, nil
}

// zhihuSourceURL 专栏 URL 校验。Python: zhihu_reader.py:361-366
func zhihuSourceURL(config *PersonalContextFetchServiceConfig) (string, error) {
	value, ok := config.Source["column_url"].(string)
	if !ok || value == "" {
		return "", zhihuFetchError("Zhihu column URL is invalid", nil)
	}
	if _, err := zhihuColumnID(value); err != nil {
		return "", err
	}
	return value, nil
}

// zhihuColumnID 专栏 ID 提取。Python: zhihu_reader.py:369-381
func zhihuColumnID(columnURL string) (string, error) {
	parsed, err := url.Parse(columnURL)
	if err != nil {
		return "", zhihuFetchError("Zhihu column URL is invalid", nil)
	}
	host := strings.ToLower(parsed.Hostname())
	parts := zhihuSplitPathParts(parsed.Path)
	if parsed.Scheme != "https" || !zhihuIsAllowedHost(host, "zhihu.com") {
		return "", zhihuFetchError("Zhihu column URL is invalid", nil)
	}
	if len(parts) != 2 || parts[0] != "column" {
		return "", zhihuFetchError("Zhihu column URL is invalid", nil)
	}
	columnID := parts[1]
	if len(columnID) > 128 || !zhihuColumnIDPattern.MatchString(columnID) {
		return "", zhihuFetchError("Zhihu column URL is invalid", nil)
	}
	return columnID, nil
}

// zhihuListPage 列表页双形态解析。Python: zhihu_reader.py:383-399
func zhihuListPage(payload any) ([]map[string]any, bool, error) {
	if items, ok := payload.([]any); ok {
		result := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if object, ok := item.(map[string]any); ok {
				result = append(result, object)
			}
		}
		return result, true, nil
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return nil, false, zhihuFetchError("Zhihu article list response is invalid", nil)
	}
	var page []map[string]any
	rawData := object["data"]
	if dataList, ok := rawData.([]any); ok {
		page = make([]map[string]any, 0, len(dataList))
		for _, item := range dataList {
			if m, ok := item.(map[string]any); ok {
				page = append(page, m)
			}
		}
	} else if dataMap, ok := rawData.(map[string]any); ok {
		if itemsList, ok := dataMap["items"].([]any); ok {
			page = make([]map[string]any, 0, len(itemsList))
			for _, item := range itemsList {
				if m, ok := item.(map[string]any); ok {
					page = append(page, m)
				}
			}
		} else {
			return nil, false, zhihuFetchError("Zhihu article list response is invalid", nil)
		}
	} else {
		return nil, false, zhihuFetchError("Zhihu article list response is invalid", nil)
	}
	isEnd := true
	if paging, ok := object["paging"].(map[string]any); ok {
		if isEndFlag, ok := paging["is_end"].(bool); ok {
			isEnd = isEndFlag
		}
	}
	return page, isEnd, nil
}

// zhihuUnwrapRecord 正文载荷解包。Python: zhihu_reader.py:401-408
func zhihuUnwrapRecord(payload any) (map[string]any, error) {
	object, ok := payload.(map[string]any)
	if !ok {
		return nil, zhihuSessionError("Zhihu article body response is invalid", nil)
	}
	if data, ok := object["data"].(map[string]any); ok {
		return data, nil
	}
	return object, nil
}

// zhihuContentValue 正文键回退。Python: zhihu_reader.py:410-416
func zhihuContentValue(record map[string]any) string {
	for _, key := range []string{"content", "body", "html", "text"} {
		if value, ok := record[key].(string); ok && strings.TrimSpace(value) != "" {
			return zhihuHTMLToText(value)
		}
	}
	return ""
}

// zhihuBoundedContent 有界正文。Python: zhihu_reader.py:418-422
func zhihuBoundedContent(value string) (string, bool, error) {
	text := zhihuHTMLToText(value)
	if text == "" {
		return "", false, zhihuArticleError("Zhihu article body is empty", nil)
	}
	truncated := len(text) > zhihuMaxContentChars
	if truncated {
		text = text[:zhihuMaxContentChars]
	}
	return text, truncated, nil
}

// zhihuHTMLToText HTML 转纯文本。Python: zhihu_reader.py:425-431
func zhihuHTMLToText(value string) string {
	text := htmlUnescape(value)
	text = zhihuBrLikePattern.ReplaceAllString(text, "\n")
	text = zhihuTagPattern.ReplaceAllString(text, " ")
	lines := strings.Split(text, "\n")
	result := make([]string, 0, len(lines))
	for _, line := range lines {
		cleaned := strings.TrimSpace(zhihuSpacesPattern.ReplaceAllString(line, " "))
		if cleaned != "" {
			result = append(result, cleaned)
		}
	}
	return strings.Join(result, "\n")
}

// zhihuChangeItem 文章 → RawChangeItem。Python: zhihu_reader.py:433-468
func zhihuChangeItem(article map[string]any, articleID string, columnID string, sourceURL string,
	body string, rawSnapshot any, updatedValue any, contentTruncated bool) *RawChangeItem {
	title := zhihuBoundedText(article["title"], articleID)
	articleURL := zhihuArticleURL(article, articleID)
	updatedTimestamp := zhihuTimestampNumber(updatedValue)
	revision := zhihuRevisionID(body, updatedValue, updatedTimestamp)
	publishedAt := zhihuTimestampText(article["published"])
	updatedAt := zhihuTimestampText(updatedValue)
	metadata := map[string]any{
		"platform":             "zhihu",
		"column_id":            columnID,
		"article_id":           articleID,
		"column_url":           sourceURL,
		"published_at":         anyString(publishedAt),
		"updated_at":           anyString(updatedAt),
		"content_truncated":    contentTruncated,
		"raw_snapshot_omitted": rawSnapshot == nil,
	}
	return &RawChangeItem{
		LogicalID:   fmt.Sprintf("zhihu_reader:article:%s", articleID),
		RevisionID:  revision,
		Operation:   "upsert",
		Title:       &title,
		Content:     &body,
		OriginalRef: articleURL,
		Metadata:    metadata,
		RawSnapshot: rawSnapshot,
	}
}

// zhihuArticleURL 文章链接回退。Python: zhihu_reader.py:470-478
func zhihuArticleURL(article map[string]any, articleID string) string {
	value := firstNonEmptyString(article["url"], article["article_url"])
	if strings.HasPrefix(value, "https://") {
		parsed, err := url.Parse(value)
		if err == nil {
			host := strings.ToLower(parsed.Hostname())
			if parsed.User == nil && zhihuIsAllowedHost(host, "zhihu.com") {
				cleaned := value
				if idx := strings.Index(cleaned, "?"); idx >= 0 {
					cleaned = cleaned[:idx]
				}
				if idx := strings.Index(cleaned, "#"); idx >= 0 {
					cleaned = cleaned[:idx]
				}
				return cleaned
			}
		}
	}
	return fmt.Sprintf("https://zhuanlan.zhihu.com/p/%s", articleID)
}

// zhihuArticleID 文章 ID 提取。Python: zhihu_reader.py:480-489
func zhihuArticleID(article map[string]any) string {
	for _, key := range []string{"id", "article_id", "articleId"} {
		value, exists := article[key]
		if !exists {
			continue
		}
		text := ""
		switch typed := value.(type) {
		case string:
			text = typed
		case float64:
			text = fmt.Sprintf("%v", typed)
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		text = strings.TrimSpace(text)
		if len(text) <= 256 && zhihuArticleIDPattern.MatchString(text) {
			return text
		}
	}
	return ""
}

// zhihuUpdatedValue 更新时间原始值。Python: zhihu_reader.py:490-495
func zhihuUpdatedValue(article map[string]any) any {
	for _, key := range []string{"updated", "updated_at", "updated_time", "update_time"} {
		if value, exists := article[key]; exists && value != nil {
			return value
		}
	}
	return nil
}

// zhihuArticleTimestamp 分类时间戳。Python: zhihu_reader.py:497-508
func zhihuArticleTimestamp(article map[string]any, kind string) float64 {
	var keys []string
	if kind == "published" {
		keys = []string{"published", "published_at", "created", "created_at", "created_time"}
	} else {
		keys = []string{"updated", "updated_at", "updated_time", "update_time"}
	}
	for _, key := range keys {
		if value := zhihuTimestampNumber(article[key]); value > 0 {
			return value
		}
	}
	return 0.0
}

// zhihuEffectiveTimestamp 生效时间。Python: zhihu_reader.py:510-512
func zhihuEffectiveTimestamp(article map[string]any) float64 {
	return math.Max(zhihuArticleTimestamp(article, "published"), zhihuArticleTimestamp(article, "updated"))
}

// zhihuTimestampNumber 时间戳归一（ISO/多单位链式 /1000）。Python: zhihu_reader.py:514-544
func zhihuTimestampNumber(value any) float64 {
	if value == nil {
		return 0.0
	}
	var result float64
	switch typed := value.(type) {
	case bool:
		return 0.0
	case float64:
		result = typed
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0.0
		}
		parsed, err := strconvParseFloat(text)
		if err != nil {
			parsedTime, timeErr := time.Parse(time.RFC3339, strings.Replace(text, "Z", "+00:00", 1))
			if timeErr != nil {
				return 0.0
			}
			result = float64(parsedTime.Unix())
		} else {
			result = parsed
		}
	default:
		return 0.0
	}
	if math.IsNaN(result) || math.IsInf(result, 0) {
		return 0.0
	}
	for i := 0; i < 6; i++ {
		if math.Abs(result) < 100_000_000_000 {
			break
		}
		result /= 1000
	}
	if math.IsNaN(result) || math.IsInf(result, 0) || result < 0 || result >= 100_000_000_000 {
		return 0.0
	}
	return result
}

// zhihuSplitPathParts 路径分段（去空段）。
func zhihuSplitPathParts(path string) []string {
	parts := make([]string, 0)
	for _, part := range strings.Split(path, "/") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

// zhihuIsAllowedHost 主机后缀判定。Python: zhihu_reader.py:546-548
func zhihuIsAllowedHost(host string, suffix string) bool {
	return host == suffix || strings.HasSuffix(host, "."+suffix)
}

// zhihuTimestampText 时间文本化。Python: zhihu_reader.py:550-557
func zhihuTimestampText(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string, float64:
		return fmt.Sprintf("%v", typed)
	default:
		return ""
	}
}

// zhihuRevisionID 修订标识。Python: zhihu_reader.py:559-564
func zhihuRevisionID(body string, updatedValue any, updatedTimestamp float64) string {
	if updatedValue != nil && updatedTimestamp > 0 {
		return fmt.Sprintf("%v", updatedValue)
	}
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// zhihuBoundedText 有界文本。Python: zhihu_reader.py:560-562
func zhihuBoundedText(value any, fallback string) string {
	text := ""
	if value != nil {
		text = strings.TrimSpace(fmt.Sprintf("%v", value))
	}
	if text == "" {
		text = fallback
	}
	return truncateText(text, zhihuMaxTextFieldChars)
}

// zhihuRequestBody 有界字节读取（带重试）。Python: zhihu_reader.py:565-579
func zhihuRequestBody(ctx context.Context, bodyURL string, params map[string]any) ([]byte, error) {
	result, err := RetryProviderRead(func() ([]byte, error) {
		return zhihuRequestBodyOnce(ctx, bodyURL, params)
	}, RetryReadOptions{
		Provider:      "zhihu_reader",
		OperationName: "body_http_read",
		Classify:      zhihuReaderRetryReason,
	})
	if err != nil {
		return nil, zhihuFetchError("Zhihu request failed", err)
	}
	return result, nil
}

// zhihuRequestJSON 带解析读取（带重试）。Python: zhihu_reader.py:581-597
func zhihuRequestJSON(ctx context.Context, requestURL string, params map[string]any) (any, error) {
	result, err := RetryProviderRead(func() (any, error) {
		body, bodyErr := zhihuRequestBodyOnce(ctx, requestURL, params)
		if bodyErr != nil {
			return nil, bodyErr
		}
		return zhihuJSONPayload(body)
	}, RetryReadOptions{
		Provider:      "zhihu_reader",
		OperationName: "list_json_http_read",
		Classify:      zhihuReaderRetryReason,
	})
	if err != nil {
		return nil, zhihuFetchError("Zhihu request failed", err)
	}
	return result, nil
}

// zhihuReaderRetryReason 重试分类。Python: zhihu_reader.py:599-601
func zhihuReaderRetryReason(err error) string {
	if reason := ClassifyTransportError(err); reason != "" {
		return reason
	}
	return ClassifyPayloadError(err)
}

// zhihuRequestBodyOnce 单次请求。Python: zhihu_reader.py:603-620
func zhihuRequestBodyOnce(ctx context.Context, bodyURL string, params map[string]any) ([]byte, error) {
	httpClient := &http.Client{Timeout: zhihuRequestTimeoutSeconds * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bodyURL, nil)
	if err != nil {
		return nil, zhihuFetchError("Zhihu request failed", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", zhihuUserAgent)
	if len(params) > 0 {
		query := url.Values{}
		for key, value := range params {
			query.Set(key, fmt.Sprintf("%v", value))
		}
		req.URL.RawQuery = query.Encode()
	}
	response, err := httpClient.Do(req)
	if err != nil {
		return nil, zhihuFetchError("Zhihu request failed", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &httpStatusError{status: response.StatusCode, err: fmt.Errorf("Zhihu request returned an unsuccessful HTTP status %d", response.StatusCode)}
	}
	body, readErr := zhihuReadResponseBody(response)
	if readErr != nil {
		return nil, readErr
	}
	if len(body) == 0 {
		return nil, io.EOF // Python: EOFError("Zhihu response body is empty")
	}
	return body, nil
}

// zhihuReadResponseBody 有界响应读取。Python: zhihu_reader.py:622-653
func zhihuReadResponseBody(response *http.Response) ([]byte, error) {
	if contentLength := response.Header.Get("Content-Length"); contentLength != "" {
		size, err := parsePositiveInt(contentLength)
		if err != nil {
			return nil, zhihuFetchError("Zhihu response size is invalid", err)
		}
		if size > zhihuMaxResponseBytes {
			return nil, zhihuFetchError("Zhihu response exceeds the size limit", nil)
		}
	}
	chunks := make([][]byte, 0, 16)
	total := 0
	buf := make([]byte, 64*1024)
	for {
		n, readErr := response.Body.Read(buf)
		if n > 0 {
			total += n
			if total > zhihuMaxResponseBytes {
				return nil, zhihuFetchError("Zhihu response exceeds the size limit", nil)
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

// zhihuJSONPayload JSON 解析。Python: zhihu_reader.py:655-661
func zhihuJSONPayload(body []byte) (any, error) {
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return nil, zhihuFetchError("Zhihu response is not valid JSON", err)
	}
	return value, nil
}

// zhihuCanonicalJSON 紧凑 JSON（修订哈希输入）。Python: json.dumps(sort_keys=True, default=str)
func zhihuCanonicalJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%#v", value)
	}
	return string(encoded)
}

// zhihuCanonicalJSONCompact 紧凑 JSON（快照输入）。
func zhihuCanonicalJSONCompact(value any) string {
	return zhihuCanonicalJSON(value)
}

// strconvParseFloat 浮点解析（整串必须可解析，对齐 Python float() 前缀抛错语义）。
func strconvParseFloat(value string) (float64, error) {
	result, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil {
		return 0, err
	}
	return result, nil
}
