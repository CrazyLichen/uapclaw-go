package kbadmin

import (
	"context"
	"errors"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// TestRunPipeline_按序执行 步骤按声明序执行
func TestRunPipeline_按序执行(t *testing.T) {
	var order []string
	steps := []stageStep{
		{name: "parsing", run: func(context.Context, *ParseJob, *pipelineEnv) error { order = append(order, "parsing"); return nil }},
		{name: "chunking", run: func(context.Context, *ParseJob, *pipelineEnv) error { order = append(order, "chunking"); return nil }},
	}
	env := &pipelineEnv{}
	err := runPipeline(context.Background(), &ParseJob{TaskID: "t1"}, steps, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || order[0] != "parsing" || order[1] != "chunking" {
		t.Fatalf("步骤序不符: %v", order)
	}
}

// TestRunPipeline_ctx取消中断 ctx 取消后停止后续步骤
func TestRunPipeline_ctx取消中断(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ran := false
	steps := []stageStep{
		{name: "parsing", run: func(context.Context, *ParseJob, *pipelineEnv) error { cancel(); return nil }},
		{name: "chunking", run: func(context.Context, *ParseJob, *pipelineEnv) error { ran = true; return nil }},
	}
	err := runPipeline(ctx, &ParseJob{TaskID: "t1"}, steps, &pipelineEnv{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回 ctx.Canceled, got %v", err)
	}
	if ran {
		t.Fatal("取消后后续步骤不得执行")
	}
}

// TestRunPipeline_失败即停 步骤错误透传且后续不执行
func TestRunPipeline_失败即停(t *testing.T) {
	want := errors.New("boom")
	steps := []stageStep{
		{name: "parsing", run: func(context.Context, *ParseJob, *pipelineEnv) error { return want }},
		{name: "chunking", run: func(context.Context, *ParseJob, *pipelineEnv) error { t.Fatal("不应执行"); return nil }},
	}
	if err := runPipeline(context.Background(), &ParseJob{}, steps, &pipelineEnv{}); !errors.Is(err, want) {
		t.Fatalf("错误应透传, got %v", err)
	}
}

// TestPipelinePlans_步骤计划声明 断言两类型计划表内容（新增类型=加一行声明）
func TestPipelinePlans_步骤计划声明(t *testing.T) {
	docSteps := pipelinePlans["document"]
	if len(docSteps) != 3 {
		t.Fatalf("document 计划应 3 步, got %d", len(docSteps))
	}
	for i, want := range []string{"parsing", "chunking", "embedding"} {
		if docSteps[i].name != want {
			t.Fatalf("document 第 %d 步应 %s, got %s", i, want, docSteps[i].name)
		}
	}
	graphSteps := pipelinePlans["graph"]
	if len(graphSteps) != 4 || graphSteps[3].name != "triple" {
		t.Fatalf("graph 计划应 4 步且末步 triple: %+v", graphSteps)
	}
	if _, ok := pipelinePlans["multi"]; ok {
		t.Fatal("multi 聚合库无文档级操作，不得入计划表")
	}
}

// TestParseStep_图像描述关闭过滤图片文档 31.5m 反馈⑨：文档级覆盖 Enabled=false
// → 不装配视觉客户端（captioner/OCR 禁用）且过滤图片衍生文档——不产生
// caption/OCR/image_vector 块。纯逻辑断言走 resolveVisionLLM 短路 + 过滤谓词
func TestParseStep_图像描述关闭过滤图片文档(t *testing.T) {
	if resolveVisionLLM(&DocImageCaptionOverride{Enabled: false}) != nil {
		t.Fatal("Enabled=false 应短路返回 nil 客户端（不装配 captioner）")
	}
	// 自动态（nil 覆盖）：无默认模型配置 → nil（禁用态软失败，此处仅验证不 panic）
	_ = resolveVisionLLM(nil)
	// 过滤谓词：Enabled=false 下图片衍生文档应被剔除（走 chunkStep 同款 isImageSourceDoc）
	docs := []reranker.Document{
		{Text: "正文段落", Metadata: map[string]any{}},
		{Text: "", Metadata: map[string]any{"source_type": "image_caption", "image_path": "/a.png"}},
		{Text: "", Metadata: map[string]any{"source_type": "image_ocr", "image_path": "/b.png"}},
	}
	kept := make([]reranker.Document, 0, len(docs))
	for _, d := range docs {
		if isImageSourceDoc(d) {
			continue
		}
		kept = append(kept, d)
	}
	if len(kept) != 1 || kept[0].Text != "正文段落" {
		t.Fatalf("Enabled=false 应仅保留正文文档: %+v", kept)
	}
}
