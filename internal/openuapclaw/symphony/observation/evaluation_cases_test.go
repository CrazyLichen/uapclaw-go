package observation

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

func testEvaluationCase(caseID string) models.EvaluationCase {
	success := true
	e2e := 100.0
	latency, _ := models.NewLatency(nil, &e2e)
	eventTime := "2026-08-25T01:02:03Z"
	item, err := models.NewEvaluationCase(caseID, "weather", "skill", "what is the weather?", nil, nil,
		[]map[string]any{{"role": "user", "content": "what is the weather?"}},
		"sunny", &success, latency, &eventTime)
	if err != nil {
		panic(err)
	}
	return *item
}

func TestEvaluationCaseStore_RoundTripAndDedup(t *testing.T) {
	root := t.TempDir()
	store := NewEvaluationCaseStore(root)
	if cases, err := store.Load(); err != nil || cases != nil {
		t.Fatalf("missing file: %v %v", cases, err)
	}
	if err := store.Append([]models.EvaluationCase{testEvaluationCase("c1"), testEvaluationCase("c2")}); err != nil {
		t.Fatal(err)
	}
	if err := store.Append([]models.EvaluationCase{testEvaluationCase("c1")}); err != nil {
		t.Fatal(err)
	}
	cases, err := store.Load()
	if err != nil || len(cases) != 2 {
		t.Fatalf("cases=%v err=%v", cases, err)
	}
	if cases[0].CaseID != "c1" || cases[0].Query != "what is the weather?" {
		t.Fatalf("case = %+v", cases[0])
	}
	path := filepath.Join(root, "evolution", "evaluation_cases.jsonl")
	data, err := os.ReadFile(path)
	if err != nil || strings.Count(string(data), "\n") != 3 {
		t.Fatalf("file lines = %d err=%v", strings.Count(string(data), "\n"), err)
	}
	// corrupt line / invalid case skipped
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString("not-json\n{\"case_id\":\"bad\"}\n\n")
	_ = file.Close()
	cases, err = store.Load()
	if err != nil || len(cases) != 2 {
		t.Fatalf("after corrupt cases=%v err=%v", cases, err)
	}
}

func TestEvaluationCaseStore_ConcurrentAppend(t *testing.T) {
	store := NewEvaluationCaseStore(t.TempDir())
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				_ = store.Append([]models.EvaluationCase{testEvaluationCase(string(rune('a'+worker)) + string(rune('0'+i)))})
			}
		}(worker)
	}
	wg.Wait()
	cases, err := store.Load()
	if err != nil || len(cases) != 20 {
		t.Fatalf("cases=%d err=%v", len(cases), err)
	}
}
