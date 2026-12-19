// sources.go is the source-reference half of the model-context registry:
// request-local chunk://N, doc://N, kb://N and url://N handles for chunks,
// documents, knowledge bases and web pages, plus the tool-argument codec that
// maps them back to durable
// identifiers. Request lifecycles use Registry so source and resource handles
// cannot be encoded or decoded out of order.
package modelcontext

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

type ChunkReference struct {
	ChunkID         string
	KnowledgeID     string
	KnowledgeBaseID string
	DocumentTitle   string
	ChunkIndex      int
	ChunkType       string
}

// webMeta is the per-web-page metadata stored next to the raw URL.
type webMeta struct {
	title string
}

// sourceRegistry is scoped to one assistant response (including every Agent tool
// round). Handles are never persisted or accepted across requests.
type sourceRegistry struct {
	citationsEnabled bool
	// Addressable IDs from history, directory entries, and tool arguments are
	// not evidence until a current tool result supplies the source.
	citable sync.Map // handle -> true; registrations may run concurrently

	chunks *handleTable[ChunkReference]
	docs   *handleTable[struct{}]
	kbs    *handleTable[struct{}]
	webs   *handleTable[webMeta]
}

func newSourceRegistry(citationsEnabled ...bool) *sourceRegistry {
	enabled := true
	if len(citationsEnabled) > 0 {
		enabled = citationsEnabled[0]
	}
	return &sourceRegistry{
		citationsEnabled: enabled,
		chunks:           newHandleTable[ChunkReference](chunkHandlePrefix, 0, 1),
		docs:             newHandleTable[struct{}](docHandlePrefix, 0, 1),
		kbs:              newHandleTable[struct{}](kbHandlePrefix, 0, 1),
		webs:             newHandleTable[webMeta](webHandlePrefix, 0, 1),
	}
}

func (r *sourceRegistry) Count() int {
	if r == nil {
		return 0
	}
	return r.chunks.size() + r.webs.size()
}

// knownHandle implements the shared guard for handle-shaped registration
// input: a model-emitted handle is echoed back only when it already exists,
// and is never accepted as a new durable identity.
func knownHandle[M any](table *handleTable[M], id string) string {
	handle := canonicalSourceHandle(id)
	if table.has(handle) {
		return handle
	}
	return ""
}

func (r *sourceRegistry) RegisterChunk(ref ChunkReference) string {
	return r.registerChunk(ref, true)
}

func (r *sourceRegistry) registerChunk(ref ChunkReference, evidence bool) string {
	if r == nil {
		return ""
	}
	ref.ChunkID = strings.TrimSpace(ref.ChunkID)
	if ref.ChunkID == "" {
		return ""
	}
	if isSourceHandleShaped(ref.ChunkID) {
		return knownHandle(r.chunks, ref.ChunkID)
	}
	handle := r.chunks.register(ref.ChunkID, ref.ChunkID, ref, mergeChunkReference)
	if evidence {
		r.citable.Store(handle, true)
	}
	return handle
}

func mergeChunkReference(dst *ChunkReference, src ChunkReference) {
	if dst.KnowledgeID == "" {
		dst.KnowledgeID = src.KnowledgeID
	}
	if dst.KnowledgeBaseID == "" {
		dst.KnowledgeBaseID = src.KnowledgeBaseID
	}
	if dst.DocumentTitle == "" {
		dst.DocumentTitle = src.DocumentTitle
	}
	if dst.ChunkIndex == 0 {
		dst.ChunkIndex = src.ChunkIndex
	}
	if dst.ChunkType == "" {
		dst.ChunkType = src.ChunkType
	}
}

func (r *sourceRegistry) RegisterDocument(id string) string {
	id = strings.TrimSpace(id)
	if r == nil || id == "" {
		return ""
	}
	if isSourceHandleShaped(id) {
		return knownHandle(r.docs, id)
	}
	return r.docs.register(id, id, struct{}{}, nil)
}

func (r *sourceRegistry) RegisterKnowledgeBase(id string) string {
	id = strings.TrimSpace(id)
	if r == nil || id == "" {
		return ""
	}
	if isSourceHandleShaped(id) {
		return knownHandle(r.kbs, id)
	}
	return r.kbs.register(id, id, struct{}{}, nil)
}

func (r *sourceRegistry) RegisterWeb(rawURL, title string) string {
	return r.registerWeb(rawURL, title, true)
}

func (r *sourceRegistry) registerWeb(rawURL, title string, evidence bool) string {
	rawURL = strings.TrimSpace(rawURL)
	if r == nil || rawURL == "" {
		return ""
	}
	if isSourceHandleShaped(rawURL) {
		return knownHandle(r.webs, rawURL)
	}
	// Dedup on the canonical (fragment-stripped) URL while decoding back to
	// the raw URL the model was originally shown.
	handle := r.webs.register(canonicalWebURL(rawURL), rawURL, webMeta{title: title}, func(dst *webMeta, src webMeta) {
		if dst.title == "" && src.title != "" {
			dst.title = src.title
		}
	})
	if evidence {
		r.citable.Store(handle, true)
	}
	return handle
}

func canonicalWebURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimSpace(raw)
	}
	parsed.Fragment = ""
	return parsed.String()
}

func (r *sourceRegistry) RegisterSearchResults(results []*SearchResult) {
	for _, result := range results {
		if result == nil {
			continue
		}
		r.RegisterDocument(result.KnowledgeID)
		r.RegisterKnowledgeBase(result.KnowledgeBaseID)
		r.RegisterChunk(ChunkReference{
			ChunkID:         result.ID,
			KnowledgeID:     result.KnowledgeID,
			KnowledgeBaseID: result.KnowledgeBaseID,
			DocumentTitle:   firstNonEmpty(result.KnowledgeTitle, result.KnowledgeFilename),
			ChunkIndex:      result.ChunkIndex,
			ChunkType:       result.ChunkType,
		})
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func (r *sourceRegistry) ChunkHandle(id string) string {
	handle, _ := r.chunks.handleForKey(id)
	return handle
}

// toolArgumentPolicy decides whether a source-bearing JSON key belongs to a
// particular tool contract. Request lifecycles always pass the per-tool policy
// (sourceArgumentAllowed); a nil policy allows every key and exists only for
// package-internal replay paths that predate per-tool contracts.
type toolArgumentPolicy func(toolName, key string) bool

// 适配偏差 D-KB-T-7（spec 2026-12-30-kb-title-weknora-alignment）：
// DecodeToolCallsWithPolicy/UnresolvedToolHandlesWithPolicy/collectUnresolvedToolHandles/
// EncodeMessagesWithPolicies/registerToolArguments/registerToolArgumentValue/
// decodeJSONWithPolicy/walkJSON 为 agent 工具循环消费面（tool_policy 白名单/
// resources 链），本仓检索面无调用方，不移植；toolArgumentPolicy 类型随之删除。

// registerSourceIDByKey is the single key→source-space dispatch used for tool
// arguments, structured tool results, and database rows. It is driven by
// sourceKeySpaces — the same table that gates handle decode — so the recognized
// key set (and the http/https guard for web references) cannot drift between
// registration and decoding.
func (r *sourceRegistry) registerSourceIDByKey(key, value string, evidence bool) {
	value = strings.TrimSpace(value)
	if _, id, ok := parseDurableURI(value); ok {
		value = id
	}
	if value == "" || isSourceHandleShaped(value) {
		return
	}
	space, ok := sourceKeySpaces[strings.ToLower(key)]
	if !ok {
		return
	}
	switch space {
	case spaceChunk:
		r.registerChunk(ChunkReference{ChunkID: value}, evidence)
	case spaceDocument:
		r.RegisterDocument(value)
	case spaceDocumentRef:
		// Stored refs use "knowledgeID|title"; only the ID part is durable.
		r.RegisterDocument(WikiSourceKnowledgeID(value))
	case spaceKnowledgeBase:
		r.RegisterKnowledgeBase(value)
	case spaceWeb:
		// Only public web pages become web references. Internal schemes
		// (res://, storage providers) must never enter the web handle space,
		// where CompactKnownText would rewrite them a second time.
		if parsed, err := url.Parse(value); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") {
			r.registerWeb(value, "", evidence)
		}
	case spaceAnySource:
		// Decode-only: a bare "id" never registers a new source.
	}
}

func (r *sourceRegistry) handleForDurable(real string) string {
	if handle, ok := r.chunks.handleForKey(real); ok {
		return handle
	}
	if handle, ok := r.docs.handleForKey(real); ok {
		return handle
	}
	if handle, ok := r.kbs.handleForKey(real); ok {
		return handle
	}
	if handle, ok := r.webs.handleForKey(canonicalWebURL(real)); ok {
		return handle
	}
	return ""
}

func (r *sourceRegistry) durableForHandle(handle string) string {
	_, durable, _, ok := r.resolveSourceHandle(handle)
	if !ok {
		return ""
	}
	return durable
}

// CompactKnownText is intentionally limited to identifiers already registered
// from structured runtime/tool data, plus explicit weknora:// URIs. It is used
// for metadata envelopes, not arbitrary retrieved prose.
func (r *sourceRegistry) CompactKnownText(text string) string {
	if r == nil || text == "" {
		return text
	}
	// URIs first: their embedded IDs must become one handle, not "weknora://kb/kb://1".
	text = r.EncodeDurableURIs(text)
	// The snapshot spans all four source tables and is sorted longest-value
	// first GLOBALLY: a web URL may contain a registered document UUID as a
	// substring, so per-table passes could corrupt the longer value.
	pairs := r.chunks.pairs()
	pairs = append(pairs, r.docs.pairs()...)
	pairs = append(pairs, r.kbs.pairs()...)
	pairs = append(pairs, r.webs.pairs()...)
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i].value) > len(pairs[j].value) })
	for _, item := range pairs {
		if item.value != "" {
			text = strings.ReplaceAll(text, item.value, item.handle)
		}
	}
	return text
}

var webPageHeaderRE = regexp.MustCompile(`<page id="(url://[1-9][0-9]*)"[^>]*>`)

var webPageURLAttrRE = regexp.MustCompile(` url="[^"]*"`)
