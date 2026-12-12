// Package matcher 提供图谱关系候选的 LLM 本体裁决：协议、缓存、共识与匹配器本体。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/matcher/。
//
// 文件目录：
//
//	matcher/
//	├── doc.go        # 包文档
//	├── ontology.go   # OntologyMatcher 匹配器本体（Task 7 补齐方法）
//	├── protocol.go   # 匹配请求/响应协议（⤴️Task 5）
//	├── cache.go      # RelationMatchCache 持久 JSONL 缓存
//	└── consensus.go # 共识合并（⤴️Task 6）
package matcher
