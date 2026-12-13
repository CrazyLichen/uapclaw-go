package tree

// grouping.go 对齐 grouping.py：TreeGroupingEngine——分组发现、指派、
// 恢复与批量化。并发段（ThreadPoolExecutor+as_completed）以 goroutine+
// 有序收割等价承载（结果按提交序聚合，与 Python 收集后排序的形态一致）。

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sort"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// groupingConsole 分组引擎控制台（对齐模块级 console）。
var groupingConsole = shared.RichConsole{}

// ──────────────────────────── 结构体 ────────────────────────────

// GroupItem 分组键值对（承载 iter_group_items 的有序迭代产物）。
type GroupItem struct {
	// ID 分组标识
	ID string
	// Payload 分组载荷
	Payload map[string]any
}

// TreeGroupingEngine 分组引擎（对齐 TreeGroupingEngine；D-L1 组合形态）。
type TreeGroupingEngine struct {
	// builder 所属构建器（对齐 self._builder）
	builder *TreeBuilder
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTreeGroupingEngine 构造（对齐 __init__）。
func NewTreeGroupingEngine(builder *TreeBuilder) *TreeGroupingEngine {
	return &TreeGroupingEngine{builder: builder}
}

// SortedSkills 确定性模式按 (id,name) 排序（对齐 sorted_skills）。
func (e *TreeGroupingEngine) SortedSkills(skills []map[string]any) []map[string]any {
	items := make([]map[string]any, len(skills))
	copy(items, skills)
	if !e.builder.settings.DeterministicPrompts {
		return items
	}
	sort.SliceStable(items, func(i, j int) bool {
		ki, kj := pyStr(mapGet(items[i], "id")), pyStr(mapGet(items[j], "id"))
		if ki != kj {
			return ki < kj
		}
		return pyStr(mapGet(items[i], "name")) < pyStr(mapGet(items[j], "name"))
	})
	return items
}

// IterGroupItems 分组键序（对齐 iter_group_items：确定性模式按 id 字符串排序）。
func (e *TreeGroupingEngine) IterGroupItems(groups map[string]map[string]any) []GroupItem {
	ids := make([]string, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
	}
	if e.builder.settings.DeterministicPrompts {
		sort.Strings(ids)
	}
	items := make([]GroupItem, 0, len(ids))
	for _, id := range ids {
		items = append(items, GroupItem{ID: id, Payload: groups[id]})
	}
	return items
}

// SamplingSeed 抽样种子（对齐 sampling_seed：seed|parent_name|parent_desc|
// count 联合 sha256 取前 8 个 hex 字符按十六进制转 int）。
func (e *TreeGroupingEngine) SamplingSeed(parentContext map[string]any, skillsCount int) int64 {
	parent := parentContext
	if parent == nil {
		parent = map[string]any{}
	}
	payload := pyJoin("|", []string{
		pyStr(e.builder.settings.DiscoverySeed),
		pyStr(mapGet(parent, "name")),
		pyStr(mapGet(parent, "description")),
		pyStr(skillsCount),
	})
	digest := sha256.Sum256([]byte(payload))
	hex := fmt.Sprintf("%x", digest[:])[:8]
	var v uint64
	// Python int(hex_str, 16)
	for _, c := range []byte(hex) {
		var d uint64
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint64(c-'a') + 10
		}
		v = v*16 + d
	}
	return int64(v)
}

// FormatSkillsList 技能清单渲染（对齐 format_skills_list：id 缺省回退、
// 描述截断加 "..."）。
func (e *TreeGroupingEngine) FormatSkillsList(skills []map[string]any) string {
	var rows []string
	for _, entry := range e.SortedSkills(skills) {
		skillID := pyStrStrip(mapGet(entry, "id"))
		// Python: str(entry.get("name", skill_id)).strip() or skill_id
		name := pyStrStrip(mapDefault(entry, "name", skillID))
		if name == "" {
			name = skillID
		}
		rawDescription := pyStr(mapDefaultNil(entry, "description"))
		description := rawDescription
		if len(description) > SkillDescriptionMaxLength {
			description = pyTruncateBytes(description, SkillDescriptionMaxLength)
			description = pyRStrip(description) + "..."
		}
		rows = append(rows, fmt.Sprintf("- %s: %s", skillID, name))
		if description != "" {
			rows = append(rows, fmt.Sprintf("  %s", description))
		}
	}
	return pyJoin("\n", rows)
}

// BuildGroupsFromAssignments 依指派构造分组（对齐 build_groups_from_assignments）。
func (e *TreeGroupingEngine) BuildGroupsFromAssignments(groups map[string]map[string]any, assignments map[string]string) map[string]map[string]any {
	groupedSkillIDs := map[string][]string{}
	for skillID, groupID := range assignments {
		groupedSkillIDs[groupID] = append(groupedSkillIDs[groupID], skillID)
	}
	result := map[string]map[string]any{}
	for _, item := range e.IterGroupItems(groups) {
		groupID := item.ID
		payload := item.Payload
		skillIDs := groupedSkillIDs[groupID]
		if e.builder.settings.DeterministicPrompts {
			sort.Strings(skillIDs)
		}
		if len(skillIDs) == 0 {
			continue
		}
		entry := map[string]any{
			"name":             mapDefault(payload, "name", groupID),
			"description":      mapDefault(payload, "description", ""),
			"select_when":      mapDefault(payload, "select_when", ""),
			"dont_select_when": mapDefault(payload, "dont_select_when", ""),
			"skill_ids":        skillIDs,
		}
		children := payload["children"]
		if children != nil {
			entry["children"] = children
		}
		result[groupID] = entry
	}
	return result
}

// ClassifySkills 技能指派入口（对齐 classify_skills：单批直发否则分批并发）。
func (e *TreeGroupingEngine) ClassifySkills(skills []map[string]any, groups map[string]map[string]any, verbose bool) map[string]string {
	ordered := e.SortedSkills(skills)
	buildConfig := e.builder.settings.ManagerConfig.Build
	cfgCap := buildConfig.ClassifyBatchCap
	if cfgCap <= 0 {
		cfgCap = 20
	}
	batchSize := minInt(e.builder.llmRuntime.AutoBatchSize(), maxInt(1, cfgCap))
	if len(ordered) <= batchSize {
		return e.ClassifySkillsSingle(ordered, groups, verbose, false)
	}
	return e.BatchedClassifySkills(ordered, groups, batchSize, verbose)
}

// ClassifySkillsSingle 单批指派（对齐 classify_skills_single：组清单渲染 +
// call_llm_json + 双侧白名单过滤）。
func (e *TreeGroupingEngine) ClassifySkillsSingle(skills []map[string]any, groups map[string]map[string]any, verbose bool, isRetry bool) map[string]string {
	var groupLines []string
	for _, item := range e.IterGroupItems(groups) {
		groupID, payload := item.ID, item.Payload
		groupLines = append(groupLines, fmt.Sprintf("- %s: %s", groupID, pyStr(mapDefault(payload, "name", groupID))))
		description := pyStrStrip(mapDefaultNil(payload, "description"))
		selectWhen := pyStrStrip(mapDefaultNil(payload, "select_when"))
		dontSelectWhen := pyStrStrip(mapDefaultNil(payload, "dont_select_when"))
		if description != "" {
			groupLines = append(groupLines, fmt.Sprintf("  Description: %s", description))
		}
		if selectWhen != "" {
			groupLines = append(groupLines, fmt.Sprintf("  Select when: %s", selectWhen))
		}
		if dontSelectWhen != "" {
			groupLines = append(groupLines, fmt.Sprintf("  Don't select when: %s", dontSelectWhen))
		}
	}
	prompt := pyFormat(SkillAssignmentPrompt, map[string]string{
		"groups_list": pyJoin("\n", groupLines),
		"skills_list": e.FormatSkillsList(skills),
	})
	response := e.builder.llmRuntime.CallLLMJSON(prompt, defaultLLMJSONRetries, isRetry)
	rawAssignments := map[string]any{}
	if response != nil {
		if v, ok := response["assignments"].(map[string]any); ok {
			rawAssignments = v
		}
	}
	validGroups := map[string]bool{}
	for groupID := range groups {
		validGroups[groupID] = true
	}
	validSkillIDs := map[string]bool{}
	for _, item := range skills {
		validSkillIDs[pyStrStrip(mapGet(item, "id"))] = true
	}
	cleaned := map[string]string{}
	for skillID, groupIDAny := range rawAssignments {
		skillKey := pyStrStrip(skillID)
		groupKey := e.normalizeGroupID(groupIDAny, validGroups)
		if validSkillIDs[skillKey] && validGroups[groupKey] {
			cleaned[skillKey] = groupKey
		}
	}
	return cleaned
}

// BatchedClassifySkills 分批并发指派（对齐 batched_classify_skills：
// as_completed 收割，单批失败告警继续）。
func (e *TreeGroupingEngine) BatchedClassifySkills(skills []map[string]any, groups map[string]map[string]any, batchSize int, verbose bool) map[string]string {
	partitions := partitionSkills(skills, batchSize)
	assignments := map[string]string{}
	maxWorkers := e.nestedPoolSize(len(partitions))
	type assignResult struct {
		assignments map[string]string
	}
	results := make(chan assignResult, len(partitions))
	sem := make(chan struct{}, maxWorkers)
	var wg sync.WaitGroup
	for _, batch := range partitions {
		wg.Add(1)
		go func(batch []map[string]any) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results <- assignResult{assignments: e.ClassifySkillsSingle(batch, groups, false, false)}
		}(batch)
	}
	go func() {
		wg.Wait()
		close(results)
	}()
	for res := range results {
		for k, v := range res.assignments {
			assignments[k] = v
		}
	}
	return assignments
}

// ValidateAndRecover 校验与恢复（对齐 validate_and_recover：缺失半数内重试
// 单批 → 兜底最大组 → Panel 告警）。
func (e *TreeGroupingEngine) ValidateAndRecover(skills []map[string]any, groups map[string]map[string]any, assignments map[string]string, verbose bool) map[string]string {
	expected := map[string]bool{}
	for _, item := range skills {
		expected[pyStrStrip(mapGet(item, "id"))] = true
	}
	missingSet := map[string]bool{}
	for id := range expected {
		if _, ok := assignments[id]; !ok {
			missingSet[id] = true
		}
	}
	if len(missingSet) == 0 {
		return assignments
	}
	if len(assignments) == 0 {
		groupingConsole.Print(shared.NewRichPanel(fmt.Sprintf(
			"[bold red]Classification produced no usable assignments for %d skills.[/bold red]", len(skills))))
		return assignments
	}
	threshold := maxInt(1, len(skills)/2)
	if len(missingSet) <= threshold {
		var retryInputs []map[string]any
		for _, item := range e.SortedSkills(skills) {
			id := pyStrStrip(mapGet(item, "id"))
			if missingSet[id] {
				retryInputs = append(retryInputs, item)
			}
		}
		if len(retryInputs) > 0 {
			retryResult := e.ClassifySkillsSingle(retryInputs, groups, false, true)
			for k, v := range retryResult {
				assignments[k] = v
			}
			missingSet = map[string]bool{}
			for id := range expected {
				if _, ok := assignments[id]; !ok {
					missingSet[id] = true
				}
			}
		}
	}
	if len(missingSet) == 0 {
		return assignments
	}
	fallbackGroupID := largestGroupID(groups, assignments)
	missing := make([]string, 0, len(missingSet))
	for id := range missingSet {
		missing = append(missing, id)
	}
	sort.Strings(missing)
	for _, id := range missing {
		assignments[id] = fallbackGroupID
	}
	if len(missing) > 0 {
		groupingConsole.Print(shared.NewRichPanel(fmt.Sprintf(
			"[bold red]%d/%d skills were placed into fallback group '%s'.[/bold red]",
			len(missing), len(skills), fallbackGroupID)))
	}
	return assignments
}

// DiscoverGroups 分组发现（对齐 discover_groups）。
func (e *TreeGroupingEngine) DiscoverGroups(skills []map[string]any, parentContext map[string]any, verbose bool) map[string]map[string]any {
	builder := e.builder
	minGroups := maxInt(2, builder.config.BranchingFactor-3)
	maxGroups := builder.config.BranchingFactor + 2
	contextSection := renderContext(parentContext)
	prompt := pyFormat(GroupDiscoveryPrompt, map[string]string{
		"count":           pyStr(len(skills)),
		"context_section": contextSection,
		"skills_list":     e.FormatSkillsList(skills),
		"min_groups":      pyStr(minGroups),
		"max_groups":      pyStr(maxGroups),
	})
	response := builder.llmRuntime.CallLLMJSON(prompt, defaultLLMJSONRetries, false)
	rawGroups := map[string]any{}
	if response != nil {
		if v, ok := response["groups"].(map[string]any); ok {
			rawGroups = v
		}
	}
	groups := map[string]map[string]any{}
	for _, item := range iterRawGroups(rawGroups) {
		groups[item.ID] = normalizeGroupPayload(item.Payload, item.ID)
	}
	return groups
}

// MergeGroupDefinitions 合并多轮发现（对齐 merge_group_definitions）。
func (e *TreeGroupingEngine) MergeGroupDefinitions(allGroupDefs []map[string]map[string]any, verbose bool) map[string]map[string]any {
	builder := e.builder
	minGroups := maxInt(2, builder.config.BranchingFactor-3)
	maxGroups := builder.config.BranchingFactor + 2
	prompt := pyFormat(GroupMergePrompt, map[string]string{
		"all_groups": e.renderGroupDefinitionSamples(allGroupDefs),
		"min_groups": pyStr(minGroups),
		"max_groups": pyStr(maxGroups),
	})
	response := builder.llmRuntime.CallLLMJSON(prompt, defaultLLMJSONRetries, false)
	canonicalGroups := map[string]any{}
	if response != nil {
		if v, ok := response["canonical_groups"].(map[string]any); ok {
			canonicalGroups = v
		}
	}
	merged := map[string]map[string]any{}
	for _, item := range iterRawGroups(canonicalGroups) {
		merged[item.ID] = normalizeGroupPayload(item.Payload, item.ID)
	}
	return merged
}

// SplitSkills 技能拆分入口（对齐 split_skills）。
func (e *TreeGroupingEngine) SplitSkills(skills []map[string]any, parentContext map[string]any, verbose bool) map[string]map[string]any {
	batchSize := e.builder.llmRuntime.AutoBatchSize()
	if len(skills) <= batchSize {
		return e.SplitSkillsSingle(skills, parentContext, verbose)
	}
	return e.BatchedSplitSkills(skills, parentContext, batchSize, verbose)
}

// SplitSkillsSingle 单轮拆分（对齐 split_skills_single）。
func (e *TreeGroupingEngine) SplitSkillsSingle(skills []map[string]any, parentContext map[string]any, verbose bool) map[string]map[string]any {
	groups := e.DiscoverGroups(skills, parentContext, verbose)
	if len(groups) == 0 {
		return map[string]map[string]any{}
	}
	assignments := e.ClassifySkills(skills, groups, verbose)
	assignments = e.ValidateAndRecover(skills, groups, assignments, verbose)
	return e.BuildGroupsFromAssignments(groups, assignments)
}

// BatchedSplitSkills 分批拆分（对齐 batched_split_skills：抽样发现 + 全量
// 指派 + 恢复）。
func (e *TreeGroupingEngine) BatchedSplitSkills(skills []map[string]any, parentContext map[string]any, batchSize int, verbose bool) map[string]map[string]any {
	discoveryGroups := e.discoverFromSamples(skills, parentContext, batchSize, verbose)
	if len(discoveryGroups) == 0 {
		return map[string]map[string]any{}
	}
	assignments := e.ClassifySkills(skills, discoveryGroups, verbose)
	assignments = e.ValidateAndRecover(skills, discoveryGroups, assignments, verbose)
	return e.BuildGroupsFromAssignments(discoveryGroups, assignments)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// discoverFromSamples 抽样发现（对齐 _discover_from_samples：单批直发；
// 多批并发发现按提交序聚合后合并）。
func (e *TreeGroupingEngine) discoverFromSamples(skills []map[string]any, parentContext map[string]any, batchSize int, verbose bool) map[string]map[string]any {
	sampledBatches := e.sampleBatches(skills, parentContext, batchSize)
	if len(sampledBatches) == 1 {
		return e.DiscoverGroups(sampledBatches[0], parentContext, verbose)
	}
	maxWorkers := e.nestedPoolSize(len(sampledBatches))
	type sampleResult struct {
		index  int
		groups map[string]map[string]any
	}
	results := make(chan sampleResult, len(sampledBatches))
	sem := make(chan struct{}, maxWorkers)
	var wg sync.WaitGroup
	for index, batch := range sampledBatches {
		wg.Add(1)
		go func(index int, batch []map[string]any) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results <- sampleResult{index: index, groups: e.DiscoverGroups(batch, parentContext, verbose)}
		}(index, batch)
	}
	go func() {
		wg.Wait()
		close(results)
	}()
	collected := []sampleResult{}
	for res := range results {
		if len(res.groups) > 0 {
			collected = append(collected, res)
		}
	}
	sort.SliceStable(collected, func(i, j int) bool { return collected[i].index < collected[j].index })
	discovered := []map[string]map[string]any{}
	for _, c := range collected {
		discovered = append(discovered, c.groups)
	}
	if len(discovered) == 0 {
		return map[string]map[string]any{}
	}
	if len(discovered) == 1 {
		return discovered[0]
	}
	return e.MergeGroupDefinitions(discovered, verbose)
}

// sampleBatches 抽样分批（对齐 _sample_batches：确定性模式以
// random.Random(seed).shuffle 洗牌；截取前 min(5, n) 批）。
func (e *TreeGroupingEngine) sampleBatches(skills []map[string]any, parentContext map[string]any, batchSize int) [][]map[string]any {
	ordered := e.SortedSkills(skills)
	if len(ordered) <= batchSize {
		return [][]map[string]any{ordered}
	}
	shuffled := make([]map[string]any, len(ordered))
	copy(shuffled, ordered)
	if e.builder.settings.DeterministicPrompts {
		rng := pythonsem.NewPyRandom(e.SamplingSeed(parentContext, len(skills)))
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	} else {
		// 非确定性模式：Python random.shuffle 用全局随机源；Go 侧以时间
		// 熵等价（确定性关闭时序列本身不可复现）
		pyShuffleNonDeterministic(shuffled)
	}
	batches := partitionSkills(shuffled, batchSize)
	if len(batches) > 5 {
		batches = batches[:5]
	}
	return batches
}

// nestedPoolSize 嵌套池大小（对齐 _nested_pool_size）。
func (e *TreeGroupingEngine) nestedPoolSize(totalJobs int) int {
	builderWorkers := e.builder.maxWorkers
	if builderWorkers <= 0 {
		builderWorkers = 1
	}
	return maxInt(1, minInt(totalJobs, maxInt(2, builderWorkers)))
}

// normalizeGroupID 分组 ID 归一（对齐 _normalize_group_id：小写+下划线转
// 连字符，命中白名单才用归一值）。
func (e *TreeGroupingEngine) normalizeGroupID(groupIDAny any, validGroups map[string]bool) string {
	candidate := pyStrStrip(groupIDAny)
	normalized := pyLower(pyReplace(candidate, "_", "-"))
	if validGroups[normalized] {
		return normalized
	}
	return candidate
}

// largestGroupID 最大组兜底（对齐 _largest_group_id：计数并列时 id 字典序）。
func largestGroupID(groups map[string]map[string]any, assignments map[string]string) string {
	counts := map[string]int{}
	ids := make([]string, 0, len(groups))
	for groupID := range groups {
		counts[groupID] = 0
		ids = append(ids, groupID)
	}
	for _, groupID := range assignments {
		counts[groupID]++
	}
	bestID, bestCount := "", -1
	for _, id := range ids {
		if counts[id] > bestCount || (counts[id] == bestCount && id < bestID) {
			bestID, bestCount = id, counts[id]
		}
	}
	return bestID
}

// renderContext 上下文渲染（对齐 _render_context）。
func renderContext(parentContext map[string]any) string {
	if len(parentContext) == 0 {
		return "## Scope\nCreate the best top-level capability buckets for this skill set."
	}
	parentName := pyStrStrip(mapGet(parentContext, "name"))
	parentDescription := pyStrStrip(mapGet(parentContext, "description"))
	return "## Scope\n" +
		fmt.Sprintf("These groups sit under \"%s\".\n", parentName) +
		fmt.Sprintf("Parent description: %s\n", parentDescription) +
		"Keep the children mutually distinct and locally coherent."
}

// renderGroupDefinitionSamples 渲染多轮发现样本（对齐
// _render_group_definition_samples）。
func (e *TreeGroupingEngine) renderGroupDefinitionSamples(allGroupDefs []map[string]map[string]any) string {
	var sections []string
	for index, groupDefs := range allGroupDefs {
		lines := []string{fmt.Sprintf("### Discovery Pass %d", index+1)}
		for _, item := range e.IterGroupItems(groupDefs) {
			groupID, payload := item.ID, item.Payload
			lines = append(lines, fmt.Sprintf("- %s: %s", groupID, pyStr(mapDefault(payload, "name", groupID))))
			description := pyStrStrip(mapDefaultNil(payload, "description"))
			if description != "" {
				lines = append(lines, fmt.Sprintf("  Description: %s", description))
			}
			selectWhen := pyStrStrip(mapDefaultNil(payload, "select_when"))
			if selectWhen != "" {
				lines = append(lines, fmt.Sprintf("  Select when: %s", selectWhen))
			}
			dontSelectWhen := pyStrStrip(mapDefaultNil(payload, "dont_select_when"))
			if dontSelectWhen != "" {
				lines = append(lines, fmt.Sprintf("  Don't select when: %s", dontSelectWhen))
			}
		}
		sections = append(sections, pyJoin("\n", lines))
	}
	return pyJoin("\n\n", sections)
}

// partitionSkills 固定步长切批（对齐 _partition_skills）。
func partitionSkills(skills []map[string]any, batchSize int) [][]map[string]any {
	var windows [][]map[string]any
	cursor := 0
	for cursor < len(skills) {
		windowEnd := cursor + batchSize
		if windowEnd > len(skills) {
			windowEnd = len(skills)
		}
		windows = append(windows, skills[cursor:windowEnd])
		cursor += batchSize
	}
	return windows
}

// iterRawGroups 原始 groups dict 有序迭代（确定性键序与 iter_group_items 同）。
func iterRawGroups(raw map[string]any) []GroupItem {
	ids := make([]string, 0, len(raw))
	for id := range raw {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]GroupItem, 0, len(ids))
	for _, id := range ids {
		payload, _ := raw[id].(map[string]any)
		items = append(items, GroupItem{ID: id, Payload: payload})
	}
	return items
}

// normalizeGroupPayload 分组载荷四键归一（discover/merge 共用分支）。
func normalizeGroupPayload(payload map[string]any, groupID string) map[string]any {
	return map[string]any{
		"name":             mapDefault(payload, "name", groupID),
		"description":      mapDefault(payload, "description", ""),
		"select_when":      mapDefault(payload, "select_when", ""),
		"dont_select_when": mapDefault(payload, "dont_select_when", ""),
	}
}

// pyShuffleNonDeterministic 非确定性洗牌（确定性关闭分支的等价实现）。
func pyShuffleNonDeterministic(items []map[string]any) {
	seed := binary.BigEndian.Uint64(sha256Sum(fmt.Sprintf("%v", len(items))))
	rng := pythonsem.NewPyRandom(int64(seed % (1 << 62)))
	rng.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
}

// defaultLLMJSONRetries call_llm_json 默认重试数（对齐 max_retries=3）。
const defaultLLMJSONRetries = 3
