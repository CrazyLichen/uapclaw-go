package modelcontext

// source_keys.go ID 键空间分类表（WK tool_policy.go:21-52 忠实抽取——
// 本包 sources.go registerSourceIDByKey / model_output.go
// registerStructuredReferences / walkJSON 解码门共消费；toolHandlePolicy
// 白名单机制属 agent 工具循环面不移植，偏差 D-KB-T-7）。

// sourceKeySpace 标识携带 ID 的 JSON 键属于哪个源句柄空间。
type sourceKeySpace int

const (
	spaceChunk sourceKeySpace = iota
	spaceDocument
	spaceDocumentRef // 存量 ref 形如 "knowledgeID|title"；只有 ID 部分是持久的
	spaceKnowledgeBase
	spaceWeb
	// spaceAnySource 在单个参数里接受块或文档句柄（read_document 的 id）。
	// 仅解码：裸 "id" 键从不注册新源——其含义因工具而异。
	spaceAnySource
)

// sourceKeySpaces 是源编解码器所能理解的携带 ID 键的唯一总表。
// 同时驱动句柄注册（registerSourceIDByKey）与句柄形态值的解码门
// （walkJSON），注册与解码因此不会漂移。toolHandlePolicies 的
// sourceIDKeys 集合引用的每个键都必须出现在这里（由测试强制）。
var sourceKeySpaces = map[string]sourceKeySpace{
	"chunk_id": spaceChunk, "faq_id": spaceChunk, "chunk_ids": spaceChunk, "faq_ids": spaceChunk,
	"knowledge_id": spaceDocument, "knowledge_ids": spaceDocument, "suspected_knowledge_ids": spaceDocument,
	"source_refs":    spaceDocumentRef,
	"knowledge_base": spaceKnowledgeBase, "knowledge_base_id": spaceKnowledgeBase,
	"knowledge_base_ids": spaceKnowledgeBase, "kb_id": spaceKnowledgeBase, "kb_ids": spaceKnowledgeBase,
	"source_knowledge_base_id": spaceKnowledgeBase,
	"url":                      spaceWeb, "urls": spaceWeb,
	"id": spaceAnySource,
}
