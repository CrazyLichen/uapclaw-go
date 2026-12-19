// Package modelcontext owns every request-local handle exposed to a language
// model. Application code should use Registry instead of coordinating source
// references and durable-resource codecs independently.
//
// Its boundaries are deliberate:
//   - UUIDs, wiki slugs, URLs, and resource:// handles are durable identities.
//   - kb://N, doc://N, chunk://N, url://N, iN, res://NNNN and ref-N values are
//     temporary model handles; weknora:// URIs are their durable text form.
//   - temporary handles are never persisted or accepted outside their registry.
//   - every model response is decoded before tools, storage, or UI consume it.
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

// Registry is the single request-scoped boundary between durable application
// identities and temporary model handles.
//
// Durable resource references are encoded before source identifiers. This
// ordering is intentionally private: summary/<knowledge-id> wiki slugs must be
// protected as one resource-like handle before the embedded document ID can be
// compacted to doc://N. Callers therefore cannot accidentally reverse the codecs.
type Registry struct {
	sources *sourceRegistry
	// 适配偏差 D-KB-T-7：resources/issues/mcpServers/mcpTools 四路属
	// resources/MCP/agent 工具循环面，不移植。
}

// NewRegistry creates a registry for one model request/Agent execution.
func NewRegistry(citationsEnabled bool) *Registry {
	return &Registry{
		sources: newSourceRegistry(citationsEnabled),
	}
}

// ProtocolPrompt returns the system-owned model handle and citation protocol.
func (r *Registry) ProtocolPrompt() string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.ProtocolPrompt() + resourceHandleProtocolPrompt +
		"\nMCP routing uses request-local msN server IDs and mtN tool references. " +
		"Copy them exactly from the directory or describe result; never invent them.\n"
}

// StreamDecoder creates one ordered decoder for a response text channel.
func (r *Registry) StreamDecoder() *StreamDecoder {
	if r == nil {
		return &StreamDecoder{}
	}
	return &StreamDecoder{
		sources: newCitationStreamExpander(r.sources),
		handles: newSourceHandleStreamDecoder(r.sources),
	}
}

func (r *Registry) RegisterChunk(ref ChunkReference) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.RegisterChunk(ref)
}

// RegisterContextChunk makes a directory entry addressable by tools without
// allowing it to substantiate an answer before retrieval.
func (r *Registry) RegisterContextChunk(ref ChunkReference) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.registerChunk(ref, false)
}

func (r *Registry) RegisterDocument(id string) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.RegisterDocument(id)
}

func (r *Registry) RegisterKnowledgeBase(id string) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.RegisterKnowledgeBase(id)
}

func (r *Registry) RegisterWeb(rawURL, title string) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.RegisterWeb(rawURL, title)
}

func (r *Registry) RegisterSearchResults(results []*SearchResult) {
	if r == nil || r.sources == nil {
		return
	}
	r.sources.RegisterSearchResults(results)
}

func (r *Registry) ChunkHandle(id string) string {
	if r == nil || r.sources == nil {
		return ""
	}
	return r.sources.ChunkHandle(id)
}

// CompactKnownText replaces only previously registered durable source IDs.
func (r *Registry) CompactKnownText(text string) string {
	if r == nil || r.sources == nil {
		return text
	}
	return r.sources.CompactKnownText(text)
}

// ModelToolResult renders a tool result using registered model handles.
func (r *Registry) ModelToolResult(result *ToolResult) string {
	return r.ModelToolResultForTool("", result)
}

// ModelToolResultForTool renders a result and applies any explicit private-ID
// policy owned by that built-in tool family.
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
	// Protect durable resources and UUID-bearing summary slugs before the
	// source codec sees any embedded document IDs. Encode once more afterwards
	// for resource references rendered from structured ToolResult.Data.
	copyResult := *result
	// Error text is encoded on the same path as Output: a failed tool call
	// routinely echoes the offending argument, so a raw durable ID would leak
	// through the error branch of an otherwise handle-only tool.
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
	// Even tools without structured source results can surface a known durable
	// ID in validation errors or status text. Compact only explicitly declared
	// built-ins; dynamic MCP output remains fully opaque.
	modelOutput = r.sources.CompactKnownText(modelOutput)
	return modelOutput + outputFilesPrompt(result)
}

func outputFilesPrompt(result *ToolResult) string {
	if result == nil || result.OutputFiles == nil {
		return ""
	}
	if len(result.OutputFiles) == 0 {
		return "\nOutput files: none identified by this call."
	}
	return "\nOutput files: `" + strings.Join(result.OutputFiles, "`, `") + "`"
}
