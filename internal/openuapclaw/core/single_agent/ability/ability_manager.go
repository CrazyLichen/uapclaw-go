package ability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	jsonschemaV6 "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	mcptypes "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	resourcesmanager "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/resources_manager"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	interruptpkg "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interrupt"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/rail"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
	workflow "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowconfig"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AbilityManager Agent 能力注册与调度中心。
// 职责：
//   - 存储可用 Ability Card（仅元数据，不持有实例）
//   - 提供 add/remove/query 接口
//   - 将 Card 转为 ToolInfo 供 LLM 使用
//   - 执行 Ability 调用（从 ResourceManager 获取实例）
//
// Python: openjiuwen/core/single_agent/ability_manager.py (AbilityManager)
type AbilityManager struct {
	// mu 读写锁
	mu sync.RWMutex
	// tools 工具注册表
	tools map[string]*tool.ToolCard
	// workflows 工作流注册表
	workflows map[string]*workflow.WorkflowCard
	// agents Agent 注册表
	agents map[string]*agentschema.AgentCard
	// mcpServers MCP 服务器注册表
	mcpServers map[string]*mcptypes.McpServerConfig
	// contextEngine 上下文引擎
	contextEngine iface.ContextEngine
	// resourceMgr 资源管理器
	resourceMgr *resourcesmanager.ResourceMgr
	// registryRevision 注册表单调递增版本，供 startup 建立的索引复用判断
	registryRevision int
	// progressiveToolEnabled 渐进式工具暴露开关（注册期策略）
	progressiveToolEnabled bool
	// directToolNames 渐进模式下保持直接可调用的工具名集合
	directToolNames map[string]struct{}
	// ownerID 本 manager 的归属者 id（通常是 agent card id）。
	//
	// 有状态工具的注册 id 会被改写为 "{name}_{ownerID}"，TeardownTools 靠它
	// 识别"哪些是我的"。空串表示不做限定（共享单例或未配置）。
	// Python: AbilityManager._owner_id (ability_manager.py:195)
	ownerID string
}

// toolItem 内部辅助类型，用于 prioritizePaidSearch 的输入。
type toolItem struct {
	// name 工具名称
	name string
	// card 工具卡片
	card *tool.ToolCard
}

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件标识
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 导出函数 ────────────────────────────

// NewAbilityManager 创建 AbilityManager 实例。
func NewAbilityManager(resourceMgr *resourcesmanager.ResourceMgr) *AbilityManager {
	return &AbilityManager{
		tools:       make(map[string]*tool.ToolCard),
		workflows:   make(map[string]*workflow.WorkflowCard),
		agents:      make(map[string]*agentschema.AgentCard),
		mcpServers:  make(map[string]*mcptypes.McpServerConfig),
		resourceMgr: resourceMgr,
		// 默认只把 tool_search 视为直通（对齐上游 _direct_tool_names 初值）
		directToolNames: map[string]struct{}{"tool_search": {}},
	}
}

// SetToolExposurePolicy 设置后续注册使用的默认曝光策略。
// 已注册卡片不会被改写：曝光是注册期决策，热重配只影响此后注册的卡片。
// Python: AbilityManager.set_tool_exposure_policy
func (am *AbilityManager) SetToolExposurePolicy(progressiveToolEnabled bool, directToolNames []string) {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.progressiveToolEnabled = progressiveToolEnabled
	if directToolNames == nil {
		return
	}
	names := make(map[string]struct{}, len(directToolNames))
	for _, name := range directToolNames {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" {
			names[trimmed] = struct{}{}
		}
	}
	am.directToolNames = names
}

// RegistryRevision 返回注册表版本号。
// Python: AbilityManager.registry_revision
func (am *AbilityManager) RegistryRevision() int {
	am.mu.RLock()
	defer am.mu.RUnlock()
	return am.registryRevision
}

// applyToolExposurePolicy 在注册期解析并写回卡片曝光策略（调用方须持锁）。
// 显式声明优先；否则命中 direct 名单 → direct；否则渐进开启 → deferred。
// Python: AbilityManager._apply_tool_exposure_policy
func (am *AbilityManager) applyToolExposurePolicy(card *tool.ToolCard) tool.ToolExposure {
	if declared, ok := card.GetExposureDeclared(); ok && declared {
		return card.EffectiveExposure()
	}
	var resolved tool.ToolExposure
	if _, direct := am.directToolNames[card.Name]; direct {
		resolved = tool.ToolExposureDirect
	} else if am.progressiveToolEnabled {
		resolved = tool.ToolExposureDeferred
	} else {
		resolved = tool.ToolExposureDirect
	}
	card.Exposure = resolved
	card.SetExposureDeclared(true)
	return resolved
}

// SetContextEngine 设置上下文引擎。
func (am *AbilityManager) SetContextEngine(ce iface.ContextEngine) {
	am.contextEngine = ce
}

// Add 添加单个能力（对齐 Python AbilityManager.add，ability_manager.py:650-790）。
// 工具同 name 不同 id → 保留已有、返回 duplicate_tool；同 name 同 id 属于重绑，
// 刷新卡片返回 refreshed_tool；不改写 card.ID（owner 限定只在 AddAbility 做）。
func (am *AbilityManager) Add(ability schema.Ability) agentschema.AddAbilityResult {
	am.mu.Lock()
	defer am.mu.Unlock()

	switch a := ability.(type) {
	case *tool.ToolCard:
		existing, ok := am.tools[a.Name]
		if ok && existing.ID != a.ID {
			logger.Warn(logComponent).
				Str("ability_name", a.Name).
				Str("existing_id", existing.ID).
				Str("new_id", a.ID).
				Msg("duplicate tool ability detected, keeping existing, skipping add")
			return agentschema.AddAbilityResult{Name: a.Name, Added: false, Reason: "duplicate_tool"}
		}
		// Python: AbilityManager.add 不改写 card.id（owner 限定只在 add_ability 做）。
		am.applyToolExposurePolicy(a)
		if ok && existing.ID == a.ID {
			// 同 name 同 id 属于同一逻辑工具的重绑/re-register：刷新卡片。
			// Python: ability_manager.py add_single_ability same-id refreshed_tool
			logger.Debug(logComponent).
				Str("ability_name", a.Name).
				Str("tool_id", a.ID).
				Msg("tool ability re-registered, refreshing card")
			am.tools[a.Name] = a
			am.registryRevision++
			return agentschema.AddAbilityResult{Name: a.Name, Added: true, Reason: "refreshed_tool"}
		}
		am.tools[a.Name] = a
		am.registryRevision++
		return agentschema.AddAbilityResult{Name: a.Name, Added: true, Reason: "added_tool"}

	case *workflow.WorkflowCard:
		existing, ok := am.workflows[a.Name]
		if ok {
			logger.Warn(logComponent).
				Str("ability_name", a.Name).
				Str("existing_id", existing.ID).
				Str("new_id", a.ID).
				Msg("duplicate workflow ability detected, keeping existing, skipping add")
			return agentschema.AddAbilityResult{Name: a.Name, Added: false, Reason: "duplicate_workflow"}
		}
		am.workflows[a.Name] = a
		am.registryRevision++
		return agentschema.AddAbilityResult{Name: a.Name, Added: true, Reason: "added_workflow"}

	case *agentschema.AgentCard:
		existing, ok := am.agents[a.Name]
		if ok {
			logger.Warn(logComponent).
				Str("ability_name", a.Name).
				Str("existing_id", existing.ID).
				Str("new_id", a.ID).
				Msg("duplicate Agent ability detected, keeping existing, skipping add")
			return agentschema.AddAbilityResult{Name: a.Name, Added: false, Reason: "duplicate_agent"}
		}
		am.agents[a.Name] = a
		am.registryRevision++
		return agentschema.AddAbilityResult{Name: a.Name, Added: true, Reason: "added_agent"}

	case *mcptypes.McpServerConfig:
		existing, ok := am.mcpServers[a.ServerName]
		if ok {
			logger.Warn(logComponent).
				Str("ability_name", a.ServerName).
				Str("existing_id", existing.ServerID).
				Str("new_id", a.ServerID).
				Msg("duplicate MCP server ability detected, keeping existing, skipping add")
			return agentschema.AddAbilityResult{Name: a.ServerName, Added: false, Reason: "duplicate_mcp_server"}
		}
		am.mcpServers[a.ServerName] = a
		am.registryRevision++
		return agentschema.AddAbilityResult{Name: a.ServerName, Added: true, Reason: "added_mcp_server"}

	default:
		name := "unknown"
		if a != nil {
			name = ability.AbilityName()
		}
		logger.Warn(logComponent).
			Str("ability_type", fmt.Sprintf("%T", a)).
			Msg("unknown ability type")
		return agentschema.AddAbilityResult{Name: name, Added: false, Reason: "unknown_ability_type"}
	}
}

// NewAbilityManagerWithOwner 创建带归属者 id 的 AbilityManager。
//
// ownerID 非空时，有状态工具的注册 id 会被改写为 "{name}_{ownerID}"，
// 使 TeardownTools 能精确摘除本 agent 的工具而不误删其他 agent 的。
//
// Python: AbilityManager.__init__(owner_id=...) (ability_manager.py:195)
func NewAbilityManagerWithOwner(resourceMgr *resourcesmanager.ResourceMgr, ownerID string) *AbilityManager {
	mgr := NewAbilityManager(resourceMgr)
	mgr.ownerID = ownerID
	return mgr
}

// SetOwnerID 设置归属者 id（对齐 Python AbilityManager.set_owner_id）。
func (am *AbilityManager) SetOwnerID(ownerID string) {
	am.mu.Lock()
	am.ownerID = ownerID
	am.mu.Unlock()
}

// SetOwnerIDForTest 设置归属者 id（仅测试用）。
func SetOwnerIDForTest(mgr *AbilityManager, ownerID string) {
	mgr.ownerID = ownerID
}

// QualifyToolID 返回工具在本 owner 下的注册 id，并写回卡片。
//
// 无状态工具保持裸 id（跨 agent 共享单例）；有状态工具限定为
// "{name}_{ownerID}"，使每个 agent 拥有独立注册。
//
// 两个回退（对齐上游 `return card.id or card.name`）：
//   - card.id 为空时回退到 card.name
//   - ownerID 为空时不做限定
//
// 从 Name 派生而非从 ID 追加：对已限定过的卡片再调用一次结果不变（幂等）。
//
// Python: AbilityManager.qualify_tool_id (ability_manager.py:793-804)
func QualifyToolID(card *tool.ToolCard, ownerID string) *tool.ToolCard {
	if card == nil {
		return nil
	}
	if card.Stateless || ownerID == "" {
		// Python: return card.id or card.name
		if card.ID == "" {
			card.ID = card.Name
		}
		return card
	}
	card.ID = card.Name + "_" + ownerID
	return card
}

// AddAbility 注册一个可执行的工具能力（card + 具体实例）。
//
// 单一入口，保证 ability-manager 的 card id 与 resource-manager 的注册 key
// 始终一致。按工具是否持有 per-agent 状态分支：
//
//   - 有状态（Stateless 为 false，默认）：工具归本 agent 独占。card id 被改写为
//     `{name}_{owner_id}`（由 name 派生，因此已限定的 id 会被幂等地规范化），
//     实例以 refresh 方式（重）绑定到资源管理器，让后一个持有同 id 的 owner 胜出。
//   - 无状态（Stateless 为 true）：工具是共享的模块级单例。保留裸 id，
//     资源管理器侧的 add 是幂等的 skip_if_exists no-op。
//
// 上游用这个入口取代了旧的「限定 id 后缀 + add_tool(refresh) + add」三件套：
// 那条 bespoke 路径会让 resource-manager 的 key 与 ability-manager 的 card id
// 不一致（前者用旧 id、后者被改写），teardown 时对不上。
//
// Python: AbilityManager.add_ability (ability_manager.py:806-840)
func (am *AbilityManager) AddAbility(card *tool.ToolCard, resource tool.Tool) agentschema.AddAbilityResult {
	if card == nil {
		return agentschema.AddAbilityResult{Added: false, Reason: "nil_card"}
	}
	if card.Stateless {
		if am.resourceMgr != nil {
			// 共享单例：保留已有注册，本次 add 幂等跳过
			if err := am.resourceMgr.AddTool(resource, resourcesmanager.WithSkipIfExists()); err != nil {
				logger.Debug(logComponent).Err(err).Str("tool_name", card.Name).
					Msg("add_ability: resource_mgr.add_tool(skip_if_exists) failed")
			}
		}
		return am.Add(card)
	}
	// 有状态：先限定 id，再以 refresh 重绑（顺序与上游一致；与 resourceMgr
	// 是否可用无关，卡片 id 语义必须一致）
	if am.ownerID != "" {
		QualifyToolID(card, am.ownerID)
	}
	if am.resourceMgr != nil {
		if err := am.resourceMgr.AddTool(resource, resourcesmanager.WithRefresh()); err != nil {
			logger.Debug(logComponent).Err(err).Str("tool_name", card.Name).
				Msg("add_ability: resource_mgr.add_tool(refresh) failed")
		}
	}
	return am.Add(card)
}

// TeardownTools 把本 owner 限定过的有状态工具从资源管理器里摘掉。
//
// 轮末拆除调用：停掉的 agent 不该把逐 agent（有状态）的工具实例留在进程级
// 资源管理器里。否则下一个运行周期重建一个全新 agent 时会用同一个 id 重新
// 注册，而 Add 的重复检测会为每个残留 id 记一条告警。
//
// 只移除本管理器用自己的 owner id 限定过的工具（id == "{name}_{ownerID}"）；
// 无状态共享单例与外部作用域工具（如 MCP server 作用域的 id）保持不动——
// 别的 agent 还在用。
//
// Python: AbilityManager.teardown_tools (ability_manager.py:860-883)
func (am *AbilityManager) TeardownTools() {
	if am.ownerID == "" {
		return
	}

	// 先在本 manager 锁内筛出待删项
	am.mu.Lock()
	names := make([]string, 0, len(am.tools))
	ids := make([]string, 0, len(am.tools))
	for name, card := range am.tools {
		if card == nil || card.Stateless {
			continue
		}
		// 只摘本 owner 限定过的（防御：卡片来自别处时不误删）
		if card.ID != name+"_"+am.ownerID {
			continue
		}
		names = append(names, name)
		ids = append(ids, card.ID)
	}
	for _, name := range names {
		delete(am.tools, name)
	}
	if len(names) > 0 {
		am.registryRevision++
	}
	am.mu.Unlock()

	// 再摘资源管理器（锁外，避免与 ResourceMgr 内部锁交叉）
	if len(ids) > 0 && am.resourceMgr != nil {
		_, _ = am.resourceMgr.RemoveTool(ids)
	}
}

// RemoveAbility 按名称移除工具能力，并同步从资源管理器摘除有状态工具。
//
// 对齐 Python AbilityManager.remove_ability：有状态工具按 agent 限定的 card.ID
// 一并从资源管理器移除；无状态（共享）工具只从本管理器移除，保留资源管理器中的
// 共享单例给其他 agent 使用。
//
// Python: AbilityManager.remove_ability (ability_manager.py:842-860)
func (am *AbilityManager) RemoveAbility(names ...string) {
	for _, name := range names {
		am.mu.RLock()
		card := am.tools[name]
		am.mu.RUnlock()
		am.Remove(name)
		if card == nil || card.Stateless || card.ID == "" || am.resourceMgr == nil {
			continue
		}
		_, _ = am.resourceMgr.RemoveTool([]string{card.ID})
	}
}

// AddMany 批量添加能力。
func (am *AbilityManager) AddMany(abilities []schema.Ability) []agentschema.AddAbilityResult {
	results := make([]agentschema.AddAbilityResult, len(abilities))
	for i, a := range abilities {
		results[i] = am.Add(a)
	}
	return results
}

// Remove 按名称移除能力，返回被移除的 Ability（未找到返回 nil）。
// 移除 McpServer 时同时移除其关联工具。
func (am *AbilityManager) Remove(name string) schema.Ability {
	am.mu.Lock()
	defer am.mu.Unlock()

	if toolCard, ok := am.tools[name]; ok {
		delete(am.tools, name)
		return toolCard
	}
	if wf, ok := am.workflows[name]; ok {
		delete(am.workflows, name)
		return wf
	}
	if ag, ok := am.agents[name]; ok {
		delete(am.agents, name)
		return ag
	}
	if mcpServer, ok := am.mcpServers[name]; ok {
		delete(am.mcpServers, name)
		// 级联删除该 MCP 服务器下的工具
		serverID := mcpServer.ServerID
		prefix := serverID + "."
		for toolName, toolCard := range am.tools {
			if toolCard.ID != "" && strings.HasPrefix(toolCard.ID, prefix) {
				delete(am.tools, toolName)
			}
		}
		// 对齐上游：仅 MCP 卸载路径推进注册版本；普通工具移除不推进
		am.registryRevision++
		return mcpServer
	}
	return nil
}

// RemoveMany 批量移除能力。
func (am *AbilityManager) RemoveMany(names []string) []schema.Ability {
	results := make([]schema.Ability, len(names))
	for i, name := range names {
		results[i] = am.Remove(name)
	}
	return results
}

// Get 按名称查询能力（依次查找 tools → workflows → agents → mcpServers）。
func (am *AbilityManager) Get(name string) schema.Ability {
	am.mu.RLock()
	defer am.mu.RUnlock()

	if t, ok := am.tools[name]; ok {
		return t
	}
	if w, ok := am.workflows[name]; ok {
		return w
	}
	if a, ok := am.agents[name]; ok {
		return a
	}
	if m, ok := am.mcpServers[name]; ok {
		return m
	}
	return nil
}

// List 列出所有已注册能力。
func (am *AbilityManager) List() []schema.Ability {
	am.mu.RLock()
	defer am.mu.RUnlock()

	var abilities []schema.Ability
	for _, t := range am.tools {
		abilities = append(abilities, t)
	}
	for _, w := range am.workflows {
		abilities = append(abilities, w)
	}
	for _, a := range am.agents {
		abilities = append(abilities, a)
	}
	for _, m := range am.mcpServers {
		abilities = append(abilities, m)
	}
	return abilities
}

// ReorderTools 按给定名称顺序重排 tools 注册表。
func (am *AbilityManager) ReorderTools(orderedNames []string) {
	am.mu.Lock()
	defer am.mu.Unlock()

	if len(orderedNames) == 0 || len(am.tools) == 0 {
		return
	}
	var preferred []string
	for _, name := range orderedNames {
		if _, ok := am.tools[name]; ok {
			preferred = append(preferred, name)
		}
	}
	if len(preferred) == 0 {
		return
	}
	reordered := make(map[string]*tool.ToolCard, len(am.tools))
	for _, name := range preferred {
		reordered[name] = am.tools[name]
	}
	for name, card := range am.tools {
		if _, ok := reordered[name]; !ok {
			reordered[name] = card
		}
	}
	am.tools = reordered
}

// ListToolInfo 获取 ToolInfo 列表供 LLM function calling 消费。
// names 非空时只返回指定名称的工具；为空时返回全部。
//
// 锁语义：方法体含 MCP 懒加载的注册副作用（写 am.tools，对应 Python
// list_tool_info 内的 self.add(existing_card)），因此读段持 RLock、写段升级
// Lock。Go 平台偏差：Python 单线程 asyncio 事件循环无并发写（ability_manager.py
// 无锁），Go 侧为多 goroutine 安全补锁——持 RLock 写 map 是未定义行为
// （concurrent map writes），不能整方法套 RLock。
func (am *AbilityManager) ListToolInfo(ctx context.Context, names []string, mcpServerName ...string) ([]schema.ToolInfoInterface, error) {
	am.mu.RLock()

	var toolInfos []schema.ToolInfoInterface

	// 1. ToolCards → ToolInfo（工具卡片转工具信息）
	items := make([]toolItem, 0, len(am.tools))
	for name, card := range am.tools {
		items = append(items, toolItem{name: name, card: card})
	}
	items = prioritizePaidSearch(items)

	for _, item := range items {
		if len(names) > 0 {
			found := false
			for _, n := range names {
				if n == item.name {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		// 排除 MCP 服务器下的工具
		if am.isToolInMcpServer(item.card.ID) {
			continue
		}
		toolInfos = append(toolInfos, item.card.ToolInfo())
	}

	// 2. WorkflowCards → ToolInfo（工作流卡片转工具信息）
	for name, wf := range am.workflows {
		if len(names) > 0 {
			found := false
			for _, n := range names {
				if n == name {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		toolInfos = append(toolInfos, wf.ToolInfo())
	}

	// 3. AgentCards → ToolInfo（Agent 卡片转工具信息）
	for name, ag := range am.agents {
		if len(names) > 0 {
			found := false
			for _, n := range names {
				if n == name {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		toolInfos = append(toolInfos, ag.ToolInfo())
	}

	// 4. MCP 懒加载：遍历 mcpServers，通过 ResourceMgr 获取 MCP 工具信息，
	//    重命名为 mcp_{serverName}_{toolName}，注册到 am.tools 并追加到结果。
	//    写段升级写锁：读段已在上方 RUnlock（GetMcpToolInfos 含网络/磁盘 IO，
	//    也不宜持锁跨调用）。
	// Python: AbilityManager.list_tool_info() L506-518
	am.mu.RUnlock()
	if am.resourceMgr != nil {
		am.mu.Lock()
		defer am.mu.Unlock()
		for mcpServerName, mcpServer := range am.mcpServers {
			mcpServerID := mcpServer.ServerID
			mcpToolInfos, mcpErr := am.resourceMgr.GetMcpToolInfos(ctx, "", mcpServerID)
			if mcpErr != nil {
				logger.Warn(logComponent).
					Str("event_type", "mcp_lazy_load_error").
					Str("server_name", mcpServerName).
					Str("server_id", mcpServerID).
					Err(mcpErr).
					Msg("failed to get MCP tool info")
				continue
			}
			for _, mcpToolInfo := range mcpToolInfos {
				originalName := mcpToolInfo.GetName()
				mcpToolName := "mcp_" + mcpServerName + "_" + originalName
				mcpToolID := mcpServerID + "." + mcpServerName + "." + originalName

				// 创建 ToolCard 并注册到 am.tools
				mcpParams, _ := schema.ParseJSONSchemaMap(mcpToolInfo.GetParameters())
				mcpCard := tool.NewToolCardWithID(mcpToolID, mcpToolName, mcpToolInfo.GetDescription(), mcpParams, nil)
				am.tools[mcpToolName] = mcpCard

				// 重命名 ToolInfo（修改 Name 字段）
				switch ti := mcpToolInfo.(type) {
				case *schema.ToolInfo:
					ti.Name = mcpToolName
				case *schema.McpToolInfo:
					ti.Name = mcpToolName
				}
				toolInfos = append(toolInfos, mcpToolInfo)
			}
		}
	}

	return toolInfos, nil
}

// Execute 并行执行多个 ToolCall，返回每个调用的结果。
// 使用 WaitGroup + 按 index 写切片，与 Python asyncio.gather(return_exceptions=True) 语义一致：
// 所有任务都执行完毕，错误/中断统一在 agentschema.ExecuteResult.Result 中。
// 结果顺序与输入 toolCalls 顺序一致。
// cbc 为 Rail 系统的 AgentCallbackContext，用于：
//   - 为每个 tool_call 创建隔离子上下文（ForkForToolCall）
//   - 传播子上下文的 force-finish 信号回父 cbc
//
// Python: AbilityManager.execute(ctx, tool_call, session, tag)
func (am *AbilityManager) Execute(
	ctx context.Context,
	cbc *interfaces.AgentCallbackContext,
	toolCalls []*llmschema.ToolCall,
	sess sessioninterfaces.SessionFacade,
	tag string,
	parallelToolCalls bool,
) []agentschema.ExecuteResult {
	if len(toolCalls) == 0 {
		return nil
	}

	// cbc 为 nil 时走降级路径（不使用 Rail 系统，直接执行工具调用）
	if cbc == nil {
		am.mu.RLock()
		results := make([]agentschema.ExecuteResult, len(toolCalls))
		if parallelToolCalls {
			var wg sync.WaitGroup
			for i, tc := range toolCalls {
				wg.Add(1)
				go func(idx int, toolCall *llmschema.ToolCall) {
					defer wg.Done()
					results[idx] = am.runToolCallSafely(ctx, nil, toolCall, sess, tag)
				}(i, tc)
			}
			am.mu.RUnlock()
			wg.Wait()
			return results
		}
		// 串行分支：逐个执行，前一个退出后才进入下一个
		// Python: ability_manager.py:1292-1299
		for i, tc := range toolCalls {
			results[i] = am.runToolCallSafely(ctx, nil, tc, sess, tag)
		}
		am.mu.RUnlock()
		return results
	}

	am.mu.RLock()
	results := make([]agentschema.ExecuteResult, len(toolCalls))

	// 为每个 tool_call 创建隔离子上下文
	// Python: tool_ctx = AgentCallbackContext(agent=ctx.agent, inputs=ToolCallInputs(...), extra=ctx.extra, ...)
	toolCtxs := make([]*interfaces.AgentCallbackContext, len(toolCalls))
	for i, tc := range toolCalls {
		toolCtxs[i] = cbc.ForkForToolCall(tc)
	}

	if parallelToolCalls {
		var wg sync.WaitGroup
		for i, tc := range toolCalls {
			wg.Add(1)
			go func(idx int, toolCall *llmschema.ToolCall, toolCtx *interfaces.AgentCallbackContext) {
				defer wg.Done()
				results[idx] = am.runToolCallSafely(ctx, toolCtx, toolCall, sess, tag)
			}(i, tc, toolCtxs[i])
		}
		am.mu.RUnlock()

		wg.Wait()
	} else {
		// 串行：单 goroutine 顺序执行，避免有状态工具的动作交错
		for i, tc := range toolCalls {
			results[i] = am.runToolCallSafely(ctx, toolCtxs[i], tc, sess, tag)
		}
		am.mu.RUnlock()
	}

	// ① 先按 tool-call 顺序一次性收敛子 ctx 上的 force-finish。
	//    ConsumeForceFinish 是清空式消费，每个 index 至多一条，全文唯一写 map 的地方。
	// Python: execute() 末尾 for tool_ctx in tool_contexts 收敛后取 min(force_finish_requests)
	finishByIndex := make(map[int]map[string]any, len(toolCtxs))
	for i := range toolCtxs {
		if ff := toolCtxs[i].ConsumeForceFinish(); ff != nil {
			finishByIndex[i] = ff.Result
		}
	}
	if len(finishByIndex) > 0 {
		cbc.RequestForceFinish(finishByIndex[minFinishIndex(finishByIndex)])
	}

	// ② 结果处理（对齐 Python execute() 的 ①②③④ 分支）
	for i := range results {
		res := &results[i]
		toolCall := toolCalls[i]

		// 错误兜底：ToolMsg 缺失时用 Python 同款文案补（正常错误路径由
		// errorToExecuteResult 产出，此处只兜异常构造遗漏的情形）
		// 中断结果除外：Python final_results.append((ToolInterruptException, None))
		// ——挂起的调用在模型上下文里没有 tool 消息，结果经中断流程交付
		// （ability_manager.py:1218-1221）。补一条会把挂起错误污染进上下文。
		var tieCheck *agentschema.ToolInterruptException
		_, isInterruptResult := res.Result.(*agentschema.ToolInterruptException)
		_ = tieCheck
		if res.ToolMsg == nil && res.Result != nil && !isInterruptResult {
			if err, ok := res.Result.(error); ok {
				res.ToolMsg = llmschema.NewToolMessage(toolCallIDOf(toolCall),
					"Ability execution error: "+err.Error())
			}
		}

		// before/after 钩子请求了 force_finish：工具可能压根没执行，
		// 必须补一条 ToolMessage，否则 assistant 的 tool_calls 在上下文里悬空，
		// 下一轮请求会因"tool_calls 未被响应"被 provider 拒绝。
		// Python: `result is None and has_force_finish_request` 与
		// `isinstance(result, dict)` 两个分支（Go 侧短路后都是零值，故合并）。
		if ffResult, hasFF := finishByIndex[i]; hasFF && res.ToolMsg == nil {
			res.Result = ffResult
			body, marshalErr := json.Marshal(ffResult)
			if marshalErr != nil {
				body = []byte("{}")
			}
			res.ToolMsg = llmschema.NewToolMessage(toolCallIDOf(toolCall), string(body))
			// inputs 优先（after 钩子可能已写入 tool_result / tool_msg）
			if inputs, ok := toolCtxs[i].Inputs().(*interfaces.ToolCallInputs); ok {
				if inputs.ToolResult != nil {
					res.Result = inputs.ToolResult
				}
				if inputs.ToolMsg != nil {
					res.ToolMsg = inputs.ToolMsg
				}
			}
		}
	}

	return results
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// runToolCallSafely 在独立 goroutine 中执行单个工具调用，并兜底恢复 panic。
// 这是工具调用线程的唯一 panic 出口：
//   - 工具实现里的 panic 已在下层 executeSingleToolCall 转成 error（走 rail 的
//     异常路径，AFTER_TOOL_CALL 照常触发）；
//   - 本函数兜的是更外层的缺陷：before/after 钩子、ForkForToolCall 之后的胶水
//     代码、以及 executeSingleToolCall 进入 defer 之前的 nil 解引用（如 toolCall
//     为 nil）。这些 panic 若在 goroutine 里放任不管，整个进程会崩。
//   - raiseInterrupt 用 panic(cb.AbortError{Cause: ToolInterruptException}) 传播
//     中断，必须原样还原成 ToolInterruptException 结果。
//
// cbc 为 nil 时走降级路径（不经过 Rail 包装）。
func (am *AbilityManager) runToolCallSafely(
	ctx context.Context,
	cbc *interfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
	sess sessioninterfaces.SessionFacade,
	tag string,
) (res agentschema.ExecuteResult) {
	defer func() {
		if rec := recover(); rec != nil {
			res = recoverToolPanic(rec, toolCall)
		}
	}()

	if cbc == nil {
		r, err := am.executeSingleToolCall(ctx, cbc, toolCall, sess, tag)
		if err != nil {
			return errorToExecuteResult(err, toolCallIDOf(toolCall))
		}
		return r
	}

	// 已应答的客户端调用：恢复轮直接 finish。
	// 它挂起时已跑过 before_tool_call rails，此处不再重跑（对齐 Python 的
	// @rail(after=AFTER_TOOL_CALL)：只有 after 钩子会看到结果）。
	// Python: L1171-1178 answered_client_call → execute_call = _finish_client_tool_call
	if am.isClientToolCard(toolCall.Name) && am.clientAnswer(cbc, toolCall) != nil {
		return am.finishClientToolCallRailed(ctx, cbc, toolCall, sess, tag)
	}
	return am.railedExecuteSingleToolCall(ctx, cbc, toolCall, sess, tag)
}

// minFinishIndex 返回 force-finish 结果表中最小索引，用于按 tool-call 顺序取首个信号。
// Python: min(force_finish_requests)
func minFinishIndex(m map[int]map[string]any) int {
	minIdx := math.MaxInt
	for k := range m {
		if k < minIdx {
			minIdx = k
		}
	}
	return minIdx
}

// recoverToolPanic 把 goroutine 里捕获的 panic 载荷转成 ExecuteResult，并记录日志。
// 日志分两级：中断（ToolInterruptException / AbortError）是 raiseInterrupt 与安全
// 护栏的正常控制流，只记 Debug 且不带栈；其余 panic 是缺陷，记 Error 并带调用栈
// ——这层若是静默，日志里只剩「executing tool call」，事后完全无从判断工具崩在哪。
func recoverToolPanic(rec any, toolCall *llmschema.ToolCall) agentschema.ExecuteResult {
	toolCallID := toolCallIDOf(toolCall)
	toolName := ""
	if toolCall != nil {
		toolName = toolCall.Name
	}

	if isInterruptPanic(rec) {
		logger.Debug(logComponent).
			Str("event_type", "tool_interrupt_panic").
			Str("tool_name", toolName).
			Str("tool_call_id", toolCallID).
			Msg("tool call interrupted via panic")
		return errorToExecuteResult(panicToError(rec), toolCallID)
	}

	panicErr := panicToError(rec)
	logger.Error(logComponent).
		Str("event_type", "tool_panic_escalated").
		Str("tool_name", toolName).
		Str("tool_call_id", toolCallID).
		Str("stack", string(debug.Stack())).
		Err(panicErr).
		Msg("tool call panicked outside tool body, converted to error result")
	return errorToExecuteResult(panicErr, toolCallID)
}

// panicToError 把 panic 载荷统一成 error（error 型载荷原样保留以维持
// errors.Is/As 语义，例如 ToolInterruptException）。
func panicToError(rec any) error {
	if e, ok := rec.(error); ok {
		return e
	}
	return fmt.Errorf("工具执行 panic: %v", rec)
}

// isInterruptPanic 判断 panic 载荷是否属于中断控制流。
// Python: raiseInterrupt 抛 ToolInterruptException；Go 用
// panic(cb.AbortError{Cause: ToolInterruptException}) 模拟同样的异常传播。
func isInterruptPanic(rec any) bool {
	e, ok := rec.(error)
	if !ok {
		return false
	}
	var tie *agentschema.ToolInterruptException
	if errors.As(e, &tie) {
		return true
	}
	var abortErr *cb.AbortError
	return errors.As(e, &abortErr)
}

// toolCallIDOf 取 tool_call id，toolCall 为 nil 时返回空串。
func toolCallIDOf(toolCall *llmschema.ToolCall) string {
	if toolCall == nil {
		return ""
	}
	return toolCall.ID
}

// railedExecuteSingleToolCall 在 Rail 生命周期内执行单个工具调用。
// 使用 ToolCallRail.Execute 包装，自动提供：
//   - fire(BEFORE_TOOL_CALL) → before 钩子
//   - _skip_tool 门控 → before 钩子可跳过工具执行（设置 extra["_skip_tool"]=true）
//   - force-finish 门控 → before 钩子可终止整个 Agent 循环
//   - 异常 → fire(ON_TOOL_EXCEPTION) → 可 request_retry() 重试
//   - fire(AFTER_TOOL_CALL) → after 钩子
//
// Python: @rail(before=BEFORE_TOOL_CALL, after=AFTER_TOOL_CALL, on_exception=ON_TOOL_EXCEPTION)
//
//	async def _railed_execute_single_tool_call(self, ctx, tool_call, session, tag=None): ...
func (am *AbilityManager) railedExecuteSingleToolCall(
	ctx context.Context,
	toolCtx *interfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
	sess sessioninterfaces.SessionFacade,
	tag string,
) agentschema.ExecuteResult {
	var result agentschema.ExecuteResult

	railErr := rail.ToolCallRail.Execute(ctx, toolCtx, func() error {
		// _skip_tool 门控：before hook 可跳过工具执行。
		// Python: ability_manager.py:1358-1366——主分支先按 tool_call_id 从
		// _skip_tool_calls per-ID map pop（并行调用共享 extra 时的安全形态），
		// pop 空后整键清除；再回落 _skip_tool 标量（旧 rail 兼容分支）。
		// before hook 在写跳过标记的同时，会在 inputs 中预设 tool_result 和 tool_msg。
		// 注意：skip 判断必须在 toolName/toolArgs 回写之前，skip 时不需要回写。
		skipRequested := false
		if skipRequestsRaw, exists := toolCtx.GetExtra("_skip_tool_calls"); exists {
			if skipRequests, isMap := skipRequestsRaw.(map[string]bool); isMap && toolCall != nil && toolCall.ID != "" {
				skipRequested = skipRequests[toolCall.ID]
				delete(skipRequests, toolCall.ID)
				if len(skipRequests) == 0 {
					toolCtx.DeleteExtra("_skip_tool_calls")
				}
			}
		}
		if !skipRequested {
			if skipVal, exists := toolCtx.DeleteExtra("_skip_tool"); exists {
				if skipBool, ok := skipVal.(bool); ok && skipBool {
					skipRequested = true
				}
			}
		}
		if skipRequested {
			if inputs, ok := toolCtx.Inputs().(*interfaces.ToolCallInputs); ok {
				result = agentschema.ExecuteResult{Result: inputs.ToolResult, ToolMsg: inputs.ToolMsg}
			}
			return nil // before hook 正常返回 → 走正常路径 → after 触发
		}

		// before 钩子已执行完毕，将 inputs 中被 before 钩子改写的 ToolName/ToolArgs 写回 toolCall
		// Python: L669-673: if ctx.inputs.tool_name: tool_call.name = ctx.inputs.tool_name
		// Python: L669-673: if ctx.inputs.tool_args is not None: tool_call.arguments = ctx.inputs.tool_args
		if inputs, ok := toolCtx.Inputs().(*interfaces.ToolCallInputs); ok {
			if inputs.ToolName != "" {
				toolCall.Name = inputs.ToolName
			}
			if len(inputs.ToolArgs) > 0 {
				if argsJSON, marshalErr := json.Marshal(inputs.ToolArgs); marshalErr == nil {
					toolCall.Arguments = string(argsJSON)
				}
			}
		}

		// 客户端工具分流：全部 before_tool_call rail 已放行 → 交给客户端执行
		// （挂起 client_tool 中断）。已应答的客户端调用走恢复分支（见 runToolCallSafely），
		// 不会进入此处。
		// Python: L1374-1388 if is_client_tool(self._tools.get(tool_call.name)):
		//     result, tool_msg = await self._pause_client_tool_call(ctx, tool_call, session, tag)
		if am.isClientToolCard(toolCall.Name) {
			am.pauseClientToolCall(toolCall, tag) // 内部以 panic 传播中断，不会返回
			return nil
		}

		var err error
		result, err = am.executeSingleToolCall(ctx, toolCtx, toolCall, sess, tag)

		// 仅 err == nil 时回填结果到 inputs（D6）
		// Python: L681-686：after 钩子触发时可通过 inputs 访问执行结果，也可改写
		if err == nil {
			if inputs, ok := toolCtx.Inputs().(*interfaces.ToolCallInputs); ok {
				inputs.ToolCall = toolCall
				inputs.ToolName = toolCall.Name
				var args map[string]any
				if unmarshalErr := json.Unmarshal([]byte(toolCall.Arguments), &args); unmarshalErr != nil {
					args = map[string]any{}
				}
				inputs.ToolArgs = args
				inputs.ToolResult = result.Result
				inputs.ToolMsg = result.ToolMsg
			}
		}
		return err
	})

	// 统一处理 Rail.Execute 返回的 error
	if railErr != nil {
		// 工具正常返回 error 时这里也会命中（下层 executeTool 已记 tool execution
		// error），故用 Debug：只在排查时开启，避免每次失败工具都刷一条 Error。
		// 未记录时 rail 层自身的失败（on_exception 后仍失败、钩子 return error）
		// 在日志里是完全静默的。
		logger.Debug(logComponent).
			Str("event_type", "tool_rail_error").
			Str("tool_name", toolCall.Name).
			Str("tool_call_id", toolCallIDOf(toolCall)).
			Err(railErr).
			Msg("tool call failed inside rail wrapper")
		return errorToExecuteResult(railErr, toolCallIDOf(toolCall))
	}

	// railErr == nil，从 inputs 读取 after 钩子可能改写的值（D4）
	// Python: L625-638：AFTER_TOOL_CALL rails can rewrite tool_result/tool_msg in ctx.inputs
	if inputs, ok := toolCtx.Inputs().(*interfaces.ToolCallInputs); ok {
		if inputs.ToolResult != nil {
			result.Result = inputs.ToolResult
		}
		if inputs.ToolMsg != nil {
			result.ToolMsg = inputs.ToolMsg
		}
	}
	return result
}

// executeSingleToolCall 执行单个工具调用。
// 路由逻辑：按 tool_name 查找 Card → 从 ResourceManager 获取实例 → 执行。
// 返回 (agentschema.ExecuteResult, error)：
//   - agentschema.ExecuteResult 承载正常结果（Result + ToolMsg）
//   - error 承载异常（ToolInterruptException 或 AbilityExecutionError）
//
// 工具实现里的 panic（nil 解引用等）在本函数内统一转成 error 上抛：
// 一旦让 panic 逃出调用方（能力层并行 goroutine / Rail 包装层），
// AFTER_TOOL_CALL 就不会触发，stream_event_rail 不会发 tool_result，
// 前端工具卡片永久停在「执行中」；而会话本身照常结束，用户无从判断。
// 转成 error 后走的是正常异常路径：ON_TOOL_EXCEPTION → AFTER_TOOL_CALL → tool_result。
func (am *AbilityManager) executeSingleToolCall(
	ctx context.Context,
	cbc *interfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
	sess sessioninterfaces.SessionFacade,
	tag string,
) (result agentschema.ExecuteResult, err error) {
	toolName := toolCall.Name

	defer func() {
		rec := recover()
		if rec == nil {
			return
		}
		result = agentschema.ExecuteResult{}
		// 中断控制流（raiseInterrupt / 安全护栏的 cb.AbortError）原样上抛，
		// 由调用方还原成 ToolInterruptException；其余 panic 是缺陷，记 Error。
		if !isInterruptPanic(rec) {
			logger.Error(logComponent).
				Str("event_type", "tool_execution_panic").
				Str("tool_name", toolName).
				Str("tool_call_id", toolCallIDOf(toolCall)).
				Str("stack", string(debug.Stack())).
				Err(panicToError(rec)).
				Msg("tool execution panicked, converted to error")
		}
		err = panicToError(rec)
	}()

	// 解析参数
	// D-26-5（重写版）：工作流恢复对象旁路检查。
	// Python _parse_tool_arguments_with_repair 对非 str 的 tool_call.arguments
	// （恢复链塞入的 InteractiveInput 对象）isinstance 短路原样透传，直达
	// run_workflow(inputs=对象)；Go 的 string Arguments 无法承载对象，
	// 对象由 agents.handleResumeWorkflow 经 cbc extra
	// {tool_call_id: InteractiveInput} 注入，在此处按 tool_call_id 命中后
	// 绕过 JSON 解析直达 executeWorkflow（spec 2026-11-24-react-comp-8.26-design.md
	// §6 D-26-5 重写版）。
	var workflowResumeInputs map[string]any
	if cbc != nil {
		if v, ok := cbc.GetExtra(agentschema.WorkflowResumeInputsKey); ok {
			if m, ok := v.(map[string]any); ok {
				workflowResumeInputs = m
			}
		}
	}
	toolArgs, parseErr := ParseToolArguments(toolCall.Arguments)
	if parseErr != nil {
		logger.Error(logComponent).
			Str("tool_name", toolName).
			Err(parseErr).
			Msg("tool received malformed parameters")
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityMalformedArguments,
			toolCall.ID,
			parseErr.Error(),
			exception.WithParam("tool_name", toolName),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	// 路由分发
	if _, ok := am.tools[toolName]; ok {
		return am.executeTool(ctx, cbc, toolCall, toolName, toolArgs, sess, tag)
	}
	if _, ok := am.workflows[toolName]; ok {
		// 对象通道命中（恢复链）→ 绕过 JSON 解析直传对象；
		// 未命中（正常轮）→ 走 JSON 解析结果 map
		if obj, hit := workflowResumeInputs[toolCall.ID]; hit {
			return am.executeWorkflow(ctx, toolCall, toolName, obj, sess, tag)
		}
		return am.executeWorkflow(ctx, toolCall, toolName, toolArgs, sess, tag)
	}
	if _, ok := am.agents[toolName]; ok {
		return am.executeAgent(ctx, toolCall, toolName, toolArgs, sess, tag)
	}
	if _, ok := am.mcpServers[toolName]; ok {
		// MCP 工具正常走 tools 路径（通过懒加载重命名后注册），
		// 命中此分支说明 toolName 恰好等于 serverName（非 mcp_ 前缀），
		// 记录 warning 后走 fallback 尝试查找。
		// Python: AbilityManager._execute_single_tool_call L815-824
		logger.Warn(logComponent).
			Str("event_type", "mcp_tool_direct_server_name_call").
			Str("tool_name", toolName).
			Msg("MCP tool invoke used server_name instead of mcp_ prefixed tool name, trying fallback")
		return am.executeFallbackTool(ctx, toolCall, toolName, toolArgs, sess, tag)
	}

	// 兜底：尝试从 ResourceManager 按 name 获取 Tool
	return am.executeFallbackTool(ctx, toolCall, toolName, toolArgs, sess, tag)
}

// executeTool 执行 Tool 类型能力。
func (am *AbilityManager) executeTool(
	ctx context.Context,
	cbc *interfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
	toolName string,
	toolArgs map[string]any,
	sess sessioninterfaces.SessionFacade,
	tag string,
) (agentschema.ExecuteResult, error) {
	toolCard := am.tools[toolName]
	toolID := toolCard.ID
	if toolID == "" {
		toolID = toolCard.Name
	}

	var opts []resourcesmanager.ResourceOption
	if tag != "" {
		opts = append(opts, resourcesmanager.WithTag(resourcesmanager.Tag(tag)))
	}

	if am.resourceMgr == nil {
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityNotFound,
			toolCall.ID,
			"工具实例未找到: "+toolID,
			exception.WithParam("tool_name", toolName),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	tools, err := am.resourceMgr.GetTool([]string{toolID}, opts...)
	if err != nil || len(tools) == 0 {
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityNotFound,
			toolCall.ID,
			"工具实例未找到: "+toolID,
			exception.WithParam("tool_name", toolName),
			exception.WithCause(err),
		)
		return agentschema.ExecuteResult{}, execErr
	}
	t := tools[0]

	// 用 LifecycleTool 包装，使 Tool 调用走完整回调链
	// （emit_before → TransformIO → STARTED → [执行] → FINISHED → TransformIO → emit_after）
	// Python: _ToolMeta.__call__ 中的自动生命周期注入
	lt := tool.NewLifecycleTool(t)
	invokeOpts := []tool.ToolOption{tool.WithToolSession(sess)}
	// 仅对显式声明需要回调上下文的工具注入（对齐 Python getattr 判断）
	if acceptor, ok := t.(tool.CallbackContextAcceptor); ok && acceptor.AcceptsToolCallbackContext() {
		invokeOpts = append(invokeOpts, tool.WithToolCallbackContext(cbc))
	}
	// 外层调用预算：卡片声明 → 默认 300 → 豁免提升为 3600 → 工具钩子（bash/ps 再加清理宽限）
	// 没有这一层时 tool.invoke 可以永久挂住，整轮 ReAct 卡死：上游 issue 的
	// 典型场景是 glob 扫大项目跑了一小时。
	// Python: ability_manager.py:1755-1773（注册路径）/ :1901-1907（回退路径）
	callTimeout := resolveInvocationTimeout(lt, toolArgs, effectiveCallTimeout(resolveCallTimeout(toolCard)))
	invokeCtx, cancelInvoke := context.WithTimeout(ctx, time.Duration(callTimeout*float64(time.Second)))
	defer cancelInvoke()

	// context.WithTimeout 只把信号传给下游，不会打断不检查 ctx 的工具调用
	// （time.Sleep、纯 CPU 循环都无视 cancel）。要拿到"到点就返回"的语义，
	// 必须在独立 goroutine 里跑并 select 期限——对齐上游 anyio.fail_after 的
	// 强制时限语义（Python 侧由 cancel scope 触发 CancelledError）。
	type invokeOutcome struct {
		result map[string]any
		err    error
	}
	outcomeCh := make(chan invokeOutcome, 1)
	go func() {
		// 工具 panic 必须在这里 recover：调用栈已切到新 goroutine，
		// 外层 executeSingleToolCall 的 recover 看不到它。
		defer func() {
			if rec := recover(); rec != nil {
				outcomeCh <- invokeOutcome{err: panicToError(rec)}
			}
		}()
		r, invokeErr := lt.Invoke(invokeCtx, toolArgs, invokeOpts...)
		outcomeCh <- invokeOutcome{result: r, err: invokeErr}
	}()

	var result map[string]any
	select {
	case outcome := <-outcomeCh:
		result, err = outcome.result, outcome.err
	case <-invokeCtx.Done():
		// 期限命中：下游 goroutine 会在自身检查 ctx 时退出，结果丢弃。
		// 注意这里不能等它——那正是要避免的"等一个挂住的调用"。
		err = invokeCtx.Err()
	}
	if err != nil {
		// 扩展：tool 本身返回 ToolInterruptException → 直接透传
		var tie *agentschema.ToolInterruptException
		if errors.As(err, &tie) {
			return agentschema.ExecuteResult{}, tie
		}
		// 外层期限命中：转成带 tool_call_id 的可恢复错误，让模型自我纠正而非整轮失败。
		// context.Canceled 不在此列——用户中断不是工具超时。
		if errors.Is(invokeCtx.Err(), context.DeadlineExceeded) {
			logger.Warn(logComponent).
				Str("tool_name", toolName).
				Float64("call_timeout", callTimeout).
				Msg("tool invocation timed out")
			return agentschema.ExecuteResult{}, NewAbilityExecutionError(
				exception.StatusToolLocalFunctionExecutionError,
				toolCall.ID,
				fmt.Sprintf("Tool '%s' timed out after %vs", toolName, callTimeout),
				exception.WithParam("tool_name", toolName),
			)
		}
		logger.Error(logComponent).
			Str("tool_name", toolName).
			Err(err).
			Msg("tool execution error")
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityExecutionError,
			toolCall.ID,
			"工具执行错误: "+err.Error(),
			exception.WithParam("tool_name", toolName),
			exception.WithCause(err),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	// MCP 多模态/失败结果是 *MCPToolResult：拆出结构体装进 Result
	// （对齐 Python 原样透传 McpToolResult），ToolMsg 文本走 render_for_llm
	resultValue, content := unwrapMCPResult(result)
	toolMsg := llmschema.NewToolMessage(toolCall.ID, content)
	return agentschema.ExecuteResult{Result: resultValue, ToolMsg: toolMsg}, nil
}

// executeWorkflow 执行 Workflow 类型能力。
// Python: AbilityManager._execute_single_tool_call (workflow 分支 L760-775)
// Python: AbilityManager._run_workflow (L690-726)
// 完整步骤：
//  1. 获取 WorkflowCard（L761-762）
//  2. 从 ResourceManager 获取 workflow 实例（L763-764）
//  3. 创建 workflow session（L707）
//  4. 创建隔离 context（L708-712）
//  5. 通过 Runner.RunWorkflow 执行（L713-718）
//  6. 检测 INPUT_REQUIRED 中断（L719-723）
//  7. 正常完成 — 提取 result（L725）
//  8. 构建 ToolMessage（L726）
func (am *AbilityManager) executeWorkflow(
	ctx context.Context,
	toolCall *llmschema.ToolCall,
	toolName string,
	toolArgs any, // Python inputs: Any——正常轮为解析后的 map，恢复轮为 InteractiveInput 对象（D-26-5 对象旁路）
	sess sessioninterfaces.SessionFacade,
	tag string,
) (agentschema.ExecuteResult, error) {
	// 步骤 1：获取 WorkflowCard（对齐 Python L761-762）
	wfCard := am.workflows[toolName]
	wfID := wfCard.ID
	if wfID == "" {
		wfID = wfCard.Name
	}

	// 步骤 2：从 ResourceManager 获取 workflow 实例（对齐 Python L763-764）
	var opts []resourcesmanager.ResourceOption
	if tag != "" {
		opts = append(opts, resourcesmanager.WithTag(resourcesmanager.Tag(tag)))
	}

	if am.resourceMgr == nil {
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityNotFound,
			toolCall.ID,
			"工作流实例未找到: "+wfID,
			exception.WithParam("tool_name", toolName),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	wfs, err := am.resourceMgr.GetWorkflow(ctx, []string{wfID}, opts...)
	if err != nil || len(wfs) == 0 {
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityNotFound,
			toolCall.ID,
			"工作流实例未找到: "+wfID,
			exception.WithParam("tool_name", toolName),
			exception.WithCause(err),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	wf := wfs[0]

	// 步骤 3：创建 workflow session（对齐 Python L707: workflow_session = session.create_workflow_session()）
	// Python create_workflow_session 仅内部 AgentSession 持有（internal/agent.py:74）；
	// Go 补 NodeSessionFacade 桥接（偏差 D-26-7）：react-in-workflow 场景 react agent
	// 的会话面是 workflow 节点会话，按同语义建 WorkflowSession（session_id 对齐、
	// workflow_id 取节点所属 workflow）——8.26 层 2 中断桥 e2e 实证缺口。
	var workflowSess *session.WorkflowSession
	if sess != nil {
		if agentSess, ok := sess.(*session.Session); ok {
			workflowSess = agentSess.CreateWorkflowSession()
		} else if nodeSess, ok := sess.(interface{ GetWorkflowID() string }); ok {
			// NodeSessionFacade 面（GetWorkflowID，Python session.workflow_id() 同语义）
			workflowSess = session.NewWorkflowSessionFacade(nodeSess.GetWorkflowID(), sess.GetSessionID(), nil)
		}
	}

	// 步骤 4：创建隔离 context（对齐 Python L708-712: workflow_context = context_engine.create_context(...)）
	var wfCtx any
	if am.contextEngine != nil && sess != nil {
		wfCtx, _ = am.contextEngine.CreateContext(ctx, wfID, sess)
	}

	// 步骤 5：通过 Runner.RunWorkflow 执行（对齐 Python L713-718: workflow_output = await Runner.run_workflow(...)）
	result, err := runner.RunWorkflow(ctx, runner.ByWorkflow(wf), toolArgs, workflowSess, wfCtx, nil)
	if err != nil {
		logger.Error(logComponent).
			Str("workflow_name", toolName).
			Err(err).
			Msg("workflow execution error")
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityExecutionError,
			toolCall.ID,
			"工作流执行错误: "+err.Error(),
			exception.WithParam("tool_name", toolName),
			exception.WithCause(err),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	// 步骤 6：检测 INPUT_REQUIRED 中断（对齐 Python L719-723: if WorkflowOutput.state == INPUT_REQUIRED → return (WorkflowOutput, None)）
	if wfOut, ok := result.(*workflowbase.WorkflowOutput); ok && wfOut.State == workflowbase.WorkflowExecutionStateInputRequired {
		return agentschema.ExecuteResult{Result: wfOut, ToolMsg: nil}, nil
	}

	// 步骤 7：正常完成 — 提取 result（对齐 Python L725: result = workflow_output.result）
	actualResult := result
	if wfOut, ok := result.(*workflowbase.WorkflowOutput); ok {
		actualResult = wfOut.Result
	}

	// 步骤 8：构建 ToolMessage（对齐 Python L726: ToolMessage(content=str(result))）
	content := BuildToolMessageContent(actualResult)
	toolMsg := llmschema.NewToolMessage(toolCall.ID, content)
	return agentschema.ExecuteResult{Result: actualResult, ToolMsg: toolMsg}, nil
}

// executeAgent 执行 Agent 类型能力。
// Python: AbilityManager._execute_single_tool_call (agent 分支 L776-807)
// 完整步骤：
//  1. 获取 AgentCard（L777-778）
//  2. 解析 agent_id（L779）
//  3. 从 ResourceManager 获取 agent 实例（L780-781）
//  4. 构造子会话 ID（L788）
//  5. 注入 conversation_id（L789）
//  6. 创建子会话（L791-794）
//  7. 传播 auto_confirm（L796-798）
//  8. 通过 Runner.RunAgent 执行（L800）
//  9. 构建 ToolMessage（L834-838）
func (am *AbilityManager) executeAgent(
	ctx context.Context,
	toolCall *llmschema.ToolCall,
	toolName string,
	toolArgs map[string]any,
	sess sessioninterfaces.SessionFacade,
	tag string,
) (agentschema.ExecuteResult, error) {
	// 步骤 1：获取 AgentCard（对齐 Python L777-778）
	agentCard := am.agents[toolName]

	// 步骤 2：解析 agent_id（对齐 Python L779）
	agentID := agentCard.ID
	if agentID == "" {
		agentID = agentCard.Name
	}

	// 步骤 3：从 ResourceManager 获取 agent 实例（对齐 Python L780-781）
	var opts []resourcesmanager.ResourceOption
	if tag != "" {
		opts = append(opts, resourcesmanager.WithTag(resourcesmanager.Tag(tag)))
	}

	if am.resourceMgr == nil {
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityNotFound,
			toolCall.ID,
			"Agent 实例未找到: "+agentID,
			exception.WithParam("tool_name", toolName),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	ags, err := am.resourceMgr.GetAgent(ctx, []string{agentID}, opts...)
	if err != nil || len(ags) == 0 {
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityNotFound,
			toolCall.ID,
			"Agent 实例未找到: "+agentID,
			exception.WithParam("tool_name", toolName),
			exception.WithCause(err),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	ag := ags[0]

	// 委派归属：本次子 agent 调用的用量要归到父调用链上。
	// Python: ability_manager.py L1659-1667（bind_usage_delegation(build_usage_delegation_attribution(...))）
	parentSessionID := ""
	if sess != nil {
		parentSessionID = sess.GetSessionID()
	}
	parentInvocationID := rail.CurrentUsageInvocationID(ctx)
	ctx = rail.BindUsageDelegation(ctx, rail.BuildUsageDelegationAttribution(
		ctx, agentID, parentSessionID, toolCall.ID, nil, parentInvocationID))

	// 步骤 4-7：子会话生命周期（仅当 sess 非 nil 时执行）
	var childSession *session.Session
	if sess != nil {
		// 步骤 4：构造子会话 ID（对齐 Python L788: child_session_id = f"{session.id}:{tool_call.id}"）
		childSessionID := fmt.Sprintf("%s:%s", sess.GetSessionID(), toolCall.ID)

		// 步骤 5：注入 conversation_id（对齐 Python L789: tool_args["conversation_id"] = child_session_id）
		toolArgs["conversation_id"] = childSessionID

		// 步骤 6：创建子会话（对齐 Python L791-794: child_session = create_agent_session(session_id=..., card=agent.card)）
		childSession = session.CreateAgentSession(childSessionID, ag.Card(), nil)

		// 步骤 7：传播 auto_confirm（对齐 Python L796-798）
		autoConfirmVal, _ := sess.GetState(InterruptAutoConfirmKey)
		if autoConfirmVal != nil {
			childSession.UpdateState(map[string]any{InterruptAutoConfirmKey.String(): autoConfirmVal})
		}
	} else {
		// sess 为 nil 时仍需创建子会话（对齐 Python: _prepare_agent 始终创建 session）
		childSession = session.CreateAgentSession(toolCall.ID, ag.Card(), nil)
	}

	// 步骤 8：通过 Runner.RunAgent 执行（对齐 Python L800: result = await Runner.run_agent(agent, inputs, session=child_session)）
	result, err := runner.RunAgent(ctx, runner.ByAgent(ag), toolArgs, runner.BySession(childSession), nil, nil)
	if err != nil {
		logger.Error(logComponent).
			Str("agent_name", toolName).
			Err(err).
			Msg("Agent execution error")
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityExecutionError,
			toolCall.ID,
			"Agent 执行错误: "+err.Error(),
			exception.WithParam("tool_name", toolName),
			exception.WithCause(err),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	// 步骤 9：构建 ToolMessage（对齐 Python L834-838）
	content := BuildToolMessageContent(result)
	toolMsg := llmschema.NewToolMessage(toolCall.ID, content)
	return agentschema.ExecuteResult{Result: result, ToolMsg: toolMsg}, nil
}

// executeFallbackTool 兜底：从 ResourceManager 按 name 获取 Tool。
func (am *AbilityManager) executeFallbackTool(
	ctx context.Context,
	toolCall *llmschema.ToolCall,
	toolName string,
	toolArgs map[string]any,
	sess sessioninterfaces.SessionFacade,
	tag string,
) (agentschema.ExecuteResult, error) {
	var opts []resourcesmanager.ResourceOption
	if tag != "" {
		opts = append(opts, resourcesmanager.WithTag(resourcesmanager.Tag(tag)))
	}

	if am.resourceMgr == nil {
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityNotFound,
			toolCall.ID,
			"能力未找到: "+toolName,
			exception.WithParam("ability_name", toolName),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	tools, err := am.resourceMgr.GetTool([]string{toolName}, opts...)
	if err != nil || len(tools) == 0 {
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityNotFound,
			toolCall.ID,
			"能力未找到: "+toolName,
			exception.WithParam("ability_name", toolName),
			exception.WithCause(err),
		)
		return agentschema.ExecuteResult{}, execErr
	}
	t := tools[0]

	// 用 LifecycleTool 包装，使 fallback 路径走完整回调链
	// （emit_before → TransformIO → STARTED → [执行] → FINISHED → TransformIO → emit_after）
	// Python: _ToolMeta.__call__ 中的自动生命周期注入
	lt := tool.NewLifecycleTool(t)
	// 回退路径同样受外层调用预算约束（按工具自身卡片解析）。
	// Python: ability_manager.py:1901-1907 使用 tool.card 走同一套策略
	callTimeout := resolveInvocationTimeout(lt, toolArgs, effectiveCallTimeout(resolveCallTimeout(t.Card())))
	invokeCtx, cancelInvoke := context.WithTimeout(ctx, time.Duration(callTimeout*float64(time.Second)))
	defer cancelInvoke()

	// 与注册路径一致：独立 goroutine + select 期限，让无视 ctx 的工具也能到点返回
	type fallbackOutcome struct {
		result map[string]any
		err    error
	}
	outcomeCh := make(chan fallbackOutcome, 1)
	go func() {
		// 同注册路径：panic 只能在 goroutine 内 recover
		defer func() {
			if rec := recover(); rec != nil {
				outcomeCh <- fallbackOutcome{err: panicToError(rec)}
			}
		}()
		r, invokeErr := lt.Invoke(invokeCtx, toolArgs, tool.WithToolSession(sess))
		outcomeCh <- fallbackOutcome{result: r, err: invokeErr}
	}()

	var result map[string]any
	var invokeErr error
	select {
	case outcome := <-outcomeCh:
		result, invokeErr = outcome.result, outcome.err
	case <-invokeCtx.Done():
		invokeErr = invokeCtx.Err()
	}
	if invokeErr != nil {
		// 扩展：tool 本身返回 ToolInterruptException → 直接透传
		var tie *agentschema.ToolInterruptException
		if errors.As(invokeErr, &tie) {
			return agentschema.ExecuteResult{}, tie
		}
		if errors.Is(invokeCtx.Err(), context.DeadlineExceeded) {
			logger.Warn(logComponent).
				Str("tool_name", toolName).
				Float64("call_timeout", callTimeout).
				Msg("tool invocation timed out")
			return agentschema.ExecuteResult{}, NewAbilityExecutionError(
				exception.StatusToolLocalFunctionExecutionError,
				toolCall.ID,
				fmt.Sprintf("Tool '%s' timed out after %vs", toolName, callTimeout),
				exception.WithParam("tool_name", toolName),
			)
		}
		logger.Error(logComponent).
			Str("tool_name", toolName).
			Err(invokeErr).
			Msg("tool execution error")
		execErr := NewAbilityExecutionError(
			exception.StatusAbilityExecutionError,
			toolCall.ID,
			"工具执行错误: "+invokeErr.Error(),
			exception.WithParam("tool_name", toolName),
			exception.WithCause(invokeErr),
		)
		return agentschema.ExecuteResult{}, execErr
	}

	resultValue, content := unwrapMCPResult(result)
	toolMsg := llmschema.NewToolMessage(toolCall.ID, content)
	return agentschema.ExecuteResult{Result: resultValue, ToolMsg: toolMsg}, nil
}

// prioritizePaidSearch 当 paid_search 和 free_search 同时存在时，
// 确保 paid_search 排在 free_search 前面。
func prioritizePaidSearch(items []toolItem) []toolItem {
	if len(items) == 0 {
		return items
	}
	var paidIdx, freeIdx = -1, -1
	for i, item := range items {
		if item.name == "paid_search" {
			paidIdx = i
		}
		if item.name == "free_search" {
			freeIdx = i
		}
	}
	if paidIdx < 0 || freeIdx < 0 || paidIdx < freeIdx {
		return items
	}
	// paid 在 free 后面，将 paid 移到 free 前面
	reordered := make([]toolItem, len(items))
	copy(reordered, items)
	paidItem := reordered[paidIdx]
	// 移除 paid
	reordered = append(reordered[:paidIdx], reordered[paidIdx+1:]...)
	// 找到 free 的新位置（因为移除了一个元素）
	newFreeIdx := freeIdx
	if paidIdx < freeIdx {
		newFreeIdx--
	}
	// 插入 paid 到 free 之前
	reordered = append(reordered[:newFreeIdx], append([]toolItem{paidItem}, reordered[newFreeIdx:]...)...)
	return reordered
}

// isToolInMcpServer 判断工具 ID 是否属于某个 MCP 服务器。
func (am *AbilityManager) isToolInMcpServer(toolID string) bool {
	for _, mcpServer := range am.mcpServers {
		if strings.HasPrefix(toolID, mcpServer.ServerID+".") {
			return true
		}
	}
	return false
}

// ──────────────────────────── 客户端工具（client tool）执行链 ────────────────────────────

// isClientToolCard 判定该工具卡对应的调用是否由客户端执行。
// Python: ability_manager.py:1374 is_client_tool(self._tools.get(tool_call.name))
// （foundation/tool/client.py:198-200 is_client_tool：card.execution == "client"）
func (am *AbilityManager) isClientToolCard(toolName string) bool {
	am.mu.RLock()
	card := am.tools[toolName]
	am.mu.RUnlock()
	return card != nil && tool.IsClientTool(card)
}

// clientToolOf 从 ResourceManager 取该卡背后的 ClientTool 实例。
// Python: ability_manager.py:1514-1521 _client_tool(card, tag)
// —— Runner.resource_mgr.get_tool(tool_id=card.id or card.name, tag=tag)，
// 非 ClientTool 实例（仅 card 声明）返回 None。
func (am *AbilityManager) clientToolOf(card *tool.ToolCard, tag string) *tool.ClientTool {
	toolID := card.ID
	if toolID == "" {
		toolID = card.Name
	}
	var opts []resourcesmanager.ResourceOption
	if tag != "" {
		opts = append(opts, resourcesmanager.WithTag(tag))
	}
	resources, err := am.resourceMgr.GetTool([]string{toolID}, opts...)
	if err != nil || len(resources) == 0 {
		return nil
	}
	if clientTool, ok := resources[0].(*tool.ClientTool); ok {
		return clientTool
	}
	return nil
}

// clientAnswer 读取恢复输入中归属本调用的客户端工具答案。
// Python: ability_manager.py:1524-1526 _client_answer(ctx, tool_call)
// —— ctx.extra[RESUME_INTERRUPT_ANSWERS_KEY][tool_call.id][CLIENT_TOOL_INTERRUPT_OWNER]
func (am *AbilityManager) clientAnswer(
	cbc *interfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
) *agentschema.InterruptAnswer {
	raw, ok := cbc.GetExtra(agentschema.ResumeInterruptAnswersKey)
	if !ok {
		return nil
	}
	// 归属表读取走 interrupt 包的导出查找（CallAnswers 是 interrupt 包具名类型，
	// 跨包断言必须用同名类型；经导出函数避免 ability 直接依赖其类型面）
	return interruptpkg.FindCallAnswer(raw, toolCall.ID, agentschema.ClientToolInterruptOwner)
}

// pauseClientToolCall 以 client_tool 中断挂起客户端工具调用，携带最终参数。
// 参数与卡片 input_params 不匹配 → 工具错误（注明 JSON 路径），客户端永远
// 只收到合法输入；build_request 抛 ClientToolUnavailable → 该工具错误结束，
// 不接触客户端（经返回值表达）；正常路径以 panic(AbortError) 传播中断。
// 返回非 nil 表示"不可用即结束"的正常结果；panic 即挂起。
// Python: ability_manager.py:1392-1457 _pause_client_tool_call(ctx, tool_call, session, tag)
func (am *AbilityManager) pauseClientToolCall(toolCall *llmschema.ToolCall, tag string) *agentschema.ExecuteResult {
	toolCallID := toolCallIDOf(toolCall)

	// 解析参数（含 JSON 修复）。
	// Python: _parse_tool_arguments_with_repair → ValueError → execution error
	arguments, parseErr := ParseToolArguments(toolCall.Arguments)
	if parseErr != nil {
		logger.Error(logComponent).
			Str("tool_name", toolCall.Name).
			Str("tool_call_id", toolCallID).
			Err(parseErr).
			Msg("client tool received malformed parameters")
		panic(cb.NewAbortError(parseErr.Error(), NewAbilityExecutionError(
			exception.StatusAbilityMalformedArguments,
			toolCallID,
			parseErr.Error(),
			exception.WithParam("tool_name", toolCall.Name),
		)))
	}
	if arguments == nil {
		arguments = map[string]any{}
	}

	am.mu.RLock()
	card := am.tools[toolCall.Name]
	am.mu.RUnlock()
	if card == nil {
		msg := fmt.Sprintf("client tool '%s' is not registered", toolCall.Name)
		logger.Error(logComponent).
			Str("tool_name", toolCall.Name).
			Str("tool_call_id", toolCallID).
			Msg("client tool card missing")
		panic(cb.NewAbortError(msg, NewAbilityExecutionError(
			exception.StatusAbilityNotFound, toolCallID, msg,
			exception.WithParam("tool_name", toolCall.Name),
		)))
	}

	// schema 校验：参数必须匹配卡片 input_params，失败注明 JSON 路径，
	// 客户端只收到合法输入。
	// Python: L1416-1428 jsonschema.validate(arguments, schema) → ValidationError →
	// f"Client tool '{name}' arguments are invalid at {exc.json_path}: {exc.message}"
	if schemaErr := validateClientToolArguments(arguments, card.InputParams); schemaErr != nil {
		logger.Error(logComponent).
			Str("tool_name", toolCall.Name).
			Str("tool_call_id", toolCallID).
			Err(schemaErr).
			Msg("client tool arguments failed schema validation")
		panic(cb.NewAbortError(schemaErr.Error(), NewAbilityExecutionError(
			exception.StatusAbilityMalformedArguments, toolCallID, schemaErr.Error(),
			exception.WithParam("tool_name", toolCall.Name),
		)))
	}

	// build_request：客户端执行说明；ClientToolUnavailable → 工具错误结束，不挂起。
	// Python: L1502-1515 client_tool = self._client_tool(card, tag) →
	// client_request = await client_tool.build_request(arguments, context)
	// except ClientToolUnavailable → logger.info + client_tool_unavailable_output
	clientRequest := map[string]any{}
	clientTool := am.clientToolOf(card, tag)
	if clientTool != nil {
		built, buildErr := clientTool.BuildRequest(arguments, &tool.ClientToolContext{
			ToolCall: toolCall,
		})
		var unavailable *tool.ClientToolUnavailable
		if buildErr != nil && errors.As(buildErr, &unavailable) {
			logger.Info(logComponent).
				Str("event_type", "client_tool_unavailable").
				Str("tool_name", toolCall.Name).
				Str("tool_call_id", toolCallID).
				Str("reason", unavailable.Message).
				Msg("client tool not sent to the client")
			output := tool.ClientToolUnavailableOutput(unavailable)
			body, _ := json.Marshal(output)
			// Python：直接 return (output, ToolMessage(content=...))，不抛中断。
			return &agentschema.ExecuteResult{
				Result:  output,
				ToolMsg: llmschema.NewToolMessage(toolCallID, string(body)),
			}
		}
		if buildErr != nil {
			logger.Error(logComponent).
				Str("tool_name", toolCall.Name).
				Str("tool_call_id", toolCallID).
				Err(buildErr).
				Msg("client tool build_request failed")
			panic(cb.NewAbortError(buildErr.Error(), NewAbilityExecutionError(
				exception.StatusAbilityExecutionError, toolCallID, buildErr.Error(),
				exception.WithParam("tool_name", toolCall.Name),
			)))
		}
		clientRequest = built
	}

	// 挂起：抛 client_tool 中断（携带最终参数与 client_request）。
	// Python: L1494-1503 raise ToolInterruptException(request=ClientToolRequest(...), tool_call=tool_call)
	request := agentschema.NewClientToolRequest(toolCall.Name, arguments, clientRequest)
	exc := &agentschema.ToolInterruptException{
		Request:  request,
		ToolCall: toolCall,
	}
	panic(cb.NewAbortError(fmt.Sprintf("工具执行已中断: %s", toolCall.Name), exc))
}

// finishClientToolCallRailed 完成（恢复的）客户端工具调用。
// Python: ability_manager.py:1459-1521 _finish_client_tool_call，装饰器
// @rail(after=AgentCallbackEvent.AFTER_TOOL_CALL)：before rails 已在挂起时
// 跑过、不再重跑；after 钩子照常看到结果。
func (am *AbilityManager) finishClientToolCallRailed(
	ctx context.Context,
	cbc *interfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
	sess sessioninterfaces.SessionFacade,
	tag string,
) (res agentschema.ExecuteResult) {
	// after-only rail 包装（Python @rail(after=...)）。
	executor := rail.NewRailExecutor(
		interfaces.AgentCallbackEvent(""),
		interfaces.CallbackAfterToolCall,
		interfaces.AgentCallbackEvent(""),
	)
	_ = executor.Execute(ctx, cbc, func() error {
		res = am.finishClientToolCall(cbc, toolCall, tag)
		return nil
	})
	return res
}

// finishClientToolCall 完成客户端工具调用的核心逻辑。
// Python: ability_manager.py:1469-1520（_finish_client_tool_call 函数体）
func (am *AbilityManager) finishClientToolCall(
	cbc *interfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
	tag string,
) agentschema.ExecuteResult {
	toolCallID := toolCallIDOf(toolCall)

	// 读答案：未指定中断的纯文本 → CANCELLED；否则按 ClientToolResult 归一。
	// Python: answer = self._client_answer(ctx, tool_call)
	// unaddressed → ClientToolResult(status=CANCELLED, content=f"The user sent a message instead: {answer.value}")
	// else → ClientToolResult.coerce(answer.value)
	answer := am.clientAnswer(cbc, toolCall)
	var result *tool.ClientToolResult
	if answer == nil || answer.Unaddressed {
		value := any("")
		if answer != nil {
			value = answer.Value
		}
		result = tool.NewClientToolResult(tool.ClientToolStatusCancelled,
			fmt.Sprintf("The user sent a message instead: %v", value), false, nil)
	} else {
		result = tool.CoerceClientToolResult(answer.Value)
	}

	// complete：ClientTool 实例 → complete 钩子；仅 card 声明 → 默认输出。
	// Python: L1487-1497 client_tool = self._client_tool(...) →
	// raw_output = complete(request.arguments, result, context) →
	// output = as_client_tool_output(raw_output, result, tool_name=...)
	// else → output = default_client_output(result, tool_name=...)
	//
	// 偏差登记：Python 取 answer.request.arguments（ClientToolRequest 的最终
	// 参数）；Go 的 InterruptAnswer.Request 只保留基类字段，而恢复 toolCall 是
	// 挂起时回写最终参数的深拷贝（pause 内 toolCall.Arguments = 最终参数），
	// 二者等值，故从 toolCall 解析。
	am.mu.RLock()
	card := am.tools[toolCall.Name]
	am.mu.RUnlock()
	output := tool.DefaultClientOutput(result, toolCall.Name)
	if card != nil {
		if clientTool := am.clientToolOf(card, tag); clientTool != nil {
			arguments, _ := ParseToolArguments(toolCall.Arguments)
			if arguments == nil {
				arguments = map[string]any{}
			}
			raw, err := clientTool.Complete(arguments, result, &tool.ClientToolContext{
				ToolCall: toolCall,
			})
			if err != nil {
				logger.Error(logComponent).
					Str("tool_name", toolCall.Name).
					Str("tool_call_id", toolCallID).
					Err(err).
					Msg("client tool complete hook failed")
				output = tool.DefaultClientOutput(result, toolCall.Name)
			} else {
				output = tool.AsClientToolOutput(raw, result, toolCall.Name)
			}
		}
	}

	// content = self._render_tool_result(client_tool, ...) / render_tool_output(output)
	// （两者最终都走 base.py:59-75 render_tool_output 的默认规则）
	content := renderClientToolOutput(output)

	// Python: logger.info("Client tool '%s' (%s) finished: status=%s", ...)
	logger.Info(logComponent).
		Str("tool_name", toolCall.Name).
		Str("tool_call_id", toolCallID).
		Str("status", string(result.Status)).
		Msg("client tool finished")

	toolMsg := llmschema.NewToolMessage(toolCallID, content)
	// Python: ctx.inputs.tool_result = output; ctx.inputs.tool_msg = tool_msg
	if inputs, ok := cbc.Inputs().(*interfaces.ToolCallInputs); ok {
		inputs.ToolResult = output
		inputs.ToolMsg = toolMsg
	}
	return agentschema.ExecuteResult{Result: output, ToolMsg: toolMsg}
}

// validateClientToolArguments 校验客户端工具参数与卡片 input_params 匹配。
// input_params 为空（无约束）视为通过；失败错误含校验详情。
// Python: jsonschema.validate(arguments, schema) 的 ValidationError 语义
// 用 santhosh-tekuri/jsonschema/v6 等价实现（schema 由 ToJSONSchemaMap 生成）。
func validateClientToolArguments(arguments map[string]any, inputParams []*schema.Param) error {
	if len(inputParams) == 0 {
		return nil
	}
	schemaMap := schema.ToJSONSchemaMap(inputParams)
	doc, err := jsonschemaV6.UnmarshalJSON(strings.NewReader(mustJSON(schemaMap)))
	if err != nil {
		return fmt.Errorf("client tool input_params schema invalid: %w", err)
	}
	compiler := jsonschemaV6.NewCompiler()
	if err := compiler.AddResource("client_tool_input.json", doc); err != nil {
		return fmt.Errorf("client tool input_params schema invalid: %w", err)
	}
	compiled, err := compiler.Compile("client_tool_input.json")
	if err != nil {
		return fmt.Errorf("client tool input_params schema invalid: %w", err)
	}
	if err := compiled.Validate(arguments); err != nil {
		return fmt.Errorf("client tool arguments are invalid: %w", err)
	}
	return nil
}

// mustJSON map → JSON 字符串（失败返回 "{}"）。
func mustJSON(value any) string {
	body, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(body)
}

// renderClientToolOutput 按默认规则渲染客户端工具输出为 model-facing 文本。
// 成功渲染 data["content"]；失败渲染 error（空则回退 payload 文本）；渲染为空
// 时给占位文案，模型永远收不到空白工具结果。
// Python: foundation/tool/base.py:59-75 render_tool_output（EMPTY_SUCCESS_TEXT/
// EMPTY_FAILURE_TEXT 常量见 base.py）
func renderClientToolOutput(output map[string]any) string {
	success, _ := output["success"].(bool)
	data, _ := output["data"].(map[string]any)
	if success {
		if text := payloadTextOf(data, "content"); text != "" {
			return text
		}
		return "(empty result)"
	}
	if errText, _ := output["error"].(string); errText != "" {
		return errText
	}
	if text := payloadTextOf(data, "content"); text != "" {
		return text
	}
	return "(empty failure)"
}

// payloadTextOf 从输出 data 中取字符串字段。
func payloadTextOf(data map[string]any, key string) string {
	if data == nil {
		return ""
	}
	text, _ := data[key].(string)
	return text
}
