package tree

// runtime.go 对齐 runtime.py：TreeBuilderRuntimeMixin——构建主流程（装载/
// 画像增补/建树主循环/审计恢复）与技能物化。并发主循环（ThreadPoolExecutor+
// wait FIRST_COMPLETED）以 goroutine+完成通道等价承载：完成即收割、按 node.id
// 排序入队，语义与 Python 收割排序一致。

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// buildJob 建树作业结果（对齐 active_jobs future→job 映射的收割单元）。
type buildJob struct {
	// node 目标节点
	node *TreeNode
	// depth 层级
	depth int
	// groups 产出的子组
	groups []ChildGroup
	// err 处理异常（recover 捕获）
	err error
}

// ──────────────────────────── 全局变量 ────────────────────────────

// runtimeConsole 运行时混入控制台（对齐 shared.py console 引用）。
var runtimeConsole = console

// ──────────────────────────── 非导出函数（TreeBuilder 方法） ────────────────────────────

// loadSkillEntries 装载技能条目（对齐 _load_skill_entries：override 优先，
// 否则扫描器 to_dict_list）。
func (b *TreeBuilder) loadSkillEntries() []map[string]any {
	console.Print("\n[bold]Step 1: Scanning skills...[/bold]")
	var skillEntries []map[string]any
	if b.skillEntriesOverride != nil {
		skillEntries = make([]map[string]any, 0, len(b.skillEntriesOverride))
		for _, item := range b.skillEntriesOverride {
			entry := map[string]any{}
			for k, v := range item {
				entry[k] = v
			}
			skillEntries = append(skillEntries, entry)
		}
	} else {
		skillEntries = b.scanner.ToDictList(nil)
	}
	if len(skillEntries) > 0 {
		console.Print(fmt.Sprintf("[green]Found %d skills[/green]", len(skillEntries)))
	}
	return skillEntries
}

// enrichSkillProfiles 画像增补（对齐 _enrich_skill_profiles：开关关直通；
// 分批生成后逐个套用；确定性键序收尾）。
func (b *TreeBuilder) enrichSkillProfiles(skillEntries []map[string]any, verbose bool) []map[string]any {
	if !b.settings.SkillProfilesEnabled {
		return append([]map[string]any(nil), skillEntries...)
	}

	console.Print("\n[bold]Step 1b: Normalizing skill routing profiles...[/bold]")
	enriched := []map[string]any{}
	ordered := b.groupingEngine.SortedSkills(skillEntries)
	for _, batch := range b.skillProfileBatches(ordered) {
		profiles := b.generateSkillProfiles(batch, verbose)
		for _, skill := range batch {
			id := pyStrStrip(mapGet(skill, "id"))
			enriched = append(enriched, b.applySkillProfile(skill, profiles[id]))
		}
	}
	if b.settings.DeterministicPrompts {
		sort.SliceStable(enriched, func(i, j int) bool {
			ki, kj := pyStr(mapGet(enriched[i], "id")), pyStr(mapGet(enriched[j], "id"))
			if ki != kj {
				return ki < kj
			}
			return pyStr(mapGet(enriched[i], "name")) < pyStr(mapGet(enriched[j], "name"))
		})
	}
	return enriched
}

// skillProfileBatches 画像分批（对齐 _skill_profile_batches）。
func (b *TreeBuilder) skillProfileBatches(skills []map[string]any) [][]map[string]any {
	batchSize := b.settings.SkillProfileBatchSize
	if auto := b.llmRuntime.AutoBatchSize(); auto < 1 {
		if batchSize < 1 {
			batchSize = 1
		}
	} else if auto < batchSize {
		batchSize = auto
	}
	var batches [][]map[string]any
	for index := 0; index < len(skills); index += batchSize {
		batchEnd := index + batchSize
		if batchEnd > len(skills) {
			batchEnd = len(skills)
		}
		batches = append(batches, skills[index:batchEnd])
	}
	return batches
}

// generateSkillProfiles 画像生成（对齐 _generate_skill_profiles：白名单过滤
// + 三字段紧凑化）。
func (b *TreeBuilder) generateSkillProfiles(skills []map[string]any, verbose bool) map[string]map[string]string {
	if len(skills) == 0 {
		return map[string]map[string]string{}
	}
	prompt := pyFormat(SkillProfilePrompt, map[string]string{
		"skills_list":       b.formatSkillProfileInputs(skills),
		"description_limit": pyStr(b.settings.SkillProfileDescriptionLimit),
		"rule_limit":        pyStr(b.settings.SkillProfileRuleLimit),
	})
	result := b.llmRuntime.CallLLMJSON(prompt, defaultLLMJSONRetries, false)
	rawProfiles := map[string]any{}
	if result != nil {
		if v, ok := result["profiles"].(map[string]any); ok {
			rawProfiles = v
		}
	}
	if rawProfiles == nil {
		if verbose {
			console.Print("[yellow]  Skill profile generation returned no profile mapping[/yellow]")
		}
		return map[string]map[string]string{}
	}

	validIDs := map[string]bool{}
	for _, skill := range skills {
		validIDs[pyStrStrip(mapGet(skill, "id"))] = true
	}
	profiles := map[string]map[string]string{}
	for _, item := range iterRawGroupsAny(rawProfiles) {
		normalizedID := pyStrStrip(item.ID)
		payload := item.Payload
		if payload == nil {
			payload = map[string]any{}
		}
		if !validIDs[normalizedID] {
			continue
		}
		profiles[normalizedID] = map[string]string{
			"description": compactProfileField(payload["description"], b.settings.SkillProfileDescriptionLimit),
			"select_when": compactProfileField(payload["select_when"], b.settings.SkillProfileRuleLimit),
			"dont_select_when": compactProfileField(payload["dont_select_when"],
				b.settings.SkillProfileRuleLimit),
		}
	}
	return profiles
}

// formatSkillProfileInputs 画像输入渲染（对齐 _format_skill_profile_inputs）。
func (b *TreeBuilder) formatSkillProfileInputs(skills []map[string]any) string {
	var rows []string
	for _, skill := range b.groupingEngine.SortedSkills(skills) {
		skillID := pyStrStrip(mapGet(skill, "id"))
		name := pyStrStrip(mapDefault(skill, "name", skillID))
		if name == "" {
			name = skillID
		}
		description := compactProfileField(skill["description"], 600)
		content := compactProfileField(skill["content"], 900)
		rows = append(rows, fmt.Sprintf("- id: %s", skillID))
		rows = append(rows, fmt.Sprintf("  name: %s", name))
		if description != "" {
			rows = append(rows, fmt.Sprintf("  source_description: %s", description))
		}
		if content != "" {
			rows = append(rows, fmt.Sprintf("  source_content: %s", content))
		}
	}
	return pyJoin("\n", rows)
}

// applySkillProfile 画像套用（对齐 _apply_skill_profile：空画像走回退）。
func (b *TreeBuilder) applySkillProfile(skill map[string]any, profile map[string]string) map[string]any {
	sourceDescription := pyStrStrip(pyFirstNonNil(skill["source_description"], skill["description"]))
	if profile == nil {
		return b.withFallbackSkillProfile(skill)
	}
	description := compactProfileField(strAny(profile["description"]), b.settings.SkillProfileDescriptionLimit)
	if description == "" {
		return b.withFallbackSkillProfile(skill)
	}
	selectWhen := compactProfileField(strAny(profile["select_when"]), b.settings.SkillProfileRuleLimit)
	dontSelectWhen := compactProfileField(strAny(profile["dont_select_when"]), b.settings.SkillProfileRuleLimit)
	if !b.settings.SkillProfileSelectRulesEnabled {
		selectWhen = ""
		dontSelectWhen = ""
	}
	updated := map[string]any{}
	for k, v := range skill {
		updated[k] = v
	}
	updated["source_description"] = sourceDescription
	updated["routing_description"] = description
	updated["select_when"] = selectWhen
	updated["dont_select_when"] = dontSelectWhen
	updated["description"] = b.composeSkillRoutingDescription(description, selectWhen, dontSelectWhen)
	return updated
}

// withFallbackSkillProfile 回退画像（对齐 _with_fallback_skill_profile）。
func (b *TreeBuilder) withFallbackSkillProfile(skill map[string]any) map[string]any {
	sourceDescription := pyStrStrip(pyFirstNonNil(skill["source_description"], skill["description"]))
	name := pyStrStrip(pyFirstNonNil(skill["name"], skill["id"]))
	fallback := compactProfileField(pyOr(sourceDescription, name), b.settings.SkillProfileDescriptionLimit)
	updated := map[string]any{}
	for k, v := range skill {
		updated[k] = v
	}
	updated["source_description"] = sourceDescription
	updated["routing_description"] = fallback
	if _, ok := updated["select_when"]; !ok {
		updated["select_when"] = ""
	}
	if _, ok := updated["dont_select_when"]; !ok {
		updated["dont_select_when"] = ""
	}
	updated["description"] = b.composeSkillRoutingDescription(
		fallback, pyStr(updated["select_when"]), pyStr(updated["dont_select_when"]))
	return updated
}

// composeSkillRoutingDescription 路由描述合成（对齐
// _compose_skill_routing_description）。
func (b *TreeBuilder) composeSkillRoutingDescription(description, selectWhen, dontSelectWhen string) string {
	parts := []string{compactProfileField(description, b.settings.SkillProfileDescriptionLimit)}
	if b.settings.SkillProfileSelectRulesEnabled && selectWhen != "" {
		parts = append(parts, fmt.Sprintf("Select when: %s",
			compactProfileField(selectWhen, b.settings.SkillProfileRuleLimit)))
	}
	if b.settings.SkillProfileSelectRulesEnabled && dontSelectWhen != "" {
		parts = append(parts, fmt.Sprintf("Don't select when: %s",
			compactProfileField(dontSelectWhen, b.settings.SkillProfileRuleLimit)))
	}
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return trimSpacePy(pyJoin("\n", kept))
}

// buildTreePreset 预设产出（对齐 _build_tree_preset）。
func (b *TreeBuilder) buildTreePreset(treeDict map[string]any, showTree bool) map[string]any {
	console.Print("\n[bold]Step 3: Preparing tree preset...[/bold]")
	presetDict := b.presetWriter.TreeToOrchestratorPreset(treeDict)
	if showTree {
		console.Print("\n[bold]Tree Structure:[/bold]")
		b.presetWriter.PrintTree(treeDict)
	}
	return presetDict
}

// printBuildSummary 构建摘要（对齐 _print_build_summary）。
func (b *TreeBuilder) printBuildSummary() {
	summaryLines := []string{fmt.Sprintf("[bold green]Done![/bold green] (%d LLM calls)", b.state.LLMCalls)}
	if b.settings.CacheObservability {
		summaryLines = append(summaryLines,
			fmt.Sprintf("Cache hits/misses/unknown: %d/%d/%d",
				b.state.CacheHits, b.state.CacheMisses, b.state.CacheUnknown),
			fmt.Sprintf("Unique prompt fingerprints: %d", len(b.state.PromptFingerprints)))
	}
	console.Print(shared.Fit(pyJoin("\n", summaryLines)))
}

// buildTree 建树主循环（对齐 _build_tree：pending 队列 + 活跃作业表 +
// 先完成先收割按 node.id 排序入队）。
func (b *TreeBuilder) buildTree(skills []map[string]any, verbose bool) *TreeNode {
	console.Print("\n[bold]Step 2: Building tree structure...[/bold]")
	root := NewTreeNode("root", "Root")
	root.Description = "Skill capability tree root"
	b.state.LeafSkills = 0
	jobs := make(chan *buildJob, 1024)
	// enqueued 在制作业数（已 spawn 未投递）；原子计数替代 Python
	// pending/active 双集合，消除 close 与子作业提交的竞态。
	// 递减挪入 harvestMu 保护的投递段内：保证「计数>0 ⇒ 必有未收割投递」，
	// 否则主循环可能带着过期计数阻塞在 jobs 接收上（worker 已递减归零退出，
	// 无人再投递 → 600s 挂死，CI 实证 TestBuildTreeViaBuilder /
	// TestBuilderNewAndBuild 各一次）
	var enqueued atomic.Int64
	// harvestMu 使 worker 侧「递减+投递」与收割侧「缓冲空+计数归零」的联合
	// 判定互斥，关闭两侧检查窗口交错导致的挂死与漏收
	var harvestMu sync.Mutex
	sem := make(chan struct{}, b.maxWorkers)

	submit := func(job QueuedNode) {
		enqueued.Add(1)
		go func(job QueuedNode) {
			sem <- struct{}{}
			defer func() { <-sem }()
			groups, err := func() (groups []ChildGroup, err error) {
				defer func() {
					if r := recover(); r != nil {
						if e, ok := r.(error); ok {
							err = e
							return
						}
						panic(r)
					}
				}()
				return b.processNode(job.Node, job.Skills, job.Depth, job.ParentContext, verbose), nil
			}()
			harvestMu.Lock()
			enqueued.Add(-1)
			jobs <- &buildJob{node: job.Node, depth: job.Depth, groups: groups, err: err}
			harvestMu.Unlock()
		}(job)
	}

	submit(QueuedNode{Node: root, Skills: skills, Depth: 0, ParentContext: nil})

	// 收割循环（对齐 wait FIRST_COMPLETED 语义：完成即收割、子组按序入队）。
	// 退出条件 = 投递缓冲已空且在制归零，二者在锁内联合判定：worker 的
	// 「递减+投递」整段持锁，杜绝「缓冲已空但投递尚未落袋」的漏收窗口。
	for {
		// 先把缓冲收割到空（不持锁；worker 持锁投递只写不读，不互斥）
		select {
		case job := <-jobs:
			b.harvestBuildJob(job, submit)
			continue
		default:
		}
		harvestMu.Lock()
		if len(jobs) == 0 && enqueued.Load() == 0 {
			harvestMu.Unlock()
			break
		}
		harvestMu.Unlock()
		// 计数>0 ⇒ 必有在制 goroutine 待投递，阻塞收割安全
		job := <-jobs
		b.harvestBuildJob(job, submit)
	}

	b.repairTree(root, skills, verbose)
	return root
}

// harvestBuildJob 收割单个作业结果（对齐 _harvest_finished_nodes：异常红字
// 跳过；子组按序入队）。
func (b *TreeBuilder) harvestBuildJob(job *buildJob, submit func(QueuedNode)) {
	if job.err != nil {
		console.Print(fmt.Sprintf("[red]Error processing %s: %v[/red]", job.node.ID, job.err))
		return
	}
	for _, childGroup := range job.groups {
		queued := queueChildNode(childGroup, job.depth+1)
		submit(queued)
	}
}

// repairTree 建树后修复（对齐 _repair_tree：审计→后处理→等价归一→审计）。
func (b *TreeBuilder) repairTree(root *TreeNode, sourceSkills []map[string]any, verbose bool) {
	b.auditTree(root, sourceSkills)
	if b.settings.PostprocessEnabled && b.settings.PostprocessMaxPasses > 0 {
		b.repairEngine.PostprocessTree(root, verbose)
	}
	if b.settings.EquivGroupingEnabled {
		b.NormalizeToEquivalenceGroups(root, verbose)
	}
	b.auditTree(root, sourceSkills)
}

// collectLeafSkills 叶技能 id 集（对齐 _collect_leaf_skills）。
func (b *TreeBuilder) collectLeafSkills(node *TreeNode) map[string]bool {
	seenIDs := map[string]bool{}
	frontier := []*TreeNode{node}
	for len(frontier) > 0 {
		current := frontier[len(frontier)-1]
		frontier = frontier[:len(frontier)-1]
		if len(current.Children) > 0 {
			frontier = append(frontier, current.Children...)
			continue
		}
		for _, skill := range current.Skills {
			seenIDs[skill.ID] = true
		}
	}
	return seenIDs
}

// auditTree 完整性审计（对齐 _audit_tree：缺失技能挂 fallback 分支）。
func (b *TreeBuilder) auditTree(root *TreeNode, inputSkills []map[string]any) {
	expectedIDs := map[string]bool{}
	for _, skill := range inputSkills {
		id := pyStrStrip(mapGet(skill, "id"))
		if id != "" {
			expectedIDs[id] = true
		}
	}
	discoveredIDs := b.collectLeafSkills(root)
	var missingIDs []string
	for id := range expectedIDs {
		if !discoveredIDs[id] {
			missingIDs = append(missingIDs, id)
		}
	}
	sort.Strings(missingIDs)
	if len(missingIDs) == 0 {
		return
	}

	missingLookup := map[string]map[string]any{}
	for _, skill := range inputSkills {
		missingLookup[pyStrStrip(mapGet(skill, "id"))] = skill
	}
	recoveredPayloads := []map[string]any{}
	for _, skillID := range missingIDs {
		if payload, ok := missingLookup[skillID]; ok {
			recoveredPayloads = append(recoveredPayloads, payload)
		}
	}
	console.Print(shared.NewRichPanel(strings.Join([]string{
		fmt.Sprintf("[bold red]Recovered %d missing skills after tree construction.[/bold red]", len(recoveredPayloads)),
		"They have been attached under a fallback branch to preserve index completeness.",
	}, "\n")))

	fallbackBranch := NewTreeNode("uncategorized", "Uncategorized")
	fallbackBranch.Description = "Skills recovered by integrity audit after tree construction."
	fallbackBranch.Depth = 1
	fallbackBranch.ParentID = &root.ID
	b.operations.AssignSkillsToLeaf(fallbackBranch, recoveredPayloads)
	root.Children = append(root.Children, fallbackBranch)
}

// queueChildNode 子组入队（对齐 _queue_child_node）。
func queueChildNode(childGroup ChildGroup, depth int) QueuedNode {
	return QueuedNode{
		Node:   childGroup.Node,
		Skills: childGroup.Skills,
		Depth:  depth,
		ParentContext: map[string]any{
			"name":        childGroup.Node.Name,
			"description": childGroup.Node.Description,
		},
	}
}

// processNode 节点处理委派（对齐 _process_node）。
func (b *TreeBuilder) processNode(node *TreeNode, skills []map[string]any, depth int, parentContext map[string]any, verbose bool) []ChildGroup {
	return b.expansionEngine.ProcessNode(node, skills, depth, parentContext, verbose)
}

// assignSkillsToLeaf 叶挂载（对齐 _assign_skills_to_leaf：Skill 物化 +
// 进度计数持锁推进）。
func (b *TreeBuilder) assignSkillsToLeaf(node *TreeNode, skills []map[string]any) {
	for _, skillData := range skills {
		node.Skills = append(node.Skills, skillFromData(skillData, node.ID))
	}
	// Python: with state.counter_lock —— 进度更新经 rich 降级桩 no-op，
	// 计数递增在单线程收割路径执行（无并发写者）
	b.state.CounterLock.Lock()
	b.state.LeafSkills += len(skills)
	b.state.CounterLock.Unlock()
}

// skillFromData 技能物化（对齐 _skill_from_data）。
func skillFromData(skillData map[string]any, path string) *Skill {
	stars := 0
	if v, ok := skillData["stars"].(int); ok {
		stars = v
	}
	isOfficial, _ := skillData["is_official"].(bool)
	return &Skill{
		ID:                pyStr(mapGet(skillData, "id")),
		Name:              pyStr(mapDefault(skillData, "name", pyStr(mapGet(skillData, "id")))),
		Description:       pyStr(mapDefault(skillData, "description", "")),
		Path:              path,
		SkillPath:         pyStr(mapDefault(skillData, "skill_path", "")),
		Content:           pyStr(mapDefault(skillData, "content", "")),
		SelectWhen:        pyStr(mapDefault(skillData, "select_when", "")),
		DontSelectWhen:    pyStr(mapDefault(skillData, "dont_select_when", "")),
		SourceDescription: pyStr(mapDefault(skillData, "source_description", "")),
		GithubURL:         pyStr(mapDefault(skillData, "github_url", "")),
		Stars:             stars,
		IsOfficial:        isOfficial,
		Author:            pyStr(mapDefault(skillData, "author", "")),
	}
}

// skillToData 技能反物化（对齐 _skill_to_data）。
func skillToData(skill *Skill) map[string]any {
	return skill.ToDict(true)
}

// ──────────────────────────── 非导出助手 ────────────────────────────

// compactProfileField 紧凑化（对齐 _compact_profile_field：splitjoin 空白
// 归一 + 截断 rstrip+"..."）。
func compactProfileField(value any, limit int) string {
	text := pyJoin(" ", strings.Fields(pyStr(value)))
	if runeLen(text) <= limit {
		return text
	}
	cut := limit - 3
	if cut < 0 {
		cut = 0
	}
	return pyRStrip(pyTruncateBytes(text, cut)) + "..."
}

// pyFirstNonNil 首个非 nil 值（or 链语义）。
func pyFirstNonNil(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

// strAny string 断言兜底。
func strAny(v any) string {
	if v == nil {
		return ""
	}
	return pyStr(v)
}
