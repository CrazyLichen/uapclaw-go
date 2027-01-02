package adapter

import (
	"context"
	"testing"

	memrail "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/memory"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestHandleExternalMemoryRailByConfig_provider清空后不注册
// 回归偏差 #5：IsExternalMemoryEnabled 补 provider 非空判断后，
// provider 清空（engine 仍 both）应走禁用分支，不误注册
func TestHandleExternalMemoryRailByConfig_provider清空后不注册(t *testing.T) {
	d := NewDeepAdapter()
	d.configBase = map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{"provider": ""},
	}}
	// 外接记忆未注册时调用禁用分支：不应 panic、不应误注册
	d.handleExternalMemoryRailByConfig(context.Background())
	if d.externalMemoryRailRegistered {
		t.Error("provider 为空时不应处于已注册状态")
	}
	if d.externalMemoryRail != nil {
		t.Error("provider 为空时不应构建 rail")
	}
}

// TestHandleExternalMemoryRailByConfig_启用但构建失败不注册
// provider 配置残缺（mem0 无 key）→ buildExternalMemoryRail 返回 nil → 不注册
func TestHandleExternalMemoryRailByConfig_启用但构建失败不注册(t *testing.T) {
	d := NewDeepAdapter()
	t.Setenv("MEM0_API_KEY", "") // 防 CI 环境泄漏
	d.configBase = map[string]any{"memory": map[string]any{
		"engine": "both",
		"external": map[string]any{
			"provider": "mem0",
			"mem0":     map[string]any{}, // 无 api_key
		},
	}}
	d.handleExternalMemoryRailByConfig(context.Background())
	if d.externalMemoryRailRegistered {
		t.Error("mem0 无 api_key 构建失败时不应注册")
	}
	if d.externalMemoryRail != nil {
		t.Error("构建失败时 rail 字段应保持 nil")
	}
}

// TestHandleExternalMemoryRailByConfig_构建成功存字段
// instance 为 nil 时（RegisterRail 跳过）构建成功的 rail 仍应存储到字段
func TestHandleExternalMemoryRailByConfig_构建成功存字段(t *testing.T) {
	d := NewDeepAdapter()
	t.Setenv("MEM0_API_KEY", "test-key") // t.Setenv 测试结束自动恢复原值
	d.configBase = map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{"provider": "mem0"},
	}}
	d.handleExternalMemoryRailByConfig(context.Background())
	if d.externalMemoryRail == nil {
		t.Fatal("构建成功时 rail 应存储到字段")
	}
	if _, ok := d.externalMemoryRail.(*memrail.ExternalMemoryRail); !ok {
		t.Errorf("rail 类型 = %T, want *memrail.ExternalMemoryRail", d.externalMemoryRail)
	}
	// instance 为 nil：registered 不置位
	if d.externalMemoryRailRegistered {
		t.Error("instance 为 nil 时 registered 不应置位")
	}
	// 幂等：已构建（!registered）再次调用不重复构建破坏字段
	d.handleExternalMemoryRailByConfig(context.Background())
	if d.externalMemoryRail == nil {
		t.Error("二次调用后 rail 字段应保持非 nil")
	}
}

// TestHandleExternalMemoryRailByConfig_热重载注销
// 偏差 #5 端到端：已注册状态下 provider 清空（engine 仍 both）→
// 走注销分支：OnSessionEnd(nil) 不 panic、字段清空、registered 复位
func TestHandleExternalMemoryRailByConfig_热重载注销(t *testing.T) {
	d := NewDeepAdapter()
	t.Setenv("MEM0_API_KEY", "test-key")

	// 第一阶段：构建 rail 存字段
	d.configBase = map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{"provider": "mem0"},
	}}
	d.handleExternalMemoryRailByConfig(context.Background())
	if d.externalMemoryRail == nil {
		t.Fatal("前置条件失败：应构建 rail")
	}
	// 模拟 instance 注册成功（instance 为 nil 无法真注册）
	d.externalMemoryRailRegistered = true

	// 第二阶段：热重载清空 provider（engine 仍 both）
	d.configBase = map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{"provider": ""},
	}}
	d.handleExternalMemoryRailByConfig(context.Background())

	// 注销分支断言：字段清空 + registered 复位（OnSessionEnd nil 不 panic）
	if d.externalMemoryRail != nil {
		t.Error("热重载清空 provider 后 rail 字段应清空")
	}
	if d.externalMemoryRailRegistered {
		t.Error("热重载清空 provider 后 registered 应复位 false")
	}
}

// TestHandleExternalMemoryRailByConfig_engine切换builtin注销
// engine 从 both 改为 builtin（provider 保留）→ 同样走注销分支
func TestHandleExternalMemoryRailByConfig_engine切换builtin注销(t *testing.T) {
	d := NewDeepAdapter()
	t.Setenv("MEM0_API_KEY", "test-key")

	d.configBase = map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{"provider": "mem0"},
	}}
	d.handleExternalMemoryRailByConfig(context.Background())
	d.externalMemoryRailRegistered = true

	// engine 切换为 builtin：IsExternalMemoryAllowed false → 注销
	d.configBase = map[string]any{"memory": map[string]any{
		"engine":   "builtin",
		"external": map[string]any{"provider": "mem0"},
	}}
	d.handleExternalMemoryRailByConfig(context.Background())
	if d.externalMemoryRail != nil || d.externalMemoryRailRegistered {
		t.Error("engine 切换 builtin 后应注销外接记忆 rail")
	}
}

// TestHandleExternalMemoryRailByConfig_react段快照不参与判定
// S-11 回归：memory 段只存在于 configCache（react 段快照）而 configBase 无该段时，
// 必须判定为未启用——锁死"配置判定只能读完整配置"的契约，防止再次误传 configCache。
func TestHandleExternalMemoryRailByConfig_react段快照不参与判定(t *testing.T) {
	d := NewDeepAdapter()
	t.Setenv("MEM0_API_KEY", "test-key")
	// 只有 react 段快照里有 memory 配置（模拟修复前的错误入参）
	d.configCache = map[string]any{"memory": map[string]any{
		"engine":   "both",
		"external": map[string]any{"provider": "mem0"},
	}}
	d.configBase = map[string]any{"react": map[string]any{}}

	d.handleExternalMemoryRailByConfig(context.Background())

	if d.externalMemoryRail != nil {
		t.Error("configCache 中的 memory 段不应参与判定")
	}
	if d.externalMemoryRailRegistered {
		t.Error("configCache 中的 memory 段不应触发注册")
	}
}

// TestDeepAdapter_resolveEnableSubagentRuntime 测试从产品配置解析 runtime 开关。
// Python: _resolve_enable_subagent_runtime (interface_deep.py:11717-11724)
func TestDeepAdapter_resolveEnableSubagentRuntime(t *testing.T) {
	d := NewDeepAdapter()
	onCfg := map[string]any{"react": map[string]any{
		"subagent_runtime": map[string]any{"enabled": true},
	}}
	offCfg := map[string]any{"react": map[string]any{
		"subagent_runtime": map[string]any{"enabled": false},
	}}
	if !d.resolveEnableSubagentRuntime(onCfg) {
		t.Fatal("enabled=true 时应返回 true")
	}
	if d.resolveEnableSubagentRuntime(offCfg) {
		t.Fatal("enabled=false 时应返回 false")
	}
	if d.resolveEnableSubagentRuntime(nil) {
		t.Fatal("配置缺失时应返回 false")
	}
	// configBase 为 nil 时回退配置快照
	d.setConfigSnapshots(nil, onCfg)
	if !d.resolveEnableSubagentRuntime(nil) {
		t.Fatal("nil configBase 应回退快照并返回 true")
	}
}

// TestDeepAdapter_buildSubagentRail_读取Runtime开关 测试 buildSubagentRail 透传配置开关。
func TestDeepAdapter_buildSubagentRail_读取Runtime开关(t *testing.T) {
	d := NewDeepAdapter()
	d.setConfigSnapshots(nil, map[string]any{"react": map[string]any{
		"subagent_runtime": map[string]any{"enabled": true},
	}})
	if rail := d.buildSubagentRail(); !rail.EnableSubagentRuntime() {
		t.Fatal("配置开启时 rail 应启用 runtime")
	}

	d.setConfigSnapshots(nil, map[string]any{"react": map[string]any{
		"subagent_runtime": map[string]any{"enabled": false},
	}})
	if rail := d.buildSubagentRail(); rail.EnableSubagentRuntime() {
		t.Fatal("配置关闭时 rail 不应启用 runtime")
	}
}

// TestDeepAdapter_makeDeepAgentConfig_透传EnableSubagentRuntime 测试热重载配置写入开关。
func TestDeepAdapter_makeDeepAgentConfig_透传EnableSubagentRuntime(t *testing.T) {
	d := NewDeepAdapter()
	configBase := map[string]any{"react": map[string]any{
		"subagent_runtime": map[string]any{"enabled": true},
	}}
	d.setConfigSnapshots(map[string]any{}, configBase)

	cfg := d.makeDeepAgentConfig(nil, map[string]any{}, nil, nil, nil)
	if cfg == nil {
		t.Fatal("makeDeepAgentConfig 不应返回 nil")
	}
	if !cfg.EnableSubagentRuntime {
		t.Fatal("EnableSubagentRuntime 应透传为 true")
	}
}
