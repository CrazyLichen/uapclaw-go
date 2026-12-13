package workflows

// branch_descriptions.go 对齐 branch_descriptions.py：目录记录驱动的分支
// 描述增补（关键词/样本去重贪心采样）。

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/workflows/treetext"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// EnrichBranchDescriptions 分支描述增补（对齐 enrich_branch_descriptions：
// cid 前缀建反向索引 → branch 节点逐个重建描述）。
func EnrichBranchDescriptions(nodes []map[string]any, catalogRecords []build.CatalogRecord) []map[string]any {
	catalogByBranch := map[string][]build.CatalogRecord{}
	for _, record := range catalogRecords {
		parts := strings.Split(record.CID, ".")
		for depth := 1; depth < len(parts); depth++ {
			branchCID := strings.Join(parts[:depth], ".")
			catalogByBranch[branchCID] = append(catalogByBranch[branchCID], record)
		}
	}

	enriched := []map[string]any{}
	for _, rawNode := range nodes {
		node := map[string]any{}
		for k, v := range rawNode {
			node[k] = v
		}
		if pyStr(node["type"]) == "branch" {
			cid := pyStr(node["cid"])
			node["description"] = BuildBranchDescription(
				cid, pyStr(node["description"]), catalogByBranch[cid])
		}
		enriched = append(enriched, node)
	}
	return enriched
}

// BuildBranchDescription 分支描述构建（对齐 build_branch_description：基础
// 描述剥曝光段 → 覆盖数/关键词/样本三段拼接）。
func BuildBranchDescription(cid, existingDescription string, descendants []build.CatalogRecord) string {
	base := StripBranchExposure(existingDescription)
	if len(descendants) == 0 {
		return base
	}
	samples := SampleCatalogRecords(descendants, 3)
	parts := []string{}
	if base != "" {
		parts = append(parts, base)
	}
	suffix := "s"
	if len(descendants) == 1 {
		suffix = ""
	}
	parts = append(parts, fmt.Sprintf("Covers %d descendant skill%s.", len(descendants), suffix))
	keywords := CollectBranchKeywords(descendants, 8)
	if len(keywords) > 0 {
		parts = append(parts, "Representative keywords: "+strings.Join(keywords, ", "))
	}
	snippets := []string{}
	for _, record := range samples {
		snippets = append(snippets, FormatCatalogRecordSnippet(record))
	}
	parts = append(parts, "Representative descendants: "+strings.Join(snippets, "; "))
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n\n"))
}

// StripBranchExposure 剥历史曝光段（对齐 strip_branch_exposure：取
// "Representative descendants:" 前段）。
func StripBranchExposure(description string) string {
	marker := "Representative descendants:"
	head := description
	if idx := strings.Index(description, marker); idx >= 0 {
		head = description[:idx]
	}
	return strings.TrimSpace(head)
}

// SampleCatalogRecords 新颖度贪心采样（对齐 sample_catalog_records：按
// (name.lower, worker_id.lower, cid) 排序，逐轮选 novelty*10+coverage 最高）。
func SampleCatalogRecords(records []build.CatalogRecord, limit int) []build.CatalogRecord {
	target := limit
	if target < 0 {
		target = 0
	}
	if target <= 0 {
		return nil
	}
	ordered := append([]build.CatalogRecord(nil), records...)
	sort.SliceStable(ordered, func(i, j int) bool {
		ni, nj := strings.ToLower(ordered[i].Name), strings.ToLower(ordered[j].Name)
		if ni != nj {
			return ni < nj
		}
		wi, wj := strings.ToLower(ordered[i].WorkerID), strings.ToLower(ordered[j].WorkerID)
		if wi != wj {
			return wi < wj
		}
		return ordered[i].CID < ordered[j].CID
	})
	selected := []build.CatalogRecord{}
	seenWorkerIDs := map[string]bool{}
	seenTokens := map[string]bool{}
	for len(selected) < minInt(target, len(ordered)) {
		var bestRecord *build.CatalogRecord
		bestScore := -1
		for i := range ordered {
			record := &ordered[i]
			if seenWorkerIDs[record.WorkerID] {
				continue
			}
			tokens := recordTextTokens(record)
			novelty := 0
			for t := range tokens {
				if !seenTokens[t] {
					novelty++
				}
			}
			coverage := len(tokens)
			score := novelty*10 + coverage
			if bestRecord == nil || score > bestScore {
				bestRecord = record
				bestScore = score
			}
		}
		if bestRecord == nil {
			break
		}
		selected = append(selected, *bestRecord)
		seenWorkerIDs[bestRecord.WorkerID] = true
		for t := range recordTextTokens(bestRecord) {
			seenTokens[t] = true
		}
	}
	return selected
}

// FormatCatalogRecordSnippet 记录摘要行（对齐 format_catalog_record_snippet）。
func FormatCatalogRecordSnippet(record build.CatalogRecord) string {
	name := pyOr(pyOr(record.Name, record.WorkerID), record.WorkerID)
	name = strings.TrimSpace(name)
	summary := compactSummary(record.Description, 96)
	if summary != "" {
		return fmt.Sprintf("%s: %s", name, summary)
	}
	return name
}

// CollectBranchKeywords 分支关键词（对齐 collect_branch_keywords：词频计数
// (-count, token) 序取前 limit）。
func CollectBranchKeywords(records []build.CatalogRecord, limit int) []string {
	counter := map[string]int{}
	for _, record := range records {
		for t := range recordTextTokens(&record) {
			counter[t]++
		}
	}
	if len(counter) == 0 {
		return nil
	}
	tokens := make([]string, 0, len(counter))
	for t := range counter {
		tokens = append(tokens, t)
	}
	sort.Slice(tokens, func(i, j int) bool {
		if counter[tokens[i]] != counter[tokens[j]] {
			return counter[tokens[i]] > counter[tokens[j]]
		}
		return tokens[i] < tokens[j]
	})
	if limit < 0 {
		limit = 0
	}
	if limit > len(tokens) {
		limit = len(tokens)
	}
	return tokens[:limit]
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// recordTextTokens 记录词元集（对齐 _record_text_tokens）。
func recordTextTokens(record *build.CatalogRecord) map[string]bool {
	return treetext.TextTokens(record.Name, record.Description, record.WorkerID, record.CID)
}

// compactSummary 紧凑化（对齐 _compact_summary：空白归一 + 截断 rstrip+"..."）。
func compactSummary(text string, limit int) string {
	normalized := strings.Join(strings.Fields(text), " ")
	if len([]rune(normalized)) <= limit {
		return normalized
	}
	cut := limit - 3
	if cut < 0 {
		cut = 0
	}
	return pyRStrip(string([]rune(normalized)[:cut])) + "..."
}

// minInt 双值取小（workflows 包内）。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// pyStr any → string（nil 安全）。
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// pyRStrip 去尾空白。
func pyRStrip(s string) string {
	return strings.TrimRight(s, " \t\n\r\v\f")
}

// pyOr or 默认语义：s 为空取 def。
func pyOr(s, def string) string {
	if s != "" {
		return s
	}
	return def
}
