// Package detectors 团队可靠性检测器（25.1g）。
//
// 纯信号→异常逻辑：消费统一 Signal 流，阈值触发时产出 Anomaly。
// 无 I/O、无锁（spec D-g1）。ErrorBurstDetector 为工具/模型错误率检测的
// 共享实现（滑动窗口速率 + 连续失败连击）。
//
// 文件目录：
//
//	detectors/
//	├── doc.go           # 包文档
//	├── base.go          # Detector 接口 + ErrorBurstDetector 共享实现
//	├── tool_error.go    # ToolErrorRateDetector 工具错误率
//	├── repeat_tool.go   # RepeatToolCallDetector 重复/循环调用（四档递进）
//	├── pingpong.go      # PingPongDetector 团队级乒乓（leader 进程消费）
//	├── model_error.go   # ModelStreamErrorDetector 模型错误（含路由裁决分流）
//	├── output_length.go # OutputLengthDetector 超长输出/思考
//	└── compaction.go    # FrequentCompactionDetector 频繁压缩推断
//
// 对应 Python 代码：openjiuwen/agent_teams/reliability/detectors/
package detectors
