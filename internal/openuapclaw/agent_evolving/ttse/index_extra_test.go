package ttse

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIndex_FingerprintJSONAndHelpers(t *testing.T) {
	dir := t.TempDir()
	idx := NewTTSEIndex("")
	if idx.rootDir != ".ttse" || idx.bm25Dir != filepath.Join(".ttse", "bm25") {
		t.Fatalf("idx=%+v", idx)
	}
	if embeddingFingerprint(nil) != "" {
		t.Fatal("nil provider 指纹应为空")
	}
	if got := embeddingFingerprint(&seqEmbedding{id: "only"}); got != "only:only" {
		t.Fatalf("got=%q", got)
	}
	if got := embeddingFingerprint(&seqEmbedding{id: "id", model: "m"}); got != "id:m" {
		t.Fatalf("got=%q", got)
	}
	// readChromaFingerprint 缺失/损坏/合法。
	base := NewTTSEIndex(dir)
	if got := base.readChromaFingerprint(); got != "" {
		t.Fatalf("缺失应返回空: %q", got)
	}
	if err := os.MkdirAll(base.chromaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fpPath := filepath.Join(base.chromaDir, ttseChromaFingerprintFile)
	if err := os.WriteFile(fpPath, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := base.readChromaFingerprint(); got != "" {
		t.Fatalf("损坏应返回空: %q", got)
	}
	base.writeChromaFingerprint("fake:m1")
	if got := base.readChromaFingerprint(); got != "fake:m1" {
		t.Fatalf("got=%q", got)
	}
	// 写入目录被文件占用时失败分支。
	badDir := filepath.Join(t.TempDir(), "chroma")
	if err := os.WriteFile(badDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badIdx := NewTTSEIndex(filepath.Dir(badDir))
	badIdx.chromaDir = badDir
	badIdx.writeChromaFingerprint("x:y")
	// NoteEmbedding 相同指纹不标 stale，不同标 stale。
	base.chromaStale = false
	base.NoteEmbedding(&seqEmbedding{id: "fake", model: "m1"})
	if base.chromaStale {
		t.Fatal("相同指纹不应标 stale")
	}
	base.NoteEmbedding(&seqEmbedding{id: "fake", model: "m2"})
	if !base.chromaStale {
		t.Fatal("不同指纹应标 stale")
	}
	// getChromaStoreLocked：chromaFailed / retryAt / mkdir 失败 / 已有实例。
	failed := NewTTSEIndex(dir)
	failed.chromaFailed = true
	if failed.getChromaStoreLocked() != nil {
		t.Fatal("chromaFailed 应返回 nil")
	}
	retry := NewTTSEIndex(dir)
	retry.chromaRetryAt = time.Now().Add(time.Hour)
	if failedRetry := retry.getChromaStoreLocked(); failedRetry != nil {
		t.Fatal("retryAt 未到应返回 nil")
	}
	if badIdx.getChromaStoreLocked() != nil {
		t.Fatal("MkdirAll 失败应返回 nil")
	}
	if badIdx.chromaRetryAt.IsZero() {
		t.Fatal("失败应设置 retryAt")
	}
	// 已有实例直接返回 + markChromaTransientLocked。
	okIdx := NewTTSEIndex(t.TempDir())
	if cs := okIdx.getChromaStoreLocked(); cs == nil {
		t.Fatal("应创建本地 Chroma")
	}
	_ = okIdx.getChromaStoreLocked()
	okIdx.markChromaTransientLocked(errors.New("boom"))
	if okIdx.chroma != nil || okIdx.chromaRetryAt.IsZero() {
		t.Fatal("transient 应清空实例并设置 retryAt")
	}

	// writeJSONAtomic 各失败分支。
	if err := writeJSONAtomic(filepath.Join(t.TempDir(), "x.json"), map[string]string{"a": "b"}); err != nil {
		t.Fatalf("正常写入失败: %v", err)
	}
	parentFile := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(parentFile, "x.json"), map[string]string{"a": "b"}); err == nil {
		t.Fatal("父目录为文件应失败")
	}
	encodeDir := t.TempDir()
	if err := writeJSONAtomic(filepath.Join(encodeDir, "chan.json"), make(chan int)); err == nil {
		t.Fatal("不可序列化载荷应失败")
	}
	createDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(createDir, "x.json.tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(createDir, "x.json"), map[string]string{"a": "b"}); err == nil {
		t.Fatal("tmp 为目录应失败")
	}
	renameDir := t.TempDir()
	targetDir := filepath.Join(renameDir, "x.json")
	if err := os.MkdirAll(filepath.Join(targetDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(targetDir, map[string]string{"a": "b"}); err == nil {
		t.Fatal("目标为目录应重命名失败")
	}

	// 其余小助手。
	ids := recordIDs([]map[string]any{{"id": "a", "text": "x"}, {"text": "y"}}, "fact")
	if len(ids) != 2 || ids[0] != "a" || ids[1] == "" {
		t.Fatalf("ids=%v", ids)
	}
	if minInt(1, 2) != 1 || minInt(3, 2) != 2 {
		t.Fatal("minInt 错误")
	}
	if got := sortedIDsDesc(map[string]float64{"b": 1, "a": 1, "c": 2}); len(got) != 3 || got[0] != "c" || got[1] != "a" {
		t.Fatalf("got=%v", got)
	}
	// bm25Index.Score 边界：空索引/无 token/缺文档/零频/负分母。
	if got := (&bm25Index{}).Score("alpha"); len(got) != 0 {
		t.Fatal("空索引应返回空")
	}
	emptyAg := &bm25Index{docCount: 1, sumDL: 0}
	if got := emptyAg.Score("alpha"); len(got) != 0 {
		t.Fatal("sumDL=0 应返回空")
	}
	noToken := &bm25Index{docCount: 1, sumDL: 3, df: map[string]int{"alpha": 1}}
	if got := noToken.Score("   "); len(got) != 0 {
		t.Fatal("空 query 应返回空")
	}
	negK := &bm25Index{
		docCount: 1, sumDL: 3, k1: -10, b: 1,
		df:       map[string]int{"alpha": 1},
		postings: map[string][]bm25Posting{"alpha": {{ID: "d1", Freq: 1}, {ID: "d2", Freq: 0}, {ID: "missing", Freq: 1}}},
		docs:     map[string]bm25Doc{"d1": {DL: 3}},
	}
	if got := negK.Score("alpha alpha"); len(got) != 0 {
		t.Fatalf("负分母/缺文档应跳过: %v", got)
	}
}

func TestIndex_ChromaRebuildVectorsAndRank(t *testing.T) {
	dir := t.TempDir()
	ResetSharedStoresForTest()
	t.Cleanup(ResetSharedStoresForTest)
	e := &chromaTestEmbedding{id: "fake", model: "m1"}
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, "bank.json")
	cfg.Embedding = e
	cfg.ConsultTopK = 1
	store := NewTTSERecordStore(cfg)
	idx := store.indexRef()
	if err := idx.EnsureChroma(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	// EnsureChroma 已就绪幂等早退；nil/no-embedding store 早退。
	if err := idx.EnsureChroma(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	noEmb := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "bank.json")})
	if err := idx.EnsureChroma(context.Background(), noEmb); err != nil {
		t.Fatal(err)
	}
	// RebuildChroma：nil / 无 embedding / 正常重建；以及完整重建后搜索。
	if err := idx.RebuildChroma(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := idx.RebuildChroma(context.Background(), noEmb); err != nil {
		t.Fatal(err)
	}
	store.AddFact("alpha widget fact")
	store.AddFact("beta widget fact")
	store.AddFact("alpha extra fact")
	if err := idx.RebuildChroma(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	hits, err := idx.SearchChroma(context.Background(), store, "alpha", "fact", "", 2)
	if err != nil || len(hits) == 0 {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
	if _, err := idx.SearchChroma(context.Background(), nil, "alpha", "fact", "", 2); err != nil {
		t.Fatal(err)
	}

	// 向量操作早退与异常分支。
	if err := idx.UpsertVector(context.Background(), nil, map[string]any{"text": "x"}, "fact", "other"); err != nil {
		t.Fatal(err)
	}
	if err := idx.MoveVector(context.Background(), nil, map[string]any{"text": "x"}, "fact", "other"); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{"id": "rec1", "text": "alpha new rule"}
	if err := idx.UpsertVector(context.Background(), store, rec, "fact", "other"); err != nil {
		t.Fatal(err)
	}
	if err := idx.MoveVector(context.Background(), store, rec, "fact", "cat2"); err != nil {
		t.Fatal(err)
	}
	idx.DeleteVector(context.Background(), rec, "fact")
	// 指纹变化 / stale / chroma 不可用分支。
	idx.chromaMu.Lock()
	oldFP := idx.chromaFingerprint
	idx.chromaFingerprint = "old:fp"
	idx.chromaMu.Unlock()
	idx.upsertVectorWithVec(context.Background(), store, rec, "fact", "other", []float64{1, 0})
	idx.chromaMu.Lock()
	idx.chromaFingerprint = oldFP
	idx.chromaStale = true
	idx.chromaMu.Unlock()
	idx.upsertVectorWithVec(context.Background(), store, rec, "fact", "other", []float64{1, 0})
	idx.chromaMu.Lock()
	idx.chromaStale = false
	idx.chroma = nil
	idx.chromaRetryAt = time.Now().Add(time.Hour)
	idx.chromaMu.Unlock()
	idx.upsertVectorWithVec(context.Background(), store, rec, "fact", "other", []float64{1, 0})
	idx.DeleteVector(context.Background(), rec, "fact")
	idx.chromaMu.Lock()
	idx.chromaRetryAt = time.Time{}
	idx.chromaMu.Unlock()

	// 失败 embedding 与 embedding 查询报错路径。
	failCfg := NewTTSEConfig()
	failCfg.StorePath = filepath.Join(t.TempDir(), "bank.json")
	failCfg.Embedding = &seqEmbedding{id: "fake2", model: "m2", query: func(s string) ([]float64, error) {
		if s == embeddingProbeText {
			return []float64{1, 0}, nil
		}
		if strings.Contains(s, "fail") {
			return nil, errors.New("embed down")
		}
		return []float64{1, 0}, nil
	}}
	failStore := NewTTSERecordStore(failCfg)
	failIdx := failStore.indexRef()
	if err := failIdx.EnsureChroma(context.Background(), failStore); err != nil {
		t.Fatal(err)
	}
	failRec := map[string]any{"id": "rec2", "text": "fail text rule"}
	if err := failIdx.MoveVector(context.Background(), failStore, failRec, "fact", "other"); err != nil {
		t.Fatal(err)
	}
	if !failIdx.chromaStale {
		t.Fatal("embedding 失败应 mark stale")
	}
	failIdx.chromaStale = false
	if err := failIdx.UpsertVector(context.Background(), failStore, failRec, "fact", "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := failIdx.SearchChroma(context.Background(), failStore, "fail query", "fact", "", 2); err == nil {
		t.Fatal("embedding 查询失败应返回错误")
	}
	// 重建时部分 embed 失败 → incomplete，指纹不更新。
	failStore.AddFact("alpha kept fact")
	failStore.AddFact("fail partial fact")
	if err := failIdx.RebuildChroma(context.Background(), failStore); err != nil {
		t.Fatal(err)
	}
	if !failIdx.chromaStale {
		t.Fatal("不完整重建应保持 stale")
	}
	// 关闭底层 chroma 触发 searchANN 失败分支。
	searchIdx := NewTTSEIndex(filepath.Join(t.TempDir(), "chroma-root"))
	sCfg := NewTTSEConfig()
	sCfg.StorePath = filepath.Join(filepath.Dir(searchIdx.rootDir), "bank.json")
	sCfg.Embedding = &chromaTestEmbedding{id: "fake3", model: "m3"}
	sStore := NewTTSERecordStore(sCfg)
	sSearch := searchIdx
	_ = sStore
	// 独立索引：手动绑定 store。
	searchCfg := NewTTSEConfig()
	searchCfg.StorePath = filepath.Join(t.TempDir(), "bank.json")
	searchCfg.Embedding = &chromaTestEmbedding{id: "fake4", model: "m4"}
	searchStore := NewTTSERecordStore(searchCfg)
	sIdx := searchStore.indexRef()
	if err := sIdx.EnsureChroma(context.Background(), searchStore); err != nil {
		t.Fatal(err)
	}
	sIdx.chromaMu.Lock()
	if sIdx.chroma != nil {
		_ = sIdx.chroma.Close()
	}
	sIdx.chromaMu.Unlock()
	_ = sSearch
	_ = searchStore.AddFact("alpha fail search")
	if _, err := sIdx.SearchChroma(context.Background(), searchStore, "alpha", "fact", "", 1); err != nil {
		t.Fatal(err)
	}
	// loadBM25 损坏 sidecar 与 purgeStaleSidecars。
	root := t.TempDir()
	bmIdx := NewTTSEIndex(root)
	if err := os.MkdirAll(bmIdx.bm25Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bmIdx.bm25Dir, "corrupt_fact.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := bmIdx.loadBM25("corrupt", "fact"); got == nil {
		t.Fatal("损坏 sidecar 应回退空索引")
	}
	if err := os.MkdirAll(filepath.Join(bmIdx.bm25Dir, "dir_fact.json", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bmIdx.bm25Dir, "note.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bmIdx.bm25["kept_fact"] = &bm25Index{}
	bmIdx.purgeStaleSidecars()

	// RankTrack 各模式分支。
	rankCfg := NewTTSEConfig()
	rankCfg.StorePath = filepath.Join(t.TempDir(), "bank.json")
	rankCfg.Embedding = &seqEmbedding{id: "rank", model: "m", query: func(s string) ([]float64, error) {
		if s == embeddingProbeText {
			return []float64{1, 0}, nil
		}
		if strings.Contains(s, "qerr") {
			return nil, errors.New("query fail")
		}
		if strings.Contains(s, "zero") {
			return []float64{}, nil
		}
		if strings.Contains(s, "alpha") || strings.Contains(s, "qonly") {
			return []float64{1, 0}, nil
		}
		return []float64{0, 1}, nil
	}}
	rankStore := NewTTSERecordStore(rankCfg)
	rankStore.AddFact("alpha widget fact")
	rankStore.AddFact("beta widget fact")
	rankStore.AddFact("gamma widget fact")
	rankIdx := rankStore.indexRef()
	_ = rankIdx.EnsureChroma(context.Background(), rankStore)
	records := rankStore.FactsRecords()
	if _, mode := rankIdx.RankTrack(records, "anything", 1, 60, "", "fact", "embed"); mode != "embed" {
		t.Fatalf("embed 模式=%s", mode)
	}
	if _, mode := rankIdx.RankTrack(records, "alpha", 1, 60, "", "fact", "hybrid"); mode != "hybrid" {
		t.Fatalf("hybrid 模式=%s", mode)
	}
	if _, mode := rankIdx.RankTrack(records, "qonly", 1, 60, "", "fact", "hybrid"); mode != "embed" {
		t.Fatalf("embed-only 模式=%s", mode)
	}
	if got, mode := rankIdx.RankTrack(records, "alpha", 1, 60, "", "fact", "bm25"); mode != "bm25" || len(got) != 1 {
		t.Fatalf("bm25 模式=%s hits=%v", mode, got)
	}
	if got, mode := rankIdx.RankTrack(records, "zzzznomatch", 1, 60, "", "fact", "bm25"); mode != "dump" || len(got) != 1 {
		t.Fatalf("bm25 no score 模式=%s hits=%v", mode, got)
	}
	// embed 失败但 bm25 命中 → bm25/embed_empty。
	if got, mode := rankIdx.RankTrack(records, "qerr alpha", 1, 60, "", "fact", "embed"); mode != "bm25" || len(got) != 1 {
		t.Fatalf("embed fallback 模式=%s hits=%v", mode, got)
	}
	// hybrid：只有 bm25（query 向量为空/报错）→ bm25 分支。
	if _, mode := rankIdx.RankTrack(records, "qerr", 1, 60, "", "fact", "hybrid"); mode != "dump" {
		t.Fatalf("hybrid no score 模式=%s", mode)
	}
	// 空 pool 与 pool_le_topk。
	emptyIdx := NewTTSEIndex(t.TempDir())
	if got, mode := emptyIdx.RankTrack(nil, "alpha", 1, 60, "", "fact", "hybrid"); mode != "dump" || len(got) != 0 {
		t.Fatalf("empty mode=%s hits=%v", mode, got)
	}
	if got, mode := emptyIdx.RankTrack(records[:1], "alpha", 5, 60, "", "fact", "hybrid"); mode != "dump" || len(got) != 1 {
		t.Fatalf("le_topk mode=%s hits=%v", mode, got)
	}
	// embed 无 bm25 & bm25 无 embed 混合路径（通过未建索引的独立 idx 与 embedding）。
	noBmIdx := NewTTSEIndex(filepath.Join(t.TempDir(), "chroma-root2"))
	noBmCfg := NewTTSEConfig()
	noBmCfg.StorePath = filepath.Join(filepath.Dir(noBmIdx.rootDir), "bank.json")
	noBmCfg.Embedding = &chromaTestEmbedding{id: "nobm", model: "m"}
	noBmStore := NewTTSERecordStore(noBmCfg)
	_ = noBmStore
}
