// Package tools 提供 Swarm 侧轻量工具集（10.6.24a/24b/24c/24d）：
// wiki 3 工具（内嵌 DeepAgent 编译知识库）、generate_image 文生图、
// mcp_* 4 工具（free/paid search、fetch webpage、exec command）、
// todo_compat 兼容层（status=deleted/delete 客户端 payload 映射）、
// send_file 全链（10.6.24b：WebFileDownloadManager HMAC 下载令牌 +
// SendFileToolkit chat.file 事件工具，push/history 经包级注入函数——
// Python 为函数体 lazy import 单例，Go 编译期成环改 agent_server 启动接线）、
// acp_output 六工具（10.6.24d：AcpOutputManager 单例 + fs/terminal 输出请求，
// 经 E2A server_push 推 IDE、acp.tool_response 回流完成）、
// acp_chat 子包（10.6.24d：外部 ACP 子代理聊天，profile 缓存 + new_session 重启）、
// MultiSessionToolkit 并行子代理（legacy agent.fast；旧 session_list 已删除，
// 仅留 session_new/cancel 供遗留清理：goroutine 并发 + chat.session_result 推送 + sync.Once 汇总 chat.final，
// push/agentProvider 经包级注入函数）与 user_todos 用户待办（code 模式，
// 10.6.24c：六 action + 按 channel 隔离 markdown 持久化，channel 经 ctx 读取）。
// 全部工具对齐 Python jiuwenswarm/agents/harness/common/tools/ 同名文件，
// 包级 var 单例对齐 Python 模块级 @tool 实例。
// 文件目录：
//
//	tools/
//	├── doc.go                          # 包文档
//	├── wiki_tools.go                   # wiki_ingest/wiki_query/wiki_lint + LLMWiki + sourceManifest
//	├── multimodal_config.go            # MultimodalToolGroups/CompleteMultimodalModelConfigured/MultimodalModelEnabled + Apply{Audio,Vision,Video}ModelConfigFromYAML（multimodal_config.py 327行一比一）
//	├── video_tools.go                  # video_understanding 工具（video_tools.py，白名单/数据URI/假端点）
//	├── video_gen_tools.go              # generate_video/check_video_status（video_gen_tools.py，提交-轮询+盯单 goroutine+chat.final 交付；路由直取 rootcontext 叶子包，后端分发 gen_toolkits ⤵️）
//	├── video_gen_timing.go             # 轮询/盯单时序测试注入缝（Python 无对应，仅测试装配层使用）
//	├── image_gen.go                    # generate_image + invokeModelImageGeneration + ApplyImageGenModelConfigFromYAML
//	├── web_file_download.go            # WebFileDownloadManager——HMAC 下载令牌+三级密钥（10.6.24b）
//	├── skill_download_hook.go          # skill→tools 文件下载信息构造器注入（16.11c，避免包循环）
//	├── send_file.go                    # SendFileToolkit——chat.file 事件+双注入（10.6.24b）
//	├── acp_output_tools.go             # AcpOutputManager+六 ACP 输出工具（10.6.24d）
//	├── command_execution_context.go    # 请求级命令执行归属绑定（sys operation 绑定）
//	├── acp_chat/                       # acp_chat 子包——外部 ACP 子代理聊天（10.6.24d）
//	├── multi_session_toolkits.go       # MultiSessionToolkit——legacy session_new/cancel（10.6.24c；旧 session_list 已删）
//	├── user_todo_tool.go               # user_todos——按 channel 隔离用户待办（10.6.24c）
//	├── mcp_toolkits.go                 # GetMcpTools 聚合器
//	├── mcp_search.go                   # mcp_free_search + mcp_paid_search + 4 provider + 搜索契约常量
//	├── mcp_web_fetch.go                # mcp_fetch_webpage + Jina Reader 兜底
//	├── mcp_command.go                  # mcp_exec_command + 安全检查 + 后台进程
//	├── mcp_command_windows.go          # Windows 专属 shell 探测 + 进程组空实现（build tag 隔离）
//	├── mcp_command_other.go            # 非 Windows 平台进程组实现 + Windows 函数桩（build tag 隔离）
//	├── command_runtime.go              # 命令工作目录运行时契约（9.90d-1 Task 2）
//	├── pdf_tools.go                    # read_pdf 页级 PDF 读取（9.90d-1 Task 6）
//	├── todo_compat.go                  # compatibleUpdateTodos + NewCompatibleTodoModifyTool
//	├── tool_discovery_catalog.go       # 内置工具双语检索投影表（9.11b；tool_discovery_catalog.py）
//	├── tool_retrieval_toolkits.go# ToolRetrievalToolkit 静态分类表 + tool_search（9.11b）
//	├── skill_retrieval_toolkits.go# SkillRetrievalToolkit 会话技能检索装配（16.4b；skill_retrieval_toolkits.py）
//	├── tool_progress_context.go        # 工具进度回调 context 承载（16.6b；tool_progress_context.py）
//	├── symphony_toolkits.go            # SymphonyToolkit 三编排工具+compact 投影（16.6b；symphony_toolkits.py）
//	├── cua_defaults.go                 # Python 源：jiuwenswarm/agents/harness/common/{cua_defaults,browser_defau
//	├── file_delivery_policy.go         # IsSendFileEnabled 判断渠道是否允许文件投递
//	├── session_messaging_route_rail.go # 上下文绑定进调用级载体，并在每轮模型调用前刷新跨会话队列快照提示词
//	└── session_messaging_toolkit.go    # 对应 Python 代码
//
// 对应 Python 代码：jiuwenswarm/agents/harness/common/tools/
package tools
