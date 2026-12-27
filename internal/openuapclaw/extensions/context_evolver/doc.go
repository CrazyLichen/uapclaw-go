// Package contextevolver 提供上下文记忆演化系统（Context Evolver）。
// 上下文记忆演化系统让 Agent 具备跨会话的经验记忆能力——从任务执行轨迹中
// 提取蒸馏后的经验知识，以向量化记忆形式持久化，并在后续任务中检索注入。
// 包含 4 条独立的记忆算法管线（ACE / ReasoningBank / ReMe / Cognition），
// 本包实现所有管线的共享运行时基础设施和 IO 数据模式；
// 另含离线 L2/L3 协作记忆包 offline_memory（当前无在线消费方，偏差 D-24.4-8）。
// 文件目录：
//
//	context_evolver/
//	├── doc.go                                # 包文档
//	├── context_evolving_react_agent.go       # ContextEvolvingReActAgent + MemoryAgentConfigInput
//	├── core/                                 # 核心框架子包
//	│   ├── config/                           # 配置管理（懒加载全局单例 + ceconfig）
//	│   ├── context/                          # RuntimeContext + ServiceContext + LLMService + EmbeddingService
//	│   ├── op/                               # BaseOp + OpBase + SequentialOp + ParallelOp
//	│   ├── schema/                           # VectorNode
//	│   ├── vector_store/                     # MemoryVectorStore
//	│   ├── file_connector/                   # JSONFileConnector
//	│   └── persistence/                      # MemoryPersistenceHelper
//	├── schema/                               # IO Schema 子包
//	│   ├── doc.go                            # 包文档
//	│   ├── trajectory.go                     # FeedbackType + Trajectory + TrajectoryBatch
//	│   ├── memory.go                         # BaseMemory + MemoryInterface + ACE/RB/ReMe/Cognition Memory + 跨算法回退接入
//	│   ├── io_schema.go                      # MemoryItem/MemoryFields + ACE/RB/ReMe/Cognition Request/Response + 泛型 Response
//	│   └── io_fallback.go                    # 跨算法元数据字段映射回退（Python io_fallback.py 1:1）
//	├── retrieve/                             # 检索管线
//	│   ├── task/reme/                        # ReMe 检索
//	│   │   ├── doc.go                        # 包文档
//	│   │   ├── run.go                        # RecallMemoryOp + RerankMemoryOp + RewriteMemoryOp
//	│   │   ├── prompt.go                     # rerank + rewrite 提示词
//	│   │   └── utils.go                      # ParseJSONListResponse + ParseJSONField
//	│   ├── task/rb/                          # ReasoningBank 检索
//	│   │   ├── doc.go                        # 包文档
//	│   │   ├── run.go                        # RBRecallMemoryOp
//	│   │   └── matts.go                      # MaTTS 辅助函数
//	│   ├── task/ace/                         # ACE 检索
//	│   │   ├── doc.go                        # 包文档
//	│   │   └── run.go                        # ACERecallMemoryOp
//	│   └── task/cognition/                  # Cognition 检索
//	│       ├── doc.go                        # 包文档
//	│       ├── prompt.go                     # 查询分类/重排提示词模板
//	│       └── run.go                        # LoadSchema/ClassifyQuery/RecallCognition/RerankCognition/RewriteMemory
//	├── summary/                              # 总结管线
//	│   ├── task/reme/                        # ReMe 总结
//	│   │   ├── doc.go                        # 包文档
//	│   │   ├── update.go                     # 9 个总结 Op 实现
//	│   │   ├── prompt.go                     # 5 个提取/验证提示词
//	│   │   └── utils.go                      # ParseJSONExperienceResponse + CalculateCosineSimilarity
//	│   ├── task/rb/                          # ReasoningBank 总结
//	│   │   ├── doc.go                        # 包文档
//	│   │   ├── update.go                     # RB 总结 Ops
//	│   │   ├── label.go                      # LabelDeterminator
//	│   │   └── prompt.go                     # RB 提示词
//	│   ├── task/ace/                         # ACE 总结
//	│   │   ├── doc.go                        # 包文档
//	│   │   ├── playbook.go                   # Playbook/DeltaBatch/Bullet/DeltaOperation/OperationType
//	│   │   ├── update.go                     # 7 个总结 Op（LoadPlaybookOp + Reflect + Curate + ApplyDelta + Persist）
//	│   │   ├── prompt.go                     # 6 个 prompt 模板 + ACEPrompt 结构体
//	│   │   └── utils.go                      # SafeJSONLoads 安全 JSON 解析
//	│   └── task/cognition/                   # Cognition 总结
//	│       ├── doc.go                        # 包文档
//	│       ├── prompt.go                     # 分类/经验提取提示词模板
//	│       ├── utils.go                      # SafeJSONLoads
//	│       └── update.go                     # SolutionClassify/GenerateExperience/UpdateVectorStore/Persist
//	├── offline_memory/                       # 离线 L2/L3 协作记忆（无在线消费方，D-24.4-8）
//	│   ├── doc.go                            # 包文档
//	│   ├── bank_io.go                        # 文本/YAML/JSONL/JSON/ledger 文件库 + MergeProfile
//	│   ├── role_normalizer.go                # 成员角色归类（predefined/dynamic taxonomy）
//	│   ├── prompts.go                        # L2/L3 反思提示词原文与构建
//	│   ├── l2.go                             # L2 成对协作反思 ReflectPair
//	│   └── l3.go                             # L3 团队结构 playbook 反思与合并/废弃
//	└── service/                              # 服务层函数
//	    ├── doc.go                            # 包文档
//	    ├── llm_wrapper.go                    # LLMWrapper — BaseModelClient 适配
//	    ├── embedding_wrapper.go              # EmbeddingWrapper — BaseEmbedding 适配
//	    ├── task_memory_service.go            # TaskMemoryService + 结果 struct + ceconfig 运行时参数
//	    └── trajectory_generator.go           # 轨迹生成和 MaTTS 试验函数
//
// 对应 Python 代码：openjiuwen/extensions/context_evolver/
package contextevolver
