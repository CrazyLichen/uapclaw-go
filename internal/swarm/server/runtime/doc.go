// Package runtime 提供 AgentServer 运行时管理组件。
// 包含 UapClawSwarm（Agent 门面）、AgentManager（Agent 实例管理器）、
// AgentManager（Agent 实例管理器）、TenantAgentPool（AgentManager 单例管理器）、
// AgentConfigService（Agent 配置 CRUD）等运行时组件，
// 负责 Agent 实例的并发执行控制、任务调度、请求路由和配置管理。
// AgentManager（10.3.12）使用两层嵌套 map（channel_key → cache_key → agentEntry）
// 管理 UapClawSwarm 实例，支持按通道/模式自动创建、GetAgentNoWait 三级模糊查找、
// 配置热重载、Agent 重建和取消在途任务。对齐 Python AgentManager。
// TenantAgentPool（10.3.14）是 AgentManager 的单例包装器，提供 GetInstance/ResetInstance
// 和对 ProcessMessage/ProcessMessageStream/Cleanup 的简单透传。对齐 Python TenantAgentPool。
// 文件目录：
//
//	runtime/
//	├── doc.go                # 包文档
//	├── diagnosis_assembly.go # 诊断域装配入口（31.10：系统库启动触发权归诊断域——
//	                         # UpsertSystemKBs → deps 拼装 → NewDiagnosisWorkflow）
//	├── interface.go                # UapClawSwarm Agent 门面（对齐 interface.py）（10.3.2 回填已完成，⤵️ Team后续请求/TeamManager 10.6.19-23）
//	├── interface_stream_history.go # 流式历史缓冲记录器（durable pending final/reasoning/phase/团队分桶，对齐 interface.py process_message_stream 消费段）
//	├── build_user_prompt.go        # BuildUserPrompt 用户 prompt 包装
//	├── build_inputs.go             # BuildInputs adapter 输入构建
//	├── agent_manager.go            # AgentManager Agent 实例管理器（10.3.12 已实现）
//	├── agent_manager_evict.go      # 连接差异驱逐判定（connDiffKey 八元组，对齐 _ConnDiffKey）
//	├── agent_config.go             # AgentConfigService 配置 CRUD（10.3.13）
//	├── image_modality_warmup.go    # 图像模态探测缓存预热（Python: server/runtime/image_modality_warmup.py，23.7）
//	├── agent_config_yaml.go        # config.yaml react.subagents 联动
//	├── agent_config_llm.go         # LLM 生成 whenToUse + systemPrompt
//	├── tenant_pool.go              # TenantAgentPool 多租户 Agent 池化（10.3.14）
//	├── sandbox_no_host_fallback.go # 沙箱禁宿主回退的任务级执行域标记
//	├── equipment/                  # 15.18a：extension_package_manager.py 最小切片
//	│                                    （agent_template runtime 校验 + 本地包目录解析）
//	│                                    ⤴️扩展包管理章节回填，等待回填状态
//	├── skill/                # 技能管理子包
//	├── agent_manager_rsi.go  # RSI Harness 热加载：门面 ApplyRSIHarnessInstall + AgentManager 广播
//	├── diagnosis_factory.go  # 诊断场景 DeepAgent 工厂（31.6b）
//	├── runner.go             # DiagnosisRunner 诊断模式 runner（31.10 三单元之一：协议适配 + 恢复执行 +
//	└── team_binding_store.go # Python 源：jiuwenswarm/server/runtime/team_binding_store.py（394 行 1:1）
//
// 对应 Python 代码：jiuwenswarm/server/runtime/
package runtime
