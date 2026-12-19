// Package observability 的内容寻址序列面。
// Python: openjiuwen/extensions/observability/content_addressing.py（252 行一比一）
//
// GenAI 约定让每次模型调用全量陈述其输入：messages、tool definitions、
// system instructions。这对协议是对的，对存储是浪费——同一会话的连续
// 调用几乎全部重复（Python 实测：803 次调用仅 3 份不同 tool definitions，
// 57,550 个消息槽位仅 1,991 条不同消息）。
//
// 线格式保持全量陈述，存储层停止重复：每个被寻址属性当作一个*序列*，
// 元素按内容哈希寻址，序列本身是哈希链：
//
//	seq(0)  = H(""    || H(element 0))
//	seq(i)  = H(seq(i-1) || H(element i))
//
// 两条性质对读者承重：
//   - seq_hash 相等 = 每个元素逐位相等且有序：读者持有哈希即知无变化，无需取数
//   - 共享前缀产生共享链节点：两个版本的分叉点即链条停止一致处——这就是 diff
//
// 本面无状态：序列的链只依赖其内容，同样的消息无论编码顺序、编码线程如何
// 都构造出相同节点。去重是存储层插入它已有的节点。
package observability

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SequenceNode 一个序列前缀，按该前缀的内容寻址。
// Python: content_addressing.py:52-60 SequenceNode
type SequenceNode struct {
	// SeqHash 本前缀的链哈希
	SeqHash string
	// PrevHash 前一个前缀的链哈希；首元素为空串
	PrevHash string
	// BlobHash 本元素内容的哈希
	BlobHash string
	// Depth 前缀深度（1 起）
	Depth int
}

// AddressedSequence 一个属性值的链表达，及其引入的内容。
// Python: content_addressing.py:62-82 AddressedSequence
type AddressedSequence struct {
	// Key 序列来源的属性
	Key string
	// SeqHash 完整序列的哈希；record 保存的引用
	SeqHash string
	// Depth 元素个数
	Depth int
	// LogicalBytes 属性值被替换前的长度（读侧按此计页：读者拿到的是重建值而非引用）
	LogicalBytes int64
	// Nodes 全序列链节点，最浅在前
	Nodes []SequenceNode
	// Blobs 元素内容，按 blob 哈希
	Blobs map[string][]byte
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SequenceReferenceVersion 存储引用的版本前缀：哈希算法或节点形状
	// 后续变更时，仍能与既有存储互相辨识。
	// Python: content_addressing.py:36-37
	SequenceReferenceVersion = "1"
	// SequenceReferencePrefix 引用前缀。Python: content_addressing.py:37
	SequenceReferencePrefix = "@oj-seq"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ContentHash 一块内容的地址。Python: content_addressing.py:84-87 content_hash
func ContentHash(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// SequenceReference 取代序列存储的引用值。Python: content_addressing.py:97-100
func SequenceReference(seqHash string, depth int) string {
	return SequenceReferencePrefix + ":" + SequenceReferenceVersion + ":" + seqHash + ":" + strconv.Itoa(depth)
}

// ParseSequenceReference 解析引用所名的 (hash, depth)；非本版本理解的普通值返回 ok=false。
// Python: content_addressing.py:102-124 parse_sequence_reference
func ParseSequenceReference(value any) (string, int, bool) {
	text, ok := value.(string)
	if !ok || !strings.HasPrefix(text, SequenceReferencePrefix) {
		return "", 0, false
	}
	parts := strings.Split(text, ":")
	if len(parts) != 4 || parts[1] != SequenceReferenceVersion {
		return "", 0, false
	}
	depth, err := strconv.Atoi(parts[3])
	if err != nil {
		return "", 0, false
	}
	if parts[2] == "" || depth < 0 {
		return "", 0, false
	}
	return parts[2], depth, true
}

// SplitElements 把一个属性值切成它陈述的元素；只有数组有元素。
// 其余——对象、裸字符串、解析不了的值——在此无可寻址之物，如实说明
// 正是链条无歧义的保证：每条链都由数组构建，每条链都重建为数组。
// 标量当作单元素序列会与单元素数组不可区分，两条重建路径都会猜错；
// 一条消息的答案——assistant 轮的常态——正是那个猜错的现场。
//
// 元素文本取自原文（RawMessage 保序）后仅做紧凑化（去字符串外空白），
// 与 Python json.dumps(ensure_ascii=False, separators=(",",":")) 逐字节同构：
// Python 按插入序保留键序，Go 若经 map 重编码会按字母序重排，哈希随之漂移。
// Python: content_addressing.py:126-156 split_elements
func SplitElements(value string) []string {
	var raw []json.RawMessage
	if err := json.Unmarshal([]byte(value), &raw); err != nil {
		return nil
	}
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, element := range raw {
		out = append(out, compactJSONText(string(element)))
	}
	return out
}

// BuildSequence 把一个属性值表达为内容寻址元素的链。
// 空值、空数组、任何非数组的值返回 nil——无可寻址之物，调用方保持原值。
// Python: content_addressing.py:158-197 build_sequence
func BuildSequence(key string, value string) *AddressedSequence {
	if value == "" {
		return nil
	}
	elements := SplitElements(value)
	if len(elements) == 0 {
		return nil
	}
	nodes := make([]SequenceNode, 0, len(elements))
	blobs := make(map[string][]byte, len(elements))
	previous := ""
	for i, element := range elements {
		blobHash := ContentHash([]byte(element))
		seqHash := chainHash(previous, blobHash)
		blobs[blobHash] = []byte(element)
		nodes = append(nodes, SequenceNode{
			SeqHash:  seqHash,
			PrevHash: previous,
			BlobHash: blobHash,
			Depth:    i + 1,
		})
		previous = seqHash
	}
	return &AddressedSequence{
		Key:          key,
		SeqHash:      previous,
		Depth:        len(elements),
		LogicalBytes: int64(len(value)),
		Nodes:        nodes,
		Blobs:        blobs,
	}
}

// RebuildSequenceElements 按链回溯取 blob，重建序列元素列表。
// depth 节点沿 PrevHash 回溯到头，逐层取 blob 内容。
// Python: rebuild 路径（viewer/storage 读侧同构）
func RebuildSequenceElements(nodes []SequenceNode, blobs map[string][]byte, seqHash string, depth int) []string {
	byHash := make(map[string]SequenceNode, len(nodes))
	for _, node := range nodes {
		byHash[node.SeqHash] = node
	}
	elements := make([]string, 0, depth)
	current, ok := byHash[seqHash]
	for ok {
		blob, has := blobs[current.BlobHash]
		if !has {
			return nil
		}
		elements = append([]string{string(blob)}, elements...)
		if current.Depth == 1 {
			break
		}
		current, ok = byHash[current.PrevHash]
	}
	return elements
}

// RebuildValue 由元素列表重建原属性值。
// Python: content_addressing.py:200-207 rebuild_value
func RebuildValue(elements []string) string {
	return "[" + strings.Join(elements, ",") + "]"
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// chainHash H(prev ‖ \0 ‖ blob_hash)，ascii 编码。Python: content_addressing.py:89-95 _chain_hash
func chainHash(previous string, blobHash string) string {
	digest := sha256.New()
	digest.Write([]byte(previous))
	digest.Write([]byte{0x00})
	digest.Write([]byte(blobHash))
	return hex.EncodeToString(digest.Sum(nil))
}

// compactJSONText 去除字符串字面量以外的空白（对齐 Python dumps
// separators=(",", ":") 且保持键序与原文形状）。
func compactJSONText(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	inString := false
	escaped := false
	for _, r := range text {
		if inString {
			b.WriteRune(r)
			if escaped {
				escaped = false
				continue
			}
			if r == '\\' {
				escaped = true
				continue
			}
			if r == '"' {
				inString = false
			}
			continue
		}
		switch r {
		case '"':
			inString = true
			b.WriteRune(r)
		case ' ', '\t', '\n', '\r':
			// 字符串外空白：Python dumps 不会输出
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
