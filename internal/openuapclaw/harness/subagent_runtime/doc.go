// Package subagent_runtime 提供持久化子代理运行时的核心类型、状态通道、
// 事件投影与执行引擎，与 Python openjiuwen.harness.subagent_runtime 一一对应。
//
// 本包不依赖 harness/interfaces：父会话写流、子代理创建、工作空间根、子代理配置
// 与观测根 span 别名等协作方能力均以包内显式端口（ParentPorts / ObservabilityPort /
// SubagentAgent）表达（依赖倒置），由 harness 装配层构造注入。
// 状态通道（StatusChannel）与实例操作队列（opQueue）使用 Go 互斥锁 + channel
// 实现，语言层差异见 spec §9（D-25.8a-7）。
//
// 文件目录：
//
//	subagent_runtime/
//	├── doc.go               # 包文档
//	├── config.go            # SubagentRuntimeConfig 与等待超时常量
//	├── ports.go             # 父代理协作端口类型（ParentPorts / ObservabilityPort）
//	├── models.go            # 状态/操作/元数据/结果/记录/活动/消息等值类型
//	├── ids.go               # 子代理与会话标识生成
//	├── errors.go            # 子代理运行时错误构造
//	├── status.go            # StatusChannel 与 StatusReceiver
//	├── registry.go          # 子代理实例配额与元数据注册表
//	├── persistence.go       # 父会话检查点子代理桶读写与裁剪
//	├── stream_output.go     # 流式 chunk 聚合为轮次输出
//	├── output_file.go       # 子代理轮次输出文件解析与写入
//	├── activity.go          # ActivityProjector（流 chunk → 活动里程碑）
//	├── activity_events.go   # 活动载荷构建与父会话流发射
//	├── transcript.go        # TranscriptProjector（流 chunk → 转写消息）
//	├── transcript_events.go # 转写载荷构建与父会话流发射
//	├── status_events.go     # 状态视图映射与父会话流发射
//	├── instance.go          # SubagentInstance：常驻 goroutine 与单轮执行
//	├── session_manager.go   # SubagentSessionManager：实例生命周期管理
//	└── control.go           # SubagentControl：父会话级子代理控制表
//
// 对应 Python 代码：openjiuwen/harness/subagent_runtime/
package subagent_runtime
