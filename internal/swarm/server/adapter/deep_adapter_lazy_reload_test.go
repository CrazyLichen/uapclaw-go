package adapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeLazyReloadAdapter 记录 ReloadAgentConfig 调用的桩。
// 仅用于懒重载机制单测（不触发真实 instance 重载）。
type fakeLazyReloadAdapter struct {
	stubAdapter
	calls []fakeLazyReloadCall
	err   error
}

// fakeLazyReloadCall 一次重载调用的参数快照。
type fakeLazyReloadCall struct {
	configBase map[string]any
	env        map[string]any
	targetSid  string
	scopes     []string
}

// ReloadAgentConfig 记录调用并按注入的 err 返回。
func (f *fakeLazyReloadAdapter) ReloadAgentConfig(_ context.Context, configBase map[string]any,
	env map[string]any, targetSessionID string, reloadScopes []string) error {
	f.calls = append(f.calls, fakeLazyReloadCall{configBase: configBase, env: env,
		targetSid: targetSessionID, scopes: reloadScopes})
	return f.err
}

func newLazyRoot() *DeepAdapter {
	root := NewDeepAdapter()
	root.sessionAdapters = newSessionAdapterCache()
	return root
}

// TestMarkSessionAdaptersStaleForReload_版本推进与快照 对齐 Python :3395-3412。
func TestMarkSessionAdaptersStaleForReload_版本推进与快照(t *testing.T) {
	root := newLazyRoot()
	base := map[string]any{"models": map[string]any{"k": "v"}}
	root.markSessionAdaptersStaleForReload(base, map[string]any{"FOO": "1"}, []string{"model"})

	st := &root.sessionAdapters.reload
	st.mu.Lock()
	defer st.mu.Unlock()
	assert.Equal(t, 1, st.configVersion)
	assert.NotNil(t, st.pendingConfigBase)
	// deepcopy 语义：改源不影响快照
	base["models"].(map[string]any)["k"] = "changed"
	assert.Equal(t, "v", st.pendingConfigBase["models"].(map[string]any)["k"])
	assert.Equal(t, "1", st.pendingEnvOverrides["FOO"])
	scopes := scopesSetToSlice(st.pendingScopes)
	assert.Equal(t, []string{"model"}, scopes)
	assert.NotNil(t, st.pendingConfigStamp, "应记录磁盘配置文件身份戳")
}

// TestReloadSessionAdapterIfStale_版本未落后不重载 对齐 Python :3427-3428。
func TestReloadSessionAdapterIfStale_版本未落后不重载(t *testing.T) {
	root := newLazyRoot()
	child := &fakeLazyReloadAdapter{}
	root.sessionAdapters.remember("s1", child)
	st := &root.sessionAdapters.reload
	st.mu.Lock()
	st.versions["s1"] = 1
	st.configVersion = 1
	st.mu.Unlock()

	root.reloadSessionAdapterIfStale(t.Context(), "s1", child, false, false)
	assert.Empty(t, child.calls)
}

// TestReloadSessionAdapterIfStale_落后则懒重载 对齐 Python :3481-3503。
func TestReloadSessionAdapterIfStale_落后则懒重载(t *testing.T) {
	root := newLazyRoot()
	child := &fakeLazyReloadAdapter{}
	root.sessionAdapters.remember("s1", child)
	root.markSessionAdaptersStaleForReload(
		map[string]any{"models": "m"}, map[string]any{"E": "e"}, []string{"model"})

	root.reloadSessionAdapterIfStale(t.Context(), "s1", child, false, false)
	require.Len(t, child.calls, 1)
	assert.Equal(t, "m", child.calls[0].configBase["models"])
	assert.Equal(t, "e", child.calls[0].env["E"])
	assert.Equal(t, "s1", child.calls[0].targetSid)
	assert.Equal(t, []string{"model"}, child.calls[0].scopes)
	// 成功后版本对齐 + 台账清空
	st := &root.sessionAdapters.reload
	st.mu.Lock()
	defer st.mu.Unlock()
	assert.Equal(t, 1, st.versions["s1"])
	assert.Empty(t, st.reloadFailures)
}

// TestReloadSessionAdapterIfStale_失败记台账并抑制重试 对齐 Python :3451-3469/:3490-3501。
func TestReloadSessionAdapterIfStale_失败记台账并抑制重试(t *testing.T) {
	root := newLazyRoot()
	child := &fakeLazyReloadAdapter{err: errors.New("reload boom")}
	root.sessionAdapters.remember("s1", child)
	root.markSessionAdaptersStaleForReload(map[string]any{}, nil, nil)

	// 第一次：执行失败 → 台账
	root.reloadSessionAdapterIfStale(t.Context(), "s1", child, false, false)
	require.Len(t, child.calls, 1)
	st := &root.sessionAdapters.reload
	st.mu.Lock()
	failed, ok := st.reloadFailures["s1"]
	st.mu.Unlock()
	require.True(t, ok)
	assert.Equal(t, 1, failed.version)

	// 窗口内第二次：抑制（不再调用 child）
	root.reloadSessionAdapterIfStale(t.Context(), "s1", child, false, false)
	assert.Len(t, child.calls, 1)
}

// TestReloadSessionAdapterIfStale_externalBinding直接对齐 对齐 Python :3423-3426。
func TestReloadSessionAdapterIfStale_externalBinding直接对齐(t *testing.T) {
	root := newLazyRoot()
	boundChild := NewDeepAdapter()
	boundChild.externalHarnessBinding = &ResolvedExternalHarnessBinding{Kind: externalHarnessKind}
	root.sessionAdapters.remember("s1", boundChild)
	root.markSessionAdaptersStaleForReload(map[string]any{}, nil, nil)

	root.reloadSessionAdapterIfStale(t.Context(), "s1", boundChild, false, false)
	st := &root.sessionAdapters.reload
	st.mu.Lock()
	defer st.mu.Unlock()
	assert.Equal(t, 1, st.versions["s1"])
}

// TestFanOutReloadToSessionAdapters_无target标脏不急切重载 本批核心行为修复。
func TestFanOutReloadToSessionAdapters_无target标脏不急切重载(t *testing.T) {
	root := newLazyRoot()
	child := &fakeLazyReloadAdapter{}
	root.sessionAdapters.remember("s1", child)

	root.fanOutReloadToSessionAdapters(t.Context(), map[string]any{"k": "v"}, nil, "", []string{"model"})
	// 不再急切重载任何 child（Python 标脏语义）
	assert.Empty(t, child.calls)
	// child 版本未跟上
	st := &root.sessionAdapters.reload
	st.mu.Lock()
	v := st.versions["s1"]
	cv := st.configVersion
	st.mu.Unlock()
	assert.Less(t, v, cv)
}

// TestFanOutReloadToSessionAdapters_有target单点重载 对齐 Python :13497-13502。
func TestFanOutReloadToSessionAdapters_有target单点重载(t *testing.T) {
	root := newLazyRoot()
	s1 := &fakeLazyReloadAdapter{}
	s2 := &fakeLazyReloadAdapter{}
	root.sessionAdapters.remember("s1", s1)
	root.sessionAdapters.remember("s2", s2)

	root.fanOutReloadToSessionAdapters(t.Context(), map[string]any{"k": "v"}, nil, "s1", []string{"model"})
	// 仅 target child 被重载，其它 child 保持原样
	require.Len(t, s1.calls, 1)
	assert.Equal(t, "s1", s1.calls[0].targetSid)
	assert.Empty(t, s2.calls)
	// target 版本对齐
	st := &root.sessionAdapters.reload
	st.mu.Lock()
	defer st.mu.Unlock()
	assert.Equal(t, st.configVersion, st.versions["s1"])
}

// TestFanOutReloadToSessionAdapters_child自身noOp 对齐 Python :13472-13474。
func TestFanOutReloadToSessionAdapters_child自身noOp(t *testing.T) {
	child := NewDeepAdapter()
	child.MarkAsSessionScoped("s1")
	child.sessionAdapters = newSessionAdapterCache()
	// child 调 fanOut 不 panic、不标脏
	child.fanOutReloadToSessionAdapters(t.Context(), map[string]any{}, nil, "", nil)
	st := &child.sessionAdapters.reload
	st.mu.Lock()
	defer st.mu.Unlock()
	assert.Equal(t, 0, st.configVersion)
}

// TestDropSessionAdapterCacheEntry_清理懒重载状态 对齐 Python :3351-3352。
func TestDropSessionAdapterCacheEntry_清理懒重载状态(t *testing.T) {
	root := newLazyRoot()
	child := &fakeLazyReloadAdapter{err: errors.New("boom")}
	root.sessionAdapters.remember("s1", child)
	root.markSessionAdaptersStaleForReload(map[string]any{}, nil, nil)
	root.reloadSessionAdapterIfStale(t.Context(), "s1", child, false, false)

	root.dropSessionAdapterCacheEntry("s1", false, false)
	st := &root.sessionAdapters.reload
	st.mu.Lock()
	defer st.mu.Unlock()
	assert.NotContains(t, st.versions, "s1")
	assert.NotContains(t, st.reloadFailures, "s1")
}

// TestCurrentConfigFileStamp_正常返回戳 摸底当前环境的 config.yaml 可读性。
func TestCurrentConfigFileStamp_正常返回戳(t *testing.T) {
	stamp := currentConfigFileStamp()
	require.NotNil(t, stamp)
	assert.Positive(t, stamp.size)
}

// TestSessionAdapterReloadRetryInterval_对齐Python常量 常量契约。
func TestSessionAdapterReloadRetryInterval_对齐Python常量(t *testing.T) {
	assert.Equal(t, 30*time.Second, sessionAdapterReloadRetryInterval)
}
