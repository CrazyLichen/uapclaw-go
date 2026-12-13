package runtime

// subtree.go 对齐 subtree.py：DefaultCurrentSubtreeProvider 与渐进检索树
// 构建纯函数族。
//
// 批三回填（拍板 B 兑现）：GetCurrentSubtree 接 render.BuildExposedFragment
// 真实现（原降级占位按规则 8 删除）；build_progressive_root/choices_cache_key/
// freeze_progressive_root 纯函数族全量对齐。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"sync"

	commonmodels "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/search/runtime/render"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DefaultCurrentSubtreeProvider 默认子树提供器（对齐 DefaultCurrentSubtreeProvider
// frozen dataclass）。
type DefaultCurrentSubtreeProvider struct {
	// Config 渐进检索配置
	Config *ProgressiveRetrieverConfig
	// SubtreeItemCount 子树技能计数函数
	SubtreeItemCount func(node *commonmodels.RetrieverNode) int
	// Cache 缓存（键：节点指针指纹|branch_path）
	Cache map[string]*CurrentSubtree
	// CacheLock 缓存锁（nil=无锁）
	CacheLock *sync.Mutex
}

// nodeCacheKey 缓存键（对齐 (id(cursor.node), tuple(branch_path))）。
func nodeCacheKey(node *commonmodels.RetrieverNode, branchPath []string) string {
	return strings.Join(branchPath, "\x00") + "\x00" + node.NodeID
}

// GetCurrentSubtree 取当前子树（对齐 get_current_subtree：缓存命中直返；
// 未命中经 render.BuildExposedFragment 构建）。
func (p *DefaultCurrentSubtreeProvider) GetCurrentSubtree(cursor *SearchCursor) *CurrentSubtree {
	cacheKey := nodeCacheKey(cursor.Node, cursor.BranchPath)
	if p.Cache != nil {
		if p.CacheLock == nil {
			if cached, ok := p.Cache[cacheKey]; ok {
				return &CurrentSubtree{
					Cursor:            cursor,
					Fragment:          cached.Fragment,
					SelectableTargets: cached.SelectableTargets,
				}
			}
		} else {
			p.CacheLock.Lock()
			cached, ok := p.Cache[cacheKey]
			p.CacheLock.Unlock()
			if ok {
				return &CurrentSubtree{
					Cursor:            cursor,
					Fragment:          cached.Fragment,
					SelectableTargets: cached.SelectableTargets,
				}
			}
		}
	}
	fragment := render.BuildExposedFragment(
		cursor.Node,
		cursor.BranchPath,
		render.DisclosureConfig{
			MaxExposureDepthPerCall:     maxInt(0, p.Config.MaxExposureDepthPerCall),
			ExposureThreshold:           maxInt(0, p.Config.ExposureThreshold),
			CompactBoundaryCodesEnabled: p.Config.CompactBoundaryCodesEnabled,
			CompactBoundaryCodebook:     p.Config.CompactBoundaryCodebook,
			FlattenFullTreeInPrompt:     p.Config.FlattenFullTreeInPrompt,
		},
		p.SubtreeItemCount,
	)
	var selectableTargets []*SelectableTarget
	for _, resolution := range fragment.CodeToResolution {
		selectableTargets = append(selectableTargets, &SelectableTarget{Resolution: resolution})
	}
	subtree := &CurrentSubtree{
		Cursor:            cursor,
		Fragment:          fragment,
		SelectableTargets: selectableTargets,
	}
	if p.Cache != nil {
		if p.CacheLock == nil {
			p.Cache[cacheKey] = subtree
		} else {
			p.CacheLock.Lock()
			if _, exists := p.Cache[cacheKey]; !exists {
				p.Cache[cacheKey] = subtree
			}
			subtree = p.Cache[cacheKey]
			p.CacheLock.Unlock()
		}
	}
	return subtree
}

// ChoicesCacheKey 选择集缓存键（对齐 choices_cache_key：三字段列表
// ensure_ascii=false + sort_keys 序列化后 sha256）。
func ChoicesCacheKey(choices []ProgressiveChoice) string {
	payload := make([]map[string]string, 0, len(choices))
	for _, choice := range choices {
		payload = append(payload, map[string]string{
			"choice_id":   choice.ChoiceID,
			"payload":     choice.Payload,
			"description": choice.Description,
		})
	}
	// sort_keys=True：逐 dict 键排序后手拼（与 Python json.dumps(sort_keys=True)
	// 紧凑分隔形态一致：", " 与 ": "）
	var sb strings.Builder
	sb.WriteString("[")
	for i, item := range payload {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(`{"choice_id": ` + pyJSONString(item["choice_id"]) +
			`, "description": ` + pyJSONString(item["description"]) +
			`, "payload": ` + pyJSONString(item["payload"]) + `}`)
	}
	sb.WriteString("]")
	digest := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(digest[:])
}

// ProgressiveChoice 渐进根构建的选择项（toolkit 侧 choice_id/payload/
// description 三元组；对齐 getattr(choice, ...) 鸭子访问的显式化）。
type ProgressiveChoice struct {
	// ChoiceID 选择标识
	ChoiceID string
	// Payload 点分路径
	Payload string
	// Description 描述
	Description string
}

// nodeBuilder 建树期可变节点（对齐 _NodeBuilder）。
type nodeBuilder struct {
	nodeID   string
	label    string
	children map[string]*nodeBuilder
	items    []commonmodels.RetrieverItem
}

// BuildProgressiveRoot 渐进检索树构建（对齐 build_progressive_root：点分
// payload 建层级，≤1 段挂根；缓存键命中直返）。
func BuildProgressiveRoot(choices []ProgressiveChoice, cache map[string]*commonmodels.RetrieverNode) *commonmodels.RetrieverNode {
	cacheKey := ChoicesCacheKey(choices)
	if cached, ok := cache[cacheKey]; ok {
		return cached
	}
	root := &nodeBuilder{nodeID: "ROOT", label: "ROOT", children: map[string]*nodeBuilder{}}
	hierarchical := false
	for _, choice := range choices {
		choiceID := strings.TrimSpace(choice.ChoiceID)
		payload := strings.TrimSpace(choice.Payload)
		description := strings.TrimSpace(choice.Description)
		if choiceID == "" || payload == "" {
			continue
		}
		var parts []string
		for _, part := range strings.Split(payload, ".") {
			if strings.TrimSpace(part) != "" {
				parts = append(parts, strings.TrimSpace(part))
			}
		}
		item := commonmodels.RetrieverItem{
			ItemID:      choiceID,
			Payload:     payload,
			Label:       BuildProgressiveItemLabel(choiceID, payload),
			Description: description,
		}
		if len(parts) <= 1 {
			root.items = append(root.items, item)
			continue
		}
		hierarchical = true
		current := root
		for depth := 1; depth <= len(parts)-1; depth++ {
			branchID := strings.Join(parts[:depth], ".")
			child, exists := current.children[branchID]
			if !exists {
				child = &nodeBuilder{nodeID: branchID, label: parts[depth-1], children: map[string]*nodeBuilder{}}
				current.children[branchID] = child
			}
			current = child
		}
		current.items = append(current.items, item)
	}
	if !hierarchical && len(root.items) == 0 {
		return nil
	}
	frozen := FreezeProgressiveRoot(root)
	cache[cacheKey] = frozen
	return frozen
}

// FreezeProgressiveRoot 冻结建树器（对齐 freeze_progressive_root：子按
// branch_id 字典序、items 按 (label.lower, item_id.lower) 排序）。
func FreezeProgressiveRoot(builder *nodeBuilder) *commonmodels.RetrieverNode {
	childIDs := make([]string, 0, len(builder.children))
	for id := range builder.children {
		childIDs = append(childIDs, id)
	}
	sort.Strings(childIDs)
	children := make([]commonmodels.RetrieverNode, 0, len(childIDs))
	for _, id := range childIDs {
		children = append(children, *FreezeProgressiveRoot(builder.children[id]))
	}
	items := append([]commonmodels.RetrieverItem(nil), builder.items...)
	sort.SliceStable(items, func(i, j int) bool {
		li := strings.ToLower(pyOr(items[i].Label, items[i].ItemID))
		lj := strings.ToLower(pyOr(items[j].Label, items[j].ItemID))
		if li != lj {
			return li < lj
		}
		return strings.ToLower(items[i].ItemID) < strings.ToLower(items[j].ItemID)
	})
	return &commonmodels.RetrieverNode{
		NodeID:      builder.nodeID,
		Label:       builder.label,
		Description: BuildProgressiveBranchDescription(pyOr(builder.label, builder.nodeID), children, items),
		Children:    children,
		Items:       items,
	}
}

// BuildProgressiveItemLabel 条目标签（对齐 build_progressive_item_label：
// choice_id 优先，回退 payload 末段）。
func BuildProgressiveItemLabel(choiceID, payload string) string {
	displayName := strings.TrimSpace(choiceID)
	if displayName != "" {
		return displayName
	}
	leafTerm := ""
	if payload != "" {
		parts := strings.Split(payload, ".")
		leafTerm = strings.TrimSpace(parts[len(parts)-1])
	}
	return pyOr(leafTerm, payload)
}

// BuildProgressiveBranchDescription 分支描述（对齐
// build_progressive_branch_description：恒空串）。
func BuildProgressiveBranchDescription(label string, children []commonmodels.RetrieverNode, items []commonmodels.RetrieverItem) string {
	return ""
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// pyJSONString JSON 字符串编码（ensure_ascii=False 形态）。
func pyJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// pyOr or 默认语义：s 为空取 def。
func pyOr(s, def string) string {
	if s != "" {
		return s
	}
	return def
}

// maxInt 大值。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
