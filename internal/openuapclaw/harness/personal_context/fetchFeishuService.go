// FeishuFetchService 服务半边：飞书 docs/tasks/calendar/wiki 抓取。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/feishu.py:1129-1484
// （一比一移植；CLI 基建与授权链见 fetchFeishu.go）。
package personal_context

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// FeishuFetchService 抓取飞书 docs/tasks/calendar events/wiki 节点。
// Python: feishu.py:1129-1131 FeishuFetchService
type FeishuFetchService struct {
	config *PersonalContextFetchServiceConfig
	home   string
}

// feishuDefaultMaxItems 单 run 默认上限。Python: feishu.py:33 同名常量的服务侧默认
const feishuDefaultMaxItems = 25

// ──────────────────────────── 导出函数 ────────────────────────────

// NewFeishuFetchService 缝1 工厂注册体。
func NewFeishuFetchService(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
	return &FeishuFetchService{config: config, home: home}, nil
}

// PrepareRun 返回一次 run 的完整内存候选列表。
// Python: feishu.py:1132-1161 prepare_run
func (s *FeishuFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	_ = runID
	if err := feishuEnsureAuthorized(ctx, s.config); err != nil {
		return nil, err
	}
	source := s.config.Source
	mode := strings.ToLower(candidateString(source, "mode"))
	var candidates []map[string]any
	var err error
	if mode == "wiki_space" {
		candidates, err = s.discoverWiki(ctx, source, runStartedAt)
	} else {
		candidates, err = s.discoverAccount(ctx, source, runStartedAt)
	}
	if err != nil {
		return nil, err
	}
	maxItems := feishuDefaultMaxItems
	if s.config.MaxItemsPerRun != nil && *s.config.MaxItemsPerRun > 0 {
		maxItems = *s.config.MaxItemsPerRun
	}
	return SelectLatestCandidates(candidates, cursor, maxItems, includeFailed)
}

// Fetch 按候选顺序产出完整批次（逐候选内容读取）。
// Python: feishu.py:1163-1212 fetch
func (s *FeishuFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	_ = runID
	var nextCursor map[string]any
	if cursor != nil {
		nextCursor = deepCopyMap(cursor)
	}
	if len(candidates) == 0 {
		return yield(&FetchBatch{BatchID: "batch-0", NextCursor: nextCursor})
	}
	for index := 0; index < len(candidates); index += gitcodeBatchSize {
		end := index + gitcodeBatchSize
		if end > len(candidates) {
			end = len(candidates)
		}
		chunk := candidates[index:end]
		items := make([]RawChangeItem, 0, len(chunk))
		successOffsets := make([]int, 0, len(chunk))
		failures := make([]map[string]any, 0)
		for offset, candidate := range chunk {
			itemRef, err := feishuValidatedCandidateItemRef(candidate)
			if err != nil {
				return err
			}
			item, readErr := s.readCandidate(ctx, candidate)
			if readErr != nil {
				if !feishuIsCandidateReadError(readErr) {
					return readErr
				}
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
			BatchID:        fmt.Sprintf("batch-%d", index/gitcodeBatchSize),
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

// CommitRun 提交运行（飞书 provider 无临时状态。Python: feishu.py 无覆写 → base 空实现）。
func (s *FeishuFetchService) CommitRun(ctx context.Context, runID string) error { return nil }

// AbortRun 中止运行（无临时状态，直接返回 nil）。
func (s *FeishuFetchService) AbortRun(ctx context.Context, runID string) error { return nil }

// ──────────────────────────── 非导出函数 ────────────────────────────

// discoverAccount 账户级发现（docs/tasks/calendar）。
// Python: feishu.py:1214-1264 _discover_account
func (s *FeishuFetchService) discoverAccount(ctx context.Context, source map[string]any, runStartedAt time.Time) ([]map[string]any, error) {
	rawResources, ok := source["resources"].([]any)
	resources := make([]string, 0)
	if ok {
		for _, item := range rawResources {
			resources = append(resources, fmt.Sprintf("%v", item))
		}
	}
	candidates := make([]map[string]any, 0)
	if containsString(resources, "docs") {
		discovered, err := s.discoverDocs(ctx, source, runStartedAt)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, discovered...)
	}
	if containsString(resources, "tasks") {
		values, err := feishuPagedCLI(ctx, feishuCLIArgs("task", "+get-my-tasks"), "--page-token", "tasks")
		if err != nil {
			return nil, err
		}
		for _, value := range values {
			identifier := feishuStableIdentifier(value, "task", "guid", "task_id", "id", "url")
			logicalID := fmt.Sprintf("feishu:task:%s", identifier)
			candidate, err := feishuCandidate("tasks", logicalID, feishuRevision(value, ""),
				feishuOriginalRef(value, fmt.Sprintf("feishu://task/%s", identifier)),
				value, s.config.TimeRange, runStartedAt,
				map[string]any{"kind": "task", "payload": value, "identifier": identifier})
			if err != nil {
				return nil, err
			}
			if candidate != nil {
				candidates = append(candidates, candidate)
			}
		}
	}
	if containsString(resources, "calendar") {
		args := feishuCLIArgs("calendar", "+agenda")
		if start, ok := source["start"].(string); ok {
			args = append(args, "--start", start)
		}
		if end, ok := source["end"].(string); ok {
			args = append(args, "--end", end)
		}
		payload, err := feishuRunCLIReadJSON(ctx, args, feishuCLITimeoutSeconds)
		if err != nil {
			return nil, err
		}
		values, err := feishuAsItems(payload, "calendar")
		if err != nil {
			return nil, err
		}
		for _, value := range values {
			identifier := feishuStableIdentifier(value, "event", "event_id", "id", "uid", "url")
			logicalID := fmt.Sprintf("feishu:calendar:%s", identifier)
			candidate, err := feishuCandidate("calendar", logicalID, feishuRevision(value, ""),
				feishuOriginalRef(value, fmt.Sprintf("feishu://calendar/%s", identifier)),
				value, s.config.TimeRange, runStartedAt,
				map[string]any{"kind": "calendar", "payload": value, "identifier": identifier})
			if err != nil {
				return nil, err
			}
			if candidate != nil {
				candidates = append(candidates, candidate)
			}
		}
	}
	return candidates, nil
}

// discoverDocs 文档发现（document_ids 直取 或 search 分页）。
// Python: feishu.py:1266-1360 _discover_docs
func (s *FeishuFetchService) discoverDocs(ctx context.Context, source map[string]any, runStartedAt time.Time) ([]map[string]any, error) {
	var found []map[string]any
	if rawIDs, ok := source["document_ids"].([]any); ok {
		found = make([]map[string]any, 0, len(rawIDs))
		for _, rawID := range rawIDs {
			documentID := fmt.Sprintf("%v", rawID)
			payloadValue, err := feishuRunCLIReadJSON(ctx,
				feishuCLIArgs("docs", "+fetch", "--doc", documentID, "--doc-format", "markdown"),
				feishuCLITimeoutSeconds)
			if err != nil {
				return nil, err
			}
			payload, err := feishuAsObject(payloadValue, "document")
			if err != nil {
				return nil, err
			}
			metadataMap, content := feishuContentFromPayload(payload)
			found = append(found, map[string]any{
				"document_id": documentID,
				"metadata":    metadataMap,
				"payload":     payload,
				"content":     content,
			})
		}
	} else {
		args := feishuCLIArgs("docs", "+search", "--page-size", "20")
		if query, ok := source["query"].(string); ok {
			args = append(args, "--query", query)
		}
		found = []map[string]any{}
		values, err := feishuPagedCLI(ctx, args, "--page-token", "document search")
		if err != nil {
			return nil, err
		}
		for _, value := range values {
			// 搜索命中只在顶层携带高亮标题/摘要；token/url/时间戳都在 result_meta。
			// 命中本体读不出可用时间，回退哈希身份。
			metadata, hasMeta := value["result_meta"].(map[string]any)
			if !hasMeta {
				metadata = value
			}
			// 文档端点只接受 docx（其余类型读取会失败），发现期剔除而非炸整 run。
			docType := feishuString(metadata, "doc_types")
			if docType != "" && strings.ToLower(docType) != "docx" {
				continue
			}
			content := firstNonEmptyString(value["content"], value["summary"], value["description"])
			entry := map[string]any{
				"document_id": feishuStableIdentifier(metadata, "doc", "document_id", "doc_id", "token", "id"),
				"metadata":    metadata,
				"payload":     nil,
				"content":     content,
				"title":       feishuSearchHitTitle(value),
			}
			if content != "" {
				entry["payload"] = value
			}
			found = append(found, entry)
		}
	}
	result := make([]map[string]any, 0)
	for _, discovered := range found {
		metadata, ok := discovered["metadata"].(map[string]any)
		if !ok {
			return nil, feishuFetchError("Feishu document metadata is invalid", nil)
		}
		documentID := candidateString(discovered, "document_id")
		logicalID := fmt.Sprintf("feishu:doc:%s", documentID)
		content := discovered["content"]
		var revisionSource string
		if content != nil {
			revisionSource = feishuMarkdown(content)
		}
		revision := feishuRevision(metadata, revisionSource)
		titleValue := discovered["title"]
		var title string
		if text, ok := titleValue.(string); ok {
			title = text
		}
		extra := map[string]any{
			"kind":        "doc",
			"document_id": documentID,
			"metadata":    metadata,
			"payload":     discovered["payload"],
			"content":     content,
			"title":       title,
			"query":       source["query"],
		}
		candidate, err := feishuCandidate("docs", logicalID, revision,
			feishuOriginalRef(metadata, fmt.Sprintf("feishu://doc/%s", documentID)),
			metadata, s.config.TimeRange, runStartedAt, extra)
		if err != nil {
			return nil, err
		}
		if candidate != nil {
			result = append(result, candidate)
		}
	}
	return result, nil
}

// discoverWiki wiki 空间发现。Python: feishu.py:1361-1398 _discover_wiki
func (s *FeishuFetchService) discoverWiki(ctx context.Context, source map[string]any, runStartedAt time.Time) ([]map[string]any, error) {
	spaceID := strings.TrimSpace(candidateString(source, "wiki_space_id"))
	if spaceID == "" {
		return nil, feishuFetchError("Feishu wiki_space requires wiki_space_id", nil)
	}
	maxDepth := 3
	if rawDepth, ok := source["max_depth"].(float64); ok {
		maxDepth = int(rawDepth)
	} else if rawDepth, ok := source["max_depth"].(int); ok {
		maxDepth = rawDepth
	}
	maxNodes := 200
	if rawNodes, ok := source["max_nodes"].(float64); ok {
		maxNodes = int(rawNodes)
	} else if rawNodes, ok := source["max_nodes"].(int); ok {
		maxNodes = rawNodes
	}
	var parent string
	if token, ok := source["root_node_token"].(string); ok && token != "" {
		parent = token
	}
	nodes, err := feishuScanWiki(ctx, spaceID, parent, []string{}, 0, maxDepth, maxNodes)
	if err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0)
	for _, node := range nodes {
		nodeToken := candidateString(node, "node_token")
		logicalID := fmt.Sprintf("feishu:wiki:%s:%s", spaceID, nodeToken)
		candidate, err := feishuCandidate("wiki", logicalID, feishuRevision(node, ""),
			fmt.Sprintf("feishu://wiki/%s/%s", spaceID, nodeToken),
			node, s.config.TimeRange, runStartedAt,
			map[string]any{"kind": "wiki", "space_id": spaceID, "node": node})
		if err != nil {
			return nil, err
		}
		if candidate != nil {
			result = append(result, candidate)
		}
	}
	return result, nil
}

// readCandidate 单候选内容读取（doc/task/calendar/wiki 四分支）。
// Python: feishu.py:1400-1484 _read_candidate
func (s *FeishuFetchService) readCandidate(ctx context.Context, candidate map[string]any) (*RawChangeItem, error) {
	kind := candidateString(candidate, "kind")
	revisionID := candidateString(candidate, "revision_id")
	logicalID := candidateString(candidate, "stable_id")
	locator := candidateString(candidate, "locator")
	if revisionID == "" || logicalID == "" || locator == "" {
		return nil, feishuFetchError("Feishu candidate is invalid", nil)
	}
	switch kind {
	case "doc":
		documentID := candidateString(candidate, "document_id")
		payload, _ := candidate["payload"].(map[string]any)
		content := candidate["content"]
		metadata, metaOK := candidate["metadata"].(map[string]any)
		if !metaOK {
			return nil, feishuFetchError("Feishu document candidate is invalid", nil)
		}
		if payload == nil {
			payloadValue, err := feishuRunCLIReadJSON(ctx,
				feishuCLIArgs("docs", "+fetch", "--doc", documentID, "--doc-format", "markdown"),
				feishuCLITimeoutSeconds)
			if err != nil {
				return nil, err
			}
			object, err := feishuAsObject(payloadValue, "document")
			if err != nil {
				return nil, err
			}
			payload = object
			fetchedMetadata, fetchedContent := feishuContentFromPayload(payload)
			metadata = fetchedMetadata
			content = fetchedContent
		}
		// 搜索命中的标题只存在于自身（文档 fetch 的 metadata 无标题）。
		title := strings.TrimSpace(candidateString(candidate, "title"))
		if title == "" {
			title = feishuTitle(metadata, fmt.Sprintf("Feishu doc %s", documentID))
		}
		return feishuMakeUpsert(logicalID, "docs", payload, title, content, locator, revisionID,
			map[string]any{"document_id": documentID, "query": candidate["query"]}), nil
	case "task", "calendar":
		payload, ok := candidate["payload"].(map[string]any)
		if !ok {
			return nil, feishuFetchError("Feishu list candidate is invalid", nil)
		}
		identifier := candidateString(candidate, "identifier")
		var resource string
		var content any
		var metadata map[string]any
		if kind == "task" {
			content = firstNonEmptyAny(payload["notes"], payload["description"], payload["content"])
			title := feishuTitle(payload, fmt.Sprintf("Feishu task %s", identifier))
			metadata = map[string]any{"task_id": identifier}
			resource = "tasks"
			// task 分支 content 缺省回退标题（Python: content or title）
			return feishuMakeUpsertList(logicalID, resource, payload, title, content, title, locator, revisionID, metadata), nil
		}
		content = firstNonEmptyAny(payload["description"], payload["content"])
		title := feishuTitle(payload, fmt.Sprintf("Feishu event %s", identifier))
		metadata = map[string]any{
			"event_id": identifier,
			"start":    firstNonEmptyAny(payload["start"], payload["start_time"]),
			"end":      firstNonEmptyAny(payload["end"], payload["end_time"]),
		}
		resource = "calendar"
		return feishuMakeUpsertList(logicalID, resource, payload, title, content, title, locator, revisionID, metadata), nil
	case "wiki":
		node, ok := candidate["node"].(map[string]any)
		if !ok {
			return nil, feishuFetchError("Feishu Wiki candidate is invalid", nil)
		}
		payload, content, err := feishuFetchWikiContent(ctx, node, s.home)
		if err != nil {
			return nil, err
		}
		return feishuMakeUpsert(logicalID, "wiki", payload,
			feishuTitle(node, firstNonEmptyString(node["node_token"], "Wiki")),
			content, locator, revisionID,
			map[string]any{
				"space_id":   candidate["space_id"],
				"node_token": node["node_token"],
				"wiki_path":  node["path"],
				"obj_type":   node["obj_type"],
			}), nil
	default:
		return nil, feishuFetchError("Feishu candidate kind is invalid", nil)
	}
}

// feishuMakeUpsertList task/calendar 变体（content 缺省回退标题）。
// Python: feishu.py:1436-1455（content or title 语义）
func feishuMakeUpsertList(logicalID string, resource string, payload map[string]any, title string, content any, fallbackTitle string, locator string, revisionID string, metadata map[string]any) *RawChangeItem {
	if content == nil || feishuMarkdown(content) == "" {
		content = fallbackTitle
	}
	return feishuMakeUpsert(logicalID, resource, payload, title, content, locator, revisionID, metadata)
}

// firstNonEmptyAny 多候选 any 取首个非空。
func firstNonEmptyAny(values ...any) any {
	for _, value := range values {
		if value == nil {
			continue
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
			continue
		}
		return value
	}
	return nil
}
