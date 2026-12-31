// Package embedding 提供通用 HTTP 嵌入客户端（APIEmbedding）。
//
// 通用 HTTP 嵌入客户端实现：payload 为 {"model": <model_name>, "input": <text|list>}，
// 默认 application/json 头 + 可选 Authorization: Bearer <api_key>，支持三种响应形态
// （{"embedding": [...]} / {"embeddings": [...]} / {"data": [{"embedding": ...}]}）。
// 在整体架构中位于 retrieval 层，被 PersonalContext pipeline（语义聚类）与记忆子系统集成。
//
// 已知偏差（spec 24.3b §8）：Python sync 变体（embed_documents_sync/embed_query_sync/
// _get_embeddings_sync/executor 线程池）与 tracer 四钩子未移植——Go 侧无同步并发消费方，
// 嵌入追踪走 pipeline 自有 OTel 面；回收条件=出现对应消费方。
//
// 文件目录：
//
//	embedding/
//	├── doc.go          # 包文档
//	├── apiEmbedding.go # APIEmbedding 客户端与三种响应形态解析
//	├── api.go          # ──────────────────────────── 结构体 ────────────────────────────
//	├── callback.go     # ──────────────────────────── 结构体 ────────────────────────────
//	├── common.go       # ──────────────────────────── 结构体 ────────────────────────────
//	├── dashscope.go    # ──────────────────────────── 结构体 ────────────────────────────
//	├── openai.go       # ──────────────────────────── 结构体 ────────────────────────────
//	├── utils.go        # ──────────────────────────── 全局变量 ────────────────────────────
//	└── vllm.go         # ──────────────────────────── 结构体 ────────────────────────────
//
// 对应 Python 代码：openjiuwen/core/retrieval/embedding/api_embedding.py · core/foundation/store/base_embedding.py
package embedding
