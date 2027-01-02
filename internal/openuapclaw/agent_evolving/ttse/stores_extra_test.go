package ttse

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestStores_AttachEmbeddingSharedAndProbeBranches(t *testing.T) {
	dir := t.TempDir()
	ResetSharedStoresForTest()
	t.Cleanup(ResetSharedStoresForTest)
	e1 := &seqEmbedding{id: "fake", model: "m1", query: func(string) ([]float64, error) {
		return []float64{1, 0}, nil
	}}
	e2 := &seqEmbedding{id: "fake", model: "m2", query: func(string) ([]float64, error) {
		return []float64{0, 1}, nil
	}}
	cfg := NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, "bank.json")
	cfg.Embedding = e1
	store := SharedStore(cfg)
	// 共享路径再次获取 + 同指纹不替换 + 不同指纹替换。
	again := SharedStore(cfg)
	if again != store {
		t.Fatal("同路径应共享 store")
	}
	store.AddFact("alpha rule")
	if _, err := store.EmbeddingOf(context.Background(), "alpha rule"); err != nil {
		t.Fatal(err)
	}
	store.AttachEmbedding(e1)
	if store.Config().Embedding != e1 {
		t.Fatal("同指纹不应替换")
	}
	store.AttachEmbedding(e2)
	if store.Config().Embedding != e2 {
		t.Fatal("不同指纹应替换")
	}
	store.AttachEmbedding(nil)
	if store.Config().Embedding != e2 {
		t.Fatal("nil provider 应忽略")
	}
	cfg2 := NewTTSEConfig()
	cfg2.StorePath = filepath.Join(dir, "bank.json")
	cfg2.Embedding = e1
	if SharedStore(cfg2).Config().Embedding != e1 {
		t.Fatal("共享获取应热更新 embedding")
	}
	// SharedStore 空路径与默认 nil 配置。
	if SharedStore(nil) == nil || SharedStore(&TTSEConfig{StorePath: ""}) == nil {
		t.Fatal("SharedStore 应始终返回实例")
	}

	// 探针失败日志 + 重试窗口 + 空向量。
	calls := 0
	fail := &seqEmbedding{id: "fail", model: "m", query: func(string) ([]float64, error) {
		calls++
		return nil, errors.New("down")
	}}
	sFail := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "bank.json"), Embedding: fail})
	if sFail.EmbeddingAvailable(context.Background()) {
		t.Fatal("失败探针应返回 false")
	}
	if sFail.EmbeddingAvailable(context.Background()) {
		t.Fatal("重试窗口内应保持 false")
	}
	if calls != 1 {
		t.Fatalf("重试窗口内不应重复探测 calls=%d", calls)
	}
	sFail.embeddingMu.Lock()
	sFail.embeddingProbeAt = time.Now().Add(-embeddingProbeRetrySecs * time.Second * 2)
	sFail.embeddingMu.Unlock()
	if sFail.EmbeddingAvailable(context.Background()) {
		t.Fatal("仍失败应为 false")
	}
	if calls != 2 {
		t.Fatalf("超过窗口应重试 calls=%d", calls)
	}
	empty := &seqEmbedding{id: "empty", model: "m", query: func(string) ([]float64, error) {
		return nil, nil
	}}
	sEmpty := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "bank.json"), Embedding: empty})
	if sEmpty.EmbeddingAvailable(context.Background()) {
		t.Fatal("空向量探针应返回 false")
	}
	// 无 provider 的 Config 路径。
	if NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "b.json")}).EmbeddingAvailable(context.Background()) {
		t.Fatal("无 provider 应返回 false")
	}
}

func TestStores_EmbeddingCacheAndPairwiseAndGetInt(t *testing.T) {
	quit := make(chan struct{})
	_ = quit
	mode := ""
	e := &seqEmbedding{id: "fake", model: "m",
		query: func(s string) ([]float64, error) {
			switch mode {
			case "err":
				if s == embeddingProbeText {
					return []float64{1}, nil
				}
				return nil, errors.New("query err")
			case "empty":
				if s == embeddingProbeText {
					return []float64{1}, nil
				}
				return []float64{}, nil
			}
			if s == embeddingProbeText {
				return []float64{1, 0}, nil
			}
			return []float64{1, 0}, nil
		},
		docs: func(texts []string) ([][]float64, error) {
			if mode == "batch_err" {
				return nil, errors.New("batch down")
			}
			out := make([][]float64, len(texts))
			for i := range texts {
				out[i] = []float64{1, 0}
			}
			return out, nil
		},
	}
	s := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "bank.json"), Embedding: e, EmbeddingMaxRPS: 1000})
	if v, err := s.EmbeddingOf(context.Background(), "   "); err != nil || v != nil {
		t.Fatalf("空文本应返回 nil: v=%v err=%v", v, err)
	}
	// 缓存命中 + 返回副本。
	if v, err := s.EmbeddingOf(context.Background(), "alpha"); err != nil || len(v) != 2 {
		t.Fatalf("v=%v err=%v", v, err)
	}
	v, _ := s.EmbeddingOf(context.Background(), "alpha")
	v[0] = 99
	v2, _ := s.EmbeddingOf(context.Background(), "alpha")
	if v2[0] == 99 {
		t.Fatal("缓存应返回副本")
	}
	mode = "err"
	if _, err := s.EmbeddingOf(context.Background(), "beta"); err == nil {
		t.Fatal("查询失败应返回错误")
	}
	mode = "empty"
	if v, err := s.EmbeddingOf(context.Background(), "gamma"); err != nil || v != nil {
		t.Fatalf("空向量应返回 nil: v=%v err=%v", v, err)
	}
	mode = ""
	// storeEmbeddingLocked 早退与淘汰。
	s.embeddingMu.Lock()
	s.storeEmbeddingLocked("", []float64{1})
	s.storeEmbeddingLocked("k", nil)
	for i := 0; i < 30; i++ {
		s.storeEmbeddingLocked(string(rune('a'+i))+string(rune('0'+i%10)), []float64{1, 0})
	}
	s.embeddingMu.Unlock()
	// fillEmbeddingCache：无 provider / 探针失败 / 去重 / 批量失败回退。
	noEmb := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "b.json")})
	noEmb.fillEmbeddingCache(context.Background(), []string{"x"})
	failProbe := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "b.json"), Embedding: &seqEmbedding{id: "p", model: "m", query: func(string) ([]float64, error) { return nil, errors.New("down") }}})
	failProbe.fillEmbeddingCache(context.Background(), []string{"x"})
	mode = "batch_err"
	s.fillEmbeddingCache(context.Background(), []string{"", "alpha", "alpha", "new text"})
	mode = ""
	s.fillEmbeddingCache(context.Background(), []string{"alpha", "another"})
	// PairwiseSimilarities 与 CosineClusters 空向量分支。
	pairs := s.PairwiseSimilarities(context.Background(), []map[string]any{{"text": "alpha"}, {"text": "alpha"}, {"text": ""}})
	if len(pairs) != 1 || pairs[0].I != 0 || pairs[0].J != 1 || pairs[0].Score < 0.99 {
		t.Fatalf("pairs=%+v", pairs)
	}
	recs := []map[string]any{{"text": "alpha"}, {"text": "alpha"}, {"text": ""}}
	if cs := s.CosineClusters(context.Background(), recs, 0.5, 2); len(cs) != 1 || len(cs[0]) != 2 {
		t.Fatalf("clusters=%v", cs)
	}
	// CosineClusters 无 provider / 数量不足。
	if cs := noEmb.CosineClusters(context.Background(), recs, 0.5, 2); cs != nil {
		t.Fatalf("无 provider 应 nil: %v", cs)
	}
	if cs := s.CosineClusters(context.Background(), recs[:1], 0.5, 2); cs != nil {
		t.Fatalf("len<minSize 应 nil: %v", cs)
	}
	// embeddingOfInternal 包装。
	if _, err := s.embeddingOfInternal(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	// getInt 各类型。
	m := map[string]any{}
	cases := []struct {
		val  any
		want int
	}{
		{float64(3), 3}, {int(4), 4}, {int32(2), 2}, {int64(5), 5}, {float32(2.9), 2},
		{json.Number("6"), 6}, {json.Number("6.9"), 6}, {json.Number("bad"), 0},
		{"7", 0}, {true, 0}, {nil, 0},
	}
	for _, c := range cases {
		m["x"] = c.val
		if got := getInt(m, "x"); got != c.want {
			t.Fatalf("val=%v got=%d want=%d", c.val, got, c.want)
		}
	}
	if got := getInt(m, "missing"); got != 0 {
		t.Fatalf("missing got=%d", got)
	}
	if got := getInt(nil, "x"); got != 0 {
		t.Fatalf("nil map got=%d", got)
	}
	// 时间归一化边界。
	if got := normalizeTSValue(nil, nil); got != nil {
		t.Fatalf("nil got=%v", got)
	}
	if got := normalizeTSValue("bad", nil); got != "bad" {
		t.Fatalf("bad got=%v", got)
	}
	// ReloadIfDiskNewer：mtime 未更新/文件缺失分支。
	if s.ReloadIfDiskNewer() {
		t.Fatal("磁盘未更新不应 reload")
	}
}
