package metis

import (
	"context"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EvolveState 一次演进 pass 的可变工作状态（知识库 + 跨任务上下文）。
// Python: orchestrator.py:158 EvolveState
type EvolveState struct {
	// Tips 文本经验列表（含失效项）
	Tips []Tip
	// Tools 代码工具列表
	Tools []*CodeTool
	// RecentQueries 最近任务 query FIFO
	RecentQueries []string
}

// EvolveAfterTaskOptions evolve_after_task 参数。
type EvolveAfterTaskOptions struct {
	TaskID          string
	Query           string
	Trajectory      string
	SelectedTipIDs  []string
	State           *EvolveState
	Threshold       int
	Outcome         string
	ExecutorContext string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// recentQueriesMax 最近 query FIFO 上限。
	// Python: orchestrator.py:37 _RECENT_QUERIES_MAX = 10
	recentQueriesMax = 10
	// recentQueryLineMax 单条 query 截断上限。
	// Python: orchestrator.py:38 _RECENT_QUERY_LINE_MAX = 300
	recentQueryLineMax = 300
	// maxRelatedTasksPerPlan 每个 plan 保留的历史相关任务上限。
	// Python: orchestrator.py:39 _MAX_RELATED_TASKS_PER_PLAN = 20
	maxRelatedTasksPerPlan = 20
)

// ──────────────────────────── 导出函数 ────────────────────────────

// LiveTips 返回未失效的 Tip 列表。
// Python: orchestrator.py:167 EvolveState.live_tips
func (s *EvolveState) LiveTips() []Tip {
	if s == nil {
		return nil
	}
	live := make([]Tip, 0, len(s.Tips))
	for _, tip := range s.Tips {
		if tip != nil && !tip.Base().IsInvalidated {
			live = append(live, tip)
		}
	}
	return live
}

// Clone 深拷贝工作状态。
func (s *EvolveState) Clone() *EvolveState {
	if s == nil {
		return nil
	}
	return &EvolveState{
		Tips:          CloneTips(s.Tips),
		Tools:         CloneCodeTools(s.Tools),
		RecentQueries: append([]string(nil), s.RecentQueries...),
	}
}

// RecordPlanCandidates 向每个选中的存活 execution_plan 追加任务快照。
// Python: orchestrator.py:42 record_plan_candidates
func RecordPlanCandidates(planTips []Tip, taskID, taskQuery string) {
	for _, tip := range planTips {
		plan, ok := tip.(*ExecutionPlan)
		if !ok || plan.Base().IsInvalidated {
			continue
		}
		exists := false
		for _, ref := range plan.CodifyCandidateTasks {
			if ref.TaskID == taskID {
				exists = true
				break
			}
		}
		if !exists {
			plan.CodifyCandidateTasks = append(plan.CodifyCandidateTasks, TaskReference{TaskID: taskID, TaskQuery: taskQuery})
		}
	}
}

// CandidateRefs 返回候选缓冲按 task_id 去重后的有序列表。
// Python: orchestrator.py:51 candidate_refs
func CandidateRefs(plan *ExecutionPlan) []TaskReference {
	if plan == nil {
		return []TaskReference{}
	}
	seen := map[string]struct{}{}
	out := make([]TaskReference, 0, len(plan.CodifyCandidateTasks))
	for _, ref := range plan.CodifyCandidateTasks {
		if _, ok := seen[ref.TaskID]; ok {
			continue
		}
		seen[ref.TaskID] = struct{}{}
		out = append(out, ref)
	}
	return out
}

// ConsumeCodifyCandidates 把已消费候选移入有界 related_tasks 历史。
// Python: orchestrator.py:60 consume_codify_candidates
func ConsumeCodifyCandidates(plan *ExecutionPlan, consumed []TaskReference) {
	if plan == nil {
		return
	}
	byID := map[string]TaskReference{}
	orderedIDs := make([]string, 0, len(plan.RelatedTasks))
	for _, ref := range plan.RelatedTasks {
		byID[ref.TaskID] = ref
		orderedIDs = append(orderedIDs, ref.TaskID)
	}
	for _, ref := range consumed {
		if _, exists := byID[ref.TaskID]; !exists {
			orderedIDs = append(orderedIDs, ref.TaskID)
		}
		byID[ref.TaskID] = ref
	}
	if len(orderedIDs) > maxRelatedTasksPerPlan {
		orderedIDs = orderedIDs[len(orderedIDs)-maxRelatedTasksPerPlan:]
	}
	related := make([]TaskReference, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		related = append(related, byID[id])
	}
	plan.RelatedTasks = related

	consumedIDs := make(map[string]struct{}, len(consumed))
	for _, ref := range consumed {
		consumedIDs[ref.TaskID] = struct{}{}
	}
	remaining := make([]TaskReference, 0, len(plan.CodifyCandidateTasks))
	for _, ref := range plan.CodifyCandidateTasks {
		if _, gone := consumedIDs[ref.TaskID]; !gone {
			remaining = append(remaining, ref)
		}
	}
	plan.CodifyCandidateTasks = remaining
}

// ApplyTipUpdates 应用有效 Tip 更新：失效目标并追加替换条目，返回生效数。
// Python: orchestrator.py:81 apply_tip_updates（tips 为指针以模拟 Python 列表原地 append）
func ApplyTipUpdates(tips *[]Tip, tools []*CodeTool, updates []*TipUpdate) int {
	if tips == nil {
		return 0
	}
	availableToolNames := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		availableToolNames[tool.FunctionName] = struct{}{}
	}
	applied := 0
	for _, update := range updates {
		if update == nil {
			continue
		}
		liveByID := map[string]Tip{}
		for _, tip := range *tips {
			if tip != nil && !tip.Base().IsInvalidated {
				liveByID[tip.Base().ID] = tip
			}
		}
		missing := []string{}
		for _, targetID := range update.TargetIDs {
			if _, ok := liveByID[targetID]; !ok {
				missing = append(missing, targetID)
			}
		}
		if len(missing) > 0 {
			logger.Debug(logComponent).
				Str("new_id", update.NewID).
				Strs("missing_targets", missing).
				Msg("[tip-update] drop: unresolved targets")
			continue
		}
		targetTips := make([]Tip, 0, len(update.TargetIDs))
		for _, targetID := range update.TargetIDs {
			targetTips = append(targetTips, liveByID[targetID])
		}
		categories := map[string]struct{}{}
		for _, tip := range targetTips {
			categories[tip.Base().Category] = struct{}{}
		}
		if len(categories) > 1 {
			logger.Debug(logComponent).
				Str("new_id", update.NewID).
				Any("categories", categories).
				Msg("[tip-update] drop: targets span categories")
			continue
		}
		var updateCategory string
		for cat := range categories {
			updateCategory = cat
		}
		targetIDSet := make(map[string]struct{}, len(update.TargetIDs))
		for _, id := range update.TargetIDs {
			targetIDSet[id] = struct{}{}
		}
		collides := false
		for tipID := range liveByID {
			if _, isTarget := targetIDSet[tipID]; isTarget {
				continue
			}
			if tipID == update.NewID {
				collides = true
				break
			}
		}
		if collides {
			logger.Debug(logComponent).
				Str("new_id", update.NewID).
				Msg("[tip-update] drop: new_id collides with a live tip")
			continue
		}
		_, isPlan := targetTips[0].(*ExecutionPlan)
		mergedSourceTaskIDs := []string{}
		mergedRelated := []TaskReference{}
		mergedCandidates := []TaskReference{}
		seenSources := map[string]struct{}{}
		seenRelated := map[string]struct{}{}
		seenCandidates := map[string]struct{}{}
		for _, tip := range targetTips {
			base := tip.Base()
			base.IsInvalidated = true
			for _, sourceID := range base.SourceTaskIDs {
				if _, ok := seenSources[sourceID]; ok {
					continue
				}
				seenSources[sourceID] = struct{}{}
				mergedSourceTaskIDs = append(mergedSourceTaskIDs, sourceID)
			}
			if plan, ok := tip.(*ExecutionPlan); ok {
				for _, ref := range plan.RelatedTasks {
					if _, seen := seenRelated[ref.TaskID]; seen {
						continue
					}
					seenRelated[ref.TaskID] = struct{}{}
					mergedRelated = append(mergedRelated, ref)
				}
				for _, ref := range plan.CodifyCandidateTasks {
					if _, seen := seenCandidates[ref.TaskID]; seen {
						continue
					}
					seenCandidates[ref.TaskID] = struct{}{}
					mergedCandidates = append(mergedCandidates, ref)
				}
			}
		}
		for _, sourceID := range update.SourceTaskIDs {
			if _, ok := seenSources[sourceID]; ok {
				continue
			}
			seenSources[sourceID] = struct{}{}
			mergedSourceTaskIDs = append(mergedSourceTaskIDs, sourceID)
		}
		var newTip Tip
		if isPlan {
			dependent := []string{}
			for _, name := range update.NewDependentToolNames {
				if _, ok := availableToolNames[name]; ok {
					dependent = append(dependent, name)
				}
			}
			newTip = &ExecutionPlan{
				BaseTip: BaseTip{
					ID:            update.NewID,
					SourceTaskIDs: mergedSourceTaskIDs,
					Content:       update.NewContent,
					Category:      updateCategory,
				},
				RelatedTasks:         mergedRelated,
				CodifyCandidateTasks: mergedCandidates,
				DependentToolNames:   dependent,
			}
		} else {
			newTip = TipClassForCategory(updateCategory)(BaseTip{
				ID:            update.NewID,
				SourceTaskIDs: mergedSourceTaskIDs,
				Content:       update.NewContent,
				Category:      updateCategory,
			})
		}
		*tips = append(*tips, newTip)
		if isPlan {
			for _, tool := range tools {
				if tool.SourcePlanID != nil {
					if _, isTarget := targetIDSet[*tool.SourcePlanID]; isTarget {
						newID := update.NewID
						tool.SourcePlanID = &newID
					}
				}
			}
		}
		applied++
	}
	return applied
}

// SanitizeQuery 折叠空白并截断最近 query 行。
// Python: orchestrator.py:174 _sanitize_query
func SanitizeQuery(query string) string {
	oneLine := strings.Join(strings.Fields(query), " ")
	runes := []rune(oneLine)
	if len(runes) > recentQueryLineMax {
		return string(runes[:recentQueryLineMax-3]) + "..."
	}
	return oneLine
}

// GroupCodifyByPlan 按 source_plan_id 将新工具分桶到存活 plan。
// Python: orchestrator.py:183 group_codify_by_plan
func GroupCodifyByPlan(newTools []*CodeTool, tips []Tip) []CodifiedPlanTools {
	planLookup := map[string]*ExecutionPlan{}
	for _, tip := range tips {
		if plan, ok := tip.(*ExecutionPlan); ok && !plan.Base().IsInvalidated {
			planLookup[plan.Base().ID] = plan
		}
	}
	bucket := map[string][]*CodeTool{}
	order := []string{}
	for _, tool := range newTools {
		if tool.SourcePlanID == nil || *tool.SourcePlanID == "" {
			continue
		}
		pid := *tool.SourcePlanID
		if _, ok := planLookup[pid]; !ok {
			continue
		}
		if _, exists := bucket[pid]; !exists {
			order = append(order, pid)
		}
		bucket[pid] = append(bucket[pid], tool)
	}
	out := make([]CodifiedPlanTools, 0, len(order))
	for _, pid := range order {
		out = append(out, CodifiedPlanTools{Plan: planLookup[pid], Tools: bucket[pid]})
	}
	return out
}

// EvolveAfterTask 对一条任务轨迹执行代码提炼/文本反思并修改 state。
// Python: orchestrator.py:217 evolve_after_task
func EvolveAfterTask(ctx context.Context, llm PromptLLM, opts EvolveAfterTaskOptions) {
	state := opts.State
	if state == nil {
		return
	}
	selected := make(map[string]struct{}, len(opts.SelectedTipIDs))
	for _, id := range opts.SelectedTipIDs {
		selected[id] = struct{}{}
	}
	taskTips := make([]Tip, 0)
	for _, tip := range state.Tips {
		if tip == nil {
			continue
		}
		if _, ok := selected[tip.Base().ID]; ok {
			taskTips = append(taskTips, tip)
		}
	}
	// 1. 仅成功任务记录 plan 候选证据
	if strings.ToLower(strings.TrimSpace(opts.Outcome)) == "success" {
		RecordPlanCandidates(taskTips, opts.TaskID, opts.Query)
	}
	// 2. plan-counter 代码提炼（code-first）
	updateContext := []CodifiedPlanTools{}
	newTools, err := codifyPlanOnly(ctx, llm, taskTips, state, opts.Threshold, opts.ExecutorContext)
	if err != nil {
		logger.Warn(logComponent).
			Err(err).
			Str("task_id", opts.TaskID).
			Msg("plan-counter codify FAILED")
	} else if len(newTools) > 0 {
		state.Tools = append(state.Tools, newTools...)
		PopulateDependencies(state.Tools)
		updateContext = GroupCodifyByPlan(newTools, state.Tips)
	}
	// 3. 文本反思（最后执行，看到提炼后的工具）
	newItems, err := ReflectText(ctx, llm, ReflectTextOptions{
		TaskID:           opts.TaskID,
		Query:            opts.Query,
		Trajectory:       opts.Trajectory,
		ExistingTips:     state.Tips,
		ExistingTools:    state.Tools,
		RecentQueries:    state.RecentQueries,
		RecentlyCodified: updateContext,
		Outcome:          opts.Outcome,
		ExecutorContext:  opts.ExecutorContext,
	})
	if err != nil {
		logger.Warn(logComponent).
			Err(err).
			Str("task_id", opts.TaskID).
			Msg("text reflection FAILED")
	} else {
		newTips := make([]Tip, 0)
		newUpdates := make([]*TipUpdate, 0)
		for _, item := range newItems {
			switch v := item.(type) {
			case Tip:
				newTips = append(newTips, v)
			case *TipUpdate:
				newUpdates = append(newUpdates, v)
			}
		}
		liveIDs := map[string]struct{}{}
		for _, tip := range state.Tips {
			if tip != nil && !tip.Base().IsInvalidated {
				liveIDs[tip.Base().ID] = struct{}{}
			}
		}
		for _, tip := range newTips {
			if _, exists := liveIDs[tip.Base().ID]; exists {
				logger.Warn(logComponent).
					Str("tip_id", tip.Base().ID).
					Msg("dropping create: collides with a live tip")
				continue
			}
			liveIDs[tip.Base().ID] = struct{}{}
			state.Tips = append(state.Tips, tip)
		}
		if len(newUpdates) > 0 {
			ApplyTipUpdates(&state.Tips, state.Tools, newUpdates)
		}
	}
	// 4. 将本次 query 推入最近 query FIFO
	state.RecentQueries = append(state.RecentQueries, SanitizeQuery(opts.Query))
	if len(state.RecentQueries) > recentQueriesMax {
		state.RecentQueries = state.RecentQueries[len(state.RecentQueries)-recentQueriesMax:]
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// codifyPlanOnly 对达到阈值的选中 plan 逐个提炼（单 plan 失败隔离）。
// Python: orchestrator.py:200 _codify_plan_only
func codifyPlanOnly(
	ctx context.Context,
	llm PromptLLM,
	taskTips []Tip,
	state *EvolveState,
	threshold int,
	executorContext string,
) ([]*CodeTool, error) {
	newTools := []*CodeTool{}
	for _, tip := range taskTips {
		plan, ok := tip.(*ExecutionPlan)
		if !ok || plan.Base().IsInvalidated {
			continue
		}
		cands := CandidateRefs(plan)
		if len(cands) < threshold {
			continue
		}
		ordered := append([]TaskReference(nil), cands...)
		// Python sorted(cands, key=lambda ref: ref.task_id)
		sortTaskRefsByID(ordered)
		pairs := make([][2]string, 0, len(ordered))
		for _, ref := range ordered {
			pairs = append(pairs, [2]string{ref.TaskID, ref.TaskQuery})
		}
		existingTools := append(append([]*CodeTool{}, state.Tools...), newTools...)
		tools, err := ReflectCodePlanOnly(ctx, llm, ReflectCodePlanOnlyOptions{
			Plan:            plan,
			CandidatePairs:  pairs,
			RelatedTasks:    plan.RelatedTasks,
			ExistingTools:   existingTools,
			ExecutorContext: executorContext,
		})
		if err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("plan_id", plan.Base().ID).
				Msg("plan-only codify FAILED; buffer kept")
			continue
		}
		newTools = append(newTools, tools...)
		ConsumeCodifyCandidates(plan, cands)
	}
	return newTools, nil
}

// sortTaskRefsByID 按 task_id 升序（插入排序，保持稳定）。
func sortTaskRefsByID(refs []TaskReference) {
	for i := 1; i < len(refs); i++ {
		for j := i; j > 0 && refs[j].TaskID < refs[j-1].TaskID; j-- {
			refs[j], refs[j-1] = refs[j-1], refs[j]
		}
	}
}
