package modelcontext

import (
	"sort"
	"strings"
)

// HandleTable 是类型化的、调用局部的双向映射，用于提示词需要为持久值
// 生成紧凑句柄的场景（wiki issue 的 iN 句柄、摄取的 ref-N slug 句柄、
// c000 引用批次句柄）。句柄绝不持久化；Resolve 先把模型输出还原为
// 持久值。它是 handleTable 的导出、词边界感知包装。
type HandleTable struct {
	table *handleTable[struct{}]
}

// NewHandleTable 创建 c000（prefix=c、width=3、start=0）或 ref-1
// （prefix=ref-、width=0、start=1）之类的句柄空间。
func NewHandleTable(prefix string, width, start int) *HandleTable {
	return &HandleTable{table: newHandleTable[struct{}](prefix, width, start)}
}

// Register 返回本表为 value 分配的稳定句柄。
func (t *HandleTable) Register(value string) string {
	if t == nil {
		return ""
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return t.table.register(value, value, struct{}{}, nil)
}

// Handle 返回已注册的句柄，不新建。
func (t *HandleTable) Handle(value string) (string, bool) {
	if t == nil {
		return "", false
	}
	return t.table.handleForKey(value)
}

// Resolve 把已知模型句柄还原为其持久值。
func (t *HandleTable) Resolve(handle string) (string, bool) {
	if t == nil {
		return "", false
	}
	value, _, ok := t.table.resolve(strings.TrimSpace(handle))
	return value, ok
}

// Empty 判断句柄表是否为空（nil 表视为空）。
func (t *HandleTable) Empty() bool {
	return t == nil || t.table.size() == 0
}

// Len 返回句柄表内的条目数量（nil 表返回 0）。
func (t *HandleTable) Len() int {
	if t == nil {
		return 0
	}
	return t.table.size()
}

// EncodeKnownText 把已注册的持久值替换为模型句柄。
// 更长的值先处理，避免子串遮蔽。
func (t *HandleTable) EncodeKnownText(value string) string {
	if t == nil || value == "" {
		return value
	}
	pairs := t.table.pairs()
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i].value) > len(pairs[j].value) })
	for _, item := range pairs {
		value = strings.ReplaceAll(value, item.value, item.handle)
	}
	return value
}

// DecodeKnownText 在完整文本中还原已注册句柄。与资源编解码器不同，
// 替换是词边界感知的，i1 这类短句柄不会在普通散文 token 内误触发。
func (t *HandleTable) DecodeKnownText(value string) string {
	if t == nil || value == "" {
		return value
	}
	pairs := t.table.pairs()
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i].handle) > len(pairs[j].handle) })
	for _, item := range pairs {
		if item.wordBounded == nil {
			continue
		}
		// 持久值可能合法地包含 '$'，ReplaceAllString 会把它当正则展开解释，
		// 因此用字面量回调替换。
		durable := item.value
		value = item.wordBounded.ReplaceAllStringFunc(value, func(string) string { return durable })
	}
	return value
}
