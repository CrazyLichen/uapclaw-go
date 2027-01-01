// sources.go 是模型上下文 registry 的源引用半区：请求级的 chunk://N、
// doc://N、kb://N、url://N 句柄分别对应块、文档、知识库与 web 页面，
// 外加把它们映射回持久标识符的工具参数编解码器。
// 请求生命周期统一走 Registry，源句柄与资源句柄因此不可能被乱序编码或
// 解码。
package modelcontext

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// ChunkReference 知识库块的引用信息（工具结果引用块时携带的标识与来源字段）。
type ChunkReference struct {
	ChunkID         string
	KnowledgeID     string
	KnowledgeBaseID string
	DocumentTitle   string
	ChunkIndex      int
	ChunkType       string
}

// webMeta 是每个 web 页面在原始 URL 旁保存的元数据。
type webMeta struct {
	title string
}

// sourceRegistry 的作用域是一次 assistant 响应（含全部 Agent 工具轮次）。
// 句柄绝不持久化，也不跨请求接受。
type sourceRegistry struct {
	citationsEnabled bool
	// 来自历史、目录条目与工具参数的可寻址 ID，在当前工具结果提供来源之前
	// 不算证据。
	citable sync.Map // handle -> true; registrations may run concurrently

	chunks *handleTable[ChunkReference]
	docs   *handleTable[struct{}]
	kbs    *handleTable[struct{}]
	webs   *handleTable[webMeta]
}

// newSourceRegistry 创建来源注册表，可指定是否启用引用。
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

// Count 返回已注册来源数量。
func (r *sourceRegistry) Count() int {
	if r == nil {
		return 0
	}
	return r.chunks.size() + r.webs.size()
}

// knownHandle 实现句柄形态注册输入的共用守卫：模型回显的句柄只有在已存在
// 时才原样返回，绝不作为新的持久身份被接受。
func knownHandle[M any](table *handleTable[M], id string) string {
	handle := canonicalSourceHandle(id)
	if table.has(handle) {
		return handle
	}
	return ""
}

// RegisterChunk 注册知识块引用并返回其句柄。
func (r *sourceRegistry) RegisterChunk(ref ChunkReference) string {
	return r.registerChunk(ref, true)
}

// registerChunk 注册知识块引用，可选标记为证据。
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

// mergeChunkReference 将来源信息合并进目标块引用。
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

// RegisterDocument 注册文档并返回其句柄。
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

// RegisterKnowledgeBase 注册知识库并返回其句柄。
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

// RegisterWeb 注册网页来源并返回其句柄。
func (r *sourceRegistry) RegisterWeb(rawURL, title string) string {
	return r.registerWeb(rawURL, title, true)
}

// registerWeb 注册网页来源，可选标记为证据。
func (r *sourceRegistry) registerWeb(rawURL, title string, evidence bool) string {
	rawURL = strings.TrimSpace(rawURL)
	if r == nil || rawURL == "" {
		return ""
	}
	if isSourceHandleShaped(rawURL) {
		return knownHandle(r.webs, rawURL)
	}
	// 按规范化（去掉 fragment）的 URL 去重，解码时还原为模型最初看到的
	// 原始 URL。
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

// canonicalWebURL 规范化网页 URL。
func canonicalWebURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimSpace(raw)
	}
	parsed.Fragment = ""
	return parsed.String()
}

// RegisterSearchResults 批量注册搜索结果。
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

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// ChunkHandle 返回指定知识块的句柄。
func (r *sourceRegistry) ChunkHandle(id string) string {
	handle, _ := r.chunks.handleForKey(id)
	return handle
}

// toolArgumentPolicy 决定携带源的 JSON 键是否属于某个工具契约。
// 请求生命周期始终传入逐工具策略（sourceArgumentAllowed）；
// nil 策略放行全部键，仅为早于逐工具契约的包内回放路径而存在。
type toolArgumentPolicy func(toolName, key string) bool

// 适配偏差 D-KB-T-7（spec 2026-12-30-kb-title-weknora-alignment）：
// DecodeToolCallsWithPolicy/UnresolvedToolHandlesWithPolicy/collectUnresolvedToolHandles/
// EncodeMessagesWithPolicies/registerToolArguments/registerToolArgumentValue/
// decodeJSONWithPolicy/walkJSON 为 agent 工具循环消费面（tool_policy 白名单/
// resources 链），本仓检索面无调用方，不移植；toolArgumentPolicy 类型随之删除。

// registerSourceIDByKey 是工具参数、结构化工具结果与数据库行共用的
// 唯一 key→源空间分派。由 sourceKeySpaces 驱动——与门禁句柄解码的是
// 同一张表，因此识别的键集合（及 web 引用的 http/https 守卫）
// 在注册与解码之间不会漂移。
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
		// 存量 ref 使用 "knowledgeID|title"，只有 ID 部分是持久的。
		r.RegisterDocument(WikiSourceKnowledgeID(value))
	case spaceKnowledgeBase:
		r.RegisterKnowledgeBase(value)
	case spaceWeb:
		// 只有公共 web 页面才成为 web 引用。内部 scheme（res://、存储提供方）
		// 绝不能进入 web 句柄空间，否则 CompactKnownText 会对它们二次改写。
		if parsed, err := url.Parse(value); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") {
			r.registerWeb(value, "", evidence)
		}
	case spaceAnySource:
		// 仅解码：裸 "id" 永不注册新源。
	}
}

// handleForDurable 为持久化 ID 生成稳定句柄。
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

// durableForHandle 返回句柄对应的持久标识（解析失败时返回空串）。
func (r *sourceRegistry) durableForHandle(handle string) string {
	_, durable, _, ok := r.resolveSourceHandle(handle)
	if !ok {
		return ""
	}
	return durable
}

// CompactKnownText 刻意只限于替换已从结构化运行时/工具数据注册的标识符，
// 外加显式的 weknora:// URI。用于元数据信封，不用于任意检索到的散文。
func (r *sourceRegistry) CompactKnownText(text string) string {
	if r == nil || text == "" {
		return text
	}
	// 先处理 URI：其内嵌 ID 必须变成一个句柄，而不是 "weknora://kb/kb://1"。
	text = r.EncodeDurableURIs(text)
	// 快照横跨全部四个源表，并按 value 长度全局降序排序：
	// 一个 web URL 里可能内嵌已注册的文档 UUID 作为子串，
	// 逐表处理会破坏更长的值。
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
