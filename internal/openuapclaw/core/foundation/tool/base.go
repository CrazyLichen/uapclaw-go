package tool

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Tool 工具接口，所有工具类型（LocalFunction/MCPTool/RestfulApi）的统一抽象。
// Tool 接口只定义纯业务方法，生命周期回调由 LifecycleTool 包装器处理。
// Python: openjiuwen/core/foundation/tool/base.py (Tool)
type Tool interface {
	// Card 返回工具的配置卡片
	Card() *ToolCard
	// Invoke 一次性执行工具，返回完整结果。
	// 不支持 Invoke 的工具在 Invoke 方法中返回 ErrInvokeNotSupported。
	Invoke(ctx context.Context, inputs map[string]any, opts ...ToolOption) (map[string]any, error)
	// Stream 流式执行工具，逐步返回结果块。
	// 不支持 Stream 的工具返回 ErrStreamNotSupported 错误。
	Stream(ctx context.Context, inputs map[string]any, opts ...ToolOption) (<-chan StreamChunk, error)
	// GetCallTimeout 返回本次调用的外层预算（秒）。
	// 内部已有执行期限的工具可覆盖此方法，让外层调用预算等于执行预算加上
	// 有界的清理时间（例如 bash 需要多留时间 kill 进程树并排空管道）。
	// 默认实现原样返回 defaultTimeout，即沿用卡片级超时策略。
	// Python: Tool.get_call_timeout (foundation/tool/base.py:255-276)
	GetCallTimeout(inputs map[string]any, defaultTimeout float64) float64
}

// ToolCard 工具配置卡片，嵌入 BaseCard，增加输入参数定义和扩展属性。
// Python: openjiuwen/core/foundation/tool/base.py (ToolCard)
type ToolCard struct {
	schema.BaseCard
	// InputParams 输入参数定义，用于校验和生成 ToolInfo 传给 LLM
	InputParams []*schema.Param
	// Properties 扩展属性
	Properties map[string]any
	// Exposure 注册期解析的曝光策略（direct/deferred），零值等价 direct
	Exposure ToolExposure `json:"-"`
	// Execution 由谁执行工具调用："server"（默认）/ "client"。
	// "client" 表示连接的客户端执行本次调用，运行时应暂停并转成
	// client_tool 中断，客户端的应答成为工具结果。
	// Python: ToolCard.execution (ToolExecution)
	Execution string `json:"execution,omitempty"`
	// Stateless 该工具是否不持有 per-agent / per-session 状态。
	//
	// false（默认）= 有状态：由持有它的单个 agent 独占，注册时 id 会被改写为
	// "{name}_{ownerID}"，轮末 teardown 由该 agent 摘除。
	// true = 无状态（模块级单例）：在裸 id 下跨 agent 共享，teardown 不动它
	// （其他 agent 还在用）。
	//
	// Python: ToolCard.stateless（默认 False，core/foundation/tool/base.py:109-115）
	Stateless bool `json:"stateless,omitempty"`
	// ParallelSafe 是否可与同一 assistant 轮内其他工具调用并发执行。
	// 会变更共享状态或外部资源的工具应显式置 false。
	// Python: ToolCard.parallel_safe（默认 True，core/foundation/tool/base.py:101-107）。
	// Go 零值语义不同，用指针承载：nil 等价 True。
	ParallelSafe *bool `json:"parallel_safe,omitempty"`
	// Idempotent 相同输入重复调用是否无额外副作用。
	// 非幂等工具（write/shell/spawn）豁免外层调用级超时，且 resilience rail
	// 永不重试。默认 False（安全优先）：新工具须显式声明幂等。
	// Python: ToolCard.idempotent（默认 False，core/foundation/tool/base.py:118-126）
	Idempotent bool `json:"idempotent,omitempty"`
	// exposureDeclared 曝光策略是否已解析并锁定
	exposureDeclared bool
	// exposureDeclaredSet exposureDeclared 是否被显式设置过（对齐 Python bool|None）
	exposureDeclaredSet bool
}

// IsParallelSafe 返回该工具是否可与同轮其他工具调用并发执行。
// Python: is_parallel_safe（core/foundation/tool/base.py:248-250），
// nil 沿用默认 True。
func (c *ToolCard) IsParallelSafe() bool {
	return c.ParallelSafe == nil || *c.ParallelSafe
}

// ToolResource Python “Tool | ToolCard“ union 类型的具体替身，外层二选一构造。
// Python: extension_binder.py:89-109 _bind_tool 的 resource 参数类型。
// Instance 非 nil 走实例语义（ability_manager.add_ability），否则 Card 走卡片
// 语义（ability_manager.add）；两者语义差异必须保留，故不用 any 分派。
type ToolResource struct {
	// Instance 实例形态（与 Card 二选一）
	Instance Tool
	// Card 卡片形态（与 Instance 二选一）
	Card *ToolCard
}

// ToolCallOptions 工具调用的扩展选项。
// Python: Tool.invoke/Stream 中的 **kwargs 参数集合
type ToolCallOptions struct {
	// SkipNoneValue 是否跳过 None 值（LocalFunction 使用）
	SkipNoneValue bool
	// SkipInputsValidate 是否跳过输入校验（LocalFunction 使用）
	SkipInputsValidate bool
	// Timeout 超时时间，单位秒（RestfulApi 使用）
	Timeout float64
	// MaxResponseBytes 最大响应字节数（RestfulApi 使用）
	MaxResponseBytes int
	// RaiseForStatus HTTP 错误是否抛异常（RestfulApi 使用）
	RaiseForStatus bool
	// Session 会话实例（对齐 Python kwargs["session"]）
	// 历史注释"使用 any 避免循环依赖：tool → session → controller → schema → tool"
	// 已不适用——当前 session/interfaces 不依赖 foundation/tool，无循环依赖。
	Session interfaces.SessionFacade
	// CallbackContext 执行期回调上下文（对齐 Python kwargs["_tool_callback_context"]）
	CallbackContext ToolCallbackContext
}

// StreamChunk 流式执行的返回块。
// 消费者通过读取 channel 中的 StreamChunk 获取流式数据：
//   - Data 非 nil 且 Done=false：正常数据块
//   - Done=true：流正常结束
//   - Error 非 nil：流出错
type StreamChunk struct {
	// Data 本块数据
	Data map[string]any
	// Error 非 nil 表示流结束且出错
	Error error
	// Done 为 true 表示流正常结束（Data 为空）
	Done bool
}

// ToolOption 工具调用选项函数。
type ToolOption func(*ToolCallOptions)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ToolExecutionServer 由 agent 运行时调用 Tool.Invoke（默认）
	//
	// Python: ToolExecution.SERVER = "server"
	ToolExecutionServer = "server"
	// ToolExecutionClient 由连接的客户端执行调用
	//
	// Python: ToolExecution.CLIENT = "client"
	ToolExecutionClient = "client"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// _ 编译时验证 ToolCard 满足 CardInterface 接口
var _ schema.CardInterface = (*ToolCard)(nil)

// ErrStreamNotSupported 工具不支持流式调用时返回的错误
var ErrStreamNotSupported = exception.BuildError(
	exception.StatusToolStreamNotSupported,
	exception.WithParam("card", ""),
)

// ErrInvokeNotSupported 工具不支持 Invoke 调用时返回的错误。
var ErrInvokeNotSupported = exception.BuildError(
	exception.StatusToolInvokeNotSupported,
	exception.WithParam("card", ""),
)

// ──────────────────────────── 导出函数 ────────────────────────────

// IsClientTool 判定该能力卡对应的调用是否由客户端执行。
//
// Python: openjiuwen/core/foundation/tool/client.py is_client_tool(card)
//
//	card is not None and card.execution == ToolExecution.CLIENT
func IsClientTool(card *ToolCard) bool {
	return card != nil && card.Execution == ToolExecutionClient
}

// BaseCallTimeout 是 GetCallTimeout 的默认实现，供不覆盖该钩子的工具委托调用。
// 显式实现 Tool 接口的工具应在 GetCallTimeout 中委托到本函数；
// 有内部执行期限的工具（如 BashTool）改为返回自己的预算。
// Python: Tool.get_call_timeout 的基类实现（返回入参 default_timeout）
func BaseCallTimeout(_ map[string]any, defaultTimeout float64) float64 {
	return defaultTimeout
}

// WithSkipNoneValue 设置是否跳过 None 值。
func WithSkipNoneValue(skip bool) ToolOption {
	return func(o *ToolCallOptions) { o.SkipNoneValue = skip }
}

// WithSkipInputsValidate 设置是否跳过输入校验。
func WithSkipInputsValidate(skip bool) ToolOption {
	return func(o *ToolCallOptions) { o.SkipInputsValidate = skip }
}

// WithTimeout 设置超时时间（秒）。
func WithTimeout(d float64) ToolOption {
	return func(o *ToolCallOptions) { o.Timeout = d }
}

// WithMaxResponseBytes 设置最大响应字节数。
func WithMaxResponseBytes(n int) ToolOption {
	return func(o *ToolCallOptions) { o.MaxResponseBytes = n }
}

// WithRaiseForStatus 设置 HTTP 错误是否抛异常。
func WithRaiseForStatus(raise bool) ToolOption {
	return func(o *ToolCallOptions) { o.RaiseForStatus = raise }
}

// WithToolSession 设置会话实例。
func WithToolSession(sess interfaces.SessionFacade) ToolOption {
	return func(o *ToolCallOptions) { o.Session = sess }
}

// NewToolCallOptions 从选项列表构造 ToolCallOptions。
// 默认值：RaiseForStatus=true（与 Python raise_for_status=True 对齐）。
// 忽略 nil 选项，防止 nil(o) panic。
func NewToolCallOptions(opts ...ToolOption) *ToolCallOptions {
	o := &ToolCallOptions{
		RaiseForStatus: true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
}

// NewToolCard 创建 ToolCard 实例，自动生成 BaseCard。
// Python: ToolCard(input_params=..., properties=...)
func NewToolCard(name, description string, inputParams []*schema.Param, properties map[string]any) *ToolCard {
	card := &ToolCard{
		BaseCard:    *schema.NewBaseCard(schema.WithName(name), schema.WithDescription(description)),
		InputParams: inputParams,
		Properties:  properties,
	}
	if card.Properties == nil {
		card.Properties = make(map[string]any)
	}
	return card
}

// NewToolCardWithID 创建 ToolCard 实例，使用指定 ID。
// Python: build_tool_card 中的 tool_id 生成逻辑。
func NewToolCardWithID(id, name, description string, inputParams []*schema.Param, properties map[string]any) *ToolCard {
	card := &ToolCard{
		BaseCard:    *schema.NewBaseCard(schema.WithID(id), schema.WithName(name), schema.WithDescription(description)),
		InputParams: inputParams,
		Properties:  properties,
	}
	if card.Properties == nil {
		card.Properties = make(map[string]any)
	}
	return card
}

// NewErrStreamNotSupported 创建带 card 信息的 Stream 不支持错误。
func NewErrStreamNotSupported(card string) *exception.BaseError {
	return exception.BuildError(
		exception.StatusToolStreamNotSupported,
		exception.WithParam("card", card),
	)
}

// NewErrInvokeNotSupported 创建带 card 信息的 Invoke 不支持错误。
func NewErrInvokeNotSupported(card string) *exception.BaseError {
	return exception.BuildError(
		exception.StatusToolInvokeNotSupported,
		exception.WithParam("card", card),
	)
}

// ValidateToolCard 校验 ToolCard 的合法性。
// 规则：
//   - card 不能为 nil
//   - card.ID 不能为空
//
// Python: Tool.__init__ 中的 card 校验
func ValidateToolCard(card *ToolCard) error {
	if card == nil {
		return exception.BuildError(
			exception.StatusToolCardInvalid,
			exception.WithParam("card", "nil"),
			exception.WithParam("reason", "card is None"),
		)
	}
	if card.ID == "" {
		return exception.BuildError(
			exception.StatusToolCardInvalid,
			exception.WithParam("card", card.String()),
			exception.WithParam("reason", "card id is empty"),
		)
	}
	return nil
}

// String 实现 fmt.Stringer 接口，返回 ToolCard 的简洁描述。
func (c *ToolCard) String() string {
	return fmt.Sprintf("id=%s,name=%s", c.ID, c.Name)
}

// ToolInfo 从 ToolCard 生成工具描述信息，供 LLM function calling 消费。
// 将 InputParams ([]*Param) 转换为 JSON Schema map，构造 ToolInfo 返回。
// 返回 ToolInfoInterface 接口，统一 ToolInfo 和 McpToolInfo 的访问方式。
// Python: ToolCard.tool_info() -> ToolInfo(name=..., description=..., parameters=...)
func (c *ToolCard) ToolInfo() schema.ToolInfoInterface {
	parameters := schema.ToJSONSchemaMap(c.InputParams)
	return schema.NewToolInfo(c.Name, c.Description, parameters)
}

// AbilityName 实现 schema.Ability 接口。
func (c *ToolCard) AbilityName() string { return c.Name }

// AbilityID 实现 schema.Ability 接口。
func (c *ToolCard) AbilityID() string { return c.ID }

// AbilityKind 实现 schema.Ability 接口。
func (c *ToolCard) AbilityKind() schema.AbilityKind { return schema.AbilityKindTool }
