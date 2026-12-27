package metis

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
