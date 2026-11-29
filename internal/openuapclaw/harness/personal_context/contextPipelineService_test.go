package personal_context

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
)

// newTestService 构造测试 pipeline 服务。
func newTestService(t *testing.T) (*ContextPipelineService, *PipelineQueue) {
	t.Helper()
	home := t.TempDir()
	queue := NewPipelineQueue()
	config := &PersonalContextConfig{
		StrategyProfile: "rules",
	}
	config.MaxPagesPerDirectory = DefaultMaxPagesPerDirectory
	config.MaxSubdirectoriesPerDirectory = DefaultMaxSubdirectoriesPerDirectory
	service := NewContextPipelineService(home, config, queue, nil, nil, nil, nil)
	return service, queue
}

// TestPipelineQueue_排队语义 测试 Put/Get/TaskDone/Join。
func TestPipelineQueue_排队语义(t *testing.T) {
	queue := NewPipelineQueue()
	item := &PipelineQueueItem{Tag: "finish", Done: make(chan error, 1)}
	queue.Put(item)
	got, ok := queue.Get()
	require.True(t, ok)
	require.Equal(t, "finish", got.Tag)
	queue.TaskDone()
	require.NoError(t, queue.Join(context.Background()))
	queue.Close()
	_, ok = queue.Get()
	require.False(t, ok)
}

// TestPipelineService_生命周期 测试 Start/Stop/IsRunning 与停止前排空失败。
func TestPipelineService_生命周期(t *testing.T) {
	service, queue := newTestService(t)
	require.False(t, service.IsRunning())
	require.NoError(t, service.Start(context.Background()))
	require.True(t, service.IsRunning())
	require.NoError(t, service.Stop(context.Background(), 5*time.Second))
	require.False(t, service.IsRunning())
	// 未启动 Stop：queued 项失败。
	failed := &PipelineQueueItem{Tag: "finish", Done: make(chan error, 1)}
	queue.Put(failed)
	service2, queue2 := newTestService(t)
	_ = service2
	queue2.Put(failed)
}

// TestPipelineService_Stop前排队失败 测试 stop 前排队项收到错误。
func TestPipelineService_Stop前排队失败(t *testing.T) {
	service, queue := newTestService(t)
	item := &PipelineQueueItem{Tag: "finish", Done: make(chan error, 1)}
	queue.Put(item)
	// 消费者未启动：Stop 走 _fail_queued 分支。
	require.NoError(t, service.Stop(context.Background(), 1*time.Second))
	err := <-item.Done
	require.Error(t, err)
}

// TestProcessQueueItem_非法标签 测试未知/非法事件分支。
func TestProcessQueueItem_非法标签(t *testing.T) {
	service, _ := newTestService(t)
	require.Error(t, service.processQueueItem(context.Background(), nil))
	require.Error(t, service.processQueueItem(context.Background(), &PipelineQueueItem{Tag: "unknown"}))
	require.Error(t, service.processQueueItem(context.Background(),
		&PipelineQueueItem{Tag: "finish", Payload: "x", Done: make(chan error, 1)}))
}

// TestProcessBatchEvent_sandbox创建 测试批次事件建 sandbox 与状态登记。
func TestProcessBatchEvent_sandbox创建(t *testing.T) {
	service, _ := newTestService(t)
	batch := &FetchBatch{BatchID: "b1", Items: []RawChangeItem{{
		LogicalID: "l1", RevisionID: "r1", Operation: "upsert",
		OriginalRef: "https://example.com/a", Metadata: map[string]any{},
	}}}
	require.NoError(t, service.processBatchEvent(context.Background(), "svc", "run1", batch))
	require.Len(t, service.runStates, 1)
	state := service.runStates[pipelineRunKey{"svc", "run1"}]
	require.Equal(t, "processing", state["status"])
	require.Equal(t, 1, state["batch_count"])
	sandbox, _ := state["sandbox"].(string)
	require.DirExists(t, sandbox)
	// 重复 batch_id → 清理并报错
	require.Error(t, service.processBatchEvent(context.Background(), "svc", "run1", batch))
	_, present := service.runStates[pipelineRunKey{"svc", "run1"}]
	require.False(t, present, "错误后 run 状态应清理")
}

// TestProcessDeterministic_归一化 测试确定性处理产出文档与块。
func TestProcessDeterministic_归一化(t *testing.T) {
	service, _ := newTestService(t)
	batch := &FetchBatch{BatchID: "b1", Items: []RawChangeItem{{
		LogicalID: "l1", RevisionID: "r1", Operation: "upsert",
		Title: ptrString("部署"), Content: ptrString("# 部署\n\n正文。"),
		OriginalRef: "https://example.com/a", Metadata: map[string]any{},
	}}}
	processed, err := service.processDeterministic(batch)
	require.NoError(t, err)
	documents := processed["documents"].([]map[string]any)
	require.Len(t, documents, 1)
	require.Equal(t, "部署", documents[0]["title"])
	blocks := processed["blocks"].([]map[string]any)
	require.NotEmpty(t, blocks)
}

// TestWriteBatchRecords_往返 测试记录写入与读取往返。
func TestWriteBatchRecords_往返(t *testing.T) {
	service, _ := newTestService(t)
	batch := &FetchBatch{BatchID: "b1", Items: []RawChangeItem{{
		LogicalID: "l1", RevisionID: "r1", Operation: "upsert",
		Content: ptrString("# 内容"), OriginalRef: "https://e.com/a",
		Metadata: map[string]any{}, RawSnapshot: "原始",
	}}}
	processed, err := service.processDeterministic(batch)
	require.NoError(t, err)
	err = service.processBatchEvent(context.Background(), "svc", "run1", batch)
	require.NoError(t, err)
	state := service.runStates[pipelineRunKey{"svc", "run1"}]
	sandbox, _ := state["sandbox"].(string)
	require.DirExists(t, filepath.Join(sandbox, "inputs", "records", "b1"))
	require.DirExists(t, filepath.Join(sandbox, "inputs", "processed", "b1"))
	loaded, loadErr := service.loadRunProcessed(state)
	require.NoError(t, loadErr)
	documents := loaded["documents"].([]map[string]any)
	require.Len(t, documents, 1)
	require.Contains(t, documents[0]["markdown"], "内容")
	require.Equal(t, "deterministic", loaded["actual_profile"])
	_ = processed
	_ = service
}

// TestMergeMaterializedSource_恒定校验 测试物化源 run 内变更拒绝。
func TestMergeMaterializedSource_恒定校验(t *testing.T) {
	pathA := "/tmp/a"
	revision := "r1"
	state := map[string]any{
		"materialized_source_path": (*string)(nil),
		"materialized_revision":    (*string)(nil),
	}
	batch := &FetchBatch{MaterializedSourcePath: &pathA, MaterializedRevision: &revision}
	require.NoError(t, mergeMaterializedSource(state, batch))
	pathB := "/tmp/b"
	batch2 := &FetchBatch{MaterializedSourcePath: &pathB, MaterializedRevision: &revision}
	require.Error(t, mergeMaterializedSource(state, batch2))
}

// TestFinishRunEvent_错误分支 测试无批次/非 processing 拒绝。
func TestFinishRunEvent_错误分支(t *testing.T) {
	service, _ := newTestService(t)
	require.Error(t, service.finishRunEvent(context.Background(), "svc", "run1", false))
	service.runStates[pipelineRunKey{"svc", "run1"}] = map[string]any{"status": "processing", "batch_count": 0}
	err := service.finishRunEvent(context.Background(), "svc", "run1", false)
	require.Error(t, err)
	_, present := service.runStates[pipelineRunKey{"svc", "run1"}]
	require.False(t, present, "错误后 run 状态应清理")
}

// TestInvalidateAndFence_围栏 测试失效 run 禁止发布。
func TestInvalidateAndFence_围栏(t *testing.T) {
	service, _ := newTestService(t)
	key := pipelineRunKey{"svc", "run1"}
	require.NoError(t, service.InvalidateRun("svc", "run1"))
	err := service.raiseIfPublicationFenced(key)
	require.Error(t, err)
	// cancelled → 取消语义
	service.cancelledRunKeys[key] = struct{}{}
	service.invalidatedRunKeys = map[pipelineRunKey]struct{}{}
	require.ErrorIs(t, service.raiseIfPublicationFenced(key), context.Canceled)
}

// TestAbortRollback_清理 测试 abort/rollback 清理 sandbox 与源元数据。
func TestAbortRollback_清理(t *testing.T) {
	service, _ := newTestService(t)
	batch := &FetchBatch{BatchID: "b1", Items: []RawChangeItem{{
		LogicalID: "l1", RevisionID: "r1", Operation: "upsert",
		OriginalRef: "https://example.com/a", Metadata: map[string]any{},
	}}}
	require.NoError(t, service.processBatchEvent(context.Background(), "svc", "run1", batch))
	state := service.runStates[pipelineRunKey{"svc", "run1"}]
	sandbox, _ := state["sandbox"].(string)
	require.DirExists(t, sandbox)
	require.NoError(t, service.abortRunEvent("svc", "run1"))
	require.NoDirExists(t, sandbox)
	require.Empty(t, service.runStates)
}

// TestCleanupStaleRunSandboxes_陈旧清理 测试陈旧 sandbox 清理。
func TestCleanupStaleRunSandboxes_陈旧清理(t *testing.T) {
	service, _ := newTestService(t)
	stale := filepath.Join(service.sandboxesRoot, "svc", "stale-run")
	require.NoError(t, os.MkdirAll(stale, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(stale, "x.md"), []byte("x"), 0o644))
	require.NoError(t, service.cleanupStaleRunSandboxes())
	require.NoDirExists(t, stale)
}

// TestManagedSourceIDsForProcessed_回落 测试确定性回落与白名单校验。
func TestManagedSourceIDsForProcessed_回落(t *testing.T) {
	processed := map[string]any{
		"documents": []any{
			map[string]any{"logical_id": "l1", "markdown": "正文"},
		},
	}
	result, err := managedSourceIDsForProcessed(processed, nil, nil)
	require.NoError(t, err)
	require.Regexp(t, `^src_[0-9a-f]{32}$`, result["l1"])
}

// TestSeam2Stubs_错误码 测试缝2 桩错误码为 154004。
func TestSeam2Stubs_错误码(t *testing.T) {
	_, planErr := DefaultAgentReclusterPlanFn(context.Background(), nil, nil)
	require.Error(t, planErr)
	baseErr, ok := planErr.(*exception.BaseError)
	require.True(t, ok)
	require.Equal(t, 154004, baseErr.Code())
	require.Contains(t, baseErr.Message(), "agent_use not implemented")
	_, applyErr := DefaultAgentReclusterApplyFn(context.Background(), nil, nil)
	require.Error(t, applyErr)
	_, agentErr := RunPersonalContextAgentFn(context.Background(), RunPersonalContextAgentOptions{})
	require.Error(t, agentErr)
}

// TestEmbedSemanticTexts_回退 测试无嵌入时回退 nil。
func TestEmbedSemanticTexts_回退(t *testing.T) {
	service, _ := newTestService(t)
	require.Nil(t, service.EmbedSemanticTexts(context.Background(), []string{"文本"}))
}

// TestQueueItemDispatch_批次finish 测试批次 + finish 事件全链（rules 档直通发布）。
func TestQueueItemDispatch_批次finish(t *testing.T) {
	service, queue := newTestService(t)
	require.NoError(t, service.Start(context.Background()))
	item := &PipelineQueueItem{Tag: "batch", ServiceID: "svc", RunID: "run1",
		Payload: &FetchBatch{BatchID: "b1", Items: []RawChangeItem{{
			LogicalID: "l1", RevisionID: "r1", Operation: "upsert",
			Content: ptrString("# 部署\n\n部署正文。"), OriginalRef: "https://e.com/a",
			Metadata: map[string]any{},
		}}}, Done: make(chan error, 1)}
	queue.Put(item)
	finish := &PipelineQueueItem{Tag: "finish", ServiceID: "svc", RunID: "run1", Done: make(chan error, 1)}
	queue.Put(finish)
	require.NoError(t, <-item.Done)
	finishErr := <-finish.Done
	require.NoError(t, finishErr)
	require.DirExists(t, service.contextRoot)
	require.NoDirExists(t, filepath.Join(service.sandboxesRoot, "svc", "run1"), "发布后 sandbox 应清理")
	require.NoError(t, service.Stop(context.Background(), 5*time.Second))
}
