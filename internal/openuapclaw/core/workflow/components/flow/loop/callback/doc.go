// Package callback 提供循环组件的四阶段回调件（LoopCallback 基类 + Output/
// IntermediateLoopVar 两个标准实现），全部走 8.10 AtomicNode 原子链写 state。
//
// 对应 Python 代码：openjiuwen/core/workflow/components/flow/loop/callback/
//
// 文件目录：
//
//	callback/
//	├── doc.go                    # 包文档
//	├── loop_callback.go          # LoopCallback 基座 + 四阶段常量
//	├── output.go                 # OutputCallback 轮次结果累积与收割
//	└── intermediate_loop_var.go  # IntermediateLoopVarCallback 中间变量注入
package callback
