package workflows

// subtree_rebuild.go 对齐 subtree_rebuild.py：增量 LLM 子树重建（组发现/
// 递归展开/子树重挂）与响应归一纯函数。

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/tree"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/workflows/treetext"
)

// subtreeRebuildLogScope 子树重建日志（对齐 index_builder logger）。
const subtreeRebuildLogScope = "index_builder"

// ──────────────────────────── 结构体 ────────────────────────────

// IncrementalSubtreeRebuilder 增量子树重建器（对齐 IncrementalSubtreeRebuilder）。
type IncrementalSubtreeRebuilder struct {
	// config 解析配置
	config *ResolvedBuildConfig
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewIncrementalSubtreeRebuilder 构造（对齐 __init__）。
func NewIncrementalSubtreeRebuilder(config *ResolvedBuildConfig) *IncrementalSubtreeRebuilder {
	return &IncrementalSubtreeRebuilder{config: config}
}

// Rebuild 重建入口（对齐 rebuild：无模型/无根/叶不足 → nil；LLM 组 → 重挂；
// 异常 → 告警 nil）。
func (r *IncrementalSubtreeRebuilder) Rebuild(nodes []map[string]any, rootCid string, recordsByWorker map[string]build.CatalogRecord, maxDirectLeafChildren int) []map[string]any {
	if r.config.LLMModel == "" {
		return nil
	}
	normalized := normalizedCopy(nodes)
	var rootNode map[string]any
	for _, node := range normalized {
		if pyStr(node["cid"]) != rootCid {
			continue
		}
		if pyStr(node["type"]) != "branch" {
			continue
		}
		rootNode = node
		break
	}
	if rootNode == nil {
		return nil
	}
	leaves := []map[string]any{}
	for _, node := range normalized {
		if pyStr(node["type"]) == "branch" {
			continue
		}
		if IsDescendantCid(pyStr(node["cid"]), rootCid) {
			leaves = append(leaves, node)
		}
	}
	if len(leaves) < 2 {
		return nil
	}
	groups, err := r.expandLLMSubtreeGroups(rootCid, rootNode, leaves, recordsByWorker,
		maxDirectLeafChildren, cidDepth(rootCid))
	if err != nil || len(groups) == 0 {
		if err != nil {
			logger.Warn(logger.ComponentCommon).Str("scope", subtreeRebuildLogScope).
				Str("branch", rootCid).Err(err).
				Msg("incremental llm subtree rebuild skipped")
		}
		return nil
	}
	rebuilt := BuildSubtreeFromLLMGroups(normalized, rootCid, leaves, groups, recordsByWorker, maxDirectLeafChildren)
	logger.Info(logger.ComponentCommon).Str("scope", subtreeRebuildLogScope).
		Str("branch", rootCid).Int("groups", countLLMSubtreeGroups(groups)).
		Msg("incremental llm subtree rebuild succeeded")
	return rebuilt
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// expandLLMSubtreeGroups 组递归展开（对齐 _expand_llm_subtree_groups：超限
// 分组嵌套一层层展开，失败整体放弃）。
func (r *IncrementalSubtreeRebuilder) expandLLMSubtreeGroups(rootCid string, rootNode map[string]any, leaves []map[string]any, recordsByWorker map[string]build.CatalogRecord, maxDirectLeafChildren, depth int) ([]map[string]any, error) {
	maxDepth := r.config.TreeMaxDepth
	if maxDepth < 1 {
		maxDepth = 1
	}
	if depth >= maxDepth {
		return nil, nil
	}
	groups, err := r.requestLLMSubtreeGroups(rootCid, rootNode, leaves, recordsByWorker, maxDirectLeafChildren)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, nil
	}
	leafByWorker := map[string]map[string]any{}
	for _, leaf := range leaves {
		leafByWorker[pyStr(leaf["worker_id"])] = leaf
	}
	expanded := []map[string]any{}
	for groupIndex, group := range groups {
		skillIDs := filterKnownSkillIDs(group["skill_ids"], leafByWorker)
		if len(skillIDs) == 0 {
			continue
		}
		expandedGroup := map[string]any{}
		for k, v := range group {
			expandedGroup[k] = v
		}
		expandedGroup["skill_ids"] = skillIDs
		if len(skillIDs) > maxDirectLeafChildren {
			if depth+1 >= maxDepth {
				return nil, nil
			}
			rawSegment := pyStr(pyFirstNonNil(group["id"], group["name"]))
			if rawSegment == "" {
				rawSegment = fmt.Sprintf("group-%d", groupIndex+1)
			}
			segment := treetext.SlugTerm(rawSegment, fmt.Sprintf("group-%d", groupIndex+1))
			nestedRootCid := segment
			if rootCid != "" {
				nestedRootCid = rootCid + "." + segment
			}
			childLeaves := make([]map[string]any, 0, len(skillIDs))
			for _, skillID := range skillIDs {
				childLeaves = append(childLeaves, leafByWorker[skillID])
			}
			childGroups, err := r.expandLLMSubtreeGroups(nestedRootCid,
				map[string]any{"cid": nestedRootCid,
					"description": pyStr(pyFirstNonNil(group["description"], group["name"]))},
				childLeaves, recordsByWorker, maxDirectLeafChildren, depth+1)
			if err != nil {
				return nil, err
			}
			if len(childGroups) == 0 {
				return nil, nil
			}
			expandedGroup["children"] = childGroups
		}
		expanded = append(expanded, expandedGroup)
	}
	if len(expanded) == 0 {
		return nil, nil
	}
	return expanded, nil
}

// requestLLMSubtreeGroups 组请求（对齐 _request_llm_subtree_groups：system
// /no_think + SUBTREE_REBUILD_PROMPT + 温度 0 max_tokens 2048）。
func (r *IncrementalSubtreeRebuilder) requestLLMSubtreeGroups(rootCid string, rootNode map[string]any, leaves []map[string]any, recordsByWorker map[string]build.CatalogRecord, maxDirectLeafChildren int) ([]map[string]any, error) {
	client, err := r.llmSubtreeClient()
	if err != nil {
		return nil, err
	}
	sortedLeaves := append([]map[string]any(nil), leaves...)
	sort.SliceStable(sortedLeaves, func(i, j int) bool {
		return pyStr(sortedLeaves[i]["worker_id"]) < pyStr(sortedLeaves[j]["worker_id"])
	})
	skillsPayload := []map[string]any{}
	for _, leaf := range sortedLeaves {
		workerID := pyStr(leaf["worker_id"])
		name := workerID
		description := pyStr(leaf["description"])
		if record, ok := recordsByWorker[workerID]; ok {
			name = pyOr(record.Name, workerID)
			description = pyOr(record.Description, description)
		}
		skillsPayload = append(skillsPayload, map[string]any{
			"skill_id":    workerID,
			"name":        name,
			"description": description,
		})
	}
	parentBranch, _ := json.MarshalIndent(map[string]any{
		"cid":         rootCid,
		"description": pyStr(rootNode["description"]),
	}, "", "  ")
	skillsJSON, _ := json.MarshalIndent(skillsPayload, "", "  ")
	systemPrompt := "/no_think\n" +
		"You rebuild one capability-tree subtree for skill routing. " +
		"Return one JSON object only. Do not explain."
	userPrompt := pythonsem.PyLiteralFormat(tree.SubtreeRebuildPrompt, map[string]string{
		"parent_branch":            string(parentBranch),
		"skills_payload":           string(skillsJSON),
		"max_direct_leaf_children": fmt.Sprintf("%d", maxDirectLeafChildren),
	})
	resp, err := client.ChatCompletion(context.Background(), &tree.ChatRequest{
		Model: r.config.LLMModel,
		Messages: []tree.ChatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userPrompt},
		},
		MaxTokens:      2048,
		TimeoutSeconds: r.config.TreeTimeoutSeconds,
		ExtraBody:      map[string]any{"temperature": 0},
	})
	if err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("subtree rebuild returned no choices")
	}
	content := resp.Choices[0].MessageContent
	payload := ExtractJSONObject(content)
	validWorkerIDs := map[string]bool{}
	for _, leaf := range leaves {
		validWorkerIDs[pyStr(leaf["worker_id"])] = true
	}
	return NormalizeLLMSubtreeGroups(payload, validWorkerIDs), nil
}

// llmSubtreeClient 客户端（对齐 _llm_subtree_client：配置优先，密钥构造）。
func (r *IncrementalSubtreeRebuilder) llmSubtreeClient() (tree.ChatClient, error) {
	if c, ok := r.config.LLMClient.(tree.ChatClient); ok && c != nil {
		return c, nil
	}
	if r.config.TreeLLMAPIKey == "" {
		return nil, fmt.Errorf("llm_api_key is required for incremental LLM subtree rebuild")
	}
	return tree.NewOpenAIClient(r.config.TreeLLMAPIKey, r.config.TreeLLMBaseURL), nil
}

// ──────────────────────────── 导出纯函数 ────────────────────────────

// IsDescendantCid 后代判定（对齐 is_descendant_cid）。
func IsDescendantCid(cid, rootCid string) bool {
	return cid != "" && rootCid != "" && strings.HasPrefix(cid, rootCid+".")
}

// NormalizeLLMSubtreeGroups 组归一（对齐 normalize_llm_subtree_groups：白名单
// 去重 → 缺失叶并入最大组）。
func NormalizeLLMSubtreeGroups(payload map[string]any, validWorkerIDs map[string]bool) []map[string]any {
	rawGroups, ok := payload["groups"].([]any)
	if !ok {
		return nil
	}
	groups := []map[string]any{}
	seen := map[string]bool{}
	for index, rawGroup := range rawGroups {
		groupData, ok := rawGroup.(map[string]any)
		if !ok {
			continue
		}
		skillIDs := []string{}
		rawSkillIDs, _ := groupData["skill_ids"].([]any)
		for _, rawSkillID := range rawSkillIDs {
			skillID := strings.TrimSpace(pyStr(rawSkillID))
			if validWorkerIDs[skillID] && !seen[skillID] {
				skillIDs = append(skillIDs, skillID)
				seen[skillID] = true
			}
		}
		if len(skillIDs) == 0 {
			continue
		}
		name := strings.TrimSpace(pyStr(pyFirstNonNil(groupData["name"], groupData["id"])))
		if name == "" {
			name = fmt.Sprintf("group-%d", index+1)
		}
		id := strings.TrimSpace(pyStr(groupData["id"]))
		if id == "" {
			id = name
		}
		if id == "" {
			id = fmt.Sprintf("group-%d", index+1)
		}
		groups = append(groups, map[string]any{
			"id":          id,
			"name":        name,
			"description": strings.TrimSpace(pyStr(groupData["description"])),
			"skill_ids":   skillIDs,
		})
	}
	var missing []string
	for id := range validWorkerIDs {
		if !seen[id] {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		if len(groups) == 0 {
			return nil
		}
		// max(groups, key=(len(skill_ids), str(id)))
		best := 0
		for i := 1; i < len(groups); i++ {
			bi, _ := groups[best]["skill_ids"].([]string)
			ci, _ := groups[i]["skill_ids"].([]string)
			if len(ci) > len(bi) || (len(ci) == len(bi) && pyStr(groups[i]["id"]) > pyStr(groups[best]["id"])) {
				best = i
			}
		}
		existing, _ := groups[best]["skill_ids"].([]string)
		groups[best]["skill_ids"] = append(append([]string(nil), existing...), missing...)
	}
	return groups
}

// BuildSubtreeFromLLMGroups 子树重挂（对齐 build_subtree_from_llm_groups：
// 保留根外节点 → 组递归挂载 → 叶 cid 重分配 → cid 排序）。
func BuildSubtreeFromLLMGroups(nodes []map[string]any, rootCid string, leaves []map[string]any, groups []map[string]any, recordsByWorker map[string]build.CatalogRecord, maxDirectLeafChildren int) []map[string]any {
	retained := []map[string]any{}
	for _, node := range nodes {
		cid := pyStr(node["cid"])
		if cid == rootCid || !IsDescendantCid(cid, rootCid) {
			copied := map[string]any{}
			for k, v := range node {
				copied[k] = v
			}
			retained = append(retained, copied)
		}
	}
	leafByWorker := map[string]map[string]any{}
	for _, leaf := range leaves {
		copied := map[string]any{}
		for k, v := range leaf {
			copied[k] = v
		}
		leafByWorker[pyStr(leaf["worker_id"])] = copied
	}
	used := map[string]bool{}
	for _, node := range retained {
		used[pyStr(node["cid"])] = true
	}
	rebuilt := []map[string]any{}

	var appendGroup func(parentCid string, group map[string]any, groupIndex int) error
	appendGroup = func(parentCid string, group map[string]any, groupIndex int) error {
		skillIDs := filterKnownSkillIDs(group["skill_ids"], leafByWorker)
		if len(skillIDs) == 0 {
			return nil
		}
		rawSegment := pyStr(pyFirstNonNil(group["id"], group["name"]))
		if rawSegment == "" {
			rawSegment = fmt.Sprintf("group-%d", groupIndex)
		}
		segment := treetext.SlugTerm(rawSegment, fmt.Sprintf("group-%d", groupIndex))
		branchCid := treetext.UniqueChildCID(parentCid, segment, used)
		used[branchCid] = true
		rebuilt = append(rebuilt, map[string]any{
			"cid":         branchCid,
			"type":        "branch",
			"description": pyStr(pyFirstNonNil(group["description"], group["name"])),
		})
		if childGroups, ok := group["children"].([]map[string]any); ok && len(childGroups) > 0 {
			for childIndex, childGroup := range childGroups {
				if err := appendGroup(branchCid, childGroup, childIndex+1); err != nil {
					return err
				}
			}
			return nil
		}
		if len(skillIDs) > maxDirectLeafChildren {
			return fmt.Errorf("oversized LLM subtree group without child groups: %s has %d skills",
				branchCid, len(skillIDs))
		}
		for _, workerID := range skillIDs {
			leaf := leafByWorker[workerID]
			record, hasRecord := recordsByWorker[workerID]
			oldCid := pyStr(leaf["cid"])
			leafSegment := treetext.SlugTerm(workerID, "skill")
			if oldCid != "" {
				parts := strings.Split(oldCid, ".")
				leafSegment = parts[len(parts)-1]
			}
			leaf["cid"] = treetext.UniqueChildCID(branchCid, leafSegment, used)
			description := pyStr(leaf["description"])
			if hasRecord && record.Description != "" {
				description = record.Description
			}
			leaf["description"] = description
			used[pyStr(leaf["cid"])] = true
			rebuilt = append(rebuilt, leaf)
		}
		return nil
	}
	for groupIndex, group := range groups {
		if err := appendGroup(rootCid, group, groupIndex+1); err != nil {
			// Python 异常上抛由调用方捕获（rebuild 恢复 nil）；此处对齐
			// 上抛语义，由 Rebuild 外层 defer 转告警
			panic(err)
		}
	}
	all := append(retained, rebuilt...)
	sort.SliceStable(all, func(i, j int) bool { return pyStr(all[i]["cid"]) < pyStr(all[j]["cid"]) })
	return all
}

// ExtractJSONObject JSON 对象提取（对齐 extract_json_object：直解 → 首尾
// 花括号切片重解 → 空 dict）。
func ExtractJSONObject(text string) map[string]any {
	raw := strings.TrimSpace(text)
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err == nil && payload != nil {
		return payload
	}
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return map[string]any{}
	}
	if err := json.Unmarshal([]byte(raw[start:end+1]), &payload); err == nil && payload != nil {
		return payload
	}
	return map[string]any{}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// countLLMSubtreeGroups 组计数（对齐 _count_llm_subtree_groups：含嵌套）。
func countLLMSubtreeGroups(groups []map[string]any) int {
	total := 0
	for _, group := range groups {
		total++
		if childGroups, ok := group["children"].([]map[string]any); ok {
			total += countLLMSubtreeGroups(childGroups)
		}
	}
	return total
}

// cidDepth cid 层级（对齐 _cid_depth）。
func cidDepth(cid string) int {
	depth := 0
	for _, part := range strings.Split(cid, ".") {
		if part != "" {
			depth++
		}
	}
	return depth
}

// filterKnownSkillIds 已知技能过滤（对齐 _filter_known_skill_ids：list/tuple/set
// 三形态 → Go []string/[]any 双形态）。
func filterKnownSkillIDs(rawIDs any, leafByWorker map[string]map[string]any) []string {
	skillIDs := []string{}
	switch values := rawIDs.(type) {
	case []string:
		for _, item := range values {
			if _, ok := leafByWorker[item]; ok {
				skillIDs = append(skillIDs, item)
			}
		}
	case []any:
		for _, item := range values {
			skillID := pyStr(item)
			if _, ok := leafByWorker[skillID]; ok {
				skillIDs = append(skillIDs, skillID)
			}
		}
	}
	return skillIDs
}
