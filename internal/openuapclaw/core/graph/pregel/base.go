package pregel

import (
	"encoding/json"
	"fmt"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Message 超步之间传递的调度信号。
// Python 用三层继承表达（Message → TriggerMessage / BarrierMessage），三者均
// 零行为纯数据、仅靠 isinstance 判别，故 Go 侧合并为单结构体 + 判别式，
// 由 NewTriggerMessage / NewBarrierMessage 收口构造。
// Python: pregel/base.py:29-43
type Message struct {
	// Sender 发送方节点名（Barrier 通道据此判断 OR 组是否已满足）
	Sender string
	// Target 目标通道的路由键（普通通道即节点名；Barrier 通道为 "barrier:a&b->c" 合成键）
	Target string
	// Payload 载荷。Python 声明了该形参（默认 None）但全部调用点均不传，实际恒为 nil；
	// 保留字段以对齐数据形状，当前无消费者
	Payload any
	// kind 消息种类，只能经 NewTriggerMessage / NewBarrierMessage 设置，
	// 包外无法伪造消息种类（零值 kind 会被任何通道拒绝接收）
	kind MessageKind
}

// Interrupt 图中断信号，值对象：随检查点持久化后由 Pregel.Run 返回给上层
// （顶层返回 {"__interrupt__": value}）。
// 与 GraphInterrupt（控制流跳转手段，定义于本文件）职责不同：本类型只承载中断值。
// 分层纪律：Value 的具体类型由 session 层决定（当前唯一来源是
// session/stream.OutputSchema，其 Payload 装 interaction.InteractionOutput），
// 本包只做装箱透传、从不拆箱。
// 原因：Python 把该字段声明为 Any（pregel/base.py:11），正是为了让 graph 层不依赖
// session 层；Go 侧若收窄为具体类型，pregel 就必须 import session/interaction，
// 而 interaction 已 import 本包，构成编译期循环。类型断言只允许发生在 session 层。
// Python: pregel/base.py:10-14
type Interrupt struct {
	// Value 中断携带的值，由调用方（session 层）构造，本包不读取其内容。
	// 消费链路只做存在性判断，见 doc.go 的分层纪律说明。
	Value any
	// Resumable 是否可恢复中断。Python 类型声明的 __init__ 不接受该形参，
	// 但 interaction.py:62 以关键字传入（运行时 TypeError），保留以承载作者意图
	Resumable bool
	// NS 命名空间（节点 ID），同上，interaction.py:63 以关键字传入
	NS string
}

// GraphInterrupt 图级中断，控制流跳转手段（Python 侧是 Exception）。
// 生命周期与 Interrupt 不同：Interrupt 是随检查点持久化的值对象，
// 本类型是一次执行内的控制流跳转——由交互层 panic 抛出，被节点任务恢复成
// 返回值，最终在引擎顶层转成 {"__interrupt__": Interrupts} 交给上层。
// Python: pregel/base.py:17-20
type GraphInterrupt struct {
	// Interrupts 中断信号列表。Python 类型注解为 Interrupt | tuple[Interrupt, ...]，
	// 但唯二生产点（interaction.py:49/61）均传一元 tuple、消费点按 [0] 取用，
	// 故 Go 用切片表达；空切片语义与 Python 空 tuple 一致（8.14 取 [0] 时须自防越界）。
	Interrupts []Interrupt
}

// messageJSON Message 的 JSON 形态（Go 侧内部存储格式，Python pickle 无对应物，偏差 D-10'）
type messageJSON struct {
	Sender  string      `json:"sender"`
	Target  string      `json:"target"`
	Payload any         `json:"payload"`
	Kind    MessageKind `json:"kind"`
}

// Kind 返回消息种类。
func (m Message) Kind() MessageKind {
	return m.kind
}

// MarshalJSON 序列化含 kind 槽。Python 无此 JSON 形态（pickle 全保真），偏差 D-10'
func (m Message) MarshalJSON() ([]byte, error) {
	return json.Marshal(messageJSON{Sender: m.Sender, Target: m.Target, Payload: m.Payload, Kind: m.kind})
}

// UnmarshalJSON 按 kind 精确重建；未知/缺失 kind 返回 error，
// 守住「零值 kind 被任何通道拒绝接收」的 8.6 不变式
func (m *Message) UnmarshalJSON(data []byte) error {
	var aux messageJSON
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	switch aux.Kind {
	case KindTrigger, KindBarrier:
		m.kind = aux.Kind
	default:
		return fmt.Errorf("unknown message kind: %q", aux.Kind)
	}
	m.Sender, m.Target, m.Payload = aux.Sender, aux.Target, aux.Payload
	return nil
}

// Copy 返回 Message 的深拷贝，kind 原样保留。
// 供 8.9a store.GraphState.Clone 使用；Python 侧由 copy.deepcopy 承担同等语义。
// Python: 无对应方法（语言层 deepcopy），偏差见 8.9a spec §3.6 D-2
func (m Message) Copy() Message {
	c := Message{Sender: m.Sender, Target: m.Target, Payload: m.Payload}
	c.kind = m.kind
	return c
}

// ──────────────────────────── 枚举 ────────────────────────────
// MessageKind 消息种类判别式。
// 零值（空串）表示未设置种类：此时任何通道都拒绝接收，等价于 Python 基类
// Message 实例不被任一 isinstance 命中。Python 无此概念（靠 isinstance 判别）。
type MessageKind string

// ──────────────────────────── 常量 ────────────────────────────
const (
	// KindTrigger 1→N 激活消息
	KindTrigger MessageKind = "trigger"
	// KindBarrier N→1 汇聚消息
	KindBarrier MessageKind = "barrier"
)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewTriggerMessage 构造激活消息（1→N）。
// Python: TriggerMessage(sender, target)
func NewTriggerMessage(sender, target string) Message {
	return Message{Sender: sender, Target: target, kind: KindTrigger}
}

// NewBarrierMessage 构造汇聚消息（N→1）。
// Python: BarrierMessage(sender, target)
func NewBarrierMessage(sender, target string) Message {
	return Message{Sender: sender, Target: target, kind: KindBarrier}
}

// PanicGraphInterrupt 触发图级中断 panic。
// panic 值恒为 *GraphInterrupt，消费者按指针断言。
// Python: raise GraphInterrupt((Interrupt(...),))
func PanicGraphInterrupt(interrupts ...Interrupt) {
	panic(&GraphInterrupt{Interrupts: interrupts})
}

// Error 实现 error 接口，对齐 Python Exception.__init__(str(value))（base.py:20）。
// 纪律：本方法**仅供日志与格式化**。任何层禁止用 r.(error) 判定中断——
// Python 的 except 顺序（GraphInterrupt 先于 BaseError/Exception）在 Go 侧
// 只能靠具体类型断言还原，一旦按 error 兜底就会把中断误判成普通错误并吞掉。
func (e *GraphInterrupt) Error() string {
	return fmt.Sprintf("%v", e.Interrupts)
}
