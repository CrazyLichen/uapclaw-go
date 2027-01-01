package ttse

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

type seqEmbedding struct {
	id, model string
	query     func(string) ([]float64, error)
	docs      func([]string) ([][]float64, error)
}

func (e *seqEmbedding) ID() string    { return e.id }
func (e *seqEmbedding) Model() string { return e.model }
func (e *seqEmbedding) EmbedQuery(_ context.Context, s string) ([]float64, error) {
	return e.query(s)
}
func (e *seqEmbedding) EmbedDocuments(_ context.Context, ss []string) ([][]float64, error) {
	if e.docs != nil {
		return e.docs(ss)
	}
	out := make([][]float64, len(ss))
	for i, s := range ss {
		v, err := e.query(s)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func TestEmbeddingAvailable_探针缓存与失败重试窗口(t *testing.T) {
	calls := 0
	e := &seqEmbedding{id: "fake", model: "m", query: func(string) ([]float64, error) {
		calls++
		return []float64{1, 0}, nil
	}}
	s := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "bank.json"), Embedding: e})
	for i := 0; i < 3; i++ {
		if !s.EmbeddingAvailable(context.Background()) {
			t.Fatal("应可用")
		}
	}
	if calls != 1 {
		t.Fatalf("探针应缓存 calls=%d", calls)
	}
}

func TestEmbeddingOf_批失败逐条回退(t *testing.T) {
	e := &seqEmbedding{id: "fake", model: "m",
		query: func(s string) ([]float64, error) {
			if s == embeddingProbeText {
				return []float64{1}, nil
			}
			return []float64{float64(len(s))}, nil
		},
		docs: func([]string) ([][]float64, error) { return nil, errors.New("batch down") },
	}
	s := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "bank.json"), Embedding: e})
	got, err := s.EmbeddingOf(context.Background(), "abc")
	if err != nil || len(got) != 1 || got[0] != 3 {
		t.Fatalf("got=%v err=%v", got, err)
	}
}

func TestCosine_空与维度不一致返回零(t *testing.T) {
	if Cosine(nil, []float64{1}) != 0 || Cosine([]float64{1}, []float64{1, 2}) != 0 {
		t.Fatal("异常输入应返回 0")
	}
	if got := Cosine([]float64{1, 0}, []float64{1, 0}); got != 1 {
		t.Fatalf("got=%v", got)
	}
}

func TestFindDuplicate_余弦阈值命中(t *testing.T) {
	e := &seqEmbedding{id: "fake", model: "m", query: func(s string) ([]float64, error) {
		switch {
		case s == embeddingProbeText:
			return []float64{1, 0}, nil
		case strings.Contains(s, "alpha"):
			return []float64{1, 0}, nil
		default:
			return []float64{0.99, 0.01}, nil
		}
	}}
	s := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "bank.json"), Embedding: e, DedupThreshold: 0.98})
	s.AddFact("alpha rule")
	s.mu.Lock()
	got := s.findDuplicateLocked(context.Background(), "alpha rule paraphrase", s.facts)
	s.mu.Unlock()
	if got == nil {
		t.Fatal("应命中语义重复")
	}
}

func TestCosineClusters_稳定输出(t *testing.T) {
	e := &seqEmbedding{id: "fake", model: "m", query: func(s string) ([]float64, error) {
		if strings.Contains(s, "a") {
			return []float64{1, 0}, nil
		}
		return []float64{0, 1}, nil
	}}
	s := NewTTSERecordStore(&TTSEConfig{StorePath: filepath.Join(t.TempDir(), "bank.json"), Embedding: e})
	records := []map[string]any{{"text": "a1"}, {"text": "a2"}, {"text": "b1"}}
	cs := s.CosineClusters(context.Background(), records, 0.72, 2)
	if len(cs) != 1 || len(cs[0]) != 2 {
		t.Fatalf("clusters=%v", cs)
	}
}
