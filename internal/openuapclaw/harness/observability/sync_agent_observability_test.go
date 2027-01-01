package harnessobservability

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	extdemand "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/observability/demand"
)

// SyncAgentObservabilitySuite 热加载转移测试：config.yaml 现读驱动的
// enabled→disabled→enabled 生命周期（spec D-5）。
type SyncAgentObservabilitySuite struct {
	suite.Suite
	dir      string
	cfgPath  string
	original []byte
}

func TestSyncAgentObservabilitySuite(t *testing.T) {
	suite.Run(t, new(SyncAgentObservabilitySuite))
}

func (s *SyncAgentObservabilitySuite) SetupSuite() {
	s.dir = s.T().TempDir()
	s.cfgPath = filepath.Join(s.dir, "config.yaml")
	s.original = []byte("agent_observability:\n  enabled: false\n")
	s.write(s.original)

	cfgSvc, err := config.New(s.cfgPath)
	s.Require().NoError(err, "config.New 不应失败")
	hookscfg.RegisterConfig(cfgSvc)
}

func (s *SyncAgentObservabilitySuite) TearDownSuite() {
	hookscfg.ResetGlobalConfigForTest()
	// 释放测试期间 sync 持有的 demand，恢复进程初始态。
	lifecycleLock.Lock()
	if syncActive {
		extdemand.ReleaseObservabilityDemand(runtimeKey)
		syncActive = false
	}
	lifecycleLock.Unlock()
}

// write 覆写 config.yaml（热加载语义依赖现读）。
func (s *SyncAgentObservabilitySuite) write(content []byte) {
	s.Require().NoError(os.WriteFile(s.cfgPath, content, 0o644))
}

// Test关闭态不拉起 出厂 disabled：sync 后进程观测仍未初始化。
func (s *SyncAgentObservabilitySuite) Test关闭态不拉起() {
	s.write([]byte("agent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.False(syncActive, "disabled 不应持有 demand")
}

// Test开启态拉起与热加载关闭 enabled 热改写：sync 拉起 → 改 false → sync 释放。
func (s *SyncAgentObservabilitySuite) Test开启态拉起与热加载关闭() {
	s.write([]byte("agent_observability:\n  enabled: true\n  exporter: file\n  traces_dir: " + s.dir + "\n"))
	SyncAgentObservability()
	s.True(syncActive, "enabled 应持有 demand")
	s.True(extdemand.IsInitialized(), "provider 应已初始化")
	s.True(IsTracingEnabled(), "enabled 同步必须开启 run root span（Python acquire_observability 语义）")

	s.write([]byte("agent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.False(syncActive, "热加载关闭后应释放 demand")
	s.False(IsTracingEnabled(), "热加载关闭后必须关闭 run root span")
}

// Test演进开关兜底拉起 主开关关但演进开：want_enabled 仍真（agent_observability.py:163-172）。
func (s *SyncAgentObservabilitySuite) Test演进开关兜底拉起() {
	s.write([]byte("react:\n  evolution:\n    skill_evolution: true\nagent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.True(syncActive, "演进开应兜底拉起")

	// 收尾复原 disabled。
	s.write([]byte("agent_observability:\n  enabled: false\nreact:\n  evolution:\n    skill_evolution: false\n"))
	SyncAgentObservability()
	s.False(syncActive)
}

// TestMetisEvolution兜底拉起 react.evolution.metis.enabled 单独拉起 OTel 采集
// （Metis 演进轨迹依赖 LLM span 采集，主开关/其他演进关时仍须拉起）。
func (s *SyncAgentObservabilitySuite) TestMetisEvolution兜底拉起() {
	s.write([]byte("react:\n  evolution:\n    metis:\n      enabled: true\nagent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.True(syncActive, "metis.enabled 开应兜底拉起")

	// 收尾复原 disabled。
	s.write([]byte("react:\n  evolution:\n    metis:\n      enabled: false\nagent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.False(syncActive)
}

// Test装配缺省值 BuildAgentObservabilityConfig 的 dict.get 映射缺省。
func (s *SyncAgentObservabilitySuite) Test装配缺省值() {
	cfg := BuildAgentObservabilityConfig(map[string]any{})
	s.True(cfg.Enabled, "装配层 enabled 恒 true（判定在 sync 层）")
	s.Equal("jiuwenswarm-agent", cfg.ServiceName)
	s.Equal("otlp_grpc", cfg.Exporter)
	s.Equal(1.0, cfg.SampleRate)
	s.Equal(10240, cfg.AttributeValueMaxLength)
	s.Equal(200, cfg.MaxAttributes, "max_attributes 缺省 200（Python observability_runtime.py:48）")
	s.Equal(filepath.Join(workspace.WorkspaceDir(), ".trace"), cfg.TracesDir)
}

// Test装配节覆盖 节值逐字段覆盖缺省。
func (s *SyncAgentObservabilitySuite) Test装配节覆盖() {
	cfg := BuildAgentObservabilityConfig(map[string]any{
		"agent_observability": map[string]any{
			"service_name":   "svc-x",
			"exporter":       "file",
			"sample_rate":    0.5,
			"traces_dir":     s.dir,
			"max_attributes": float64(500),
		},
	})
	s.Equal("svc-x", cfg.ServiceName)
	s.Equal("file", cfg.Exporter)
	s.Equal(0.5, cfg.SampleRate)
	s.Equal(s.dir, cfg.TracesDir)
	s.Equal(500, cfg.MaxAttributes, "max_attributes 节值覆盖缺省")
}

// TestTrajectoryUIEnabled兜底拉起 trajectory_ui.enabled=true 单独拉起数据面
// （22.3 挂账①接线；agent_observability.py:163-172 OR 门）。
func (s *SyncAgentObservabilitySuite) TestTrajectoryUIEnabled兜底拉起() {
	s.write([]byte("trajectory_ui:\n  enabled: true\nagent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.True(syncActive, "trajectory_ui.enabled 开应兜底拉起")

	// 收尾复原 disabled。
	s.write([]byte("trajectory_ui:\n  enabled: false\n"))
	SyncAgentObservability()
	s.False(syncActive)
}

// TestDiagnosisEnabled兜底拉起 diagnosis_enabled=true 单独拉起（诊断读轨迹，
// 开诊断即开数据面；config.py:140 OR 语义）。
func (s *SyncAgentObservabilitySuite) TestDiagnosisEnabled兜底拉起() {
	s.write([]byte("trajectory_ui:\n  enabled: false\n  diagnosis_enabled: true\nagent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.True(syncActive, "diagnosis 开应兜底拉起")

	// 收尾复原 disabled。
	s.write([]byte("trajectory_ui:\n  enabled: false\n  diagnosis_enabled: false\n"))
	SyncAgentObservability()
	s.False(syncActive)
}

// TestSyncTrajectoryRuntime关停链 runtime 同步调用链全通：enabled=true 时真实
// 拉起 sink（22.7 归档 v2 已接通），disabled 时 demand 注销 + 关停。
func (s *SyncAgentObservabilitySuite) TestSyncTrajectoryRuntime关停链() {
	settings := config.LoadTrajectoryStoreSettings(map[string]any{
		"trajectory_ui": map[string]any{"enabled": true},
	})
	sink := SyncTrajectoryRuntime(&settings, nil, "agent")
	s.NotNil(sink, "enabled 应拉起路由 sink")
	enabledSink := GetTrajectoryRuntimeSink()
	s.NotNil(enabledSink, "运行时单例应持有 sink")

	// 关闭分支：demand 注销 + 关停。
	off := config.LoadTrajectoryStoreSettings(nil)
	stopped := SyncTrajectoryRuntime(&off, nil, "agent")
	s.Nil(stopped, "disabled 应关闭 sink")
	s.Nil(GetTrajectoryRuntimeSink(), "关停后单例应清空")
}

// Test出厂默认不采集 开关全关：sync 后零采集态（e2e 关态断言的单元版）。
func (s *SyncAgentObservabilitySuite) Test出厂默认不采集() {
	s.write([]byte("agent_observability:\n  enabled: false\ntrajectory_ui:\n  enabled: false\n  diagnosis_enabled: false\nreact:\n  evolution:\n    skill_evolution: false\n    symphony_evolution: false\n    ttse: false\n"))
	SyncAgentObservability()
	s.False(syncActive)
}

// TestSymphony演进开关兜底拉起 symphony.evolution.flow.enabled=true 单独拉起
// （对齐 team_manager.py:164-166 / agent_observability.py:159-168 的 OR 门）。
func (s *SyncAgentObservabilitySuite) TestSymphony演进开关兜底拉起() {
	s.write([]byte("symphony:\n  enabled: true\n  evolution:\n    flow:\n      enabled: true\nagent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.True(syncActive, "symphony evolution 开应兜底拉起")

	s.write([]byte("agent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.False(syncActive)
}
