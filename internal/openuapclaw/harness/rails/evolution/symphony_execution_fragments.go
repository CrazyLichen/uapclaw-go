// symphony_execution_fragments.go 执行片段投影（纯函数，SDD-0006 canonical trajectory）。
// 一比一对齐 openjiuwen/harness/rails/evolution/symphony_execution_fragments.py（844 行）。
//
// 每个片段（fragment）是一次 invoke 内、按 trace 寻址的候选能力执行窗口：
// span_ids 只引用随附的 canonical trajectory；片段不是图边、不是能力采纳
// 决策、也不是工具参数/结果的拷贝。

package evolution

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SymphonyExecutionFragment 一次 invoke 局部、可按 trace 寻址的候选能力窗口。
// Python: symphony_execution_fragments.py:40。
type SymphonyExecutionFragment struct {
	// FragmentID 片段标识
	FragmentID string
	// CapabilityType 能力类型（skill/tool/subagent）
	CapabilityType string
	// CapabilityName 能力名（可为空）
	CapabilityName string
	// TraceID 轨迹标识
	TraceID string
	// AnchorSpanID 锚 span 标识
	AnchorSpanID string
	// BranchSpanID 分支 span 标识
	BranchSpanID string
	// SpanIDs 窗口内 span 标识（按轨迹序）
	SpanIDs []string
	// ContinuityIndex 轨迹段序号
	ContinuityIndex int
}

// SymphonyContinuity 一段轨迹续跑（对齐 Python tuple[int, Trajectory]）。
type SymphonyContinuity struct {
	// Index 段序号
	Index int
	// Trajectory 规范轨迹
	Trajectory *trajectory.Trajectory
}

// spanTopology 分支与后代索引（Skill 窗口投影共享）。
// Python: _SpanTopology。
type spanTopology struct {
	// children 身份 → 子身份（按轨迹序）
	children map[[2]string][][2]string
	// branches 身份 → 所属分支身份
	branches map[[2]string][2]string
}

// skillExecutionWindow 一个显式执行 Skill 的相关索引。
// Python: _SkillExecutionWindow。
type skillExecutionWindow struct {
	// branch 所属分支
	branch [2]string
	// executionSpans 显式归属的执行 span 集
	executionSpans map[[2]string]struct{}
	// scriptSpanOwners span 身份 → 脚本归属锚（nil=歧义）
	scriptSpanOwners map[[2]string]*[2]string
	// anchors 生效锚序列（(身份, 技能名)）
	anchors [][2]any
	// byIdentity 身份 → span
	byIdentity map[[2]string]trajectory.Span
	// topology 拓扑索引
	topology spanTopology
}

// shellSegment 一段未加引号边界的命令（对齐 Python (operator, command) 元组）。
type shellSegment struct {
	// operator 前置边界算子（&&/||/;/nil）
	operator *string
	// command 命令文本
	command string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// composeToolName 编排工具名
	composeToolName = "symphony_compose_graph"
	// skillToolName 技能工具名
	skillToolName = "skill_tool"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// subagentDispatchTools 子代理派发工具集。
// Python: _SUBAGENT_DISPATCH_TOOLS。
var subagentDispatchTools = map[string]struct{}{
	"task_tool": {}, "subagent_spawn": {}, "sessions_spawn": {},
}

// observabilityTruncatedSuffixRe 已知观测截断后缀（完整匹配一次）。
// Python: _OBSERVABILITY_TRUNCATED_SUFFIX。
var observabilityTruncatedSuffixRe = regexp.MustCompile(
	`\.\.\.(?:<truncated [1-9]\d* chars>|<OTel attribute truncated: [1-9]\d* chars omitted>)$`,
)

// truncatedJSONSuccessPrefixRe 标准截断前缀 `{"success": true`。
// Python: _TRUNCATED_JSON_SUCCESS_PREFIX。
var truncatedJSONSuccessPrefixRe = regexp.MustCompile(
	`(?i)^\s*\{\s*"success"\s*:\s*true(?:\s*,|\s*\})`,
)

// explicitSuccessRe 非结构化文本里的显式成功标记。
// Python: _explicit_success 内联正则。
var explicitSuccessRe = regexp.MustCompile(`(?i)(?:^|[\s,{])success\s*[=:]\s*true\b`)

// explicitErrorRe 非结构化文本里的 error= 取值。
var explicitErrorRe = regexp.MustCompile(`(?i)(?:^|\s)error\s*=\s*([^\s]+)`)

// shellCDDirectoryRe `cd [--] 目录` 全串匹配。
var shellCDDirectoryRe = regexp.MustCompile(`^cd(?:\s+--)?\s+(?:"([^"]+)"|'([^']+)'|([^\s]+))$`)

// relativeScriptsRe 相对脚本引用本体（lookbehind 以「前导字符检查」等价）。
// Python: `(?<![A-Za-z0-9_./-])scripts(?:/|\b)`。
var relativeScriptsRe = regexp.MustCompile(`scripts(?:/|\b)`)

// forbiddenScriptPrefixChars 技能脚本绝对引用的禁止前导字符集。
// Python lookbehind `(?<![A-Za-z0-9_.-])`。
var forbiddenScriptPrefixChars = prefixCharSet(
	"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._-")

// forbiddenScriptPrefixRelative 相对脚本引用的禁止前导字符集（多含 `/`）。
// Python lookbehind `(?<![A-Za-z0-9_./-])`。
var forbiddenScriptPrefixRelative = prefixCharSet(
	"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._-/")

// ──────────────────────────── 导出函数 ────────────────────────────

// ProjectSymphonyExecutionFragments 从干净快照投影不可变执行片段引用。
// Python: project_symphony_execution_fragments。
// 每个 continuity 独立处理，使被拒收的采集增量不会让 Skill 窗口跨过
// 执行中未知部分存活。
func ProjectSymphonyExecutionFragments(
	continuities []SymphonyContinuity,
	teamMembersOnly bool,
) []SymphonyExecutionFragment {
	ordered := make([]SymphonyContinuity, len(continuities))
	copy(ordered, continuities)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Index < ordered[j].Index })
	fragments := []SymphonyExecutionFragment{}
	for _, continuity := range ordered {
		fragments = append(fragments,
			projectContinuity(continuity.Index, continuity.Trajectory, teamMembersOnly)...)
	}
	return fragments
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// projectContinuity 投影单段轨迹（Python: _project_continuity）。
func projectContinuity(
	continuityIndex int,
	traj *trajectory.Trajectory,
	teamMembersOnly bool,
) []SymphonyExecutionFragment {
	if traj == nil {
		return nil
	}
	var spans []trajectory.Span
	for _, span := range trajectory.IterSpans(traj.ToOTLP()) {
		if trajectory.SpanIdentityOf(span) != nil {
			spans = append(spans, span)
		}
	}
	if len(spans) == 0 {
		return nil
	}
	sortSpansBySortKey(spans)
	byIdentity := make(map[[2]string]trajectory.Span, len(spans))
	for _, span := range spans {
		byIdentity[spanIdentityKey(span)] = span
	}
	parents := make(map[[2]string]*[2]string, len(byIdentity))
	for identity, span := range byIdentity {
		parents[identity] = parentIdentity(span, byIdentity)
	}
	if hasParentCycle(parents) {
		return nil
	}
	children := make(map[[2]string][][2]string, len(byIdentity))
	for identity, parent := range parents {
		if parent != nil {
			children[*parent] = append(children[*parent], identity)
		}
	}
	for _, descendants := range children {
		sortIdentitiesBySpan(descendants, byIdentity)
	}

	if teamMembersOnly {
		return teamMemberFragments(continuityIndex, byIdentity, children, parents)
	}

	branches := branchIdentities(byIdentity, parents)
	fragments := skillFragments(continuityIndex, byIdentity, children, branches)
	fragments = append(fragments,
		toolAndSubagentFragments(continuityIndex, byIdentity, children, branches)...)
	sort.SliceStable(fragments, func(i, j int) bool {
		left := fragmentSortKey(fragments[i], byIdentity)
		right := fragmentSortKey(fragments[j], byIdentity)
		if cmp := compareSortKeys(left, right); cmp != 0 {
			return cmp < 0
		}
		return fragments[i].CapabilityType < fragments[j].CapabilityType
	})
	return fragments
}

// teamMemberFragments 只投影 Team 成员 agent span（排除嵌套本地 subagent）。
// Python: _team_member_fragments。
func teamMemberFragments(
	continuityIndex int,
	byIdentity map[[2]string]trajectory.Span,
	children map[[2]string][][2]string,
	parents map[[2]string]*[2]string,
) []SymphonyExecutionFragment {
	rootsByTrace := map[string][][2]string{}
	for identity := range byIdentity {
		if parents[identity] == nil {
			rootsByTrace[identity[0]] = append(rootsByTrace[identity[0]], identity)
		}
	}
	if len(rootsByTrace) == 0 {
		return nil
	}
	fragments := []SymphonyExecutionFragment{}
	for identity, span := range byIdentity {
		if trajectory.SpanCategory(span) != "agent" {
			continue
		}
		memberID := strings.TrimSpace(stringText(spanAttributes(span)[obs.ATMemberName]))
		if memberID == "" {
			continue
		}
		traceRoots := rootsByTrace[identity[0]]
		if len(traceRoots) == 0 {
			continue
		}
		traceBranch := minIdentity(traceRoots, byIdentity)
		descendants := descendantsBeforeBoundary(
			map[[2]string]struct{}{identity: {}}, nil, byIdentity, children)
		fragments = append(fragments, newFragment(
			continuityIndex, "subagent", memberID,
			identity, traceBranch, orderedSpanIDs(descendants, byIdentity),
		))
	}
	sort.SliceStable(fragments, func(i, j int) bool {
		return compareSortKeys(
			fragmentSortKey(fragments[i], byIdentity),
			fragmentSortKey(fragments[j], byIdentity)) < 0
	})
	return fragments
}

// parentIdentity 解析父身份（Python: _parent_identity）。
func parentIdentity(
	span trajectory.Span,
	byIdentity map[[2]string]trajectory.Span,
) *[2]string {
	identity := spanIdentityKey(span)
	parentSpanID := strings.TrimSpace(stringText(span["parentSpanId"]))
	if parentSpanID == "" {
		return nil
	}
	parent := [2]string{identity[0], parentSpanID}
	if _, ok := byIdentity[parent]; ok {
		return &parent
	}
	return nil
}

// hasParentCycle 任何祖先遍历前以线性时间探测畸形父环。
// Python: _has_parent_cycle。
func hasParentCycle(parents map[[2]string]*[2]string) bool {
	finished := map[[2]string]struct{}{}
	for identity := range parents {
		path := map[[2]string]struct{}{}
		current := identity
		for {
			if _, done := finished[current]; done {
				break
			}
			if _, seen := path[current]; seen {
				return true
			}
			path[current] = struct{}{}
			parent := parents[current]
			if parent == nil {
				break
			}
			current = *parent
		}
		for key := range path {
			finished[key] = struct{}{}
		}
	}
	return false
}

// branchIdentities 返回每个 span 的原生 agent/task/root 分支。
// Python: _branch_identities。
func branchIdentities(
	byIdentity map[[2]string]trajectory.Span,
	parents map[[2]string]*[2]string,
) map[[2]string][2]string {
	orphanSteps := orphanStepBranches(byIdentity)
	result := make(map[[2]string][2]string, len(byIdentity))
	for identity := range byIdentity {
		current := identity
		taskCandidate := [2]string{}
		hasTaskCandidate := false
		root := identity
		for {
			currentSpan := byIdentity[current]
			category := trajectory.SpanCategory(currentSpan)
			if category == "agent" && !isStepWrapper(currentSpan) {
				result[identity] = current
				break
			}
			if category == "task" && !hasTaskCandidate {
				taskCandidate = current
				hasTaskCandidate = true
			}
			parent := parents[current]
			if parent == nil {
				root = current
				if hasTaskCandidate {
					result[identity] = taskCandidate
				} else if branch, ok := orphanSteps[root]; ok {
					result[identity] = branch
				} else {
					result[identity] = root
				}
				break
			}
			current = *parent
		}
	}
	return result
}

// orphanStepBranches 在共享 invoke 父未被采集时归组 step wrapper。
// Python: _orphan_step_branches。
func orphanStepBranches(
	byIdentity map[[2]string]trajectory.Span,
) map[[2]string][2]string {
	grouped := map[[2]string][][2]string{}
	for identity, span := range byIdentity {
		parentSpanID := strings.TrimSpace(stringText(span["parentSpanId"]))
		parent := [2]string{identity[0], parentSpanID}
		_, parentCaptured := byIdentity[parent]
		if isStepWrapper(span) && parentSpanID != "" && !parentCaptured {
			grouped[parent] = append(grouped[parent], identity)
		}
	}
	result := make(map[[2]string][2]string, len(grouped))
	for _, identities := range grouped {
		branch := minIdentity(identities, byIdentity)
		for _, identity := range identities {
			result[identity] = branch
		}
	}
	return result
}

// isStepWrapper 判断 agent 命名的 span 是否为迭代而非分支。
// Python: _is_step_wrapper。
func isStepWrapper(span trajectory.Span) bool {
	return strings.TrimSpace(stringText(spanAttributes(span)[obs.UCTrajectoryRecordKind])) == "step"
}

// skillFragments 投影 skill 片段（Python: _skill_fragments）。
func skillFragments(
	continuityIndex int,
	byIdentity map[[2]string]trajectory.Span,
	children map[[2]string][][2]string,
	branches map[[2]string][2]string,
) []SymphonyExecutionFragment {
	topology := spanTopology{children: children, branches: branches}
	anchorsByBranch := map[[2]string][][2]any{}
	for identity, span := range byIdentity {
		skillName := effectiveSkillName(span)
		if skillName != nil {
			anchorsByBranch[branches[identity]] = append(
				anchorsByBranch[branches[identity]], [2]any{identity, *skillName})
		}
	}

	fragments := []SymphonyExecutionFragment{}
	for branch, anchors := range anchorsByBranch {
		sort.SliceStable(anchors, func(i, j int) bool {
			return compareSortKeys(
				trajectory.SpanSortKeyOf(byIdentity[anchors[i][0].([2]string)]),
				trajectory.SpanSortKeyOf(byIdentity[anchors[j][0].([2]string)])) < 0
		})
		effectiveAnchors := [][2]any{}
		for position, item := range anchors {
			skillName := item[1].(string)
			if position == 0 || anchors[position-1][1].(string) != skillName {
				effectiveAnchors = append(effectiveAnchors, item)
			}
		}
		ownedSpanIDs, scriptSpanOwners := explicitSkillExecutionSpanIDs(
			effectiveAnchors, branch, byIdentity, branches)
		for position, item := range effectiveAnchors {
			anchor := item[0].([2]string)
			skillName := item[1].(string)
			var spanIDs []string
			if explicitSpanIDs := ownedSpanIDs[anchor]; len(explicitSpanIDs) > 0 {
				spanIDs = skillExecutionSpanWindow(anchor, skillExecutionWindow{
					branch:           branch,
					executionSpans:   explicitSpanIDs,
					scriptSpanOwners: scriptSpanOwners,
					anchors:          effectiveAnchors,
					byIdentity:       byIdentity,
					topology:         topology,
				})
			} else {
				nextPosition := position + 1
				nextBoundary := [2]string{}
				hasBoundary := false
				for _, later := range effectiveAnchors[nextPosition:] {
					if later[1].(string) != skillName {
						nextBoundary = later[0].([2]string)
						hasBoundary = true
						break
					}
				}
				spanIDs = skillWindowSpanIDs(anchor, branch, nextBoundary, hasBoundary, byIdentity, topology)
				spanIDs = excludeForeignScriptSpans(spanIDs, anchor, scriptSpanOwners, byIdentity, topology)
			}
			fragments = append(fragments, newFragment(
				continuityIndex, "skill", skillName, anchor, branch, spanIDs,
			))
		}
	}
	return fragments
}

// explicitSkillExecutionSpanIDs 把显式 `<skill>/scripts/` 引用归属到其最近一次读。
// Python: _explicit_skill_execution_span_ids。
// 技能读取常在任何命令运行前批量发生；历史「读到下一次读」窗口会把执行命令
// 归给碰巧最近被读的不相关 Skill。点名技能脚本的命令是更强的局部证据，因此
// 改挂到同一 Skill 最近一次生效读上。这仍限 trace 局部，且不把技能读取当作
// 执行证明。
func explicitSkillExecutionSpanIDs(
	anchors [][2]any,
	branch [2]string,
	byIdentity map[[2]string]trajectory.Span,
	branches map[[2]string][2]string,
) (map[[2]string]map[[2]string]struct{}, map[[2]string]*[2]string) {
	result := map[[2]string]map[[2]string]struct{}{}
	owners := map[[2]string]*[2]string{}
	seenNames := map[string]struct{}{}
	skillNames := []string{}
	for _, item := range anchors {
		name := item[1].(string)
		if _, ok := seenNames[name]; !ok {
			seenNames[name] = struct{}{}
			skillNames = append(skillNames, name)
		}
	}
	for identity, span := range byIdentity {
		if branches[identity] != branch || trajectory.SpanCategory(span) != "tool" {
			continue
		}
		referenced := []string{}
		for _, name := range skillNames {
			if toolReferencesSkillScript(span, name) {
				referenced = append(referenced, name)
			}
		}
		if len(referenced) == 0 {
			continue
		}
		if len(referenced) != 1 {
			owners[identity] = nil
			continue
		}
		skillName := referenced[0]
		spanOrder := trajectory.SpanSortKeyOf(span)
		var eligibleAnchors [][2]string
		for _, item := range anchors {
			candidateAnchor := item[0].([2]string)
			candidateName := item[1].(string)
			if candidateName != skillName {
				continue
			}
			if compareSortKeys(trajectory.SpanSortKeyOf(byIdentity[candidateAnchor]), spanOrder) <= 0 {
				eligibleAnchors = append(eligibleAnchors, candidateAnchor)
			}
		}
		if len(eligibleAnchors) == 0 {
			owners[identity] = nil
			continue
		}
		latestAnchor := eligibleAnchors[0]
		latestOrder := trajectory.SpanSortKeyOf(byIdentity[latestAnchor])
		for _, candidateAnchor := range eligibleAnchors[1:] {
			order := trajectory.SpanSortKeyOf(byIdentity[candidateAnchor])
			if compareSortKeys(order, latestOrder) > 0 {
				latestAnchor = candidateAnchor
				latestOrder = order
			}
		}
		anchorCopy := latestAnchor
		owners[identity] = &anchorCopy
		if result[latestAnchor] == nil {
			result[latestAnchor] = map[[2]string]struct{}{}
		}
		result[latestAnchor][identity] = struct{}{}
	}
	return result, owners
}

// skillExecutionSpanWindow 保留 Skill 局部区间并排除他人拥有的工作。
// Python: _skill_execution_span_window。
func skillExecutionSpanWindow(anchor [2]string, window skillExecutionWindow) []string {
	branch := window.branch
	byIdentity := window.byIdentity
	firstOrder := trajectory.SpanSortKeyOf(byIdentity[anchor])
	lastOrder := firstOrder
	first := true
	for identity := range window.executionSpans {
		order := trajectory.SpanSortKeyOf(byIdentity[identity])
		if first || compareSortKeys(order, lastOrder) > 0 {
			lastOrder = order
			first = false
		}
	}
	selected := map[[2]string]struct{}{}
	for identity, span := range byIdentity {
		if branchOf(window.topology.branches, identity) == branch &&
			compareSortKeys(firstOrder, trajectory.SpanSortKeyOf(span)) <= 0 &&
			compareSortKeys(trajectory.SpanSortKeyOf(span), lastOrder) <= 0 {
			selected[identity] = struct{}{}
		}
	}
	excludedRoots := map[[2]string]struct{}{}
	for _, item := range window.anchors {
		candidateAnchor := item[0].([2]string)
		if candidateAnchor == anchor {
			continue
		}
		if _, inSelected := selected[candidateAnchor]; inSelected {
			excludedRoots[candidateAnchor] = struct{}{}
		}
	}
	for identity, owner := range window.scriptSpanOwners {
		if _, inSelected := selected[identity]; inSelected && (owner == nil || *owner != anchor) {
			excludedRoots[identity] = struct{}{}
		}
	}
	excluded := descendantsBeforeBoundary(excludedRoots, nil, byIdentity, window.topology.children)
	for identity := range excluded {
		delete(selected, identity)
	}
	selected[anchor] = struct{}{}
	selected[branch] = struct{}{}
	filtered := map[[2]string]struct{}{}
	for identity := range selected {
		if branchOf(window.topology.branches, identity) == branch {
			filtered[identity] = struct{}{}
		}
	}
	return orderedSpanIDs(filtered, byIdentity)
}

// excludeForeignScriptSpans 从回退窗口移除显式外来或歧义脚本工作。
// Python: _exclude_foreign_script_spans。
func excludeForeignScriptSpans(
	spanIDs []string,
	anchor [2]string,
	owners map[[2]string]*[2]string,
	byIdentity map[[2]string]trajectory.Span,
	topology spanTopology,
) []string {
	traceID := anchor[0]
	selected := map[[2]string]struct{}{}
	for _, spanID := range spanIDs {
		identity := [2]string{traceID, spanID}
		if _, ok := byIdentity[identity]; ok {
			selected[identity] = struct{}{}
		}
	}
	excludedRoots := map[[2]string]struct{}{}
	for identity, owner := range owners {
		if _, inSelected := selected[identity]; inSelected && (owner == nil || *owner != anchor) {
			excludedRoots[identity] = struct{}{}
		}
	}
	excluded := descendantsBeforeBoundary(excludedRoots, nil, byIdentity, topology.children)
	for identity := range excluded {
		delete(selected, identity)
	}
	return orderedSpanIDs(selected, byIdentity)
}

// toolReferencesSkillScript 工具调用是否点名技能脚本。
// Python: _tool_references_skill_script。
func toolReferencesSkillScript(span trajectory.Span, skillName string) bool {
	toolCall := trajectory.ReadToolCall(span)
	if canonicalToolName(toolCall["name"]) == skillToolName {
		return false
	}
	for _, value := range traceTextValues(toolCall["input"]) {
		if referencesSkillScriptPath(value, skillName) {
			return true
		}
		if referencesRelativeSkillScript(value, skillName) {
			return true
		}
	}
	return false
}

// referencesSkillScriptPath 绝对路径引用。
// Python: `(?<![A-Za-z0-9_.-])NAME/scripts(?:/|\b)`（lookbehind 以
// 「匹配位置前导字符检查」等价，RE2 不支持环视）。
func referencesSkillScriptPath(value string, skillName string) bool {
	pattern := regexp.MustCompile(regexp.QuoteMeta(skillName) + `/scripts(?:/|\b)`)
	return matchWithPrefixCheck(value, pattern, forbiddenScriptPrefixChars) != nil
}

// referencesRelativeSkillScript 在活跃 shell `cd` 作用域下识别相对脚本引用。
// Python: _references_relative_skill_script。
func referencesRelativeSkillScript(value string, skillName string) bool {
	activeDirectories := map[string]struct{}{}
	for _, segment := range shellCommandSegments(value) {
		directory := shellCDDirectory(segment.command)
		if directory != nil {
			if segment.operator != nil && *segment.operator == "||" {
				activeDirectories[*directory] = struct{}{}
			} else {
				activeDirectories = map[string]struct{}{*directory: struct{}{}}
			}
			continue
		}
		if matchWithPrefixCheck(segment.command, relativeScriptsRe, forbiddenScriptPrefixRelative) == nil {
			continue
		}
		for path := range activeDirectories {
			normalized := strings.TrimRight(strings.ReplaceAll(path, "\\", "/"), "/")
			lastSegment := normalized
			if idx := strings.LastIndex(normalized, "/"); idx >= 0 {
				lastSegment = normalized[idx+1:]
			}
			if lastSegment == skillName {
				return true
			}
		}
	}
	return false
}

// matchWithPrefixCheck 执行正则并对每个匹配位置做前导字符检查
// （Python lookbehind 等价：匹配起点为串首，或前导字符不在禁止集内）。
// 返回首个通过检查的匹配区间；无通过返回 nil。
func matchWithPrefixCheck(value string, pattern *regexp.Regexp, forbidden map[byte]struct{}) []int {
	for _, loc := range pattern.FindAllStringIndex(value, -1) {
		if loc[0] == 0 {
			return loc
		}
		if _, hit := forbidden[value[loc[0]-1]]; !hit {
			return loc
		}
	}
	return nil
}

// shellCommandSegments 只按未加引号的 `&&`、`||`、`;` 边界切分。
// Python: _shell_command_segments。
func shellCommandSegments(value string) []shellSegment {
	result := []shellSegment{}
	start := 0
	var operator *string
	var quote *byte
	escaped := false
	index := 0
	for index < len(value) {
		char := value[index]
		if escaped {
			escaped = false
			index++
			continue
		}
		if char == '\\' && (quote == nil || *quote != '\'') {
			escaped = true
			index++
			continue
		}
		if quote != nil {
			if char == *quote {
				quote = nil
			}
			index++
			continue
		}
		if char == '\'' || char == '"' {
			q := char
			quote = &q
			index++
			continue
		}
		boundary := ""
		for _, item := range []string{"&&", "||", ";"} {
			if strings.HasPrefix(value[index:], item) {
				boundary = item
				break
			}
		}
		if boundary == "" {
			index++
			continue
		}
		command := strings.TrimSpace(value[start:index])
		if command != "" {
			result = append(result, shellSegment{operator: operator, command: command})
		}
		b := boundary
		operator = &b
		index += len(boundary)
		start = index
	}
	command := strings.TrimSpace(value[start:])
	if command != "" {
		result = append(result, shellSegment{operator: operator, command: command})
	}
	return result
}

// shellCDDirectory 解析 `cd` 命令目标目录。
// Python: _shell_cd_directory。
func shellCDDirectory(command string) *string {
	match := shellCDDirectoryRe.FindStringSubmatch(strings.TrimSpace(command))
	if match == nil {
		return nil
	}
	for _, group := range match[1:] {
		if group != "" {
			value := group
			return &value
		}
	}
	return nil
}

// traceTextValues 从解码或序列化 trace 载荷返回文本叶值。
// Python: _trace_text_values。
func traceTextValues(value any) []string {
	if text, ok := value.(string); ok {
		var decoded any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			return []string{text}
		}
		return traceTextValues(decoded)
	}
	if mapping, ok := value.(map[string]any); ok {
		result := []string{}
		for _, item := range mapping {
			result = append(result, traceTextValues(item)...)
		}
		return result
	}
	if list, ok := value.([]any); ok {
		result := []string{}
		for _, item := range list {
			result = append(result, traceTextValues(item)...)
		}
		return result
	}
	return nil
}

// skillWindowSpanIDs 回退窗口：锚到下一技能边界。
// Python: _skill_window_span_ids。
func skillWindowSpanIDs(
	anchor [2]string,
	branch [2]string,
	boundary [2]string,
	hasBoundary bool,
	byIdentity map[[2]string]trajectory.Span,
	topology spanTopology,
) []string {
	anchorOrder := trajectory.SpanSortKeyOf(byIdentity[anchor])
	var boundaryOrder *trajectory.SpanSortKey
	if hasBoundary {
		order := trajectory.SpanSortKeyOf(byIdentity[boundary])
		boundaryOrder = &order
	}
	seeds := map[[2]string]struct{}{}
	for identity, span := range byIdentity {
		if branchOf(topology.branches, identity) != branch {
			continue
		}
		spanOrder := trajectory.SpanSortKeyOf(span)
		if compareSortKeys(spanOrder, anchorOrder) < 0 {
			continue
		}
		if boundaryOrder != nil && compareSortKeys(spanOrder, *boundaryOrder) >= 0 {
			continue
		}
		seeds[identity] = struct{}{}
	}
	seeds[anchor] = struct{}{}
	// 外层分支即使早于技能读取启动也是有用的上下文。后代遍历仍以下一技能为界。
	seeds[branch] = struct{}{}
	selected := descendantsBeforeBoundary(seeds, boundaryOrder, byIdentity, topology.children)
	selectedInBranch := map[[2]string]struct{}{}
	for identity := range selected {
		if branchOf(topology.branches, identity) != branch {
			continue
		}
		if identity != branch && compareSortKeys(trajectory.SpanSortKeyOf(byIdentity[identity]), anchorOrder) < 0 {
			continue
		}
		selectedInBranch[identity] = struct{}{}
	}
	return orderedSpanIDs(selectedInBranch, byIdentity)
}

// toolAndSubagentFragments 投影 tool/subagent 片段。
// Python: _tool_and_subagent_fragments。
func toolAndSubagentFragments(
	continuityIndex int,
	byIdentity map[[2]string]trajectory.Span,
	children map[[2]string][][2]string,
	branches map[[2]string][2]string,
) []SymphonyExecutionFragment {
	fragments := []SymphonyExecutionFragment{}
	for identity, span := range byIdentity {
		if trajectory.SpanCategory(span) != "tool" {
			continue
		}
		toolName := toolNameOf(span)
		canonicalName := ""
		if toolName != nil {
			canonicalName = canonicalToolName(*toolName)
		}
		if canonicalName == composeToolName || canonicalName == skillToolName {
			continue
		}
		descendants := descendantsBeforeBoundary(
			map[[2]string]struct{}{identity: {}}, nil, byIdentity, children)
		childAgents := nearestChildAgents(identity, byIdentity, children)
		subagentName := subagentCapabilityName(span, childAgents, byIdentity)
		_, isDispatch := subagentDispatchTools[canonicalName]
		isSubagent := (isDispatch && subagentName != nil) || len(childAgents) > 0
		if isSubagent {
			branch := branches[identity]
			if len(childAgents) > 0 {
				branch = childAgents[0]
			}
			name := ""
			if subagentName != nil {
				name = *subagentName
			}
			fragments = append(fragments, newFragment(
				continuityIndex, "subagent", name,
				identity, branch, orderedSpanIDs(descendants, byIdentity),
			))
			continue
		}
		name := ""
		if toolName != nil {
			name = *toolName
		}
		fragments = append(fragments, newFragment(
			continuityIndex, "tool", name,
			identity, branches[identity], []string{identity[1]},
		))
	}
	return fragments
}

// nearestChildAgents 以稳定轨迹序返回最近一层子 agent。
// Python: _nearest_child_agents。
func nearestChildAgents(
	anchor [2]string,
	byIdentity map[[2]string]trajectory.Span,
	children map[[2]string][][2]string,
) [][2]string {
	seen := map[[2]string]struct{}{anchor: {}}
	pending := append([][2]string{}, children[anchor]...)
	for len(pending) > 0 {
		agents := [][2]string{}
		nextLevel := [][2]string{}
		sortIdentitiesBySpan(pending, byIdentity)
		for _, identity := range pending {
			if _, ok := seen[identity]; ok {
				continue
			}
			seen[identity] = struct{}{}
			if trajectory.SpanCategory(byIdentity[identity]) == "agent" {
				agents = append(agents, identity)
			} else {
				nextLevel = append(nextLevel, children[identity]...)
			}
		}
		if len(agents) > 0 {
			return agents
		}
		pending = nextLevel
	}
	return nil
}

// newFragment 组装片段（Python: _fragment）。
func newFragment(
	continuityIndex int,
	capabilityType string,
	capabilityName string,
	anchor [2]string,
	branch [2]string,
	spanIDs []string,
) SymphonyExecutionFragment {
	return SymphonyExecutionFragment{
		FragmentID:      fmt.Sprintf("%s:%d:%s:%s", anchor[0], continuityIndex, capabilityType, anchor[1]),
		CapabilityType:  capabilityType,
		CapabilityName:  capabilityName,
		TraceID:         anchor[0],
		AnchorSpanID:    anchor[1],
		BranchSpanID:    branch[1],
		SpanIDs:         spanIDs,
		ContinuityIndex: continuityIndex,
	}
}

// descendantsBeforeBoundary 收集界序之前的后代（含种子）。
// Python: _descendants_before_boundary。
func descendantsBeforeBoundary(
	seeds map[[2]string]struct{},
	boundaryOrder *trajectory.SpanSortKey,
	byIdentity map[[2]string]trajectory.Span,
	children map[[2]string][][2]string,
) map[[2]string]struct{} {
	selected := map[[2]string]struct{}{}
	pending := make([][2]string, 0, len(seeds))
	for identity := range seeds {
		pending = append(pending, identity)
	}
	for len(pending) > 0 {
		identity := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if _, ok := selected[identity]; ok {
			continue
		}
		span, ok := byIdentity[identity]
		if !ok {
			continue
		}
		if boundaryOrder != nil {
			if _, isSeed := seeds[identity]; !isSeed &&
				compareSortKeys(trajectory.SpanSortKeyOf(span), *boundaryOrder) >= 0 {
				continue
			}
		}
		selected[identity] = struct{}{}
		pending = append(pending, children[identity]...)
	}
	return selected
}

// orderedSpanIDs 按轨迹序返回 span 标识。
// Python: _ordered_span_ids。
func orderedSpanIDs(
	identities map[[2]string]struct{},
	byIdentity map[[2]string]trajectory.Span,
) []string {
	keys := make([][2]string, 0, len(identities))
	for identity := range identities {
		keys = append(keys, identity)
	}
	sortIdentitiesBySpan(keys, byIdentity)
	result := make([]string, 0, len(keys))
	for _, identity := range keys {
		result = append(result, identity[1])
	}
	return result
}

// effectiveSkillName 生效技能名（成功执行的 skill_tool 调用）。
// Python: _effective_skill_name。
func effectiveSkillName(span trajectory.Span) *string {
	if trajectory.SpanCategory(span) != "tool" || trajectory.ReadSpanError(span) != nil {
		return nil
	}
	toolCall := trajectory.ReadToolCall(span)
	if canonicalToolName(toolCall["name"]) != skillToolName {
		return nil
	}
	inputs := toolInputMapping(toolCall["input"], "skill_name")
	skillName := ""
	if inputs != nil {
		skillName = strings.TrimSpace(stringText(pyOrEmpty(inputs["skill_name"])))
	}
	output := toolCall["output"]
	if skillName == "" || (!explicitSuccess(output) && !authoritativeTruncatedSuccess(span, output)) {
		return nil
	}
	return &skillName
}

// subagentCapabilityName 子代理能力名。
// Python: _subagent_capability_name。
func subagentCapabilityName(
	span trajectory.Span,
	childAgents [][2]string,
	byIdentity map[[2]string]trajectory.Span,
) *string {
	inputs := toolInputMapping(trajectory.ReadToolCall(span)["input"], "subagent_type")
	if inputs != nil {
		subagentType := strings.TrimSpace(stringText(pyOrEmpty(inputs["subagent_type"])))
		if subagentType != "" {
			return &subagentType
		}
	}
	for _, identity := range childAgents {
		attrs := spanAttributes(byIdentity[identity])
		for _, key := range []string{obs.ATAgentID, obs.GenAIAgentName} {
			value := strings.TrimSpace(stringText(attrs[key]))
			if value != "" {
				return &value
			}
		}
	}
	return nil
}

// toolNameOf 工具名（工具调用名优先，回退 span 名 `tool.` 前缀）。
// Python: _tool_name。
func toolNameOf(span trajectory.Span) *string {
	name := trajectory.ReadToolCall(span)["name"]
	if name != nil && strings.TrimSpace(stringText(name)) != "" {
		value := strings.TrimSpace(stringText(name))
		return &value
	}
	spanName := strings.TrimSpace(stringText(span["name"]))
	if strings.HasPrefix(strings.ToLower(spanName), "tool.") {
		suffix := strings.TrimSpace(spanName[len("tool."):])
		if suffix != "" {
			return &suffix
		}
		return nil
	}
	return nil
}

// canonicalToolName 规范工具名（小写、取末段、连字符换下划线）。
// Python: _canonical_tool_name。
func canonicalToolName(value any) string {
	raw := strings.ToLower(strings.TrimSpace(stringText(pyOrEmpty(value))))
	if idx := strings.LastIndex(raw, "."); idx >= 0 {
		raw = raw[idx+1:]
	}
	return strings.ReplaceAll(raw, "-", "_")
}

// mappingValue 映射取值（直接映射或 JSON 字符串解码）。
// Python: _mapping_value。
func mappingValue(value any) map[string]any {
	if mapping, ok := value.(map[string]any); ok {
		return mapping
	}
	text, ok := value.(string)
	if !ok {
		return nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		return nil
	}
	mapping, ok := decoded.(map[string]any)
	if !ok {
		return nil
	}
	return mapping
}

// toolInputMapping 从直接映射或回调载荷读取具名工具参数。
// Python: _tool_input_mapping。
// OtelCallbackHandler 把工具调用序列化为 `[args, kwargs]`。
// SkillTool.invoke(inputs, **kwargs) 通常到达为 `[[{"skill_name": "..."}], {}]`；
// 仅关键字调用方到达为 `[[], {"skill_name": "..."}]`。保持狭窄：只解包标准
// 二元信封与一个直接位置映射，任意 JSON 数组不能冒充具名入参。
func toolInputMapping(value any, requiredKey string) map[string]any {
	if direct := mappingValue(value); direct != nil {
		return direct
	}
	if text, ok := value.(string); ok {
		var decoded any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			return nil
		}
		value = decoded
	}
	list, ok := value.([]any)
	if !ok || len(list) != 2 {
		return nil
	}
	args, okArgs := list[0].([]any)
	kwargs, okKwargs := list[1].(map[string]any)
	if !okArgs || !okKwargs {
		return nil
	}
	if pyTruthy(kwargs[requiredKey]) {
		return kwargs
	}
	if len(args) == 1 {
		if first, ok := args[0].(map[string]any); ok && pyTruthy(first[requiredKey]) {
			return first
		}
	}
	return nil
}

// explicitSuccess 显式成功判定（结构化载荷或非结构化文本）。
// Python: _explicit_success。
func explicitSuccess(value any) bool {
	if payload := mappingValue(value); payload != nil {
		success, _ := payload["success"].(bool)
		return success && pyFalsy(payload["error"])
	}
	text, ok := value.(string)
	if !ok {
		return false
	}
	if explicitSuccessRe.FindStringIndex(text) == nil {
		return false
	}
	errorMatch := explicitErrorRe.FindStringSubmatchIndex(text)
	if errorMatch == nil {
		return true
	}
	errorValue := strings.ToLower(text[errorMatch[2]:errorMatch[3]])
	return errorValue == "none" || errorValue == "null"
}

// authoritativeTruncatedSuccess 仅在权威 OK span 上信任标准截断前缀。
// Python: _authoritative_truncated_success。
func authoritativeTruncatedSuccess(span trajectory.Span, value any) bool {
	text, ok := value.(string)
	if !ok {
		return false
	}
	stripped := strings.TrimSpace(text)
	if observabilityTruncatedSuffixRe.FindStringIndex(stripped) == nil ||
		truncatedJSONSuccessPrefixRe.FindStringIndex(stripped) == nil {
		return false
	}
	if authoritative, _ := spanAttributes(span)[obs.UCToolAuthoritative].(bool); !authoritative {
		return false
	}
	code := strings.ToUpper(strings.TrimSpace(stringText(spanStatus(span)["code"])))
	return code == "1" || code == "OK" || code == "STATUS_CODE_OK"
}

// matchObservabilityTruncatedSuffix 匹配一个完整、已知的观测截断后缀。
// Python: _match_observability_truncated_suffix。
func matchObservabilityTruncatedSuffix(value string) bool {
	return observabilityTruncatedSuffixRe.FindStringIndex(value) != nil
}

// ──────────────────────────── 非导出函数（语言层助手） ────────────────────────────

// prefixCharSet 构造前导字符禁止集。
func prefixCharSet(chars string) map[byte]struct{} {
	set := make(map[byte]struct{}, len(chars))
	for i := 0; i < len(chars); i++ {
		set[chars[i]] = struct{}{}
	}
	return set
}

// spanIdentityKey span 身份键 [traceID, spanID]。
func spanIdentityKey(span trajectory.Span) [2]string {
	identity := trajectory.SpanIdentityOf(span)
	if identity == nil {
		return [2]string{}
	}
	return [2]string{identity.TraceID, identity.SpanID}
}

// spanAttributes 解码后的 span 属性。
func spanAttributes(span trajectory.Span) map[string]any {
	return trajectory.SpanAttributes(span)
}

// spanStatus 解码后的 span status。
func spanStatus(span trajectory.Span) map[string]any {
	return trajectory.SpanStatus(span)
}

// sortSpansBySortKey 按稳定时间序键排序 span。
func sortSpansBySortKey(spans []trajectory.Span) {
	sort.SliceStable(spans, func(i, j int) bool {
		return compareSortKeys(
			trajectory.SpanSortKeyOf(spans[i]),
			trajectory.SpanSortKeyOf(spans[j])) < 0
	})
}

// sortIdentitiesBySpan 按所属 span 排序身份。
func sortIdentitiesBySpan(identities [][2]string, byIdentity map[[2]string]trajectory.Span) {
	sort.SliceStable(identities, func(i, j int) bool {
		return compareSortKeys(
			trajectory.SpanSortKeyOf(byIdentity[identities[i]]),
			trajectory.SpanSortKeyOf(byIdentity[identities[j]])) < 0
	})
}

// minIdentity 按 span 序取最小身份。
func minIdentity(identities [][2]string, byIdentity map[[2]string]trajectory.Span) [2]string {
	best := identities[0]
	bestOrder := trajectory.SpanSortKeyOf(byIdentity[best])
	for _, identity := range identities[1:] {
		order := trajectory.SpanSortKeyOf(byIdentity[identity])
		if compareSortKeys(order, bestOrder) < 0 {
			best = identity
			bestOrder = order
		}
	}
	return best
}

// fragmentSortKey 片段锚排序键。
func fragmentSortKey(fragment SymphonyExecutionFragment, byIdentity map[[2]string]trajectory.Span) trajectory.SpanSortKey {
	return trajectory.SpanSortKeyOf(byIdentity[[2]string{fragment.TraceID, fragment.AnchorSpanID}])
}

// branchOf 分支查表（缺省零值）。
func branchOf(branches map[[2]string][2]string, identity [2]string) [2]string {
	return branches[identity]
}

// compareSortKeys 排序键比较（语义对齐 spans.go compareSpanSortKey）。
func compareSortKeys(a, b trajectory.SpanSortKey) int {
	if a.StartTime != b.StartTime {
		if a.StartTime < b.StartTime {
			return -1
		}
		return 1
	}
	if a.EndTime != b.EndTime {
		if a.EndTime < b.EndTime {
			return -1
		}
		return 1
	}
	if a.TraceID != b.TraceID {
		return strings.Compare(a.TraceID, b.TraceID)
	}
	return strings.Compare(a.SpanID, b.SpanID)
}

// stringText 等价 Python str(value or "") 的文本化（nil → ""）。
func stringText(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}

// pyOrEmpty 等价 Python `value or ""`。
func pyOrEmpty(value any) any {
	if pyFalsy(value) {
		return ""
	}
	return value
}

// pyTruthy Python truthiness。
func pyTruthy(value any) bool {
	return !pyFalsy(value)
}

// pyFalsy Python falsy：nil/false/零数值/空串/空容器。
func pyFalsy(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case bool:
		return !v
	case string:
		return v == ""
	case int:
		return v == 0
	case int64:
		return v == 0
	case float64:
		return v == 0
	case float32:
		return v == 0
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	default:
		return false
	}
}
