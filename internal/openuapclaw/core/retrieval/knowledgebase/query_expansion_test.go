package knowledgebase

// query_expansion_test.go 查询扩展变体生成单测（31.5z；31.5w 随编排层迁入）。

import (
	"strings"
	"testing"
)

func TestExpandQueries_关键词变体(t *testing.T) {
	variants := ExpandQueries("帮我查一下 Transformer 的位置前馈网络（FFN）的维度是什么？")
	joined := strings.Join(variants, "\n")
	// ① 停用词剔除关键词变体
	if !strings.Contains(joined, "Transformer") {
		t.Fatalf("关键词变体应含实词: %q", variants)
	}
	// ④ 疑问词剔除变体（"帮我" 前缀被剔除）
	if !strings.Contains(joined, "查一下 Transformer 的位置前馈网络（FFN）的维度") {
		t.Fatalf("疑问词剔除变体缺失: %q", variants)
	}
	for _, v := range variants {
		if v == "帮我查一下 Transformer 的位置前馈网络（FFN）的维度是什么？" {
			t.Fatalf("不应含原 query 重复: %q", variants)
		}
	}
}

func TestExpandQueries_引号短语(t *testing.T) {
	variants := ExpandQueries(`查一下“位置编码”的作用`)
	joined := strings.Join(variants, "\n")
	if !strings.Contains(joined, "位置编码") {
		t.Fatalf("引号短语变体缺失: %q", variants)
	}
}

func TestExpandQueries_上限5(t *testing.T) {
	variants := ExpandQueries("第一点，第二点，第三点，第四点，第五点，第六点，第七点的总结是什么？")
	if len(variants) > 5 {
		t.Fatalf("变体应 ≤5: %d", len(variants))
	}
}

func TestExpandQueries_空查询(t *testing.T) {
	if v := ExpandQueries("   "); v != nil {
		t.Fatalf("空 query 应 nil: %v", v)
	}
}
