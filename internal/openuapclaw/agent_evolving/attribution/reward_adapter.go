package attribution

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/reward"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// ──────────────────────────── 常量 ────────────────────────────

// RewardEngineEnv 「ATTRIBUTION_REWARD=agent」把 Reward 阶段切回 Reward deep agent
// （reward_adapter.py:27）。
const RewardEngineEnv = "ATTRIBUTION_REWARD"

// requirementTier/challengeTier 判定状态 → 档位映射（reward_adapter.py:29-30）。
var requirementTier = map[string]string{"met": TierPerfect, "partial": TierFair, "unmet": TierWeak}

var challengeTier = map[string]string{"met": TierPerfect, "partial": TierFair, "unmet": TierFair}

// requirementScore/challengeScore 判定状态 → 展示分（reward_adapter.py:34-35）。
var requirementScore = map[string]float64{"met": 100, "partial": 75, "unmet": 0}

var challengeScore = map[string]float64{"met": 100, "partial": 80, "unmet": 75}

// tierOrder 档位排序键（reward_adapter.py:37）。
var tierOrder = map[string]int{TierWeak: 0, TierFair: 1, TierPerfect: 2}

// labels 双语文案（reward_adapter.py:39-100，仅本批消费的键）。
var labels = map[string]map[string]string{
	"zh": {
		"floor": "要求", "challenge": "挑战",
		"counts":                  "要求 {floor_met}/{floor} 满足 · 挑战 {challenge_done}/{challenge} 做到",
		"unknown":                 "另有 {count} 项因证据不足未能判定。",
		"blind_unknown":           "所用模型 {model} 不支持读图，需要看图才能判定的子项也在其中。",
		"unscored_blind":          "画面维度「{name}」未评：所用模型 {model} 不支持读图，Reward 无法评价需要看图的维度；这不代表作品有问题，换用能读图的模型即可评价。",
		"unscored_no_screenshots": "画面维度「{name}」未评：没有拿到作品的截图（浏览器没能运行或没有截图）。",
		"sent_files":              "（随回复已作为附件发送给用户的文件，用户在对话中能直接看到、打开：{files}）",
		"finished":                "完成：总分 {score}",
		"task_note":               "## 用户补充（最高优先级；与下面冲突时以此为准）",
		"task_list":               "## 当前有效的需求清单（每一条都要有对应的要求项；标「用户纠正过」的优先）",
		"task_corrected":          "（用户纠正过）",
		"task_words":              "## 用户原话（按时间顺序，用来核对细节；与清单不一致时以清单为准）",
		"note_mark":               "（用户补充）",
	},
	"en": {
		"floor": "Requirement", "challenge": "Challenge",
		"counts":                  "requirements {floor_met}/{floor} met · challenges {challenge_done}/{challenge} done",
		"unknown":                 "{count} more claims could not be settled.",
		"blind_unknown":           "The model {model} cannot read images; claims that need seeing are among them.",
		"unscored_blind":          "Looks category \"{name}\" not scored: the model {model} cannot read images, so Reward cannot judge what needs seeing; this is no fault of the work, and a model that reads images can judge it.",
		"unscored_no_screenshots": "Looks category \"{name}\" not scored: no screenshot of the work was taken (the browser did not run or took none).",
		"sent_files":              "(Files sent to the user with the reply, shown in the chat as attachments the user can open: {files})",
		"finished":                "Done: total {score}",
		"task_note":               "## The reviewer's note (highest priority; wins any conflict with what follows)",
		"task_list":               "## Current requirements (each needs a requirement claim; points the user corrected first)",
		"task_corrected":          " (corrected by the user)",
		"task_words":              "## The user's own words (in order, to check details; the list wins where they differ)",
		"note_mark":               " (reviewer's note)",
	},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// LabelsOf 语言文案表（reward_adapter.py:104）。
func LabelsOf(language string) map[string]string {
	lang := "zh"
	if strings.HasPrefix(strings.ToLower(language), "en") {
		lang = "en"
	}
	return labels[lang]
}

// RewardModelRoute 诊断模型的路由读面（reward_adapter.py:113 route_from_model
// 消费 model.model_client_config / model.model_config 的 Go 等价窄接口；
// swarm/diagnosis 侧以 ResolvedDiagnosisModel 适配）。
type RewardModelRoute interface {
	// RewardRoute 返回 route 字段：模型名/端点/密钥/服务方/请求额外体/读图声明。
	// 端点或模型名缺失返回错误（reward_adapter.py:127）。
	RewardRoute() (modelName, apiBase, apiKey, provider string, extraBody map[string]any, vision *bool, err error)

	// Build 编译为模型客户端对象（reward deep agent 路径消费；
	// reward_adapter.py:434 run_reward 的 model 参数兼两用）。
	Build() (*llm.Model, error)
}

// RouteFromModel 诊断模型 → Reward 路由（reward_adapter.py:113-140）。模型自带的
// 时限不带走：Reward 等慢模型；声明的 supports_vision 变 route 的 vision，不再探测。
func RouteFromModel(model RewardModelRoute) (map[string]any, error) {
	modelName, apiBase, apiKey, provider, extraBody, vision, err := model.RewardRoute()
	if err != nil {
		return nil, err
	}
	if modelName == "" || apiBase == "" {
		return nil, fmt.Errorf("the diagnosis model has no model name or endpoint; set REWARD_CONFIG to a config file")
	}
	route := map[string]any{
		"model": modelName, "base_url": apiBase, "api_key": apiKey,
		"provider": orDefault(provider, "OpenAI"),
	}
	if extraBody != nil {
		route["extra_body"] = extraBody
	}
	if vision != nil {
		route["vision"] = *vision
	}
	return route, nil
}

// RewardConfig Reward 配置：$REWARD_CONFIG 或 ~/.reward/config.json 存在时用文件，
// 否则诊断模型各角色同 route；不设时限（reward_adapter.py:143-154）。
func RewardConfig(model RewardModelRoute) (map[string]any, error) {
	if os.Getenv("REWARD_CONFIG") != "" || fileExistsAt(reward.ConfigPath("")) {
		loaded, err := reward.LoadConfig("")
		if err != nil {
			return nil, err
		}
		return loaded, nil
	}
	route, err := RouteFromModel(model)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"producer": route, "judge": route, "evidence_model": route, "criteria_budget": 3,
	}, nil
}

// orDefault 空串回落缺省。
func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// fileExistsAt 路径存在判断（不 import reward 的私有面）。
func fileExistsAt(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// RewardEnabled Reward 包默认承担 Reward 阶段，除非 ATTRIBUTION_REWARD=agent
// （reward_adapter.py:108）。
func RewardEnabled() bool {
	return strings.ToLower(strings.TrimSpace(os.Getenv(RewardEngineEnv))) != "agent"
}

// ExistingPaths 存在的路径（运行后被删的交付物无法评分）（reward_adapter.py:157）。
func ExistingPaths(paths []string) []string {
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			result = append(result, path)
		}
	}
	return result
}

// FinalReply 用户最后得到的文本（reward_adapter.py:162）：最新的消息交付物，
// 否则轨迹中最后一条无工具调用的答复。团队内部消息在存在用户消息时跳过。
// 交付轮已判定（delivery_round 非空）且无消息交付物时返回空串。
func FinalReply(taskParse *TaskParseResult, nodesBySubagent map[string][]*TrajectoryNode) string {
	nodes := map[string]*TrajectoryNode{}
	for _, rows := range nodesBySubagent {
		for _, node := range rows {
			nodes[node.NodeID] = node
		}
	}
	var candidates [][2]string
	for _, artifact := range taskParse.MessageArtifacts {
		if artifact[1] != "" {
			candidates = append(candidates, artifact)
		}
	}
	if len(candidates) == 0 && taskParse.DeliveryRound != nil {
		return ""
	}
	if len(candidates) == 0 {
		for _, node := range nodes {
			if node.Role == "assistant" && len(node.ToolCalls) == 0 && node.Content != nil && node.Kind != "team_member" {
				candidates = append(candidates, [2]string{node.NodeID, *node.Content})
			}
		}
	}
	var toUser [][2]string
	for _, item := range candidates {
		if node := nodes[item[0]]; node == nil || node.Kind != "team_member" {
			toUser = append(toUser, item)
		}
	}
	pool := toUser
	if len(pool) == 0 {
		pool = candidates
	}
	if len(pool) == 0 {
		return ""
	}
	best := pool[0]
	for _, item := range pool[1:] {
		nodeBest, nodeItem := nodes[best[0]], nodes[item[0]]
		if nodeItem != nil && (nodeBest == nil || nodeItem.StartTsNs > nodeBest.StartTsNs) {
			best = item
		}
	}
	return best[1]
}

// WithSentFiles 最终答复加上 send_file_to_user 发送的文件名（reward_adapter.py:187）：
// 对话把它们显示为附件，仅回复文本不能体现。
func WithSentFiles(reply string, taskParse *TaskParseResult, language string) string {
	var sent []string
	for _, candidate := range taskParse.FileCandidates {
		if candidate[2] == "send_file_to_user" {
			name := filepath.Base(candidate[0])
			if !containsStr(sent, name) {
				sent = append(sent, name)
			}
		}
	}
	if len(sent) == 0 {
		return reply
	}
	separator := "、"
	if strings.HasPrefix(strings.ToLower(language), "en") {
		separator = ", "
	}
	note := fmt.Sprintf(LabelsOf(language)["sent_files"], strings.Join(sent, separator))
	if reply == "" {
		return note
	}
	return reply + "\n\n" + note
}

// ReviewTask Reward 写判定的依据（reward_adapter.py:203）：评审备注、现行
// 需求清单、用户原话。备注最高优先级；清单是每条下限判定必须覆盖的内容。
func ReviewTask(taskParse *TaskParseResult, userNote, language string) string {
	words := taskParse.UserRequest
	if words == "" {
		words = taskParse.TaskDescription
	}
	requirements := taskParse.Requirements
	note := strings.TrimSpace(userNote)
	if note == "" && len(requirements) == 0 {
		return words
	}
	label := LabelsOf(language)
	var sections []string
	if note != "" {
		sections = append(sections, label["task_note"]+"\n"+note)
	}
	if len(requirements) > 0 {
		ordered := append([]map[string]any(nil), requirements...)
		sort.SliceStable(ordered, func(i, j int) bool {
			return requirementIsCorrected(ordered[i]) && !requirementIsCorrected(ordered[j])
		})
		lines := make([]string, 0, len(ordered))
		for index, item := range ordered {
			mark := ""
			if requirementIsCorrected(item) {
				mark = label["task_corrected"]
			}
			lines = append(lines, fmt.Sprintf("%d. %s%s", index+1, stringOfAny(item["text"]), mark))
		}
		sections = append(sections, label["task_list"]+"\n"+strings.Join(lines, "\n"))
	}
	sections = append(sections, label["task_words"]+"\n"+words)
	return strings.Join(sections, "\n\n")
}

// ToRewardPayload Reward 引擎结果转 attribution.reward.v1 载荷
// （reward_adapter.py:342）。每维度带 tier（来自判定状态而非分数段）；
// 维度按阅读序排列：未满足的要求、未完成的挑战，然后是满足项。
func ToRewardPayload(result map[string]any, language string) (map[string]any, error) {
	label := LabelsOf(language)
	totalValue := anyToFloat(mapGet(result, "total", "score"))
	total := result["total"].(map[string]any)["score"]
	if total == nil {
		return nil, fmt.Errorf("Reward found no evidence to score the work")
	}
	_ = totalValue
	var dimensions []map[string]any
	unknown := 0
	counts := map[string]int{"floor": 0, "floor_met": 0, "challenge": 0, "challenge_done": 0}
	unscored := map[string]map[string]any{}
	for _, categoryAny := range listOfAny(result["categories"]) {
		category, ok := categoryAny.(map[string]any)
		if !ok {
			continue
		}
		if state := stringOfAny(category["unscored"]); state == "blind" || state == "no_screenshots" {
			unscored[stringOfAny(category["category_id"])] = category
		}
	}
	for _, itemAny := range listOfAny(result["sub_category_items"]) {
		item, ok := itemAny.(map[string]any)
		if !ok {
			continue
		}
		status := stringOfAny(item["status"])
		if _, skipped := unscored[stringOfAny(item["category_id"])]; skipped {
			continue
		}
		challenge := stringOfAny(item["type"]) == "proactive_challenge"
		tier := requirementTier[status]
		score := requirementScore[status]
		if challenge {
			tier = challengeTier[status]
			score = challengeScore[status]
		}
		if tier == "" {
			unknown++
			continue
		}
		if challenge {
			counts["challenge"]++
			if status == "met" {
				counts["challenge_done"]++
			}
		} else {
			counts["floor"]++
			if tier == TierPerfect {
				counts["floor_met"]++
			}
		}
		mark := ""
		if item["from_user_note"] == true {
			mark = label["note_mark"]
		}
		kind := label["floor"]
		if challenge {
			kind = label["challenge"]
		}
		dimensions = append(dimensions, map[string]any{
			"category":           firstNonEmpty(stringOfAny(item["category_name"]), stringOfAny(item["category_id"]), "-"),
			"requirement":        fmt.Sprintf("[%s] %s%s", kind, stringOfAny(item["rubric"]), mark),
			"comment":            firstNonEmpty(stringOfAny(item["comment"]), stringOfAny(item["rubric"]), "-"),
			"score":              score,
			"tier":               tier,
			"related_signal_ids": []any{},
		})
	}
	if len(dimensions) == 0 {
		return nil, fmt.Errorf("Reward settled no claim")
	}
	sort.SliceStable(dimensions, func(i, j int) bool {
		a, b := dimensions[i], dimensions[j]
		if tierOrder[a["tier"].(string)] != tierOrder[b["tier"].(string)] {
			return tierOrder[a["tier"].(string)] < tierOrder[b["tier"].(string)]
		}
		aChallenge := strings.HasPrefix(a["requirement"].(string), "["+label["challenge"]+"]")
		bChallenge := strings.HasPrefix(b["requirement"].(string), "["+label["challenge"]+"]")
		if aChallenge != bChallenge {
			return !aChallenge
		}
		aNote := strings.HasSuffix(a["requirement"].(string), label["note_mark"])
		bNote := strings.HasSuffix(b["requirement"].(string), label["note_mark"])
		return !aNote && bNote
	})
	isZh := !strings.HasPrefix(strings.ToLower(language), "en")
	comment := fillCounts(label["counts"], counts)
	if isZh {
		comment += "。"
	} else {
		comment += ". "
	}
	comment += firstNonEmpty(stringOfAny(mapGet(result, "total", "summary")), "-")
	meta, _ := result["meta"].(map[string]any)
	models, _ := meta["models"].(map[string]any)
	vision, _ := meta["vision"].(map[string]any)
	if unknown > 0 {
		joint := " "
		if isZh {
			joint = ""
		}
		comment += fmt.Sprintf("%s%s", joint, formatWith(label["unknown"], "count", fmt.Sprint(unknown)))
		if vision["judge"] == false {
			comment += joint + formatWith(label["blind_unknown"], "model", firstNonEmpty(stringOfAny(models["judge"]), "-"))
		}
	}
	for _, category := range unscored {
		name := firstNonEmpty(stringOfAny(category["category_name"]), stringOfAny(category["category_id"]), "-")
		model := firstNonEmpty(stringOfAny(models["art_judge"]), stringOfAny(models["judge"]), "-")
		comment += fmt.Sprintf(" %s", formatWith(label["unscored_"+stringOfAny(category["unscored"])],
			"name", name, "model", model))
	}
	var categories []map[string]any
	for _, categoryAny := range listOfAny(result["categories"]) {
		category, ok := categoryAny.(map[string]any)
		if !ok {
			continue
		}
		entry := map[string]any{
			"name":    firstNonEmpty(stringOfAny(category["category_name"]), stringOfAny(category["category_id"]), "-"),
			"comment": stringOfAny(category["comment"]),
		}
		if score, ok := category["score"].(float64); ok {
			entry["score"] = score
		}
		categories = append(categories, entry)
	}
	// JSON wire 形态（[]any 载体，与 agent 提交路径一致；22.10a 修正）
	dimensionList := make([]any, 0, len(dimensions))
	for _, dimension := range dimensions {
		dimensionList = append(dimensionList, dimension)
	}
	categoryList := make([]any, 0, len(categories))
	for _, category := range categories {
		categoryList = append(categoryList, category)
	}
	return map[string]any{
		"schema_version": SchemaVersion,
		"overall":        map[string]any{"comment": comment, "total_score": int(anyToFloat(total) + 0.5)},
		"categories":     categoryList,
		"dimensions":     dimensionList,
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// requirementIsCorrected 需求项是否被用户纠正过。
func requirementIsCorrected(item map[string]any) bool {
	return item["corrected"] == true
}

// mapGet 逐键取嵌套映射。
func mapGet(source map[string]any, keys ...string) any {
	current := source
	for index, key := range keys {
		value, ok := current[key].(map[string]any)
		if !ok {
			if index == len(keys)-1 {
				return current[key]
			}
			return nil
		}
		if index == len(keys)-1 {
			return value[key]
		}
		current = value
	}
	return nil
}

// firstNonEmpty 首个非空串。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// listOfAny any 宽松转列表。
func listOfAny(value any) []any {
	list, _ := value.([]any)
	return list
}

// fillCounts 按固定键序填充计数占位。
func fillCounts(template string, counts map[string]int) string {
	for _, key := range []string{"floor", "floor_met", "challenge", "challenge_done"} {
		template = strings.ReplaceAll(template, "{"+key+"}", fmt.Sprint(counts[key]))
	}
	return template
}

// formatWith 按键值对填充 {key} 占位。
func formatWith(template string, pairs ...string) string {
	for index := 0; index+1 < len(pairs); index += 2 {
		template = strings.ReplaceAll(template, "{"+pairs[index]+"}", pairs[index+1])
	}
	return template
}
