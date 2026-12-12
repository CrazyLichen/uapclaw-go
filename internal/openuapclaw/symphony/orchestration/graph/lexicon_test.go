// lexicon.go 单元测试：分词、停用词、泛型 IO 名判定。
package graph

import (
	"testing"
)

// TestDefaultStopTerms 停用词常量词数
func TestDefaultStopTerms(t *testing.T) {
	if len(DefaultGraphStopTerms) != 9 {
		t.Errorf("graph 停用词应 9 个，got %d", len(DefaultGraphStopTerms))
	}
	if len(DefaultPlanningStopTerms) != 15 {
		t.Errorf("planning 停用词应 15 个，got %d", len(DefaultPlanningStopTerms))
	}
}

// TestArtifactLexicon_Tokenize_ASCII 分词：ASCII 词与停用词、最短长度过滤
func TestArtifactLexicon_Tokenize_ASCII(t *testing.T) {
	lexicon := CreateArtifactLexicon([]string{"for", "the"}, 3, nil)
	tokens := lexicon.Tokenize("Report For the Data-Analysis pipeline1")
	// "report"(6)/"data"(4)/"analysis"(8)/"pipeline1"(9) 保留；"for"/"the" 停用；"n1" 不存在
	want := []string{"report", "data", "analysis", "pipeline1"}
	for _, w := range want {
		if _, ok := tokens[w]; !ok {
			t.Errorf("期望 token %q，got %v", w, tokens)
		}
	}
	for _, banned := range []string{"for", "the", "a"} {
		if _, ok := tokens[banned]; ok {
			t.Errorf("%q 应被过滤", banned)
		}
	}
}

// TestArtifactLexicon_Tokenize_CJK 分词：CJK 二元展开
func TestArtifactLexicon_Tokenize_CJK(t *testing.T) {
	lexicon := CreateArtifactLexicon(nil, 1, nil)
	tokens := lexicon.Tokenize("订单摘要生成")
	// 整块 + 相邻二元：订单/单摘/摘要/要生/生成
	for _, w := range []string{"订单摘要生成", "订单", "单摘", "摘要", "要生", "生成"} {
		if _, ok := tokens[w]; !ok {
			t.Errorf("期望 CJK token %q，got %v", w, tokens)
		}
	}
	// 单字块被跳过
	single := lexicon.Tokenize("码")
	if len(single) != 0 {
		t.Errorf("单字 CJK 块应被跳过，got %v", single)
	}
}

// TestArtifactLexicon_Tokenize_NFKC 分词：NFKC 归一（全角转半角）
func TestArtifactLexicon_Tokenize_NFKC(t *testing.T) {
	lexicon := CreateArtifactLexicon(nil, 3, nil)
	tokens := lexicon.Tokenize("ＲＥＰＯＲＴ")
	if _, ok := tokens["report"]; !ok {
		t.Errorf("全角应 NFKC 归一为 report，got %v", tokens)
	}
}

// TestArtifactLexicon_IsGenericIOName 泛型 IO 名判定（归一化后比对）
func TestArtifactLexicon_IsGenericIOName(t *testing.T) {
	lexicon := CreateArtifactLexicon(nil, 3, []string{"Dependencies", "PATH"})
	if !lexicon.IsGenericIOName("dependencies") {
		t.Errorf("dependencies 应为泛型")
	}
	if !lexicon.IsGenericIOName("path") {
		t.Errorf("path 应为泛型")
	}
	if lexicon.IsGenericIOName("report.md") {
		t.Errorf("report.md 不应为泛型")
	}
}

// TestArtifactLexicon_MinTokenLengthClamp 最短长度钳制（<1 归 1）
func TestArtifactLexicon_MinTokenLengthClamp(t *testing.T) {
	lexicon := CreateArtifactLexicon(nil, 0, nil)
	tokens := lexicon.Tokenize("ab")
	if _, ok := tokens["ab"]; !ok {
		t.Errorf("min_token_length=0 应钳制为 1，ab 应保留，got %v", tokens)
	}
}
