// Toutiao 主页公开文章抓取 provider（整件，免登录无持久 cookie）。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/toutiao_reader.py
// （一比一移植，853 行）。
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
	"regexp"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// toutiaoBatchSize 批大小。Python: toutiao_reader.py:39
const toutiaoBatchSize = 20

// toutiaoDefaultMaxItems 单 run 默认上限。Python: toutiao_reader.py:40
const toutiaoDefaultMaxItems = 20

// toutiaoMaxPages 分页上限。Python: toutiao_reader.py:41
const toutiaoMaxPages = 100

// toutiaoRequestTimeoutSeconds 请求超时。Python: toutiao_reader.py:46
const toutiaoRequestTimeoutSeconds = 30

// toutiaoUserAgent UA。Python: toutiao_reader.py:47
const toutiaoUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124 Safari/537.36"

// toutiaoErrorScopes 错误 scope。Python: toutiao_reader.py:50-51
const (
	toutiaoArticleScope = "article"
	toutiaoSessionScope = "session"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// toutiaoWebBase 头条 Web 根地址（var：scheme 校验/回退前缀；测试注入）。
// Python: toutiao_reader.py:424/:561 字面量 https://www.toutiao.com
var toutiaoWebBase = "https://www.toutiao.com"

// toutiaoAPIBase 头条 API 根地址（var：集成测试经 httptest 上游重写注入）。
// Python: toutiao_reader.py:241/:272 字面量 https://www.toutiao.com
var toutiaoAPIBase = "https://www.toutiao.com"

// toutiaoAllowedHostSuffix host 白名单后缀（web base 被测试重写时跟随其 host）。
func toutiaoAllowedHostSuffix() string {
	if parsed, err := url.Parse(toutiaoWebBase); err == nil {
		host := strings.ToLower(parsed.Hostname())
		if host != "" && host != "www.toutiao.com" {
			return host
		}
	}
	return "toutiao.com"
}

// toutiaoTokenPattern 主页 token 形态。Python: toutiao_reader.py:428
var toutiaoTokenPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+={0,2}$`)

// toutiaoRelativeTimePattern 相对时间形态。Python: toutiao_reader.py:648
var toutiaoRelativeTimePattern = regexp.MustCompile(`(\d+)\s*(秒|分钟|小时|天|周)(以前|前|内)`)

// toutiaoRelativeUnitSeconds 相对单位秒数。Python: toutiao_reader.py:649
var toutiaoRelativeUnitSeconds = map[string]float64{
	"秒": 1.0, "分钟": 60.0, "小时": 3600.0, "天": 86_400.0, "周": 604_800.0,
}

// toutiaoRelativeFixedAge 固定年龄标签。Python: toutiao_reader.py:650
var toutiaoRelativeFixedAge = map[string]float64{"刚刚": 0.0, "昨天": 86_400.0, "前天": 172_800.0}

// toutiaoRenderDataPattern 内嵌页面数据提取。Python: toutiao_reader.py:701
var toutiaoRenderDataPattern = regexp.MustCompile(`(?is)<script[^>]+id=["']RENDER_DATA["'][^>]*>(.*?)</script>`)

// toutiaoCaptchaMarkers 验证页标记。Python: toutiao_reader.py:708-713
var toutiaoCaptchaMarkers = []string{"captcha", "verify", "robot", "访问验证", "安全验证"}

// ──────────────────────────── 结构体 ────────────────────────────

// ToutiaoReaderFetchService 读取一个头条主页的公开文章（免登录无持久 cookie）。
// Python: toutiao_reader.py:129-131 ToutiaoReaderFetchService
type ToutiaoReaderFetchService struct {
	config *PersonalContextFetchServiceConfig
	home   string
	// cookies 会话级 cookie jar（Python aiohttp.CookieJar 等价；bootstrap_profile 依赖）
	cookies map[string]map[string]string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewToutiaoReaderFetchService 缝1 工厂注册体。
func NewToutiaoReaderFetchService(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
	return &ToutiaoReaderFetchService{config: config, home: home, cookies: map[string]map[string]string{}}, nil
}

// PrepareRun 返回一次 run 的完整内存候选列表。
// Python: toutiao_reader.py:132-184 prepare_run
func (s *ToutiaoReaderFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	_ = runID
	if err := toutiaoValidateSelectionCursor(cursor); err != nil {
		return nil, err
	}
	sourceURL, err := toutiaoSourceURL(s.config)
	if err != nil {
		return nil, err
	}
	token, err := toutiaoProfileToken(sourceURL)
	if err != nil {
		return nil, err
	}
	maxItems := toutiaoDefaultMaxItems
	if s.config.MaxItemsPerRun != nil && *s.config.MaxItemsPerRun > 0 {
		maxItems = *s.config.MaxItemsPerRun
	}
	selected := func(articles []map[string]any) ([]map[string]any, error) {
		filtered := make([]map[string]any, 0, len(articles))
		for _, article := range articles {
			candidate, err := toutiaoCandidate(article, token, sourceURL, s.config.TimeRange, runStartedAt)
			if err != nil {
				return nil, err
			}
			if candidate != nil {
				filtered = append(filtered, candidate)
			}
		}
		return SelectLatestCandidates(filtered, cursor, maxItems, includeFailed)
	}
	if err := toutiaoBootstrapProfile(ctx, s, sourceURL); err != nil {
		return nil, err
	}
	profileReferer := fmt.Sprintf("https://www.toutiao.com/c/user/token/%s/", token)
	articles, err := toutiaoFetchArticleList(ctx, s, token, profileReferer, func(records []map[string]any) (bool, error) {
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

// Fetch 按候选顺序产出完整批次（逐文章正文拉取，摘要回退）。
// Python: toutiao_reader.py:186-253 fetch
func (s *ToutiaoReaderFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	_ = runID
	sourceURL, err := toutiaoSourceURL(s.config)
	if err != nil {
		return err
	}
	token, err := toutiaoProfileToken(sourceURL)
	if err != nil {
		return err
	}
	var nextCursor map[string]any
	if cursor != nil {
		nextCursor = deepCopyMap(cursor)
	}
	if err := toutiaoBootstrapProfile(ctx, s, sourceURL); err != nil {
		return err
	}
	profileReferer := fmt.Sprintf("https://www.toutiao.com/c/user/token/%s/", token)
	if len(candidates) == 0 {
		return yield(&FetchBatch{BatchID: "batch-0", NextCursor: nextCursor})
	}
	for index := 0; index < len(candidates); index += toutiaoBatchSize {
		end := index + toutiaoBatchSize
		if end > len(candidates) {
			end = len(candidates)
		}
		chunk := candidates[index:end]
		items := make([]RawChangeItem, 0, len(chunk))
		successOffsets := make([]int, 0, len(chunk))
		failures := make([]map[string]any, 0)
		for offset, candidate := range chunk {
			itemRef := toutiaoCandidateItemRef(candidate, offset)
			article, articleID, validErr := toutiaoValidatedArticleCandidate(candidate)
			if validErr != nil {
				if toutiaoIsIsolatableArticleError(validErr) {
					failures = append(failures, toutiaoArticleFailure(offset, itemRef))
					continue
				}
				return validErr
			}
			articleBody, rawSnapshot, updatedValue, contentTruncated, contentFallback, bodyErr :=
				toutiaoFetchArticleBody(ctx, s, article, profileReferer)
			if bodyErr != nil {
				if toutiaoIsIsolatableArticleError(bodyErr) {
					failures = append(failures, toutiaoArticleFailure(offset, itemRef))
					continue
				}
				return bodyErr
			}
			items = append(items, *toutiaoChangeItem(article, articleID, token, sourceURL,
				articleBody, rawSnapshot, updatedValue, contentTruncated, contentFallback))
			successOffsets = append(successOffsets, offset)
		}
		batch := &FetchBatch{
			BatchID:        fmt.Sprintf("batch-%d", index/toutiaoBatchSize),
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

// CommitRun 提交运行（toutiao provider 无临时状态。Python: 无覆写 → base 空实现）。
func (s *ToutiaoReaderFetchService) CommitRun(ctx context.Context, runID string) error { return nil }

// AbortRun 中止运行（无临时状态，直接返回 nil）。
func (s *ToutiaoReaderFetchService) AbortRun(ctx context.Context, runID string) error { return nil }

// ──────────────────────────── 非导出函数 ────────────────────────────

// toutiaoFetchError 抓取执行错误。Python: toutiao_reader.py:852-854
func toutiaoFetchError(message string, cause error) error {
	opts := []exception.ErrorOption{exception.WithMsg(message)}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// toutiaoScopedError 带 scope 详情的错误。Python: toutiao_reader.py:78-85
func toutiaoScopedError(message string, scope string, cause error) error {
	opts := []exception.ErrorOption{
		exception.WithMsg(message),
		exception.WithDetails(map[string]any{"scope": scope}),
	}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return BuildError(StatusCodeContextProactiveFetchExecutionError, opts...)
}

// toutiaoArticleError 文章级错误。Python: toutiao_reader.py:87-89
func toutiaoArticleError(message string, cause error) error {
	return toutiaoScopedError(message, toutiaoArticleScope, cause)
}

// toutiaoSessionError 会话级错误。Python: toutiao_reader.py:91-93
func toutiaoSessionError(message string, cause error) error {
	return toutiaoScopedError(message, toutiaoSessionScope, cause)
}

// toutiaoErrorScope 读取错误 scope。Python: toutiao_reader.py:95-98
func toutiaoErrorScope(err error) any {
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

// toutiaoIsSessionWideError 文章读错误是否破坏会话。
// Python: toutiao_reader.py:109-118 _is_session_wide_error
func toutiaoIsSessionWideError(err error) bool {
	if toutiaoErrorScope(err) == anyString(toutiaoSessionScope) {
		return true
	}
	var statusErr *httpStatusError
	if errorsAs(RootProviderError(err), &statusErr) {
		return statusErr.status == 401 || statusErr.status == 403
	}
	// aiohttp ClientConnectionError/ClientPayloadError → Go 连接类错误
	root := RootProviderError(err)
	var urlErr *url.Error
	return errorsAs(root, &urlErr)
}

// toutiaoIsIsolatableArticleError 会话级致命、文章级隔离。
// Python: toutiao_reader.py:100-107
func toutiaoIsIsolatableArticleError(err error) bool {
	scope := toutiaoErrorScope(err)
	if scope == anyString(toutiaoSessionScope) {
		return false
	}
	return scope == anyString(toutiaoArticleScope) || IsCandidateReadError(err)
}

// toutiaoArticleFailure 失败记账。Python: toutiao_reader.py:120-127
func toutiaoArticleFailure(offset int, itemRef string) map[string]any {
	return map[string]any{
		"offset": offset, "item_ref": itemRef,
		"code":    StatusCodeContextProactiveFetchExecutionError.Code(),
		"message": "条目读取或解析失败",
	}
}

// toutiaoValidatedArticleCandidate 候选校验。Python: toutiao_reader.py:52-67
func toutiaoValidatedArticleCandidate(candidate map[string]any) (map[string]any, string, error) {
	for _, fieldName := range []string{"stable_id", "revision_id", "candidate_time", "resource_lane", "locator"} {
		value, ok := candidate[fieldName].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, "", toutiaoArticleError("Toutiao candidate is invalid", nil)
		}
	}
	rawArticle, ok := candidate["article"].(map[string]any)
	if !ok {
		return nil, "", toutiaoArticleError("Toutiao candidate has no article metadata", nil)
	}
	articleID := toutiaoArticleID(rawArticle)
	if articleID == "" || articleID != candidateString(candidate, "stable_id") || len(articleID) > 256 {
		return nil, "", toutiaoArticleError("Toutiao candidate has no stable ID", nil)
	}
	return rawArticle, articleID, nil
}

// toutiaoCandidateItemRef 候选引用。Python: toutiao_reader.py:69-76
func toutiaoCandidateItemRef(candidate map[string]any, offset int) string {
	if candidate != nil {
		for _, key := range []string{"stable_id", "locator"} {
			if value, ok := candidate[key].(string); ok && strings.TrimSpace(value) != "" {
				return truncateText(strings.TrimSpace(value), 256)
			}
		}
	}
	return fmt.Sprintf("toutiao-candidate-%d", offset)
}

// toutiaoValidateSelectionCursor 游标仅允许 _selection。Python: toutiao_reader.py:321-326
func toutiaoValidateSelectionCursor(cursor map[string]any) error {
	if cursor == nil {
		return nil
	}
	for key := range cursor {
		if key != "_selection" {
			return fmt.Errorf("Toutiao cursor contains unsupported fields")
		}
	}
	return nil
}

// toutiaoCandidate 候选构造。Python: toutiao_reader.py:328-377
func toutiaoCandidate(article map[string]any, profileToken string, sourceURL string, timeRange map[string]any, runStartedAt time.Time) (map[string]any, error) {
	articleID := toutiaoArticleID(article)
	if articleID == "" {
		return nil, toutiaoFetchError("Toutiao article has no stable ID", nil)
	}
	timestamp := toutiaoEffectiveTimestamp(article, runStartedAt)
	var candidateTime string
	if timestamp <= 0 {
		mode, _ := timeRange["mode"].(string)
		if mode != "all" {
			logger.Warn(logger.ComponentAgentCore).
				Str("article_id", articleID).
				Msg("Toutiao article has no usable published or updated time; skipping it")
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
	updatedValue := toutiaoUpdatedValue(article)
	updatedTimestamp := toutiaoTimestampNumber(updatedValue)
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
		"locator": toutiaoArticleURL(article, articleID),
		"article": article, "profile_token": profileToken, "source_url": sourceURL,
	}, nil
}

// toutiaoBootstrapProfile 引导主页（建立 cookie 会话）。
// Python: toutiao_reader.py:312-317 _bootstrap_profile
func toutiaoBootstrapProfile(ctx context.Context, s *ToutiaoReaderFetchService, sourceURL string) error {
	_, err := toutiaoRequestBody(ctx, s, toutiaoWithWid(sourceURL), nil, map[string]string{"Referer": sourceURL})
	return err
}

// toutiaoFetchArticleList 分页拉取文章列表（max_behot_time 游标 + token 去重）。
// Python: toutiao_reader.py:246-277
func toutiaoFetchArticleList(ctx context.Context, s *ToutiaoReaderFetchService, token string, referer string,
	stopWhen func([]map[string]any) (bool, error)) ([]map[string]any, error) {
	listURL := toutiaoAPIBase + "/api/pc/feed/"
	articles := make([]map[string]any, 0)
	articleIDs := map[string]bool{}
	maxBehotTime := "0"
	seenTokens := map[string]bool{"0": true}
	for page := 0; page < toutiaoMaxPages; page++ {
		payload, err := toutiaoRequestJSON(ctx, s, listURL, map[string]any{
			"category": "pc_profile_article", "utm_source": "toutiao",
			"visit_user_token": token, "max_behot_time": maxBehotTime,
		}, map[string]string{"Referer": referer})
		if err != nil {
			return nil, err
		}
		// Python: payload == {} and articles → 提前返回
		if object, ok := payload.(map[string]any); ok && len(object) == 0 && len(articles) > 0 {
			return articles, nil
		}
		pageArticles, nextToken, err := toutiaoListPage(payload)
		if err != nil {
			return nil, err
		}
		if len(pageArticles) == 0 {
			return articles, nil
		}
		for _, article := range pageArticles {
			articleID := toutiaoArticleID(article)
			if articleID != "" && articleIDs[articleID] {
				continue
			}
			if articleID != "" {
				articleIDs[articleID] = true
			}
			articles = append(articles, article)
		}
		if nextToken == "" {
			return articles, nil
		}
		if seenTokens[nextToken] {
			return nil, toutiaoFetchError("Toutiao article list pagination token did not advance", nil)
		}
		stop, err := stopWhen(articles)
		if err != nil {
			return nil, err
		}
		if stop {
			return articles, nil
		}
		seenTokens[nextToken] = true
		maxBehotTime = nextToken
	}
	return nil, toutiaoFetchError("Toutiao article list pagination exceeded the limit", nil)
}

// toutiaoFetchArticleBody 正文读取（inline/摘要回退 + 文章页）。
// Python: toutiao_reader.py:383-410 _fetch_article_body
func toutiaoFetchArticleBody(ctx context.Context, s *ToutiaoReaderFetchService, article map[string]any, referer string) (string, any, any, bool, bool, error) {
	inline := toutiaoContentValue(article)
	abstract := toutiaoContentValue(map[string]any{
		"content": firstNonEmptyAny(article["abstract"], article["description"]),
	})
	fallback := inline
	if fallback == "" {
		fallback = abstract
	}
	articleID := toutiaoArticleID(article)
	bodyURL := toutiaoAPIBase + fmt.Sprintf("/article/%s/", articleID)
	body, err := toutiaoRequestBody(ctx, s, bodyURL, nil, map[string]string{"Referer": referer})
	if err == nil {
		payload, payloadErr := toutiaoPayload(body, true)
		if payloadErr == nil {
			record, unwrapErr := toutiaoUnwrapRecord(payload)
			if unwrapErr == nil {
				content := toutiaoContentValue(record)
				if content != "" {
					bounded, truncated, boundErr := toutiaoBoundedContent(content)
					if boundErr == nil {
						snapshot := any(nil)
						if len(body) <= zhihuMaxRawBytes {
							snapshot = body
						}
						updated := toutiaoUpdatedValue(record)
						if updated == nil {
							updated = toutiaoUpdatedValue(article)
						}
						return bounded, snapshot, updated, truncated, false, nil
					}
					err = boundErr
				} else {
					err = toutiaoArticleError("Toutiao article body is unavailable", nil)
				}
			} else {
				err = unwrapErr
			}
		} else {
			err = payloadErr
		}
	}
	// Python except BaseError：无回退或会话级 → 上抛；否则摘要回退
	if err != nil {
		var baseErr *exception.BaseError
		if errorsAs(err, &baseErr) && (!fallbackExists(fallback) || toutiaoIsSessionWideError(err)) {
			return "", nil, nil, false, false, err
		}
	}
	if fallback == "" {
		return "", nil, nil, false, false, err
	}
	raw := []byte(zhihuCanonicalJSONCompact(article))
	content, truncated, boundErr := toutiaoBoundedContent(fallback)
	if boundErr != nil {
		return "", nil, nil, false, false, err
	}
	snapshot := any(nil)
	if len(raw) <= zhihuMaxRawBytes {
		snapshot = raw
	}
	return content, snapshot, toutiaoUpdatedValue(article), truncated, true, nil
}

// fallbackExists 回退内容存在判定。
func fallbackExists(value string) bool { return value != "" }

// toutiaoSourceURL 主页 URL 校验。Python: toutiao_reader.py:411-417
func toutiaoSourceURL(config *PersonalContextFetchServiceConfig) (string, error) {
	value, ok := config.Source["profile_url"].(string)
	if !ok || value == "" {
		return "", toutiaoFetchError("Toutiao profile URL is invalid", nil)
	}
	if _, err := toutiaoProfileToken(value); err != nil {
		return "", err
	}
	return value, nil
}

// toutiaoProfileToken 主页 token 提取。Python: toutiao_reader.py:419-433
func toutiaoProfileToken(profileURL string) (string, error) {
	parsed, err := url.Parse(profileURL)
	if err != nil {
		return "", toutiaoFetchError("Toutiao profile URL is invalid", nil)
	}
	host := strings.ToLower(parsed.Hostname())
	parts := zhihuSplitPathParts(parsed.Path)
	webParsed, webErr := url.Parse(toutiaoWebBase)
	webScheme := "https"
	if webErr == nil {
		webScheme = webParsed.Scheme
	}
	if parsed.Scheme != webScheme || !zhihuIsAllowedHost(host, toutiaoAllowedHostSuffix()) {
		return "", toutiaoFetchError("Toutiao profile URL is invalid", nil)
	}
	if len(parts) != 4 || parts[0] != "c" || parts[1] != "user" || parts[2] != "token" {
		return "", toutiaoFetchError("Toutiao profile URL is invalid", nil)
	}
	token := parts[3]
	if len(token) > 256 || !toutiaoTokenPattern.MatchString(token) {
		return "", toutiaoFetchError("Toutiao profile URL is invalid", nil)
	}
	return token, nil
}

// toutiaoWithWid 追加 wid 时间戳参数。Python: toutiao_reader.py:435-441
func toutiaoWithWid(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	query := parsed.Query()
	if query.Get("wid") == "" {
		query.Set("wid", fmt.Sprintf("%d", time.Now().UnixNano()/int64(time.Millisecond)))
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// toutiaoListPage 列表页三形态解析。Python: toutiao_reader.py:443-463
func toutiaoListPage(payload any) ([]map[string]any, string, error) {
	if items, ok := payload.([]any); ok {
		result := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				result = append(result, m)
			}
		}
		return result, "", nil
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return nil, "", toutiaoFetchError("Toutiao article list response is invalid", nil)
	}
	var page []map[string]any
	rawData, hasData := object["data"]
	if dataList, ok := rawData.([]any); ok && hasData {
		page = make([]map[string]any, 0, len(dataList))
		for _, item := range dataList {
			if m, ok := item.(map[string]any); ok {
				page = append(page, m)
			}
		}
	} else if dataMap, ok := rawData.(map[string]any); ok && hasData {
		nested := firstNonEmptyAny(dataMap["data"], dataMap["list"], dataMap["items"])
		nestedList, ok := nested.([]any)
		if !ok {
			return nil, "", toutiaoFetchError("Toutiao article list response is invalid", nil)
		}
		page = make([]map[string]any, 0, len(nestedList))
		for _, item := range nestedList {
			if m, ok := item.(map[string]any); ok {
				page = append(page, m)
			}
		}
	} else {
		nested := firstNonEmptyAny(object["list"], object["items"])
		nestedList, ok := nested.([]any)
		if !ok {
			return nil, "", toutiaoFetchError("Toutiao article list response is invalid", nil)
		}
		page = make([]map[string]any, 0, len(nestedList))
		for _, item := range nestedList {
			if m, ok := item.(map[string]any); ok {
				page = append(page, m)
			}
		}
	}
	nextToken := toutiaoNextToken(object)
	return page, nextToken, nil
}

// toutiaoNextToken 翻页令牌提取。Python: toutiao_reader.py:465-478
func toutiaoNextToken(payload map[string]any) string {
	for _, containerName := range []string{"next", "next_info", "extra"} {
		if container, ok := payload[containerName].(map[string]any); ok {
			for _, key := range []string{"max_behot_time", "max_behot_time_str", "behot_time", "next_max_behot_time"} {
				if value, exists := container[key]; exists && value != nil && value != false {
					text := fmt.Sprintf("%v", value)
					if text != "" {
						return text
					}
				}
			}
		}
	}
	for _, key := range []string{"max_behot_time", "max_behot_time_str", "next_max_behot_time"} {
		if value, exists := payload[key]; exists && value != nil && value != false {
			text := fmt.Sprintf("%v", value)
			if text != "" {
				return text
			}
		}
	}
	return ""
}

// toutiaoUnwrapRecord 正文载荷解包。Python: toutiao_reader.py:480-491
func toutiaoUnwrapRecord(payload any) (map[string]any, error) {
	object, ok := payload.(map[string]any)
	if !ok {
		return nil, toutiaoSessionError("Toutiao article body response is invalid", nil)
	}
	if data, ok := object["data"].(map[string]any); ok {
		if article, ok := data["article"].(map[string]any); ok {
			return article, nil
		}
		if articleInfo, ok := data["articleInfo"].(map[string]any); ok {
			return articleInfo, nil
		}
		return data, nil
	}
	return object, nil
}

// toutiaoContentValue 正文键回退。Python: toutiao_reader.py:493-499
func toutiaoContentValue(record map[string]any) string {
	for _, key := range []string{"content", "body", "html", "text"} {
		if value, ok := record[key].(string); ok && strings.TrimSpace(value) != "" {
			return zhihuHTMLToText(value)
		}
	}
	return ""
}

// toutiaoBoundedContent 有界正文。Python: toutiao_reader.py:501-506
func toutiaoBoundedContent(value string) (string, bool, error) {
	text := zhihuHTMLToText(value)
	if text == "" {
		return "", false, toutiaoArticleError("Toutiao article body is empty", nil)
	}
	truncated := len(text) > zhihuMaxContentChars
	if truncated {
		text = text[:zhihuMaxContentChars]
	}
	return text, truncated, nil
}

// toutiaoChangeItem 文章 → RawChangeItem。Python: toutiao_reader.py:516-553
func toutiaoChangeItem(article map[string]any, articleID string, profileToken string, sourceURL string,
	body string, rawSnapshot any, updatedValue any, contentTruncated bool, contentFallback bool) *RawChangeItem {
	title := zhihuBoundedText(article["title"], articleID)
	articleURL := toutiaoArticleURL(article, articleID)
	updatedTimestamp := toutiaoTimestampNumber(updatedValue)
	revision := zhihuRevisionID(body, updatedValue, updatedTimestamp)
	metadata := map[string]any{
		"platform":             "toutiao",
		"profile_token":        profileToken,
		"article_id":           articleID,
		"profile_url":          sourceURL,
		"published_at":         anyString(zhihuTimestampText(firstNonEmptyAny(article["publish_time"], article["publishTime"]))),
		"updated_at":           anyString(zhihuTimestampText(updatedValue)),
		"content_truncated":    contentTruncated,
		"content_fallback":     contentFallback,
		"raw_snapshot_omitted": rawSnapshot == nil,
	}
	return &RawChangeItem{
		LogicalID:   fmt.Sprintf("toutiao_reader:article:%s", articleID),
		RevisionID:  revision,
		Operation:   "upsert",
		Title:       &title,
		Content:     &body,
		OriginalRef: articleURL,
		Metadata:    metadata,
		RawSnapshot: rawSnapshot,
	}
}

// toutiaoArticleURL 文章链接回退。Python: toutiao_reader.py:555-563
func toutiaoArticleURL(article map[string]any, articleID string) string {
	value := firstNonEmptyString(article["article_url"], article["url"])
	if strings.HasPrefix(value, "https://") {
		parsed, err := url.Parse(value)
		if err == nil {
			host := strings.ToLower(parsed.Hostname())
			if parsed.User == nil && zhihuIsAllowedHost(host, "toutiao.com") {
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
	return toutiaoAPIBase + fmt.Sprintf("/article/%s/", articleID)
}

// toutiaoArticleID 文章 ID 提取。Python: toutiao_reader.py:565-573
func toutiaoArticleID(article map[string]any) string {
	for _, key := range []string{"item_id", "group_id", "id", "itemId", "groupId", "article_id"} {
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

// toutiaoUpdatedValue 更新时间原始值。Python: toutiao_reader.py:575-580
func toutiaoUpdatedValue(article map[string]any) any {
	for _, key := range []string{"updated", "updated_at", "updated_time", "update_time"} {
		if value, exists := article[key]; exists && value != nil {
			return value
		}
	}
	return nil
}

// toutiaoEffectiveTimestamp 生效时间（绝对优先、相对兜底）。
// Python: toutiao_reader.py:582-612
func toutiaoEffectiveTimestamp(article map[string]any, now time.Time) float64 {
	var absolute, relative []float64
	for _, key := range []string{
		"publish_time", "publishTime", "published_at", "behot_time", "create_time",
		"createTime", "datetime", "updated", "updated_at", "updated_time", "update_time",
	} {
		value := article[key]
		timestamp := toutiaoTimestampNumber(value)
		if timestamp > 0 {
			absolute = append(absolute, timestamp)
			continue
		}
		// behot_time 在新载荷中携带相对标签（1天内）；绝对字段优先，
		// 仅当标签是唯一时间信息时才回退近似值。
		timestamp = toutiaoRelativeTimestamp(value, now)
		if timestamp > 0 {
			relative = append(relative, timestamp)
		}
	}
	if len(absolute) > 0 {
		return maxFloat64(absolute)
	}
	if len(relative) > 0 {
		return maxFloat64(relative)
	}
	return 0.0
}

// maxFloat64 最大值。
func maxFloat64(values []float64) float64 {
	result := 0.0
	for _, value := range values {
		if value > result {
			result = value
		}
	}
	return result
}

// toutiaoTimestampNumber 时间戳归一。Python: toutiao_reader.py:614-645（zhihu 同构）
func toutiaoTimestampNumber(value any) float64 {
	return zhihuTimestampNumber(value)
}

// toutiaoRelativeTimestamp 相对标签 → epoch（run 起点锚定）。
// Python: toutiao_reader.py:647-669
func toutiaoRelativeTimestamp(value any, now time.Time) float64 {
	text, ok := value.(string)
	if !ok {
		return 0.0
	}
	trimmed := strings.TrimSpace(text)
	age, fixed := toutiaoRelativeFixedAge[trimmed]
	if !fixed {
		matched := toutiaoRelativeTimePattern.FindStringSubmatch(trimmed)
		if matched == nil {
			return 0.0
		}
		if matched[3] == "内" {
			age = 0.0
		} else {
			count, err := strconvParseFloat(matched[1])
			if err != nil {
				return 0.0
			}
			age = count * toutiaoRelativeUnitSeconds[matched[2]]
		}
	}
	// Python anchor 允许 naive datetime 补 UTC；Go time 恒携带位置，直接取 Unix 秒
	return float64(now.Unix()) - age
}

// toutiaoPayload 载荷解析（JSON / RENDER_DATA 内嵌 HTML 双格式）。
// Python: toutiao_reader.py:694-714 _payload
func toutiaoPayload(body []byte, allowHTML bool) (any, error) {
	var value any
	if err := json.Unmarshal(body, &value); err == nil {
		return value, nil
	} else if !allowHTML {
		return nil, toutiaoSessionError("Toutiao response is not valid JSON", nil)
	}
	text := string(body)
	matched := toutiaoRenderDataPattern.FindStringSubmatch(text)
	if matched != nil {
		raw := htmlUnescape(strings.TrimSpace(matched[1]))
		for _, candidate := range []string{urlDecode(raw), raw} {
			var parsed any
			if err := json.Unmarshal([]byte(htmlUnescape(candidate)), &parsed); err == nil {
				return parsed, nil
			}
		}
		return nil, toutiaoSessionError("Toutiao embedded page data is invalid", nil)
	}
	lowered := strings.ToLower(text)
	for _, marker := range toutiaoCaptchaMarkers {
		if strings.Contains(lowered, marker) {
			return nil, toutiaoSessionError("Toutiao page was rejected by the public endpoint", nil)
		}
	}
	return nil, toutiaoSessionError("Toutiao response page structure is invalid", nil)
}

// urlDecode URL 解码。
func urlDecode(value string) string {
	decoded, err := url.QueryUnescape(value)
	if err != nil {
		return value
	}
	return decoded
}

// toutiaoRequestBody 有界字节读取（带重试 + cookie）。Python: toutiao_reader.py:716-731
func toutiaoRequestBody(ctx context.Context, s *ToutiaoReaderFetchService, bodyURL string,
	params map[string]any, headers map[string]string) ([]byte, error) {
	result, err := RetryProviderRead(func() ([]byte, error) {
		return toutiaoRequestBodyOnce(ctx, s, bodyURL, params, headers)
	}, RetryReadOptions{
		Provider:      "toutiao_reader",
		OperationName: "body_http_read",
		Classify:      zhihuReaderRetryReason,
	})
	if err != nil {
		return nil, toutiaoFetchError("Toutiao request failed", err)
	}
	return result, nil
}

// toutiaoRequestJSON 带解析读取（allow_html=False）。Python: toutiao_reader.py:733-749
func toutiaoRequestJSON(ctx context.Context, s *ToutiaoReaderFetchService, requestURL string,
	params map[string]any, headers map[string]string) (any, error) {
	result, err := RetryProviderRead(func() (any, error) {
		body, bodyErr := toutiaoRequestBodyOnce(ctx, s, requestURL, params, headers)
		if bodyErr != nil {
			return nil, bodyErr
		}
		return toutiaoPayload(body, false)
	}, RetryReadOptions{
		Provider:      "toutiao_reader",
		OperationName: "list_json_http_read",
		Classify:      zhihuReaderRetryReason,
	})
	if err != nil {
		return nil, toutiaoFetchError("Toutiao request failed", err)
	}
	return result, nil
}

// toutiaoRequestBodyOnce 单次请求（https+toutiao.com 重定向守卫）。
// Python: toutiao_reader.py:751-785
func toutiaoRequestBodyOnce(ctx context.Context, s *ToutiaoReaderFetchService, bodyURL string,
	params map[string]any, headers map[string]string) ([]byte, error) {
	httpClient := &http.Client{Timeout: toutiaoRequestTimeoutSeconds * time.Second}
	currentURL := bodyURL
	currentParams := params
	for redirect := 0; redirect < 6; redirect++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, currentURL, nil)
		if err != nil {
			return nil, toutiaoFetchError("Toutiao request failed", err)
		}
		req.Header.Set("Accept", "application/json,text/html")
		req.Header.Set("User-Agent", toutiaoUserAgent)
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		for name, values := range s.cookies {
			for _, cookieValue := range values {
				req.AddCookie(&http.Cookie{Name: name, Value: cookieValue})
			}
		}
		if len(currentParams) > 0 {
			query := req.URL.Query()
			for key, value := range currentParams {
				query.Set(key, fmt.Sprintf("%v", value))
			}
			req.URL.RawQuery = query.Encode()
		}
		response, doErr := httpClient.Do(req)
		if doErr != nil {
			return nil, toutiaoFetchError("Toutiao request failed", doErr)
		}
		switch response.StatusCode {
		case 301, 302, 303, 307, 308:
			location := response.Header.Get("Location")
			_ = response.Body.Close()
			if location == "" {
				return nil, toutiaoFetchError("Toutiao redirect is invalid", nil)
			}
			redirected := resolveRelativeURL(currentURL, location)
			parsed, parseErr := url.Parse(redirected)
			webParsed, webErr := url.Parse(toutiaoWebBase)
			webScheme := "https"
			if webErr == nil {
				webScheme = webParsed.Scheme
			}
			if parseErr != nil || parsed.Scheme != webScheme || !zhihuIsAllowedHost(strings.ToLower(parsed.Hostname()), toutiaoAllowedHostSuffix()) {
				return nil, toutiaoFetchError("Toutiao redirect left the allowed host", nil)
			}
			currentURL = redirected
			currentParams = nil
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			return nil, &httpStatusError{status: response.StatusCode, err: fmt.Errorf("Toutiao request returned an unsuccessful HTTP status %d", response.StatusCode)}
		}
		for _, cookie := range response.Cookies() {
			if s.cookies[cookie.Name] == nil {
				s.cookies[cookie.Name] = map[string]string{}
			}
			s.cookies[cookie.Name][cookie.Value] = cookie.Value
		}
		body, readErr := toutiaoReadResponseBody(response)
		_ = response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if len(body) == 0 {
			return nil, io.EOF // Python: EOFError("Toutiao response body is empty")
		}
		return body, nil
	}
	return nil, toutiaoFetchError("Toutiao request redirected too many times", nil)
}

// toutiaoReadResponseBody 有界响应读取。Python: toutiao_reader.py:787-818
func toutiaoReadResponseBody(response *http.Response) ([]byte, error) {
	if contentLength := response.Header.Get("Content-Length"); contentLength != "" {
		size, err := parsePositiveInt(contentLength)
		if err != nil {
			return nil, toutiaoFetchError("Toutiao response size is invalid", err)
		}
		if size > zhihuMaxResponseBytes {
			return nil, toutiaoFetchError("Toutiao response exceeds the size limit", nil)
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
				return nil, toutiaoFetchError("Toutiao response exceeds the size limit", nil)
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
