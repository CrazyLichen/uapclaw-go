package modelcontext

// source_text.go 管理源句柄的文本语法。句柄带 scheme 形态
// （kb://N、doc://N、chunk://N、url://N），不会与 "B1"、"W6" 这类散文冲突；
// 正因如此，模型写出的任何文本——推理、答案、自由文本工具参数——都可以
// 安全地解码，而不限于固定的 ID 字段清单。
//
// 持久文本形态是解码后的句柄在 ID 字段之外的样子：
// web 页面变成其 URL，工作区对象变成 weknora:// URI，
// 后续请求再把它编码回自己的句柄。
import (
	"regexp"
	"strings"
)

const (
	chunkHandlePrefix = "chunk://"
	docHandlePrefix   = "doc://"
	kbHandlePrefix    = "kb://"
	webHandlePrefix   = "url://"

	durableURIScheme = "weknora://"
)

const (
	durableKindKnowledgeBase = "kb"
	durableKindDocument      = "doc"
	durableKindChunk         = "chunk"
)

var sourceHandlePrefixes = []string{chunkHandlePrefix, docHandlePrefix, kbHandlePrefix, webHandlePrefix}

// sourceHandleTokenRE 查找 scheme 形态的 token。token 主体在标识符字符上
// 贪婪匹配并交由代码校验，因此 "url://3a" 不会被误认成 url://3 加正文。
var sourceHandleTokenRE = regexp.MustCompile(`(?i)\b(?:chunk|doc|kb|url)://[0-9A-Za-z_\-]*`)

var sourceHandleNumberRE = regexp.MustCompile(`^[1-9][0-9]*$`)

// legacySourceHandleRE 是 scheme 出现之前的 cN/dN/bN/wN 语法。
// 只在声明的 ID 字段的整值处接受，在那里它不可能是一段散文。
var legacySourceHandleRE = regexp.MustCompile(`(?i)^([cdbw])([1-9][0-9]*)$`)

var legacyHandlePrefixes = map[byte]string{
	'c': chunkHandlePrefix, 'd': docHandlePrefix, 'b': kbHandlePrefix, 'w': webHandlePrefix,
}

var durableURIRE = regexp.MustCompile(`(?i)weknora://(kb|doc|chunk)/([0-9A-Za-z][0-9A-Za-z_\-]*)`)

// parseSourceHandleToken 返回一个 scheme 形态 token 的规范句柄；
// token 主体不是正整数时返回 ""。
func parseSourceHandleToken(token string) string {
	lower := strings.ToLower(token)
	for _, prefix := range sourceHandlePrefixes {
		if strings.HasPrefix(lower, prefix) && sourceHandleNumberRE.MatchString(lower[len(prefix):]) {
			return lower
		}
	}
	return ""
}

// canonicalSourceHandle 在 value 恰好是现行或旧版语法下的一个源句柄时，
// 返回规范句柄。
func canonicalSourceHandle(value string) string {
	value = strings.TrimSpace(value)
	if handle := parseSourceHandleToken(value); handle != "" {
		return handle
	}
	if match := legacySourceHandleRE.FindStringSubmatch(value); len(match) == 3 {
		return legacyHandlePrefixes[strings.ToLower(match[1])[0]] + match[2]
	}
	return ""
}

// isSourceHandleShaped 判断字符串是否为合法的来源句柄形态。
func isSourceHandleShaped(value string) bool {
	return canonicalSourceHandle(value) != ""
}

// durableURI 把工作区对象渲染为其持久文本形态。
func durableURI(kind, id string) string {
	return durableURIScheme + kind + "/" + id
}

// parseDurableURI 在 value 恰好是一个 weknora:// URI 时返回 kind 与 ID。
func parseDurableURI(value string) (kind, id string, ok bool) {
	value = strings.TrimSpace(value)
	match := durableURIRE.FindStringSubmatch(value)
	if len(match) != 3 || match[0] != value {
		return "", "", false
	}
	return strings.ToLower(match[1]), match[2], true
}

// resolveSourceHandle 返回句柄背后的持久值及其所属表。
func (r *sourceRegistry) resolveSourceHandle(handle string) (prefix, durable string, chunk ChunkReference, ok bool) {
	if r == nil {
		return "", "", ChunkReference{}, false
	}
	handle = canonicalSourceHandle(handle)
	switch {
	case strings.HasPrefix(handle, chunkHandlePrefix):
		durable, chunk, ok = r.chunks.resolve(handle)
		return chunkHandlePrefix, durable, chunk, ok
	case strings.HasPrefix(handle, docHandlePrefix):
		durable, _, ok = r.docs.resolve(handle)
		return docHandlePrefix, durable, ChunkReference{}, ok
	case strings.HasPrefix(handle, kbHandlePrefix):
		durable, _, ok = r.kbs.resolve(handle)
		return kbHandlePrefix, durable, ChunkReference{}, ok
	case strings.HasPrefix(handle, webHandlePrefix):
		durable, _, ok = r.webs.resolve(handle)
		return webHandlePrefix, durable, ChunkReference{}, ok
	}
	return "", "", ChunkReference{}, false
}

// durableTextForHandle 是句柄在存储或转发文本中的形态：
// web 页面为 URL，工作区对象为 weknora:// URI。
func (r *sourceRegistry) durableTextForHandle(handle string) string {
	prefix, durable, _, ok := r.resolveSourceHandle(handle)
	if !ok {
		return ""
	}
	switch prefix {
	case chunkHandlePrefix:
		return durableURI(durableKindChunk, durable)
	case docHandlePrefix:
		return durableURI(durableKindDocument, durable)
	case kbHandlePrefix:
		return durableURI(durableKindKnowledgeBase, durable)
	default:
		return durable
	}
}

// rewriteHandleTokens 按回调重写文本中的来源句柄 token。
func (r *sourceRegistry) rewriteHandleTokens(text string, rewrite func(token, handle string) string) string {
	if text == "" || !strings.Contains(text, "://") {
		return text
	}
	return sourceHandleTokenRE.ReplaceAllStringFunc(text, func(token string) string {
		handle := parseSourceHandleToken(token)
		if handle == "" {
			return token
		}
		return rewrite(token, handle)
	})
}

// DecodeDurableText 把自由文本中所有已注册句柄还原为持久文本形态。
// 未知句柄保留原样，交由调用方拒绝。
func (r *sourceRegistry) DecodeDurableText(text string) string {
	if r == nil {
		return text
	}
	return r.rewriteHandleTokens(text, func(token, handle string) string {
		if durable := r.durableTextForHandle(handle); durable != "" {
			return durable
		}
		return token
	})
}

// DecodeBareText 把已注册句柄还原为裸持久值。
// SQL 这类结构化表达式需要裸 ID 而非 URI。
func (r *sourceRegistry) DecodeBareText(text string) string {
	if r == nil {
		return text
	}
	return r.rewriteHandleTokens(text, func(token, handle string) string {
		if durable := r.durableForHandle(handle); durable != "" {
			return durable
		}
		return token
	})
}

// UnresolvedTextHandles 报告没有任何表支撑的句柄形态 token。
func (r *sourceRegistry) UnresolvedTextHandles(text string) []string {
	var unresolved []string
	r.rewriteHandleTokens(text, func(token, handle string) string {
		if r == nil || r.durableForHandle(handle) == "" {
			unresolved = append(unresolved, handle)
		}
		return token
	})
	return unresolved
}

// EncodeDurableURIs 把 weknora:// URI 替换为本请求的句柄。
// 注册只是让对象可寻址；工具对收到的每个持久 ID 仍要自行鉴权。
func (r *sourceRegistry) EncodeDurableURIs(text string) string {
	if r == nil || text == "" || !strings.Contains(strings.ToLower(text), durableURIScheme) {
		return text
	}
	return durableURIRE.ReplaceAllStringFunc(text, func(uri string) string {
		match := durableURIRE.FindStringSubmatch(uri)
		if handle := r.registerDurable(strings.ToLower(match[1]), match[2]); handle != "" {
			return handle
		}
		return uri
	})
}

// registerDurable 按持久类型注册来源，返回模型句柄。
func (r *sourceRegistry) registerDurable(kind, id string) string {
	switch kind {
	case durableKindKnowledgeBase:
		return r.RegisterKnowledgeBase(id)
	case durableKindDocument:
		return r.RegisterDocument(id)
	case durableKindChunk:
		return r.registerChunk(ChunkReference{ChunkID: id}, false)
	}
	return ""
}

// ExpandHandleText 把用户可见文本中的句柄渲染出来。工作区对象变成客户端
// 可解析的 weknora:// 链接，web 页面变成其 URL；块在其仍是当前证据时变成
// 引用标注，否则变成其文档。未知句柄直接丢弃，与未知 <ref/> 标签一致。
func (r *sourceRegistry) ExpandHandleText(text string) string {
	if r == nil {
		return text
	}
	return r.rewriteHandleTokens(text, func(_, handle string) string {
		prefix, _, chunk, ok := r.resolveSourceHandle(handle)
		if !ok {
			return ""
		}
		if prefix != chunkHandlePrefix {
			return r.durableTextForHandle(handle)
		}
		if tag := r.citationTag(handle); tag != "" {
			return tag
		}
		if chunk.KnowledgeID != "" {
			return durableURI(durableKindDocument, chunk.KnowledgeID)
		}
		return ""
	})
}

// sourceHandleHoldLen 是流式输出必须扣住的尾部字节数——
// 下一个 provider 分块仍可能把它补全成一个句柄。
func sourceHandleHoldLen(combined string) int {
	lower := strings.ToLower(combined)
	hold := 0
	for _, prefix := range sourceHandlePrefixes {
		if idx := strings.LastIndex(lower, prefix); idx >= 0 && atTokenBoundary(lower, idx) {
			if rest := lower[idx+len(prefix):]; rest == "" || allDigits(rest) {
				hold = max(hold, len(lower)-idx)
			}
		}
		for n := 1; n < len(prefix); n++ {
			start := len(lower) - n
			if start >= 0 && strings.HasSuffix(lower, prefix[:n]) && atTokenBoundary(lower, start) {
				hold = max(hold, n)
			}
		}
	}
	return hold
}

// atTokenBoundary 判断下标处是否处于 token 边界（前一个字节不是标识符字符）。
func atTokenBoundary(text string, idx int) bool {
	if idx == 0 {
		return true
	}
	previous := text[idx-1]
	isIdentifierByte := previous >= 'a' && previous <= 'z' || previous >= 'A' && previous <= 'Z' ||
		previous >= '0' && previous <= '9' || previous == '_'
	return !isIdentifierByte
}

// sourceHandleStreamDecoder 展开被 provider 分块切断的句柄。
type sourceHandleStreamDecoder struct {
	hold streamHold
}

// newSourceHandleStreamDecoder 创建流式来源句柄解码器。
func newSourceHandleStreamDecoder(registry *sourceRegistry) *sourceHandleStreamDecoder {
	return &sourceHandleStreamDecoder{hold: streamHold{
		holdLen: sourceHandleHoldLen,
		emit:    registry.ExpandHandleText,
		flush:   registry.ExpandHandleText,
	}}
}

// Feed 送入一段文本，返回可安全输出的部分。
func (d *sourceHandleStreamDecoder) Feed(chunk string) string {
	if d == nil {
		return chunk
	}
	return d.hold.Feed(chunk)
}

// Flush 冲刷剩余缓冲文本。
func (d *sourceHandleStreamDecoder) Flush() string {
	if d == nil {
		return ""
	}
	return d.hold.Flush()
}
