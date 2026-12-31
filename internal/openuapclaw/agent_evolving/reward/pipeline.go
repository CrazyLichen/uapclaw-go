package reward

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

// InputsInline 输入材料总长超过此值时以索引呈现（pipeline.py:20）。
const InputsInline = 30000

// startLabels 启动作品的控件文案（pipeline.py:128；不是页面第一个按钮）。
var startLabels = []string{"开始", "Start", "START", "start", "Play", "PLAY", "play", "进入", "Begin", "Go"}

// DefaultWalkNote 默认浏览说明（pipeline.py:133-134）。
const DefaultWalkNote = "default walk, run before the evidence agent: press the start control and Space, close-up, then " +
	"7 times the right arrow and one screen down, with a screenshot after each"

// FeedbackSources 意见来源归一（pipeline.py:272）。
var FeedbackSources = map[string]string{"user_note": "feedback", "feedback": "feedback", "process_signal": "process_signal"}

// MaxFeedbackClaims 反馈子项上限（pipeline.py:273）。
const MaxFeedbackClaims = 6

// Warning 取证 agent 的告警前缀（pipeline.py:510）。
const Warning = WarningPrefix

// ──────────────────────────── 全局变量 ────────────────────────────

// visualNameRe 维度名中"只关于画面"的词（pipeline.py:205-206 VISUAL_NAME）。
var visualNameRe = regexp.MustCompile(`(?i)视觉|画面|美术|外观|造型|画风|观感|美观|\b(?:visual|looks?|art|artwork|graphics?|appearance)\b`)

// mixedVisualNameRe 交互/数据类词（画面维度只凭截图，这些维度还关乎行为）
// （pipeline.py:206 MIXED_VISUAL_NAME）。
var mixedVisualNameRe = regexp.MustCompile(`(?i)交互|操作|流程|手感|数据|行为|\b(?:interaction|controls?|flow|feel|data|behaviou?r)\b`)

// visualTaskRe 任务描述中的"看得见的作品"（pipeline.py:207 VISUAL_TASK）。
var visualTaskRe = regexp.MustCompile(`(?i)游戏|画面|页面|网页|海报|图表|界面|动画|插画|绘本|图画书|漫画|幻灯片|小程序|game|web ?page|poster|chart|\bui\b|website|animation|illustration|landing|picture ?book|storybook|comic|slides`)

// judgeNamedRe 判定者不该出现在 claim 里（pipeline.py:209 JUDGE_NAMED）。
var judgeNamedRe = regexp.MustCompile(`(?i)美术总监|艺术总监|art director`)

// lookClaim "画面达到同类已发布作品水准" 的标准挑战项（pipeline.py:210-211）。
var lookClaim = map[string]string{
	"zh": "整体画面达到同类已发布作品的水准，没有业余感。",
	"en": "The look matches published work of this kind; nothing looks amateur.",
}

// startButton 启动控件选择器（pipeline.py:129-130；playwright has-text 语法 →
// JS 文本匹配等价，偏差随 D-22.10a-1 登记）。
var startButton = ""

// init 初始化本包的查找表与默认值。
func init() {
	selectors := []string{}
	for _, t := range startLabels {
		selectors = append(selectors, `button:hasText("`+t+`")`)
	}
	selectors = append(selectors, "#startBtn", "#start", ".start", `[data-action=start]`)
	startButton = strings.Join(selectors, ", ")
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Ask 答案决定分数的模型调用（出题/判定）：失败即终止并带原因，绝不编造分数
// （pipeline.py:23-30）。
func Ask(ctx context.Context, model *Model, prompt, content, stage string, images []ImagePart) (map[string]any, error) {
	answer, err := model.JSON(ctx, prompt, content, images)
	if err != nil {
		return nil, &EvidenceError{Message: fmt.Sprintf("%s failed: %v", stage, err)}
	}
	return answer, nil
}

// Optional 分数不依赖的模型调用（意见落位/摘要）：失败成为 warning 而非失败运行
// （pipeline.py:33-42）。
func Optional(ctx context.Context, model *Model, prompt, content, stage string, options *RewardOptions) map[string]any {
	answer, err := model.JSON(ctx, prompt, content, nil)
	if err != nil {
		if options.Log != nil {
			options.Log(fmt.Sprintf("%s failed: %s", stage, Clip(err.Error(), 200)))
		}
		options.Warnings = append(options.Warnings, fmt.Sprintf("%s没有完成，本次评测未使用这一步。", stage))
		return map[string]any{}
	}
	return answer
}

// InputsIndex 输入材料的索引行（pipeline.py:45-48）。
func InputsIndex(references map[string]string) []any {
	names := make([]string, 0, len(references))
	for name := range references {
		names = append(names, name)
	}
	sort.Strings(names)
	out := []any{}
	for _, name := range names {
		text := references[name]
		out = append(out, map[string]any{
			"path":  InputsDir + "/" + name,
			"chars": len([]rune(text)),
			"head":  Clip(runeCut(text, 300), 300),
		})
	}
	return out
}

// TextEvidence 交给判定者的文本证据（pipeline.py:51-65）。
func TextEvidence(task string, deliverable map[string]string, response string, references map[string]string) map[string]any {
	totalChars := 0
	for _, text := range references {
		totalChars += len([]rune(text))
	}
	shown := "(not provided)"
	if len(references) > 0 {
		if totalChars <= InputsInline {
			shown = Bundle(references, EvidenceLimit)
		} else { // 太长不整显：判定者看检查引用了什么，外加这份索引
			index, _ := json.Marshal(map[string]any{
				"note":         "inputs too long to show in full; the checks quote what they found in them",
				"inputs_index": InputsIndex(references)})
			shown = decodeUTF8Replace(index)
		}
	}
	reply := response
	if reply == "" {
		reply = "(none)"
	}
	return map[string]any{
		"task":        task,
		"deliverable": orElse(bundleOf(deliverable), "(no deliverable files)"),
		"final_reply": Clip(reply, FileLimit),
		"references":  shown,
	}
}

// EvaluateTerminal 从证据判定一个维度（pipeline.py:68-99）。
func EvaluateTerminal(ctx context.Context, criterion map[string]any, runCtx map[string]any, judge *Model, gathered EvidenceFor, log func(string)) map[string]any {
	name := stringOf(criterion["id"])
	evidence := gathered.Facts
	images := gathered.Images
	seeing := true
	if v, ok := runCtx["judge_seeing"].(bool); ok {
		seeing = v
	}
	visual := stringOf(criterion["kind"]) == "visual"
	if visual {
		if v, ok := runCtx["art_seeing"].(bool); ok {
			seeing = v
		}
	}
	if visual && seeing && len(images) == 0 {
		images = DefaultScreenshots(ctx, stringOf(runCtx["root"]), log) // 画面凭眼睛判，必须要有图
	}
	shownImages := images
	if !seeing {
		shownImages = nil
	}
	if log != nil {
		log(fmt.Sprintf("%s: judging (%d screenshot(s))", name, len(shownImages)))
	}
	if visual && len(shownImages) == 0 { // 画面不从代码判：没图就不打分（原因保留）
		result := ToResult(criterion, map[string]any{"claims": []any{}}, toEvidenceAny(evidence))
		if seeing {
			result["unscored"] = "no_screenshots"
		} else {
			result["unscored"] = "blind"
		}
		return result
	}
	evidenceMap, _ := runCtx["evidence"].(map[string]any)
	if visual { // 只凭眼睛判：代码只会告诉判定者"画了什么"，不是"看起来怎样"
		art := judge
		if a, ok := runCtx["art_judge"].(*Model); ok && a != nil {
			art = a
		}
		payload, _ := json.Marshal(map[string]any{"task": evidenceMap["task"], "criterion": criterion})
		verdict, err := Ask(ctx, art, ArtJudgePrompt, decodeUTF8Replace(payload), name+": art judge", shotsToImageParts(shownImages))
		if err != nil {
			return judgeFailedResult(criterion, evidence, err)
		}
		verdict = CapByCritique(criterion, verdict)
		result := ToResult(criterion, verdict, toEvidenceAny(evidence))
		result["critique"] = orEmptyList(verdict["critique"])
		return result
	}
	prompt := JudgePrompt
	if !seeing {
		prompt += BlindNote
	}
	payload, _ := json.Marshal(map[string]any{
		"task": evidenceMap["task"], "criterion": criterion, "checks": toAnyMaps(evidence),
		"workspace": evidenceMap["deliverable"], "final_reply": evidenceMap["final_reply"],
		"inputs": evidenceMap["references"]})
	verdict, err := Ask(ctx, judge, prompt, decodeUTF8Replace(payload), name+": judge", shotsToImageParts(shownImages))
	if err != nil {
		return judgeFailedResult(criterion, evidence, err)
	}
	return ToResult(criterion, verdict, toEvidenceAny(evidence))
}

// CapByCritique major 画面缺陷只封顶它真正相关的画面挑战项（pipeline.py:102-120）。
func CapByCritique(criterion map[string]any, verdict map[string]any) map[string]any {
	var majors []map[string]any
	for _, raw := range anyItems(verdict["critique"]) {
		if item, ok := raw.(map[string]any); ok && stringOf(item["severity"]) == "major" {
			majors = append(majors, item)
		}
	}
	if len(majors) == 0 {
		return verdict
	}
	levels := []string{}
	for _, raw := range anyItems(criterion["claims"]) {
		claim, _ := raw.(map[string]any)
		level := "floor"
		if claim != nil && stringOf(claim["level"]) != "" {
			level = stringOf(claim["level"])
		}
		levels = append(levels, level)
	}
	affected := map[int]map[string]any{}
	for i := len(majors) - 1; i >= 0; i-- { // 多个缺陷指向同一 claim 时早者胜
		for _, raw := range anyItems(majors[i]["claims"]) {
			index := intOf(raw)
			if index >= 0 && index < len(levels) {
				affected[index] = majors[i]
			}
		}
	}
	for _, raw := range anyItems(verdict["claims"]) {
		row, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		index := intOf(row["index"])
		if _, hit := affected[index]; !hit || index >= len(levels) {
			continue
		}
		if levels[index] == "challenge" && stringOf(row["status"]) == "met" {
			row["status"] = "partial"
			row["reason"] = strings.TrimSpace(stringOf(row["reason"]) +
				fmt.Sprintf("（主要问题：%s）", stringOf(affected[index]["issue"])))
		}
	}
	return verdict
}

// DefaultWalk 作品的默认浏览（pipeline.py:137-165）：页面 → 启动控件+Space+特写，
// 再 7 次"右方向键+下滚一屏"各截一图；无页面 → 交付图片直接读。返回 (check,
// facts, shots)；没东西可看或跑不了返回 ok=false。
func DefaultWalk(ctx context.Context, root string, log func(string), errors *[]string) (map[string]any, map[string]any, [][2]string, bool) {
	pages, pictures := walkInventory(root)
	if len(pages) > 0 {
		check, facts, shots, ok := WalkPage(ctx, root, pages[0], log, errors)
		if ok || len(pictures) == 0 {
			return check, facts, shots, ok
		}
		if log != nil {
			log("the page could not be opened; looking at the delivered pictures instead")
		}
	}
	if len(pictures) == 0 {
		return nil, nil, nil, false
	}
	views := ImageViews(pictures, 16)
	if len(views) == 0 {
		if errors != nil {
			*errors = append(*errors, "none of the delivered picture files could be read as a picture")
		}
		return nil, nil, nil, false
	}
	shots := [][2]string{}
	for _, view := range views {
		shots = append(shots, [2]string{"delivered picture " + view[0], view[1]})
	}
	note := "default view, run before the evidence agent: the delivered pictures, each shown whole"
	names := []string{}
	for _, p := range pictures {
		rel, _ := filepath.Rel(root, p)
		names = append(names, filepath.ToSlash(rel))
	}
	sort.Slice(names, func(i, j int) bool { return naturalLess(naturalKey(names[i]), naturalKey(names[j])) })
	return map[string]any{"tool": "read", "pictures": anySliceOf(names), "note": note},
		map[string]any{"tool": "read", "note": note, "pictures": anySliceOf(names)}, shots, true
}

// WalkPage 浏览器里走一个页面（pipeline.py:168-186）；跑不了返回 ok=false。
func WalkPage(ctx context.Context, root, pagePath string, log func(string), errors *[]string) (map[string]any, map[string]any, [][2]string, bool) {
	page, _ := filepath.Rel(root, pagePath)
	page = filepath.ToSlash(page)
	oneFlip := []map[string]any{
		{"type": "key", "key": "ArrowRight"}, {"type": "scroll", "pages": float64(1)}, {"type": "wait", "ms": float64(500)}}
	actions := []any{
		map[string]any{"type": "click", "selector": startButton}, map[string]any{"type": "wait", "ms": float64(600)},
		map[string]any{"type": "key", "key": "Space"}, map[string]any{"type": "wait", "ms": float64(900)},
		map[string]any{"type": "closeup", "selector": "canvas, body", "region": []any{0, 0.3, 0.5, 0.7}}}
	for i := 0; i < 7; i++ {
		for _, step := range oneFlip {
			actions = append(actions, step)
		}
	}
	snapshots := []any{float64(3)}
	for i := 0; i < 7; i++ { // 后续视图：翻页/幻灯/游戏时刻
		snapshots = append(snapshots, float64(7+3*i))
	}
	experiment := map[string]any{"note": DefaultWalkNote, "actions": actions, "snapshots": snapshots}
	walkCtx, cancel := context.WithTimeout(ctx, BrowserCheckSeconds*1e9*1/1)
	defer cancel()
	result, shots, stuck, err := runExperiment(pagePath, experiment, walkCtx)
	_ = stuck
	if err != nil {
		if log != nil {
			log(fmt.Sprintf("default screenshots failed: %s", Clip(err.Error(), 200)))
		}
		if errors != nil {
			*errors = append(*errors, Clip("Error: "+err.Error(), 300))
		}
		return nil, nil, nil, false
	}
	full := map[string]any{"tool": "browser", "page": page}
	for k, v := range experiment {
		full[k] = v
	}
	check := map[string]any{"tool": "browser", "page": page}
	for k, v := range experiment {
		check[k] = v
	}
	labelled := [][2]string{}
	for _, shot := range shots {
		labelled = append(labelled, [2]string{"default view, " + shot[0], shot[1]})
	}
	return check, mergeMaps(full, result), labelled, true
}

// DefaultScreenshots 画面维度检查没截图时的默认浏览兜底（pipeline.py:189-192）。
func DefaultScreenshots(ctx context.Context, root string, log func(string)) [][2]string {
	_, _, shots, ok := DefaultWalk(ctx, root, log, nil)
	if !ok {
		return nil
	}
	return shots
}

// VisualCriterion 标准画面质量维度（pipeline.py:212-232）。
func VisualCriterion(chinese bool) map[string]any {
	if chinese {
		return map[string]any{"id": "visual", "scope": "terminal", "kind": "visual", "name": "画面质量",
			"goal": "主体和整体画面看起来像已发布的同类成品。", "claims": []any{
				map[string]any{"text": "主体（角色、产品或图表）一眼就能认出来。", "level": "floor"},
				map[string]any{"text": "画面风格符合任务主题。", "level": "floor"},
				map[string]any{"text": "主体按所选画风造型到位：一眼可读，比例和简化符合该画风，没有错位、穿插或被截断。", "level": "challenge"},
				map[string]any{"text": "构图服务于作品用途，主体大小、位置和留白符合同类已发布作品的惯例。", "level": "challenge"},
				map[string]any{"text": "画风统一，配色和谐。", "level": "challenge"},
				map[string]any{"text": (lookClaim["zh"]), "level": "challenge"}}}
	}
	subjectClaim := "The main subject is well built for its art style: a readable silhouette, " +
		"proportions true to that style, nothing misplaced, tangled or cut off."
	compositionClaim := "The composition serves the work's purpose; size, placement and space " +
		"follow the conventions of published work of its genre."
	return map[string]any{"id": "visual", "scope": "terminal", "kind": "visual", "name": "Visual quality",
		"goal": "The main subject and the whole view look like published work of this kind.", "claims": []any{
			map[string]any{"text": "The main subject (a character, product or chart) is recognisable at a glance.", "level": "floor"},
			map[string]any{"text": "The look fits the Task's theme.", "level": "floor"},
			map[string]any{"text": subjectClaim, "level": "challenge"},
			map[string]any{"text": compositionClaim, "level": "challenge"},
			map[string]any{"text": "One consistent art style and a harmonious palette.", "level": "challenge"},
			map[string]any{"text": (lookClaim["en"]), "level": "challenge"}}}
}

// EnsureVisual 画面凭眼睛判：任务看得见/维度名带画面 → kind=visual 并补标准
// claim；两处都不支持画面的 visual 维度摘掉 kind（pipeline.py:229-255）。
func EnsureVisual(criteria []map[string]any, task string, chinese bool) []map[string]any {
	lookedAt := visualTaskRe.MatchString(task)
	found := false
	for _, c := range criteria {
		if stringOf(c["scope"]) != "terminal" {
			continue
		}
		title := stringOf(c["id"]) + " " + stringOf(c["name"])
		named := visualNameRe.MatchString(title) && !mixedVisualNameRe.MatchString(title)
		if stringOf(c["kind"]) == "visual" && !named && !lookedAt {
			delete(c, "kind")
		}
		if stringOf(c["kind"]) == "visual" || named {
			c["kind"] = "visual"
			found = true
			claim := lookClaim["en"]
			if chinese {
				claim = lookClaim["zh"]
			}
			claims := anyItems(c["claims"])
			kept := []any{}
			for _, raw := range claims {
				x, _ := raw.(map[string]any)
				if x == nil {
					continue
				}
				if judgeNamedRe.MatchString(stringOf(x["text"])) {
					x["text"] = claim
				}
				kept = append(kept, x)
			}
			hasClaim := false
			for _, raw := range kept {
				if x, _ := raw.(map[string]any); x != nil && stringOf(x["text"]) == claim {
					hasClaim = true
					break
				}
			}
			if !hasClaim {
				kept = append(kept, map[string]any{"text": claim, "level": "challenge"})
			}
			c["claims"] = kept
		}
	}
	if !found && lookedAt {
		criteria = append(criteria, VisualCriterion(chinese))
	}
	return criteria
}

// EarlierRubric 同任务更早结果的评分标准面（pipeline.py:258-269）。
func EarlierRubric(result map[string]any) []any {
	items := map[string][]any{}
	for _, raw := range anyItems(result["sub_category_items"]) {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		level := "floor"
		if stringOf(item["type"]) == "proactive_challenge" {
			level = "challenge"
		}
		cid := stringOf(item["category_id"])
		items[cid] = append(items[cid], map[string]any{
			"text": stringOf(item["rubric"]), "level": level, "status": stringOf(item["status"])})
	}
	out := []any{}
	for _, raw := range anyItems(result["categories"]) {
		c, _ := raw.(map[string]any)
		if c == nil {
			continue
		}
		claims := items[stringOf(c["category_id"])]
		if claims == nil {
			claims = []any{}
		}
		out = append(out, map[string]any{
			"name": stringOf(c["category_name"]), "goal": stringOf(c["rubric"]), "claims": claims})
	}
	return out
}

// FeedbackInputs 给出的意见与过程信号（去空白；都空返回空表）（pipeline.py:276-279）。
func FeedbackInputs(options *RewardOptions) map[string]string {
	found := map[string]string{
		"user_note":      strings.TrimSpace(options.UserNote),
		"process_signal": strings.TrimSpace(options.ProcessSignal),
	}
	for k, v := range found {
		if v == "" {
			delete(found, k)
		}
	}
	return found
}

// WriteCriteria 仅从任务（加评测知识/更早结果）出题（pipeline.py:282-329）。
// 无文本的 claim 丢弃；未知 level 记 floor；重复 id 加后缀。withFeedback 时
// 用户意见与过程信号在同一调用里落位（带 source，至多 6 条）。
func WriteCriteria(ctx context.Context, task string, config map[string]any, options *RewardOptions, knowledge string, producer *Model, withFeedback bool, chinese bool) ([]map[string]any, error) {
	if options == nil {
		options = &RewardOptions{}
	}
	options = options.ForRun()
	if producer == nil {
		var err error
		producer, err = modelFromRoute(config["producer"])
		if err != nil {
			return nil, err
		}
	}
	if options.Log != nil {
		options.Log("writing criteria from the task")
	}
	content := task
	if knowledge != "" {
		content = task + "\n\n---\nDomain knowledge (use what fits this Task; it is not a template):\n" + knowledge
	}
	if options.PreviousResult != nil {
		earlier, _ := json.Marshal(EarlierRubric(options.PreviousResult))
		content += "\n\n---\nEarlier evaluation of this Task (its criteria and how the work did):\n" + decodeUTF8Replace(earlier)
	}
	var feedback map[string]string
	if withFeedback {
		feedback = FeedbackInputs(options)
	}
	budget := 3
	if b, ok := config["criteria_budget"]; ok {
		budget = intOf(b)
	}
	prompt := CriteriaPrompt(budget)
	if len(feedback) > 0 {
		payload, _ := json.Marshal(feedback)
		content += "\n\n---\nFeedback:\n" + decodeUTF8Replace(payload)
		prompt += CriteriaFeedback
	}
	allowed := []string{}
	for _, key := range []string{"user_note", "process_signal"} {
		if _, ok := feedback[key]; ok {
			allowed = append(allowed, FeedbackSources[key])
		}
	}
	drafted, err := Ask(ctx, producer, prompt, content, "criteria", nil)
	if err != nil {
		return nil, err
	}
	criteria := []map[string]any{}
	ids := map[string]bool{}
	placed := 0
	for n, raw := range anyItems(drafted["criteria"]) {
		c, _ := raw.(map[string]any)
		if c == nil {
			continue
		}
		claims := []any{}
		for _, rawClaim := range anyItems(c["claims"]) {
			x, _ := rawClaim.(map[string]any)
			if x == nil || strings.TrimSpace(stringOf(x["text"])) == "" {
				continue
			}
			claim := map[string]any{}
			for k, v := range x {
				if k != "source" {
					claim[k] = v
				}
			}
			if len(allowed) > 0 && stringOf(x["source"]) != "" {
				if placed >= MaxFeedbackClaims {
					continue
				}
				placed++
				source := FeedbackSources[stringOf(x["source"])]
				if !contains(allowed, source) {
					source = allowed[0]
				}
				claim["level"], claim["source"] = "floor", source
				claims = append(claims, claim)
			} else {
				level := "floor"
				if stringOf(x["level"]) == "challenge" {
					level = "challenge"
				}
				claim["level"] = level
				claims = append(claims, claim)
			}
		}
		if len(claims) == 0 || (stringOf(c["scope"]) != "" && stringOf(c["scope"]) != "terminal") {
			continue
		}
		cid := strings.TrimSpace(stringOf(c["id"]))
		if cid == "" {
			cid = "c" + itoa(n+1)
		}
		if ids[cid] {
			cid = fmt.Sprintf("%s-%d", cid, n+1)
		}
		ids[cid] = true
		entry := map[string]any{}
		for k, v := range c {
			entry[k] = v
		}
		entry["id"], entry["scope"], entry["claims"] = cid, "terminal", claims
		criteria = append(criteria, entry)
	}
	if len(criteria) == 0 {
		draftedJSON, _ := json.Marshal(drafted)
		return nil, &EvidenceError{Message: "No criteria were written: " + Clip(decodeUTF8Replace(draftedJSON), 300)}
	}
	return EnsureVisual(criteria, task, chinese), nil
}

// FeedbackClaims 用户意见与过程信号写进既有评分标准（pipeline.py:334-354）。
func FeedbackClaims(ctx context.Context, task string, criteria []map[string]any, config map[string]any, options *RewardOptions, producer *Model) []map[string]any {
	userNote, processSignal := strings.TrimSpace(options.UserNote), strings.TrimSpace(options.ProcessSignal)
	if userNote == "" && processSignal == "" {
		return nil
	}
	if producer == nil {
		var err error
		producer, err = modelFromRoute(config["producer"])
		if err != nil {
			return nil
		}
	}
	rubric := []any{}
	for _, c := range criteria {
		entry := map[string]any{"id": stringOf(c["id"]), "name": stringOf(c["name"]), "goal": stringOf(c["goal"])}
		if stringOf(c["kind"]) == "visual" {
			entry["kind"] = "visual"
		}
		texts := []any{}
		for _, raw := range anyItems(c["claims"]) {
			if x, _ := raw.(map[string]any); x != nil {
				texts = append(texts, stringOf(x["text"]))
			}
		}
		entry["claims"] = texts
		rubric = append(rubric, entry)
	}
	payloadInput := map[string]any{"task": task}
	if userNote != "" {
		payloadInput["user_note"] = userNote
	}
	if processSignal != "" {
		payloadInput["process_signal"] = processSignal
	}
	payloadInput["criteria"] = rubric
	payload, _ := json.Marshal(payloadInput)
	found := Optional(ctx, producer, FeedbackPrompt, decodeUTF8Replace(payload), "把用户意见和过程信号写进评分标准", options)
	sources := []string{}
	if userNote != "" {
		sources = append(sources, "user_note")
	}
	if processSignal != "" {
		sources = append(sources, "process_signal")
	}
	out := []map[string]any{}
	claims := anyItems(found["claims"])
	if len(claims) > 6 {
		claims = claims[:6]
	}
	for _, raw := range claims {
		row, ok := raw.(map[string]any)
		if !ok || strings.TrimSpace(stringOf(row["text"])) == "" {
			continue
		}
		from := stringOf(row["from"])
		if !contains(sources, from) {
			from = sources[0]
		}
		out = append(out, map[string]any{"criterion": row["criterion"],
			"text": strings.TrimSpace(stringOf(row["text"])), "from": from})
	}
	return out
}

// FallbackCriterion 模型没指名维度时检查的归宿：quality 维度，否则最后一个
// 非画面维度（pipeline.py:357-362）。
func FallbackCriterion(criteria []map[string]any) map[string]any {
	seenInRuns := []map[string]any{}
	for _, c := range criteria {
		if stringOf(c["kind"]) != "visual" {
			seenInRuns = append(seenInRuns, c)
		}
	}
	if len(seenInRuns) == 0 { // 绝不丢意见
		seenInRuns = criteria
	}
	if len(seenInRuns) == 0 {
		return nil
	}
	for _, c := range seenInRuns {
		if stringOf(c["id"]) == "quality" {
			return c
		}
	}
	return seenInRuns[len(seenInRuns)-1]
}

// MergeFeedback 意见/过程信号检查作为基础项并入既有维度；不加维度
// （pipeline.py:365-376）。
func MergeFeedback(criteria []map[string]any, claims []map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, c := range criteria {
		entry := map[string]any{}
		for k, v := range c {
			entry[k] = v
		}
		entry["claims"] = append([]any{}, anyItems(c["claims"])...)
		out = append(out, entry)
	}
	byID := map[string]map[string]any{}
	for _, c := range out {
		byID[stringOf(c["id"])] = c
	}
	for _, claim := range claims {
		target := byID[stringOf(claim["criterion"])]
		if target == nil {
			target = FallbackCriterion(out)
		}
		if target == nil {
			continue
		}
		dup := false
		for _, raw := range anyItems(target["claims"]) {
			if x, _ := raw.(map[string]any); x != nil && stringOf(x["text"]) == stringOf(claim["text"]) {
				dup = true
				break
			}
		}
		if !dup {
			source := "feedback"
			if stringOf(claim["from"]) == "process_signal" {
				source = "process_signal"
			}
			target["claims"] = append(anyItems(target["claims"]),
				map[string]any{"text": stringOf(claim["text"]), "level": "floor", "source": source})
		}
	}
	return out
}

// LoadRubric 本会话保留的评分标准；文件不存在返回 ok=false（pipeline.py:379-389）。
func LoadRubric(path string) (map[string]any, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, &EvidenceError{Message: fmt.Sprintf("cannot read kept rubric %s: %v", path, err)}
	}
	var parsed map[string]any
	if json.Unmarshal(data, &parsed) != nil {
		return nil, false, &EvidenceError{Message: fmt.Sprintf("cannot read kept rubric %s: invalid JSON", path)}
	}
	criteria, ok := parsed["criteria"].([]any)
	if !ok || len(criteria) == 0 {
		return nil, false, &EvidenceError{Message: fmt.Sprintf("kept rubric %s has no criteria list", path)}
	}
	return parsed, true, nil
}

// SaveRubric 保留标准（含已并入的反馈检查）给后续轮次（pipeline.py:392-396）。
func SaveRubric(path string, criteria []map[string]any) error {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	payload, _ := json.MarshalIndent(map[string]any{"criteria": criteria}, "", "  ")
	return os.WriteFile(path, payload, 0o644)
}

// ArchiveRubric 把保留的标准挪开（reward_rubric.1.json…）；无可挪返回空
// （pipeline.py:399-411）。
func ArchiveRubric(path string) string {
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	n := 1
	for {
		candidate := fmt.Sprintf("%s.%d%s", strings.TrimSuffix(path, filepath.Ext(path)), n, filepath.Ext(path))
		if _, err := os.Stat(candidate); err != nil {
			_ = os.Rename(path, candidate)
			return candidate
		}
		n++
	}
}

// OverallSummary 总评：纯代码拼装（不调模型复述判定者）（pipeline.py:414-435）。
func OverallSummary(task string, results []map[string]any, chinese bool) string {
	scored := []map[string]any{}
	for _, r := range results {
		if _, ok := r["score"].(int); ok {
			scored = append(scored, r)
		}
	}
	if len(scored) == 0 {
		return ""
	}
	best, worst := scored[0], scored[0]
	for _, r := range scored {
		if intOf(r["score"]) > intOf(best["score"]) {
			best = r
		}
		if intOf(r["score"]) < intOf(worst["score"]) {
			worst = r
		}
	}
	top := orElse(stringOf(best["name"]), stringOf(best["id"]))
	low := orElse(stringOf(worst["name"]), stringOf(worst["id"]))
	var head string
	bestScore, worstScore := intOf(best["score"]), intOf(worst["score"])
	switch {
	case len(scored) == 1:
		if chinese {
			head = fmt.Sprintf("「%s」得分 %d", top, bestScore)
		} else {
			head = fmt.Sprintf("%s scored %d", top, bestScore)
		}
	case bestScore == worstScore:
		if chinese {
			head = fmt.Sprintf("各维度得分均为 %d", bestScore)
		} else {
			head = fmt.Sprintf("Every category scored %d", bestScore)
		}
	case chinese:
		head = fmt.Sprintf("最强的是「%s」（%d），最弱的是「%s」（%d）", top, bestScore, low, worstScore)
	default:
		head = fmt.Sprintf("Strongest: %s (%d); weakest: %s (%d)", top, bestScore, low, worstScore)
	}
	comment := strings.TrimSpace(stringOf(worst["summary"]))
	if comment == "" {
		if chinese {
			return head + "。"
		}
		return head + "."
	}
	if chinese {
		return head + "：" + comment
	}
	return head + ": " + comment
}

// RubricFor 本轮的评分标准、命中的评测知识与文本（pipeline.py:453-485）。
func RubricFor(ctx context.Context, task string, config map[string]any, options *RewardOptions, producer *Model, chinese bool, log func(string)) ([]map[string]any, []Guide, string, error) {
	var criteria []map[string]any
	var chosen []Guide
	var knowledge string
	if len(options.Criteria) > 0 {
		criteria = options.Criteria
	} else {
		var err error
		chosen, err = GuidesForTask(task, config, producer, log, &options.Warnings, chinese)
		if err != nil {
			return nil, nil, "", err
		}
		knowledge = AsText(chosen)
		if len(chosen) > 0 && log != nil {
			names := []string{}
			for _, g := range chosen {
				names = append(names, g.Name)
			}
			log("domain knowledge: " + strings.Join(names, ", "))
		}
		kept, hasKept, err := loadRubricFor(options)
		if err != nil {
			return nil, nil, "", err
		}
		placed := []map[string]any{}
		if hasKept {
			if log != nil {
				log("reusing the kept rubric")
			}
			keptCriteria := []map[string]any{}
			for _, raw := range anyItems(kept["criteria"]) {
				if c, _ := raw.(map[string]any); c != nil && (stringOf(c["scope"]) == "" || stringOf(c["scope"]) == "terminal") {
					entry := map[string]any{}
					for k, v := range c {
						entry[k] = v
					}
					entry["scope"] = "terminal"
					keptCriteria = append(keptCriteria, entry)
				}
			}
			criteria = EnsureVisual(keptCriteria, task, chinese)
			placed = FeedbackClaims(ctx, task, criteria, config, options, producer)
			if len(placed) > 0 {
				criteria = MergeFeedback(criteria, placed)
			}
		} else {
			progress := progressCurrentOf(options)
			progress.Stage("criteria", 0, "")
			var err error
			criteria, err = WriteCriteria(ctx, task, config, options, knowledge, producer, true, chinese)
			if err != nil {
				return nil, nil, "", err
			}
			for _, c := range criteria {
				for _, rawClaim := range anyItems(c["claims"]) {
					if x, _ := rawClaim.(map[string]any); x != nil && stringOf(x["source"]) != "" {
						_ = x // placed 面对齐（pipeline.py:315-317 的落位记录）
					}
				}
			}
		}
		if options.RubricPath != "" && len(options.Criteria) == 0 {
			if !hasKept || len(placed) > 0 {
				if err := SaveRubric(options.RubricPath, criteria); err != nil {
					return nil, nil, "", err
				}
			}
		}
	}
	return criteria, chosen, knowledge, nil
}

// Reward 评分主入口（pipeline.py:438-447）：交付物拷进沙盒评完即删，原件不动。
// runner 为取证 agent 装配缝（D-22.10a-3：Go 侧由 attribution 装配层注入）。
func Reward(ctx context.Context, task string, artifacts []string, config map[string]any, options *RewardOptions, runner EvidenceRunner) (map[string]any, error) {
	if options == nil {
		options = &RewardOptions{}
	}
	root, err := MakeWorkspace(artifacts, nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(root) }()
	return ScoreWorkspace(ctx, task, root, config, options, runner)
}

// TextReward 文本形态作品走同一条流水线（pipeline.py:620-628，批处理用）。
func TextReward(ctx context.Context, task string, deliverable map[string]string, config map[string]any, options *RewardOptions, runner EvidenceRunner, references map[string]string) (map[string]any, error) {
	root, err := MakeWorkspace(nil, deliverable, references)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(root) }()
	return ScoreWorkspace(ctx, task, root, config, options, runner)
}

// ScoreWorkspace 已有沙盒目录上的 reward()（pipeline.py:486-507）。无时间上限。
func ScoreWorkspace(ctx context.Context, task string, root string, config map[string]any, options *RewardOptions, runner EvidenceRunner) (map[string]any, error) {
	if options == nil {
		options = &RewardOptions{}
	}
	options = options.ForRun()
	requested := "" // contextvar REQUESTED_LANGUAGE 的显式载体（options 装配侧注入；D-22.10a-6）
	chinese := IsChineseAnswer(task, requested)
	deliverable, inputs := WorkspaceFiles(root)
	log := options.Log
	warn := func(text string) {
		options.Warnings = append(options.Warnings, text)
		if log != nil {
			log(Warning + text)
		}
	}
	tools, err := AvailableTools(root, config, func(w string) { warn(w) })
	if err != nil {
		return nil, err
	}
	hasPictures := contains(tools, "browser")
	if !hasPictures {
		_ = filepath.Walk(root, func(path string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() && !strings.Contains(filepath.ToSlash(path), "/"+InputsDir+"/") &&
				imageSuffixSet[strings.ToLower(filepath.Ext(path))] {
				hasPictures = true
			}
			return nil
		})
	}
	// 默认浏览与出题并行（pipeline.py:497-499 ensure_future → goroutine + channel）
	walkErrors := []string{}
	walkCh := make(chan walkResultInternal, 1)
	if hasPictures {
		go func() {
			check, facts, shots, ok := DefaultWalk(ctx, root, log, &walkErrors)
			walkCh <- walkResultInternal{check, facts, shots, ok}
		}()
	}
	result, err := scoreWith(ctx, task, root, config, options, deliverable, inputs, tools,
		hasPictures, walkCh, &walkErrors, chinese, runner)
	if hasPictures {
		walked := <-walkCh // 收尾等待（pipeline.py:504-507 gather）
		_ = walked
	}
	return result, err
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// scoreWith 沙盒读完后的一轮（pipeline.py:513-617 score_with）。
func scoreWith(ctx context.Context, task string, root string, config map[string]any, options *RewardOptions,
	deliverable, inputs map[string]string, tools []string, hasPictures bool,
	walkCh chan walkResultInternal, walkErrors *[]string, chinese bool, runner EvidenceRunner) (map[string]any, error) {

	response := options.TxtResponse
	notes := options.Warnings
	log := options.Log
	warn := func(text string) {
		notes = append(notes, text)
		if log != nil {
			log(Warning + text)
		}
	}
	userNote, processSignal := options.UserNote, options.ProcessSignal
	producer, err := modelFromRoute(config["producer"])
	if err != nil {
		return nil, err
	}
	judgeRoute := config["producer"]
	if j, ok := config["judge"]; ok && j != nil {
		judgeRoute = j
	}
	judge, err := modelFromRoute(judgeRoute)
	if err != nil {
		return nil, err
	}
	criteria, chosen, knowledge, err := RubricFor(ctx, task, config, options, producer, chinese, log)
	if err != nil {
		return nil, err
	}
	// 浏览器里用的作品按用户方式"用"：源码不给任何人看（pipeline.py:528-531）
	readable := map[string]string{}
	for n, t := range deliverable {
		if !contains(tools, "browser") || !pageCodeSet[strings.ToLower(filepath.Ext(n))] {
			readable[n] = t
		}
	}
	evidence := TextEvidence(task, readable, response, inputs)
	if len(readable) != len(deliverable) {
		hidden := []string{}
		for name := range deliverable {
			if _, ok := readable[name]; !ok {
				hidden = append(hidden, name)
			}
		}
		sort.Strings(hidden)
		evidence["deliverable"] = orElse(bundleOf(readable)+"\n", "") +
			"(page source is not shown: " + strings.Join(hidden, ", ") + ")"
	}
	// 更强的眼睛（如配置）（pipeline.py:537）
	art := judge
	if artRoute, ok := config["art_judge"]; ok && artRoute != nil {
		art, err = modelFromRoute(artRoute)
		if err != nil {
			return nil, err
		}
	}
	filesSummary := map[string]any{}
	for _, name := range sortedStrKeys(deliverable) {
		filesSummary[name] = fmt.Sprintf("%d lines", strings.Count(deliverable[name], "\n")+1)
	}
	inputNames := sortedStrKeys(inputs)
	planWorkspace := map[string]any{
		"files": filesSummary, "inputs": anySliceOf(inputNames),
		"excerpts": orElse(bundleOf(readable), "(page source is not shown)"),
	}
	if totalInputChars(inputs) > InputsInline {
		planWorkspace["inputs_index"] = InputsIndex(inputs)
	}
	planInput := map[string]any{"task": task, "available_tools": anySliceOf(tools), "final_reply": response}
	if knowledge != "" {
		planInput["domain_knowledge"] = knowledge
	}
	planInput["workspace"] = planWorkspace
	runCtx := map[string]any{"root": root, "tools": anySliceOf(tools), "evidence": evidence,
		"art_judge": art, "config": config, "plan_input": planInput}

	// 各角色各自决定拿不拿图（pipeline.py:548-553）
	notesBefore := len(notes)
	seeing := true
	if hasPictures {
		seeing, err = CanSee(ctx, judge, log, &notes)
		if err != nil {
			return nil, err
		}
	}
	for _, text := range notes[notesBefore:] {
		if log != nil {
			log(Warning + text)
		}
	}
	artSeeing := seeing
	if art != judge && hasPictures {
		notesBefore = len(notes)
		artSeeing, err = CanSee(ctx, art, log, &notes)
		if err != nil {
			return nil, err
		}
		for _, text := range notes[notesBefore:] {
			if log != nil {
				log(Warning + text)
			}
		}
	}
	// 取证模型默认不给截图（pipeline.py:558-563）
	evidenceSeeing := false
	if config["evidence_sees_images"] == true {
		evidenceRoute := config["producer"]
		if e, ok := config["evidence_model"]; ok && e != nil {
			evidenceRoute = e
		}
		sameAsJudge := true
		if route, ok := evidenceRoute.(map[string]any); ok {
			sameAsJudge = stringOf(route["model"]) == judge.Name
		}
		if sameAsJudge {
			evidenceSeeing = seeing
		} else if hasPictures {
			evidenceSeeing, err = CanSee(ctx, mustModel(evidenceRoute), log, &notes)
			if err != nil {
				return nil, err
			}
		} else {
			evidenceSeeing = true
		}
	}
	runCtx["judge_seeing"], runCtx["art_seeing"], runCtx["seeing"] = seeing, artSeeing, evidenceSeeing
	if !seeing {
		warn(fmt.Sprintf("判定模型 %s 看不到图片（看图试探的结论；模型能看图时，在模型配置里写 "+
			"supports_vision: true 可跳过试探），普通维度只按文字和运行数值判定。", judge.Name))
	}
	if !artSeeing {
		hasVisual := false
		for _, c := range criteria {
			if stringOf(c["kind"]) == "visual" {
				hasVisual = true
				break
			}
		}
		if hasVisual {
			warn(fmt.Sprintf("画面判定模型 %s 看不到图片，画面维度不评分、不计入总分；"+
				"换用能看图的 art_judge 可评价这部分。", art.Name))
		}
	}
	if !evidenceSeeing && log != nil {
		log("evidence model gets no screenshots (text only); the judges get all of them")
	}
	ids := []string{}
	for _, c := range criteria {
		ids = append(ids, stringOf(c["id"]))
	}
	if log != nil {
		log(fmt.Sprintf("%d criteria: %s; tools: %v", len(criteria), strings.Join(ids, ", "), tools))
	}
	progressCard := progressCurrentOf(options)
	progressCard.Stage("evidence", float64(len(criteria)), "")
	rounds := Rounds
	if r, ok := config["evidence_rounds"]; ok {
		rounds = intOf(r)
	}
	// 默认浏览结果作为取证第一检查（pipeline.py:576-582）
	var prefetched []Prefetched
	var walkResult walkResultInternal
	hasWalk := false
	select {
	case walkResult = <-walkCh:
		hasWalk = true
	default:
	}
	if hasWalk && !walkResult.ok {
		warn("默认浏览没能运行" + orElse(firstOf(*walkErrors), "") +
			"，取证改由取证 Agent 自己打开作品。")
	}
	if hasWalk && walkResult.ok {
		prefetched = []Prefetched{{Check: walkResult.check, Facts: walkResult.facts, Shots: walkResult.shots}}
	}
	// 一个 DeepAgent 为所有维度收集证据（pipeline.py:581-582）
	evidenceRoute := config["producer"]
	if e, ok := config["evidence_model"]; ok && e != nil {
		evidenceRoute = e
	}
	_ = evidenceRoute
	gathered, err := Gather(ctx, criteria, map[string]any{
		"root": root, "tools": anySliceOf(tools), "seeing": evidenceSeeing, "plan_input": planInput,
	}, runner, log, rounds, prefetched)
	if err != nil {
		return nil, err
	}
	// 浏览器检查全军覆没时明说（pipeline.py:589-591）
	browserRuns := []map[string]any{}
	seenFacts := map[*map[string]any]bool{}
	for _, ev := range gathered {
		for _, f := range ev.Facts {
			if stringOf(f["tool"]) == "browser" && !seenFacts[&f] {
				seenFacts[&f] = true
				browserRuns = append(browserRuns, f)
			}
		}
	}
	if len(browserRuns) > 0 {
		allDead := true
		for _, f := range browserRuns {
			if stringOf(f["could_not_run"]) == "" {
				allDead = false
				break
			}
		}
		if allDead {
			warn(fmt.Sprintf("浏览器检查全部没能运行（%s），作品的画面和交互都没有被实际看到。",
				Clip(stringOf(browserRuns[0]["could_not_run"]), 200)))
		}
	}
	progressCard.Stage("judging", float64(len(criteria)), "")
	// 并行判定（asyncio.gather → 顺序执行，语义等价；D-22.10a-3 语境）
	results := []map[string]any{}
	for _, c := range criteria {
		result := EvaluateTerminal(ctx, c, runCtx, judge, gathered[stringOf(c["id"])], log)
		results = append(results, result)
		progressCard.Tick(stringOf(c["id"]))
	}
	totalScore, scored := Total(results)
	var totalAny any
	if scored {
		totalAny = totalScore
	}
	summary := OverallSummary(task, results, chinese)
	if log != nil {
		log("done")
	}
	usedTools := map[string]bool{}
	for _, r := range results {
		for _, raw := range anyItems(r["evidence"]) {
			if e, ok := raw.(map[string]any); ok && stringOf(e["tool"]) != "" && e["skipped"] == nil {
				usedTools[stringOf(e["tool"])] = true
			}
		}
	}
	used := make([]string, 0, len(usedTools))
	for t := range usedTools {
		used = append(used, t)
	}
	sort.Strings(used)
	deliverableNames := sortedStrKeys(deliverable)
	meta := map[string]any{
		"deliverable": anySliceOf(deliverableNames), "final_reply": response != "",
		"inputs": anySliceOf(inputNames),
		"models": func() map[string]any {
			m := map[string]any{"producer": producer.Name, "judge": judge.Name}
			if art != judge {
				m["art_judge"] = art.Name
			}
			return m
		}(),
		"vision": map[string]any{"judge": seeing, "art_judge": artSeeing},
		"tools":  map[string]any{"available": anySliceOf(tools), "used": anySliceOf(used)},
	}
	if userNote != "" {
		meta["user_note"] = userNote
	}
	if processSignal != "" {
		meta["process_signal"] = processSignal
	}
	if len(chosen) > 0 {
		names := []any{}
		for _, g := range chosen {
			names = append(names, g.Name)
		}
		meta["guides"] = names
	}
	if len(notes) > 0 {
		meta["warnings"] = anySliceOf(notes)
	}
	result := Build(task, results, totalAny, summary, meta)
	if config["include_evidence"] == true {
		evidenceOut := map[string]any{}
		for _, r := range results {
			evidenceOut[stringOf(r["id"])] = r["evidence"]
		}
		result["evidence"] = evidenceOut
	}
	return result, nil
}

// ──────────────────────────── 小工具 ────────────────────────────

// shotsToImageParts 截图对转 ImagePart（Ask 的 images 参数形态）。
func shotsToImageParts(shots [][2]string) []ImagePart {
	parts := make([]ImagePart, 0, len(shots))
	for _, pair := range shots {
		parts = append(parts, ImagePart{Label: pair[0], Data: pair[1]})
	}
	return parts
}

// walkResultInternal 默认浏览的内部结果（ScoreWorkspace 的 goroutine 载体）。
type walkResultInternal = struct {
	check, facts map[string]any
	shots        [][2]string
	ok           bool
}

// walkInventory 沙盒内页面/图片盘点（pipeline.py:146-149）。
func walkInventory(root string) (pages, pictures []string) {
	ownFiles := []string{}

	_ = filepath.Walk(root, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || strings.Contains(filepath.ToSlash(path), "/"+InputsDir+"/") {
			return nil
		}
		ownFiles = append(ownFiles, path)
		lower := strings.ToLower(path)
		if strings.HasSuffix(lower, ".htm") || strings.HasSuffix(lower, ".html") ||
			strings.Contains(filepath.Base(lower), ".htm") && filepath.Ext(lower) == ".html" || filepath.Ext(lower) == ".htm" {
			pages = append(pages, path)
		}
		if imageSuffixSet[filepath.Ext(lower)] {
			pictures = append(pictures, path)
		}
		return nil
	})
	// 页面按相对路径深度与名字排序（pipeline.py:148）
	sort.Slice(pages, func(i, j int) bool {
		ri, _ := filepath.Rel(root, pages[i])
		rj, _ := filepath.Rel(root, pages[j])
		pi, pj := strings.Count(ri, string(filepath.Separator)), strings.Count(rj, string(filepath.Separator))
		if pi != pj {
			return pi < pj
		}
		return ri < rj
	})
	_ = ownFiles
	return pages, pictures
}

// sortedStrKeys string map 键排序。
func sortedStrKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// bundleOf 交付物拼包；空表返回空串。
func bundleOf(files map[string]string) string {
	if len(files) == 0 {
		return ""
	}
	return Bundle(files, EvidenceLimit)
}

// totalInputChars 输入材料总字符数。
func totalInputChars(inputs map[string]string) int {
	total := 0
	for _, text := range inputs {
		total += len([]rune(text))
	}
	return total
}

// firstOf 错误列表首项。
func firstOf(errors []string) string {
	if len(errors) > 0 {
		return "（" + errors[0] + "）"
	}
	return ""
}

// runeCut 前 n 个字符。
func runeCut(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[:n])
}

// orEmptyList nil → 空列表。
func orEmptyList(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	return []any{}
}

// toEvidenceAny 证据事实面转 any 载体。
func toEvidenceAny(facts []map[string]any) []any {
	out := make([]any, 0, len(facts))
	for _, f := range facts {
		out = append(out, f)
	}
	return out
}

// judgeFailedResult 判定调用失败：维度整体无证据（unmet 也不编）。
func judgeFailedResult(criterion map[string]any, evidence []map[string]any, err error) map[string]any {
	result := ToResult(criterion, map[string]any{"claims": []any{}}, toEvidenceAny(evidence))
	result["judge_failed"] = Clip(err.Error(), 300)
	return result
}

// loadRubricFor options.rubric_path 的读取包装。
func loadRubricFor(options *RewardOptions) (map[string]any, bool, error) {
	if options.RubricPath == "" {
		return nil, false, nil
	}
	return LoadRubric(options.RubricPath)
}

// modelFromRouteOverride 测试注入缝（生产恒 nil；CreateModelClient 无法桩化时的
// 测试替身出口，对齐 Python 测试 monkeypatch 惯例）。
var modelFromRouteOverride func(route any) (*Model, error)

// modelFromRoute 路由 → Model（dict 直构造；字符串/entry 形态按 ModelConfig 解析）。
func modelFromRoute(route any) (*Model, error) {
	if modelFromRouteOverride != nil {
		return modelFromRouteOverride(route)
	}
	switch value := route.(type) {
	case map[string]any:
		return NewModel(value)
	case *Model:
		return value, nil
	case string:
		resolved, err := ModelConfig(value)
		if err != nil {
			return nil, err
		}
		if m, ok := resolved.(map[string]any); ok {
			return NewModel(m)
		}
		return nil, fmt.Errorf("unsupported model route: %v", route)
	}
	resolved, err := ModelConfig(route)
	if err != nil {
		return nil, err
	}
	if m, ok := resolved.(map[string]any); ok {
		return NewModel(m)
	}
	return nil, fmt.Errorf("unsupported model route: %v", route)
}

// mustModel 非字典路由强制构造（evidence_seeing 分支）。
func mustModel(route any) *Model {
	m, err := modelFromRoute(route)
	if err != nil {
		return &Model{Name: "?"}
	}
	return m
}

// GuidesForTask ForTask 的中文感知包装（guides.for_task 签名等价）。
func GuidesForTask(task string, config map[string]any, model *Model, log func(string), notes *[]string, chinese bool) ([]Guide, error) {
	return ForTask(task, config, model, log, notes)
}
