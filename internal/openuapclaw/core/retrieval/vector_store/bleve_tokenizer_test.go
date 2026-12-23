package vector_store

import (
	"testing"
	"unicode/utf8"

	"github.com/blevesearch/bleve/v2/registry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGseTokenizer_词级切分 中文词级切分（整词 token、英文整词、标点丢弃、偏移单调）。
func TestGseTokenizer_词级切分(t *testing.T) {
	tok, err := gseTokenizerConstructor(nil, nil)
	require.NoError(t, err)
	input := []byte("需求模板内容有哪些？Release notes v2。")
	ts := tok.Tokenize(input)
	require.NotEmpty(t, ts)

	// 整词存在
	terms := make([]string, 0, len(ts))
	for _, tk := range ts {
		terms = append(terms, string(tk.Term))
	}
	assert.Contains(t, terms, "需求")
	assert.Contains(t, terms, "模板")
	assert.Contains(t, terms, "内容")
	assert.Contains(t, terms, "哪些")
	assert.Contains(t, terms, "Release")
	assert.Contains(t, terms, "notes")

	// 无单字母碎片（英文不得拆散）与标点
	for _, term := range terms {
		if utf8.RuneCountInString(term) == 1 && term[0] < utf8.RuneSelf && term[0] != 'v' {
			t.Errorf("不应出现单字母碎片: %q", term)
		}
		assert.NotEqual(t, "？", term)
	}

	// 偏移单调且落在原文边界内
	prevEnd := 0
	for _, tk := range ts {
		assert.GreaterOrEqual(t, tk.Start, prevEnd)
		assert.LessOrEqual(t, tk.End, len(input))
		prevEnd = tk.End
	}
}

// TestGseTokenizer_偏移还原 token 序列按偏移切回原文应逐段匹配。
func TestGseTokenizer_偏移还原(t *testing.T) {
	tok, err := gseTokenizerConstructor(nil, nil)
	require.NoError(t, err)
	input := []byte("断连告警处理流程：先查日志。")
	ts := tok.Tokenize(input)
	for _, tk := range ts {
		assert.Equal(t, string(tk.Term), string(input[tk.Start:tk.End]))
	}
}

// TestGseAnalyzer_小写归一 analyzer 管线（tokenizer + lowercase filter）对
// 非 CJK 词做小写归一——对齐 WeKnora ES standard analyzer 行为：索引侧
// "esa9100"（文件名小写）与查询侧 "ESA9100"（用户大写输入）必须 term 级互认
// （2026-12-21 实测缺陷修复：原 analyzer 无 filter，大小写不一致恒 miss）。
func TestGseAnalyzer_小写归一(t *testing.T) {
	cache := registry.NewCache()
	an, err := cache.AnalyzerNamed(bleveGseTokenizer)
	require.NoError(t, err)
	require.NotNil(t, an)

	// 查询侧大写输入 → 词元应为小写
	ts := an.Analyze([]byte("ESA9100设备手册"))
	terms := make([]string, 0, len(ts))
	for _, tk := range ts {
		terms = append(terms, string(tk.Term))
	}
	assert.Contains(t, terms, "esa9100")
	assert.NotContains(t, terms, "ESA9100")

	// CJK 段不受影响（无大小写概念）
	assert.Contains(t, terms, "手册")
}
