package tree

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// schema.go 对齐 schema.py（501 行）：taxonomy 建树核心类型与配置。
// Python 侧 parse_json_from_response / FIXED_ROOT_CATEGORIES / SearchStep /
// MultiLevelSearchResult 的 re-export 在 Go 同包下无需转出，直接引用本包符号。

// ──────────────────────────── 枚举 ────────────────────────────

// SkillStatus 技能状态（对齐 SkillStatus(str, Enum)）。
type SkillStatus string

const (
	// SkillStatusActive 激活
	SkillStatusActive SkillStatus = "active"
	// SkillStatusDormant 休眠
	SkillStatusDormant SkillStatus = "dormant"
	// SkillStatusPinned 固定
	SkillStatusPinned SkillStatus = "pinned"
)

// DefaultSkillStatus 默认状态（对齐 SkillStatus.default）。
func DefaultSkillStatus() SkillStatus { return SkillStatusActive }

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SkillDescriptionMaxLength 技能描述最大长度（对齐 SKILL_DESCRIPTION_MAX_LENGTH）
	SkillDescriptionMaxLength = 150
	// BranchingFactor 默认分支因子（对齐 BRANCHING_FACTOR）
	BranchingFactor = 8
	// MaxDepth 默认最大深度（对齐 MAX_DEPTH）
	MaxDepth = 6

	// TreeBuildMaxWorkers 构建最大 worker（对齐 TREE_BUILD_MAX_WORKERS）
	TreeBuildMaxWorkers = 1
	// TreeBuildCaching 构建缓存开关（对齐 TREE_BUILD_CACHING）
	TreeBuildCaching = false
	// TreeBuildNumRetries 构建重试次数（对齐 TREE_BUILD_NUM_RETRIES）
	TreeBuildNumRetries = 2
	// TreeBuildTimeout 构建超时秒（对齐 TREE_BUILD_TIMEOUT）
	TreeBuildTimeout = 180.0
	// TreeBuildContextWindow 上下文窗口（对齐 TREE_BUILD_CONTEXT_WINDOW）
	TreeBuildContextWindow = 0
	// TreeBuildMaxOutputTokens 最大输出 token（对齐 TREE_BUILD_MAX_OUTPUT_TOKENS）
	TreeBuildMaxOutputTokens = 0
	// TreeBuildPostprocessEnabled 后处理开关（对齐 TREE_BUILD_POSTPROCESS_ENABLED）
	TreeBuildPostprocessEnabled = true
	// TreeBuildPostprocessMaxPasses 后处理最大轮数（对齐 TREE_BUILD_POSTPROCESS_MAX_PASSES）
	TreeBuildPostprocessMaxPasses = 1
	// TreeBuildPostprocessMinSkills 后处理最小技能数（对齐 TREE_BUILD_POSTPROCESS_MIN_SKILLS）
	TreeBuildPostprocessMinSkills = 6
	// TreeBuildEquivGroupingEnabled 等价分组开关（对齐 TREE_BUILD_EQUIV_GROUPING_ENABLED）
	TreeBuildEquivGroupingEnabled = false
	// TreeBuildEquivMaxGroupsPerParent 每父节点最大等价组数（对齐 TREE_BUILD_EQUIV_MAX_GROUPS_PER_PARENT）
	TreeBuildEquivMaxGroupsPerParent = 6
	// TreeBuildEquivAllowSingletonGroups 允许单元素组（对齐 TREE_BUILD_EQUIV_ALLOW_SINGLETON_GROUPS）
	TreeBuildEquivAllowSingletonGroups = true
	// TreeBuildEquivMinLexicalSimilarity 最小词法相似度（对齐 TREE_BUILD_EQUIV_MIN_LEXICAL_SIMILARITY）
	TreeBuildEquivMinLexicalSimilarity = 0.0
	// TreeBuildSkillProfilesEnabled 技能画像开关（对齐 TREE_BUILD_SKILL_PROFILES_ENABLED）
	TreeBuildSkillProfilesEnabled = false
	// TreeBuildSkillProfileSelectRulesEnabled 画像选择规则开关（对齐 TREE_BUILD_SKILL_PROFILE_SELECT_RULES_ENABLED）
	TreeBuildSkillProfileSelectRulesEnabled = true
	// TreeBuildSkillProfileBatchSize 画像批次大小（对齐 TREE_BUILD_SKILL_PROFILE_BATCH_SIZE）
	TreeBuildSkillProfileBatchSize = 48
	// TreeBuildSkillProfileDescriptionLimit 画像描述截断（对齐 TREE_BUILD_SKILL_PROFILE_DESCRIPTION_LIMIT）
	TreeBuildSkillProfileDescriptionLimit = 140
	// TreeBuildSkillProfileRuleLimit 画像规则截断（对齐 TREE_BUILD_SKILL_PROFILE_RULE_LIMIT）
	TreeBuildSkillProfileRuleLimit = 120

	// MaxSkillsPerNodeMultiplier 每节点技能上限乘子（对齐 MAX_SKILLS_PER_NODE_MULTIPLIER）
	MaxSkillsPerNodeMultiplier = 1.5
	// ExpandThresholdMultiplier 展开阈值乘子（对齐 EXPAND_THRESHOLD_MULTIPLIER）
	ExpandThresholdMultiplier = 0.7
	// EarlyStopMultiplier 提前停止乘子（对齐 EARLY_STOP_MULTIPLIER）
	EarlyStopMultiplier = 1.7
	// LazySplitMultiplier 惰性拆分乘子（对齐 LAZY_SPLIT_MULTIPLIER）
	LazySplitMultiplier = 1.3
	// ClassificationBatchMultiplier 分类批次乘子（对齐 CLASSIFICATION_BATCH_MULTIPLIER）
	ClassificationBatchMultiplier = 6
	// StructureSampleMultiplier 结构采样乘子（对齐 STRUCTURE_SAMPLE_MULTIPLIER）
	StructureSampleMultiplier = 12
	// FallbackCategoryIDHashLength 回退类目 ID 哈希长度（对齐 FALLBACK_CATEGORY_ID_HASH_LENGTH）
	FallbackCategoryIDHashLength = 12
)

// ──────────────────────────── 全局变量 ────────────────────────────

// slugNonWordRE 非 [0-9A-Za-z_-] 字符（对齐 re r"[^0-9A-Za-z_-]+"；RE2 与语义兼容）
var slugNonWordRE = regexp.MustCompile(`[^0-9A-Za-z_-]+`)

// slugDashRunRE 连续两个以上连字符（对齐 re r"-{2,}"）
var slugDashRunRE = regexp.MustCompile(`-{2,}`)

// ──────────────────────────── 导出函数 ────────────────────────────

// NormalizeRootCategories 归一化根类目配置（对齐 normalize_root_categories：
// 字符串/dict 两形态 + children 递归 + 重复 id 拒绝；nil/空列表返回 nil，
// 非 list 报错）。
func NormalizeRootCategories(rawCategories any) (map[string]map[string]any, error) {
	if rawCategories == nil {
		return nil, nil
	}
	items, ok := rawCategories.([]any)
	if !ok {
		return nil, fmt.Errorf("TREE_BUILDER_ROOT_CATEGORIES must be a list.")
	}
	if len(items) == 0 {
		return nil, nil
	}
	return normalizeEntries(items, "TREE_BUILDER_ROOT_CATEGORIES")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// slugTerm 类目标识 slug 化（对齐 _slug_term：非词字符替换为连字符/连续连字符
// 归一/去首尾连字符；fallback 时追加稳定短哈希；首字符非字母加 n- 前缀）。
func slugTerm(value string, fallback string) string {
	if fallback == "" {
		fallback = "category"
	}
	source := value
	normalized := slugNonWordRE.ReplaceAllString(source, "-")
	normalized = strings.ReplaceAll(normalized, "_", "-")
	normalized = strings.ToLower(normalized)
	normalized = slugDashRunRE.ReplaceAllString(normalized, "-")
	normalized = strings.Trim(normalized, "-")
	if normalized == "" {
		normalized = fallback
	}
	if normalized == fallback && trimSpacePy(source) != "" {
		// 非 ASCII 名称可能产不出可读 slug；追加稳定短哈希。
		digest := sha256.Sum256([]byte(source))
		normalized = fmt.Sprintf("%s-%s", fallback, hex.EncodeToString(digest[:])[:FallbackCategoryIDHashLength])
	}
	if len(normalized) > 0 && !isAlphaByte(normalized[0]) {
		return fmt.Sprintf("n-%s", normalized)
	}
	return normalized
}

// isAlphaByte 判断字节是否 ASCII 字母（Python str.isalpha 的 ASCII 子集；
// slug 已被 [0-9A-Za-z_-] 过滤，非 ASCII 不可能存活）。
func isAlphaByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// normalizeEntries 递归归一化类目条目（对齐 normalize_entries）。
func normalizeEntries(entries []any, labelPath string) (map[string]map[string]any, error) {
	type item struct {
		id      string
		payload map[string]any
	}
	var items []item
	for _, rawEntry := range entries {
		switch entry := rawEntry.(type) {
		case string:
			label := trimSpacePy(entry)
			if label == "" {
				continue
			}
			categoryID := slugTerm(label, "")
			items = append(items, item{categoryID, map[string]any{
				"name":        label,
				"description": fmt.Sprintf("Skills related to %s.", strings.ToLower(label)),
			}})
		case map[string]any:
			label := trimSpacePy(pyStrOr(entry["name"], pyStrOr(entry["id"], "")))
			if label == "" {
				return nil, fmt.Errorf("Each %s item must include 'name' or 'id'.", labelPath)
			}
			categoryID := slugTerm(pyStrOr(entry["id"], label), "")
			payload := map[string]any{
				"name":        label,
				"description": trimSpacePy(pyStrOr(entry["description"], fmt.Sprintf("Skills related to %s.", strings.ToLower(label)))),
			}
			selectWhen := trimSpacePy(pyStrOr(entry["select_when"], ""))
			dontSelectWhen := trimSpacePy(pyStrOr(entry["dont_select_when"], ""))
			if selectWhen != "" {
				payload["select_when"] = selectWhen
			}
			if dontSelectWhen != "" {
				payload["dont_select_when"] = dontSelectWhen
			}
			rawChildren := entry["children"]
			switch rawChildren.(type) {
			case nil, []any:
				if items0, ok := rawChildren.([]any); ok && len(items0) == 0 {
					rawChildren = nil
				}
			}
			if rawChildren != nil {
				var childEntries []any
				switch children := rawChildren.(type) {
				case map[string]any:
					for childID, childPayload := range children {
						childMap, ok := childPayload.(map[string]any)
						if !ok {
							return nil, fmt.Errorf("%s item '%s' children dict values must be objects.", labelPath, categoryID)
						}
						merged := map[string]any{"id": childID}
						for k, v := range childMap {
							merged[k] = v
						}
						childEntries = append(childEntries, merged)
					}
				case []any:
					childEntries = children
				default:
					return nil, fmt.Errorf("%s item '%s' children must be a list or dict.", labelPath, categoryID)
				}
				children, err := normalizeEntries(childEntries, fmt.Sprintf("%s.%s.children", labelPath, categoryID))
				if err != nil {
					return nil, err
				}
				if len(children) > 0 {
					payload["children"] = children
				}
			}
			items = append(items, item{categoryID, payload})
		default:
			return nil, fmt.Errorf("%s items must be strings or dicts.", labelPath)
		}
	}

	normalized := map[string]map[string]any{}
	for _, it := range items {
		if _, exists := normalized[it.id]; exists {
			return nil, fmt.Errorf("Duplicate %s id: %s", labelPath, it.id)
		}
		normalized[it.id] = it.payload
	}
	return normalized, nil
}

// pyStrOr str(value or default) 语义：nil/空串取 default。
func pyStrOr(value any, def string) string {
	if value == nil {
		return def
	}
	if s, ok := value.(string); ok {
		if s == "" {
			return def
		}
		return s
	}
	return fmt.Sprintf("%v", value)
}

// schema_types.go 对齐 schema.py 后半段（TreeBuildConfig/TreeManagerConfig/
// DynamicTreeConfig/Skill/TreeNode）。Python dataclass frozen 默认值 → Go
// 构造函数（NewXxx）承载默认值语义；路径常量 PROJECT_ROOT/SKILLS_DIR/
// DEFAULT_TREE_OUTPUT_PATH 为 Python 侧默认路径，Go 侧以相对路径字符串保留。

// ──────────────────────────── 常量 ────────────────────────────

// ProjectRoot Python 侧模块根相对定位（对齐 PROJECT_ROOT，Go 侧以相对形式保留）
const ProjectRoot = "openjiuwen/symphony/retrieval/build"

// SkillsDir 默认技能目录（对齐 SKILLS_DIR = PROJECT_ROOT/data/skills）
const SkillsDir = ProjectRoot + "/data/skills"

// DefaultTreeOutputPath 默认树输出路径（对齐 DEFAULT_TREE_OUTPUT_PATH）
const DefaultTreeOutputPath = ProjectRoot + "/data/capability_trees/tree.yaml"

// ──────────────────────────── 结构体 ────────────────────────────

// TreeBuildConfig 构建配置（对齐 TreeBuildConfig frozen dataclass，默认值经
// NewTreeBuildConfig 承载）。
type TreeBuildConfig struct {
	// MaxWorkers 最大 worker
	MaxWorkers int
	// Caching 缓存开关
	Caching bool
	// NumRetries 重试次数
	NumRetries int
	// Timeout 超时秒
	Timeout float64
	// ContextWindow 上下文窗口
	ContextWindow int
	// MaxOutputTokens 最大输出 token
	MaxOutputTokens int
	// PostprocessEnabled 后处理开关
	PostprocessEnabled bool
	// PostprocessMaxPasses 后处理最大轮数
	PostprocessMaxPasses int
	// PostprocessMinSkills 后处理最小技能数
	PostprocessMinSkills int
	// EquivGroupingEnabled 等价分组开关
	EquivGroupingEnabled bool
	// EquivMaxGroupsPerParent 每父节点最大等价组数
	EquivMaxGroupsPerParent int
	// EquivAllowSingletonGroups 允许单元素组
	EquivAllowSingletonGroups bool
	// EquivMinLexicalSimilarity 最小词法相似度
	EquivMinLexicalSimilarity float64
	// DeterministicPrompts 确定性提示词
	DeterministicPrompts bool
	// DiscoverySeed 发现种子
	DiscoverySeed int
	// PromptFingerprintVersion 提示词指纹版本
	PromptFingerprintVersion string
	// CacheObservability 缓存观测
	CacheObservability bool
	// SkillProfilesEnabled 技能画像开关
	SkillProfilesEnabled bool
	// SkillProfileSelectRulesEnabled 画像选择规则开关
	SkillProfileSelectRulesEnabled bool
	// SkillProfileBatchSize 画像批次大小
	SkillProfileBatchSize int
	// SkillProfileDescriptionLimit 画像描述截断
	SkillProfileDescriptionLimit int
	// SkillProfileRuleLimit 画像规则截断
	SkillProfileRuleLimit int
	// ClassifyBatchCap 分类批次上限
	ClassifyBatchCap int
}

// NewTreeBuildConfig 构造（对齐 dataclass 默认值）。
func NewTreeBuildConfig() *TreeBuildConfig {
	return &TreeBuildConfig{
		MaxWorkers:                     TreeBuildMaxWorkers,
		Caching:                        TreeBuildCaching,
		NumRetries:                     TreeBuildNumRetries,
		Timeout:                        TreeBuildTimeout,
		ContextWindow:                  TreeBuildContextWindow,
		MaxOutputTokens:                TreeBuildMaxOutputTokens,
		PostprocessEnabled:             TreeBuildPostprocessEnabled,
		PostprocessMaxPasses:           TreeBuildPostprocessMaxPasses,
		PostprocessMinSkills:           TreeBuildPostprocessMinSkills,
		EquivGroupingEnabled:           TreeBuildEquivGroupingEnabled,
		EquivMaxGroupsPerParent:        TreeBuildEquivMaxGroupsPerParent,
		EquivAllowSingletonGroups:      TreeBuildEquivAllowSingletonGroups,
		EquivMinLexicalSimilarity:      TreeBuildEquivMinLexicalSimilarity,
		DeterministicPrompts:           true,
		DiscoverySeed:                  42,
		PromptFingerprintVersion:       "v1",
		CacheObservability:             true,
		SkillProfilesEnabled:           TreeBuildSkillProfilesEnabled,
		SkillProfileSelectRulesEnabled: TreeBuildSkillProfileSelectRulesEnabled,
		SkillProfileBatchSize:          TreeBuildSkillProfileBatchSize,
		SkillProfileDescriptionLimit:   TreeBuildSkillProfileDescriptionLimit,
		SkillProfileRuleLimit:          TreeBuildSkillProfileRuleLimit,
		ClassifyBatchCap:               20,
	}
}

// TreeManagerConfig 管理器配置（对齐 TreeManagerConfig frozen dataclass）。
type TreeManagerConfig struct {
	// BranchingFactor 分支因子
	BranchingFactor int
	// MaxDepth 最大深度
	MaxDepth int
	// RootCategories 根类目配置（可为 nil）
	RootCategories map[string]map[string]any
	// Build 构建配置
	Build *TreeBuildConfig
}

// NewTreeManagerConfig 构造（对齐 dataclass 默认值与 default_factory）。
func NewTreeManagerConfig() *TreeManagerConfig {
	return &TreeManagerConfig{
		BranchingFactor: BranchingFactor,
		MaxDepth:        MaxDepth,
		Build:           NewTreeBuildConfig(),
	}
}

// DynamicTreeConfig 动态树配置（对齐 DynamicTreeConfig dataclass；派生值经
// 方法承载 Python @property）。
type DynamicTreeConfig struct {
	// BranchingFactor 分支因子
	BranchingFactor int
	// MaxDepth 最大深度
	MaxDepth int
	// RootCategories 根类目配置（可为 nil）
	RootCategories map[string]map[string]any
	// RebalanceInterval 重平衡间隔
	RebalanceInterval int
}

// NewDynamicTreeConfig 构造（对齐 dataclass 默认值）。
func NewDynamicTreeConfig() *DynamicTreeConfig {
	return &DynamicTreeConfig{
		BranchingFactor:   BranchingFactor,
		MaxDepth:          MaxDepth,
		RebalanceInterval: 50,
	}
}

// MaxSkillsPerNode 每节点技能上限（对齐 _derived_value("max_skills_per_node")）。
func (c *DynamicTreeConfig) MaxSkillsPerNode() int { return c.scaled(MaxSkillsPerNodeMultiplier, nil) }

// ExpandThreshold 展开阈值（对齐 _derived_value("expand_threshold")）。
func (c *DynamicTreeConfig) ExpandThreshold() int { return c.scaled(ExpandThresholdMultiplier, nil) }

// EarlyStopSkillCount 提前停止技能数（对齐 _derived_value("early_stop_skill_count")）。
func (c *DynamicTreeConfig) EarlyStopSkillCount() int { return c.scaled(EarlyStopMultiplier, nil) }

// LazySplitThreshold 惰性拆分阈值（对齐 _derived_value("lazy_split_threshold")，
// seed=max_skills_per_node）。
func (c *DynamicTreeConfig) LazySplitThreshold() int {
	seed := c.MaxSkillsPerNode()
	return c.scaled(LazySplitMultiplier, &seed)
}

// ClassificationBatchSize 分类批次大小（对齐 _derived_value("classification_batch_size")）。
func (c *DynamicTreeConfig) ClassificationBatchSize() int {
	return c.scaled(ClassificationBatchMultiplier, nil)
}

// StructureSampleSize 结构采样大小（对齐 _derived_value("structure_sample_size")）。
func (c *DynamicTreeConfig) StructureSampleSize() int {
	return c.scaled(StructureSampleMultiplier, nil)
}

// scaled 对齐 _scaled：int(anchor * multiplier)（Python int=截断取整）。
func (c *DynamicTreeConfig) scaled(multiplier float64, seed *int) int {
	anchor := c.BranchingFactor
	if seed != nil {
		anchor = *seed
	}
	return int(float64(anchor) * multiplier)
}

// Skill 技能条目（对齐 Skill 类；Python **identifier 必填 id → 构造函数首参）。
type Skill struct {
	// ID 唯一标识
	ID string
	// Name 名称
	Name string
	// Description 描述
	Description string
	// Path 挂载路径
	Path string
	// SkillPath 技能文件路径
	SkillPath string
	// Content 正文
	Content string
	// SelectionReason 选中原因
	SelectionReason string
	// SelectWhen 何时选
	SelectWhen string
	// DontSelectWhen 何时勿选
	DontSelectWhen string
	// SourceDescription 来源描述
	SourceDescription string
	// GithubURL GitHub 地址
	GithubURL string
	// Stars 星数
	Stars int
	// IsOfficial 是否官方
	IsOfficial bool
	// Author 作者
	Author string
	// Status 状态
	Status SkillStatus
	// InstallsCount 安装数
	InstallsCount int
	// PinnedAt 固定时间
	PinnedAt *string
	// LastUsed 最近使用时间
	LastUsed *string
}

// NewSkill 构造（对齐 __init__：status 默认 ACTIVE）。
func NewSkill(id, name string) *Skill {
	return &Skill{ID: id, Name: name, Status: DefaultSkillStatus()}
}

// ToDict 序列化（对齐 to_dict：键序固定，include_content 决定是否带 content）。
func (s *Skill) ToDict(includeContent bool) map[string]any {
	payload := map[string]any{
		"id":                 s.ID,
		"name":               s.Name,
		"description":        s.Description,
		"skill_path":         s.SkillPath,
		"select_when":        s.SelectWhen,
		"dont_select_when":   s.DontSelectWhen,
		"source_description": s.SourceDescription,
		"github_url":         s.GithubURL,
		"stars":              s.Stars,
		"is_official":        s.IsOfficial,
		"author":             s.Author,
	}
	if includeContent {
		payload["content"] = s.Content
	}
	return payload
}

// SkillFromDict 从 dict 还原 Skill（对齐 from_recursive_tree/from_capability_tree
// 内联的 Skill(...) 构造段；缺失键取 Python get 默认值）。
func SkillFromDict(payload map[string]any) *Skill {
	s := &Skill{
		ID:                dictStr(payload, "id", ""),
		Name:              dictStr(payload, "name", ""),
		Description:       dictStr(payload, "description", ""),
		SkillPath:         dictStr(payload, "skill_path", ""),
		Content:           dictStr(payload, "content", ""),
		SelectWhen:        dictStr(payload, "select_when", ""),
		DontSelectWhen:    dictStr(payload, "dont_select_when", ""),
		SourceDescription: dictStr(payload, "source_description", ""),
		GithubURL:         dictStr(payload, "github_url", ""),
		Stars:             dictInt(payload, "stars", 0),
		IsOfficial:        dictBool(payload, "is_official", false),
		Author:            dictStr(payload, "author", ""),
		Status:            DefaultSkillStatus(),
	}
	return s
}

// TreeNode 树节点（对齐 TreeNode 类；children/skills 列表经构造拷贝）。
type TreeNode struct {
	// ID 唯一标识
	ID string
	// Name 名称
	Name string
	// Description 描述
	Description string
	// SelectWhen 何时选
	SelectWhen string
	// DontSelectWhen 何时勿选
	DontSelectWhen string
	// Children 子节点
	Children []*TreeNode
	// Skills 叶子挂载技能
	Skills []*Skill
	// Depth 深度
	Depth int
	// ParentID 父标识
	ParentID *string
	// PendingSplit 待拆分标记
	PendingSplit bool
	// ConfiguredChildren 配置驱动子节点（对齐 Python 动态属性
	// _configured_children；Go 以结构体字段承载，偏差 D-L1 伴生）
	ConfiguredChildren map[string]map[string]any
}

// NewTreeNode 构造（对齐 __init__：children/skills 为 None 时取空列表）。
func NewTreeNode(id, name string) *TreeNode {
	return &TreeNode{ID: id, Name: name}
}

// IsLeaf 是否叶子（对齐 is_leaf）。
func (n *TreeNode) IsLeaf() bool { return len(n.Children) == 0 }

// IsIntermediate 是否中间节点（对齐 is_intermediate）。
func (n *TreeNode) IsIntermediate() bool { return !n.IsLeaf() }

// IDCopy 返回 ID 的副本指针（ParentID 赋值用）。
func (n *TreeNode) IDCopy() string { return n.ID }

// CountAllSkills 统计全部叶子技能数（对齐 count_all_skills：栈遍历，
// 有 children 的节点不计自身 skills）。
func (n *TreeNode) CountAllSkills() int {
	total := 0
	stack := []*TreeNode{n}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if len(current.Children) > 0 {
			stack = append(stack, current.Children...)
		} else {
			total += len(current.Skills)
		}
	}
	return total
}

// CollectAllSkills 收集全部叶子技能（对齐 collect_all_skills：仅叶子节点的
// skills 参与收集；Python pop() 尾弹=DFS 序，此处保持同序）。
func (n *TreeNode) CollectAllSkills() []*Skill {
	var gathered []*Skill
	agenda := []*TreeNode{n}
	for len(agenda) > 0 {
		current := agenda[len(agenda)-1]
		agenda = agenda[:len(agenda)-1]
		if len(current.Children) > 0 {
			agenda = append(agenda, current.Children...)
			continue
		}
		if len(current.Skills) > 0 {
			gathered = append(gathered, current.Skills...)
		}
	}
	return gathered
}

// GetLeafNodes 取全部叶子节点（对齐 get_leaf_nodes）。
func (n *TreeNode) GetLeafNodes() []*TreeNode {
	var result []*TreeNode
	frontier := []*TreeNode{n}
	for len(frontier) > 0 {
		current := frontier[len(frontier)-1]
		frontier = frontier[:len(frontier)-1]
		if len(current.Children) > 0 {
			frontier = append(frontier, current.Children...)
		} else {
			result = append(result, current)
		}
	}
	return result
}

// GetPendingSplitNodes 取带拆分标记的节点（对齐 get_pending_split_nodes：
// pop 尾弹序收集）。
func (n *TreeNode) GetPendingSplitNodes() []*TreeNode {
	var flagged []*TreeNode
	queue := []*TreeNode{n}
	for len(queue) > 0 {
		current := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if current.PendingSplit {
			flagged = append(flagged, current)
		}
		queue = append(queue, current.Children...)
	}
	return flagged
}

// ClearPendingSplits 清除自身及全部后代的拆分标记（对齐 clear_pending_splits）。
func (n *TreeNode) ClearPendingSplits() {
	n.PendingSplit = false
	for _, desc := range n.walkDescendants() {
		desc.PendingSplit = false
	}
}

// GetPath 取路径（对齐 get_path：恒返回 id）。
func (n *TreeNode) GetPath() string { return n.ID }

// ToDict 序列化（对齐 to_dict：select_when/dont_select_when 空串省略；
// children/skills 非空才落键）。
func (n *TreeNode) ToDict() map[string]any {
	payload := map[string]any{
		"id":          n.ID,
		"name":        n.Name,
		"description": n.Description,
	}
	if n.SelectWhen != "" {
		payload["select_when"] = n.SelectWhen
	}
	if n.DontSelectWhen != "" {
		payload["dont_select_when"] = n.DontSelectWhen
	}
	if len(n.Children) > 0 {
		serialized := make([]any, 0, len(n.Children))
		for _, child := range n.Children {
			serialized = append(serialized, child.ToDict())
		}
		payload["children"] = serialized
	}
	if len(n.Skills) > 0 {
		items := make([]any, 0, len(n.Skills))
		for _, item := range n.Skills {
			items = append(items, item.ToDict(true))
		}
		payload["skills"] = items
	}
	return payload
}

// FromRecursiveTree 从递归 dict 还原子树（对齐 from_recursive_tree：children
// 先挂、skills 后挂，缺 id 用 "unknown"）。
func FromRecursiveTree(treeDict map[string]any, depth int, parentID *string) *TreeNode {
	node := &TreeNode{
		ID:             dictStr(treeDict, "id", "unknown"),
		Name:           dictStr(treeDict, "name", ""),
		Description:    dictStr(treeDict, "description", ""),
		SelectWhen:     dictStr(treeDict, "select_when", ""),
		DontSelectWhen: dictStr(treeDict, "dont_select_when", ""),
		Depth:          depth,
		ParentID:       parentID,
	}
	if children, ok := treeDict["children"].([]any); ok {
		for _, childPayload := range children {
			if childDict, ok := childPayload.(map[string]any); ok {
				node.Children = append(node.Children, FromRecursiveTree(childDict, depth+1, &node.ID))
			}
		}
	}
	if skills, ok := treeDict["skills"].([]any); ok {
		for _, skillPayload := range skills {
			if skillDict, ok := skillPayload.(map[string]any); ok {
				skill := SkillFromDict(skillDict)
				skill.Path = node.ID
				node.Skills = append(node.Skills, skill)
			}
		}
	}
	return node
}

// FromCapabilityTree 从能力树 dict 还原（对齐 from_capability_tree：
// root→domains→types→skills 三层固定结构）。
func FromCapabilityTree(treeDict map[string]any) *TreeNode {
	root := NewTreeNode("root", "Root")
	root.Description = "Skill Tree Root"
	domains, _ := treeDict["domains"].(map[string]any)
	for domainID, rawDomain := range domains {
		domainPayload, _ := rawDomain.(map[string]any)
		if domainPayload == nil {
			domainPayload = map[string]any{}
		}
		domainNode := &TreeNode{
			ID:             domainID,
			Name:           dictStr(domainPayload, "name", domainID),
			Description:    dictStr(domainPayload, "description", ""),
			SelectWhen:     dictStr(domainPayload, "select_when", ""),
			DontSelectWhen: dictStr(domainPayload, "dont_select_when", ""),
			Depth:          1,
			ParentID:       &root.ID,
		}
		types, _ := domainPayload["types"].(map[string]any)
		for typeID, rawType := range types {
			typePayload, _ := rawType.(map[string]any)
			if typePayload == nil {
				typePayload = map[string]any{}
			}
			typeNode := &TreeNode{
				ID:             typeID,
				Name:           dictStr(typePayload, "name", typeID),
				Description:    dictStr(typePayload, "description", ""),
				SelectWhen:     dictStr(typePayload, "select_when", ""),
				DontSelectWhen: dictStr(typePayload, "dont_select_when", ""),
				Depth:          2,
				ParentID:       &domainID,
			}
			if skills, ok := typePayload["skills"].([]any); ok {
				for _, skillPayload := range skills {
					if skillDict, ok := skillPayload.(map[string]any); ok {
						skill := SkillFromDict(skillDict)
						skill.Path = fmt.Sprintf("%s/%s", domainID, typeID)
						typeNode.Skills = append(typeNode.Skills, skill)
					}
				}
			}
			domainNode.Children = append(domainNode.Children, typeNode)
		}
		root.Children = append(root.Children, domainNode)
	}
	return root
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// walkDescendants 后代遍历（对齐 _walk_descendants：栈尾弹 DFS 序）。
func (n *TreeNode) walkDescendants() []*TreeNode {
	var out []*TreeNode
	stack := append([]*TreeNode(nil), n.Children...)
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		out = append(out, current)
		stack = append(stack, current.Children...)
	}
	return out
}

// dictStr 取字符串键（缺失/类型不符取默认，对齐 dict.get）。
func dictStr(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return def
}

// dictInt 取整数键（Python get 默认语义；bool 不计为 int）。
func dictInt(m map[string]any, key string, def int) int {
	if v, ok := m[key]; ok {
		if n, ok := v.(int); ok {
			return n
		}
		if f, ok := v.(float64); ok {
			return int(f)
		}
	}
	return def
}

// dictBool 取布尔键（Python get 默认语义）。
func dictBool(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}
