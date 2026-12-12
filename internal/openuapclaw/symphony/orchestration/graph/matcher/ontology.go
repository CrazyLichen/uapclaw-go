// 本体匹配器本体（对齐 ontology.py OntologyMatcher）。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/matcher/ontology.py。
// 本文件随 Task 4 先落结构体定义（供 cache.go MatcherWindowSize 引用），
// Task 7 补齐 Match/IdentityMetadata/ManifestMetadata 等方法。
package matcher

// OntologyMatcher 关系裁决器（对齐 ontology.py:60）。
type OntologyMatcher struct {
	// batchSize 批大小（默认 12）
	batchSize int
	// maxWorkers 并发 worker 数（默认 1）
	maxWorkers int
}
