// cache.go 单元测试：钥匙稳定性、roundtrip、schema 失效、分组去重。
package matcher

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	models "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// makeCandidate 构造测试候选
func makeCandidate() *models.RelationCandidate {
	return &models.RelationCandidate{
		SourceID:         "a",
		TargetID:         "b",
		RelationHints:    []string{"can_feed"},
		CandidateMethods: []string{"exact_io_match"},
		Priority:         "high",
		Evidence: map[string]any{
			"matched_terms": []any{"report"},
		},
	}
}

// makeMatch 构造测试判决
func makeMatch() *models.LLMMatch {
	return &models.LLMMatch{
		SourceID: "a", TargetID: "b", RelationType: "can_feed",
		Confidence: 0.9, Method: "llm_ontology_match",
		Reasons: []string{"types match"}, Accepted: true,
	}
}

// testFingerprints 测试指纹集
func testFingerprints() []fingerprint.FingerprintLike {
	return []fingerprint.FingerprintLike{
		{ID: "a", Name: "A"},
		{ID: "b", Name: "B"},
	}
}

// TestRelationMatchCache_StoreLoadRoundtrip 存取往返
func TestRelationMatchCache_StoreLoadRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache", "relation_matches.json")
	cache, err := NewRelationMatchCache(path, map[string]any{"matcher_version": "v1"}, testFingerprints())
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	candidate := makeCandidate()
	// 未命中
	if _, _, found := cache.Load(candidate); found {
		t.Fatal("新缓存不应命中")
	}
	// 存储后命中
	if err := cache.Store(candidate, []*models.LLMMatch{makeMatch()}, nil); err != nil {
		t.Fatalf("存储失败: %v", err)
	}
	matches, _, found := cache.Load(candidate)
	if !found || len(matches) != 1 {
		t.Fatalf("应命中 1 条判决，found=%v", found)
	}
	if diff := cmp.Diff(makeMatch().ToDict(), matches[0].ToDict()); diff != "" {
		t.Errorf("判决往返不一致 (-want +got):\n%s", diff)
	}
}

// TestRelationMatchCache_FlushReload 落盘后新实例可读
func TestRelationMatchCache_FlushReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relation_matches.json")
	cache, _ := NewRelationMatchCache(path, map[string]any{}, testFingerprints())
	candidate := makeCandidate()
	_ = cache.Store(candidate, []*models.LLMMatch{makeMatch()}, nil)
	if err := cache.Flush(); err != nil {
		t.Fatalf("落盘失败: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("缓存文件应存在: %v", err)
	}
	reloaded, _ := NewRelationMatchCache(path, map[string]any{}, testFingerprints())
	matches, _, found := reloaded.Load(candidate)
	if !found || len(matches) != 1 {
		t.Fatal("重载后应命中")
	}
}

// TestRelationMatchCache_SchemaMismatchInvalidates 索引 schema 不匹配全失效
func TestRelationMatchCache_SchemaMismatchInvalidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relation_matches.json")
	cache, _ := NewRelationMatchCache(path, map[string]any{}, testFingerprints())
	_ = cache.Store(makeCandidate(), []*models.LLMMatch{makeMatch()}, nil)
	_ = cache.Flush()
	// 写入错误 schema 版本
	raw, _ := os.ReadFile(path)
	bad := []byte(`{"schema_version": "Symphony-relation-match-cache-index-v999", "records": {}}`)
	_ = os.WriteFile(path, append([]byte{}, bad...), 0o644)
	_ = raw
	reloaded, _ := NewRelationMatchCache(path, map[string]any{}, testFingerprints())
	if _, _, found := reloaded.Load(makeCandidate()); found {
		t.Fatal("schema 版本不匹配应全失效")
	}
}

// TestRelationMatchCache_KeyStability_SignatureChange 签名变化导致 miss
func TestRelationMatchCache_KeyStability_SignatureChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relation_matches.json")
	signature := map[string]any{"matcher_version": "v1"}
	cache, _ := NewRelationMatchCache(path, signature, testFingerprints())
	_ = cache.Store(makeCandidate(), []*models.LLMMatch{makeMatch()}, nil)
	_ = cache.Flush()
	changed := map[string]any{"matcher_version": "v2"}
	other, _ := NewRelationMatchCache(path, changed, testFingerprints())
	if _, _, found := other.Load(makeCandidate()); found {
		t.Fatal("matcher 签名变化应导致 miss")
	}
}

// TestRelationMatchCache_KeyStability_FingerprintHash 指纹图身份变化导致 miss
func TestRelationMatchCache_KeyStability_FingerprintHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relation_matches.json")
	cache, _ := NewRelationMatchCache(path, map[string]any{}, testFingerprints())
	_ = cache.Store(makeCandidate(), []*models.LLMMatch{makeMatch()}, nil)
	_ = cache.Flush()
	changed := []fingerprint.FingerprintLike{{ID: "a", Name: "A-changed"}, {ID: "b", Name: "B"}}
	other, _ := NewRelationMatchCache(path, map[string]any{}, changed)
	if _, _, found := other.Load(makeCandidate()); found {
		t.Fatal("指纹图身份变化应导致 miss")
	}
}

// TestRelationMatchCache_ConcurrentStore 并发存储不丢记录
func TestRelationMatchCache_ConcurrentStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relation_matches.json")
	cache, _ := NewRelationMatchCache(path, map[string]any{}, testFingerprints())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = cache.Store(makeCandidate(), []*models.LLMMatch{makeMatch()}, nil)
		}()
	}
	wg.Wait()
	_ = cache.Flush()
	reloaded, _ := NewRelationMatchCache(path, map[string]any{}, testFingerprints())
	if _, _, found := reloaded.Load(makeCandidate()); !found {
		t.Fatal("并发写入后应命中")
	}
}

// TestDecodeRecord_非法记录 非法记录返回未命中
func TestDecodeRecord_非法记录(t *testing.T) {
	if _, _, found := DecodeRecord(nil); found {
		t.Error("nil 记录应未命中")
	}
	if _, _, found := DecodeRecord(map[string]any{"schema_version": "wrong"}); found {
		t.Error("错误 schema 应未命中")
	}
	if _, _, found := DecodeRecord(map[string]any{"schema_version": CacheRecordSchema, "matches": "not-a-list"}); found {
		t.Error("matches 非列表应未命中")
	}
}

// TestMatchesByCandidate 按 candidate_id 与 (source,target) 双路归组
func TestMatchesByCandidate(t *testing.T) {
	candidates := []*models.RelationCandidate{makeCandidate(), {
		SourceID: "c", TargetID: "d", RelationHints: []string{"can_feed"},
	}}
	matches := []*models.LLMMatch{
		{SourceID: "a", TargetID: "b", CandidateID: makeCandidate().Key()},
		{SourceID: "c", TargetID: "d"},
		{SourceID: "d", TargetID: "c"}, // 反向对归组
	}
	grouped := MatchesByCandidate(candidates, matches)
	if len(grouped[makeCandidate().Key()]) != 1 {
		t.Errorf("candidate_id 命中应归 1 条，got %d", len(grouped[makeCandidate().Key()]))
	}
	pairKey := (&models.RelationCandidate{SourceID: "c", TargetID: "d"}).Key()
	if len(grouped[pairKey]) != 2 {
		t.Errorf("c/d 候选应通过 (source,target) 正反向归组 2 条，got %d", len(grouped[pairKey]))
	}
}

// TestDedupeDiagnostics 诊断去重
func TestDedupeDiagnostics(t *testing.T) {
	diagnostic := models.GraphDiagnostic{Stage: "llm_match", Severity: "warning", Code: "match_diagnostic", Message: "x"}
	result := DedupeDiagnostics([]models.GraphDiagnostic{diagnostic, diagnostic})
	if len(result) != 1 {
		t.Errorf("应去重为 1，got %d", len(result))
	}
}

// TestChunked 切批边界
func TestChunked(t *testing.T) {
	values := []*models.RelationCandidate{makeCandidate(), makeCandidate(), makeCandidate()}
	chunks := Chunked(values, 2)
	if len(chunks) != 2 || len(chunks[0]) != 2 || len(chunks[1]) != 1 {
		t.Errorf("切批结果不符: %d chunks", len(chunks))
	}
	if len(Chunked(values, 0)) != 3 {
		t.Error("size<1 应钳制为 1")
	}
}

// TestStableSHA256Stable 哈希稳定性
func TestStableSHA256Stable(t *testing.T) {
	a, _ := stableSHA256(map[string]any{"b": 1, "a": "x"})
	b, _ := stableSHA256(map[string]any{"a": "x", "b": 1})
	if a != b {
		t.Error("键序不应影响哈希")
	}
}
