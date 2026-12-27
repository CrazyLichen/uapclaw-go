package op

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/context"
)

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件标识
const logComponent = logger.ComponentCommon

// ──────────────────────────── 结构体 ────────────────────────────

// BaseOp 操作接口。
// 操作是可组合的计算原子，通过 Then（顺序）和 With（并行）组合成流水线。
// Python 用 __rshift__ (>>) 和 __or__ (|) 运算符，Go 用方法链。
// Python BaseOp.__call__ 返回同一个 context 对象（原地变异），
// Go 改为 Execute 返回 error，通过 RuntimeContext 传递中间结果。
// Python: openjiuwen/extensions/context_evolver/core/op/base_op.py
type BaseOp interface {
	// Execute 执行操作，读写 RuntimeContext
	Execute(ctx context.Context, rc *cecontext.RuntimeContext) error
}

// OpBase 操作基类，提供对 ServiceContext 中服务的统一访问。
// 对齐 Python BaseOp._service_context 属性及其 llm/embedding_model/vector_store 属性。
// 具体 Op 嵌入此结构体以复用服务访问逻辑，避免每个 Op 重复写字段和方法。
// Python: openjiuwen/extensions/context_evolver/core/op/base_op.py
type OpBase struct {
	// sc 服务上下文引用，构造时注入
	sc *cecontext.ServiceContext
	// opName 具体 Op 类名（用于执行日志与 String，对齐 Python self.__class__.__name__）
	opName string
	// params 构造参数（对齐 Python BaseOp._params，仅用于 repr/调试）
	params map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Seq 单操作包装为 SequentialOp（链式起点）。
// 对齐 Python BaseOp.__rshift__(other) → SequentialOp(self, other)。
func Seq(op BaseOp) *SequentialOp {
	return &SequentialOp{ops: []BaseOp{op}}
}

// Par 单操作包装为 ParallelOp（链式起点）。
// 对齐 Python BaseOp.__or__(other) → ParallelOp(self, other)。
func Par(op BaseOp) *ParallelOp {
	return &ParallelOp{ops: []BaseOp{op}}
}

// NewOpBase 创建操作基类。
func NewOpBase(sc *cecontext.ServiceContext) *OpBase {
	return &OpBase{sc: sc}
}

// NewNamedOpBase 创建带类名与构造参数的 OpBase。
// 对齐 Python BaseOp.__init__(**kwargs)：params 仅用于 String()/调试输出。
func NewNamedOpBase(sc *cecontext.ServiceContext, name string, params map[string]any) *OpBase {
	copied := make(map[string]any, len(params))
	for k, v := range params {
		copied[k] = v
	}
	return &OpBase{sc: sc, opName: name, params: copied}
}

// Params 返回构造参数快照（测试/调试用）。
func (b *OpBase) Params() map[string]any {
	out := make(map[string]any, len(b.params))
	for k, v := range b.params {
		out[k] = v
	}
	return out
}

// String 实现 Stringer 接口。
// 对齐 Python BaseOp.__repr__()：ClassName(k=v, ...)。
func (b *OpBase) String() string {
	name := b.opName
	if name == "" {
		name = "OpBase"
	}
	if len(b.params) == 0 {
		return name + "()"
	}
	keys := make([]string, 0, len(b.params))
	for k := range b.params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, b.params[k]))
	}
	return fmt.Sprintf("%s(%s)", name, strings.Join(parts, ", "))
}

// Trace 记录 Execute 开始/成功/失败日志，返回供 defer 调用的收尾函数。
// 对齐 Python BaseOp.__call__ 的 debug/error 日志。
func (b *OpBase) Trace(errp *error) func() {
	name := b.opName
	if name == "" {
		name = "OpBase"
	}
	return traceOperation(name, errp)
}

// traceOperation 包级执行日志包装（供无 OpBase 嵌入的 SequentialOp/ParallelOp 使用）。
func traceOperation(name string, errp *error) func() {
	logger.Debug(logComponent).
		Str("op_name", name).
		Msg("Executing operation: " + name)
	return func() {
		if errp != nil && *errp != nil {
			logger.Error(logComponent).
				Str("op_name", name).
				Err(*errp).
				Msg("Operation " + name + " failed: " + (*errp).Error())
			return
		}
		logger.Debug(logComponent).
			Str("op_name", name).
			Msg("Operation " + name + " completed successfully")
	}
}

// ServiceContext 返回操作持有的服务上下文。
func (b *OpBase) ServiceContext() *cecontext.ServiceContext {
	return b.sc
}

// LLM 返回 LLM 服务。未注册时返回 nil。
// 对齐 Python BaseOp.llm 属性。
func (b *OpBase) LLM() cecontext.LLMService {
	if b.sc == nil {
		return nil
	}
	return b.sc.LLM()
}

// EmbeddingModel 返回 Embedding 模型服务。未注册时返回 nil。
// 对齐 Python BaseOp.embedding_model 属性。
func (b *OpBase) EmbeddingModel() cecontext.EmbeddingService {
	if b.sc == nil {
		return nil
	}
	return b.sc.EmbeddingModel()
}

// VectorStore 返回向量存储服务。未注册时返回 nil。
// 对齐 Python BaseOp.vector_store 属性。
func (b *OpBase) VectorStore() cecontext.VectorStoreService {
	if b.sc == nil {
		return nil
	}
	return b.sc.VectorStore()
}

// AgentFlow 返回 Agent 执行服务。未注册时返回 nil。
func (b *OpBase) AgentFlow() cecontext.AgentFlowService {
	if b.sc == nil {
		return nil
	}
	return b.sc.AgentFlow()
}
