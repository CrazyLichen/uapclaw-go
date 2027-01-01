package utils

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// ──────────────────────────── BackgroundTask 测试 ────────────────────────────

func TestBackgroundTask_StartAndWait(t *testing.T) {
	task := NewBackgroundTask("test", "group1", func(ctx context.Context) error {
		return nil
	})

	task.Start(context.Background())
	err := task.Wait()
	if err != nil {
		t.Fatalf("Wait() = %v, want nil", err)
	}
}

func TestBackgroundTask_Stop(t *testing.T) {
	started := make(chan struct{})
	task := NewBackgroundTask("long-running", "group1", func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})

	task.Start(context.Background())
	<-started // 等待任务启动

	err := task.Stop(2 * time.Second)
	// context.Cancelled 会返回，但 Stop 应正常返回
	if err != nil {
		// context.Canceled 是预期行为
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Stop() = %v, want context.Canceled or nil", err)
		}
	}
}

func TestBackgroundTask_Cancel仅下发取消(t *testing.T) {
	canceled := make(chan struct{})
	task := NewBackgroundTask("cancel-only", "group1", func(ctx context.Context) error {
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	})
	task.Start(context.Background())
	task.Cancel()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("Cancel 未在任务内触发 ctx 取消")
	}
	<-task.Done()
}

func TestBackgroundTask_Done(t *testing.T) {
	task := NewBackgroundTask("test", "group1", func(ctx context.Context) error {
		time.Sleep(50 * time.Millisecond)
		return nil
	})

	task.Start(context.Background())

	// 未完成时 Done 不应关闭
	select {
	case <-task.Done():
		t.Fatal("Done() should not be closed yet")
	default:
		// 正确
	}

	// 等待完成
	<-task.Done()
}

func TestBackgroundTask_Error(t *testing.T) {
	expectedErr := errors.New("task failed")
	task := NewBackgroundTask("failing", "group1", func(ctx context.Context) error {
		return expectedErr
	})

	task.Start(context.Background())
	err := task.Wait()
	if err == nil || err.Error() != expectedErr.Error() {
		t.Fatalf("Wait() = %v, want %v", err, expectedErr)
	}
}

// ──────────────────────────── TaskStatus 测试 ────────────────────────────

func TestTaskStatus_IsTerminal(t *testing.T) {
	terminal := []TaskStatus{TaskCompleted, TaskFailed, TaskCancelled, TaskTimeout}
	nonTerminal := []TaskStatus{TaskPending, TaskRunning}

	for _, s := range terminal {
		if !s.IsTerminal() {
			t.Fatalf("%s should be terminal", s)
		}
	}
	for _, s := range nonTerminal {
		if s.IsTerminal() {
			t.Fatalf("%s should not be terminal", s)
		}
	}
}

func TestTaskStatus_String(t *testing.T) {
	tests := []struct {
		status TaskStatus
		want   string
	}{
		{TaskPending, "pending"},
		{TaskRunning, "running"},
		{TaskCompleted, "completed"},
		{TaskFailed, "failed"},
		{TaskCancelled, "cancelled"},
		{TaskTimeout, "timeout"},
	}
	for _, tt := range tests {
		if got := tt.status.String(); got != tt.want {
			t.Fatalf("TaskStatus(%d).String() = %q, want %q", tt.status, got, tt.want)
		}
	}
}

// ──────────────────────────── TaskManager 测试 ────────────────────────────

func newTestManager() *TaskManager {
	return &TaskManager{registry: make(map[string]*Task)}
}

func TestTaskManager_CreateTask(t *testing.T) {
	mgr := newTestManager()

	var executed atomic.Bool
	task, err := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		executed.Store(true)
		return "hello", nil
	}, WithTaskName("test-task"), WithTaskGroup("test-group"))

	if err != nil {
		t.Fatalf("CreateTask() error = %v", err)
	}
	if task.Name != "test-task" {
		t.Fatalf("task.Name = %q, want %q", task.Name, "test-task")
	}
	if task.Group != "test-group" {
		t.Fatalf("task.Group = %q, want %q", task.Group, "test-group")
	}

	// 等待任务完成
	result, err := task.Wait()
	if err != nil {
		t.Fatalf("task.Wait() error = %v", err)
	}
	if result != "hello" {
		t.Fatalf("result = %v, want %q", result, "hello")
	}
	if !executed.Load() {
		t.Fatal("task function was not executed")
	}
}

func TestTaskManager_TaskFailure(t *testing.T) {
	mgr := newTestManager()

	task, err := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		return nil, errors.New("something went wrong")
	})
	if err != nil {
		t.Fatalf("CreateTask() error = %v", err)
	}

	result, err := task.Wait()
	if err == nil {
		t.Fatal("task.Wait() should return error for failed task")
	}
	if result != nil {
		t.Fatalf("result = %v, want nil", result)
	}

	if !task.IsTerminal() {
		t.Fatal("task should be in terminal state")
	}
	task.mu.RLock()
	status := task.Status
	task.mu.RUnlock()
	if status != TaskFailed {
		t.Fatalf("task.Status = %s, want failed", status)
	}
}

func TestTaskManager_CancelTask(t *testing.T) {
	mgr := newTestManager()

	started := make(chan struct{})
	task, err := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatalf("CreateTask() error = %v", err)
	}

	<-started // 等待任务启动

	cancelled := mgr.Cancel(task.ID, "test_cancel", "")
	if !cancelled {
		t.Fatal("Cancel() should return true")
	}

	// 等待任务完成
	<-task.done

	task.mu.RLock()
	status := task.Status
	reason := task.CancelReason
	task.mu.RUnlock()

	if status != TaskCancelled {
		t.Fatalf("task.Status = %s, want cancelled", status)
	}
	if reason != "test_cancel" {
		t.Fatalf("task.CancelReason = %q, want %q", reason, "test_cancel")
	}
}

func TestTaskManager_CancelGroup(t *testing.T) {
	mgr := newTestManager()

	started1 := make(chan struct{})
	started2 := make(chan struct{})

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		close(started1)
		<-ctx.Done()
		return nil, ctx.Err()
	}, WithTaskGroup("workers"))

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		close(started2)
		<-ctx.Done()
		return nil, ctx.Err()
	}, WithTaskGroup("workers"))

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(5 * time.Second)
		return "other", nil
	}, WithTaskGroup("other"))

	<-started1
	<-started2

	count := mgr.CancelGroup("workers", "group_cancel")
	if count != 2 {
		t.Fatalf("CancelGroup() = %d, want 2", count)
	}
}

func TestTaskManager_TaskTimeout(t *testing.T) {
	mgr := newTestManager()

	task, err := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(5 * time.Second)
		return "too slow", nil
	}, WithTaskTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatalf("CreateTask() error = %v", err)
	}

	_, _ = task.Wait()

	task.mu.RLock()
	status := task.Status
	task.mu.RUnlock()

	if status != TaskTimeout {
		t.Fatalf("task.Status = %s, want timeout", status)
	}
}

func TestTaskManager_RemoveCompleted(t *testing.T) {
	mgr := newTestManager()

	// 创建并完成一个任务
	task, _ := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		return "done", nil
	})
	_, _ = task.Wait()

	// 创建一个运行中的任务
	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(5 * time.Second)
		return nil, nil
	})

	count := mgr.RemoveCompleted()
	if count != 1 {
		t.Fatalf("RemoveCompleted() = %d, want 1", count)
	}
}

func TestTaskManager_WaitGroup(t *testing.T) {
	mgr := newTestManager()

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(50 * time.Millisecond)
		return 1, nil
	}, WithTaskGroup("calc"))

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(100 * time.Millisecond)
		return 2, nil
	}, WithTaskGroup("calc"))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	results := mgr.WaitGroup(ctx, "calc")
	if len(results) != 2 {
		t.Fatalf("WaitGroup() returned %d results, want 2", len(results))
	}
}

func TestTaskManager_CascadeCancel(t *testing.T) {
	mgr := newTestManager()

	// 创建父任务
	parentStarted := make(chan struct{})
	parent, _ := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		close(parentStarted)
		<-ctx.Done()
		return nil, ctx.Err()
	}, WithTaskName("parent"))

	<-parentStarted

	// 创建子任务
	childStarted := make(chan struct{})
	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		close(childStarted)
		<-ctx.Done()
		return nil, ctx.Err()
	}, WithTaskName("child"), WithTaskParentID(parent.ID))

	<-childStarted

	// 级联取消
	count := mgr.CascadeCancel(parent.ID, "test_cascade", "")
	if count < 1 {
		t.Fatalf("CascadeCancel() = %d, want at least 1", count)
	}
}

func TestTaskManager_GetTaskTree(t *testing.T) {
	mgr := newTestManager()

	parent, _ := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(5 * time.Second)
		return nil, nil
	}, WithTaskName("parent"))

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(5 * time.Second)
		return nil, nil
	}, WithTaskName("child"), WithTaskParentID(parent.ID))

	tree := mgr.GetTaskTree(parent.ID)
	if tree == "" {
		t.Fatal("GetTaskTree() returned empty string")
	}
}

func TestTask_DisplayName(t *testing.T) {
	tests := []struct {
		name string
		id   string
		want string
	}{
		{"with name", "abc123", "my-task"},
		{"without name", "abc123def456", "abc123de"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := &Task{ID: tt.id, Name: tt.name}
			if tt.name == "with name" {
				task.Name = "my-task"
			} else {
				task.Name = ""
			}
			got := task.DisplayName()
			if got != tt.want {
				t.Fatalf("DisplayName() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTaskManager_CancelNonExistentTask(t *testing.T) {
	mgr := newTestManager()
	result := mgr.Cancel("nonexistent", "test", "")
	if result {
		t.Fatal("Cancel() should return false for non-existent task")
	}
}

func TestTaskManager_CancelAlreadyCompletedTask(t *testing.T) {
	mgr := newTestManager()

	task, _ := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		return "done", nil
	})
	_, _ = task.Wait()

	// 尝试取消已完成的任务
	result := mgr.Cancel(task.ID, "too_late", "")
	if result {
		t.Fatal("Cancel() should return false for completed task")
	}
}

// TestBackgroundTask_Name 测试 Name 方法
func TestBackgroundTask_Name(t *testing.T) {
	task := NewBackgroundTask("my-task", "group1", func(ctx context.Context) error {
		return nil
	})
	if task.Name() != "my-task" {
		t.Errorf("Name() = %q，期望 my-task", task.Name())
	}
}

// TestBackgroundTask_Group 测试 Group 方法
func TestBackgroundTask_Group(t *testing.T) {
	task := NewBackgroundTask("test", "my-group", func(ctx context.Context) error {
		return nil
	})
	if task.Group() != "my-group" {
		t.Errorf("Group() = %q，期望 my-group", task.Group())
	}
}

// TestGetTaskManager 测试全局 TaskManager 单例
func TestGetTaskManager(t *testing.T) {
	mgr := GetTaskManager()
	if mgr == nil {
		t.Fatal("GetTaskManager() 不应返回 nil")
	}
	// 再次获取应为同一实例
	mgr2 := GetTaskManager()
	if mgr != mgr2 {
		t.Error("GetTaskManager() 应返回同一实例")
	}
}

// TestTaskManager_CancelAll 测试取消所有运行中的任务
func TestTaskManager_CancelAll(t *testing.T) {
	mgr := newTestManager()

	started1 := make(chan struct{})
	started2 := make(chan struct{})

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		close(started1)
		<-ctx.Done()
		return nil, ctx.Err()
	}, WithTaskGroup("workers"))

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		close(started2)
		<-ctx.Done()
		return nil, ctx.Err()
	}, WithTaskGroup("other"))

	<-started1
	<-started2

	count := mgr.CancelAll("cancel_all")
	if count < 2 {
		t.Fatalf("CancelAll() = %d，期望至少 2", count)
	}
}

// TestTaskManager_Get 测试获取指定任务
func TestTaskManager_Get(t *testing.T) {
	mgr := newTestManager()

	task, _ := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		return "result", nil
	})
	_, _ = task.Wait()

	got, ok := mgr.Get(task.ID)
	if !ok {
		t.Fatal("Get() 应返回 true")
	}
	if got.ID != task.ID {
		t.Error("Get() 应返回正确任务")
	}

	_, ok = mgr.Get("nonexistent")
	if ok {
		t.Error("Get() 对不存在的任务应返回 false")
	}
}

// TestTaskManager_WaitAll 测试等待所有任务完成
func TestTaskManager_WaitAll(t *testing.T) {
	mgr := newTestManager()

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(50 * time.Millisecond)
		return 1, nil
	})

	_, _ = mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		time.Sleep(100 * time.Millisecond)
		return 2, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	results := mgr.WaitAll(ctx)
	if len(results) != 2 {
		t.Fatalf("WaitAll() 返回 %d 个结果，期望 2", len(results))
	}
}

// TestWithTaskMetadata 测试任务元数据选项
func TestWithTaskMetadata(t *testing.T) {
	mgr := newTestManager()

	task, err := mgr.CreateTask(context.Background(), func(ctx context.Context) (any, error) {
		return "done", nil
	}, WithTaskMetadata(map[string]any{"env": "test"}))
	if err != nil {
		t.Fatalf("CreateTask 失败: %v", err)
	}
	_, _ = task.Wait()

	if task.Metadata["env"] != "test" {
		t.Errorf("Metadata['env'] 期望 test，实际 %v", task.Metadata["env"])
	}
}

// ──────────────────────────── G03 ready Event 测试 ────────────────────────────

// TestCreateBackgroundTask_ManagerTaskWait 测试 CreateBackgroundTask 走 TaskManager 路径时 Wait 不阻塞
func TestCreateBackgroundTask_ManagerTaskWait(t *testing.T) {
	_ = GetTaskManager() // 确保单例初始化

	handle, err := CreateBackgroundTask(context.Background(), func(ctx context.Context) error {
		time.Sleep(100 * time.Millisecond)
		return nil
	}, "test-mgr-wait", "test-group")
	if err != nil {
		t.Fatalf("CreateBackgroundTask() error = %v", err)
	}

	waitErr := handle.Wait()
	if waitErr != nil {
		t.Fatalf("Wait() = %v, want nil", waitErr)
	}

	// 验证 managerTask 已设置
	handle.mu.Lock()
	mgrTask := handle.managerTask
	handle.mu.Unlock()
	if mgrTask == nil {
		t.Fatal("managerTask 应不为 nil（TaskManager 路径）")
	}
}

// TestCreateBackgroundTask_ManagerTaskDoneClosed 测试 TaskManager 路径下 Done() 在任务结束后关闭。
// 回归守卫：manager 路径不经过 Start()，若未镜像完成信号，Done() 永不关闭，
// 导致 EvolutionRail.DrainPendingHostEvents(wait=true) 白等到超时（生产默认 600s）。
func TestCreateBackgroundTask_ManagerTaskDoneClosed(t *testing.T) {
	_ = GetTaskManager() // 确保走 TaskManager 路径

	released := make(chan struct{})
	handle, err := CreateBackgroundTask(context.Background(), func(ctx context.Context) error {
		<-released
		return nil
	}, "test-mgr-done", "test-group")
	if err != nil {
		t.Fatalf("CreateBackgroundTask() error = %v", err)
	}

	// 任务未结束前 Done 不应关闭
	select {
	case <-handle.Done():
		t.Fatal("任务未完成时 Done() 不应关闭")
	case <-time.After(20 * time.Millisecond):
	}

	close(released)

	select {
	case <-handle.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("任务完成后 Done() 应关闭（manager 路径需镜像完成信号）")
	}
}

// TestStartBackgroundTask_GoroutineWait 测试 StartBackgroundTask  goroutine 路径时 Wait 不阻塞
func TestStartBackgroundTask_GoroutineWait(t *testing.T) {
	handle := StartBackgroundTask(func(ctx context.Context) error {
		return nil
	}, "test-sync-wait", "test-group")

	waitErr := handle.Wait()
	if waitErr != nil {
		t.Fatalf("Wait() = %v, want nil", waitErr)
	}

	// 验证 goroutine 路径无 managerTask
	handle.mu.Lock()
	mgrTask := handle.managerTask
	handle.mu.Unlock()
	if mgrTask != nil {
		t.Fatal("managerTask 应为 nil（goroutine 路径）")
	}
}

// TestCreateBackgroundTask_ManagerTaskStop 测试 CreateBackgroundTask 走 TaskManager 路径时 Stop 委托取消
func TestCreateBackgroundTask_ManagerTaskStop(t *testing.T) {
	_ = GetTaskManager() // 确保单例初始化

	started := make(chan struct{})
	handle, err := CreateBackgroundTask(context.Background(), func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, "test-mgr-stop", "test-group")
	if err != nil {
		t.Fatalf("CreateBackgroundTask() error = %v", err)
	}

	<-started

	stopErr := handle.Stop(2 * time.Second)
	// context.Canceled 是预期行为
	if stopErr != nil && !errors.Is(stopErr, context.Canceled) {
		t.Fatalf("Stop() = %v, want context.Canceled or nil", stopErr)
	}
}
