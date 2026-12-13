// Package turnctx 提供 core 侧图片附件 turn ctx 键与助手。
//
// Python 的本轮图片附件经 contextvars「隐形袋子」（interface_deep.py:18412
// set_current_multimodal_image_files → current_multimodal_image_files）从
// 适配器入口传到 before_model_call rail。Go 侧 chat.send 经 SendInput 队列
// 解耦：适配器 goroutine 写 request ctx 无法到达交互消费 goroutine 的
// rail 回调（D-23.8-1 的原始假设在该链路不成立）——对齐 Python 语义改为
// 「inputs 随队列过河 + 消费侧 pop 写 turn ctx」（interface_deep.py:18412
// inputs.pop("_multimodal_image_files") 的等价实现）。
//
// 键与原始载荷（[]map[string]any）定义在 core 侧，swarm 侧 prompt 包按
// swarm→core 方向引用读取并转换为强类型清单。
//
// 文件目录：
//
//	turnctx/
//	├── doc.go                   # 包文档
//	└── turn_multimodal_ctx.go   # With/TurnMultimodalImageFilesFromContext 读写助手
//
// 对应 Python 代码：openjiuwen/core/.../interface_deep.py:18409-18412（contextvars 段）
package turnctx
