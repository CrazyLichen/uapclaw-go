package tools

import "context"

// 长耗时工具的任务级进度回调承载（对齐 tool_progress_context.py：ContextVar
// 承载 ToolProgressCallback；Go 以 context 值承载，D-16.6b-1）。

// ──────────────────────────── 全局变量 ────────────────────────────

// toolProgressKey 工具进度回调 context 键（Python ContextVar 语言层承载）。
type toolProgressKeyType struct{}

// ──────────────────────────── 导出函数 ────────────────────────────

// ToolProgressCallback 工具进度回调（Python ToolProgressCallback：
// Callable[[dict[str, Any]], Awaitable[None]]；Go 流式写出为同步调用，
// async → sync 偏差 D-16.6b-1）。
type ToolProgressCallback func(event map[string]any)

// BindToolProgress 绑定当前工具进度回调（Python bind_tool_progress :16-17；
// Python Token → Go 新 context 链）。
func BindToolProgress(ctx context.Context, cb ToolProgressCallback) context.Context {
	return context.WithValue(ctx, toolProgressKeyType{}, cb)
}

// CurrentToolProgress 取当前进度回调，未绑定为 nil（Python current_tool_progress :20-21）。
func CurrentToolProgress(ctx context.Context) ToolProgressCallback {
	cb, _ := ctx.Value(toolProgressKeyType{}).(ToolProgressCallback)
	return cb
}

// ResetToolProgress 清除回调（Python reset_tool_progress :24-26；Go context
// 不可变，返回去除回调的新链，原链不受影响）。
func ResetToolProgress(ctx context.Context) context.Context {
	return context.WithValue(ctx, toolProgressKeyType{}, ToolProgressCallback(nil))
}
