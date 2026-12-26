// Package personal_context 提供嵌入式 PersonalContext 运行时（领域 24.3a Core 基座）。
//
// 职责：配置归一化（8 provider 白名单）、fetch run 生命周期编排、
// 单消费者 pipeline（确定性归一 + rules/balanced/agent 三档目录组织 + 原子发布）、
// 游标选择与有界游标、run 历史、有界无凭据状态投影、Context 图查询。
// Python 真相源：openjiuwen/harness/personal_context/（host 壳在
// internal/swarm/server/personal_context/，24.3 已合 main）。
//
// 缝（spec「已知偏差」）：缝1 fetch 工厂表已终闭合（D-24.3a-1 销账，
// 24.3b 批3 8 源工厂全注册）；缝2 agent_use 已随 24.3c 闭合（三桩删除，
// agentSupport.go 直调 + 10 个 agent recluster 映射符号回填，D-24.3a-2 销账）。
//
// 文件目录：
//
//	personal_context/
//	├── doc.go                          # 包文档
//	├── config.go                       # 容量默认常量 + 服务/凭据归一化链（config.py）
//	├── models.go                       # FetchBatch/RawChangeItem/Status 校验链（models.py）
//	├── pathSafety.go                   # 可移植段校验 + symlink 链拒绝（path_safety.py）
//	├── statusCodes.go                  # 7 专属状态码 + build_error（status_codes.py）
//	├── sourceMetadata.go               # 源元数据原子 upsert（source_metadata.py）
//	├── sourceMarkdown.go               # Markdown 重写散文（source_markdown.py）
//	├── sourceLinkBook.go               # 内链改写/登记/解析（source_link_book.py）
//	├── contextGraph.go                 # 图切片/树/BM25F 搜索（context_graph.py）
//	├── contextPipeline.go              # 单文件 pipeline 全量（context_pipeline.py，含 24.3c agent recluster 10 符号）
//	├── agentSupport.go                 # 短命 DeepAgent 适配器（agent_support.py；24.3c）
//	├── fileTools.go                    # PersonalContext 受限文件工具面（file_tools.py；24.3c）
//	├── cursorSelection.go              # 游标选择与有界游标（fetch/cursor_selection.py）
//	├── fetchBase.go                    # fetch 四钩子契约 + 工厂签名（fetch/base.py）
//	├── fetchRetry.go                   # provider 读取有界重试（fetch/retry.py；winerror 判定分 GOOS 文件）
//	├── fetchLocalFiles.go               # 本地目录 provider（fetch/local_files.py；24.3b 批1）
//	└── personalContext.go             # Core 编排单例（personal_context.py）
//
// 对应 Python 代码：openjiuwen/harness/personal_context/
package personal_context
