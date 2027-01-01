// Package observability 提供团队可观测性基础设施，集成 OpenTelemetry。
// 三层架构：
//   - Callback 层：OtelCallbackHandler 注册到 CallbackFramework，拦截 LLM/Tool/Agent 事件
//   - Monitor 层：OtelTeamMonitorHandler 消费 TeamAgent EventMessage 事件流
//   - Rail 层：AgentObservabilityRail 全量移植至 harness/observability 包
//     （15.24a，含迭代/invoke/ReAct Step/工具四组钩子；本包残版 task_iteration
//     边界实现已按规则 8 删除）
//
// SpanState 通过 context.Value 传播（同 SessionState 模式），
// 每个 DeepAgent 有独立的 OtelSpanState 实例，天然并发隔离。
// 文件目录：
//
//	observability/
//	├── doc.go                        # 包文档
//	├── config.go                     # ObservabilityConfig 配置结构体
//	├── semconv.go                    # 语义约定常量
//	├── redaction.go                  # Prompt/Completion 脱敏
//	├── span_state.go                 # OtelSpanState + ctx 注入
//	├── span_context.go               # 轨迹上下文窗口规范状态（⤴️22.3a，15.11）
//	├── trajectory_events.go          # 轨迹 v2 事件发射链（⤴️22.4，15.11）
//	├── context_compression_bridge.go # 压缩观测桥（context_compression_handler.py）
//	├── callback_handler.go           # OtelCallbackHandler
//	├── monitor_handler.go            # OtelTeamMonitorHandler
//	├── team_rail.go                  # TeamObservabilityRail 团队身份轨（22.3 W4）
//	├── team_span_registry.go         # team span 包级注册表（22.3 W4）
//	├── root_span.go                  # 运行根 span 注册表三元组（22.2/22.3a）
//	├── otlp_codec.go                 # 单 span OTLP JSON 编码（枚举整数化 + hex id，22.2）
//	├── file_exporter.go              # 按天 JSONL 文件导出器与惰性保留清理（22.2）
//	├── exporters/                    # exporter 侧投影适配器（transforming/langfuse，22.2）
//	├── langfuseproj/                 # Langfuse 投影契约类型叶子包（Go 依赖结构件，D-22.2-3）
//	├── setup.go                      # 生命周期管理 + EventListenerRegistrar 接口
//	├── content_addressing.go         # Python: openjiuwen/extensions/observability/content_addressing.py（252
//	├── error_reporting.go            # 错误成因到 OTel span 写入的集中归一
//	├── gen_ai_semconv.go             # GenAI 语义约定属性键——上游标准生成件
//	├── safe_processor.go             # safeProcessor OTel SpanProcessor 的 panic 兜底包装
//	├── span_record_processor.go      # Python: openjiuwen/extensions/observability/span_record_processor.py:4
//	├── span_record_singleton.go      # （Go 侧 demand 子包引父包会成环，单例落在本包，语义不变）
//	├── tool_outcome.go               # 工具调用真实结局的统一读取
//	└── demand/                       # 全局 trajectory span processor 单例面（15.16c）
//	    ├── doc.go                        # 包文档
//	    └── demand.go                     # 全局 trajectory span processor 单例实现
//
// 对应 Python 代码：openjiuwen/agent_teams/observability/
package observability
