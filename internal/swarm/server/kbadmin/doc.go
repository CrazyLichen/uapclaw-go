// Package kbadmin 知识库管理面（领域三十，WeKnora 对标）业务编排域。
//
// 职责：kb_info/kb_doc/kb_chunk_meta/kb_chunk_revision/kb_task 五表台账
// （SQLite，AutoMigrate 自建）、KBService 编排（三库类型 create/delete +
// retrieval 工厂接线）、DocService 文档管理编排（上传分帧 + 解析任务/
// 重解析/取消/列表）、ParseWorker 解析任务链（固定池 + 声明式 pipeline +
// ProgressSink 观察者）、kb.* 方法族 E2A 分发与 kb.task 通信面。
// chunk 正文与向量在向量库 collection（retrieval 所有），本域只管管理面元数据，
// 靠 kb_id/doc_id/chunk_id 与向量库对齐；retrieval 包改动仅 30.3 source_locators 侵入点（spec §3）。
//
// 文件目录：
//
//	kbadmin/
//	├── doc.go                     # 包文档
//	├── models.go                  # 五表 GORM 结构体
//	├── store.go                   # Store：打开 SQLite（busy_timeout+WAL）+ AutoMigrate
//	├── kbconfig.go                # KBConfig 解析（上限/chunker/embedding 配置）
//	├── chroma_runtime.go          # chroma 运行库自动定位（CHROMA_LIB_PATH）+ 失败指引
//	├── kb_dao.go                  # kb_info DAO
//	├── doc_dao.go                 # kb_doc DAO
//	├── chunk_dao.go               # kb_chunk_meta + kb_chunk_revision DAO
//	├── task_dao.go                # kb_task DAO
//	├── kb_service.go              # KBService 三库类型 CRUD 编排 + RetrievalKBFactory
//	├── llm_assembly.go            # LLM 装配（caption 视觉 30.3 + enhance 三级匹配 30.4）
//	├── pipeline.go                # 声明式解析步骤计划（parse/chunk/embed/triple）+ locators 落库（30.3）
//	├── enhance.go                 # 30.4 AI 增强后处理（摘要/标签/生成问题三子项+降级兜底+向量条目）
//	├── enhance_prompts.go         # 30.4 WK 提示词原文资产（逐字搬运 Tencent/WeKnora）
//	├── worker.go                  # ParseWorker 固定池（CAS 认领/孤儿恢复/ctx 取消）
//	├── progress.go                # ProgressSink 观察者（stages_json/事件发布/停滞扫描）
//	├── doc_service.go             # DocService 解析任务编排（提交/重解析/取消/列表）
//	├── task_progress.go           # kb.task.progress/subscribe 通信面（Domain 方法）
//	├── doc_upload.go              # DocService 上传分帧编排（发起/收尾挂点/取消/反向下载）
//	├── chunk_service.go           # 分块管理编排（30.6a：乐观锁/回滚/启停/删除/回查/试切）
//	├── search_service.go          # SearchService 检索测试编排（30.6b；31.5w 编排下沉后仅测试面富化）
//	├── knowledge_index_content.go # 索引输入文本构造（标题+面包屑前缀，WK 对齐）
//	├── archive.go                 # ArchiveCaseDoc settle 同步归档入口（31.5x：chunk+embed 步复用）
//	├── regenerate.go              # 补做链：摘要重生成/单chunk问题生成（30.6c，复用 enhance 链）
//	├── upload_store.go            # 上传槽位表（TTL 清理/上限判定/sha256 收尾）
//	├── handle_kb.go               # HandleKBRequest 分发入口 + Domain 装配
//	├── chroma_compact.go          # chroma shim WAL→hnsw 落盘显式 compact（2026-12-16 批）
//	├── chunking_wire.go           # WeKnora 切分器接线层（31.5b 对齐：Tencent/WeKnora
//	├── image_evidence.go          # 检索面图片证据链（2026-12-14 批，对齐 WeKnora
//	├── search_answer_prompts.go   # search_answer_prompts 检索测试答案渲染提示词
//	├── source_loc.go              # source_loc 30.3 source_locators 的 chunk 级映射
//	├── system_kb.go               # systemKBSpec 系统库创建规格（spec §2.1 差异表）
//	├── tag_dao.go                 # kb_tag 表数据访问（WeKnora tag 实体对齐：KB 内标签库 CRUD）
//	└── vector_keys.go             # 向量库 metadata 固定键集（31.5r 对齐 WeKnora milvus/es
//
// 对应 Python 代码：无（新增能力域，上游 Python 无对应物，对标 Tencent/WeKnora）。
package kbadmin
