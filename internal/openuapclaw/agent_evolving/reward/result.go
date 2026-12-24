package reward

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// ──────────────────────────── 常量 ────────────────────────────

// SchemaVersion 标准结果 JSON 的版本（result.py:26）。
const SchemaVersion = "reward/3"

// itemScore 子项状态 → 展示分（result.py:28；unknown=无证据）。
var itemScore = map[string]any{"met": 100, "partial": 50, "unmet": 0, "unknown": nil}

// markMark 各状态的呈现符号（result.py:69 MARK）。
var markMap = map[string]string{"met": "✓", "partial": "◐", "unmet": "✗", "unknown": "?"}

// mainFiles 长清单时的主要文件后缀（result.py:71 MAIN）。
var mainFiles = map[string]bool{".html": true, ".htm": true, ".md": true, ".pdf": true, ".docx": true,
	".pptx": true, ".xlsx": true, ".csv": true, ".txt": true, ".json": true}

// ScoringRule 计分规则文案（result.py:30-32；FLOOR_WEIGHT=0.5 → 各占 50%）。
const ScoringRule = "每个维度 0–100：基础项占 50%，主动挑战项占 50%" +
	"（达成 1、部分 0.5、未达成 0；无证据的项不计入）；基础项有未达成时该维度最多 25 分；" +
	"基础项无证据不计入；整个维度都没有证据时不计分；总分是有分数维度的平均分。"

// ──────────────────────────── 导出函数 ────────────────────────────

// FallbackComment 判定者没给评价时从子项理由拼一条（result.py:35-39）。
func FallbackComment(result map[string]any) string {
	var bad, good []string
	for _, raw := range anyItems(result["claims"]) {
		c, _ := raw.(map[string]any)
		if c == nil {
			continue
		}
		reason := stringOf(c["reason"])
		if reason == "" {
			continue
		}
		switch stringOf(c["status"]) {
		case "unmet", "partial":
			bad = append(bad, reason)
		case "met":
			good = append(good, reason)
		}
	}
	pick := bad
	if len(pick) == 0 {
		pick = good
	}
	if len(pick) > 2 {
		pick = pick[:2]
	}
	return strings.Join(pick, "；")
}

// Build 标准结果 JSON（result.py:42-64）。results 为计分后的维度
// （ToResult 产物，画面维度另带 critique/unscored）。
func Build(task string, results []map[string]any, totalScore any, summary string, meta map[string]any) map[string]any {
	gains := ClaimGains(results)
	var categories, items []any
	for _, r := range results {
		name := stringOf(r["name"])
		if name == "" {
			name = stringOf(r["id"])
		}
		category := map[string]any{
			"category_id": stringOf(r["id"]), "category_name": name,
			"rubric":  stringOf(r["goal"]),
			"comment": orElse(stringOf(r["summary"]), FallbackComment(r)),
			"score":   r["score"],
			"issues":  majorIssues(r),
		}
		if unscored := stringOf(r["unscored"]); unscored != "" {
			category["unscored"] = unscored
		}
		categories = append(categories, category)
		for index, rawClaim := range anyItems(r["claims"]) {
			c, _ := rawClaim.(map[string]any)
			if c == nil {
				continue
			}
			ref := stringOf(r["id"]) + "#" + itoa(index)
			level := "floor"
			if l := stringOf(c["level"]); l != "" {
				level = l
			}
			itemType := "floor"
			if level != "floor" {
				itemType = "proactive_challenge"
			}
			source := stringOf(c["source"])
			items = append(items, map[string]any{
				"sub_category_id": ref, "category_id": stringOf(r["id"]), "category_name": name,
				"rubric": stringOf(c["text"]), "comment": stringOf(c["reason"]),
				"score": itemScore[stringOf(c["status"])], "status": stringOf(c["status"]),
				"type": itemType, "gain": gains[ref],
				"from_user_note":      source == "feedback" || source == "user_note",
				"from_process_signal": source == "process_signal",
			})
		}
	}
	fullMeta := map[string]any{
		"evaluated_at": time.Now().UTC().Format("2006-01-02T15:04:05Z07:00"),
		"task":         task, "scoring": ScoringRule,
	}
	for k, v := range meta {
		fullMeta[k] = v
	}
	return map[string]any{
		"schema_version": SchemaVersion, "meta": fullMeta,
		"total":      map[string]any{"score": totalScore, "summary": summary},
		"categories": categories, "sub_category_items": items,
	}
}

// RenderMarkdown 结果渲染成简短 Markdown 回复（result.py:88-135 render）。
func RenderMarkdown(result map[string]any, reportPath string) string {
	meta, _ := result["meta"].(map[string]any)
	total, _ := result["total"].(map[string]any)
	score, _ := total["score"]
	lines := []string{fmt.Sprintf("**总分 %s**", shownScore(score))}
	if s := stringOf(total["summary"]); s != "" {
		lines = append(lines, s)
	}
	if warnings, ok := meta["warnings"].([]any); ok {
		for _, w := range warnings {
			lines = append(lines, fmt.Sprintf("⚠️ %s", stringOf(w)))
		}
	}
	parts := []string{"任务描述", "交付物 " + FilesShown(anyToStrSlice(meta["deliverable"]))}
	if s := stringOf(meta["final_reply"]); s != "" {
		parts = append(parts, "最终回复")
	}
	if s := stringOf(meta["user_note"]); s != "" {
		parts = append(parts, fmt.Sprintf("用户建议「%s」", s))
	}
	if s := stringOf(meta["process_signal"]); s != "" {
		runes := []rune(s)
		if len(runes) > 80 {
			s = string(runes[:80]) + "…"
		}
		parts = append(parts, fmt.Sprintf("过程信号「%s」", s))
	}
	inputs := anyItems(meta["inputs"])
	if len(inputs) > 0 {
		parts = append(parts, fmt.Sprintf("输入材料 %d 个", len(inputs)))
	}
	models, _ := meta["models"].(map[string]any)
	if models != nil {
		seen := map[string]bool{}
		var names []string
		for _, role := range []string{"producer", "judge", "art_judge"} {
			if n := stringOf(models[role]); n != "" && !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
		if len(names) > 0 {
			parts = append(parts, "模型 "+strings.Join(names, "、"))
		}
	}
	if guides := anyToStrSlice(meta["guides"]); len(guides) > 0 {
		parts = append(parts, "评测知识 "+strings.Join(guides, "、"))
	}
	lines = append(lines, "", "**输入**："+strings.Join(parts, "；"), "", "**各维度**")
	byCategory := map[string][]map[string]any{}
	for _, raw := range anyItems(result["sub_category_items"]) {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		cid := stringOf(item["category_id"])
		byCategory[cid] = append(byCategory[cid], item)
	}
	for n, rawCategory := range anyItems(result["categories"]) {
		c, _ := rawCategory.(map[string]any)
		if c == nil {
			continue
		}
		cid := stringOf(c["category_id"])
		lines = append(lines, fmt.Sprintf("%d. %s **%s**：%s", n+1,
			stringOf(c["category_name"]), shownScore(c["score"]), stringOf(c["rubric"])))
		if comment := stringOf(c["comment"]); comment != "" {
			lines = append(lines, fmt.Sprintf("   评价：%s", comment))
		}
		for _, item := range byCategory[cid] {
			if stringOf(item["status"]) == "met" {
				continue
			}
			line := fmt.Sprintf("   - %s %s", markMap[stringOf(item["status"])], stringOf(item["rubric"]))
			if item["from_user_note"] == true {
				line += "（用户建议）"
			}
			if item["from_process_signal"] == true {
				line += "（过程信号）"
			}
			if comment := stringOf(item["comment"]); comment != "" {
				line += "——" + comment
			}
			lines = append(lines, line)
		}
		issues := anyItems(c["issues"])
		if len(issues) > 3 {
			issues = issues[:3]
		}
		for _, issue := range issues {
			lines = append(lines, fmt.Sprintf("   - 画面问题：%s", stringOf(issue)))
		}
	}
	lines = append(lines, "（✗ 未达成 ◐ 部分达成 ? 无证据；已达成的子项不列出）", "",
		fmt.Sprintf("计分：%s", orElse(stringOf(meta["scoring"]), ScoringRule)))
	if reportPath != "" {
		lines = append(lines, "", fmt.Sprintf("详细报告：%s", reportPath))
	}
	return strings.Join(lines, "\n")
}

// FilesShown 回复里的交付物清单；过长时列主要文件并计数（result.py:78-85）。
func FilesShown(files []string) string {
	if len(files) == 0 {
		return "无"
	}
	if len(files) <= 4 {
		return strings.Join(files, "、")
	}
	var main []string
	for _, f := range files {
		if !strings.Contains(f, "/") && mainFiles[strings.ToLower(filepath.Ext(f))] {
			main = append(main, f)
		}
	}
	if len(main) == 0 {
		for _, f := range files {
			if !strings.Contains(f, "/") {
				main = append(main, f)
			}
		}
	}
	if len(main) > 2 {
		main = main[:2]
	}
	return fmt.Sprintf("%s 等 %d 个文件", strings.Join(main, "、"), len(files))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// shownScore 分值呈现：无证据 → "无证据"，否则 "N / 100"（result.py:74-75）。
func shownScore(value any) string {
	if value == nil {
		return "无证据"
	}
	switch v := value.(type) {
	case int:
		return fmt.Sprintf("%d / 100", v)
	case float64:
		return fmt.Sprintf("%d / 100", int(v))
	}
	return "无证据"
}

// majorIssues critique 里 severity=major 的问题清单（result.py:50-51）。
func majorIssues(r map[string]any) []any {
	issues := []any{}
	for _, raw := range anyItems(r["critique"]) {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if stringOf(item["issue"]) != "" && stringOf(item["severity"]) == "major" {
			issues = append(issues, stringOf(item["issue"]))
		}
	}
	return issues
}

// anyToStrSlice any → []string。
func anyToStrSlice(value any) []string {
	out := []string{}
	for _, item := range anyItems(value) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// orElse 主值空则备值。
func orElse(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}
