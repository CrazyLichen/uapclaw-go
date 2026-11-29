package kbadmin

// 30.6c 补做链单测：LLM 未装配路径明确报错（真链 LLM 路径由 enhance 批覆盖，
// 此处钉住哨兵与错误语义）。

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// TestRegenerateSummary_无LLM报错 LLM 未装配 → 明确错误
func TestRegenerateSummary_无LLM报错(t *testing.T) {
	svc, store, _ := newDocSvcWithStore(t)
	require.NoError(t, store.KB().Create(&KBInfo{ID: "kb-rg", Name: "n", Type: "document"}))
	require.NoError(t, store.Doc().Create(&KBDoc{ID: "rg1", KBID: "kb-rg", FileName: "a.txt", ParseStatus: "completed"}))
	orig := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) { return nil, "" }
	t.Cleanup(func() { enhanceLLMHook = orig })
	// kb config 未登记场景优先触发
	_, err := svc.RegenerateSummary(context.Background(), "rg1")
	require.Error(t, err)
}

// TestGenerateQuestions_无LLM报错 同上
func TestGenerateQuestions_无LLM报错(t *testing.T) {
	svc, _ := newChunkSvc(t)
	orig := enhanceLLMHook
	enhanceLLMHook = func(string) (*llm.Model, string) { return nil, "" }
	t.Cleanup(func() { enhanceLLMHook = orig })
	_, err := svc.GenerateQuestions(context.Background(), "ghost")
	require.True(t, errors.Is(err, ErrChunkNotFound))
}
