package symphony

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/evaluation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// blockingFingerprintService 阻塞指纹构建直到 ctx 取消，验证 BuildGraphEntry ctx 链。
type blockingFingerprintService struct {
	started  chan struct{}
	canceled chan struct{}
	onceA    sync.Once
	onceB    sync.Once
}

func (f *blockingFingerprintService) Build(
	ctx context.Context, _ bool, _ []models.EvaluationCase,
	_ *evaluation.EvaluationWindow, _ func(map[string]any),
) (*models.FingerprintArtifact, error) {
	f.onceA.Do(func() { close(f.started) })
	<-ctx.Done()
	f.onceB.Do(func() { close(f.canceled) })
	return nil, ctx.Err()
}

// TestBuildGraphEntry_ctx已取消 验证入口级上下文取消立即返回。
func TestBuildGraphEntry_ctx已取消(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	root := t.TempDir()
	_, err := BuildGraphEntry(ctx, filepath.Join(root, "skills"), filepath.Join(root, "graph"),
		nil, true, nil, nil, nil, false, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestBuildGraphEntry_ctx传播至指纹构建 验证构建链使用调用方 ctx（取消可中断）。
func TestBuildGraphEntry_ctx传播至指纹构建(t *testing.T) {
	fake := &blockingFingerprintService{
		started:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	factory := &GraphBuildRuntimeFactory{
		ScanFn: func(_ string, _ *int) (*fingerprint.ScanResult, error) {
			return &fingerprint.ScanResult{}, nil
		},
		FingerprintServiceFn: func(_ *fingerprint.ScanResult, _ string, _ *LLMConfig, _ *swarmcommon.SymphonyConfig) (orchestrationFingerprintService, error) {
			return fake, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	errCh := make(chan error, 1)
	go func() {
		_, err := BuildGraphEntry(ctx, filepath.Join(root, "skills"), filepath.Join(root, "graph"),
			nil, true, func(string, map[string]any) {}, nil, factory, false, nil)
		errCh <- err
	}()
	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		t.Fatal("未进入指纹构建")
	}
	cancel()
	select {
	case <-fake.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("取消未传播至指纹构建 ctx")
	}
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("BuildGraphEntry 未返回")
	}
}

// newBlockingBuildService 构造探针阻塞在 HTTP 请求上的真实服务（ctx 取消可中断）。
func newBlockingBuildService(t *testing.T) (*SwarmSymphonyService, <-chan struct{}) {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	root := t.TempDir()
	raw := map[string]any{
		"enabled": true,
		"paths": map[string]any{
			"skills_root": filepath.Join(root, "skills"),
			"graph_dir":   filepath.Join(root, "graph"),
		},
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default": true,
			"model_client_config": map[string]any{
				"client_provider": "llm_OpenAI", "api_key": "k", "api_base": server.URL,
			},
			"model_config_obj": map[string]any{"model_name": "fake-model"},
		}}},
	}
	var prev func() (map[string]any, error)
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) { return raw, nil })
	t.Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(prev) })
	config := swarmcommon.SymphonyConfigFromDict(raw)
	svc := NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return config, nil }
	return svc, started
}

// TestCancelBuild_中断在途后台构建 验证 CancelBuild 通过 ctx 取消探针并等待退出。
func TestCancelBuild_中断在途后台构建(t *testing.T) {
	svc, started := newBlockingBuildService(t)
	t.Cleanup(func() { _ = svc.Close() })
	first := svc.StartRefreshGraph(context.Background(), true)
	if first["build_status"] != "running" {
		t.Fatalf("first = %v", first)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("后台构建未进入模型探针")
	}
	payload := svc.CancelBuild(context.Background())
	if payload["cancelled"] != true {
		t.Fatalf("cancel payload = %v", payload)
	}
	svc.buildGuard.Lock()
	active := svc.activeBuildID
	svc.buildGuard.Unlock()
	if active != "" {
		t.Fatalf("取消后 activeBuildID = %q", active)
	}
}

// TestCloseContext_取消在途后台构建 验证 CloseContext 取消构建并在 ctx 内等待退出。
func TestCloseContext_取消在途后台构建(t *testing.T) {
	svc, started := newBlockingBuildService(t)
	first := svc.StartRefreshGraph(context.Background(), true)
	if first["build_status"] != "running" {
		t.Fatalf("first = %v", first)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("后台构建未进入模型探针")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := svc.CloseContext(ctx); err != nil {
		t.Fatalf("CloseContext 失败: %v", err)
	}
	svc.buildGuard.Lock()
	active := svc.activeBuildID
	svc.buildGuard.Unlock()
	if active != "" {
		t.Fatalf("关闭后 activeBuildID = %q", active)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("二次 Close 失败: %v", err)
	}
}
