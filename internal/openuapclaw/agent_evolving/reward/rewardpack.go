package reward

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// referenceSuffixes 批处理参考材料的后缀（rewardpack.py:28-29）。
var referenceSuffixes = map[string]bool{".md": true, ".txt": true, ".csv": true, ".json": true,
	".jsonl": true, ".yaml": true, ".yml": true, ".tsv": true, ".xlsx": true, ".docx": true,
	".pptx": true, ".html": true, ".xml": true, ".py": true, ".cu": true, ".h": true, ".cpp": true}

// ──────────────────────────── 导出函数 ────────────────────────────

// RewardPackReferences agent 能读到的输入材料：WorkBuddy workspace 包或
// Claw-Eval fixtures（rewardpack.py:32-47 references）。
func RewardPackReferences(packRoot string, benchmark, task string) map[string]string {
	root := filepath.Join(packRoot, "original_tasks", benchmark, task)
	files := map[string]string{}
	archive := filepath.Join(root, "environment", "workspace.tar.gz")
	if data, err := os.ReadFile(archive); err == nil {
		gz, err := gzip.NewReader(strings.NewReader(string(data)))
		if err == nil {
			tarReader := tar.NewReader(gz)
			for {
				header, err := tarReader.Next()
				if err != nil {
					break
				}
				if header.Typeflag != tar.TypeReg {
					continue
				}
				if !referenceSuffixes[strings.ToLower(filepath.Ext(header.Name))] {
					continue
				}
				body, _ := io.ReadAll(tarReader)
				text := ExtractText(header.Name, body)
				if text != "" {
					files[strings.TrimPrefix(header.Name, "./")] = text
				}
			}
		}
	}
	fixtures := filepath.Join(root, "fixtures")
	if info, err := os.Stat(fixtures); err == nil && info.IsDir() {
		for k, v := range ReadFiles([]string{fixtures}) {
			files["fixtures/"+k] = v
		}
	}
	return files
}

// RewardPackCandidate 一个 arm 的（交付物文本表，最终回复）（rewardpack.py:50-55）。
func RewardPackCandidate(arm map[string]any) (map[string]string, string) {
	deliverable := map[string]string{}
	for _, raw := range anyItems(arm["artifacts"]) {
		a, _ := raw.(map[string]any)
		if a == nil {
			continue
		}
		text := stringOf(a["text"])
		if text == "" {
			text = "[no text extracted]"
		}
		deliverable[stringOf(a["file"])] = text
	}
	changed := []string{}
	for _, raw := range anyItems(arm["changed_files"]) {
		c, _ := raw.(map[string]any)
		if c == nil {
			continue
		}
		changed = append(changed, fmt.Sprintf("%s (%s bytes)", stringOf(c["path"]), stringOf(c["bytes"])))
	}
	summary := strings.Join(changed, "\n")
	if summary == "" {
		summary = "(no files changed)"
	}
	deliverable["(workspace changes)"] = summary
	return deliverable, stringOf(arm["final_response"])
}

// Ranks 并列均值排名（rewardpack.py:58-69）。
func Ranks(values []float64) []float64 {
	order := make([]int, len(values))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return values[order[i]] < values[order[j]] })
	result := make([]float64, len(values))
	i := 0
	for i < len(order) {
		j := i
		for j+1 < len(order) && values[order[j+1]] == values[order[i]] {
			j++
		}
		for k := i; k <= j; k++ {
			result[order[k]] = float64(i+j) / 2
		}
		i = j + 1
	}
	return result
}

// Spearman 与官方分的 Spearman 相关；样本不足或零方差返回 NaN 载体（None 语义
// 用 NaN 判断）（rewardpack.py:72-79）。
func Spearman(xs, ys []float64) float64 {
	if len(xs) < 3 {
		return math.NaN()
	}
	rx, ry := Ranks(xs), Ranks(ys)
	mx, my := meanFloat(rx), meanFloat(ry)
	cov := 0.0
	varX, varY := 0.0, 0.0
	for i := range rx {
		cov += (rx[i] - mx) * (ry[i] - my)
		varX += (rx[i] - mx) * (rx[i] - mx)
		varY += (ry[i] - my) * (ry[i] - my)
	}
	denom := math.Sqrt(varX * varY)
	if denom == 0 {
		return math.NaN()
	}
	return math.Round(cov/denom*1000) / 1000
}

// RewardPackSummary 批处理汇总（rewardpack.py:82-108 summarize）。
func RewardPackSummary(rows []map[string]any) map[string]any {
	var done []map[string]any
	for _, r := range rows {
		if r["total"] != nil {
			done = append(done, r)
		}
	}
	pairs, agree := 0, 0
	byKey := map[string]map[string]map[string]any{}
	for _, r := range done {
		key := fmt.Sprintf("%s|%s", stringOf(r["task"]), stringOf(r["round"]))
		if byKey[key] == nil {
			byKey[key] = map[string]map[string]any{}
		}
		byKey[key][stringOf(r["arm"])] = r
	}
	for _, both := range byKey {
		a, hasA := both["A"]
		b, hasB := both["B"]
		if !hasA || !hasB || intOf(a["official"]) == intOf(b["official"]) {
			continue
		}
		pairs++
		officialBetter := intOf(b["official"]) > intOf(a["official"])
		oursBetter := intOf(b["total"]) > intOf(a["total"])
		if officialBetter == oursBetter && intOf(b["total"]) != intOf(a["total"]) {
			agree++
		}
	}
	totals := []float64{}
	officials := []float64{}
	for _, r := range done {
		totals = append(totals, float64(intOf(r["total"])))
		officials = append(officials, floatOf(r["official"]))
	}
	meanTotal := meanOrNil(totals)
	meanOfficial := meanOrNil(officials)
	shareAbove := any(nil)
	if len(totals) > 0 {
		count := 0
		for _, v := range totals {
			if v >= 90 {
				count++
			}
		}
		shareAbove = math.Round(float64(count)/float64(len(totals))*100) / 100
	}
	maxTotal := any(nil)
	if len(totals) > 0 {
		maxTotal = int(maxFloatSlice(totals))
	}
	pairAgreement := any(nil)
	if pairs > 0 {
		pairAgreement = fmt.Sprintf("%d/%d", agree, pairs)
	}
	return map[string]any{
		"candidates": len(done), "failed": len(rows) - len(done),
		"pairwise_agreement":   pairAgreement,
		"spearman_vs_official": nanOrNil(Spearman(totals, officials)),
		"mean_total":           meanTotal, "mean_official": meanOfficial,
		"share_at_or_above_90": shareAbove, "max_total": maxTotal,
	}
}

// RunCLI 批处理 CLI 入口（__main__.py 一比一，__main__.py → cli.go 落位偏差
// D-22.10a-4）：评分交付物、打 Markdown 回复、写标准结果 JSON。args 为
// --task/--artifact/--txt-response/--rubric/--new-rubric/--previous-result/
// --user-note/--process-signal/--config/--evidence/--out 的键值表；
// write 为行输出（stderr 进度 / stdout 报告）。runner 为取证装配缝。
func RunCLI(ctx context.Context, args map[string]string, write func(string), runner EvidenceRunner) error {
	textOf := func(value string) string {
		if value == "" {
			return ""
		}
		if info, err := os.Stat(value); err == nil && info.Mode().IsRegular() {
			data, _ := os.ReadFile(value)
			return string(data)
		}
		return value
	}
	task := textOf(args["task"])
	config, err := LoadConfig(args["config"])
	if err != nil {
		return err
	}
	if args["evidence"] == "true" {
		config["include_evidence"] = true
	}
	started := time.Now()
	log := func(message string) {
		if write != nil {
			write(fmt.Sprintf("[%5.0fs] %s", time.Since(started).Seconds(), message))
		}
	}
	var artifacts []string
	artifacts = append(artifacts, strings.Fields(args["artifact"])...)
	progressCard := ForSession("general")
	var previousResult map[string]any
	if args["previous_result"] != "" {
		data, err := os.ReadFile(args["previous_result"])
		if err != nil {
			progressCard.Fail(err)
			return err
		}
		if json.Unmarshal(data, &previousResult) != nil {
			err := fmt.Errorf("invalid previous result JSON")
			progressCard.Fail(err)
			return err
		}
	}
	if args["rubric"] != "" && args["new_rubric"] == "true" {
		if archived := ArchiveRubric(args["rubric"]); archived != "" && write != nil {
			log(fmt.Sprintf("the kept rubric is moved aside as %s; writing a new one", filepath.Base(archived)))
		}
	}
	options := &RewardOptions{
		TxtResponse: textOf(args["txt_response"]), UserNote: textOf(args["user_note"]),
		ProcessSignal: textOf(args["process_signal"]), RubricPath: args["rubric"],
		PreviousResult: previousResult, Log: log,
	}
	result, err := Reward(ctx, task, artifacts, config, options, runner)
	if err != nil {
		progressCard.Fail(err)
		return err
	}
	if score, ok := result["total"].(map[string]any); ok {
		progressCard.Finish(float64(intOf(score["score"])))
	}
	meta, _ := result["meta"].(map[string]any)
	resolved := []any{}
	for _, p := range artifacts {
		if abs, err := filepath.Abs(p); err == nil {
			resolved = append(resolved, abs)
		}
	}
	meta["artifacts"] = resolved
	outPath, _ := filepath.Abs(orElse(args["out"], "reward_result.json"))
	payload, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, payload, 0o644); err != nil {
		return err
	}
	if write != nil {
		write(RenderMarkdown(result, outPath))
	}
	return nil
}

// RunRewardPackCLI RewardPack 批处理入口（rewardpack.py:111-179 main_async 的
// Go 等价；并发 asyncio.gather → 顺序执行，语义等价 D-22.10a-3 语境）。
func RunRewardPackCLI(ctx context.Context, args map[string]string, write func(string), runner EvidenceRunner) error {
	packRoot, out := args["pack"], args["out"]
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	config, err := LoadConfig(args["config"])
	if err != nil {
		return err
	}
	// 读取已完成的评分结果，避免重复评分。
	resultsPath := filepath.Join(out, "results.jsonl")
	rows := []map[string]any{}
	seen := map[string]bool{}
	if data, err := os.ReadFile(resultsPath); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var row map[string]any
			if json.Unmarshal([]byte(line), &row) == nil && row["total"] != nil {
				rows = append(rows, row)
				seen[fmt.Sprintf("%s|%s|%s", stringOf(row["task"]), stringOf(row["round"]), stringOf(row["arm"]))] = true
			}
		}
	}
	casesData, err := os.ReadFile(filepath.Join(packRoot, "cases.json"))
	if err != nil {
		return err
	}
	var casesDoc struct {
		Cases []struct {
			Task          string `json:"task"`
			Benchmark     string `json:"benchmark"`
			FeaturedRound string `json:"featured_round"`
			Rounds        []any  `json:"rounds"`
		} `json:"cases"`
	}
	if json.Unmarshal(casesData, &casesDoc) != nil {
		return fmt.Errorf("invalid cases.json")
	}
	type job struct {
		caseRow struct {
			Task      string
			Benchmark string
		}
		rnd  map[string]any
		arm  string
		refs map[string]string
	}
	// 展开用例与轮次，生成待评分的任务清单（跳过已完成项）。
	jobs := []job{}
	for _, c := range casesDoc.Cases {
		refs := RewardPackReferences(packRoot, c.Benchmark, c.Task)
		for _, rawRnd := range c.Rounds {
			rnd, _ := rawRnd.(map[string]any)
			if rnd == nil {
				continue
			}
			if args["rounds"] == "featured" && stringOf(rnd["round"]) != c.FeaturedRound {
				continue
			}
			for _, arm := range []string{"A", "B"} {
				if !seen[fmt.Sprintf("%s|%s|%s", c.Task, stringOf(rnd["round"]), arm)] {
					jobs = append(jobs, job{struct {
						Task      string
						Benchmark string
					}{c.Task, c.Benchmark}, rnd, arm, refs})
				}
			}
		}
	}
	if limit := intOf(args["limit"]); limit > 0 && limit < len(jobs) {
		jobs = jobs[:limit]
	}
	if write != nil {
		write(fmt.Sprintf("%d candidate(s) to score, %d already done", len(jobs), len(rows)))
	}
	criteriaDir := filepath.Join(out, "criteria")
	_ = os.MkdirAll(criteriaDir, 0o755)
	criteriaCache := map[string][]map[string]any{}
	var criteriaMu sync.Mutex
	criteriaFor := func(rnd map[string]any) ([]map[string]any, error) {
		key := fmt.Sprintf("%s_r%s.json", stringOf(rnd["task"]), stringOf(rnd["round"]))
		path := filepath.Join(criteriaDir, key)
		if data, err := os.ReadFile(path); err == nil {
			var saved []map[string]any
			if json.Unmarshal(data, &saved) == nil {
				return saved, nil
			}
		}
		criteriaMu.Lock()
		if cached, ok := criteriaCache[key]; ok {
			criteriaMu.Unlock()
			return cached, nil
		}
		criteriaMu.Unlock()
		written, err := WriteCriteria(ctx, stringOf(rnd["task_prompt"]), config, nil, "", nil, false, false)
		if err != nil {
			return nil, err
		}
		criteriaMu.Lock()
		criteriaCache[key] = written
		criteriaMu.Unlock()
		payload, _ := json.MarshalIndent(written, "", "  ")
		_ = os.WriteFile(path, payload, 0o644)
		return written, nil
	}
	var rowsMu sync.Mutex
	appendRow := func(row map[string]any) {
		rowsMu.Lock()
		defer rowsMu.Unlock()
		rows = append(rows, row)
		payload, _ := json.Marshal(row)
		f, err := os.OpenFile(resultsPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			defer func() { _ = f.Close() }()
			_, _ = f.Write(append(payload, '\n'))
		}
	}
	// 对每个候选交付物进行评分，并逐条追加结果。
	started := time.Now()
	for _, job := range jobs {
		arm, _ := job.rnd["arms"].(map[string]any)[job.arm].(map[string]any)
		deliverable, reply := RewardPackCandidate(arm)
		row := map[string]any{"task": job.caseRow.Task, "benchmark": job.caseRow.Benchmark,
			"round": job.rnd["round"], "arm": job.arm,
			"official": job.rnd[strings.ToLower(job.arm)+"_score"]}
		criteria, err := criteriaFor(job.rnd)
		if err != nil {
			row["total"], row["error"] = nil, Clip("Error: "+err.Error(), 300)
		} else {
			options := &RewardOptions{TxtResponse: reply, Criteria: criteria}
			report, reportErr := TextReward(ctx, stringOf(job.rnd["task_prompt"]), deliverable, config, options, runner, job.refs)
			if reportErr != nil {
				row["total"], row["error"] = nil, Clip("Error: "+reportErr.Error(), 300)
			} else {
				total := report["total"].(map[string]any)
				row["total"], row["report"] = total["score"], report
			}
		}
		appendRow(row)
		if write != nil {
			line := fmt.Sprintf("[%5.0fs] %s r%s %s: ours %v official %v",
				time.Since(started).Seconds(), job.caseRow.Task, stringOf(job.rnd["round"]), job.arm,
				row["total"], row["official"])
			if row["error"] != nil {
				line += " ERROR " + fmt.Sprint(row["error"])
			}
			write(line)
		}
	}
	// 汇总所有评分结果并写入 summary.json。
	summary := RewardPackSummary(rows)
	payload, _ := json.MarshalIndent(summary, "", "  ")
	if err := os.WriteFile(filepath.Join(out, "summary.json"), payload, 0o644); err != nil {
		return err
	}
	if write != nil {
		write(decodeUTF8Replace(payload))
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// meanFloat 均值。
func meanFloat(values []float64) float64 {
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

// meanOrNil 均值或 nil（Python mean 的 None 语义）。
func meanOrNil(values []float64) any {
	if len(values) == 0 {
		return nil
	}
	return math.Round(meanFloat(values)*10) / 10
}

// nanOrNil 把 NaN 转成空值。
func nanOrNil(value float64) any {
	if math.IsNaN(value) {
		return nil
	}
	return value
}

// maxFloatSlice 取大。
func maxFloatSlice(values []float64) float64 {
	max := values[0]
	for _, v := range values[1:] {
		if v > max {
			max = v
		}
	}
	return max
}
