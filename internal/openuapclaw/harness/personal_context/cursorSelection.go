// Package personal_context —— 采集游标选择与有界游标助手。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/cursor_selection.py（一比一移植）。
package personal_context

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ──────────────────────────── 常量 ────────────────────────────

// selectionKey 游标选择键。Python: cursor_selection.py:13 _SELECTION_KEY
const selectionKey = "_selection"

// failureExampleLimit 失败示例上限。Python: cursor_selection.py:17 _FAILURE_EXAMPLE_LIMIT
const failureExampleLimit = 20

// ──────────────────────────── 全局变量 ────────────────────────────
// receiptFields 收据字段集。Python: cursor_selection.py:14 _RECEIPT_FIELDS
var receiptFields = []string{"resource_lane", "stable_id", "revision_id", "candidate_time"}

// failureFields 失败登记字段集。Python: cursor_selection.py:15 _FAILURE_FIELDS
var failureFields = []string{"token", "item_ref", "code", "message", "failed_at"}

// failureTokenPattern 失败令牌形态。Python: cursor_selection.py:16 _FAILURE_TOKEN
var failureTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32}$`)

// ──────────────────────────── 导出函数 ────────────────────────────
// RecordCompletedCandidates 返回带离散成功版本收据的游标副本。
// Python: cursor_selection.py:278 record_completed_candidates
func RecordCompletedCandidates(cursor map[string]any, completed []map[string]any) (map[string]any, error) {
	var updated map[string]any
	if cursor != nil {
		updated = deepCopyMap(cursor)
	} else {
		updated = map[string]any{}
	}
	selection, err := selectionCopy(updated)
	if err != nil {
		return nil, err
	}
	receipts, _ := selection["completed"].([]map[string]string)
	failedSelection, _ := selection["failed"].(map[string]any)
	rawTokens, _ := failedSelection["tokens"].([]string)
	failedTokens := map[string]struct{}{}
	for _, token := range rawTokens {
		failedTokens[token] = struct{}{}
	}
	rawFailureExamples, _ := failedSelection["examples"].([]any)
	earliest := selection["earliest_considered"]
	byKey := map[[3]string]map[string]string{}
	keyOrder := map[[3]string]string{}
	for _, receipt := range receipts {
		key := versionKey(map[string]any{
			"resource_lane": receipt["resource_lane"],
			"stable_id":     receipt["stable_id"],
			"revision_id":   receipt["revision_id"],
		})
		byKey[key] = receipt
		keyOrder[key] = receipt["candidate_time"]
	}
	latest := selection["latest_seen_time"]
	for _, rawCandidate := range completed {
		candidate, copyErr := candidateCopy(rawCandidate)
		if copyErr != nil {
			return nil, copyErr
		}
		resourcePrefix := failureResourcePrefix(candidate)
		filteredTokens := map[string]struct{}{}
		for token := range failedTokens {
			if !strings.HasPrefix(token, resourcePrefix) {
				filteredTokens[token] = struct{}{}
			}
		}
		failedTokens = filteredTokens
		var filteredExamples []any
		for _, example := range rawFailureExamples {
			typedExample, ok := example.(map[string]any)
			if ok {
				if token, isString := typedExample["token"].(string); isString &&
					!strings.HasPrefix(token, resourcePrefix) {
					filteredExamples = append(filteredExamples, example)
				}
			}
		}
		rawFailureExamples = filteredExamples
		candidateTime, _ := candidate["candidate_time"].(string)
		if earliest != nil {
			earliestValue, _ := earliest.(string)
			candidateValue, _ := timeSortValue(candidateTime)
			earliestValue2, _ := timeSortValue(earliestValue)
			if candidateValue < earliestValue2 {
				continue
			}
		}
		key := versionKey(candidate)
		receipt := receiptFromCandidate(candidate)
		if current, present := byKey[key]; !present {
			byKey[key] = receipt
		} else {
			currentTime, _ := timeSortValueText(current["candidate_time"])
			if candidateTimeSort, _ := timeSortValue(candidateTime); candidateTimeSort > currentTime {
				byKey[key] = receipt
			}
		}
		keyOrder[key] = candidateTime
		if latest == nil {
			latest = candidateTime
		} else {
			latestValue, _ := timeSortValue(latest)
			if candidateValue, _ := timeSortValue(candidateTime); candidateValue > latestValue {
				latest = candidateTime
			}
		}
	}
	var retainedReceipts []map[string]string
	for _, receipt := range byKey {
		retainedReceipts = append(retainedReceipts, receipt)
	}
	sort.Slice(retainedReceipts, func(i, j int) bool {
		ti, _ := timeSortValue(retainedReceipts[i]["candidate_time"])
		tj, _ := timeSortValue(retainedReceipts[j]["candidate_time"])
		if ti != tj {
			return ti > tj
		}
		ki, kj := versionKey(map[string]any{
			"resource_lane": retainedReceipts[i]["resource_lane"],
			"stable_id":     retainedReceipts[i]["stable_id"],
			"revision_id":   retainedReceipts[i]["revision_id"],
		}), versionKey(map[string]any{
			"resource_lane": retainedReceipts[j]["resource_lane"],
			"stable_id":     retainedReceipts[j]["stable_id"],
			"revision_id":   retainedReceipts[j]["revision_id"],
		})
		if ki[0] != kj[0] {
			return ki[0] < kj[0]
		}
		if ki[1] != kj[1] {
			return ki[1] < kj[1]
		}
		return ki[2] < kj[2]
	})
	selection["completed"] = retainedReceipts
	selection["latest_seen_time"] = latest
	sortedTokens := sortedStringSet(failedTokens)
	failedSelection["tokens"] = sortedTokens
	failedSelection["examples"] = rawFailureExamples
	selection["failed"] = failedSelection
	updated[selectionKey] = selection
	return updated, nil
}

// RecordFailedCandidates 返回带不透明失败隔离收据的游标副本。
// Python: cursor_selection.py:325 record_failed_candidates
func RecordFailedCandidates(cursor map[string]any, failures []map[string]any, failedAt string) (map[string]any, error) {
	normalizedFailedAt, err := normalizedTime(failedAt)
	if err != nil {
		return nil, err
	}
	var updated map[string]any
	if cursor != nil {
		updated = deepCopyMap(cursor)
	} else {
		updated = map[string]any{}
	}
	selection, err := selectionCopy(updated)
	if err != nil {
		return nil, err
	}
	failedSelection, _ := selection["failed"].(map[string]any)
	rawTokens, _ := failedSelection["tokens"].([]string)
	tokens := map[string]struct{}{}
	for _, token := range rawTokens {
		tokens[token] = struct{}{}
	}
	rawExamples, _ := failedSelection["examples"].([]any)
	examples := map[string]map[string]any{}
	var exampleOrder []string
	for _, rawExample := range rawExamples {
		typed, ok := rawExample.(map[string]any)
		if !ok {
			continue
		}
		token, _ := typed["token"].(string)
		if _, present := examples[token]; !present {
			exampleOrder = append(exampleOrder, token)
		}
		examples[token] = typed
	}
	latest := selection["latest_seen_time"]
	for _, rawFailure := range failures {
		candidate, copyErr := candidateCopy(rawFailure)
		if copyErr != nil {
			return nil, copyErr
		}
		itemRef, _ := rawFailure["item_ref"].(string)
		if strings.TrimSpace(itemRef) == "" || len(itemRef) > 256 {
			return nil, fmt.Errorf("failed candidate item_ref must be a bounded non-empty string")
		}
		var codeValue float64
		switch code := rawFailure["code"].(type) {
		case int:
			codeValue = float64(code)
		case int64:
			codeValue = float64(code)
		case float64:
			codeValue = code
		default:
			return nil, fmt.Errorf("failed candidate code must be an integer")
		}
		message, _ := rawFailure["message"].(string)
		if strings.TrimSpace(message) == "" || len(message) > 256 {
			return nil, fmt.Errorf("failed candidate message must be a bounded non-empty string")
		}
		resourcePrefix := failureResourcePrefix(candidate)
		filteredTokens := map[string]struct{}{}
		for token := range tokens {
			if !strings.HasPrefix(token, resourcePrefix) {
				filteredTokens[token] = struct{}{}
			}
		}
		tokens = filteredTokens
		filteredExamples := map[string]map[string]any{}
		var filteredOrder []string
		for _, token := range exampleOrder {
			if !strings.HasPrefix(token, resourcePrefix) {
				filteredExamples[token] = examples[token]
				filteredOrder = append(filteredOrder, token)
			}
		}
		examples = filteredExamples
		exampleOrder = filteredOrder
		token := failureToken(candidate)
		tokens[token] = struct{}{}
		example := map[string]any{
			"token":     token,
			"item_ref":  itemRef,
			"code":      int(codeValue),
			"message":   message,
			"failed_at": normalizedFailedAt,
		}
		examples[token] = example
		exampleOrder = append(exampleOrder, token)
		candidateTime, _ := candidate["candidate_time"].(string)
		if latest == nil {
			latest = candidateTime
		} else {
			latestValue, _ := timeSortValue(latest)
			if candidateValue, _ := timeSortValue(candidateTime); candidateValue > latestValue {
				latest = candidateTime
			}
		}
	}
	var sortedTokens []string
	for token := range tokens {
		sortedTokens = append(sortedTokens, token)
	}
	sort.Strings(sortedTokens)
	var sortedExamples []map[string]any
	for _, token := range exampleOrder {
		if example, present := examples[token]; present {
			sortedExamples = append(sortedExamples, example)
		}
	}
	sort.SliceStable(sortedExamples, func(i, j int) bool {
		ti, _ := timeSortValue(sortedExamples[i]["failed_at"])
		tj, _ := timeSortValue(sortedExamples[j]["failed_at"])
		if ti != tj {
			return ti > tj
		}
		tokenI, _ := sortedExamples[i]["token"].(string)
		tokenJ, _ := sortedExamples[j]["token"].(string)
		return tokenI < tokenJ
	})
	if len(sortedExamples) > failureExampleLimit {
		sortedExamples = sortedExamples[:failureExampleLimit]
	}
	failedSelection["tokens"] = sortedTokens
	failedSelection["examples"] = sortedExamples
	selection["failed"] = failedSelection
	selection["latest_seen_time"] = latest
	updated[selectionKey] = selection
	return updated, nil
}

// QuarantinedCandidateDiagnostics 返回隔离计数与有界无凭据公开示例。
// Python: cursor_selection.py:388 quarantined_candidate_diagnostics
func QuarantinedCandidateDiagnostics(cursor map[string]any) (int, []map[string]any) {
	selection, err := selectionCopy(cursor)
	if err != nil {
		return 0, nil
	}
	failedSelection, _ := selection["failed"].(map[string]any)
	tokens, _ := failedSelection["tokens"].([]string)
	rawExamples, _ := failedSelection["examples"].([]any)
	var publicExamples []map[string]any
	for _, example := range rawExamples {
		typed, ok := example.(map[string]any)
		if !ok {
			continue
		}
		public := map[string]any{}
		for _, fieldName := range failureFields {
			if fieldName == "token" {
				continue
			}
			public[fieldName] = deepCopyAny(typed[fieldName])
		}
		publicExamples = append(publicExamples, public)
	}
	return len(tokens), publicExamples
}

// CompactCursor 丢弃最旧收据时间组并推进永久截断。
// Python: cursor_selection.py:404 compact_cursor
func CompactCursor(cursor map[string]any, hardLimitBytes int, targetBytes int) (map[string]any, error) {
	if targetBytes <= 0 || hardLimitBytes < targetBytes {
		return nil, fmt.Errorf("cursor byte limits are invalid")
	}
	compacted := deepCopyMap(cursor)
	size, sizeErr := encodedSize(compacted)
	if sizeErr != nil {
		return nil, sizeErr
	}
	if size <= targetBytes {
		return compacted, nil
	}
	if _, present := compacted[selectionKey]; !present {
		return nil, fmt.Errorf("cursor cannot be compacted below the hard limit")
	}
	selection, err := selectionCopy(compacted)
	if err != nil {
		return nil, err
	}
	receipts, _ := selection["completed"].([]map[string]string)
	existingCutoff := selection["earliest_considered"]
	if existingCutoff != nil {
		cutoffValue, _ := timeSortValue(existingCutoff)
		var filtered []map[string]string
		for _, receipt := range receipts {
			receiptValue, _ := timeSortValueText(receipt["candidate_time"])
			if receiptValue >= cutoffValue {
				filtered = append(filtered, receipt)
			}
		}
		receipts = filtered
	}
	groups := map[string][]map[string]string{}
	var groupTimes []string
	for _, receipt := range receipts {
		timestamp := receipt["candidate_time"]
		if _, present := groups[timestamp]; !present {
			groupTimes = append(groupTimes, timestamp)
		}
		groups[timestamp] = append(groups[timestamp], receipt)
	}
	sort.Slice(groupTimes, func(i, j int) bool {
		ti, _ := timeSortValue(groupTimes[i])
		tj, _ := timeSortValue(groupTimes[j])
		return ti < tj
	})
	for len(groupTimes) > 1 {
		retainedTimes := groupTimes[1:]
		var retained []map[string]string
		for _, timestamp := range retainedTimes {
			retained = append(retained, groups[timestamp]...)
		}
		cutoff := retainedTimes[0]
		if existingCutoff != nil {
			cutoffText, _ := existingCutoff.(string)
			existingValue, _ := timeSortValue(cutoffText)
			cutoffValue, _ := timeSortValue(cutoff)
			if existingValue > cutoffValue {
				cutoff = cutoffText
			}
		}
		sortedRetained := append([]map[string]string{}, retained...)
		sort.Slice(sortedRetained, func(i, j int) bool {
			ti, _ := timeSortValueText(sortedRetained[i]["candidate_time"])
			tj, _ := timeSortValueText(sortedRetained[j]["candidate_time"])
			if ti != tj {
				return ti > tj
			}
			ki, kj := versionKey(map[string]any{
				"resource_lane": sortedRetained[i]["resource_lane"],
				"stable_id":     sortedRetained[i]["stable_id"],
				"revision_id":   sortedRetained[i]["revision_id"],
			}), versionKey(map[string]any{
				"resource_lane": sortedRetained[j]["resource_lane"],
				"stable_id":     sortedRetained[j]["stable_id"],
				"revision_id":   sortedRetained[j]["revision_id"],
			})
			if ki[0] != kj[0] {
				return ki[0] < kj[0]
			}
			if ki[1] != kj[1] {
				return ki[1] < kj[1]
			}
			return ki[2] < kj[2]
		})
		selection["completed"] = sortedRetained
		selection["earliest_considered"] = cutoff
		compacted[selectionKey] = selection
		groupTimes = retainedTimes
		newSize, newSizeErr := encodedSize(compacted)
		if newSizeErr != nil {
			return nil, newSizeErr
		}
		if newSize <= targetBytes {
			return compacted, nil
		}
	}
	var remaining []map[string]string
	for _, timestamp := range groupTimes {
		remaining = append(remaining, groups[timestamp]...)
	}
	sort.Slice(remaining, func(i, j int) bool {
		ti, _ := timeSortValueText(remaining[i]["candidate_time"])
		tj, _ := timeSortValueText(remaining[j]["candidate_time"])
		if ti != tj {
			return ti > tj
		}
		ki, kj := versionKey(map[string]any{
			"resource_lane": remaining[i]["resource_lane"],
			"stable_id":     remaining[i]["stable_id"],
			"revision_id":   remaining[i]["revision_id"],
		}), versionKey(map[string]any{
			"resource_lane": remaining[j]["resource_lane"],
			"stable_id":     remaining[j]["stable_id"],
			"revision_id":   remaining[j]["revision_id"],
		})
		if ki[0] != kj[0] {
			return ki[0] < kj[0]
		}
		if ki[1] != kj[1] {
			return ki[1] < kj[1]
		}
		return ki[2] < kj[2]
	})
	selection["completed"] = remaining
	if len(groupTimes) > 0 {
		cutoff := groupTimes[0]
		if existingCutoff != nil {
			cutoffText, _ := existingCutoff.(string)
			existingValue, _ := timeSortValue(cutoffText)
			cutoffValue, _ := timeSortValue(cutoff)
			if existingValue > cutoffValue {
				cutoff = cutoffText
			}
		}
		selection["earliest_considered"] = cutoff
	}
	compacted[selectionKey] = selection
	finalSize, finalSizeErr := encodedSize(compacted)
	if finalSizeErr != nil {
		return nil, finalSizeErr
	}
	if finalSize > hardLimitBytes {
		return nil, fmt.Errorf("cursor cannot be compacted below the hard limit")
	}
	return compacted, nil
}

// CandidateInTimeRange 对单个候选时间施加配置的 all/recent/fixed 时间档。
// Python: cursor_selection.py:173 candidate_in_time_range（ValueError → error 上抛）
func CandidateInTimeRange(candidateTime string, timeRange map[string]any, runStartedAt time.Time) (bool, error) {
	if runStartedAt.Location() == time.UTC && runStartedAt.IsZero() {
		return false, fmt.Errorf("run_started_at must include a timezone")
	}
	normalized, err := normalizedTime(candidateTime)
	if err != nil {
		return false, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, strings.Replace(normalized, "Z", "+00:00", 1))
	if err != nil {
		return false, fmt.Errorf("candidate_time must be RFC 3339")
	}
	runStart := runStartedAt.UTC()
	mode, _ := timeRange["mode"].(string)
	if mode == "all" && len(timeRange) == 1 {
		return true, nil
	}
	if mode == "recent" && len(timeRange) == 2 {
		recentDays, ok := timeRange["recent_days"].(int)
		if !ok || recentDays <= 0 {
			return false, fmt.Errorf("recent_days must be a positive integer")
		}
		return !runStart.AddDate(0, 0, -recentDays).After(parsed) && !parsed.After(runStart), nil
	}
	if mode == "fixed" && len(timeRange) == 3 {
		startAt, err := parseFixedTime(timeRange["start_at"])
		if err != nil {
			return false, err
		}
		endAt, err := parseFixedTime(timeRange["end_at"])
		if err != nil {
			return false, err
		}
		if !startAt.Before(endAt) {
			return false, fmt.Errorf("fixed time range start must be before end")
		}
		return !parsed.Before(startAt) && parsed.Before(endAt), nil
	}
	return false, fmt.Errorf("time_range must be all, recent, or fixed")
}

// parseFixedTime 解析 fixed 档的端点时间。
func parseFixedTime(value any) (time.Time, error) {
	text, ok := value.(string)
	if !ok {
		return time.Time{}, fmt.Errorf("fixed endpoints must be RFC 3339 strings")
	}
	normalized, err := normalizedTime(text)
	if err != nil {
		return time.Time{}, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, strings.Replace(normalized, "Z", "+00:00", 1))
	if err != nil {
		return time.Time{}, fmt.Errorf("fixed endpoints must be RFC 3339")
	}
	return parsed, nil
}

// SelectLatestCandidates 先选新变更，再选最新的未完成历史洞。
// Python: cursor_selection.py:201 select_latest_candidates
func SelectLatestCandidates(candidates []map[string]any, cursor map[string]any, limit int,
	retryQuarantined bool) ([]map[string]any, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("limit must be a positive integer")
	}
	selection, err := selectionCopy(cursor)
	if err != nil {
		return nil, err
	}
	completedReceipts, _ := selection["completed"].([]map[string]string)
	completedKeys := map[[3]string]bool{}
	knownRevisions := map[[2]string]map[string]bool{}
	for _, receipt := range completedReceipts {
		completedKeys[versionKey(map[string]any{
			"resource_lane": receipt["resource_lane"],
			"stable_id":     receipt["stable_id"],
			"revision_id":   receipt["revision_id"],
		})] = true
		resourceKey := resourceKey(map[string]any{
			"resource_lane": receipt["resource_lane"],
			"stable_id":     receipt["stable_id"],
		})
		if knownRevisions[resourceKey] == nil {
			knownRevisions[resourceKey] = map[string]bool{}
		}
		knownRevisions[resourceKey][receipt["revision_id"]] = true
	}
	failedSelection, _ := selection["failed"].(map[string]any)
	failedTokenList, _ := failedSelection["tokens"].([]string)
	failedTokens := map[string]bool{}
	failedResourcePrefixes := map[string]bool{}
	for _, token := range failedTokenList {
		failedTokens[token] = true
		failedResourcePrefixes[token[:16]] = true
	}
	latestSeen, _ := selection["latest_seen_time"].(string)
	earliest, _ := selection["earliest_considered"].(string)

	// 去重：同版本键取最新候选时间
	deduplicated := map[[3]string]map[string]any{}
	var dedupKeys []map[string]any
	for _, rawCandidate := range candidates {
		candidate, err := candidateCopy(rawCandidate)
		if err != nil {
			return nil, err
		}
		key := versionKey(candidate)
		current, present := deduplicated[key]
		if !present {
			deduplicated[key] = candidate
			dedupKeys = append(dedupKeys, candidate)
			continue
		}
		currentValue, _ := timeSortValue(current["candidate_time"])
		candidateValue, _ := timeSortValue(candidate["candidate_time"])
		if candidateValue > currentValue {
			deduplicated[key] = candidate
			for index, prior := range dedupKeys {
				if versionKey(prior) == key {
					dedupKeys[index] = candidate
					break
				}
			}
		}
	}

	type pendingEntry struct {
		priority  int
		candidate map[string]any
	}
	var pending []pendingEntry
	for _, candidate := range dedupKeys {
		key := versionKey(candidate)
		if completedKeys[key] {
			continue
		}
		token := failureToken(candidate)
		quarantined := failedTokens[token]
		if quarantined && !retryQuarantined {
			continue
		}
		revisions := knownRevisions[resourceKey(candidate)]
		changedRevision := len(revisions) > 0 && !revisions[fmt.Sprintf("%v", candidate["revision_id"])]
		changedFailedRevision := failedResourcePrefixes[failureResourcePrefix(candidate)] && !quarantined
		beforeEarliest := earliest != "" &&
			func() bool {
				candidateValue, _ := timeSortValue(candidate["candidate_time"])
				earliestValue, _ := timeSortValue(earliest)
				return candidateValue < earliestValue
			}()
		changedAfterFailure := changedRevision || changedFailedRevision
		if beforeEarliest && !changedAfterFailure {
			continue
		}
		newlyVisible := latestSeen == "" ||
			func() bool {
				candidateValue, _ := timeSortValue(candidate["candidate_time"])
				latestValue, _ := timeSortValue(latestSeen)
				return candidateValue > latestValue
			}()
		priority := 1
		if changedRevision || changedFailedRevision || newlyVisible || quarantined {
			priority = 0
		}
		pending = append(pending, pendingEntry{priority: priority, candidate: candidate})
	}

	candidateValue := func(entry pendingEntry) int {
		value, _ := timeSortValue(entry.candidate["candidate_time"])
		return value
	}
	sort.SliceStable(pending, func(i, j int) bool {
		if pending[i].priority != pending[j].priority {
			return pending[i].priority < pending[j].priority
		}
		vi, vj := candidateValue(pending[i]), candidateValue(pending[j])
		if vi != vj {
			return vi > vj
		}
		li, _ := pending[i].candidate["resource_lane"].(string)
		lj, _ := pending[j].candidate["resource_lane"].(string)
		if li != lj {
			return li < lj
		}
		si, _ := pending[i].candidate["stable_id"].(string)
		sj, _ := pending[j].candidate["stable_id"].(string)
		if si != sj {
			return si < sj
		}
		ri, _ := pending[i].candidate["revision_id"].(string)
		rj, _ := pending[j].candidate["revision_id"].(string)
		return ri < rj
	})
	if len(pending) > limit {
		pending = pending[:limit]
	}
	selected := make([]map[string]any, 0, len(pending))
	for _, entry := range pending {
		selected = append(selected, entry.candidate)
	}
	return selected, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// deepCopyAny 深拷贝（Python deepcopy 等价：手工递归，保留 int64 精度；
// JSON 往返会把纳秒级时间戳打成 float64 损毁 mtime 比对）。
func deepCopyAny(value any) any {
	switch typed := value.(type) {
	case []byte:
		copied := make([]byte, len(typed))
		copy(copied, typed)
		return copied
	case map[string]any:
		copied := make(map[string]any, len(typed))
		for key, item := range typed {
			copied[key] = deepCopyAny(item)
		}
		return copied
	case []any:
		copied := make([]any, len(typed))
		for index, item := range typed {
			copied[index] = deepCopyAny(item)
		}
		return copied
	case []map[string]any:
		copied := make([]any, len(typed))
		for index, item := range typed {
			copied[index] = deepCopyAny(item)
		}
		return copied
	case []map[string]string:
		copied := make([]any, len(typed))
		for index, item := range typed {
			converted := make(map[string]any, len(item))
			for key, text := range item {
				converted[key] = text
			}
			copied[index] = converted
		}
		return copied
	default:
		return typed
	}
}

// deepCopyMap map 深拷贝。
func deepCopyMap(value map[string]any) map[string]any {
	copied, _ := deepCopyAny(value).(map[string]any)
	if copied == nil {
		return map[string]any{}
	}
	return copied
}

// normalizedTime 候选时间归一（RFC 3339 → UTC Z）。
// Python: cursor_selection.py:20 _normalized_time
func normalizedTime(value any) (string, error) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("candidate_time must be a non-empty RFC 3339 string")
	}
	parsed, err := time.Parse(time.RFC3339Nano, strings.Replace(text, "Z", "+00:00", 1))
	if err != nil {
		return "", fmt.Errorf("candidate_time must be RFC 3339")
	}
	return parsed.UTC().Format("2006-01-02T15:04:05.000000Z"), nil
}

// candidateCopy 候选深拷贝 + 必填字段校验。
// Python: cursor_selection.py:32 _candidate_copy
func candidateCopy(value any) (map[string]any, error) {
	typed, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("candidate must be an object")
	}
	candidate := deepCopyMap(typed)
	for _, fieldName := range []string{"resource_lane", "stable_id", "revision_id", "locator"} {
		fieldValue, isString := candidate[fieldName].(string)
		if !isString || strings.TrimSpace(fieldValue) == "" {
			return nil, fmt.Errorf("candidate %s must be a non-empty string", fieldName)
		}
	}
	normalized, err := normalizedTime(candidate["candidate_time"])
	if err != nil {
		return nil, err
	}
	candidate["candidate_time"] = normalized
	return candidate, nil
}

// receiptFromCandidate 收据字段提取。
// Python: cursor_selection.py:44 _receipt
func receiptFromCandidate(candidate map[string]any) map[string]string {
	result := map[string]string{}
	for _, fieldName := range receiptFields {
		result[fieldName] = fmt.Sprintf("%v", candidate[fieldName])
	}
	return result
}

// versionKey (lane, stable_id, revision_id) 三元键。
// Python: cursor_selection.py:48 _version_key
func versionKey(candidate map[string]any) [3]string {
	return [3]string{
		fmt.Sprintf("%v", candidate["resource_lane"]),
		fmt.Sprintf("%v", candidate["stable_id"]),
		fmt.Sprintf("%v", candidate["revision_id"]),
	}
}

// resourceKey (lane, stable_id) 资源键。
// Python: cursor_selection.py:56 _resource_key
func resourceKey(candidate map[string]any) [2]string {
	return [2]string{
		fmt.Sprintf("%v", candidate["resource_lane"]),
		fmt.Sprintf("%v", candidate["stable_id"]),
	}
}

// digestTokenPart 摘要令牌片段（sha256 前 12 字节）。
// Python: cursor_selection.py:60 _digest_token_part
func digestTokenPart(values ...string) []byte {
	payload := strings.Join(values, "\x00")
	digest := sha256.Sum256([]byte(payload))
	return digest[:12]
}

// failureToken 失败令牌（urlsafe base64 无填充）。
// Python: cursor_selection.py:65 _failure_token
func failureToken(candidate map[string]any) string {
	key := versionKey(candidate)
	payload := append(digestTokenPart(key[0], key[1]), digestTokenPart(key[2])...)
	return base64.RawURLEncoding.EncodeToString(payload)
}

// failureResourcePrefix 失败资源前缀。
// Python: cursor_selection.py:71 _failure_resource_prefix
func failureResourcePrefix(candidate map[string]any) string {
	key := resourceKey(candidate)
	return base64.RawURLEncoding.EncodeToString(digestTokenPart(key[0], key[1]))
}

// tokensAsAnyList 令牌列表双形态兼容（[]string / []any）。
func tokensAsAnyList(value any) []any {
	if value == nil {
		return []any{}
	}
	switch typed := value.(type) {
	case []string:
		result := make([]any, 0, len(typed))
		for _, token := range typed {
			result = append(result, token)
		}
		return result
	case []any:
		if typed == nil {
			return []any{}
		}
		return typed
	default:
		return nil
	}
}

// examplesAsAnyList 示例列表双形态兼容（[]map[string]any / []any）。
func examplesAsAnyList(value any) []any {
	if value == nil {
		return []any{}
	}
	switch typed := value.(type) {
	case []map[string]any:
		_ = typed
		result := make([]any, 0, len(typed))
		for _, example := range typed {
			result = append(result, example)
		}
		return result
	case []any:
		if typed == nil {
			return []any{}
		}
		return typed
	default:
		return nil
	}
}

// failedSelectionCopy 失败选择副本（含形态校验）。
// Python: cursor_selection.py:76 _failed_selection_copy
func failedSelectionCopy(value any) (map[string]any, error) {
	if value == nil {
		return map[string]any{"version": 1, "tokens": []string{}, "examples": []any{}}, nil
	}
	typed, ok := value.(map[string]any)
	if !ok || len(typed) != 3 {
		return nil, fmt.Errorf("cursor failed selection has an invalid shape")
	}
	for _, required := range []string{"version", "tokens", "examples"} {
		if _, present := typed[required]; !present {
			return nil, fmt.Errorf("cursor failed selection has an invalid shape")
		}
	}
	versionOK := false
	switch versionValue := typed["version"].(type) {
	case int:
		versionOK = versionValue == 1
	case int64:
		versionOK = versionValue == 1
	case float64:
		versionOK = versionValue == 1
	}
	if !versionOK {
		return nil, fmt.Errorf("cursor failed selection has an unsupported version")
	}
	rawTokens := tokensAsAnyList(typed["tokens"])
	rawExamples := examplesAsAnyList(typed["examples"])
	if rawTokens == nil || rawExamples == nil {
		return nil, fmt.Errorf("cursor failed selection tokens and examples must be lists")
	}
	var tokens []string
	tokenSet := map[string]struct{}{}
	for _, rawToken := range rawTokens {
		token, isString := rawToken.(string)
		if !isString || !failureTokenPattern.MatchString(token) {
			return nil, fmt.Errorf("cursor contains an invalid failure token")
		}
		tokens = append(tokens, token)
		tokenSet[token] = struct{}{}
	}
	if len(tokens) != len(tokenSet) {
		return nil, fmt.Errorf("cursor contains duplicate failure tokens")
	}
	if len(rawExamples) > failureExampleLimit {
		return nil, fmt.Errorf("cursor contains too many failure examples")
	}
	var examples []any
	for _, rawExample := range rawExamples {
		exampleTyped, isMapping := rawExample.(map[string]any)
		if !isMapping || len(exampleTyped) != len(failureFields) {
			return nil, fmt.Errorf("cursor contains an invalid failure example")
		}
		for _, fieldName := range failureFields {
			if _, present := exampleTyped[fieldName]; !present {
				return nil, fmt.Errorf("cursor contains an invalid failure example")
			}
		}
		example := deepCopyMap(exampleTyped)
		token, tokenIsString := example["token"].(string)
		if !tokenIsString {
			return nil, fmt.Errorf("cursor failure example does not match a token")
		}
		if _, known := tokenSet[token]; !known {
			return nil, fmt.Errorf("cursor failure example does not match a token")
		}
		codeIsNumber := false
		switch code := example["code"].(type) {
		case int, int64, float64:
			codeIsNumber = true
			_ = code
		}
		if !codeIsNumber {
			return nil, fmt.Errorf("cursor failure code must be an integer")
		}
		for _, fieldName := range []string{"item_ref", "message"} {
			fieldValue, isString := example[fieldName].(string)
			if !isString || strings.TrimSpace(fieldValue) == "" || len(fieldValue) > 256 {
				return nil, fmt.Errorf("cursor failure %s must be a bounded non-empty string", fieldName)
			}
		}
		normalized, err := normalizedTime(example["failed_at"])
		if err != nil {
			return nil, err
		}
		example["failed_at"] = normalized
		examples = append(examples, example)
	}
	sort.Strings(tokens)
	return map[string]any{"version": 1, "tokens": tokens, "examples": examples}, nil
}

// selectionCopy 游标选择副本（含缺省构造）。
// Python: cursor_selection.py:117 _selection_copy
func selectionCopy(cursor map[string]any) (map[string]any, error) {
	var raw any
	if cursor != nil {
		raw = cursor[selectionKey]
	}
	if raw == nil {
		return map[string]any{
			"completed":           []map[string]string{},
			"latest_seen_time":    nil,
			"earliest_considered": nil,
			"failed":              map[string]any{"version": 1, "tokens": []string{}, "examples": []any{}},
		}, nil
	}
	typed, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("cursor _selection must be an object")
	}
	allowed := map[string]struct{}{"completed": {}, "latest_seen_time": {}, "earliest_considered": {}, "failed": {}}
	for key := range typed {
		if _, known := allowed[key]; !known {
			return nil, fmt.Errorf("cursor _selection contains unknown fields")
		}
	}
	var rawCompleted []any
	switch completedTyped := typed["completed"].(type) {
	case []any:
		rawCompleted = completedTyped
	case []map[string]any:
		rawCompleted = make([]any, 0, len(completedTyped))
		for _, item := range completedTyped {
			rawCompleted = append(rawCompleted, item)
		}
	case []map[string]string:
		rawCompleted = make([]any, 0, len(completedTyped))
		for _, item := range completedTyped {
			converted := make(map[string]any, len(item))
			for key, value := range item {
				converted[key] = value
			}
			rawCompleted = append(rawCompleted, converted)
		}
	default:
		if typed["completed"] != nil {
			return nil, fmt.Errorf("cursor completed receipts must be a list")
		}
		rawCompleted = []any{}
	}
	var completed []map[string]string
	for _, rawReceipt := range rawCompleted {
		receiptTyped, isMapping := rawReceipt.(map[string]any)
		if !isMapping || len(receiptTyped) != len(receiptFields) {
			return nil, fmt.Errorf("cursor contains an invalid completed receipt")
		}
		for _, fieldName := range receiptFields {
			if _, present := receiptTyped[fieldName]; !present {
				return nil, fmt.Errorf("cursor contains an invalid completed receipt")
			}
		}
		candidateValue := map[string]any{}
		for key, value := range receiptTyped {
			candidateValue[key] = value
		}
		candidateValue["locator"] = "cursor://receipt"
		candidate, copyErr := candidateCopy(candidateValue)
		if copyErr != nil {
			return nil, copyErr
		}
		completed = append(completed, receiptFromCandidate(candidate))
	}
	latest := typed["latest_seen_time"]
	earliest := typed["earliest_considered"]
	var latestNormalized any
	if latest != nil {
		normalized, err := normalizedTime(latest)
		if err != nil {
			return nil, err
		}
		latestNormalized = normalized
	}
	var earliestNormalized any
	if earliest != nil {
		normalized, err := normalizedTime(earliest)
		if err != nil {
			return nil, err
		}
		earliestNormalized = normalized
	}
	failed, failedErr := failedSelectionCopy(typed["failed"])
	if failedErr != nil {
		return nil, failedErr
	}
	return map[string]any{
		"completed":           completed,
		"latest_seen_time":    latestNormalized,
		"earliest_considered": earliestNormalized,
		"failed":              failed,
	}, nil
}

// timeSortValue 时间排序值（Python toordinal 微秒法）。
// Python: cursor_selection.py:149 _time_sort_value
// timeSortValue any 版时间排序值。
func timeSortValue(value any) (int, error) {
	return timeSortValueText(fmt.Sprintf("%v", value))
}

// timeSortValueText 字符串版时间排序值。
func timeSortValueText(value string) (int, error) {
	normalized, err := normalizedTime(value)
	if err != nil {
		return 0, err
	}
	parsed, parseErr := time.Parse("2006-01-02T15:04:05.000000Z07:00", strings.Replace(normalized, "Z", "+00:00", 1))
	if parseErr != nil {
		return 0, parseErr
	}
	return parsed.Year()*10000*86400000000 + int(parsed.YearDay())*86400000000 +
		parsed.Hour()*3600000000 + parsed.Minute()*60000000 +
		parsed.Second()*1000000 + parsed.Nanosecond()/1000, nil
}

// encodedSize 紧凑 JSON 字节数。
// Python: cursor_selection.py:166 _encoded_size
func encodedSize(value any) (int, error) {
	encoded, err := marshalCompactSorted(value)
	if err != nil {
		return 0, fmt.Errorf("cursor must be JSON serializable")
	}
	return len(encoded), nil
}
