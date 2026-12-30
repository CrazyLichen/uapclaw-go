// Package modelcontext 管理暴露给语言模型的全部请求级句柄。
// 应用代码应使用 Registry，而不是各自协调源引用与持久资源编解码。
//
// 包边界是刻意划定的：
//   - UUID、wiki slug、URL、resource:// 句柄是持久身份。
//   - kb://N、doc://N、chunk://N、url://N、iN、res://NNNN、ref-N 是
//     临时模型句柄；weknora:// URI 是其持久文本形态。
//   - 临时句柄绝不持久化，也不会在其所属 registry 之外被接受。
//   - 每一份模型响应在工具、存储或 UI 消费前都会先被解码。
package modelcontext

import (
	"strings"
)

const (
	ArgumentResolutionUnchanged         = "unchanged"
	ArgumentResolutionResolved          = "resolved"
	ArgumentResolutionPartiallyResolved = "partially_resolved"
	ArgumentResolutionUnresolved        = "unresolved"
)

const resourceHandleProtocolPrompt = `

## Resource handle protocol (system-owned)
Some durable resources and high-entropy Wiki slugs are represented by request-local res://NNNN handles. Wiki issues may use iN handles.
- Copy supplied handles exactly in links, images, and tool arguments; they refer only to the supplied resource versions.
- For downloadable deliverables generated in the session workspace, use sandbox:<file name>; ` +
	`never reuse or invent a resource handle. This download convention does not apply to ` +
	`editing installed skill files.`

// Registry 是持久应用身份与临时模型句柄之间唯一的请求级边界。
//
// 持久资源引用先于源标识符编码。该顺序是刻意私有的：
// summary/<knowledge-id> wiki slug 必须先作为资源型句柄保护起来，
// 内嵌的文档 ID 才能被压缩为 doc://N。调用方因此不可能误反两个编解码器
// 的次序。
type Registry struct {
	sources *sourceRegistry
	// 适配偏差 D-KB-T-7：resources/issues/mcpServers/mcpTools 四路属
	// resources/MCP/agent 工具循环面，不移植。
}

// NewRegistry 为一次模型请求/Agent 执行创建 registry。
func NewRegistry(citationsEnabled bool) *Registry {
	return &Registry{
		sources: newSourceRegistry(citationsEnabled),
	}
}

// ProtocolPrompt 返回系统拥有的模型句柄与引用协议。
func (r *Registry) ProtocolPrompt() string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.ProtocolPrompt() + resourceHandleProtocolPrompt +
		"\nMCP routing uses request-local msN server IDs and mtN tool references. " +
		"Copy them exactly from the directory or describe result; never invent them.\n"
}

// StreamDecoder 为响应文本通道创建一个有序解码器。
func (r *Registry) StreamDecoder() *StreamDecoder {
	if r == nil {
		return &StreamDecoder{}
	}
	return &StreamDecoder{
		sources: newCitationStreamExpander(r.sources),
		handles: newSourceHandleStreamDecoder(r.sources),
	}
}

// RegisterChunk 注册一个可被模型引用的检索片段，返回模型句柄。
func (r *Registry) RegisterChunk(ref ChunkReference) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.RegisterChunk(ref)
}

// RegisterContextChunk 让目录条目可被工具寻址，但不允许其在检索前
// 直接支撑答案。
func (r *Registry) RegisterContextChunk(ref ChunkReference) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.registerChunk(ref, false)
}

// RegisterDocument 注册文档 ID，返回模型句柄。
func (r *Registry) RegisterDocument(id string) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.RegisterDocument(id)
}

// RegisterKnowledgeBase 注册知识库 ID，返回模型句柄。
func (r *Registry) RegisterKnowledgeBase(id string) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.RegisterKnowledgeBase(id)
}

// RegisterWeb 注册一个网页来源，返回模型句柄。
func (r *Registry) RegisterWeb(rawURL, title string) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.RegisterWeb(rawURL, title)
}

// RegisterSearchResults 批量注册检索结果来源。
func (r *Registry) RegisterSearchResults(results []*SearchResult) {
	if r == nil || r.sources == nil {
		return
	}
	r.sources.RegisterSearchResults(results)
}

// ChunkHandle 将片段 ID 转为模型句柄（未注册返回空串）。
func (r *Registry) ChunkHandle(id string) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.ChunkHandle(id)
}

// CompactKnownText 只替换此前注册过的持久源 ID。
func (r *Registry) CompactKnownText(text string) string {
	if r == nil || r.sources == nil {
		return text
	}
	return r.sources.CompactKnownText(text)
}

// ModelToolResult 用注册的模型句柄渲染工具结果。
func (r *Registry) ModelToolResult(result *ToolResult) string {
	return r.ModelToolResultForTool("", result)
}

// ModelToolResultForTool 渲染结果并应用该内置工具族拥有的显式私有 ID 策略。
func (r *Registry) ModelToolResultForTool(toolName string, result *ToolResult) string {
	if result == nil {
		return ""
	}
	if r == nil || r.sources == nil {
		if result.Success {
			return result.Output + outputFilesPrompt(result)
		}
		return failedToolModelText(result.Output, result.Error) + outputFilesPrompt(result)
	}
	// 源编解码器看到任何内嵌文档 ID 之前，先保护持久资源与携带 UUID 的
	// summary slug。之后再对从结构化 ToolResult.Data 渲染出的资源引用
	// 补一次编码。
	copyResult := *result
	// 错误文本与 Output 走同一条编码路径：失败的工具调用通常会回显出错的
	// 参数，裸的持久 ID 会经由纯句柄工具的错误分支泄漏。
	// 适配偏差 D-KB-T-7：resources.EncodeText/encodeToolPrivateResult 随
	// resources 链删除——检索面 ToolResult 无私有资源引用。
	copyResult.Output = result.Output
	copyResult.Error = result.Error
	var modelOutput string
	// 适配：sourceOutputAllowed（tool_policy.go 不移植）对空 toolName 恒真
	// （WK tool_policy.go 空名走默认允许），检索面调用方恒传空名。
	if copyResult.Success {
		modelOutput = r.sources.ModelOutput(&copyResult)
	} else {
		modelOutput = failedToolModelText(copyResult.Output, copyResult.Error)
	}
	// 没有结构化源结果的工具也可能在校验错误或状态文本中带出已知持久 ID。
	// 只压缩显式声明的内置工具；动态 MCP 输出保持完全不透明。
	modelOutput = r.sources.CompactKnownText(modelOutput)
	return modelOutput + outputFilesPrompt(result)
}

// outputFilesPrompt 根据工具结果生成"输出文件"提示文本（无文件时提示 none）。
func outputFilesPrompt(result *ToolResult) string {
	if result == nil || result.OutputFiles == nil {
		return ""
	}
	if len(result.OutputFiles) == 0 {
		return "\nOutput files: none identified by this call."
	}
	return "\nOutput files: `" + strings.Join(result.OutputFiles, "`, `") + "`"
}
