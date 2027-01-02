package modelcontext

import (
	"fmt"
	"regexp"
	"sync"
)

// handleTable 是所有模型句柄空间背后的唯一双向原语：chunk://N、doc://N、
// kb://N、url://N 源句柄、iN issue 句柄、res://NNNN 资源句柄，以及经
// HandleTable 暴露的 ref-N / c000 摄取句柄。
//
// 它把持久去重键映射为顺序分配的句柄，并在同一把锁下保存持久值与可选
// 元数据，因此绝不会看到"可解析却缺元数据"的句柄。键与值可以不同
// （web 引用按规范化 URL 去重，但解码回原始 URL）。条目永不删除，
// 使计数器等价于历史上的 len(map)+1 分配，句柄编号在表的生命周期内稳定。
type handleTable[M any] struct {
	mu            sync.RWMutex
	prefix        string
	width         int
	next          int
	handleByKey   map[string]string
	entryByHandle map[string]*handleEntry[M]
}

// handleEntry 一个句柄对应的条目（持久值、原始值及词边界匹配正则）。
type handleEntry[M any] struct {
	value       string // 句柄解码回的持久值
	meta        M
	wordBounded *regexp.Regexp
}

// handlePair 是供文本编解码器（压缩/解码）使用的快照行。
type handlePair struct {
	value  string
	handle string
	// wordBounded 只在词边界上匹配句柄。注册时编译一次：
	// DecodeKnownText 对每个流式分块都要跑，逐句柄逐分块重编译曾是主要开销。
	wordBounded *regexp.Regexp
}

// newHandleTable 创建 c1（prefix="c"、width=0、start=1）、c000
// （prefix="c"、width=3、start=0）或 res://0001（prefix="res://"、
// width=4、start=1）之类的句柄空间。
func newHandleTable[M any](prefix string, width, start int) *handleTable[M] {
	return &handleTable[M]{
		prefix:        prefix,
		width:         width,
		next:          start,
		handleByKey:   make(map[string]string),
		entryByHandle: make(map[string]*handleEntry[M]),
	}
}

// register 返回分配给 key 的句柄，首次使用时分配下一个。
// value 是句柄解码回的目标；merge 非 nil 时把重复注册的元数据折叠进
// 既有条目。
func (t *handleTable[M]) register(key, value string, meta M, merge func(dst *M, src M)) string {
	if t == nil || key == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if handle, ok := t.handleByKey[key]; ok {
		if merge != nil {
			merge(&t.entryByHandle[handle].meta, meta)
		}
		return handle
	}
	number := fmt.Sprintf("%d", t.next)
	if t.width > 0 {
		number = fmt.Sprintf("%0*d", t.width, t.next)
	}
	t.next++
	handle := t.prefix + number
	t.handleByKey[key] = handle
	t.entryByHandle[handle] = &handleEntry[M]{
		value:       value,
		meta:        meta,
		wordBounded: regexp.MustCompile(`\b` + regexp.QuoteMeta(handle) + `\b`),
	}
	return handle
}

// handleForKey 返回既有句柄，不分配新的。
func (t *handleTable[M]) handleForKey(key string) (string, bool) {
	if t == nil {
		return "", false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	handle, ok := t.handleByKey[key]
	return handle, ok
}

// resolve 返回已知句柄的持久值与元数据快照。
func (t *handleTable[M]) resolve(handle string) (string, M, bool) {
	var zero M
	if t == nil {
		return "", zero, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	entry, ok := t.entryByHandle[handle]
	if !ok {
		return "", zero, false
	}
	return entry.value, entry.meta, true
}

// has 报告句柄是否存在于本表。
func (t *handleTable[M]) has(handle string) bool {
	if t == nil {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	_, ok := t.entryByHandle[handle]
	return ok
}

// size 返回句柄表当前记录的条目数（并发安全）。
func (t *handleTable[M]) size() int {
	if t == nil {
		return 0
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.entryByHandle)
}

// pairs 返回供文本编解码器使用的 value/handle 快照。
// 排序由调用方决定（如压缩时按 value 长度降序）。
func (t *handleTable[M]) pairs() []handlePair {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]handlePair, 0, len(t.entryByHandle))
	for handle, entry := range t.entryByHandle {
		out = append(out, handlePair{
			value:       entry.value,
			handle:      handle,
			wordBounded: entry.wordBounded,
		})
	}
	return out
}
