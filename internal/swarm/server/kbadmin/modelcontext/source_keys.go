package modelcontext

// source_keys.go ID 键空间分类表（WK tool_policy.go:21-52 忠实抽取——
// 本包 sources.go registerSourceIDByKey / model_output.go
// registerStructuredReferences / walkJSON 解码门共消费；toolHandlePolicy
// 白名单机制属 agent 工具循环面不移植，偏差 D-KB-T-7）。

// sourceKeySpace identifies which source-handle space an ID-bearing JSON key
// belongs to.
type sourceKeySpace int

const (
	spaceChunk sourceKeySpace = iota
	spaceDocument
	spaceDocumentRef // "knowledgeID|title" stored refs; only the ID is durable
	spaceKnowledgeBase
	spaceWeb
	// spaceAnySource accepts a chunk or a document handle in one argument
	// (read_document's id). It is decode-only: registration never learns a
	// source from a bare "id" key, whose meaning differs from tool to tool.
	spaceAnySource
)

// sourceKeySpaces is the single table of ID-bearing keys the source codec
// understands. It drives both handle registration (registerSourceIDByKey) and
// the handle-shaped-value decode gate (walkJSON), so registration and decoding
// cannot drift apart. Every key referenced by a toolHandlePolicies sourceIDKeys
// set must appear here (enforced by a test).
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
