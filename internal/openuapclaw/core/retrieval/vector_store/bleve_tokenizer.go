// Package vector_store 内 bleve 词级中文分词器（31.5 对齐 WeKnora ik 词级分词——
// Go 侧私有扩展，spec §10 延续）。
//
// 背景：bleve 内置 cjk 分词器是二元切分（bigram），"需求模板"切成 需求/求模/模板
// 三个碎片——IDF 区分度弱、单次命中贡献小，叠加 0.3 绝对阈值后关键词腿在真实
// 语料下系统性清空（2026-12-06 实测：同一查询分数随 df/块长在 0.009~2.4 横跨
// 两个数量级）。WeKnora 关键词腿用 ES ik 词级分词，整词命中贡献大、分数语义
// 稳定。本实现以 go-ego/gse（jieba 算法 Go 移植，纯 Go 无 cgo）注册词级分词器，
// 索引侧与查询侧共用同一分词器名。
//
// 字典：gse.NewEmbed("zh") 内嵌中文主字典+停用词（模块内嵌，无外部文件依赖）。
package vector_store

import (
	"fmt"
	"sync"
	"unicode"

	"github.com/blevesearch/bleve/v2/analysis"
	"github.com/blevesearch/bleve/v2/analysis/token/lowercase"
	"github.com/blevesearch/bleve/v2/registry"
	"github.com/go-ego/gse"
)

// ──────────────────────────── 常量 ────────────────────────────

// gseSegmenterHolder 全局分词器懒加载（字典加载体量大，进程内共享一份）
type gseSegmenterHolder struct {
	once sync.Once
	seg  gse.Segmenter
	err  error
}

// gseTokenizer analysis.Tokenizer 适配：gse Cut 产出词元（保留标点为独立 token，
// token 顺序拼接还原原文，据此累加字节偏移）
type gseTokenizer struct{}

// Tokenize 切分输入为词元流：
//   - CJK 连续段 → gse 词级切分（对齐 ik 中文分词）
//   - 非 CJK 字母/数字连续段 → 整词（对齐 ik 英文行为，防止单字母碎片误命中）
//   - 标点/空白 → 丢弃
func (t *gseTokenizer) Tokenize(input []byte) analysis.TokenStream {
	seg, segErr := getGseSegmenter()
	runes := []rune(string(input))
	ts := make(analysis.TokenStream, 0, len(runes)/2)
	pos := 1
	byteOffset := 0

	emit := func(term string) {
		if term == "" {
			return
		}
		tb := []byte(term)
		ts = append(ts, &analysis.Token{
			Start:    byteOffset,
			End:      byteOffset + len(tb),
			Term:     tb,
			Position: pos,
			Type:     analysis.AlphaNumeric,
		})
		byteOffset += len(tb)
		pos++
	}

	isCJK := func(r rune) bool {
		return unicode.Is(unicode.Han, r)
	}
	isWord := func(r rune) bool {
		return isCJK(r) || unicode.IsLetter(r) || unicode.IsDigit(r)
	}

	for i := 0; i < len(runes); {
		if !isWord(runes[i]) {
			// 标点/空白：跳过但推进字节偏移
			byteOffset += len([]byte(string(runes[i])))
			i++
			continue
		}
		// 聚合同类连续段
		j := i + 1
		for j < len(runes) && isWord(runes[j]) && (isCJK(runes[j]) == isCJK(runes[i])) {
			j++
		}
		run := string(runes[i:j])
		runStartByte := byteOffset
		if isCJK(runes[i]) {
			// CJK 段：gse 词级切分（字典加载失败回退整段，保证可检索性）
			if segErr != nil {
				emit(run)
			} else {
				for _, w := range seg.Cut(run, true) {
					emit(w)
				}
			}
		} else {
			emit(run)
		}
		// 段内偏移以实际发射词元累加不精确（emit 内部按 term 推进）——
		// 直接按整段 rune 字节数校正，保证偏移单调且落在原文边界
		byteOffset = runStartByte + len([]byte(run))
		i = j
	}
	return ts
}

// ──────────────────────────── 常量 ────────────────────────────
// bleveGseTokenizer 词级分词器注册名（索引 mapping 与查询 SetAnalyzer 同名引用）
const bleveGseTokenizer = "gse_cn"

// ──────────────────────────── 全局变量 ────────────────────────────
var gseHolder gseSegmenterHolder

// ──────────────────────────── 非导出函数 ────────────────────────────
// getGseSegmenter 懒初始化内嵌字典分词器
func getGseSegmenter() (gse.Segmenter, error) {
	gseHolder.once.Do(func() {
		// "zh"：内嵌中文主字典（含词频/词性）+ 停用词
		seg, err := gse.NewEmbed("zh")
		if err != nil {
			gseHolder.err = fmt.Errorf("gse 内嵌字典加载失败: %w", err)
			return
		}
		gseHolder.seg = seg
	})
	return gseHolder.seg, gseHolder.err
}

// gseTokenizerConstructor bleve 注册构造器（裸 tokenizer，供 analyzer 组装）
func gseTokenizerConstructor(_ map[string]interface{}, _ *registry.Cache) (analysis.Tokenizer, error) {
	return &gseTokenizer{}, nil
}

// gseAnalyzerConstructor analyzer 管线构造（tokenizer 单件 + lowercase 归一
// filter——对齐 WeKnora ES standard analyzer 自带小写归一（mapping.go content
// 字段 analyzer=standard），否则索引侧 "esa9100"（文件名小写）与查询侧
// "ESA9100"（用户大写输入）term 级互不命中；2026-12-21 实测修复）；
// mapping DefaultAnalyzer / 查询 SetAnalyzer 引用的是 analyzer 名。
// ⚠️ 既有存量索引为未归一词项，与本 analyzer 不兼容——需重建/重解析后生效。
func gseAnalyzerConstructor(_ map[string]interface{}, _ *registry.Cache) (analysis.Analyzer, error) {
	tok, err := gseTokenizerConstructor(nil, nil)
	if err != nil {
		return nil, err
	}
	return &analysis.DefaultAnalyzer{
		Tokenizer:    tok,
		TokenFilters: []analysis.TokenFilter{lowercase.NewLowerCaseFilter()},
	}, nil
}

// init 初始化本包的查找表与默认值。
func init() {
	_ = registry.RegisterTokenizer(bleveGseTokenizer, gseTokenizerConstructor)
	_ = registry.RegisterAnalyzer(bleveGseTokenizer, gseAnalyzerConstructor)
}
