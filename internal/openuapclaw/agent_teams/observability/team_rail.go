package observability

// team_rail.go 团队可观测性轨：把 agentteam.* 身份块叠加到成员即将打开的 agent span，
// 并把 leader 轮次结果回填 team root span 输出。
// Python: agent_teams/observability/rail.py（TeamObservabilityRail，227 行），一模块一文件。
// priority=12（高于 agent rail 的 10：先 park 装饰，agent rail 开 span 时应用；
// 输出回填只触碰 team root，不触碰 agent span，在 agent rail 关闭 agent span
// 之前执行无害）。
// 装饰载体：本包自有类型经 ctx.extra 传递，agent rail 的 CollectDecoration 按鸭子
// 接口识别（跨包装别不可行：harness/observability 反向依赖本包，无法 import 其类型）。

import (
	"context"
	"encoding/json"
	"fmt"

	"go.opentelemetry.io/otel/attribute"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TeamObservabilityRail 团队身份轨（装饰 park + leader 输出回填）。
// Python: TeamObservabilityRail（rail.py:61-227）。
type TeamObservabilityRail struct {
	rails.DeepAgentRail
}

// teamSpanDecoration 团队身份装饰载体（跨包鸭子接口传递）。
type teamSpanDecoration struct {
	attributes          []attribute.KeyValue
	inputAttributeKeys  []string
	outputAttributeKeys []string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// teamRailLogComponent 日志组件（团队观测面）。Python: team_logger。
	teamRailLogComponent = logger.ComponentAgentServer
	// decorationCtxKeyDecoration 与 harness/observability decorationCtxKeyDecoration
	// 同字面值（跨包常量为私有，此处复刻；漂移会在 collect 断言处立刻暴露）。
	decorationCtxKeyDecoration = "_otel_agent_span_decoration"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// MaybeTeamObservabilityRail 观测层初始化时返回团队轨，否则 nil。
// Python: maybe_team_observability_rail（rail.py:217-224）。
func MaybeTeamObservabilityRail() *TeamObservabilityRail {
	if !IsInitialized() {
		return nil
	}
	return &TeamObservabilityRail{}
}

// teamOutputString 任意值 → 稳定文本：string 直通，其余 JSON 序列化，
// 失败退回 %v（Python: str(output) 的稳定化等价物；str(dict) 保插入序而
// Go map 无序，故取 JSON）。
func teamOutputString(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(b)
}

// CallbackPriorityFor priority=12（Python: priority=12，高于 agent rail 先执行）。
func (r *TeamObservabilityRail) CallbackPriorityFor(event agentinterfaces.AgentCallbackEvent) int {
	return 12
}

// GetCallbacks 提取钩子映射（对齐 Python 类方法表：before_task_iteration /
// before_invoke / after_task_iteration 三个钩子）。
func (r *TeamObservabilityRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	return map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc{
		agentinterfaces.CallbackBeforeTaskIteration: func(ctx context.Context, railCtx any) error {
			return r.BeforeTaskIteration(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
		},
		agentinterfaces.CallbackBeforeInvoke: func(ctx context.Context, railCtx any) error {
			return r.BeforeInvoke(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
		},
		agentinterfaces.CallbackAfterTaskIteration: func(ctx context.Context, railCtx any) error {
			return r.AfterTaskIteration(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
		},
	}
}

// BeforeTaskIteration 构造身份装饰并 park。Python: before_task_iteration（rail.py:70-74）。
func (r *TeamObservabilityRail) BeforeTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	defer recoverTeamRail("before_task_iteration")
	BuildTeamSpanDecoration(cbc).Park(cbc)
	return nil
}

// BeforeInvoke 同 before_task_iteration（覆盖单轮路径的成员）。
// Python: before_invoke（rail.py:76-80）。
func (r *TeamObservabilityRail) BeforeInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	defer recoverTeamRail("before_invoke")
	BuildTeamSpanDecoration(cbc).Park(cbc)
	return nil
}

// AfterTaskIteration 仅 leader：本轮结果回填 team root 的输出属性（脱敏后）。
// teammate 的轮次输出留在其 agent span 上，不上 team root。
// Python: after_task_iteration（rail.py:82-114）。
func (r *TeamObservabilityRail) AfterTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	defer recoverTeamRail("after_task_iteration")
	identity := memberIdentity(cbc.Agent())
	if identity == nil || identity.Role != "leader" || identity.TeamName == "" {
		return nil
	}
	var output any
	if inputs, ok := cbc.Inputs().(*agentinterfaces.TaskIterationInputs); ok {
		output = inputs.Result
	}
	if output == nil {
		return nil
	}
	teamSpan := GetTeamSpan(identity.TeamName)
	if teamSpan == nil || !teamSpan.IsRecording() {
		return nil
	}
	config := GetConfig()
	// output 为 any（TaskIterationInputs.Result）：Go %v 对 map 输出键序随机，
	// 相同输入会产出不同 trace 属性文本——改用 JSON 序列化（同仓
	// SerializeAbilityValue 的 string 直通 / json.Marshal / %v 兜底三段式，
	// harness/observability/rail.go:360；因 run_span→obs 反向依赖不可直接
	// 复用，本包内同形实现）。
	outputStr := teamOutputString(output)
	redacted := outputStr
	if config != nil {
		redacted = RedactCompletion(outputStr, config)
	}
	teamSpan.SetAttributes(attribute.String(UCSpanOutput, redacted))
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// BuildTeamSpanDecoration 构造 agentteam.* 身份块（agent_id/member_name/role/
// team_id/conversation_id/turn）。Python: _build_decoration（rail.py:169-225）。
func BuildTeamSpanDecoration(cbc *agentinterfaces.AgentCallbackContext) *teamSpanDecoration {
	agent := cbc.Agent()
	memberName := resolveMemberName(agent)
	identity := memberIdentity(agent)
	teamName := ""
	role := ""
	if identity != nil {
		teamName = identity.TeamName
		role = identity.Role
	}

	attrs := make([]attribute.KeyValue, 0, 8)
	if teamName != "" && memberName != "" {
		attrs = append(attrs, attribute.String(ATAgentID, fmt.Sprintf("%s_%s", teamName, memberName)))
	} else if memberName != "" {
		attrs = append(attrs, attribute.String(ATAgentID, memberName))
	}
	if memberName != "" {
		attrs = append(attrs, attribute.String(ATMemberName, memberName))
	}
	// AT_AGENT_ROLE 取解析出的角色值，缺失回退 member_name，永不为空。
	attrs = append(attrs, attribute.String(ATAgentRole, resolveRole(role, memberName)))
	if teamName != "" {
		attrs = append(attrs, attribute.String(ATTeamID, teamName))
	}
	if sessionID := GetCurrentSessionID(); sessionID != "" {
		attrs = append(attrs, attribute.String(GenAIConversationID, sessionID))
	}
	attrs = append(attrs, memberTurnAttributes(identity)...)

	return &teamSpanDecoration{
		attributes:          attrs,
		inputAttributeKeys:  []string{UCSpanInput},
		outputAttributeKeys: []string{UCSpanOutput},
	}
}

// memberTurnAttributes 成员轮次身份（uapclaw.turn.id/number；team root 不陈述
// turn，每个成员轮陈述自己的）。Python: _member_turn_attributes（rail.py:141-167）。
func memberTurnAttributes(identity *hinterfaces.TeamIdentity) []attribute.KeyValue {
	if identity == nil || identity.TurnProvider == nil {
		return nil
	}
	turnID, turnNumber := identity.TurnProvider()
	if turnID == "" && turnNumber == 0 {
		return nil
	}
	attrs := make([]attribute.KeyValue, 0, 2)
	if turnID != "" {
		attrs = append(attrs, attribute.String(UCTurnID, turnID))
	}
	if turnNumber != 0 {
		attrs = append(attrs, attribute.Int(UCTurnNumber, turnNumber))
	}
	return attrs
}

// memberIdentity 鸭子式取 agent 上的 TeamIdentity（Python getattr(agent, "role")/
// "team_name"/"turn" 的 Go 等价；spec 偏差 D-2 显式结构）。
func memberIdentity(agent agentinterfaces.BaseAgent) *hinterfaces.TeamIdentity {
	if agent == nil {
		return nil
	}
	if m, ok := agent.(interface {
		TeamIdentity() *hinterfaces.TeamIdentity
	}); ok {
		return m.TeamIdentity()
	}
	return nil
}

// resolveRole 角色解析（Python _resolve_role rail.py:116-140）：TeamIdentity.Role
// 直读（偏差 D-2），缺失回退空（调用方以 member_name 兜底）。
func resolveRole(role, memberName string) string {
	if role != "" {
		return role
	}
	return memberName
}

// resolveMemberName 与 agent rail 同源的成员名解析（Python 共享
// AgentObservabilityRail.resolve_agent_name；Go 侧 harness/observability 反向依赖
// 本包，无法复用，鸭子链逐字复刻，漂移由 spec 登记看护）。
func resolveMemberName(agent agentinterfaces.BaseAgent) string {
	if agent == nil {
		return ""
	}
	if m, ok := agent.(interface{ GetMemberName() string }); ok {
		if name := m.GetMemberName(); name != "" {
			return name
		}
	}
	if m, ok := agent.(interface {
		GetBuildContext() interface{ GetMemberName() string }
	}); ok {
		if bc := m.GetBuildContext(); bc != nil {
			if name := bc.GetMemberName(); name != "" {
				return name
			}
		}
	}
	card := agent.Card()
	if card != nil && card.Name != "" {
		return card.Name
	}
	return ""
}

// recoverTeamRail 吞异常保护（Python try/except + team_logger.warning）。
func recoverTeamRail(method string) {
	if r := recover(); r != nil {
		logger.Error(teamRailLogComponent).
			Str("method", method).
			Msgf("otel team rail %s failed: %v", method, r)
	}
}

// ──────────────────────────── 装饰载体方法 ────────────────────────────

// Park 递交装饰（ctx.extra 键与 agent rail 侧一致）。
// Python: park（rail.py:172-174）。
func (d *teamSpanDecoration) Park(cbc *agentinterfaces.AgentCallbackContext) {
	cbc.Extra()[decorationCtxKeyDecoration] = d
}

// DecorationAttributes / DecorationInputKeys / DecorationOutputKeys
// 供 harness rail 的 CollectDecoration 鸭子识别（跨包类型别不可行，
// 见文件头说明）。
func (d *teamSpanDecoration) DecorationAttributes() []attribute.KeyValue { return d.attributes }

// DecorationInputKeys 返回需装饰的输入属性键列表。
func (d *teamSpanDecoration) DecorationInputKeys() []string { return d.inputAttributeKeys }

// DecorationOutputKeys 返回需装饰的输出属性键列表。
func (d *teamSpanDecoration) DecorationOutputKeys() []string { return d.outputAttributeKeys }
