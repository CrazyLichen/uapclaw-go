package observability

import (
	"encoding/json"
	"testing"
)

// TestContentHash_同内容同地址 内容哈希对相同字节稳定（sha256 hex 64 位）。
// Python: content_addressing.py:84-87 content_hash
func TestContentHash_同内容同地址(t *testing.T) {
	h1, h2 := ContentHash([]byte("abc")), ContentHash([]byte("abc"))
	if h1 != h2 {
		t.Fatal("同内容必须同哈希")
	}
	if len(ContentHash([]byte("abc"))) != 64 {
		t.Fatalf("sha256 hex 长度应为 64，实际 %d", len(ContentHash([]byte("abc"))))
	}
}

// TestBuildSequence_数组拆元素与哈希链 数组按元素切链；链头依赖前驱。
// Python: content_addressing.py:158-197 build_sequence
func TestBuildSequence_数组拆元素与哈希链(t *testing.T) {
	value := `[{"role":"user","content":"hi"},{"role":"assistant","content":"yo"}]`
	seq := BuildSequence("gen_ai.input.messages", value)
	if seq == nil {
		t.Fatal("数组必须产出序列")
	}
	if seq.Depth != 2 {
		t.Fatalf("depth = %d, want 2", seq.Depth)
	}
	if len(seq.Nodes) != 2 {
		t.Fatalf("nodes = %d, want 2", len(seq.Nodes))
	}
	// 链头依赖前驱：node[1].PrevHash == node[0].SeqHash
	if seq.Nodes[1].PrevHash != seq.Nodes[0].SeqHash {
		t.Fatal("哈希链断裂")
	}
	// 逻辑字节 = 原始属性值长度（读侧按此计页）
	if seq.LogicalBytes != int64(len(value)) {
		t.Fatalf("logical_bytes = %d, want %d", seq.LogicalBytes, len(value))
	}
	// 每个元素的 blob 都在
	for _, node := range seq.Nodes {
		if _, ok := seq.Blobs[node.BlobHash]; !ok {
			t.Fatalf("blob %s 缺失", node.BlobHash)
		}
	}
	// seq_hash 与引用可往返
	hash, depth, ok := ParseSequenceReference(SequenceReference(seq.SeqHash, seq.Depth))
	if !ok || hash != seq.SeqHash || depth != seq.Depth {
		t.Fatal("引用往返失败")
	}
}

// TestBuildSequence_非数组返回nil 标量/对象/坏 JSON/空值一律不寻址
// （Python 注释：标量当作单元素序列会与单元素数组不可区分，一消息答案正是踩坑处）。
// Python: content_addressing.py:126-156 split_elements + :158-176 build_sequence
func TestBuildSequence_非数组返回nil(t *testing.T) {
	for _, value := range []string{``, `{"a":1}`, `"plain"`, `not-json`, `[]`} {
		if seq := BuildSequence("k", value); seq != nil {
			t.Fatalf("值 %q 不应寻址", value)
		}
	}
}

// TestParseSequenceReference_合法引用与拒绝 只认 "@oj-seq:1:<hash>:<depth>" 形状。
// Python: content_addressing.py:102-124 parse_sequence_reference
func TestParseSequenceReference_合法引用与拒绝(t *testing.T) {
	hash, depth, ok := ParseSequenceReference("@oj-seq:1:abcd1234:3")
	if !ok || hash != "abcd1234" || depth != 3 {
		t.Fatalf("got %q,%d,%v", hash, depth, ok)
	}
	for _, bad := range []any{"plain", "@oj-seq:2:h:1", "@oj-seq:1:h", "@oj-seq:1::1", "@oj-seq:1:h:x"} {
		if _, _, ok := ParseSequenceReference(bad); ok {
			t.Fatalf("%v 不应解析成功", bad)
		}
	}
}

// TestRebuildValue_按链展开 rebuild 沿链取 blob 拼回原文（元素级等价）。
// Python: content_addressing.py:200-207 rebuild_value
func TestRebuildValue_按链展开(t *testing.T) {
	value := `[1,{"k":"v"},"three"]`
	seq := BuildSequence("k", value)
	if seq == nil {
		t.Fatal("数组应产出序列")
	}
	elements := RebuildSequenceElements(seq.Nodes, seq.Blobs, seq.SeqHash, seq.Depth)
	if len(elements) != 3 {
		t.Fatalf("重建出 %d 个元素", len(elements))
	}
	var got []any
	if err := json.Unmarshal([]byte(RebuildValue(elements)), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("重建出 %d 个元素", len(got))
	}
}

// TestSequenceReference_RoundTrip 引用可解析回 (hash, depth)。
func TestSequenceReference_RoundTrip(t *testing.T) {
	ref := SequenceReference("deadbeef", 5)
	hash, depth, ok := ParseSequenceReference(ref)
	if !ok || hash != "deadbeef" || depth != 5 {
		t.Fatalf("round trip 失败: %v", ref)
	}
}

// TestBuildSequence_共享前缀共享链节点 两值仅末元素不同 → 前 N-1 个链哈希相同
// （Python docstring：fork 即 diff）。
func TestBuildSequence_共享前缀共享链节点(t *testing.T) {
	base := `[{"role":"system","content":"inst"}`
	a := base + `,{"role":"user","content":"a"}]`
	b := base + `,{"role":"user","content":"b"}]`
	seqA := BuildSequence("k", a)
	seqB := BuildSequence("k", b)
	if seqA == nil || seqB == nil {
		t.Fatal("两值均应产出序列")
	}
	for i := 0; i < seqA.Depth-1; i++ {
		if seqA.Nodes[i].SeqHash != seqB.Nodes[i].SeqHash {
			t.Fatalf("共享前缀的链节点 %d 应同哈希", i)
		}
	}
	if seqA.Nodes[seqA.Depth-1].SeqHash == seqB.Nodes[seqB.Depth-1].SeqHash {
		t.Fatal("末元素不同则全链哈希必须不同")
	}
}
