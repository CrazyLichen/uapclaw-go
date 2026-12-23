package attribution

import (
	"encoding/json"
	"sort"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// skillToolName 技能调用工具（skill_inventory.py:19）
	skillToolName = "skill_tool"
	// skillFileSuffix 技能文件后缀（不区分大小写）
	skillFileSuffix = "skill.md"
)

// listingTools 技能列举工具——不算使用（skill_inventory.py:20）
var listingTools = map[string]bool{"list_skill": true, "list_skills": true}

// ──────────────────────────── 结构体 ────────────────────────────

// SkillUsage 选区使用的一个技能与其首次出现的节点（skill_inventory.py:24）。
type SkillUsage struct {
	// SkillKey 技能键
	SkillKey string `json:"skill_key"`
	// Kind 使用方式（"tool"|"file"）
	Kind string `json:"kind"`
	// FirstNodeID 首次出现的节点 id
	FirstNodeID string `json:"first_node_id"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// DetectSkillUsage 返回选区使用的技能清单，各附最早出现节点
// （skill_inventory.py:130）。技能使用的判定：调用 skill_tool，或读取路径
// 以 skill.md 结尾（不区分大小写）的文件；列举工具不算使用。
func DetectSkillUsage(nodesBySubagent map[string][]*TrajectoryNode) []*SkillUsage {
	type usageRow struct {
		tsNs     int64
		nodeID   string
		skillKey string
		kind     string
	}
	var rows []usageRow
	for _, nodes := range nodesBySubagent {
		for _, node := range nodes {
			for _, usage := range skillsInNode(node) {
				rows = append(rows, usageRow{tsNs: node.StartTsNs, nodeID: node.NodeID, skillKey: usage[0], kind: usage[1]})
			}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].tsNs != rows[j].tsNs {
			return rows[i].tsNs < rows[j].tsNs
		}
		return rows[i].nodeID < rows[j].nodeID
	})
	earliest := map[string]usageRow{}
	for _, row := range rows {
		previous, exists := earliest[row.skillKey]
		if !exists || row.tsNs < previous.tsNs || (row.tsNs == previous.tsNs && row.nodeID < previous.nodeID) {
			earliest[row.skillKey] = row
		}
	}
	keys := make([]string, 0, len(earliest))
	for key := range earliest {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]*SkillUsage, 0, len(keys))
	for _, key := range keys {
		row := earliest[key]
		result = append(result, &SkillUsage{SkillKey: key, Kind: row.kind, FirstNodeID: row.nodeID})
	}
	return result
}

// RulePremarks 每条信号在同轮中使用的技能提示（skill_inventory.py:149，
// 提示而非义务）。轮次起于信号锚点所在主体内锚点之前（含）最后一个 user 行。
// 无锚点的信号没有提示。
func RulePremarks(signals []*DiagnosticSignal, nodesBySubagent map[string][]*TrajectoryNode) map[string][]string {
	premarks := map[string][]string{}
	indexes := map[string]map[string]int{}
	for subagent, nodes := range nodesBySubagent {
		index := make(map[string]int, len(nodes))
		for i, node := range nodes {
			index[node.NodeID] = i
		}
		indexes[subagent] = index
	}
	for _, signal := range signals {
		for _, anchor := range signal.NodeIDs {
			split := splitNodeID(anchor)
			if split == nil {
				continue
			}
			subagent := split[0]
			nodes, ok := nodesBySubagent[subagent]
			if !ok {
				continue
			}
			nodeIndex, ok := indexes[subagent][anchor]
			if !ok {
				continue
			}
			start := nodeIndex
			for start >= 0 && nodes[start].Role != "user" {
				start--
			}
			if start < 0 {
				start = 0
			}
			var keys []string
			for _, node := range nodes[start : nodeIndex+1] {
				for _, usage := range skillsInNode(node) {
					if !containsString(keys, usage[0]) {
						keys = append(keys, usage[0])
					}
				}
			}
			if len(keys) > 0 {
				premarks[signal.SignalID] = keys
			}
			break
		}
	}
	return premarks
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// splitNodeID 拆分 "subagent:seq" 节点 id（skill_inventory.py:29）。
func splitNodeID(nodeID string) []string {
	text := strings.TrimSpace(nodeID)
	if text == "" || !strings.Contains(text, ":") {
		return nil
	}
	key, seq, _ := strings.Cut(text, ":")
	if key == "" || !isDigits(seq) {
		return nil
	}
	return []string{key, seq}
}

// isDigits 判断串是否全数字。
func isDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, char := range text {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// toolCallParts 双形态工具调用的 (name, arguments)（skill_inventory.py:37）。
func toolCallParts(call map[string]any) (string, any) {
	name := call["name"]
	arguments := call["arguments"]
	if function, ok := call["function"].(map[string]any); ok {
		if stringOf(name) == "" {
			name = function["name"]
		}
		if arguments == nil {
			arguments = function["arguments"]
		}
	}
	return stringOf(name), arguments
}

// parsedArguments JSON 串宽松解码，失败返回 nil（skill_inventory.py:50）。
func parsedArguments(arguments any) any {
	if text, isStr := arguments.(string); isStr {
		var parsed any
		if json.Unmarshal([]byte(text), &parsed) != nil {
			return nil
		}
		return parsed
	}
	return arguments
}

// iterStrings 嵌套结构中的全部字符串（skill_inventory.py:57）。
func iterStrings(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case map[string]any:
		var found []string
		for _, item := range typed {
			found = append(found, iterStrings(item)...)
		}
		return found
	case []any:
		var found []string
		for _, item := range typed {
			found = append(found, iterStrings(item)...)
		}
		return found
	default:
		return nil
	}
}

// skillsInNode 一个节点使用的全部 (skill_key, kind)（skill_inventory.py:68）。
func skillsInNode(node *TrajectoryNode) [][2]string {
	var found [][2]string
	for _, call := range node.ToolCalls {
		name, rawArguments := toolCallParts(call)
		arguments := parsedArguments(rawArguments)
		if name == skillToolName {
			if args, ok := arguments.(map[string]any); ok {
				skillName := args["skill_name"]
				if skillName == nil {
					skillName = args["skill"]
				}
				if skillName != nil && strings.TrimSpace(stringOf(skillName)) != "" {
					found = append(found, [2]string{strings.TrimSpace(stringOf(skillName)), "tool"})
				}
			}
		}
		if listingTools[name] {
			continue
		}
		for _, text := range iterStrings(arguments) {
			if strings.HasSuffix(strings.ToLower(strings.TrimSpace(text)), skillFileSuffix) {
				found = append(found, [2]string{text, "file"})
			}
		}
	}
	return found
}
