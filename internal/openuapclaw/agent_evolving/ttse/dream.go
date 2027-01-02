package ttse

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	mathrand "math/rand"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DreamState Auto-dream 持久化计数与时间戳。
// Python: dream.py:69 DreamState
type DreamState struct {
	LastDreamAt        float64 `json:"last_dream_at"`
	LastPruned         int     `json:"last_pruned"`
	LastMergedClusters int     `json:"last_merged_clusters"`
	LastPurgedTips     int     `json:"last_purged_tips"`
	NonFollowupCount   int     `json:"non_followup_count"`
}

// DreamResult 单次 dream pass 摘要。
// Python: dream.py:111 DreamResult
type DreamResult struct {
	Skipped        bool
	SkipReason     string
	PrunedFacts    int
	PrunedTips     int
	MergedClusters int
	KeptClusters   int
	PurgedTips     int
	ElapsedSecs    float64
	AddedItems     [][2]string
}

// MergeVerdict 单簇合并裁决。
// Python: dream.py:126 MergeVerdict
type MergeVerdict struct {
	Verdict      string
	Canonical    string
	MergeIndices []int
	KeepIndices  []int
	Reason       string
	Thinking     string
}

// ClusterPartition Phase1 单类目分组结果。
// Python: dream.py:140 ClusterPartition
type ClusterPartition struct {
	Thinking string
	Reason   string
	Groups   [][]int
	Attaches []ClusterAttach
}

// ClusterAttach 新规则索引挂接既有簇。
// Python: dream.py ClusterPartition.attaches 元组
type ClusterAttach struct {
	ClusterID string
	Indices   []int
}

// CategoryMergeDecision Phase2 单组裁决。
// Python: dream.py:151 CategoryMergeDecision
type CategoryMergeDecision struct {
	GroupIndices []int
	Verdict      string
	Canonical    string
	MergeIndices []int
	KeepIndices  []int
	Reason       string
	GroupID      int
}

// CategoryMergeResult Phase2 类目裁决结果。
// Python: dream.py:165 CategoryMergeResult
type CategoryMergeResult struct {
	Thinking  string
	Reason    string
	Decisions []CategoryMergeDecision
}

// PersistedCluster LLM 路径持久化簇。
// Python: dream.py:172 PersistedCluster
type PersistedCluster struct {
	ID          string   `json:"id"`
	Track       string   `json:"track"`
	Category    string   `json:"category"`
	Description string   `json:"description"`
	MemberTexts []string `json:"member_texts"`
	LastVerdict string   `json:"last_verdict"`
	Dirty       bool     `json:"dirty"`
	UpdatedAt   string   `json:"updated_at"`
}

// PurgeVerdict TIP 清理裁决。
// Python: dream.py:1723 PurgeVerdict
type PurgeVerdict struct {
	Index   int
	Verdict string
	Reason  string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// secondsPerDay 一天的秒数
	secondsPerDay = 86400.0
	// clusterStoreVersion 簇缓存格式版本
	clusterStoreVersion = 1
	// thinkingLogMax thinking 日志截断上限
	thinkingLogMax = 300
)

// ──────────────────────────── 全局变量 ────────────────────────────

// dreamDecisionLineRe Phase2 DECISIONS 行正则。
var dreamDecisionLineRe = regexp.MustCompile(`(?i)group\s*=\s*(?P<group>\d+)\s*\|\s*ids\s*=\s*(?P<ids>[^|]*?)\s*\|\s*VERDICT\s*:\s*(?P<verdict>\w+)\s*\|\s*CANONICAL\s*:\s*(?P<canonical>.*?)\s*\|(?:\s*MERGE_INDICES\s*:\s*(?P<merge>[^|]*)\s*\|)?\s*KEEP_INDICES\s*:\s*(?P<keep>.*)\s*$`)

// dreamAttachLineRe Phase1 ATTACH 行正则。
var dreamAttachLineRe = regexp.MustCompile(`(?i)cluster\s*=\s*(?P<cid>\S+)\s*\|\s*ids\s*=\s*(?P<ids>.+)$`)

// dreamMergeHeaders THINKING/REASON 可识别的字段头。
var dreamMergeHeaders = []string{"THINKING", "REASON", "VERDICT", "CANONICAL", "MERGE_INDICES", "KEEP_INDICES", "GROUPS", "ATTACH", "DECISIONS"}

// dreamPurgeReasons 合法 purge 原因集合。
var dreamPurgeReasons = map[string]bool{
	"tip_malformed": true, "tip_fact_shaped": true,
	"tip_too_generic_condition": true, "tip_too_generic_action": true, "ok": true,
}

// dreamShuffle 规则采样洗牌函数（测试可注入确定性实现）。
var dreamShuffle = mathrand.Shuffle

// ──────────────────────────── 导出函数 ────────────────────────────

// NewDreamState 返回空 DreamState。
func NewDreamState() DreamState { return DreamState{} }

// LoadDreamState 读取 dream-state.json，缺失/损坏返回零值。
// Python: dream.py:250 load_dream_state
func LoadDreamState(path string) DreamState {
	if path == "" {
		return NewDreamState()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warn(logComponent).Str("path", path).Err(err).Msg("[TTSERail] dream-state load failed")
		}
		return NewDreamState()
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).Msg("[TTSERail] dream-state load failed")
		return NewDreamState()
	}
	return dreamStateFromDict(data)
}

func dreamStateFromDict(data map[string]any) DreamState {
	state := NewDreamState()
	if parsed, ok := parseTS(data["last_dream_at"]); ok {
		state.LastDreamAt = parsed
	}
	state.LastPruned = getInt(data, "last_pruned")
	state.LastMergedClusters = getInt(data, "last_merged_clusters")
	state.LastPurgedTips = getInt(data, "last_purged_tips")
	state.NonFollowupCount = getInt(data, "non_followup_count")
	return state
}

// SaveDreamState 原子写入 dream-state.json。
// Python: dream.py:261 save_dream_state
func SaveDreamState(path string, state DreamState) {
	if path == "" {
		return
	}
	rawLast := any(0)
	if state.LastDreamAt > 0 {
		rawLast = formatTS(state.LastDreamAt)
	}
	payload := map[string]any{
		"last_dream_at": rawLast, "last_pruned": state.LastPruned,
		"last_merged_clusters": state.LastMergedClusters,
		"last_purged_tips":     state.LastPurgedTips,
		"non_followup_count":   state.NonFollowupCount,
	}
	if err := writeJSONAtomic(path, payload); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).Msg("[TTSERail] dream-state save failed")
	}
}

// LoadDreamClusters 读取 dream-clusters.json。
// Python: dream.py:276 load_dream_clusters
func LoadDreamClusters(path string) []PersistedCluster {
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).Msg("[TTSERail] dream-clusters load failed")
		return nil
	}
	var out []PersistedCluster
	if items, ok := payload["clusters"].([]any); ok {
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				if c, ok := persistedClusterFromDict(m); ok && len(c.MemberTexts) > 0 {
					out = append(out, c)
				}
			}
		}
	}
	return out
}

func persistedClusterFromDict(data map[string]any) (PersistedCluster, bool) {
	cid := strings.TrimSpace(getString(data, "id"))
	track := strings.ToLower(strings.TrimSpace(getString(data, "track")))
	if cid == "" || (track != "fact" && track != "tip") {
		return PersistedCluster{}, false
	}
	var members []string
	if raw, ok := data["member_texts"].([]any); ok {
		for _, item := range raw {
			if t := strings.TrimSpace(fmt.Sprint(item)); t != "" {
				members = append(members, fmt.Sprint(item))
			}
		}
	} else if raw, ok := data["member_texts"].([]string); ok {
		members = append(members, raw...)
	}
	cat := getString(data, "category")
	if cat == "" {
		cat = "other"
	}
	return PersistedCluster{ID: cid, Track: track, Category: cat, Description: getString(data, "description"),
		MemberTexts: members, LastVerdict: getString(data, "last_verdict"), Dirty: truthy(data["dirty"]), UpdatedAt: getString(data, "updated_at")}, true
}

// SaveDreamClusters 原子写入簇缓存。
// Python: dream.py:295 save_dream_clusters
func SaveDreamClusters(path string, clusters []PersistedCluster) {
	if path == "" {
		return
	}
	items := make([]map[string]any, 0, len(clusters))
	for _, c := range clusters {
		if len(c.MemberTexts) == 0 {
			continue
		}
		dirty := false
		for _, m := range c.MemberTexts {
			if strings.TrimSpace(m) != "" {
				dirty = true
				break
			}
		}
		if !dirty {
			continue
		}
		items = append(items, map[string]any{"id": c.ID, "track": c.Track, "category": c.Category,
			"description": c.Description, "member_texts": append([]string(nil), c.MemberTexts...),
			"last_verdict": c.LastVerdict, "dirty": c.Dirty, "updated_at": c.UpdatedAt})
	}
	if err := writeJSONAtomic(path, map[string]any{"version": clusterStoreVersion, "clusters": items}); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).Msg("[TTSERail] dream-clusters save failed")
	}
}

// ReconcileDreamClusters 删除 bank 中已不存在的成员，丢弃空簇。
// Python: dream.py:314 reconcile_dream_clusters
func ReconcileDreamClusters(clusters []PersistedCluster, bankTexts map[string]struct{}) []PersistedCluster {
	var out []PersistedCluster
	for _, c := range clusters {
		members := make([]string, 0, len(c.MemberTexts))
		for _, t := range c.MemberTexts {
			if _, ok := bankTexts[t]; ok {
				members = append(members, t)
			}
		}
		if len(members) == 0 {
			continue
		}
		if len(members) != len(c.MemberTexts) {
			c2 := c
			c2.MemberTexts = members
			c2.Dirty = len(members) >= 2 || c.Dirty
			out = append(out, c2)
		} else {
			out = append(out, c)
		}
	}
	return out
}

// BumpDreamSessionCount 持久化累加非 follow-up 迭代计数。
// Python: dream.py:339 bump_dream_session_count
func BumpDreamSessionCount(path string, interval int) (int, bool) {
	if interval < 1 {
		interval = 1
	}
	state := LoadDreamState(path)
	if state.NonFollowupCount < 0 {
		state.NonFollowupCount = 0
	}
	state.NonFollowupCount++
	SaveDreamState(path, state)
	return state.NonFollowupCount, state.NonFollowupCount >= interval
}

// ShouldRunDream 检查 enabled 与 min_hours；min_rules 只约束 merge。
// Python: dream.py:357 should_run_dream
func ShouldRunDream(config *TTSEConfig, state DreamState, now float64) (bool, string) {
	if config == nil || !config.DreamEnabled {
		return false, "dream_enabled=False"
	}
	if now <= 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	if state.LastDreamAt > 0 {
		hours := (now - state.LastDreamAt) / 3600.0
		if hours < config.DreamMinHours {
			return false, fmt.Sprintf("min_hours not met (%.2f<%s)", hours, strconv.FormatFloat(config.DreamMinHours, 'f', -1, 64))
		}
	}
	return true, ""
}

// PruneStale 删除超过 TTL 未注入的规则。
// Python: dream.py:382 prune_stale
func PruneStale(store *TTSERecordStore, config *TTSEConfig, now float64) (int, int) {
	if config == nil || !config.DreamPruneEnabled {
		return 0, 0
	}
	if now <= 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	ttl := float64(config.DreamTTLDays) * secondsPerDay
	pruneTrack := func(rtype string, records []map[string]any) int {
		stale := make([]map[string]any, 0)
		for _, r := range records {
			ts := dreamDisplayTS(r)
			if now-ts > ttl {
				stale = append(stale, r)
			}
		}
		removed := 0
		for _, r := range stale {
			text := getString(r, "text")
			if text == "" {
				continue
			}
			logger.Info(logComponent).Str("rtype", rtype).Str("text", text).Msg("[TTSERail] dream prune before_delete")
			removed += store.DeleteRecord(text, rtype, false)
		}
		return removed
	}
	pf := pruneTrack("fact", store.FactsRecords())
	pt := pruneTrack("tip", store.TipsRecords())
	if pf+pt > 0 {
		logger.Info(logComponent).Int("ttl_days", config.DreamTTLDays).Int("pruned_facts", pf).Int("pruned_tips", pt).Msg("[TTSERail] dream prune done")
	} else {
		logger.Debug(logComponent).Int("ttl_days", config.DreamTTLDays).Msg("[TTSERail] dream prune idle")
	}
	return pf, pt
}

func dreamDisplayTS(record map[string]any) float64 {
	value, ok := record["last_injected_at"]
	if !ok || value == nil {
		value = record["created_at"]
	}
	if ts, ok := parseTS(value); ok {
		return ts
	}
	return 0
}

// ──────────────────────────── 解析器 ────────────────────────────

func isDreamMergeHeader(s string) bool {
	up := strings.ToUpper(strings.TrimSpace(s))
	for _, h := range dreamMergeHeaders {
		if up == h || strings.HasPrefix(up, h+":") || strings.HasPrefix(up, h+" ") {
			return true
		}
	}
	return false
}

func truncateThinking(text string) string {
	s := strings.TrimSpace(text)
	if len([]rune(s)) <= thinkingLogMax {
		return s
	}
	r := []rune(s)
	return string(r[:thinkingLogMax]) + "..."
}

func parseThinkingReason(text string) (string, string, []string) {
	var thinkingLines, reasonLines, remaining []string
	inThinking, inReason := false, false
	for _, line := range strings.Split(text, "\n") {
		s := strings.TrimSpace(line)
		up := strings.ToUpper(s)
		if strings.HasPrefix(up, "THINKING") {
			inThinking, inReason = true, false
			if idx := strings.Index(s, ":"); idx >= 0 {
				if inline := strings.TrimSpace(s[idx+1:]); inline != "" {
					thinkingLines = append(thinkingLines, inline)
				}
			}
			continue
		}
		if inThinking {
			if isDreamMergeHeader(s) && !strings.HasPrefix(up, "THINKING") {
				inThinking = false
			} else {
				thinkingLines = append(thinkingLines, strings.TrimRight(line, " \t\r"))
				continue
			}
		}
		if strings.HasPrefix(up, "REASON") {
			inReason, inThinking = true, false
			if idx := strings.Index(s, ":"); idx >= 0 {
				if inline := strings.TrimSpace(s[idx+1:]); inline != "" {
					reasonLines = append(reasonLines, inline)
				}
			}
			continue
		}
		if inReason {
			if isDreamMergeHeader(s) && !strings.HasPrefix(up, "REASON") {
				inReason = false
			} else {
				reasonLines = append(reasonLines, strings.TrimRight(line, " \t\r"))
				continue
			}
		}
		remaining = append(remaining, line)
	}
	return strings.TrimSpace(strings.Join(thinkingLines, "\n")), strings.TrimSpace(strings.Join(reasonLines, "\n")), remaining
}

func parseDreamIndexList(payload string, n int) []int {
	out := []int{}
	seen := map[int]bool{}
	for _, tok := range strings.Fields(strings.ReplaceAll(payload, ",", " ")) {
		if !isAllDigits(tok) {
			continue
		}
		idx, err := strconv.Atoi(tok)
		if err == nil && idx >= 0 && idx < n && !seen[idx] {
			seen[idx] = true
			out = append(out, idx)
		}
	}
	return out
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func dedupeDreamIndices(indices []int) []int {
	seen := map[int]bool{}
	out := []int{}
	for _, i := range indices {
		if !seen[i] {
			seen[i] = true
			out = append(out, i)
		}
	}
	return out
}

// ParseMergeVerdict 解析 THINKING/REASON/VERDICT/CANONICAL/MERGE_INDICES/KEEP_INDICES。
// Python: dream.py:493 parse_merge_verdict
func ParseMergeVerdict(text string, clusterSize int) *MergeVerdict {
	if text == "" {
		return nil
	}
	verdict, canonical, reason := "", "", ""
	var mergeIndices, keepIndices, thinkingLines []int
	_ = thinkingLines
	var think []string
	inThinking := false
	for _, line := range strings.Split(text, "\n") {
		s := strings.TrimSpace(line)
		up := strings.ToUpper(s)
		if strings.HasPrefix(up, "THINKING") {
			inThinking = true
			if idx := strings.Index(s, ":"); idx >= 0 {
				if inline := strings.TrimSpace(s[idx+1:]); inline != "" {
					think = append(think, inline)
				}
			}
			continue
		}
		if inThinking {
			if isDreamMergeHeader(s) && !strings.HasPrefix(up, "THINKING") {
				inThinking = false
			} else {
				think = append(think, strings.TrimRight(line, " \t\r"))
				continue
			}
		}
		if strings.HasPrefix(up, "VERDICT") {
			payload := s
			if idx := strings.Index(s, ":"); idx >= 0 {
				payload = strings.TrimSpace(s[idx+1:])
			}
			token := ""
			if fields := strings.Fields(payload); len(fields) > 0 {
				token = strings.ToUpper(fields[0])
			}
			if token == "MERGE" || token == "KEEP_DISTINCT" || token == "REWRITE" {
				verdict = token
			}
		} else if strings.HasPrefix(up, "CANONICAL") {
			if idx := strings.Index(s, ":"); idx >= 0 {
				canonical = strings.TrimSpace(s[idx+1:])
			}
		} else if strings.HasPrefix(up, "MERGE_INDICES") {
			payload := ""
			if idx := strings.Index(s, ":"); idx >= 0 {
				payload = strings.TrimSpace(s[idx+1:])
			}
			mergeIndices = append(mergeIndices, parseDreamIndexList(payload, clusterSize)...)
		} else if strings.HasPrefix(up, "KEEP_INDICES") {
			payload := ""
			if idx := strings.Index(s, ":"); idx >= 0 {
				payload = strings.TrimSpace(s[idx+1:])
			}
			keepIndices = append(keepIndices, parseDreamIndexList(payload, clusterSize)...)
		} else if strings.HasPrefix(up, "REASON") {
			if idx := strings.Index(s, ":"); idx >= 0 {
				reason = strings.TrimSpace(s[idx+1:])
			} else {
				reason = s
			}
		}
	}
	thinking := strings.TrimSpace(strings.Join(think, "\n"))
	if verdict == "" || thinking == "" || reason == "" {
		return nil
	}
	return &MergeVerdict{Verdict: verdict, Canonical: canonical, MergeIndices: mergeIndices, KeepIndices: keepIndices, Reason: reason, Thinking: thinking}
}

// NormalizeMergeSubset 解析子集合并与 KEEP_DISTINCT 保护。
// Python: dream.py:571 normalize_merge_subset
func NormalizeMergeSubset(clusterSize int, verdict string, mergeIndices, keepIndices []int) ([]int, []int) {
	all := make([]int, clusterSize)
	for i := range all {
		all[i] = i
	}
	if verdict == "KEEP_DISTINCT" {
		return []int{}, all
	}
	filter := func(in []int) []int {
		out := []int{}
		for _, i := range in {
			if i >= 0 && i < clusterSize {
				out = append(out, i)
			}
		}
		return dedupeDreamIndices(out)
	}
	merge := filter(mergeIndices)
	keep := filter(keepIndices)
	if len(merge) == 0 {
		return all, []int{}
	}
	mergeSet := map[int]bool{}
	for _, i := range merge {
		mergeSet[i] = true
	}
	filteredKeep := []int{}
	for _, i := range keep {
		if !mergeSet[i] {
			filteredKeep = append(filteredKeep, i)
		}
	}
	keep = filteredKeep
	if len(keepIndices) == 0 {
		keep = []int{}
		for _, i := range all {
			if !mergeSet[i] {
				keep = append(keep, i)
			}
		}
	} else {
		listed := map[int]bool{}
		for i := range mergeSet {
			listed[i] = true
		}
		for _, i := range keep {
			listed[i] = true
		}
		for _, i := range all {
			if !listed[i] {
				keep = append(keep, i)
			}
		}
		keep = dedupeDreamIndices(keep)
	}
	if len(merge) < 2 {
		return []int{}, all
	}
	return merge, keep
}

// ParseClusterGroups 解析 Phase1 分组与挂接。
// Python: dream.py:612 parse_cluster_groups
func ParseClusterGroups(text string, n, minSize int, knownIDs map[string]struct{}) *ClusterPartition {
	if text == "" {
		return nil
	}
	thinking, reason, lines := parseThinkingReason(text)
	if thinking == "" || reason == "" {
		return nil
	}
	section := ""
	var groupLines, attachLines []string
	for _, line := range lines {
		s := strings.TrimSpace(line)
		up := strings.ToUpper(s)
		if strings.HasPrefix(up, "GROUPS") {
			section = "groups"
			if idx := strings.Index(s, ":"); idx >= 0 {
				if v := strings.TrimSpace(s[idx+1:]); v != "" {
					groupLines = append(groupLines, v)
				}
			}
			continue
		}
		if strings.HasPrefix(up, "ATTACH") {
			section = "attach"
			if idx := strings.Index(s, ":"); idx >= 0 {
				if v := strings.TrimSpace(s[idx+1:]); v != "" {
					attachLines = append(attachLines, v)
				}
			}
			continue
		}
		if section == "groups" {
			if isDreamMergeHeader(s) && !strings.HasPrefix(up, "GROUPS") {
				section = ""
			} else {
				groupLines = append(groupLines, s)
			}
		} else if section == "attach" {
			if isDreamMergeHeader(s) && !strings.HasPrefix(up, "ATTACH") {
				section = ""
			} else {
				attachLines = append(attachLines, s)
			}
		}
	}
	used := map[int]bool{}
	groups := [][]int{}
	if strings.ToUpper(strings.TrimSpace(strings.Join(groupLines, "\n"))) != "NONE" {
		for _, raw := range groupLines {
			s := strings.TrimSpace(raw)
			if s == "" || strings.ToUpper(s) == "NONE" {
				continue
			}
			if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "*") {
				s = strings.TrimSpace(s[1:])
			}
			idxs := parseDreamIndexList(s, n)
			if len(idxs) == 0 {
				continue
			}
			overlap := false
			for _, i := range idxs {
				if used[i] {
					overlap = true
					break
				}
			}
			if overlap {
				logger.Info(logComponent).Any("idxs", idxs).Msg("[TTSERail] dream llm_cluster drop overlapping group")
				continue
			}
			for _, i := range idxs {
				used[i] = true
			}
			if len(idxs) >= minSize {
				groups = append(groups, idxs)
			}
		}
	}
	attaches := []ClusterAttach{}
	if strings.ToUpper(strings.TrimSpace(strings.Join(attachLines, "\n"))) != "NONE" {
		for _, raw := range attachLines {
			s := strings.TrimSpace(raw)
			if s == "" || strings.ToUpper(s) == "NONE" {
				continue
			}
			if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "*") {
				s = strings.TrimSpace(s[1:])
			}
			m := dreamAttachLineRe.FindStringSubmatch(s)
			if m == nil {
				continue
			}
			cid := strings.TrimSpace(m[1])
			if len(knownIDs) > 0 {
				if _, ok := knownIDs[cid]; !ok {
					logger.Info(logComponent).Str("id", cid).Msg("[TTSERail] dream llm_cluster ignore unknown attach")
					continue
				}
			}
			idxs := []int{}
			for _, i := range parseDreamIndexList(m[2], n) {
				if !used[i] {
					idxs = append(idxs, i)
				}
			}
			if len(idxs) == 0 {
				continue
			}
			for _, i := range idxs {
				used[i] = true
			}
			attaches = append(attaches, ClusterAttach{ClusterID: cid, Indices: idxs})
		}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if len(groups[i]) != len(groups[j]) {
			return len(groups[i]) > len(groups[j])
		}
		mi, mj := 0, 0
		if len(groups[i]) > 0 {
			mi = groups[i][0]
		}
		if len(groups[j]) > 0 {
			mj = groups[j][0]
		}
		return mi < mj
	})
	return &ClusterPartition{Thinking: thinking, Reason: reason, Groups: groups, Attaches: attaches}
}

// ParseCategoryMergeDecisions 解析 Phase2 类目合并决策。
// Python: dream.py:718 parse_category_merge_decisions
func ParseCategoryMergeDecisions(text string, clusters [][]int, n int) *CategoryMergeResult {
	if text == "" {
		return nil
	}
	thinking, reason, lines := parseThinkingReason(text)
	if thinking == "" || reason == "" {
		return nil
	}
	inDecisions := false
	var decisionLines []string
	for _, line := range lines {
		s := strings.TrimSpace(line)
		up := strings.ToUpper(s)
		if strings.HasPrefix(up, "DECISIONS") {
			inDecisions = true
			if idx := strings.Index(s, ":"); idx >= 0 {
				if v := strings.TrimSpace(s[idx+1:]); v != "" {
					decisionLines = append(decisionLines, v)
				}
			}
			continue
		}
		if inDecisions {
			if isDreamMergeHeader(s) && !strings.HasPrefix(up, "DECISIONS") {
				break
			}
			if s != "" {
				decisionLines = append(decisionLines, s)
			}
		}
	}
	sets := make([]map[int]bool, len(clusters))
	for i, c := range clusters {
		m := map[int]bool{}
		for _, x := range c {
			m[x] = true
		}
		sets[i] = m
	}
	equalSet := func(m map[int]bool, c []int) bool {
		if len(m) != len(c) {
			return false
		}
		for _, x := range c {
			if !m[x] {
				return false
			}
		}
		return true
	}
	var decisions []CategoryMergeDecision
	seen := map[int]bool{}
	for _, raw := range decisionLines {
		s := strings.TrimSpace(raw)
		if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "*") {
			s = strings.TrimSpace(s[1:])
		}
		m := dreamDecisionLineRe.FindStringSubmatch(s)
		if m == nil || len(m) < 7 {
			continue
		}
		gid, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		ids := parseDreamIndexList(m[2], n)
		verdict := strings.ToUpper(strings.TrimSpace(m[3]))
		canonical := strings.TrimSpace(m[4])
		mergeRaw := m[5]
		keepRaw := m[6]
		merge := parseDreamIndexList(mergeRaw, n)
		keep := parseDreamIndexList(keepRaw, n)
		if verdict != "MERGE" && verdict != "KEEP_DISTINCT" && verdict != "REWRITE" {
			continue
		}
		idSet := map[int]bool{}
		for _, i := range ids {
			idSet[i] = true
		}
		resolved := gid
		if gid < 0 || gid >= len(clusters) || !equalSet(idSet, clusters[gid]) {
			resolved = -1
			for gi, c := range clusters {
				if equalSet(idSet, c) {
					resolved = gi
					break
				}
			}
			if resolved < 0 {
				logger.Info(logComponent).Any("ids", ids).Msg("[TTSERail] dream category_merge drop unmatched decision")
				continue
			}
		}
		if seen[resolved] {
			continue
		}
		fk := []int{}
		for _, i := range keep {
			if idSet[i] {
				fk = append(fk, i)
			}
		}
		keep = fk
		fm := []int{}
		for _, i := range merge {
			if idSet[i] {
				fm = append(fm, i)
			}
		}
		merge = fm
		if verdict == "KEEP_DISTINCT" && len(keep) == 0 {
			keep = append([]int(nil), clusters[resolved]...)
		}
		seen[resolved] = true
		decisions = append(decisions, CategoryMergeDecision{GroupIndices: append([]int(nil), clusters[resolved]...), Verdict: verdict, Canonical: canonical, MergeIndices: merge, KeepIndices: keep, Reason: reason, GroupID: resolved})
	}
	if len(clusters) > 0 && len(decisions) == 0 {
		return nil
	}
	for gi, c := range clusters {
		if seen[gi] {
			continue
		}
		r := reason
		if r == "" {
			r = "missing_decision"
		}
		decisions = append(decisions, CategoryMergeDecision{GroupIndices: append([]int(nil), c...), Verdict: "KEEP_DISTINCT", KeepIndices: append([]int(nil), c...), Reason: r, GroupID: gi})
	}
	sort.SliceStable(decisions, func(i, j int) bool { return decisions[i].GroupID < decisions[j].GroupID })
	return &CategoryMergeResult{Thinking: thinking, Reason: reason, Decisions: decisions}
}

// ParsePurgeVerdicts 解析 INDEX/VERDICT/REASON 行。
// Python: dream.py:1729 parse_purge_verdicts
func ParsePurgeVerdicts(text string, batchSize int) []PurgeVerdict {
	out := []PurgeVerdict{}
	for _, line := range strings.Split(text, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		up := strings.ToUpper(s)
		if !strings.Contains(up, "INDEX") || !strings.Contains(up, "VERDICT") {
			continue
		}
		parts := strings.Split(strings.ReplaceAll(s, "|", " | "), "|")
		idxVal := -1
		verdict := ""
		reason := ""
		for _, part := range parts {
			part = strings.TrimSpace(part)
			pu := strings.ToUpper(part)
			field := func() string {
				if i := strings.Index(part, ":"); i >= 0 {
					return strings.TrimSpace(part[i+1:])
				}
				return ""
			}
			if strings.HasPrefix(pu, "INDEX") {
				payload := field()
				if fields := strings.Fields(payload); len(fields) > 0 && isAllDigits(fields[0]) {
					idxVal, _ = strconv.Atoi(fields[0])
				}
			} else if strings.HasPrefix(pu, "VERDICT") {
				payload := field()
				if fields := strings.Fields(payload); len(fields) > 0 {
					tok := strings.ToUpper(fields[0])
					if tok == "KEEP" || tok == "PURGE" {
						verdict = tok
					}
				}
			} else if strings.HasPrefix(pu, "REASON") {
				reason = field()
			}
		}
		if idxVal < 0 || idxVal >= batchSize || verdict == "" {
			continue
		}
		if !dreamPurgeReasons[strings.ToLower(reason)] && verdict == "KEEP" {
			if reason == "" {
				reason = "ok"
			}
		}
		if reason == "" {
			reason = "ok"
		}
		out = append(out, PurgeVerdict{Index: idxVal, Verdict: verdict, Reason: reason})
	}
	return out
}

// ──────────────────────────── Dream 合并与清理 ────────────────────────────

func bestCountText(cluster []map[string]any) string {
	if len(cluster) == 0 {
		return ""
	}
	best := cluster[0]
	for _, r := range cluster[1:] {
		if getInt(r, "count") > getInt(best, "count") {
			best = r
		}
	}
	return getString(best, "text")
}

func formatClusterMembers(cluster []map[string]any) string {
	parts := make([]string, 0, len(cluster))
	for i, r := range cluster {
		parts = append(parts, fmt.Sprintf("[%d] count=%d text=%s", i, getInt(r, "count"), getString(r, "text")))
	}
	return strings.Join(parts, " || ")
}

func formatRulesBlock(records []map[string]any) string {
	lines := make([]string, 0, len(records))
	for i, r := range records {
		lines = append(lines, fmt.Sprintf("%d. count=%d | %s", i, getInt(r, "count"), getString(r, "text")))
	}
	return strings.Join(lines, "\n")
}

func sampleRules(records []map[string]any, maxRules int) ([]map[string]any, []int) {
	if maxRules < 0 {
		maxRules = 0
	}
	if maxRules == 0 || len(records) <= maxRules {
		if maxRules == 0 && len(records) > 0 {
			return []map[string]any{}, allRuleIndices(len(records))
		}
		return append([]map[string]any(nil), records...), []int{}
	}
	indexed := make([]int, len(records))
	for i := range indexed {
		indexed[i] = i
	}
	dreamShuffle(len(indexed), func(i, j int) { indexed[i], indexed[j] = indexed[j], indexed[i] })
	keptIdx := map[int]bool{}
	for _, i := range indexed[:maxRules] {
		keptIdx[i] = true
	}
	kept := make([]map[string]any, 0, maxRules)
	omitted := []int{}
	for i, r := range records {
		if keptIdx[i] {
			kept = append(kept, r)
		} else {
			omitted = append(omitted, i)
		}
	}
	return kept, omitted
}

func allRuleIndices(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func capClusterByCount(records []map[string]any, maxRules int) ([]map[string]any, []int) {
	if maxRules < 0 {
		maxRules = 0
	}
	if maxRules == 0 || len(records) <= maxRules {
		if maxRules == 0 && len(records) > 0 {
			return []map[string]any{}, allRuleIndices(len(records))
		}
		return append([]map[string]any(nil), records...), []int{}
	}
	idx := allRuleIndices(len(records))
	sort.SliceStable(idx, func(i, j int) bool { return getInt(records[idx[i]], "count") > getInt(records[idx[j]], "count") })
	chosen := map[int]bool{}
	for _, i := range idx[:maxRules] {
		chosen[i] = true
	}
	kept := []map[string]any{}
	omitted := []int{}
	for i, r := range records {
		if chosen[i] {
			kept = append(kept, r)
		} else {
			omitted = append(omitted, i)
		}
	}
	return kept, omitted
}

func tipCanonicalValid(canonical string, capabilityNames map[string]struct{}) bool {
	_, capName, _, ok := ParseTip(canonical)
	if !ok {
		return false
	}
	if len(capabilityNames) > 0 {
		_, found := capabilityNames[capName]
		return found
	}
	return true
}

// applyMergeVerdict 应用 MERGE/REWRITE/KEEP 裁决。
// Python: dream.py:929 _apply_merge_verdict
func applyMergeVerdict(store *TTSERecordStore, track string, cluster []map[string]any, verdict *MergeVerdict, capabilityNames map[string]struct{}) (string, *[2]string) {
	if verdict == nil {
		return "keep", nil
	}
	if verdict.Verdict == "KEEP_DISTINCT" {
		return "keep", nil
	}
	mergeIdx, keepIdx := NormalizeMergeSubset(len(cluster), verdict.Verdict, verdict.MergeIndices, verdict.KeepIndices)
	if len(mergeIdx) == 0 {
		logger.Info(logComponent).Str("track", track).Int("size", len(cluster)).Any("merge", verdict.MergeIndices).Any("keep", verdict.KeepIndices).Msg("[TTSERail] dream keep_subset_too_small")
		return "keep", nil
	}
	mergeRecords := make([]map[string]any, 0, len(mergeIdx))
	keepRecords := make([]map[string]any, 0, len(keepIdx))
	for _, i := range mergeIdx {
		mergeRecords = append(mergeRecords, cluster[i])
	}
	for _, i := range keepIdx {
		keepRecords = append(keepRecords, cluster[i])
	}
	canonical := strings.TrimSpace(verdict.Canonical)
	if canonical == "" {
		canonical = bestCountText(mergeRecords)
	}
	if trackName(track) == "tip" && !tipCanonicalValid(canonical, capabilityNames) {
		logger.Info(logComponent).Str("track", track).Str("canonical", canonical).Msg("[TTSERail] dream keep_invalid_tip")
		return "keep_invalid_tip", nil
	}
	totalCount := 0
	for _, r := range mergeRecords {
		totalCount += getInt(r, "count")
	}
	category := store.RecordCategory(cluster[0])
	reason := "dream_merge"
	if verdict.Verdict == "REWRITE" {
		reason = "dream_rewrite"
	}
	lowerVerdict := strings.ToLower(verdict.Verdict)
	keepMembers := "(none)"
	if len(keepRecords) > 0 {
		keepMembers = formatClusterMembers(keepRecords)
	}
	logger.Info(logComponent).Str("track", track).Str("category", category).
		Str("merge_members", formatClusterMembers(mergeRecords)).Str("keep_members", keepMembers).
		Str("canonical", canonical).Str("llm_reason", verdict.Reason).
		Str("thinking", truncateThinking(verdict.Thinking)).Msg("[TTSERail] dream before_" + lowerVerdict)
	if verdict.Thinking != "" {
		logger.Debug(logComponent).Str("thinking", verdict.Thinking).Msg("[TTSERail] dream before_" + lowerVerdict + " full_thinking")
	}
	selected := make(map[uintptr]struct{}, len(mergeRecords))
	mergeTexts := map[string]bool{}
	for _, r := range mergeRecords {
		selected[recordIdentity(r)] = struct{}{}
		mergeTexts[normText(getString(r, "text"))] = true
	}
	active := store.FactsRecords()
	if trackName(track) == "tip" {
		active = store.TipsRecords()
	}
	preserveSame := false
	for _, r := range active {
		if _, ok := selected[recordIdentity(r)]; ok {
			continue
		}
		if mergeTexts[normText(getString(r, "text"))] {
			preserveSame = true
			break
		}
	}
	if preserveSame {
		// 文本级删除会误删未选中的同文本记录；按对象身份过滤后对齐索引。
		store.RemoveRecordsByRef(mergeRecords, track)
		if idx := store.indexRef(); idx != nil {
			idx.Align(store.FactsRecords(), store.TipsRecords(), store.RecordCategory)
		}
	} else {
		for _, r := range mergeRecords {
			text := getString(r, "text")
			logger.Info(logComponent).Str("track", track).Str("action", reason).Str("text", text).Msg("[TTSERail] dream before_delete")
			store.DeleteRecord(text, track, false)
		}
	}
	mergedCount := totalCount
	if mergedCount < 1 {
		mergedCount = 1
	}
	var catPtr *string
	if category != "" {
		cc := category
		catPtr = &cc
	}
	store.AddRecordDirect(track, canonical, mergedCount, catPtr, false)
	logger.Info(logComponent).Str("track", track).Str("category", category).
		Str("merge_members", formatClusterMembers(mergeRecords)).Str("keep_members", keepMembers).
		Str("canonical", canonical).Int("count", mergedCount).Str("llm_reason", verdict.Reason).
		Str("thinking", truncateThinking(verdict.Thinking)).Msg("[TTSERail] dream after_" + lowerVerdict)
	added := [2]string{canonical, track}
	return lowerVerdict, &added
}

func countNormText(records []map[string]any, key string) int {
	n := 0
	for _, r := range records {
		if normText(getString(r, "text")) == key {
			n++
		}
	}
	return n
}

func llmDream(ctx context.Context, model *llm.Model, modelName, prompt string, policy llm_resilience.LLMInvokePolicy, temperature float64) (string, error) {
	return llm_resilience.InvokeTextWithRetry(ctx, model, modelName, prompt, policy, llm_resilience.WithTemperature(temperature))
}

func llmMergeCluster(ctx context.Context, model *llm.Model, modelName string, policy llm_resilience.LLMInvokePolicy, track string, cluster []map[string]any, sims [][3]any, capabilities string) *MergeVerdict {
	simLines := []string{}
	for _, s := range sims {
		i, _ := s[0].(int)
		j, _ := s[1].(int)
		v, _ := s[2].(float64)
		simLines = append(simLines, fmt.Sprintf("%d,%d,%.3f", i, j, v))
	}
	simTable := strings.Join(simLines, "\n")
	if simTable == "" {
		simTable = "(none)"
	}
	prompt := DreamMergeSystem + "\n\n" + DreamMergePrompt(track, formatRulesBlock(cluster), simTable, capabilities)
	out, err := llmDream(ctx, model, modelName, prompt, policy, 0.2)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] dream merge LLM failed")
		return nil
	}
	return ParseMergeVerdict(out, len(cluster))
}

func llmClusterCategory(ctx context.Context, model *llm.Model, modelName string, policy llm_resilience.LLMInvokePolicy, track, cid string, group []map[string]any, cfg *TTSEConfig, existing []PersistedCluster) *ClusterPartition {
	existingBlock := []string{}
	for _, c := range existing {
		desc := c.Description
		if desc == "" {
			desc = "(none)"
		}
		existingBlock = append(existingBlock, fmt.Sprintf("- id=%s | description=%s", c.ID, desc))
	}
	body := DreamClusterPrompt(track, cid, formatRulesBlock(group), cfg.DreamClusterMinSize, strings.Join(existingBlock, "\n"))
	out, err := llmDream(ctx, model, modelName, DreamClusterSystem+"\n\n"+body, policy, 0.2)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] dream llm_cluster failed")
		return nil
	}
	known := map[string]struct{}{}
	for _, c := range existing {
		known[c.ID] = struct{}{}
	}
	return ParseClusterGroups(out, len(group), cfg.DreamClusterMinSize, known)
}

func llmCategoryMerge(ctx context.Context, model *llm.Model, modelName string, policy llm_resilience.LLMInvokePolicy, track, cid string, group []map[string]any, clusterGroups [][]int, capabilities string, invalidHint bool) *CategoryMergeResult {
	clustersBlock := []string{}
	for i, g := range clusterGroups {
		parts := make([]string, len(g))
		for j, x := range g {
			parts[j] = strconv.Itoa(x)
		}
		clustersBlock = append(clustersBlock, fmt.Sprintf("%d: %s", i, strings.Join(parts, ",")))
	}
	body := DreamCategoryMergePrompt(track, cid, formatRulesBlock(group), strings.Join(clustersBlock, "\n"), capabilities, invalidHint)
	out, err := llmDream(ctx, model, modelName, DreamCategoryMergeSystem+"\n\n"+body, policy, 0.2)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] dream category_merge LLM failed")
		return nil
	}
	return ParseCategoryMergeDecisions(out, clusterGroups, len(group))
}

func dreamMergeEmbedding(ctx context.Context, store *TTSERecordStore, track string, model *llm.Model, modelName string, policy llm_resilience.LLMInvokePolicy, cfg *TTSEConfig, capabilities string) (int, int, [][2]string) {
	records := store.FactsRecords()
	if trackName(track) == "tip" {
		records = store.TipsRecords()
	}
	if len(records) < cfg.DreamClusterMinSize {
		return 0, 0, nil
	}
	byCategory := map[string][]map[string]any{}
	for _, r := range records {
		c := store.RecordCategory(r)
		byCategory[c] = append(byCategory[c], r)
	}
	var clusters [][]map[string]any
	for cid, group := range byCategory {
		if len(group) < cfg.DreamClusterMinSize {
			continue
		}
		cc := store.CosineClusters(ctx, group, cfg.DreamSoftLo, cfg.DreamClusterMinSize)
		logger.Info(logComponent).Str("track", track).Str("category", cid).Int("rules", len(group)).Int("clusters", len(cc)).Float64("threshold", cfg.DreamSoftLo).Msg("[TTSERail] dream merge category bucket")
		clusters = append(clusters, cc...)
	}
	sort.SliceStable(clusters, func(i, j int) bool { return len(clusters[i]) > len(clusters[j]) })
	if len(clusters) == 0 {
		return 0, 0, nil
	}
	merged, kept := 0, 0
	var added [][2]string
	budget := cfg.DreamMaxLLMMerges
	if budget < 0 {
		budget = 0
	}
	maxRules := cfg.DreamMergeMaxRules
	if maxRules < 1 {
		maxRules = 1
	}
	for _, cluster := range clusters {
		if budget <= 0 {
			break
		}
		work, omitted := capClusterByCount(cluster, maxRules)
		if len(omitted) > 0 {
			logger.Info(logComponent).Str("track", track).Int("kept", len(work)).Int("omitted", len(omitted)).Msg("[TTSERail] dream merge truncate")
		}
		if len(work) < cfg.DreamClusterMinSize {
			continue
		}
		budget--
		sims := store.PairwiseSimilarities(ctx, work)
		verdict := llmMergeCluster(ctx, model, modelName, policy, track, work, sims, capabilities)
		if verdict == nil {
			continue
		}
		action, item := applyMergeVerdict(store, track, work, verdict, nil)
		if item != nil {
			added = append(added, *item)
		}
		if action == "merge" || action == "rewrite" {
			merged++
		} else {
			kept++
		}
	}
	return merged, kept, added
}

// DreamMerge 合并指定轨（有 embedding 软聚类，无 embedding LLM Phase1/Phase2）。
// Python: dream.py:1662 dream_merge
func DreamMerge(ctx context.Context, store *TTSERecordStore, track string, model *llm.Model, modelName string, policy llm_resilience.LLMInvokePolicy, cfg *TTSEConfig, capabilities string, capabilityNames map[string]struct{}, clusterStore []PersistedCluster) (int, int, [][2]string, []PersistedCluster) {
	if store.HasEmbeddingProvider() {
		m, k, items := dreamMergeEmbedding(ctx, store, track, model, modelName, policy, cfg, capabilities)
		return m, k, items, clusterStore
	}
	if !cfg.DreamLLMClusterEnabled {
		logger.Info(logComponent).Msg("[TTSERail] dream merge skipped: no embedding and dream_llm_cluster_enabled=False")
		return 0, 0, nil, clusterStore
	}
	return dreamMergeLLM(ctx, store, track, model, modelName, policy, cfg, capabilities, capabilityNames, clusterStore)
}

func dreamMergeLLM(ctx context.Context, store *TTSERecordStore, track string, model *llm.Model, modelName string, policy llm_resilience.LLMInvokePolicy, cfg *TTSEConfig, capabilities string, capabilityNames map[string]struct{}, clusterStore []PersistedCluster) (int, int, [][2]string, []PersistedCluster) {
	records := store.FactsRecords()
	if trackName(track) == "tip" {
		records = store.TipsRecords()
	}
	if len(records) < cfg.DreamClusterMinSize {
		return 0, 0, nil, clusterStore
	}
	trackStr := trackName(track)
	path := cfg.ResolvedDreamClustersPath()
	var raw []PersistedCluster
	if clusterStore == nil {
		bankTexts := map[string]struct{}{}
		for _, r := range append(store.FactsRecords(), store.TipsRecords()...) {
			if t := getString(r, "text"); t != "" {
				bankTexts[t] = struct{}{}
			}
		}
		raw = ReconcileDreamClusters(LoadDreamClusters(path), bankTexts)
	} else {
		raw = clusterStore
	}
	all := make([]*PersistedCluster, 0, len(raw))
	for i := range raw {
		c := raw[i]
		all = append(all, &c)
	}
	byCategory := map[string][]map[string]any{}
	var catOrder []string
	for _, r := range records {
		c := store.RecordCategory(r)
		if _, ok := byCategory[c]; !ok {
			catOrder = append(catOrder, c)
		}
		byCategory[c] = append(byCategory[c], r)
	}
	sort.SliceStable(catOrder, func(i, j int) bool { return len(byCategory[catOrder[i]]) > len(byCategory[catOrder[j]]) })
	merged, kept := 0, 0
	var added [][2]string
	nowTS := formatTS(float64(time.Now().UnixNano()) / 1e9)
	maxRules := cfg.DreamCategoryMaxRules
	if maxRules < 1 {
		maxRules = 1
	}
	for _, cid := range catOrder {
		group := byCategory[cid]
		if len(group) < cfg.DreamClusterMinSize {
			hasDirty := false
			for _, c := range all {
				if c.Track == trackStr && c.Category == cid && c.Dirty && len(c.MemberTexts) >= cfg.DreamClusterMinSize {
					hasDirty = true
					break
				}
			}
			if !hasDirty {
				continue
			}
		}
		existing := filterCategoryClusters(all, trackStr, cid)
		bankCounts := map[string]int{}
		for _, r := range group {
			bankCounts[getString(r, "text")]++
		}
		cachedCounts := map[string]int{}
		for _, c := range existing {
			for _, t := range c.MemberTexts {
				cachedCounts[t]++
			}
		}
		changedTexts := map[string]bool{}
		for t, count := range cachedCounts {
			if bankCounts[t] != count {
				changedTexts[t] = true
			}
		}
		for _, c := range existing {
			members := make([]string, 0, len(c.MemberTexts))
			for _, t := range c.MemberTexts {
				if !changedTexts[t] {
					members = append(members, t)
				}
			}
			if len(members) != len(c.MemberTexts) {
				c.MemberTexts = members
				c.Dirty = true
			}
		}
		pruned := make([]*PersistedCluster, 0, len(all))
		for _, c := range all {
			if len(c.MemberTexts) > 0 {
				pruned = append(pruned, c)
			}
		}
		all = pruned
		existing = filterCategoryClusters(all, trackStr, cid)
		recordsByCluster := clusterRecordsByText(existing, group)
		remaining := map[string]int{}
		for _, c := range existing {
			for _, t := range c.MemberTexts {
				remaining[t]++
			}
		}
		var unclustered []map[string]any
		for _, r := range group {
			t := getString(r, "text")
			if remaining[t] > 0 {
				remaining[t]--
			} else {
				unclustered = append(unclustered, r)
			}
		}
		work, omitted := sampleRules(unclustered, maxRules)
		if len(omitted) > 0 {
			logger.Info(logComponent).Str("track", track).Str("category", cid).Int("kept", len(work)).Int("omitted", len(omitted)).Msg("[TTSERail] dream llm_cluster truncate")
		}
		if len(work) >= cfg.DreamClusterMinSize || (len(work) > 0 && len(existing) > 0) {
			if len(work) > 0 && (len(work) >= cfg.DreamClusterMinSize || len(existing) > 0) {
				partition := llmClusterCategory(ctx, model, modelName, policy, track, cid, work, cfg, clusterValues(existing))
				if partition == nil {
					logger.Info(logComponent).Str("track", track).Str("category", cid).Msg("[TTSERail] dream llm_cluster failed; skip category")
					continue
				}
				logger.Info(logComponent).Str("track", track).Str("category", cid).Int("rules", len(work)).Int("groups", len(partition.Groups)).Int("attaches", len(partition.Attaches)).Msg("[TTSERail] dream llm_cluster")
				for _, idxs := range partition.Groups {
					members := []string{}
					groupRecords := []map[string]any{}
					for _, i := range idxs {
						if i < 0 || i >= len(work) {
							continue
						}
						if t := getString(work[i], "text"); t != "" {
							members = append(members, t)
							groupRecords = append(groupRecords, work[i])
						}
					}
					if len(members) < cfg.DreamClusterMinSize {
						continue
					}
					newC := &PersistedCluster{ID: newClusterID(), Track: trackStr, Category: cid, Description: partition.Reason, MemberTexts: members, Dirty: true, UpdatedAt: nowTS}
					all = append(all, newC)
					recordsByCluster[newC.ID] = groupRecords
				}
				byID := map[string]*PersistedCluster{}
				for _, c := range all {
					if c.Track == trackStr {
						byID[c.ID] = c
					}
				}
				for _, at := range partition.Attaches {
					target := byID[at.ClusterID]
					if target == nil {
						continue
					}
					addedTexts := []string{}
					addedRecords := []map[string]any{}
					for _, i := range at.Indices {
						if i < 0 || i >= len(work) {
							continue
						}
						if t := getString(work[i], "text"); t != "" {
							addedTexts = append(addedTexts, t)
							addedRecords = append(addedRecords, work[i])
						}
					}
					if len(addedTexts) == 0 {
						continue
					}
					target.MemberTexts = append(target.MemberTexts, addedTexts...)
					recordsByCluster[target.ID] = append(recordsByCluster[target.ID], addedRecords...)
					target.Dirty = true
					if partition.Reason != "" {
						target.Description = partition.Reason
					}
					target.UpdatedAt = nowTS
				}
			}
		}
		// Phase2：对当前类目内 dirty 簇应用合并决策。
		var dirty []*PersistedCluster
		for _, c := range all {
			if c.Track != trackStr || c.Category != cid || !c.Dirty {
				continue
			}
			if len(c.MemberTexts) < cfg.DreamClusterMinSize {
				continue
			}
			dirty = append(dirty, c)
		}
		if len(dirty) == 0 {
			continue
		}
		dirtyRecordIDs := map[uintptr]bool{}
		for _, c := range dirty {
			for _, r := range recordsByCluster[c.ID] {
				dirtyRecordIDs[recordIdentity(r)] = true
			}
		}
		var dirtyRecords []map[string]any
		for _, r := range group {
			if dirtyRecordIDs[recordIdentity(r)] {
				dirtyRecords = append(dirtyRecords, r)
			}
		}
		phase2Records, omitted2 := sampleRules(dirtyRecords, maxRules)
		if len(omitted2) > 0 {
			logger.Info(logComponent).Str("track", track).Str("category", cid).Int("kept", len(phase2Records)).Int("omitted", len(omitted2)).Msg("[TTSERail] dream category_merge truncate")
		}
		recordToIdx := map[uintptr]int{}
		for i, r := range phase2Records {
			recordToIdx[recordIdentity(r)] = i
		}
		var clusterGroups [][]int
		var dirtyForPrompt []*PersistedCluster
		for _, c := range dirty {
			idxs := []int{}
			for _, r := range recordsByCluster[c.ID] {
				if pos, ok := recordToIdx[recordIdentity(r)]; ok {
					idxs = append(idxs, pos)
				}
			}
			if len(idxs) < cfg.DreamClusterMinSize {
				continue
			}
			clusterGroups = append(clusterGroups, idxs)
			dirtyForPrompt = append(dirtyForPrompt, c)
		}
		if len(clusterGroups) == 0 {
			for _, c := range dirty {
				c.Dirty = false
			}
			continue
		}
		logger.Info(logComponent).Str("track", track).Str("category", cid).Int("groups", len(clusterGroups)).Msg("[TTSERail] dream category_merge start")
		mergeOut := llmCategoryMerge(ctx, model, modelName, policy, track, cid, phase2Records, clusterGroups, capabilities, false)
		if mergeOut == nil {
			logger.Info(logComponent).Str("track", track).Str("category", cid).Msg("[TTSERail] dream category merge failed; skip apply")
			continue
		}
		m, k, items, tipRetries := applyCategoryMergeResult(store, track, phase2Records, mergeOut, capabilityNames)
		merged += m
		kept += k
		added = append(added, items...)
		// 应用后按当前 bank 刷新持久化簇。
		bankNow := bankTextSet(store, track)
		decisionByGroup := map[int]CategoryMergeDecision{}
		for _, d := range mergeOut.Decisions {
			decisionByGroup[d.GroupID] = d
		}
		dirtyIDs := map[string]bool{}
		for _, c := range dirtyForPrompt {
			dirtyIDs[c.ID] = true
		}
		var rebuilt []*PersistedCluster
		for gi, c := range dirtyForPrompt {
			decision, hasDecision := decisionByGroup[gi]
			if hasDecision && (decision.Verdict == "MERGE" || decision.Verdict == "REWRITE") {
				canonical := strings.TrimSpace(decision.Canonical)
				if canonical == "" {
					for _, item := range items {
						if item[1] != trackStr {
							continue
						}
						if _, ok := bankNow[item[0]]; ok {
							canonical = item[0]
							break
						}
					}
				}
				members := []string{}
				if canonical != "" {
					if _, ok := bankNow[canonical]; ok {
						members = append(members, canonical)
					}
				}
				localMerge := []int{}
				localKeep := []int{}
				for _, g := range decision.MergeIndices {
					for loc, gidx := range decision.GroupIndices {
						if gidx == g {
							localMerge = append(localMerge, loc)
							break
						}
					}
				}
				for _, g := range decision.KeepIndices {
					for loc, gidx := range decision.GroupIndices {
						if gidx == g {
							localKeep = append(localKeep, loc)
							break
						}
					}
				}
				_, keepLocal := NormalizeMergeSubset(len(decision.GroupIndices), decision.Verdict, localMerge, localKeep)
				for _, loc := range keepLocal {
					if loc < 0 || loc >= len(decision.GroupIndices) {
						continue
					}
					gidx := decision.GroupIndices[loc]
					if gidx < 0 || gidx >= len(phase2Records) {
						continue
					}
					t := getString(phase2Records[gidx], "text")
					if t != "" {
						if _, ok := bankNow[t]; ok {
							members = append(members, t)
						}
					}
				}
				if len(members) == 0 {
					members = filterMemberTexts(c.MemberTexts, bankNow)
					if len(members) == 0 {
						continue
					}
					c.MemberTexts = members
					if mergeOut.Reason != "" {
						c.Description = mergeOut.Reason
					}
					c.LastVerdict = decision.Verdict
					c.Dirty = false
					c.UpdatedAt = nowTS
					rebuilt = append(rebuilt, c)
					continue
				}
				desc := c.Description
				if mergeOut.Reason != "" {
					desc = mergeOut.Reason
				}
				rebuilt = append(rebuilt, &PersistedCluster{ID: newClusterID(), Track: trackStr, Category: cid, Description: desc, MemberTexts: members, LastVerdict: decision.Verdict, Dirty: false, UpdatedAt: nowTS})
				continue
			}
			members := filterMemberTexts(c.MemberTexts, bankNow)
			if len(members) == 0 {
				continue
			}
			c.MemberTexts = members
			if mergeOut.Reason != "" {
				c.Description = mergeOut.Reason
			}
			if hasDecision {
				c.LastVerdict = decision.Verdict
			} else if c.LastVerdict == "" {
				c.LastVerdict = "KEEP_DISTINCT"
			}
			c.Dirty = false
			c.UpdatedAt = nowTS
			rebuilt = append(rebuilt, c)
		}
		var refreshedOthers []*PersistedCluster
		for _, c := range all {
			if dirtyIDs[c.ID] {
				continue
			}
			if c.Track != trackStr {
				refreshedOthers = append(refreshedOthers, c)
				continue
			}
			members := filterMemberTexts(c.MemberTexts, bankNow)
			if len(members) == 0 {
				continue
			}
			if len(members) != len(c.MemberTexts) {
				c.MemberTexts = members
			}
			refreshedOthers = append(refreshedOthers, c)
		}
		all = append(refreshedOthers, rebuilt...)
		if len(tipRetries) > 0 {
			var retryGroups [][]int
			for _, d := range tipRetries {
				idxs := []int{}
				for _, i := range d.GroupIndices {
					if i < 0 || i >= len(phase2Records) {
						continue
					}
					if _, ok := bankNow[getString(phase2Records[i], "text")]; ok {
						idxs = append(idxs, i)
					}
				}
				if len(idxs) >= cfg.DreamClusterMinSize {
					retryGroups = append(retryGroups, idxs)
				}
			}
			if len(retryGroups) > 0 {
				retryOut := llmCategoryMerge(ctx, model, modelName, policy, track, cid, phase2Records, retryGroups, capabilities, true)
				if retryOut != nil {
					m2, k2, items2, _ := applyCategoryMergeResult(store, track, phase2Records, retryOut, capabilityNames)
					merged += m2
					if kept-m2 < 0 {
						kept = 0
					} else {
						kept -= m2
					}
					kept += k2
					added = append(added, items2...)
				}
			}
		}
		logger.Info(logComponent).Str("track", track).Str("category", cid).Int("merged", m).Int("kept", k).Msg("[TTSERail] dream category_merge done")
	}
	out := make([]PersistedCluster, len(all))
	for i, c := range all {
		out[i] = *c
	}
	if clusterStore == nil {
		SaveDreamClusters(path, out)
	}
	return merged, kept, added, out
}

// clusterRecordsByText 按文本出现顺序把缓存簇成员解析为 bank 记录引用。
// Python: dream.py:1310 _cluster_records
func clusterRecordsByText(clusters []*PersistedCluster, records []map[string]any) map[string][]map[string]any {
	byText := map[string][]map[string]any{}
	for _, r := range records {
		t := getString(r, "text")
		byText[t] = append(byText[t], r)
	}
	offsets := map[string]int{}
	resolved := map[string][]map[string]any{}
	for _, c := range clusters {
		var members []map[string]any
		for _, t := range c.MemberTexts {
			off := offsets[t]
			if off < len(byText[t]) {
				members = append(members, byText[t][off])
				offsets[t]++
			}
		}
		resolved[c.ID] = members
	}
	return resolved
}

// filterCategoryClusters 过滤指定轨与类目的簇指针。
func filterCategoryClusters(all []*PersistedCluster, track, category string) []*PersistedCluster {
	out := []*PersistedCluster{}
	for _, c := range all {
		if c.Track == track && c.Category == category {
			out = append(out, c)
		}
	}
	return out
}

// clusterValues 将簇指针切片转为值切片（供只读 prompt 构造使用）。
func clusterValues(in []*PersistedCluster) []PersistedCluster {
	out := make([]PersistedCluster, len(in))
	for i, c := range in {
		out[i] = *c
	}
	return out
}

// filterMemberTexts 仅保留仍存在于 bank 的成员文本。
func filterMemberTexts(members []string, bank map[string]struct{}) []string {
	out := make([]string, 0, len(members))
	for _, t := range members {
		if _, ok := bank[t]; ok {
			out = append(out, t)
		}
	}
	return out
}

func newClusterID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "c_" + hex.EncodeToString(b)
}

func bankTextSet(store *TTSERecordStore, track string) map[string]struct{} {
	out := map[string]struct{}{}
	records := store.FactsRecords()
	if trackName(track) == "tip" {
		records = store.TipsRecords()
	}
	for _, r := range records {
		if t := getString(r, "text"); t != "" {
			out[t] = struct{}{}
		}
	}
	return out
}

func applyCategoryMergeResult(store *TTSERecordStore, track string, group []map[string]any, result *CategoryMergeResult, capabilityNames map[string]struct{}) (int, int, [][2]string, []CategoryMergeDecision) {
	decisions := append([]CategoryMergeDecision(nil), result.Decisions...)
	sort.SliceStable(decisions, func(i, j int) bool { return len(decisions[i].GroupIndices) > len(decisions[j].GroupIndices) })
	merged, kept := 0, 0
	var added [][2]string
	var tipRetries []CategoryMergeDecision
	applied := map[int]bool{}
	for _, d := range decisions {
		cluster := []map[string]any{}
		for _, i := range d.GroupIndices {
			if i >= 0 && i < len(group) {
				cluster = append(cluster, group[i])
			}
		}
		if len(cluster) < 2 {
			continue
		}
		overlap := false
		for _, i := range d.GroupIndices {
			if applied[i] {
				overlap = true
				break
			}
		}
		if overlap {
			logger.Info(logComponent).Any("ids", d.GroupIndices).Msg("[TTSERail] dream category_merge skip overlapping decision")
			continue
		}
		localMap := map[int]int{}
		for loc, g := range d.GroupIndices {
			localMap[g] = loc
		}
		localMerge := []int{}
		for _, g := range d.MergeIndices {
			if loc, ok := localMap[g]; ok {
				localMerge = append(localMerge, loc)
			}
		}
		localKeep := []int{}
		for _, g := range d.KeepIndices {
			if loc, ok := localMap[g]; ok {
				localKeep = append(localKeep, loc)
			}
		}
		verdict := &MergeVerdict{Verdict: d.Verdict, Canonical: d.Canonical, MergeIndices: localMerge, KeepIndices: localKeep, Reason: d.Reason, Thinking: result.Thinking}
		if verdict.Reason == "" {
			verdict.Reason = result.Reason
		}
		action, item := applyMergeVerdict(store, track, cluster, verdict, capabilityNames)
		if action == "keep_invalid_tip" && (d.Verdict == "MERGE" || d.Verdict == "REWRITE") {
			tipRetries = append(tipRetries, d)
			kept++
			continue
		}
		for _, i := range d.GroupIndices {
			applied[i] = true
		}
		if item != nil {
			added = append(added, *item)
		}
		if action == "merge" || action == "rewrite" {
			merged++
		} else {
			kept++
		}
	}
	return merged, kept, added, tipRetries
}

// DreamPurgeTips 对未检查 TIP 做形态与泛化质量清理。
// Python: dream.py:1802 dream_purge_tips
func DreamPurgeTips(ctx context.Context, store *TTSERecordStore, model *llm.Model, modelName string, policy llm_resilience.LLMInvokePolicy, cfg *TTSEConfig) int {
	candidates := packUncheckedTips(store.TipsRecords(), cfg.DreamPurgeBatchSize, cfg.DreamPurgeMaxChars)
	if len(candidates) == 0 {
		logger.Debug(logComponent).Msg("[TTSERail] dream purge idle: no unchecked tips")
		return 0
	}
	tipLines := make([]string, 0, len(candidates))
	totalChars := 0
	for i, r := range candidates {
		t := getString(r, "text")
		tipLines = append(tipLines, fmt.Sprintf("%d. %s", i, t))
		totalChars += len([]rune(t))
	}
	prompt := DreamPurgeSystem + "\n\n" + DreamPurgePrompt(strings.Join(tipLines, "\n"))
	logger.Info(logComponent).Int("tips", len(candidates)).Int("chars", totalChars).Msg("[TTSERail] dream purge start")
	logger.Info(logComponent).Str("prompt", prompt).Msg("[TTSE] dream purge prompt")
	out, err := llmDream(ctx, model, modelName, prompt, policy, 0.0)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TTSERail] dream purge LLM failed")
		return 0
	}
	verdicts := ParsePurgeVerdicts(out, len(candidates))
	byIndex := map[int]PurgeVerdict{}
	for _, v := range verdicts {
		byIndex[v.Index] = v
	}
	if len(byIndex) < len(candidates) {
		logger.Warn(logComponent).Int("got", len(byIndex)).Int("expected", len(candidates)).Msg("[TTSERail] dream purge partial parse")
	}
	purged := 0
	for i, r := range candidates {
		v, ok := byIndex[i]
		if !ok {
			continue
		}
		text := getString(r, "text")
		if v.Verdict == "PURGE" {
			logger.Info(logComponent).Str("reason", v.Reason).Str("text", text).Msg("[TTSERail] dream before_purge tip")
			if store.DeleteRecord(text, "tip", false) > 0 {
				purged++
				logger.Info(logComponent).Str("reason", v.Reason).Str("text", text).Msg("[TTSERail] dream purged tip")
			}
		} else {
			markTipFormChecked(store, text)
			reason := v.Reason
			if reason == "" {
				reason = "ok"
			}
			logger.Info(logComponent).Str("reason", reason).Str("text", text).Msg("[TTSERail] dream form_checked tip")
		}
	}
	return purged
}

func packUncheckedTips(records []map[string]any, batchSize, maxChars int) []map[string]any {
	if batchSize <= 0 || maxChars <= 0 {
		return nil
	}
	packed := []map[string]any{}
	used := 0
	for _, r := range records {
		if checked, _ := r["form_checked"].(bool); checked {
			continue
		}
		text := getString(r, "text")
		if text == "" {
			continue
		}
		n := len([]rune(text))
		if len(packed) == 0 && n > maxChars {
			packed = append(packed, r)
			break
		}
		if len(packed) >= batchSize {
			break
		}
		if used+n > maxChars {
			break
		}
		packed = append(packed, r)
		used += n
	}
	return packed
}

func markTipFormChecked(store *TTSERecordStore, text string) {
	store.mu.Lock()
	target := normText(text)
	for _, r := range store.tips {
		if normText(getString(r, "text")) == target {
			r["form_checked"] = true
			break
		}
	}
	store.mu.Unlock()
}

// RunDreamPass 执行 Auto-dream 全流程：prune → merge fact → merge tip → purge → save。
// Python: dream.py:1872 run_dream_pass
func RunDreamPass(ctx context.Context, store *TTSERecordStore, cfg *TTSEConfig, model *llm.Model, modelName, capabilities string, capabilityNames map[string]struct{}, now float64) (DreamResult, DreamState, error) {
	started := float64(time.Now().UnixNano()) / 1e9
	ts := now
	if ts <= 0 {
		ts = started
	}
	path := cfg.ResolvedDreamStatePath()
	dreamState := LoadDreamState(path)
	ok, reason := ShouldRunDream(cfg, dreamState, ts)
	if !ok {
		logger.Info(logComponent).Str("reason", reason).Msg("[TTSERail] dream skipped")
		return DreamResult{Skipped: true, SkipReason: reason}, dreamState, nil
	}
	lastDreamLog := any(dreamState.LastDreamAt)
	if dreamState.LastDreamAt > 0 {
		lastDreamLog = formatTS(dreamState.LastDreamAt)
	}
	logger.Info(logComponent).Any("bank", store.Stats()).Int("caps", len(capabilityNames)).Str("state_path", path).Any("last_dream_at", lastDreamLog).Msg("[TTSERail] dream pass start")
	result := DreamResult{}
	pf, pt := PruneStale(store, cfg, ts)
	result.PrunedFacts, result.PrunedTips = pf, pt
	nRules := len(store.FactsRecords()) + len(store.TipsRecords())
	if nRules >= cfg.DreamMinRules {
		var clusterStore []PersistedCluster
		useLLM := !store.HasEmbeddingProvider() && cfg.DreamLLMClusterEnabled
		if useLLM {
			texts := map[string]struct{}{}
			for t := range bankTextSet(store, "fact") {
				texts[t] = struct{}{}
			}
			for t := range bankTextSet(store, "tip") {
				texts[t] = struct{}{}
			}
			clusterStore = ReconcileDreamClusters(LoadDreamClusters(cfg.ResolvedDreamClustersPath()), texts)
		}
		mf, kf, itemsF, cs := DreamMerge(ctx, store, "fact", model, modelName, cfg.InduceLLMPolicy, cfg, capabilities, capabilityNames, clusterStore)
		if useLLM {
			clusterStore = cs
		}
		mt, kt, itemsT, cs2 := DreamMerge(ctx, store, "tip", model, modelName, cfg.InduceLLMPolicy, cfg, capabilities, capabilityNames, clusterStore)
		if useLLM {
			clusterStore = cs2
			SaveDreamClusters(cfg.ResolvedDreamClustersPath(), clusterStore)
		}
		result.MergedClusters = mf + mt
		result.KeptClusters = kf + kt
		result.AddedItems = append(append([][2]string(nil), itemsF...), itemsT...)
	} else {
		logger.Info(logComponent).Int("rules", nRules).Int("min_rules", cfg.DreamMinRules).Msg("[TTSERail] dream merge skipped")
	}
	if cfg.DreamPurgeTipsEnabled {
		result.PurgedTips = DreamPurgeTips(ctx, store, model, modelName, cfg.InduceLLMPolicy, cfg)
	}
	store.Save()
	dreamState.LastDreamAt = ts
	dreamState.LastPruned = result.PrunedFacts + result.PrunedTips
	dreamState.LastMergedClusters = result.MergedClusters
	dreamState.LastPurgedTips = result.PurgedTips
	dreamState.NonFollowupCount = 0
	SaveDreamState(path, dreamState)
	result.ElapsedSecs = float64(time.Now().UnixNano())/1e9 - started
	logger.Info(logComponent).Int("pruned_facts", result.PrunedFacts).Int("pruned_tips", result.PrunedTips).Int("merged", result.MergedClusters).Int("kept", result.KeptClusters).Int("purged_tips", result.PurgedTips).Msg("[TTSERail] dream done")
	return result, dreamState, nil
}
