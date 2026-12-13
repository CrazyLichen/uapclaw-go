package tree

// prompts.go 对齐 prompts.py：最小提示词库，经 common/prompts 包从
// indexing.yaml 取模板（SYMPHONY_PROMPT_DIR 可覆盖）。

import (
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common/prompts"
)

// ──────────────────────────── 常量 ────────────────────────────

// IndexingYAML 索引提示词文件名（对齐 INDEXING_YAML）。
const IndexingYAML = prompts.IndexingYAML

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// GroupDiscoveryPrompt 分组发现模板（对齐 GROUP_DISCOVERY_PROMPT）
	GroupDiscoveryPrompt = mustPrompt("group_discovery")
	// SkillAssignmentPrompt 技能指派模板（对齐 SKILL_ASSIGNMENT_PROMPT）
	SkillAssignmentPrompt = mustPrompt("skill_assignment")
	// SkillProfilePrompt 技能画像模板（对齐 SKILL_PROFILE_PROMPT）
	SkillProfilePrompt = mustPrompt("skill_profile")
	// NodeLabelRewritePrompt 节点标签改写模板（对齐 NODE_LABEL_REWRITE_PROMPT）
	NodeLabelRewritePrompt = mustPrompt("node_label_rewrite")
	// GroupMergePrompt 分组合并模板（对齐 GROUP_MERGE_PROMPT）
	GroupMergePrompt = mustPrompt("group_merge")
	// EquivalenceGroupingPrompt 等价分组模板（对齐 EQUIVALENCE_GROUPING_PROMPT）
	EquivalenceGroupingPrompt = mustPrompt("equivalence_grouping")
	// EquivalencePairwisePrompt 等价两两判定模板（对齐 EQUIVALENCE_PAIRWISE_PROMPT）
	EquivalencePairwisePrompt = mustPrompt("equivalence_pairwise")
	// SubtreeRebuildPrompt 子树重建模板（对齐 SUBTREE_REBUILD_PROMPT）
	SubtreeRebuildPrompt = mustPrompt("subtree_rebuild")
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// mustPrompt 装载单个模板，失败即 panic（对齐 prompts.py 模块级
// get_prompt 即时执行语义：装载失败在包初始化期暴露，不延迟到调用点）。
func mustPrompt(key string) string {
	s, err := prompts.GetPrompt(IndexingYAML, key)
	if err != nil {
		panic(err)
	}
	return s
}
