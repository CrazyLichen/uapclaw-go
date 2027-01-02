package render

// disclosure.go 对齐 disclosure.py：渐进式披露——暴露片段构建（递归展开/
// 阈值停扩/单子链自动展开）、码表分配（紧凑码/边界名去重）、树与扁平双渲染、
// 选择解析（非紧凑/紧凑/JSON id 句柄/数值/标签五路）、提示词装配（bank 四象
// 限 + top2 分叉 + prefix 缓存哈希）。

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/tree"
	commonmodels "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common"
	commonprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common/prompts"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// ──────────────────────────── 常量 ────────────────────────────

// flatCompactDescriptionMaxCharsDefault 扁平紧凑描述上限（对齐
// _FLAT_COMPACT_DESCRIPTION_MAX_CHARS_DEFAULT）。
const flatCompactDescriptionMaxCharsDefault = 150

// flatCompactFieldOrderDefault 扁平紧凑字段序（对齐
// _FLAT_COMPACT_FIELD_ORDER_DEFAULT）。
var flatCompactFieldOrderDefault = []string{"category", "name", "raw_name", "description", "id"}

// ──────────────────────────── 正则 ────────────────────────────

var (
	selectionLineRE        = regexp.MustCompile(`^\s*(?:\d+[\).:-]+\s*|[-*]\s+)?(.+?)\s*$`)
	compactIDHandleRE      = regexp.MustCompile(`(?i)\[\s*id\s*:\s*([^\]\s|,:;]+)\s*\]`)
	compactJSONIDFieldRE   = regexp.MustCompile(`(?i)["'](?:id|c|code)["']\s*:\s*["']([^"'\]\s|,:;{}]+)["']`)
	compactBracketPrefixRE = regexp.MustCompile(`(?i)^\[\s*([^\]\s|,:;]+)\s*\]\s*\.`)
	queryFromPrefixRE      = regexp.MustCompile(`(?i)^\s*From\s+[^:]+:\s*`)
	representativeDescRE   = regexp.MustCompile(`(?is)(?:\n\s*|\s+)Representative descendants:\s*.+$`)
	numericLineRE          = regexp.MustCompile(`^\d+$`)
	numericEntryRE         = regexp.MustCompile(`^\d+[\).]?`)
	whitespaceRunRE        = regexp.MustCompile(`\s+`)
	whitespaceNewlineRunRE = regexp.MustCompile(`\s*\n+\s*`)
	whitespaceAllRE        = regexp.MustCompile(`\s+`)
)

// ──────────────────────────── 结构体 ────────────────────────────

// DisclosureConfig 披露配置（对齐 DisclosureConfig frozen dataclass）。
type DisclosureConfig struct {
	MaxExposureDepthPerCall     int
	ExposureThreshold           int
	CompactBoundaryCodesEnabled bool
	CompactBoundaryCodebook     []string
	FlattenFullTreeInPrompt     bool
}

// SelectableResolution 可选解析（对齐 SelectableResolution frozen dataclass）。
type SelectableResolution struct {
	Code        string
	CanonicalID string
	DisplayName string
	Label       string
	Description string
	IsTerminal  bool
	BranchPath  []string
	ScoreKey    string
	TokenID     *int
	Node        *commonmodels.RetrieverNode
	Item        *commonmodels.RetrieverItem
}

// ExposedNode 暴露节点（对齐 ExposedNode frozen dataclass）。
type ExposedNode struct {
	CanonicalID           string
	Label                 string
	Description           string
	IsSelectable          bool
	SelectableCanonicalID string
	Children              []ExposedNode
}

// ExposedFragment 暴露片段（对齐 ExposedFragment frozen dataclass + 三属性）。
type ExposedFragment struct {
	Root             ExposedNode
	RenderedTree     string
	CodeToResolution map[string]*SelectableResolution
	// ResolutionOrder 码序（Python dict 插入序等价；数值序位回退用）
	ResolutionOrder     []string
	SelectableNodes     []ExposedNode
	CandidateCodes      []string
	FragmentFingerprint string
	CodeWidth           int
	CompactCodesEnabled bool
	FlatListMode        bool
}

// BuildSystemPrompt 系统提示词（对齐 build_system_prompt 属性：top_k 缺省取
// 候选数）。
func (f *ExposedFragment) BuildSystemPrompt(topK int) string {
	resolved := topK
	if resolved < 1 {
		resolved = len(f.CodeToResolution)
		if resolved < 1 {
			resolved = 1
		}
	}
	return buildSystemPrompt(f.CompactCodesEnabled, f.FlatListMode, resolved, "")
}

// SystemPrompt 属性形态（top_k=None）。
func (f *ExposedFragment) SystemPrompt() string { return f.BuildSystemPrompt(0) }

// UserPrefix 用户前缀（对齐 user_prefix 属性）。
func (f *ExposedFragment) UserPrefix() string {
	if f.FlatListMode {
		return fmt.Sprintf("Available options:\n%s\n\nUser request:\n", f.RenderedTree)
	}
	return fmt.Sprintf("<CANDIDATE_TREE>\n%s\n</CANDIDATE_TREE>\n\n<USER_REQUEST>\n", f.RenderedTree)
}

// DisclosurePromptParts 披露提示词分段（对齐 DisclosurePromptParts）。
type DisclosurePromptParts struct {
	FullMessages    []map[string]string
	PrefixMessages  []map[string]string
	SuffixText      string
	CacheID         string
	PrefixTokenHash string
}

// selectableEntry 内联可选条目（对齐 _SelectableEntry 元组的显式化，D-L1）。
type selectableEntry struct {
	canonicalID         string
	label               string
	description         string
	selectableCanonical string
	isTerminal          bool
	selectablePath      []string
	nodeRef             *commonmodels.RetrieverNode
	itemRef             *commonmodels.RetrieverItem
}

// ──────────────────────────── 全局变量 ────────────────────────────

// promptBank 提示词 bank 缓存（对齐 _load_progressive_prompt_bank lru_cache(1)）。
var (
	promptBank     map[string]string
	promptBankMu   sync.Mutex
	staticCache    = map[string]cachedStatic{}
	staticCacheMu  sync.Mutex
	categoryLabels map[string]string
	categoryMu     sync.Mutex
)

// cachedStatic 静态提示词的缓存内容（系统提示、用户前缀、前缀 token 哈希与缓存 ID）。
type cachedStatic struct {
	systemPrompt    string
	userPrefix      string
	prefixTokenHash string
	cacheID         string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildExposedFragment 暴露片段构建（对齐 build_exposed_fragment：递归展开 →
// 扁平/树双路 → 码表/解析表/渲染/指纹）。
func BuildExposedFragment(root *commonmodels.RetrieverNode, branchPath []string, config DisclosureConfig, subtreeItemCount func(*commonmodels.RetrieverNode) int) *ExposedFragment {
	selectableEntries := []selectableEntry{}
	rootNode := expandNode(root, branchPath, maxInt(0, config.MaxExposureDepthPerCall), true,
		&config, subtreeItemCount, &selectableEntries)
	if config.FlattenFullTreeInPrompt {
		return buildFlatFragmentFromExposedSubtree(rootNode, selectableEntries, config)
	}
	codes := buildCodes(selectableEntries, config.CompactBoundaryCodesEnabled, config.CompactBoundaryCodebook)
	displayNames := buildBoundaryNames(selectableEntries)
	resolutionByCode := map[string]*SelectableResolution{}
	resolutionByCanonicalID := map[string]*SelectableResolution{}
	for i, entry := range selectableEntries {
		resolution := &SelectableResolution{
			Code:        codes[i],
			CanonicalID: entry.selectableCanonical,
			DisplayName: displayNames[i],
			Label:       entry.label,
			Description: entry.description,
			IsTerminal:  entry.isTerminal,
			BranchPath:  entry.selectablePath,
			ScoreKey:    codes[i],
			Node:        entry.nodeRef,
			Item:        entry.itemRef,
		}
		resolutionByCode[codes[i]] = resolution
		resolutionByCanonicalID[entry.canonicalID] = resolution
	}
	renderedTree := renderTree(rootNode, resolutionByCanonicalID, config.CompactBoundaryCodesEnabled, 0)
	fragment := &ExposedFragment{
		Root:                rootNode,
		RenderedTree:        renderedTree,
		CodeToResolution:    resolutionByCode,
		ResolutionOrder:     append([]string(nil), codes...),
		SelectableNodes:     iterSelectableNodes(rootNode),
		CandidateCodes:      codes,
		CodeWidth:           resolveCodeWidth(codes),
		CompactCodesEnabled: config.CompactBoundaryCodesEnabled,
		FlatListMode:        false,
	}
	fragment.FragmentFingerprint = buildFragmentFingerprint(fragment.Root, fragment.CandidateCodes)
	return fragment
}

// BuildDisclosureMessages 完整消息（对齐 build_disclosure_messages）。
func BuildDisclosureMessages(fragment *ExposedFragment, queryMessages []map[string]string, topK int) []map[string]string {
	parts := BuildDisclosurePromptParts(fragment, queryMessages, topK)
	return parts.FullMessages
}

// BuildDisclosurePromptParts 提示词分段（对齐 build_disclosure_prompt_parts：
// 查询归一 + 静态缓存 + req 前缀）。
func BuildDisclosurePromptParts(fragment *ExposedFragment, queryMessages []map[string]string, topK int) *DisclosurePromptParts {
	var queryLines []string
	for _, message := range queryMessages {
		content := strings.TrimSpace(message["content"])
		if content != "" {
			queryLines = append(queryLines, normalizeQueryContent(content))
		}
	}
	queryText := strings.TrimSpace(strings.Join(queryLines, "\n"))
	resolvedTopK := 0
	if topK > 0 {
		resolvedTopK = topK
	}
	static := buildDisclosurePromptStatic(fragment.RenderedTree, fragment.FragmentFingerprint,
		fragment.CandidateCodes, fragment.CompactCodesEnabled, fragment.FlatListMode, resolvedTopK)
	suffixText := queryText
	if !fragment.FlatListMode {
		suffixText = strings.TrimRight(fmt.Sprintf("%s\n</USER_REQUEST>", queryText), " \n\t")
	}
	reqID := make([]byte, 8)
	_, _ = rand.Read(reqID)
	suffixText = fmt.Sprintf("[req:%s]%s", hex.EncodeToString(reqID)[:16], suffixText)
	userContent := strings.TrimRight(static.userPrefix+suffixText, " \n\t")
	prefixMessages := []map[string]string{
		{"role": "system", "content": static.systemPrompt},
		{"role": "user", "content": static.userPrefix},
	}
	fullMessages := []map[string]string{
		{"role": "system", "content": static.systemPrompt},
		{"role": "user", "content": userContent},
	}
	return &DisclosurePromptParts{
		FullMessages:    fullMessages,
		PrefixMessages:  prefixMessages,
		SuffixText:      suffixText,
		CacheID:         static.cacheID,
		PrefixTokenHash: static.prefixTokenHash,
	}
}

// ParseSelectedCodes 选择解析（对齐 parse_selected_codes：紧凑/非紧凑/拼接
// 三路 + 数值/标签回退 + canonical 去重）。
func ParseSelectedCodes(fragment *ExposedFragment, output string) []*SelectableResolution {
	text := strings.TrimSpace(output)
	if text == "" || text == "0" {
		return nil
	}
	lines := parseSelectionLines(text)
	var parsedCodes []string
	if fragment.CompactCodesEnabled {
		parsedCodes = parseCompactCodes(fragment, lines)
	} else {
		parsedCodes = parseNonCompactCodes(fragment, lines)
	}
	if canParseJoinedCompactCodes(fragment, parsedCodes, text) {
		compact := strings.TrimSpace(text)
		if compact != "0" && fragment.CodeWidth > 0 && len(compact)%fragment.CodeWidth == 0 {
			var compactCodes []string
			for index := 0; index < len(compact); index += fragment.CodeWidth {
				codeEnd := index + fragment.CodeWidth
				if codeEnd > len(compact) {
					break
				}
				compactCodes = append(compactCodes, compact[index:codeEnd])
			}
			allKnown := true
			for _, code := range compactCodes {
				if _, ok := fragment.CodeToResolution[code]; !ok {
					allKnown = false
					break
				}
			}
			if allKnown {
				parsedCodes = compactCodes
			}
		}
	}
	selected := []*SelectableResolution{}
	seen := map[string]bool{}
	for _, code := range parsedCodes {
		resolution := fragment.CodeToResolution[code]
		if resolution == nil && !fragment.CompactCodesEnabled {
			resolution = matchNumericCode(fragment, code)
		}
		if resolution == nil && !fragment.CompactCodesEnabled {
			resolution = matchLabelCode(fragment, code)
		}
		if resolution == nil {
			continue
		}
		if seen[resolution.CanonicalID] {
			continue
		}
		seen[resolution.CanonicalID] = true
		selected = append(selected, resolution)
	}
	return selected
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadProgressivePromptBank 提示词 bank 装载（对齐
// _load_progressive_prompt_bank：九键必查）。
func loadProgressivePromptBank() (map[string]string, error) {
	promptBankMu.Lock()
	defer promptBankMu.Unlock()
	if promptBank != nil {
		return promptBank, nil
	}
	raw, err := commonprompts.LoadPromptYaml(commonprompts.RetrievalDisclosureYAML)
	if err != nil {
		return nil, err
	}
	bank, ok := raw["progressive_system_prompt"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("missing progressive_system_prompt in prompt yaml: %s",
			commonprompts.RetrievalDisclosureYAML)
	}
	required := []string{"shared", "shared_top2", "structure_codes", "structure_names",
		"structure_codes_flat", "structure_names_flat", "output_codes", "output_codes_flat",
		"output_names_tree", "output_names_flat"}
	var missing []string
	for _, key := range required {
		if _, exists := bank[key]; !exists {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing progressive prompt keys in %s: %v",
			commonprompts.RetrievalDisclosureYAML, missing)
	}
	out := map[string]string{}
	for key, value := range bank {
		out[key] = strings.TrimRight(fmt.Sprintf("%v", value), "\n")
	}
	promptBank = out
	return out, nil
}

// buildSystemPrompt 系统提示词装配（对齐 _build_system_prompt：legacy 回退 +
// bank 四象限 + top2 分叉）。
func buildSystemPrompt(compactCodesEnabled, flatListMode bool, topK int, candidateBlock string) string {
	resolvedTopK := maxInt(1, topK)
	if !compactCodesEnabled && flatListMode && resolvedTopK != 2 {
		legacy, err := commonprompts.GetPrompt(commonprompts.RetrievalDisclosureYAML,
			"legacy_flat_non_compact_system_prompt")
		if err != nil {
			legacy = ""
		}
		var parts []string
		if legacy != "" {
			parts = append(parts, legacy)
		}
		if rb := strings.TrimRight(candidateBlock, " \n\t"); rb != "" {
			parts = append(parts, rb)
		}
		return strings.Join(parts, "\n\n")
	}
	bank, err := loadProgressivePromptBank()
	if err != nil {
		return ""
	}
	candidateRegion := "<CANDIDATE_TREE>"
	if flatListMode {
		candidateRegion = "<CANDIDATE_LIST>"
	}
	var structureBlock, outputBlock string
	switch {
	case compactCodesEnabled && flatListMode:
		structureBlock = bank["structure_codes_flat"]
		outputBlock = bank["compact_flat_output_block"]
	case compactCodesEnabled:
		structureBlock = bank["structure_codes"]
		outputBlock = bank["output_codes"]
	case flatListMode:
		structureBlock = bank["structure_names_flat"]
		outputBlock = bank["output_names_flat"]
	default:
		structureBlock = bank["structure_names"]
		outputBlock = bank["output_names_tree"]
	}
	sharedKey := "shared"
	if resolvedTopK == 2 {
		sharedKey = "shared_top2"
	}
	filledOutput := pythonsemFormat(outputBlock, map[string]string{"top_k": strconv.Itoa(resolvedTopK)})
	return pythonsemFormat(bank[sharedKey], map[string]string{
		"top_k":            strconv.Itoa(resolvedTopK),
		"candidate_region": candidateRegion,
		"structure_block":  structureBlock,
		"candidate_block":  strings.TrimRight(candidateBlock, " \n\t"),
		"output_block":     filledOutput,
	})
}

// buildDisclosurePromptStatic 静态段缓存（对齐 _build_disclosure_prompt_static
// lru_cache(4096)：Go map 缓存无上限淘汰——指纹键空间有限，等价承载）。
func buildDisclosurePromptStatic(renderedTree, fragmentFingerprint string, candidateCodes []string, compactCodesEnabled, flatListMode bool, topK int) cachedStatic {
	resolvedTopK := topK
	if resolvedTopK < 1 {
		resolvedTopK = maxInt(1, len(candidateCodes))
	}
	cacheKey := fmt.Sprintf("%s|%s|%s|%v|%v|%d", renderedTree, fragmentFingerprint,
		strings.Join(candidateCodes, "/"), compactCodesEnabled, flatListMode, resolvedTopK)
	staticCacheMu.Lock()
	if cached, ok := staticCache[cacheKey]; ok {
		staticCacheMu.Unlock()
		return cached
	}
	staticCacheMu.Unlock()

	candidateText := fmt.Sprintf("<CANDIDATE_TREE>\n%s\n</CANDIDATE_TREE>", renderedTree)
	if flatListMode {
		candidateText = fmt.Sprintf("Available options:\n%s", renderedTree)
	}
	candidateBlock := fmt.Sprintf("# 候选列表\n%s", candidateText)
	systemPrompt := buildSystemPrompt(compactCodesEnabled, flatListMode, resolvedTopK, candidateBlock)
	userPrefix := "<USER_REQUEST>\n"
	if flatListMode {
		userPrefix = "User request:\n"
	}
	prefixPayload := fmt.Sprintf("%s\n%s\n%s\n%d\n%d\n%d",
		systemPrompt, userPrefix, fragmentFingerprint, topK,
		boolToInt(compactCodesEnabled), boolToInt(flatListMode))
	prefixTokenHash := sha256HexFor(prefixPayload)
	cacheIDSource := fmt.Sprintf("progressive-disclosure-v1\n%s\n%s", prefixTokenHash,
		strings.Join(candidateCodes, "/"))
	digest := sha256.Sum256([]byte(cacheIDSource))
	cacheID := hex.EncodeToString(digest[:])[:32]
	result := cachedStatic{systemPrompt: systemPrompt, userPrefix: userPrefix,
		prefixTokenHash: prefixTokenHash, cacheID: cacheID}
	staticCacheMu.Lock()
	staticCache[cacheKey] = result
	staticCacheMu.Unlock()
	return result
}

// normalizeQueryContent 查询归一（对齐 _normalize_query_content：剥 From 前缀）。
func normalizeQueryContent(text string) string {
	var lines []string
	for _, raw := range strings.Split(text, "\n") {
		cleaned := strings.TrimSpace(queryFromPrefixRE.ReplaceAllString(strings.TrimSpace(raw), ""))
		if cleaned != "" {
			lines = append(lines, cleaned)
		}
	}
	return strings.Join(lines, "\n")
}

// expandNode 递归展开（对齐 _expand_node：叶条目登记 → 单子链自动展开 →
// 深度/阈值停扩）。
func expandNode(node *commonmodels.RetrieverNode, currentPath []string, remainingDepth int, isRoot bool, config *DisclosureConfig, subtreeItemCount func(*commonmodels.RetrieverNode) int, selectableEntries *[]selectableEntry) ExposedNode {
	var childrenNodes []ExposedNode
	for i := range node.Items {
		item := &node.Items[i]
		canonicalID := fmt.Sprintf("item::%s", pyOrStr(item.Payload, item.ItemID))
		*selectableEntries = append(*selectableEntries, selectableEntry{
			canonicalID:         canonicalID,
			label:               pyOrStr(item.Label, item.ItemID),
			description:         item.Description,
			selectableCanonical: pyOrStr(item.Payload, item.ItemID),
			isTerminal:          true,
			selectablePath:      currentPath,
			itemRef:             item,
		})
		childrenNodes = append(childrenNodes, ExposedNode{
			CanonicalID:           canonicalID,
			Label:                 pyOrStr(item.Label, item.ItemID),
			Description:           item.Description,
			IsSelectable:          true,
			SelectableCanonicalID: pyOrStr(item.Payload, item.ItemID),
		})
	}

	childNodes := make([]*commonmodels.RetrieverNode, 0, len(node.Children))
	for i := range node.Children {
		childNodes = append(childNodes, &node.Children[i])
	}
	if shouldAutoExpandSingleChild(isRoot, remainingDepth, node, childNodes) {
		onlyChild := childNodes[0]
		childrenNodes = append(childrenNodes, expandNode(onlyChild,
			append(append([]string(nil), currentPath...), onlyChild.NodeID),
			remainingDepth-1, false, config, subtreeItemCount, selectableEntries))
		return ExposedNode{
			CanonicalID:  fmt.Sprintf("node::%s", node.NodeID),
			Label:        pyOrStr(node.Label, node.NodeID),
			Description:  node.Description,
			IsSelectable: false,
			Children:     childrenNodes,
		}
	}

	for _, child := range childNodes {
		childPath := append(append([]string(nil), currentPath...), child.NodeID)
		if remainingDepth <= 0 {
			childrenNodes = append(childrenNodes, registerSelectableBranch(child, childPath, selectableEntries))
			continue
		}
		childItemCount := subtreeItemCount(child)
		if childItemCount <= maxInt(0, config.ExposureThreshold) {
			childrenNodes = append(childrenNodes, expandNode(child, childPath,
				remainingDepth-1, false, config, subtreeItemCount, selectableEntries))
		} else {
			childrenNodes = append(childrenNodes, registerSelectableBranch(child, childPath, selectableEntries))
		}
	}
	return ExposedNode{
		CanonicalID:  fmt.Sprintf("node::%s", node.NodeID),
		Label:        pyOrStr(node.Label, node.NodeID),
		Description:  node.Description,
		IsSelectable: false,
		Children:     childrenNodes,
	}
}

// shouldAutoExpandSingleChild 单子链自动展开判定（对齐
// _should_auto_expand_single_child）。
func shouldAutoExpandSingleChild(isRoot bool, remainingDepth int, node *commonmodels.RetrieverNode, childNodes []*commonmodels.RetrieverNode) bool {
	if isRoot || len(node.Items) > 0 {
		return false
	}
	return remainingDepth > 0 && len(childNodes) == 1
}

// registerSelectableBranch 可选分支登记（对齐 _register_selectable_branch）。
func registerSelectableBranch(child *commonmodels.RetrieverNode, childPath []string, selectableEntries *[]selectableEntry) ExposedNode {
	canonicalID := fmt.Sprintf("node::%s", child.NodeID)
	*selectableEntries = append(*selectableEntries, selectableEntry{
		canonicalID:         canonicalID,
		label:               pyOrStr(child.Label, child.NodeID),
		description:         child.Description,
		selectableCanonical: child.NodeID,
		isTerminal:          false,
		selectablePath:      childPath,
		nodeRef:             child,
	})
	return ExposedNode{
		CanonicalID:           canonicalID,
		Label:                 pyOrStr(child.Label, child.NodeID),
		Description:           child.Description,
		IsSelectable:          true,
		SelectableCanonicalID: child.NodeID,
	}
}

// buildFlatFragmentFromExposedSubtree 扁平片段（对齐 _build_flat_fragment_from_exposed_subtree）。
func buildFlatFragmentFromExposedSubtree(rootNode ExposedNode, selectableEntries []selectableEntry, config DisclosureConfig) *ExposedFragment {
	sortedEntries := sortFlatEntries(selectableEntries)
	displayNames := buildBoundaryNames(sortedEntries)
	codes := buildCodes(sortedEntries, config.CompactBoundaryCodesEnabled, config.CompactBoundaryCodebook)
	resolutionByCode := map[string]*SelectableResolution{}
	resolutionByCanonicalID := map[string]*SelectableResolution{}
	var selectableNodes []ExposedNode
	for i, entry := range sortedEntries {
		resolution := &SelectableResolution{
			Code:        codes[i],
			CanonicalID: entry.selectableCanonical,
			DisplayName: displayNames[i],
			Label:       entry.label,
			Description: entry.description,
			IsTerminal:  entry.isTerminal,
			BranchPath:  entry.selectablePath,
			ScoreKey:    codes[i],
			Node:        entry.nodeRef,
			Item:        entry.itemRef,
		}
		resolutionByCode[codes[i]] = resolution
		resolutionByCanonicalID[entry.canonicalID] = resolution
		selectableNodes = append(selectableNodes, ExposedNode{
			CanonicalID:           entry.canonicalID,
			Label:                 displayNames[i],
			Description:           entry.description,
			IsSelectable:          true,
			SelectableCanonicalID: entry.selectableCanonical,
		})
	}
	flatRootNode := ExposedNode{
		CanonicalID:  rootNode.CanonicalID,
		Label:        rootNode.Label,
		Description:  rootNode.Description,
		IsSelectable: false,
		Children:     selectableNodes,
	}
	renderedTree := renderFlatList(selectableNodes, resolutionByCanonicalID, config.CompactBoundaryCodesEnabled)
	fragment := &ExposedFragment{
		Root:                flatRootNode,
		RenderedTree:        renderedTree,
		CodeToResolution:    resolutionByCode,
		ResolutionOrder:     append([]string(nil), codes...),
		SelectableNodes:     selectableNodes,
		CandidateCodes:      codes,
		CodeWidth:           resolveCodeWidth(codes),
		CompactCodesEnabled: config.CompactBoundaryCodesEnabled,
		FlatListMode:        true,
	}
	fragment.FragmentFingerprint = buildFragmentFingerprint(fragment.Root, fragment.CandidateCodes)
	return fragment
}

// sortFlatEntries 排序（对齐 _sort_flat_entries：stable_by_content 忽略）。
func sortFlatEntries(entries []selectableEntry) []selectableEntry {
	out := append([]selectableEntry(nil), entries...)
	sort.SliceStable(out, func(i, j int) bool {
		ki := pyOrStr(pyOrStr(out[i].selectableCanonical, out[i].canonicalID), out[i].label)
		kj := pyOrStr(pyOrStr(out[j].selectableCanonical, out[j].canonicalID), out[j].label)
		fi := strings.ToLower(ki)
		fj := strings.ToLower(kj)
		if fi != fj {
			return fi < fj
		}
		return strings.ToLower(out[i].label) < strings.ToLower(out[j].label)
	})
	return out
}

// iterSelectableNodes 可选节点收集（对齐 _iter_selectable_nodes）。
func iterSelectableNodes(node ExposedNode) []ExposedNode {
	out := []ExposedNode{}
	if node.IsSelectable {
		out = append(out, node)
	}
	for _, child := range node.Children {
		out = append(out, iterSelectableNodes(child)...)
	}
	return out
}

// buildCodes 码分配（对齐 _build_codes：非紧凑=边界名；码表序；数字自增）。
func buildCodes(entries []selectableEntry, compactCodesEnabled bool, compactCodebook []string) []string {
	count := len(entries)
	if count <= 0 {
		return nil
	}
	if !compactCodesEnabled {
		return buildBoundaryNames(entries)
	}
	normalizedCodebook := normalizeCodebook(compactCodebook)
	if len(normalizedCodebook) > 0 {
		if len(normalizedCodebook) < count {
			panic(fmt.Sprintf("compact codebook provides %d codes, but %d selectable nodes were exposed",
				len(normalizedCodebook), count))
		}
		return append([]string(nil), normalizedCodebook[:count]...)
	}
	codes := make([]string, count)
	for index := range count {
		codes[index] = encodeBoundaryCode(index)
	}
	return codes
}

// buildBoundaryNames 边界名（对齐 _build_boundary_names：Pascal 化 → 重名
// 分组路径限定/序号后缀）。
func buildBoundaryNames(entries []selectableEntry) []string {
	baseNames := []string{}
	for _, entry := range entries {
		selectableCanonical := strings.TrimSpace(entry.selectableCanonical)
		terminal := ""
		if selectableCanonical != "" {
			parts := strings.Split(selectableCanonical, ".")
			terminal = parts[len(parts)-1]
		}
		baseName := shared.ToPascalCase(terminal)
		if baseName == "" {
			baseName = shared.ToPascalCase(strings.ReplaceAll(selectableCanonical, ".", "-"))
		}
		if baseName == "" {
			baseName = selectableCanonical
		}
		if baseName == "" {
			baseName = strings.TrimSpace(entry.label)
		}
		baseNames = append(baseNames, baseName)
	}
	grouped := map[string][]int{}
	for index, name := range baseNames {
		grouped[name] = append(grouped[name], index)
	}
	identifiers := append([]string(nil), baseNames...)
	for name, indices := range grouped {
		if len(indices) <= 1 {
			continue
		}
		for _, index := range indices {
			var pathParts []string
			for _, part := range entries[index].selectablePath[1:] {
				trimmed := strings.TrimSpace(part)
				if trimmed == "" {
					continue
				}
				if pascal := shared.ToPascalCase(trimmed); pascal != "" {
					pathParts = append(pathParts, pascal)
				} else {
					pathParts = append(pathParts, trimmed)
				}
			}
			if len(pathParts) > 0 {
				all := append(append([]string(nil), pathParts...), name)
				identifiers[index] = strings.Join(all, "/")
			} else {
				identifiers[index] = fmt.Sprintf("%s__%d", name, index+1)
			}
		}
	}
	return identifiers
}

// normalizeCodebook 码表归一（对齐 _normalize_codebook：空串/保留 0/空白/
// 重复四报错）。
func normalizeCodebook(codebook []string) []string {
	normalized := []string{}
	seen := map[string]bool{}
	for _, rawCode := range codebook {
		code := strings.TrimSpace(rawCode)
		if code == "" {
			panic("compact codebook entries must be non-empty strings")
		}
		if code == "0" {
			panic("compact codebook cannot include reserved abstain code '0'")
		}
		for _, character := range code {
			if character == ' ' || character == '\t' || character == '\n' {
				panic(fmt.Sprintf("compact codebook entry %q cannot contain whitespace", code))
			}
		}
		if seen[code] {
			panic(fmt.Sprintf("compact codebook entry %q is duplicated", code))
		}
		seen[code] = true
		normalized = append(normalized, code)
	}
	return normalized
}

// resolveCodeWidth 码宽（对齐 _resolve_code_width：等宽取宽否则 0）。
func resolveCodeWidth(codes []string) int {
	if len(codes) == 0 {
		return 1
	}
	widths := map[int]bool{}
	for _, code := range codes {
		widths[len(code)] = true
	}
	if len(widths) == 1 {
		for w := range widths {
			return w
		}
	}
	return 0
}

// encodeBoundaryCode 数字码（对齐 _encode_boundary_code）。
func encodeBoundaryCode(index int) string {
	if index < 0 {
		index = 0
	}
	return strconv.Itoa(index + 1)
}

// renderTree 树渲染（对齐 _render_tree）。
func renderTree(node ExposedNode, resolutionByCanonicalID map[string]*SelectableResolution, compactCodesEnabled bool, depth int) string {
	indent := strings.Repeat("  ", depth)
	var identifier string
	if node.IsSelectable {
		resolution := resolutionByCanonicalID[node.CanonicalID]
		if compactCodesEnabled {
			identifier = fmt.Sprintf("%s [id: %s]", resolution.DisplayName, resolution.Code)
		} else {
			identifier = fmt.Sprintf("Candidate %s", resolution.DisplayName)
		}
	} else {
		identifier = fmt.Sprintf("Category %s", node.Label)
	}
	description := node.Description
	if node.IsSelectable {
		description = sanitizeCandidateDescription(description, false)
	}
	var lines []string
	if description != "" {
		lines = append(lines, fmt.Sprintf("%s- %s: %s", indent, identifier, description))
	} else {
		lines = append(lines, fmt.Sprintf("%s- %s", indent, identifier))
	}
	for _, child := range node.Children {
		lines = append(lines, renderTree(child, resolutionByCanonicalID, compactCodesEnabled, depth+1))
	}
	return strings.Join(lines, "\n")
}

// renderFlatList 扁平渲染（对齐 _render_flat_list：紧凑 JSON / 非紧凑行列表）。
func renderFlatList(selectableNodes []ExposedNode, resolutionByCanonicalID map[string]*SelectableResolution, compactCodesEnabled bool) string {
	if compactCodesEnabled {
		candidates := []map[string]string{}
		for _, node := range selectableNodes {
			resolution := resolutionByCanonicalID[node.CanonicalID]
			description := sanitizeCandidateDescription(node.Description, true)
			description = maybeShortenFlatCompactDescription(description)
			candidates = append(candidates, orderedFlatCompactItem(map[string]string{
				"category":    formatBranchCategory(resolution.BranchPath),
				"name":        formatFlatCompactName(resolution),
				"raw_name":    formatFlatCompactRawName(resolution),
				"description": description,
				"id":          resolution.Code,
			}))
		}
		// Python json.dumps(..., ensure_ascii=False, indent=2)：键序保持
		var sb strings.Builder
		sb.WriteString("[\n")
		for i, item := range candidates {
			if i > 0 {
				sb.WriteString(",\n")
			}
			sb.WriteString("  {\n")
			first := true
			for _, field := range flatCompactFieldOrderDefault {
				if !first {
					sb.WriteString(",\n")
				}
				first = false
				key, _ := json.Marshal(field)
				val, _ := json.Marshal(item[field])
				fmt.Fprintf(&sb, "    %s: %s", key, val)
			}
			sb.WriteString("\n  }")
		}
		sb.WriteString("\n]")
		return sb.String()
	}
	var lines []string
	for _, node := range selectableNodes {
		resolution := resolutionByCanonicalID[node.CanonicalID]
		description := sanitizeCandidateDescription(node.Description, false)
		line := fmt.Sprintf("- %s", resolution.DisplayName)
		if description != "" {
			line = fmt.Sprintf("%s: %s", line, description)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// orderedFlatCompactItem 字段序投影（对齐 _ordered_flat_compact_item）。
func orderedFlatCompactItem(fields map[string]string) map[string]string {
	out := map[string]string{}
	for _, field := range flatCompactFieldOrderDefault {
		out[field] = fields[field]
	}
	return out
}

// formatFlatCompactName 紧凑名（对齐 _format_flat_compact_name）。
func formatFlatCompactName(resolution *SelectableResolution) string {
	if !resolution.IsTerminal {
		return strings.TrimSpace(resolution.DisplayName)
	}
	label := whitespaceRunRE.ReplaceAllString(strings.TrimSpace(resolution.Label), " ")
	if label != "" {
		return label
	}
	return strings.TrimSpace(resolution.DisplayName)
}

// formatFlatCompactRawName 原始名（对齐 _format_flat_compact_raw_name：终态
// item.worker_id 优先）。
func formatFlatCompactRawName(resolution *SelectableResolution) string {
	if resolution.IsTerminal && resolution.Item != nil {
		// Python getattr(item, "worker_id", "")：RetrieverItem 无该属性恒空串
		_ = resolution.Item
	}
	return strings.TrimSpace(resolution.DisplayName)
}

// sanitizeCandidateDescription 候选描述净化（对齐 _sanitize_candidate_description：
// Representative descendants 段剥除 + 换行折叠）。
func sanitizeCandidateDescription(description string, collapseNewlines bool) string {
	text := strings.TrimSpace(description)
	if text == "" {
		return ""
	}
	text = strings.TrimSpace(representativeDescRE.ReplaceAllString(text, ""))
	if collapseNewlines {
		text = strings.TrimSpace(whitespaceNewlineRunRE.ReplaceAllString(text, " "))
	}
	return text
}

// maybeShortenFlatCompactDescription 截断（对齐 _maybe_shorten_flat_compact_description：
// 句界回溯/硬截断）。
func maybeShortenFlatCompactDescription(text string) string {
	maxChars := flatCompactDescriptionMaxCharsDefault
	cleaned := whitespaceAllRE.ReplaceAllString(strings.TrimSpace(text), " ")
	runeCleaned := []rune(cleaned)
	if len(runeCleaned) <= maxChars {
		return cleaned
	}
	boundary := -1
	for _, marker := range []string{"。", ".", "；", ";"} {
		if idx := strings.LastIndex(cleaned[:maxChars], marker); idx > boundary {
			boundary = idx
		}
	}
	if boundary >= maxInt(40, maxChars/2) {
		return strings.TrimSpace(cleaned[:boundary+1])
	}
	truncated := strings.TrimRight(string(runeCleaned[:maxChars]), " ,，;；。.")
	return truncated + "..."
}

// formatBranchCategory 分支类别（对齐 _format_branch_category：固定类目名
// 映射 + ROOT 剥除 + 末三级）。
func formatBranchCategory(branchPath []string) string {
	labels := fixedCategoryLabels()
	var out []string
	for _, rawPart := range branchPath {
		part := strings.TrimSpace(rawPart)
		if part == "" {
			continue
		}
		label := part
		if idx := strings.LastIndex(part, "."); idx >= 0 {
			label = part[idx+1:]
		}
		if strings.ToUpper(label) == "ROOT" {
			continue
		}
		if mapped, ok := labels[label]; ok {
			label = mapped
		}
		if label != "" && (len(out) == 0 || out[len(out)-1] != label) {
			out = append(out, label)
		}
	}
	if len(out) == 0 {
		return ""
	}
	if len(out) > 3 {
		out = out[len(out)-3:]
	}
	return strings.Join(out, " > ")
}

// fixedCategoryLabels 固定类目名（对齐 _fixed_category_labels lru_cache(1)：
// FIXED_ROOT_CATEGORIES 递归 id+Pascal 双键）。
func fixedCategoryLabels() map[string]string {
	categoryMu.Lock()
	defer categoryMu.Unlock()
	if categoryLabels != nil {
		return categoryLabels
	}
	labels := map[string]string{}
	var visit func(categoryID string, spec map[string]any)
	visit = func(categoryID string, spec map[string]any) {
		if spec == nil {
			return
		}
		name := strings.TrimSpace(pyStrAny(spec["name"]))
		if name != "" {
			labels[categoryID] = name
			if pascal := shared.ToPascalCase(categoryID); pascal != "" {
				labels[pascal] = name
			}
		}
		children, _ := spec["children"].(map[string]any)
		for childID, childSpec := range children {
			if child, ok := childSpec.(map[string]any); ok {
				visit(childID, child)
			}
		}
	}
	for rootID, rootSpecAny := range tree.FixedRootCategories() {
		rootSpec := rootSpecAny
		visit(rootID, rootSpec)
	}
	categoryLabels = labels
	return labels
}

// buildFragmentFingerprint 片段指纹（对齐 _build_fragment_fingerprint）。
func buildFragmentFingerprint(rootNode ExposedNode, candidateCodes []string) string {
	payload := fmt.Sprintf("%s|%s", serializeExposedNode(rootNode), strings.Join(candidateCodes, "/"))
	digest := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(digest[:])[:16]
}

// serializeExposedNode 节点序列化（对齐 _serialize_exposed_node）。
func serializeExposedNode(node ExposedNode) string {
	children := []string{}
	for _, child := range node.Children {
		children = append(children, serializeExposedNode(child))
	}
	return fmt.Sprintf("%s|%s|%d|%s", node.CanonicalID, node.Label, boolToInt(node.IsSelectable),
		strings.Join(children, ","))
}

// ──────────────────────────── 解析族 ────────────────────────────

// parseSelectionLines 选择行提取（对齐 _parse_selection_lines）。
func parseSelectionLines(text string) []string {
	lines := []string{}
	for _, raw := range strings.Split(text, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if match := selectionLineRE.FindStringSubmatch(raw); match != nil {
			lines = append(lines, strings.TrimSpace(match[1]))
		}
	}
	return lines
}

// canParseJoinedCompactCodes 拼接判定（对齐 _can_parse_joined_compact_codes）。
func canParseJoinedCompactCodes(fragment *ExposedFragment, parsedCodes []string, text string) bool {
	return len(parsedCodes) == 0 && fragment.CompactCodesEnabled && fragment.CodeWidth > 0 &&
		!strings.Contains(text, "\n") && !strings.Contains(text, " ")
}

// parseNonCompactCodes 非紧凑解析（对齐 _parse_non_compact_codes）。
func parseNonCompactCodes(fragment *ExposedFragment, lines []string) []string {
	parsed := []string{}
	for _, line := range lines {
		normalized := strings.TrimSpace(strings.Trim(strings.Trim(strings.TrimSpace(line), "`"), "\"'"))
		if normalized == "" {
			continue
		}
		candidates := []string{normalized}
		if strings.HasPrefix(strings.ToLower(normalized), "candidate ") {
			candidates = append(candidates, strings.TrimSpace(normalized[len("candidate "):]))
		}
		if strings.HasPrefix(strings.ToLower(normalized), "name:") {
			rest := strings.SplitN(normalized, ":", 2)[1]
			candidates = append(candidates, strings.TrimSpace(strings.SplitN(rest, "|", 2)[0]))
		}
		if strings.Contains(normalized, ":") {
			candidates = append(candidates, strings.TrimSpace(strings.SplitN(normalized, ":", 2)[0]))
		}
		matched := ""
		for _, candidate := range candidates {
			matched = matchNonCompactCandidateCode(fragment, candidate)
			if matched != "" {
				break
			}
		}
		if matched != "" {
			parsed = append(parsed, matched)
			continue
		}
		if numericLineRE.MatchString(normalized) {
			parsed = append(parsed, normalized)
			continue
		}
		listedCodes := parseNonCompactCodeList(normalized, fragment)
		if len(listedCodes) > 0 {
			parsed = append(parsed, listedCodes...)
		}
	}
	return parsed
}

// matchNonCompactCandidateCode 候选码匹配（对齐 _match_non_compact_candidate_code：
// 直等/单大小写/标签/模糊词元四层）。
func matchNonCompactCandidateCode(fragment *ExposedFragment, candidate string) string {
	text := strings.TrimSpace(strings.Trim(strings.Trim(strings.TrimSpace(candidate), "`"), "\"'"))
	if text == "" {
		return ""
	}
	if _, ok := fragment.CodeToResolution[text]; ok {
		return text
	}
	folded := strings.ToLower(text)
	var codeMatches []string
	for code := range fragment.CodeToResolution {
		if strings.ToLower(code) == folded {
			codeMatches = append(codeMatches, code)
		}
	}
	sort.Strings(codeMatches)
	if len(codeMatches) == 1 {
		return codeMatches[0]
	}
	var labelMatches []string
	for _, resolution := range fragment.CodeToResolution {
		if strings.ToLower(strings.TrimSpace(resolution.Label)) == folded {
			labelMatches = append(labelMatches, resolution.Code)
		}
	}
	sort.Strings(labelMatches)
	if len(labelMatches) == 1 {
		return labelMatches[0]
	}
	var hits []string
	for _, resolution := range fragment.CodeToResolution {
		if tokensOverlap(resolution, folded) {
			hits = append(hits, resolution.Code)
		}
	}
	sort.Strings(hits)
	if len(hits) == 1 {
		return hits[0]
	}
	return ""
}

// tokensOverlap 词元交叠（对齐 _tokens_overlap）。
func tokensOverlap(resolution *SelectableResolution, folded string) bool {
	for _, s := range []string{resolution.DisplayName, resolution.Label} {
		for _, t := range tokenizeCamel(s) {
			if len(t) > 2 && strings.Contains(folded, t) {
				return true
			}
		}
	}
	return false
}

// tokenizeCamel 驼峰分词（对齐 _tokenize_camel：Python lookahead 正则
// [A-Z]?[a-z]+|[A-Z]+(?=[A-Z]|$)|\d+ 在 RE2 不支持——手工状态机等价：
// 小写段收集至遇大写即切；大写段收集至下一大写跟小写或串尾即切；数字段独立切分）。
func tokenizeCamel(s string) []string {
	var out []string
	runes := []rune(s)
	i := 0
	for i < len(runes) {
		start := i
		r := runes[i]
		switch {
		case unicode.IsLower(r):
			for i < len(runes) && unicode.IsLower(runes[i]) {
				i++
			}
			out = append(out, strings.ToLower(string(runes[start:i])))
		case unicode.IsUpper(r):
			// [A-Z]?[a-z]+：单大写后随小写直接并入（如 Server → server）
			if i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
				i++ // 首大写
				for i < len(runes) && unicode.IsLower(runes[i]) {
					i++
				}
				out = append(out, strings.ToLower(string(runes[start:i])))
				continue
			}
			// 连续大写段 [A-Z]+(?=[A-Z]|$)：末位大写后随小写时让给下段
			for i < len(runes) && unicode.IsUpper(runes[i]) {
				i++
			}
			end := i
			if end < len(runes) && unicode.IsLower(runes[end]) && end-1 > start {
				end--
			}
			if end > start {
				out = append(out, strings.ToLower(string(runes[start:end])))
			}
			i = end
			if i <= start {
				i = start + 1
			}
		case unicode.IsDigit(r):
			for i < len(runes) && unicode.IsDigit(runes[i]) {
				i++
			}
			out = append(out, strings.ToLower(string(runes[start:i])))
		default:
			i++
		}
	}
	return out
}

// parseNonCompactCodeList 码列表解析（对齐 _parse_non_compact_code_list）。
func parseNonCompactCodeList(line string, fragment *ExposedFragment) []string {
	text := strings.TrimSpace(line)
	if text == "" || strings.Contains(text, ":") {
		return nil
	}
	trimmed := strings.Trim(text, "[](){}")
	var tokens []string
	for _, token := range regexpSplit(trimmed, `[\s,;|]+`) {
		cleaned := strings.TrimSpace(strings.Trim(strings.Trim(strings.TrimSpace(token), "`"), "\"'"))
		if cleaned != "" {
			tokens = append(tokens, cleaned)
		}
	}
	var meaningful []string
	for _, token := range tokens {
		if !numericEntryRE.MatchString(token) {
			meaningful = append(meaningful, token)
		}
	}
	if len(meaningful) == 0 || len(meaningful) <= 1 {
		return nil
	}
	resolvedCodes := []string{}
	allResolved := true
	for _, token := range meaningful {
		code := matchNonCompactCandidateCode(fragment, token)
		if code == "" {
			allResolved = false
			break
		}
		resolvedCodes = append(resolvedCodes, code)
	}
	if allResolved {
		return resolvedCodes
	}
	return nil
}

// parseCompactCodes 紧凑解析（对齐 _parse_compact_codes：JSON 字段/前缀形态/
// id 句柄/码列表/前缀匹配五路）。
func parseCompactCodes(fragment *ExposedFragment, lines []string) []string {
	parsed := []string{}
	codes := make([]string, 0, len(fragment.CodeToResolution))
	for code := range fragment.CodeToResolution {
		codes = append(codes, code)
	}
	sort.Slice(codes, func(i, j int) bool { return len(codes[i]) > len(codes[j]) })
	for _, line := range lines {
		rawLine := strings.TrimSpace(line)
		jsonCodes := parseCompactJSONIDFields(rawLine, fragment.CodeToResolution)
		if len(jsonCodes) > 0 {
			parsed = append(parsed, jsonCodes...)
			continue
		}
		normalized := strings.TrimSpace(strings.Trim(strings.Trim(strings.TrimSpace(rawLine), "`"), "\"'"))
		if strings.HasPrefix(strings.ToLower(normalized), "candidate ") {
			normalized = strings.TrimSpace(normalized[len("candidate "):])
		}
		lower := strings.ToLower(normalized)
		if strings.HasPrefix(lower, "id:") || strings.HasPrefix(lower, "c:") || strings.HasPrefix(lower, "code:") {
			normalized = strings.TrimSpace(strings.SplitN(normalized, ":", 2)[1])
		}
		if _, ok := fragment.CodeToResolution[normalized]; ok {
			parsed = append(parsed, normalized)
			continue
		}
		if bracketed := parseCompactBracketPrefix(normalized, fragment.CodeToResolution); bracketed != "" {
			parsed = append(parsed, bracketed)
			continue
		}
		if handled := parseCompactIDHandles(normalized, fragment.CodeToResolution); len(handled) > 0 {
			parsed = append(parsed, handled...)
			continue
		}
		if listed := parseCompactCodeList(normalized, fragment.CodeToResolution); len(listed) > 0 {
			parsed = append(parsed, listed...)
			continue
		}
		if matched := matchCompactCodePrefix(normalized, codes); matched != "" {
			parsed = append(parsed, matched)
			continue
		}
	}
	return parsed
}

// parseCompactJSONIDFields JSON id 字段提取（对齐 _parse_compact_json_id_fields）。
func parseCompactJSONIDFields(line string, codeToResolution map[string]*SelectableResolution) []string {
	parsed := []string{}
	for _, match := range compactJSONIDFieldRE.FindAllStringSubmatch(line, -1) {
		code := strings.TrimSpace(strings.Trim(strings.Trim(strings.TrimSpace(match[1]), "`"), "\"'"))
		if _, ok := codeToResolution[code]; ok {
			parsed = append(parsed, code)
		}
	}
	return parsed
}

// parseCompactBracketPrefix 括号前缀（对齐 _parse_compact_bracket_prefix）。
func parseCompactBracketPrefix(line string, codeToResolution map[string]*SelectableResolution) string {
	match := compactBracketPrefixRE.FindStringSubmatch(line)
	if match == nil {
		return ""
	}
	code := strings.TrimSpace(strings.Trim(strings.Trim(strings.TrimSpace(match[1]), "`"), "\"'"))
	if _, ok := codeToResolution[code]; ok {
		return code
	}
	return ""
}

// parseCompactIDHandles id 句柄（对齐 _parse_compact_id_handles）。
func parseCompactIDHandles(line string, codeToResolution map[string]*SelectableResolution) []string {
	parsed := []string{}
	for _, match := range compactIDHandleRE.FindAllStringSubmatch(line, -1) {
		code := strings.TrimSpace(strings.Trim(strings.Trim(strings.TrimSpace(match[1]), "`"), "\"'"))
		if _, ok := codeToResolution[code]; ok {
			parsed = append(parsed, code)
		}
	}
	return parsed
}

// matchCompactCodePrefix 前缀匹配（对齐 _match_compact_code_prefix：后随分隔
// 白名单）。
func matchCompactCodePrefix(line string, codes []string) string {
	for _, code := range codes {
		if !strings.HasPrefix(line, code) {
			continue
		}
		if len(line) == len(code) {
			return code
		}
		if strings.ContainsRune(" \t|:-,;]})\"'", rune(line[len(code)])) {
			return code
		}
	}
	return ""
}

// parseCompactCodeList 紧凑码列表（对齐 _parse_compact_code_list）。
func parseCompactCodeList(line string, codeToResolution map[string]*SelectableResolution) []string {
	text := strings.TrimSpace(line)
	if text == "" || strings.Contains(text, "|") || strings.Contains(text, ":") {
		return nil
	}
	var tokens []string
	for _, token := range regexpSplit(strings.Trim(text, "[](){}"), `[\s,;]+`) {
		if token != "" {
			tokens = append(tokens, token)
		}
	}
	if len(tokens) == 0 {
		return nil
	}
	for _, token := range tokens {
		if _, ok := codeToResolution[token]; !ok {
			return nil
		}
	}
	return tokens
}

// matchNumericCode 数值匹配（对齐 _match_numeric_code：等值→序位回退）。
func matchNumericCode(fragment *ExposedFragment, code string) *SelectableResolution {
	text := strings.TrimSpace(code)
	if !numericLineRE.MatchString(text) {
		return nil
	}
	numericValue, _ := strconv.Atoi(text)
	for candidate, resolution := range fragment.CodeToResolution {
		if !numericLineRE.MatchString(strings.TrimSpace(candidate)) {
			continue
		}
		candidateValue, _ := strconv.Atoi(strings.TrimSpace(candidate))
		if candidateValue == numericValue {
			return resolution
		}
	}
	index := numericValue - 1
	// Python dict.values() 插入序 → ResolutionOrder
	if index >= 0 && index < len(fragment.ResolutionOrder) {
		return fragment.CodeToResolution[fragment.ResolutionOrder[index]]
	}
	return nil
}

// matchLabelCode 标签匹配（对齐 _match_label_code：唯一命中）。
func matchLabelCode(fragment *ExposedFragment, code string) *SelectableResolution {
	text := strings.TrimSpace(code)
	if text == "" {
		return nil
	}
	var matches []*SelectableResolution
	for _, resolution := range fragment.CodeToResolution {
		if strings.TrimSpace(resolution.Label) == text {
			matches = append(matches, resolution)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return nil
}

// ──────────────────────────── 助手 ────────────────────────────

// pyOrStr or 默认。
func pyOrStr(s, def string) string {
	if s != "" {
		return s
	}
	return def
}

// pyStrAny 把任意值转成 Python 风格的字符串。
func pyStrAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// maxInt 大值。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// boolToInt 布尔转 0/1。
func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// sha256HexFor 文本哈希。
func sha256HexFor(text string) string {
	digest := sha256.Sum256([]byte(text))
	return hex.EncodeToString(digest[:])
}

// regexpSplit RE 分割（Go strings.Split 无 RE 版）。
func regexpSplit(text, pattern string) []string {
	return regexp.MustCompile(pattern).Split(text, -1)
}

// pythonsemFormat 具名占位填充（字面花括号形态，pythonsem.PyLiteralFormat
// 转发）。
func pythonsemFormat(template string, args map[string]string) string {
	return pythonsem.PyLiteralFormat(template, args)
}
