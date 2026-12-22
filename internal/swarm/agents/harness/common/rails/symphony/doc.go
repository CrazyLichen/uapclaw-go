// Package symphony 提供 Symphony 编排会话外壳 rail 三件（16.6b）。
//
// 一比一对齐 jiuwenswarm/agents/harness/common/rails/symphony/ 包：
// orchestration_rail.py（1149 行）/ tool_stream_events.py（124 行）/
// retrieval_context_processor.py（240 行）。
//
// 文件目录：
//
//	symphony/
//	├── orchestration_rail.go            # Symphony 编排会话外壳 rail 主体
//	├── tool_stream_events.go            # 编排工具的流式生命周期（进度帧 + 直显收束）
//	└── retrieval_context_processor.go   # compose 消费检索结果的上下文压缩处理器
//
// 对应 Python 代码：jiuwenswarm/agents/harness/common/rails/symphony/
package symphony
