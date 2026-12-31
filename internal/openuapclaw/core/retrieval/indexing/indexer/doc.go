// Package indexer 提供 Indexer 抽象接口及其具体实现。
// Indexer 负责将已解析、分块、嵌入好的 TextChunk 写入向量数据库，
// 支持新建、更新、删除、存在性检查、元信息查询、关闭资源六类操作。
// 文件目录：
//
//	indexer/
//	├── doc.go                  # 包文档
//	├── base.go                 # Indexer 接口定义 + IndexOptions
//	├── embed_chunks.go         # ComputeChunkEmbeddings 共享嵌入逻辑 + ChunkEmbedOptions
//	├── chroma.go               # ChromaIndexer ChromaDB 文档索引实现
//	├── chroma_bleve_indexer.go # ChromaBleveIndexer chroma+Bleve 组合存储入库面实现
//	├── chunk_ops.go            # ChunkEditor 分块级向量操作能力接口 + ChromaBleve 实现（30.6a）
//	├── chunk_ops_sqlite.go     # SQLiteIndexer ChunkEditor 实现（30.6a sqlite 补齐；store.Get 向量反解）
//	├── chunk_ops_milvus.go     # MilvusIndexer ChunkEditor 实现（30.6a milvus 补齐；SetEnabled 走重嵌）
//	├── milvus.go               # MilvusIndexer Milvus 文档索引实现
//	└── sqlite_indexer.go       # SQLiteIndexer SQLite 向量存储（D-25-7）入库面实现
//
// 对应 Python 代码：openjiuwen/core/retrieval/indexing/indexer/
//
// 核心类型索引：
//
//	Indexer              — 文档索引抽象接口
//	ComputeChunkEmbeddings — 分块嵌入计算共享函数
//	ChunkEmbedOptions    — ComputeChunkEmbeddings 选项结构
//	ChromaIndexer        — ChromaDB 文档索引实现（持久 client + Close）
//	MilvusIndexer        — Milvus 文档索引实现（ensureCollection/BuildIndex/UpdateIndex）
//	（13.26）ChromaIndexer/MilvusIndexer 增 6 属性 getter
//	（DatabaseName/TextField/VectorField(any)/SparseVectorField/MetadataField/DocIDField）
//	——knowledgebase 包 validate_index 消费面
package indexer
