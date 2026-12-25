package attribution

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// assistantNoToolCallLimit 摘要中无工具调用的 assistant 正文上限（task_parse.py:26）
	assistantNoToolCallLimit = 10000
	// edgeNodeLimit 首/尾节点行截断（task_parse.py:27）
	edgeNodeLimit = 2000
	// userMessageLimit 过程用户消息截断（task_parse.py:28）
	userMessageLimit = 1000
	// userRequestLimit 用户原话截断（task_parse.py:29）
	userRequestLimit = 8000
	// edgeNodeCount 首/尾节点各取数（task_parse.py:30）
	edgeNodeCount = 5
	// fileCandidateLimit 文件候选展示上限（task_parse.py:31）
	fileCandidateLimit = 20
	// shortReplyChars 交付轮判定中"有长度的答复"下限（task_parse.py:33）
	shortReplyChars = 50
	// folderLimit 会话文件夹搜索上限（task_parse.py:267）
	folderLimit = 200
	// r0Tool 交付物发送工具（task_parse.py:49）
	r0Tool = "send_file_to_user"
)

// leadKinds 领导者种类闭集（task_parse.py:32）
var leadKinds = map[string]bool{"team_leader": true, "main_agent": true, "main": true}

// writeTools 写文件工具（task_parse.py:36）
var writeTools = map[string]bool{"write_file": true}

// editTools 编辑文件工具（task_parse.py:37）
var editTools = map[string]bool{"edit_file": true, "apply_patch": true}

// shellTools shell 工具闭集（task_parse.py:38）
var shellTools = map[string]bool{
	"bash": true, "mcp_exec_command": true, "cmd": true, "powershell": true, "create_terminal": true,
}

// mediaSuffixes 媒体文件后缀（task_parse.py:43）
var mediaSuffixes = []string{"png", "jpg", "jpeg", "webp", "gif", "bmp", "svg", "mp4", "webm", "mov"}

// mediaSuffixAlt 后缀交替串（构造 mediaPathPattern 用）。
var mediaSuffixAlt = strings.Join(mediaSuffixes, "|")

// taskErrorMessages 显式报错文案（task_parse.py:880）。
var taskErrorMessages = map[string]string{
	"incomplete_task":          "选中区域不包含完整任务（无法提取任务描述文本），流程中止。",
	"multiple_unrelated_tasks": "选中轨迹包含多个无关子任务，流程中止。",
}

// devicePathsPattern 设备路径（不视为交付物，task_parse.py:35）
var devicePathsPattern = regexp.MustCompile(`(?i)^(?:/dev/(?:null|fd|zero|random|stdout|stderr)|nul(?:\.|$))`)

// unresolvedPathPattern 含未解析符号的路径（task_parse.py:36）
var unresolvedPathPattern = regexp.MustCompile(`[~$%]`)

// absolutePathPattern 绝对路径提取（task_parse.py:265；负向断言以匹配后过滤模拟）
var absolutePathPattern = regexp.MustCompile(`(?:[A-Za-z]:[\\/]|/)[^\s'"` + "`" + `<>()\[\]{}|;,=*?，、；：。！？（）【】「」《》“”‘’]+`)

// mediaPathPattern 媒体路径提取（task_parse.py:44）
var mediaPathPattern = regexp.MustCompile(`(?i)(?:file://)?([^\s'"` + "`" + `<>()\[\]{}|;,=*?，、；：。！？（）【】「」《》“”‘’]+\.(?:` + mediaSuffixAlt + `))([^\w.]|$)`)

// POSIX 规则（task_parse.py:55-79；RE2 无 lookbehind/lookahead，统一以
// 前置字符过滤模拟，见 spec 偏差 D-22.10-7）
var (
	teePattern      = regexp.MustCompile(`tee\b(\s+-a\b)?(?:\s+-\S+)*\s+([^\s'"|;&<>]+(?:\s+[^\s'"|;&<>]+)*)`)
	touchPattern    = regexp.MustCompile(`touch\b(?:\s+-\S+)*\s+(.+)`)
	mkdirPattern    = regexp.MustCompile(`(?:mkdir|md)\b(?:\s+-\S+)*\s+(.+)`)
	cpPattern       = regexp.MustCompile(`(?:cp|install)\b`)
	mvPattern       = regexp.MustCompile(`mv\b`)
	truncatePattern = regexp.MustCompile(`truncate\b[^;&|]*\s-s\s+\S+\s+([^\s'"|;&<>]+)`)
	ddPattern       = regexp.MustCompile(`dd\b[^;&|]*\bof=([^\s;&|]+)`)
	downloadPattern = regexp.MustCompile(`(?:wget|curl)\b[^;&|]*?(?:\s-O|\s--output|\s-o)\s*([^\s'"|;&<>]+)`)
	sortPattern     = regexp.MustCompile(`sort\b[^;&|]*\s-o\s*([^\s'"|;&<>]+)`)
	dos2unixPattern = regexp.MustCompile(`(?:dos2unix|unix2dos)\b`)
	patchPattern    = regexp.MustCompile(`patch\b|git\s+apply\b`)
	tarXPattern     = regexp.MustCompile(`tar\b[^;&|]*\s-[A-Za-z]*x`)
	unzipPattern    = regexp.MustCompile(`unzip\b`)
	pyOpenPattern   = regexp.MustCompile(`open\s*\(\s*('.*?'|".*?")\s*,\s*'[wax][+bt]*'|open\s*\(\s*('.*?'|".*?")\s*,\s*"[wax][+bt]*"`)
	sedIPattern     = regexp.MustCompile(`sed\b[^;&|]*?(?:\s-[A-Za-z]*i[A-Za-z.]*\b|\s--in-place\b)`)
	perlIPattern    = regexp.MustCompile(`perl\b[^;&|]*\s-[A-Za-z]*i`)
	gawkIPattern    = regexp.MustCompile(`gawk\b[^;&|]*\s-i\s+inplace\b`)
	lnPattern       = regexp.MustCompile(`ln\b`)
)

// Windows cmd 规则（task_parse.py:82-88）
var (
	copyPattern       = regexp.MustCompile(`(?i)(?:^|[^\w])(?:copy|xcopy|robocopy)\b`)
	movePattern       = regexp.MustCompile(`(?i)(?:^|[^\w])move\b`)
	renPattern        = regexp.MustCompile(`(?i)(?:^|[^\w])(?:ren|rename)\b`)
	mdPattern         = regexp.MustCompile(`(?i)(?:^|[^\w])(?:md|mkdir)\b`)
	fsutilPattern     = regexp.MustCompile(`(?i)fsutil\s+file\s+createnew\s+([^\s;&|]+)`)
	certutilPattern   = regexp.MustCompile(`(?i)certutil\b[^;&|]*-decode\s+\S+\s+([^\s;&|]+)`)
	psDestinationTest = regexp.MustCompile(`(?i)-Destination\s+(\S+)`)
)

// PowerShell 规则（task_parse.py:91-104）
var (
	psWritePattern   = regexp.MustCompile(`(?i)(?:Set-Content|Out-File|Tee-Object)\b[^;|]*?(?:-FilePath|-Path)?\s*('[^']+'|"[^"]+"|[A-Za-z]:\\[^\s;|]+|[^\s;|]+)`)
	psAppendPattern  = regexp.MustCompile(`(?i)Add-Content\b[^;|]*?(?:-Path)?\s*('[^']+'|"[^"]+"|[A-Za-z]:\\[^\s;|]+|[^\s;|]+)`)
	psNewItemPattern = regexp.MustCompile(`(?i)New-Item\b[^;|]*?(?:-Path)?\s*('[^']+'|"[^"]+"|[A-Za-z]:\\[^\s;|]+|[^\s;|]+)`)
	psCopyPattern    = regexp.MustCompile(`(?i)(?:Copy-Item|Move-Item|Rename-Item)\b`)
	psExportPattern  = regexp.MustCompile(`(?i)(?:Export-Csv|Export-Clixml)\b[^;|]*?(?:-Path)?\s*('[^']+'|"[^"]+"|[A-Za-z]:\\[^\s;|]+|[^\s;|]+)`)
	dotnetIOPattern  = regexp.MustCompile(`(?i)\[(?:System\.)?IO\.File\]::(?:WriteAllText|WriteAllLines|WriteAllBytes|AppendAllText|AppendAllLines)\s*\(\s*('([^']*)'|"([^"]*)")`)
	psFlagPath       = regexp.MustCompile(`(?i)(?:-FilePath|-Path)\s+('[^']+'|"[^"]+"|[A-Za-z]:\\[^\s;|]+|[^\s;|]+)`)
)

// ──────────────────────────── 结构体 ────────────────────────────

// TaskParseError 伪 agent 拒绝运行（task_parse.py:106）。
type TaskParseError struct {
	// ErrorType 错误种类（incomplete_task|multiple_unrelated_tasks|invalid_response）
	ErrorType string
	// Message 错误文案
	Message string
}

// Error 实现 error 接口。
func (e *TaskParseError) Error() string { return e.Message }

// TaskParseLLM 任务解析伪 agent 的最小模型面（task_parse.py:115）。
type TaskParseLLM interface {
	// Invoke 一次调用，返回带 ToolCalls 与 Content 面的响应。
	Invoke(messages []map[string]any, tools []map[string]any) (TaskParseResponse, error)
}

// TaskParseResponse 伪 agent 响应载体（tool_calls/content 双形态兼容）。
type TaskParseResponse struct {
	// Content 正文文本（可空）
	Content *string
	// ToolCalls 工具调用列表
	ToolCalls []map[string]any
}

// DeliveryRound 任务结果最后一次交付的轮次（task_parse.py:1049）。
type DeliveryRound struct {
	// Start 起始用户消息
	Start *TrajectoryNode
	// EndNs 轮次结束时间（nil：最后一轮）
	EndNs *int64
	// whole 全池节点
	whole map[string][]*TrajectoryNode
	// workspace 工作区
	workspace *string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ExtractFileCandidates 扫描 assistant 工具调用提取文件产物候选
// （task_parse.py:524）。返回 (候选 [(归一化路径, 节点ID, 工具类型)], 统计)，
// 候选按 R0 > R1 > R2 排序。
func ExtractFileCandidates(nodesBySubagent map[string][]*TrajectoryNode, workspace *string) ([][3]string, map[string]any) {
	r0Entries := map[string][2]string{}
	created := map[string]bool{}
	edited := map[string]bool{}
	lastTouch := map[string][2]string{}
	firstSeen := map[string]int{}
	order := 0
	stats := map[string]any{"low_confidence": 0, "unresolved": 0}
	lowConfidence := 0
	unresolved := 0

	folders := sessionFolders(nodesBySubagent, workspace)
	touch := func(path, nodeID, toolType string, operation *string) {
		lastTouch[path] = [2]string{nodeID, toolType}
		if _, exists := firstSeen[path]; !exists {
			firstSeen[path] = order
		}
		order++
		if operation != nil && *operation == "create" {
			created[path] = true
		} else if operation != nil && *operation == "edit" {
			edited[path] = true
		} else {
			r0Entries[path] = [2]string{nodeID, toolType}
		}
	}
	touchMedia := func(text, nodeID, toolType string) {
		for _, path := range mediaPaths(text, workspace, folders) {
			if _, sent := r0Entries[path]; sent {
				continue
			}
			operation := "create"
			touch(path, nodeID, toolType, &operation)
		}
	}
	for _, subagent := range sortedKeys(nodesBySubagent) {
		for _, node := range nodesBySubagent[subagent] {
			if (node.Role == "assistant" || node.Role == "tool") && node.Content != nil {
				kind := "tool_result:media"
				if node.Role == "assistant" {
					kind = "reply:media"
				}
				touchMedia(*node.Content, node.NodeID, kind)
			}
			if node.Role != "assistant" || len(node.ToolCalls) == 0 {
				continue
			}
			for _, toolCall := range node.ToolCalls {
				name := toolCallName(toolCall)
				arguments := taskParseArguments(toolCall)
				args, _ := arguments.(map[string]any)
				if name != r0Tool {
					touchMedia(strings.Join(argumentStrings(arguments), "\n"), node.NodeID, name+":media")
				}
				if name == r0Tool {
					for _, rawPath := range extractR0(args) {
						path := normalizePath(rawPath, workspace)
						if path == nil {
							unresolved++
							continue
						}
						touch(*path, node.NodeID, name, nil)
					}
					continue
				}
				if writeTools[name] {
					for _, key := range []string{"file_path", "path"} {
						givenPath := stringOf(args[key])
						if givenPath == "" {
							continue
						}
						path := normalizePath(givenPath, workspace)
						if path == nil {
							unresolved++
							continue
						}
						operation := "create"
						touch(*path, node.NodeID, name, &operation)
						break
					}
					continue
				}
				if editTools[name] {
					if name == "apply_patch" {
						lowConfidence++
						continue
					}
					for _, key := range []string{"file_path", "path"} {
						givenPath := stringOf(args[key])
						if givenPath == "" {
							continue
						}
						path := normalizePath(givenPath, workspace)
						if path == nil {
							unresolved++
							continue
						}
						operation := "edit"
						touch(*path, node.NodeID, name, &operation)
						break
					}
					continue
				}
				if shellTools[name] {
					command, _ := args["command"].(string)
					if command == "" {
						continue
					}
					hits, low := extractShellPaths(name, command)
					lowConfidence += low
					for _, hit := range hits {
						path := normalizePath(hit.path, workspace)
						if path == nil {
							unresolved++
							continue
						}
						toolType := name + ":" + hit.operation
						operation := hit.operation
						touch(*path, node.NodeID, toolType, &operation)
					}
				}
			}
		}
	}
	stats["low_confidence"] = lowConfidence
	stats["unresolved"] = unresolved

	grade := func(path string) int {
		if _, ok := r0Entries[path]; ok {
			return 0
		}
		if created[path] {
			return 1
		}
		return 2
	}
	allPaths := map[string]bool{}
	for path := range r0Entries {
		allPaths[path] = true
	}
	for path := range created {
		allPaths[path] = true
	}
	for path := range edited {
		allPaths[path] = true
	}
	candidates := make([][3]string, 0, len(allPaths))
	for path := range allPaths {
		touchEntry := lastTouch[path]
		candidates = append(candidates, [3]string{path, touchEntry[0], touchEntry[1]})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		gi, gj := grade(candidates[i][0]), grade(candidates[j][0])
		if gi != gj {
			return gi < gj
		}
		return firstSeen[candidates[i][0]] < firstSeen[candidates[j][0]]
	})
	return candidates, stats
}

// UserRequestOf 用户原话 (node_id, text) 列表（task_parse.py:601）。
func UserRequestOf(nodesBySubagent map[string][]*TrajectoryNode, userRequests []*TrajectoryNode) [][2]string {
	nodes := userRequests
	if nodes == nil {
		nodes = UserRequestNodes(nodesBySubagent, nil)
	}
	requests := make([][2]string, 0)
	for _, node := range nodes {
		if text := UserRequestText(node); text != nil {
			requests = append(requests, [2]string{node.NodeID, *text})
		}
	}
	return requests
}

// BuildTaskParseDigest 组装披露摘要（task_parse.py:617）：用户原话、assistant
// 正文、首尾节点、过程用户消息、文件候选。
func BuildTaskParseDigest(nodesBySubagent map[string][]*TrajectoryNode, fileCandidates [][3]string, language string, userRequests [][2]string) string {
	assistantBlock := make([]string, 0)
	edgeBlock := make([]string, 0)
	userBlock := make([]string, 0)
	disclosed := make(map[*TrajectoryNode]bool)

	var flat []*TrajectoryNode
	for _, subagent := range sortedKeys(nodesBySubagent) {
		flat = append(flat, nodesBySubagent[subagent]...)
	}

	for _, node := range flat {
		if node.Role == "assistant" && len(node.ToolCalls) == 0 && node.Content != nil {
			assistantBlock = append(assistantBlock, fmt.Sprintf("%s%s: %s", node.NodeID, clockOf(node), truncate(*node.Content, assistantNoToolCallLimit)))
			disclosed[node] = true
		}
	}
	for _, subagent := range sortedKeys(nodesBySubagent) {
		nodes := nodesBySubagent[subagent]
		headCount := minInt(edgeNodeCount, len(nodes))
		edges := append(append([]*TrajectoryNode{}, nodes[:headCount]...), nodes[maxInt(0, len(nodes)-edgeNodeCount):]...)
		for _, node := range edges {
			if disclosed[node] {
				continue
			}
			edgeBlock = append(edgeBlock, fmt.Sprintf("%s: %s", node.NodeID, nodeLine(node, edgeNodeLimit)))
			disclosed[node] = true
		}
	}
	for _, node := range flat {
		if node.Role != "user" || disclosed[node] {
			continue
		}
		content := derefString(node.Content)
		if strings.Contains(content, "<system-reminder>") {
			continue
		}
		userBlock = append(userBlock, fmt.Sprintf("%s: %s", node.NodeID, truncate(content, userMessageLimit)))
		disclosed[node] = true
	}

	sections := make([]string, 0)
	if len(userRequests) > 0 {
		clockByNodeID := map[string]string{}
		for _, node := range flat {
			for _, request := range userRequests {
				if node.NodeID == request[0] {
					clockByNodeID[node.NodeID] = clockOf(node)
				}
			}
		}
		requestTexts := make([]string, 0, len(userRequests))
		for _, request := range userRequests {
			requestTexts = append(requestTexts, fmt.Sprintf("%s%s: %s", request[0], clockByNodeID[request[0]], truncate(request[1], userRequestLimit)))
		}
		title := "## 用户本人发出的消息（原文，按时间顺序；任务以此为准）"
		if language == "en" {
			title = "## The user's own messages (verbatim, in order; the task comes from these)"
		}
		sections = append(sections, title+"\n"+strings.Join(requestTexts, "\n\n"))
	}
	assistantText := "（无）"
	if len(assistantBlock) > 0 {
		assistantText = strings.Join(assistantBlock, "\n")
	}
	edgeText := "（无）"
	if len(edgeBlock) > 0 {
		edgeText = strings.Join(edgeBlock, "\n")
	}
	userText := "（无）"
	if len(userBlock) > 0 {
		userText = strings.Join(userBlock, "\n")
	}
	sections = append(sections, "## 助手消息正文（不含 tool call 的 assistant 消息）\n"+assistantText)
	sections = append(sections, "## 各 subagent 首/尾节点（前 5 + 后 5，带 node_id）\n"+edgeText)
	sections = append(sections, "## 过程中的用户消息\n"+userText)
	if len(fileCandidates) > 0 {
		rows := make([]string, 0)
		for _, candidate := range fileCandidates[:minInt(fileCandidateLimit, len(fileCandidates))] {
			rows = append(rows, fmt.Sprintf("- %s | %s | %s", candidate[0], candidate[1], candidate[2]))
		}
		sections = append(sections, "## 文件产物候选（路径 | 节点ID | 工具类型，按优先级排序）\n"+strings.Join(rows, "\n"))
	}
	return strings.Join(sections, "\n\n")
}

// LoadTaskParsePrompt 读取任务解析 prompt（task_parse.py:889）：
// zh/cn 归一，附输出语言指令。
func LoadTaskParsePrompt(language string, prompts func(name string) (string, error)) (string, error) {
	lang := "zh"
	normalized := strings.ToLower(strings.TrimSpace(language))
	if normalized != "zh" && normalized != "cn" {
		lang = "en"
	}
	text, err := prompts("task_parse_" + lang + ".md")
	if err != nil {
		return "", err
	}
	return text + "\n\n" + OutputLanguageDirective(lang), nil
}

// LastWrites 各文件最近一次写入的 {path: node_id}（task_parse.py:1041）。
// 调用按全主体时间序（成员可改写领导者的文件）；向用户发文件不算写入。
func LastWrites(nodesBySubagent map[string][]*TrajectoryNode, workspace *string) map[string]string {
	var rows []*TrajectoryNode
	for _, nodes := range nodesBySubagent {
		rows = append(rows, nodes...)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].StartTsNs < rows[j].StartTsNs })
	writesOnly := make(map[string][]*TrajectoryNode, 1)
	filtered := make([]*TrajectoryNode, 0, len(rows))
	for _, node := range rows {
		if len(node.ToolCalls) == 0 {
			filtered = append(filtered, node)
			continue
		}
		calls := make([]map[string]any, 0, len(node.ToolCalls))
		for _, call := range node.ToolCalls {
			if toolCallName(call) != r0Tool {
				calls = append(calls, call)
			}
		}
		copied := *node
		copied.ToolCalls = calls
		filtered = append(filtered, &copied)
	}
	writesOnly[""] = filtered
	candidates, _ := ExtractFileCandidates(writesOnly, workspace)
	result := make(map[string]string, len(candidates))
	for _, candidate := range candidates {
		result[candidate[0]] = candidate[1]
	}
	return result
}

// DeliveryRoundOf 规则选出的最后交付轮（task_parse.py:1137）：
// 规则 = 最后一个写入或发送过文件的轮，否则最后一个有长度答复的轮；
// 模型指名的轮只在规则轮未发文件且其自身确有交付时采用。
func DeliveryRoundOf(whole map[string][]*TrajectoryNode, workspace *string, named *string) *DeliveryRound {
	starts := UserRequestNodes(whole, nil)
	if len(starts) == 0 {
		return nil
	}
	rounds := make([]*DeliveryRound, 0, len(starts))
	for index, node := range starts {
		var endNs *int64
		if index+1 < len(starts) {
			endNs = int64Ptr(starts[index+1].StartTsNs)
		}
		rounds = append(rounds, &DeliveryRound{Start: node, EndNs: endNs, whole: whole, workspace: workspace})
	}
	byRule := func() *DeliveryRound {
		for index := len(rounds) - 1; index >= 0; index-- {
			if len(rounds[index].written()) > 0 {
				return rounds[index]
			}
		}
		for index := len(rounds) - 1; index >= 0; index-- {
			if rounds[index].delivers() {
				return rounds[index]
			}
		}
		return rounds[len(rounds)-1]
	}()
	if named != nil {
		for _, item := range rounds {
			if item.Start.NodeID == *named && len(byRule.written()) == 0 && item.delivers() {
				return item
			}
		}
	}
	return byRule
}

// Holds 节点是否落在本轮 [start, end) 内（task_parse.py:1058）。
func (r *DeliveryRound) Holds(node *TrajectoryNode) bool {
	if node.StartTsNs < r.Start.StartTsNs {
		return false
	}
	return r.EndNs == nil || node.StartTsNs < *r.EndNs
}

// LeadSelected 选区是否包含领导者本轮的最后一次交付步（task_parse.py:1086）。
func (r *DeliveryRound) LeadSelected(nodesBySubagent map[string][]*TrajectoryNode, reported []string) bool {
	steps := r.deliveryNodes(reported)
	for _, nodes := range nodesBySubagent {
		for _, node := range nodes {
			if steps[node.NodeID] {
				return true
			}
		}
	}
	return false
}

// Reply 领导者本轮最后一条答复作为消息交付物（task_parse.py:1108）。
func (r *DeliveryRound) Reply() [][2]string {
	replies := r.replies()
	if len(replies) == 0 {
		return nil
	}
	last := replies[len(replies)-1]
	return [][2]string{{last.NodeID, derefString(last.Content)}}
}

// Files 上报的交付物文件中本轮最后写入的部分（task_parse.py:1125）。
func (r *DeliveryRound) Files(reported []string) []string {
	written := map[string]bool{}
	for _, path := range r.written() {
		written[path] = true
	}
	result := make([]string, 0)
	for _, path := range reported {
		if written[path] {
			result = append(result, path)
		}
	}
	return result
}

// RunTaskParse 运行文件产物规则与任务解析伪 agent（task_parse.py:1166）。
// 伪 agent 每次尝试取一个响应；畸形响应重试至多 max_retries 次；
// 显式 report_task_error 以 TaskParseError 中止。
func RunTaskParse(
	nodesBySubagent map[string][]*TrajectoryNode,
	userRequests []*TrajectoryNode,
	sliced *SlicedNodes,
	language string,
	llm TaskParseLLM,
	workspace *string,
	loadPrompt func(language string) (string, error),
	onProgress func(map[string]any),
	maxRetries int,
	statusSink StatusSink,
	modelName string,
	statusCounter []int,
) (*TaskParseResult, error) {
	whole := (*map[string][]*TrajectoryNode)(nil)
	if sliced != nil {
		whole = &sliced.Whole
	}
	// 交付物按最终版本评审：候选来自整个会话
	candidateSource := nodesBySubagent
	if whole != nil {
		candidateSource = *whole
	}
	fileCandidates, extractionStats := ExtractFileCandidates(candidateSource, workspace)
	requests := UserRequestOf(nodesBySubagent, userRequests)
	digest := BuildTaskParseDigest(nodesBySubagent, fileCandidates, language, requests)
	system, err := loadPrompt(language)
	if err != nil {
		return nil, &TaskParseError{ErrorType: "invalid_response", Message: err.Error()}
	}
	counter := statusCounter
	if counter == nil {
		counter = []int{0}
	}
	attempts := 0
	for attempts <= maxRetries {
		attempts++
		startedAt := time.Now().UnixNano()
		response, invokeErr := llm.Invoke(
			[]map[string]any{
				{"role": "system", "content": system},
				{"role": "user", "content": digest},
			},
			TaskParseTools(),
		)
		if invokeErr != nil {
			EmitSingleLLMEvent(statusSink, "task_parse", modelName, counter, startedAt, time.Now().UnixNano(), nil, nil, nil, attempts-1, strPtrOrNil(invokeErr.Error()))
			if attempts > maxRetries {
				return nil, invokeErr
			}
			continue
		}
		calls := responseToolCalls(response)
		EmitSingleLLMEvent(statusSink, "task_parse", modelName, counter, startedAt, time.Now().UnixNano(), responseContentPreview(response), toolCallNames(calls), nil, attempts-1, nil)
		var errorCalls, reportCalls []map[string]any
		for _, call := range calls {
			if toolCallName(call) == "report_task_error" {
				errorCalls = append(errorCalls, call)
			} else {
				reportCalls = append(reportCalls, call)
			}
		}
		if len(errorCalls) > 0 && len(reportCalls) == 0 {
			if os.Getenv("UAPCLAW_REWARD_DEBUG") != "" {
				content := ""
				if response.Content != nil {
					content = *response.Content
				}
				_ = os.WriteFile("/tmp/reward_task_parse_debug.json",
					[]byte(fmt.Sprintf("calls=%v\ncontent=%s\n=====DIGEST=====\n%s", calls, content, digest)), 0o644)
			}
			args, _ := taskParseArguments(errorCalls[0]).(map[string]any)
			errorType := stringOf(args["error_type"])
			if errorType == "" {
				errorType = "incomplete_task"
			}
			message := taskErrorMessages[errorType]
			if message == "" {
				message = taskErrorMessages["incomplete_task"]
			}
			return nil, &TaskParseError{ErrorType: errorType, Message: message}
		}
		if len(errorCalls) > 0 {
			continue
		}
		var description map[string]any
		for _, call := range calls {
			if toolCallName(call) == "report_task_description" {
				description = call
				break
			}
		}
		if description == nil {
			continue
		}
		descriptionArgs, _ := taskParseArguments(description).(map[string]any)
		if descriptionArgs == nil || strings.TrimSpace(stringOf(descriptionArgs["task"])) == "" {
			continue
		}
		messageArtifacts := make([][2]string, 0)
		for _, call := range calls {
			if toolCallName(call) != "report_message_artifacts" {
				continue
			}
			args, _ := taskParseArguments(call).(map[string]any)
			if args == nil {
				continue
			}
			for _, nodeIDAny := range listOf(args["node_ids"]) {
				nodeID := stringOf(nodeIDAny)
				if text := artifactText(nodesBySubagent, nodeID); text != nil {
					messageArtifacts = append(messageArtifacts, [2]string{nodeID, *text})
				}
			}
		}
		fileArtifacts := make([]string, 0)
		for _, call := range calls {
			if toolCallName(call) != "report_file_artifacts" {
				continue
			}
			args, _ := taskParseArguments(call).(map[string]any)
			if args == nil {
				continue
			}
			for _, pathAny := range listOf(args["paths"]) {
				path := stringOf(pathAny)
				normalized := normalizePath(path, workspace)
				if normalized != nil {
					path = *normalized
				}
				fileArtifacts = append(fileArtifacts, path)
			}
		}
		userFeedback := userFeedbackTexts(calls, requests)
		requirements := requirementsOf(calls)
		namedRound := namedUserMessage(calls, "report_delivery_round", requests)
		reportedMessages, reportedFiles := len(messageArtifacts), len(fileArtifacts)
		var roundStart *string
		var roundSelected *bool
		if whole == nil {
			kept := make([][2]string, 0, len(messageArtifacts))
			for _, artifact := range messageArtifacts {
				if !isTeamInternal(nodesBySubagent, artifact[0]) {
					kept = append(kept, artifact)
				}
			}
			messageArtifacts = kept
		} else {
			delivery := DeliveryRoundOf(*whole, workspace, namedRound)
			if delivery != nil {
				roundStart = &delivery.Start.NodeID
				selected := delivery.LeadSelected(nodesBySubagent, fileArtifacts)
				roundSelected = &selected
				if selected {
					messageArtifacts = delivery.Reply()
					fileArtifacts = delivery.Files(fileArtifacts)
				} else {
					messageArtifacts, fileArtifacts = nil, nil
				}
			} else {
				messageArtifacts, fileArtifacts = nil, nil
			}
		}
		requirementsCount := any(nil)
		if requirements != nil {
			requirementsCount = len(requirements)
		}
		feedbackCount := any(nil)
		if userFeedback != nil {
			feedbackCount = len(userFeedback)
		}
		runMeta := map[string]any{
			"attempts":                attempts,
			"file_candidates":         len(fileCandidates),
			"extraction":              extractionStats,
			"file_artifacts":          len(fileArtifacts),
			"message_artifacts":       len(messageArtifacts),
			"user_requests":           len(requests),
			"reported_messages":       reportedMessages,
			"reported_files":          reportedFiles,
			"delivery_round":          roundStart,
			"delivery_round_named":    namedRound,
			"delivery_round_selected": roundSelected,
			"requirements":            requirementsCount,
			"user_feedback":           feedbackCount,
		}
		if onProgress != nil {
			onProgress(runMeta)
		}
		feedback := []string{}
		if userFeedback != nil {
			feedback = userFeedback
		}
		reqs := []map[string]any{}
		if requirements != nil {
			reqs = requirements
		}
		return &TaskParseResult{
			TaskDescription:       stringOf(descriptionArgs["task"]),
			MessageArtifacts:      messageArtifacts,
			FileArtifacts:         fileArtifacts,
			FileCandidates:        fileCandidates,
			RunMeta:               runMeta,
			UserRequest:           strings.Join(requestTextsOf(requests), "\n\n"),
			UserFeedback:          feedback,
			Requirements:          reqs,
			DeliveryRound:         roundStart,
			DeliveryRoundSelected: roundSelected,
		}, nil
	}
	return nil, &TaskParseError{ErrorType: "invalid_response", Message: fmt.Sprintf("task parse failed after %d attempts", attempts)}
}

// TaskParseTools 任务解析伪 agent 的工具清单（task_parse.py:743）。
func TaskParseTools() []map[string]any {
	return []map[string]any{
		functionTool("report_task_description", "汇报总结的任务描述文本（可含多个相关子任务）。 / Report the summarized task description (may cover multiple related subtasks).", map[string]any{
			"type": "object", "properties": map[string]any{"task": map[string]any{"type": "string", "description": "任务描述文本。 / The task description text."}},
			"required": []string{"task"},
		}),
		functionTool("report_message_artifacts", "汇报任务消息产物节点（node_id 必须照抄轨迹摘要，不可编造）。 / Report the task message artifact nodes (node_ids must be copied from the digest; never fabricate).", map[string]any{
			"type": "object", "properties": map[string]any{"node_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "任务消息产物的节点 ID 列表。 / List of node ids of the task message artifacts."}},
			"required": []string{"node_ids"},
		}),
		functionTool("report_file_artifacts", "汇报任务文件产物（绝对路径，必须来自候选清单；可舍弃无关文件）。 / Report the task file artifacts (absolute paths, chosen from the candidate list; unrelated files may be dropped).", map[string]any{
			"type": "object", "properties": map[string]any{"paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "任务文件产物的绝对路径列表。 / List of absolute paths of the task file artifacts."}},
			"required": []string{"paths"},
		}),
		functionTool("report_delivery_round", "指出最后一次把任务结果交给用户的那一轮从用户的哪条消息开始（照抄「用户本人发出的消息」的node_id）；之后只是道谢、确认或闲聊的消息不算。 / Name the user message that starts the round in which the task's result was last delivered (node id copied from the user's own messages); later thanks, confirmations or small talk do not count.", map[string]any{
			"type": "object", "properties": map[string]any{"node_id": map[string]any{"type": "string", "description": "该用户消息的节点 ID。 / Its node id."}},
			"required": []string{"node_id"},
		}),
		functionTool("report_requirements", "汇报当前有效的需求清单：把用户所有消息里对结果的要求合并成一份，后面的修改以后面为准，被推翻的旧要求不写；确认、回答、闲聊和只关于做法的话不写；用户纠正或抱怨过的点 corrected=true。 / Report the current requirement list: every demand on the result from all the user's messages, later changes overriding earlier ones (overridden demands left out); confirmations, answers, small talk and remarks only about how to work are not demands; mark points the user corrected or complained about with corrected=true.", map[string]any{
			"type": "object", "properties": map[string]any{"items": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
				"text":      map[string]any{"type": "string", "description": "一条要求，一句话，保留原话中的时间、数量、名称和交付要求。 / One demand in one sentence, keeping the times, numbers, names and delivery terms."},
				"corrected": map[string]any{"type": "boolean", "description": "用户纠正或抱怨过这一点。 / The user corrected or complained."},
			}, "required": []string{"text"}}}},
			"required": []string{"items"},
		}),
		functionTool("report_user_feedback", "汇报用户本人追加的消息里，表明之前的工作有问题或没满足用户的那些（纠正、抱怨、追问漏掉的信息）；新需求、换一种做法、回答、确认都不算；没有就传空列表。 / Report which of the user's follow-up messages say the work so far was wrong or fell short (a correction, a complaint, asking for something left out); a new request, another way of doing it, an answer or a confirmation is not; pass an empty list when there is none.", map[string]any{
			"type": "object", "properties": map[string]any{"node_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "这些用户消息的节点 ID（照抄「用户本人发出的消息」）。 / Node ids of those messages, copied from the user's own messages."}},
			"required": []string{"node_ids"},
		}),
		functionTool("report_task_error", "报错：选中区域不含完整任务（incomplete_task）或含多个互不相关子任务（multiple_unrelated_tasks）；不得与汇报类工具同轮调用。 / Report an error: incomplete_task or multiple_unrelated_tasks; must not be mixed with report tools in the same turn.", map[string]any{
			"type": "object", "properties": map[string]any{"error_type": map[string]any{"type": "string", "enum": []string{"incomplete_task", "multiple_unrelated_tasks"}, "description": "只允许 incomplete_task 或 multiple_unrelated_tasks。/ Only \"incomplete_task\" or \"multiple_unrelated_tasks\"."}},
			"required": []string{"error_type"},
		}),
	}
}

// DeliveryRoundMethods 补充轮次导出方法（written/delivers/replies）。

// Written 本轮内最后写入或发送的文件（task_parse.py:1114）。
func (r *DeliveryRound) written() []string {
	at := map[string]*TrajectoryNode{}
	var rows []*TrajectoryNode
	for _, nodes := range r.whole {
		rows = append(rows, nodes...)
	}
	for _, node := range rows {
		at[node.NodeID] = node
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].StartTsNs < rows[j].StartTsNs })
	touched, _ := ExtractFileCandidates(map[string][]*TrajectoryNode{"": rows}, r.workspace)
	last := LastWrites(r.whole, r.workspace)
	paths := make([]string, 0)
	for _, candidate := range touched {
		path, nodeID := candidate[0], candidate[1]
		inRound := func(id string) bool {
			node, ok := at[id]
			return ok && r.Holds(node)
		}
		if inRound(nodeID) || (last[path] != "" && inRound(last[path])) {
			paths = append(paths, path)
		}
	}
	return paths
}

// Delivers 轮次是否交付过结果：写过文件，或有足够长度的答复（task_parse.py:1130）。
func (r *DeliveryRound) delivers() bool {
	if len(r.written()) > 0 {
		return true
	}
	total := 0
	for _, node := range r.replies() {
		total += len([]rune(derefString(node.Content)))
	}
	return total >= shortReplyChars
}

// replies 领导者本轮的无工具答复，按时间序（task_parse.py:1101）。
func (r *DeliveryRound) replies() []*TrajectoryNode {
	rows := make([]*TrajectoryNode, 0)
	for _, node := range r.leadNodes() {
		isReply := node.Role == "assistant" && len(node.ToolCalls) == 0 && node.Content != nil
		if isReply && r.Holds(node) {
			rows = append(rows, node)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].StartTsNs < rows[j].StartTsNs })
	return rows
}

// leadNodes 全池中领导者种类的全部节点（task_parse.py:1095）。
func (r *DeliveryRound) leadNodes() []*TrajectoryNode {
	lead := make([]*TrajectoryNode, 0)
	for _, nodes := range r.whole {
		for _, node := range nodes {
			if leadKinds[node.Kind] {
				lead = append(lead, node)
			}
		}
	}
	return lead
}

// deliveryNodes 领导者本轮最后交付步（单元素集合，无则空）（task_parse.py:1065）。
func (r *DeliveryRound) deliveryNodes(reported []string) map[string]bool {
	steps := map[string]bool{}
	for _, reply := range r.Reply() {
		steps[reply[0]] = true
	}
	for _, nodes := range r.whole {
		for _, node := range nodes {
			if leadKinds[node.Kind] && r.Holds(node) && sendsFile(node) {
				steps[node.NodeID] = true
			}
		}
	}
	lead := map[string]*TrajectoryNode{}
	for _, node := range r.leadNodes() {
		lead[node.NodeID] = node
	}
	written := LastWrites(r.whole, r.workspace)
	for _, path := range r.Files(reported) {
		if nodeID, ok := written[path]; ok && lead[nodeID] != nil {
			steps[nodeID] = true
		}
	}
	timed := make([]*TrajectoryNode, 0)
	for nodeID := range steps {
		if node, ok := lead[nodeID]; ok {
			timed = append(timed, node)
		}
	}
	if len(timed) == 0 {
		return map[string]bool{}
	}
	last := timed[0]
	for _, node := range timed[1:] {
		if node.StartTsNs > last.StartTsNs || (node.StartTsNs == last.StartTsNs && node.EndTsNs > last.EndTsNs) {
			last = node
		}
	}
	return map[string]bool{last.NodeID: true}
}

// ──────────────────────────── 非导出函数（规则层助手） ────────────────────────────

// pathHit 一次路径提取命中（路径 + 操作）。
type pathHit struct {
	path      string
	operation string
}

// taskParseArguments 解析工具调用的 arguments（task_parse.py:131）：
// function.arguments 优先，JSON 字符串解码，缺省空映射。
func taskParseArguments(toolCall map[string]any) any {
	var arguments any
	if function, ok := toolCall["function"].(map[string]any); ok {
		arguments = function["arguments"]
	} else {
		arguments = toolCall["arguments"]
	}
	if arguments == nil {
		return map[string]any{}
	}
	return jsonLoose(arguments)
}

// jsonLoose JSON 字符串宽松解码（task_parse.py:122 _json_loads 等价）。
func jsonLoose(value any) any {
	text, isStr := value.(string)
	if !isStr {
		return value
	}
	var parsed any
	if json.Unmarshal([]byte(text), &parsed) != nil {
		return value
	}
	return parsed
}

// toolCallName 取工具调用名（顶层 name 或 function.name）。
func toolCallName(toolCall map[string]any) string {
	if name := stringOf(toolCall["name"]); name != "" {
		return name
	}
	if function, ok := toolCall["function"].(map[string]any); ok {
		return stringOf(function["name"])
	}
	return ""
}

// splitSegments 按引号外的 ;、&&、||、换行切分命令（task_parse.py:140）。
func splitSegments(command string) []string {
	var segments []string
	var current []byte
	var quote byte
	for index := 0; index < len(command); index++ {
		char := command[index]
		if quote != 0 {
			current = append(current, char)
			if char == quote {
				quote = 0
			}
			continue
		}
		if char == '\'' || char == '"' {
			quote = char
			current = append(current, char)
			continue
		}
		if char == ';' || char == '\n' || char == '\r' {
			segments = append(segments, string(current))
			current = current[:0]
			continue
		}
		if (char == '&' || char == '|') && index+1 < len(command) && command[index+1] == char {
			segments = append(segments, string(current))
			current = current[:0]
			index++
			continue
		}
		current = append(current, char)
	}
	if len(current) > 0 {
		segments = append(segments, string(current))
	}
	return segments
}

// stripQuotes 去首尾成对引号（task_parse.py:177）。
func stripQuotes(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && value[0] == value[len(value)-1] && (value[0] == '\'' || value[0] == '"') {
		return value[1 : len(value)-1]
	}
	return value
}

// positionalTokens 位置参数提取（task_parse.py:184）：跳过选项与键值对，
// Windows 下跳过 / 开头的开关。
func positionalTokens(segment string, isWindows bool) []string {
	var tokens []string
	var current []byte
	var quote byte
	for _, char := range []byte(segment) {
		if quote != 0 {
			current = append(current, char)
			if char == quote {
				quote = 0
			}
			continue
		}
		if char == '\'' || char == '"' {
			quote = char
			current = append(current, char)
			continue
		}
		if char == ' ' || char == '\t' || char == '\n' || char == '\r' {
			if len(current) > 0 {
				tokens = append(tokens, stripQuotes(string(current)))
				current = current[:0]
			}
			continue
		}
		current = append(current, char)
	}
	if len(current) > 0 {
		tokens = append(tokens, stripQuotes(string(current)))
	}
	positional := make([]string, 0, len(tokens))
	for _, token := range tokens {
		if strings.HasPrefix(token, "-") {
			continue
		}
		if isWindows && strings.HasPrefix(token, "/") {
			continue
		}
		if strings.Contains(token, "=") && !strings.HasPrefix(token, "/") && !strings.HasPrefix(token, "\\") {
			continue
		}
		positional = append(positional, token)
	}
	return positional
}

// cleanPath 清理路径：去引号、剔除设备路径（task_parse.py:218）。
func cleanPath(path string) *string {
	value := strings.TrimSpace(stripQuotes(path))
	if value == "" {
		return nil
	}
	if devicePathsPattern.MatchString(value) {
		return nil
	}
	return &value
}

// normalizePath 归一化路径（task_parse.py:227）：未解析符号拒绝；Windows
// 形态小写折叠；相对路径挂到 workspace 下。
func normalizePath(path string, workspace *string) *string {
	cleaned := cleanPath(path)
	if cleaned == nil {
		return nil
	}
	if unresolvedPathPattern.MatchString(*cleaned) {
		return nil
	}
	looksWindows := regexp.MustCompile(`^[A-Za-z]:[\\/]`).MatchString(*cleaned) || strings.Contains(*cleaned, "\\")
	normalized := *cleaned
	if looksWindows {
		normalized = strings.ToLower(filepath.Clean(normalized))
	} else {
		normalized = filepath.ToSlash(filepath.Clean(normalized))
	}
	absolute := strings.HasPrefix(normalized, "/") || regexp.MustCompile(`^[A-Za-z]:[\\/]`).MatchString(normalized)
	if !absolute && workspace != nil && *workspace != "" {
		base := *workspace
		normalized = filepath.ToSlash(filepath.Clean(filepath.Join(base, normalized)))
	}
	return &normalized
}

// argumentStrings 提取工具调用参数里的全部字符串（task_parse.py:243，
// 嵌套 dict/list 展开）。
func argumentStrings(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case map[string]any:
		texts := make([]string, 0)
		for _, item := range typed {
			texts = append(texts, argumentStrings(item)...)
		}
		return texts
	case []any:
		texts := make([]string, 0)
		for _, item := range typed {
			texts = append(texts, argumentStrings(item)...)
		}
		return texts
	default:
		return nil
	}
}

// pathExists 判断路径是否存在（文件/目录由调用方传 mode）。
func pathExists(path string, wantDir bool) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if wantDir {
		return info.IsDir()
	}
	return !info.IsDir()
}

// sessionFolders 会话工作过的现有文件夹，最新优先（task_parse.py:268）。
func sessionFolders(nodesBySubagent map[string][]*TrajectoryNode, workspace *string) []string {
	var texts []string
	for _, rows := range nodesBySubagent {
		for _, node := range rows {
			if node.Content != nil {
				texts = append(texts, *node.Content)
			}
			for _, call := range node.ToolCalls {
				texts = append(texts, argumentStrings(taskParseArguments(call))...)
			}
		}
	}
	var folders []string
	seen := make(map[string]bool)
	for index := len(texts) - 1; index >= 0 && len(folders) < folderLimit; index-- {
		for _, match := range absolutePathPattern.FindAllString(texts[index], -1) {
			trimmed := strings.TrimRight(match, ".:")
			path := normalizePath(trimmed, workspace)
			if path == nil {
				continue
			}
			dir := filepath.Dir(*path)
			for _, folder := range []string{*path, dir} {
				if seen[folder] {
					continue
				}
				seen[folder] = true
				if pathExists(folder, true) {
					folders = append(folders, folder)
					break
				}
			}
			if len(folders) >= folderLimit {
				return folders
			}
		}
	}
	return folders
}

// mediaPaths 文本点名的现存图片/视频文件的归一化路径（task_parse.py:296）：
// 绝对路径、~ 展开、workspace 之下；裸名/相对名在会话文件夹中找
// （取最新命中的那个）。
func mediaPaths(text string, workspace *string, folders []string) []string {
	var found []string
	for _, match := range mediaPathPattern.FindAllStringSubmatch(text, -1) {
		raw := match[1]
		loc := mediaPathPattern.FindStringSubmatchIndex(text)
		_ = loc
		path := normalizePath(expandHome(raw), workspace)
		if path == nil {
			continue
		}
		tries := []string{*path}
		relative := !filepath.IsAbs(raw) && !strings.HasPrefix(raw, "~") && !regexp.MustCompile(`^[A-Za-z]:[\\/]`).MatchString(raw)
		if relative {
			for _, folder := range folders {
				joined := normalizePath(filepath.Join(folder, raw), nil)
				if joined != nil {
					tries = append(tries, *joined)
				}
			}
		}
		for _, candidate := range tries {
			if containsString(found, candidate) {
				break
			}
			if pathExists(candidate, false) {
				found = append(found, candidate)
				break
			}
		}
	}
	return found
}

// expandHome 展开 ~ 前缀（os.path.expanduser 等价）。
func expandHome(path string) string {
	if strings.HasPrefix(path, "~/") || path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	return path
}

// extractR0 send_file_to_user 的 abs_file_path_list 解析（task_parse.py:321）。
func extractR0(arguments map[string]any) []string {
	if arguments == nil {
		return nil
	}
	value, exists := arguments["abs_file_path_list"]
	if !exists || value == nil {
		return nil
	}
	parsed := jsonLoose(value)
	if text, isStr := parsed.(string); isStr && text != "" {
		parsed = jsonLoose(text)
	}
	switch typed := parsed.(type) {
	case []any:
		var items []string
		for _, entry := range typed {
			text := stringOf(entry)
			if text != "" {
				items = append(items, text)
			}
		}
		return items
	case string:
		if typed != "" {
			return []string{typed}
		}
	}
	return nil
}

// scanRedirects 扫描引号外的 > / >> 重定向（task_parse.py:335，heredoc 排除）。
func scanRedirects(segment string) []pathHit {
	var result []pathHit
	index := 0
	length := len(segment)
	for index < length {
		char := segment[index]
		if char == '\'' || char == '"' {
			quote := char
			index++
			for index < length && segment[index] != quote {
				index++
			}
			index++
			continue
		}
		if char != '>' {
			index++
			continue
		}
		if index > 0 && strings.ContainsRune("=<>&-", rune(segment[index-1])) {
			index++
			continue
		}
		runEnd := index
		for runEnd < length && segment[runEnd] == '>' {
			runEnd++
		}
		if runEnd < length && segment[runEnd] == '<' {
			index = runEnd
			continue
		}
		cursor := runEnd
		for cursor < length && (segment[cursor] == ' ' || segment[cursor] == '\t') {
			cursor++
		}
		if cursor >= length {
			break
		}
		if segment[cursor] == '\'' || segment[cursor] == '"' {
			quote := segment[cursor]
			cursor++
			start := cursor
			for cursor < length && segment[cursor] != quote {
				cursor++
			}
			result = append(result, pathHit{path: segment[start:cursor], operation: "create"})
			index = cursor + 1
			continue
		}
		start := cursor
		for cursor < length && !isSpaceByte(segment[cursor]) && !strings.ContainsRune(";&|<>", rune(segment[cursor])) {
			cursor++
		}
		result = append(result, pathHit{path: segment[start:cursor], operation: "create"})
		index = cursor
	}
	return result
}

// isSpaceByte 字节级空白判断。
func isSpaceByte(char byte) bool {
	return char == ' ' || char == '\t' || char == '\n' || char == '\r' || char == '\v' || char == '\f'
}

// extractShellPaths 提取 shell 命令的文件路径命中与低置信计数
// （task_parse.py:384）。Windows 工具走 cmd/PowerShell 规则。
func extractShellPaths(toolName, command string) ([]pathHit, int) {
	var created, edited []pathHit
	lowConfidence := 0
	isWindows := toolName == "cmd" || toolName == "powershell" || toolName == "create_terminal"
	for _, segment := range splitSegments(command) {
		if strings.TrimSpace(segment) == "" {
			continue
		}
		if isWindows {
			created = append(created, cmdPaths(segment)...)
			edited = append(edited, psAppendPaths(segment)...)
			created = append(created, psCreatePaths(segment)...)
			continue
		}
		created = append(created, scanRedirects(segment)...)
		for _, match := range teePattern.FindAllStringSubmatch(segment, -1) {
			appendFlag := match[1] != ""
			for _, path := range splitPaths(match[2]) {
				if appendFlag {
					edited = append(edited, pathHit{path: path, operation: "edit"})
				} else {
					created = append(created, pathHit{path: path, operation: "create"})
				}
			}
		}
		if match := touchPattern.FindStringSubmatch(segment); match != nil {
			for _, path := range splitPaths(match[len(match)-1]) {
				created = append(created, pathHit{path: path, operation: "create"})
			}
		}
		if match := mkdirPattern.FindStringSubmatch(segment); match != nil {
			for _, path := range splitPaths(match[len(match)-1]) {
				created = append(created, pathHit{path: path, operation: "create"})
			}
		}
		for _, pattern := range []*regexp.Regexp{cpPattern, mvPattern} {
			if pattern.MatchString(segment) {
				positional := positionalTokens(segment, false)
				if len(positional) >= 2 {
					created = append(created, pathHit{path: positional[len(positional)-1], operation: "create"})
				}
			}
		}
		if lnPattern.MatchString(segment) {
			positional := positionalTokens(segment, false)
			if len(positional) >= 2 {
				created = append(created, pathHit{path: positional[len(positional)-1], operation: "create"})
			}
		}
		for _, pattern := range []*regexp.Regexp{sedIPattern, perlIPattern, gawkIPattern} {
			if pattern.MatchString(segment) {
				positional := positionalTokens(segment, false)
				if len(positional) > 0 {
					edited = append(edited, pathHit{path: positional[len(positional)-1], operation: "edit"})
				}
			}
		}
		if match := sortPattern.FindStringSubmatch(segment); match != nil {
			created = append(created, pathHit{path: match[1], operation: "create"})
		}
		if match := truncatePattern.FindStringSubmatch(segment); match != nil {
			created = append(created, pathHit{path: match[1], operation: "create"})
		}
		if match := ddPattern.FindStringSubmatch(segment); match != nil {
			created = append(created, pathHit{path: match[1], operation: "create"})
		}
		if match := downloadPattern.FindStringSubmatch(segment); match != nil {
			created = append(created, pathHit{path: match[1], operation: "create"})
		}
		if dos2unixPattern.MatchString(segment) {
			positional := positionalTokens(segment, false)
			if len(positional) >= 2 {
				edited = append(edited, pathHit{path: positional[1], operation: "edit"})
			}
		}
		if patchPattern.MatchString(segment) || tarXPattern.MatchString(segment) || unzipPattern.MatchString(segment) {
			lowConfidence++
		}
		if pyOpenPattern.MatchString(segment) {
			lowConfidence++
		}
	}
	return append(created, edited...), lowConfidence
}

// splitPaths 按空白切分路径列表（task_parse.py:442）。
func splitPaths(value string) []string {
	var paths []string
	for _, part := range strings.Fields(value) {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			paths = append(paths, trimmed)
		}
	}
	return paths
}

// cmdPaths Windows cmd 规则（task_parse.py:446）。
func cmdPaths(segment string) []pathHit {
	var result []pathHit
	if match := fsutilPattern.FindStringSubmatch(segment); match != nil {
		result = append(result, pathHit{path: match[1], operation: "create"})
	}
	if match := certutilPattern.FindStringSubmatch(segment); match != nil {
		result = append(result, pathHit{path: match[1], operation: "create"})
	}
	for _, pattern := range []*regexp.Regexp{copyPattern, movePattern, renPattern, mdPattern} {
		if pattern.MatchString(segment) {
			positional := positionalTokens(segment, true)
			if len(positional) >= 3 {
				result = append(result, pathHit{path: positional[2], operation: "create"})
			} else if mdPattern.MatchString(segment) && len(positional) >= 2 {
				result = append(result, pathHit{path: positional[1], operation: "create"})
			}
		}
	}
	return result
}

// psAppendPaths PowerShell 追加规则（task_parse.py:466）。
func psAppendPaths(segment string) []pathHit {
	var result []pathHit
	for _, match := range psAppendPattern.FindAllStringSubmatch(segment, -1) {
		result = append(result, pathHit{path: match[1], operation: "edit"})
	}
	return result
}

// psCreatePaths PowerShell 创建规则（task_parse.py:476）。
func psCreatePaths(segment string) []pathHit {
	var result []pathHit
	for _, pattern := range []*regexp.Regexp{psWritePattern, psNewItemPattern, psExportPattern} {
		match := pattern.FindStringSubmatch(segment)
		if match == nil {
			continue
		}
		if flag := psFlagPath.FindStringSubmatch(segment); flag != nil {
			result = append(result, pathHit{path: flag[1], operation: "create"})
			continue
		}
		positional := positionalTokens(segment, true)
		if len(positional) >= 2 {
			result = append(result, pathHit{path: positional[1], operation: "create"})
		}
	}
	for _, match := range dotnetIOPattern.FindAllStringSubmatch(segment, -1) {
		operation := "edit"
		if strings.Contains(strings.ToLower(match[0]), "write") {
			operation = "create"
		}
		result = append(result, pathHit{path: match[2], operation: operation})
	}
	if psCopyPattern.MatchString(segment) {
		if destination := psDestinationTest.FindStringSubmatch(segment); destination != nil {
			result = append(result, pathHit{path: destination[1], operation: "create"})
		} else {
			positional := positionalTokens(segment, true)
			if len(positional) >= 2 {
				result = append(result, pathHit{path: positional[len(positional)-1], operation: "create"})
			}
		}
	}
	return result
}

// clockOf 节点起点的 [HH:MM:SS]（UTC）（task_parse.py:699）。
func clockOf(node *TrajectoryNode) string {
	if node.StartTsNs == 0 {
		return ""
	}
	return time.Unix(node.StartTsNs/1e9, 0).UTC().Format(" [15:04:05]")
}

// nodeLine 节点单行渲染（task_parse.py:706）：有 tool_calls 时附 JSON。
func nodeLine(node *TrajectoryNode, limit int) string {
	text := derefString(node.Content)
	if len(node.ToolCalls) > 0 {
		text = text + "\ntool_calls: " + dumpsNoEscape(node.ToolCalls)
	}
	return truncate(text, limit)
}

// responseContentPreview 响应正文预览（task_parse.py:711）。
func responseContentPreview(response TaskParseResponse) *string {
	if response.Content == nil {
		return nil
	}
	preview := truncate(*response.Content, 100)
	if preview == "" {
		return nil
	}
	return &preview
}

// responseToolCalls 归一响应的工具调用列表（task_parse.py:916）。
func responseToolCalls(response TaskParseResponse) []map[string]any {
	if len(response.ToolCalls) == 0 {
		return nil
	}
	return response.ToolCalls
}

// toolCallNames 工具调用名列表。
func toolCallNames(calls []map[string]any) []string {
	names := make([]string, 0, len(calls))
	for _, call := range calls {
		names = append(names, toolCallName(call))
	}
	return names
}

// artifactText 按节点 id 找正文（task_parse.py:932）。
func artifactText(nodesBySubagent map[string][]*TrajectoryNode, nodeID string) *string {
	for _, nodes := range nodesBySubagent {
		for _, node := range nodes {
			if node.NodeID == nodeID {
				return node.Content
			}
		}
	}
	return nil
}

// userFeedbackTexts 模型判为工作反馈的用户消息文本（task_parse.py:940）；
// 模型未表态返回 nil。
func userFeedbackTexts(calls []map[string]any, userRequests [][2]string) []string {
	var reported []map[string]any
	for _, call := range calls {
		if toolCallName(call) == "report_user_feedback" {
			reported = append(reported, call)
		}
	}
	if len(reported) == 0 {
		return nil
	}
	byID := map[string]string{}
	for _, request := range userRequests {
		byID[request[0]] = request[1]
	}
	texts := make([]string, 0)
	for _, call := range reported {
		args, _ := taskParseArguments(call).(map[string]any)
		if args == nil {
			continue
		}
		for _, nodeIDAny := range listOf(args["node_ids"]) {
			text := byID[stringOf(nodeIDAny)]
			if text != "" && !containsString(texts, text) {
				texts = append(texts, text)
			}
		}
	}
	return texts
}

// isTeamInternal 节点是否属于团队成员：其消息发给领导者而非用户
// （task_parse.py:956）。
func isTeamInternal(nodesBySubagent map[string][]*TrajectoryNode, nodeID string) bool {
	for _, nodes := range nodesBySubagent {
		for _, node := range nodes {
			if node.NodeID == nodeID && node.Kind == teamMemberKind {
				return true
			}
		}
	}
	return false
}

// requirementsOf 模型上报的现行需求清单（task_parse.py:1025）；
// 未表态返回 nil；同文本去重。
func requirementsOf(calls []map[string]any) []map[string]any {
	var reported []map[string]any
	for _, call := range calls {
		if toolCallName(call) == "report_requirements" {
			reported = append(reported, call)
		}
	}
	if len(reported) == 0 {
		return nil
	}
	items := make([]map[string]any, 0)
	for _, call := range reported {
		args, _ := taskParseArguments(call).(map[string]any)
		if args == nil {
			continue
		}
		for _, itemAny := range listOf(args["items"]) {
			var text string
			var corrected bool
			if item, isMap := itemAny.(map[string]any); isMap {
				text = strings.TrimSpace(stringOf(item["text"]))
				corrected = item["corrected"] == true
			} else {
				text = strings.TrimSpace(stringOf(itemAny))
			}
			if text == "" {
				continue
			}
			duplicate := false
			for _, existing := range items {
				if existing["text"] == text {
					duplicate = true
					break
				}
			}
			if !duplicate {
				items = append(items, map[string]any{"text": text, "corrected": corrected})
			}
		}
	}
	return items
}

// sendsFile 节点是否调用了 send_file_to_user（task_parse.py:1035）。
func sendsFile(node *TrajectoryNode) bool {
	for _, call := range node.ToolCalls {
		if toolCallName(call) == r0Tool {
			return true
		}
	}
	return false
}

// namedUserMessage 模型以指定工具指名的用户消息 id（须属于用户原话）
// （task_parse.py:1157）。
func namedUserMessage(calls []map[string]any, tool string, userRequests [][2]string) *string {
	ids := map[string]bool{}
	for _, request := range userRequests {
		ids[request[0]] = true
	}
	for _, call := range calls {
		if toolCallName(call) != tool {
			continue
		}
		args, _ := taskParseArguments(call).(map[string]any)
		nodeID := ""
		if args != nil {
			nodeID = stringOf(args["node_id"])
		}
		if ids[nodeID] {
			return &nodeID
		}
	}
	return nil
}

// functionTool 构造 function 工具声明。
func functionTool(name, description string, parameters map[string]any) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": description,
			"parameters":  parameters,
		},
	}
}

// requestTextsOf 用户原话文本列表。
func requestTextsOf(requests [][2]string) []string {
	texts := make([]string, 0, len(requests))
	for _, request := range requests {
		texts = append(texts, request[1])
	}
	return texts
}
