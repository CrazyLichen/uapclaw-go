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

	s.write([]byte("agent_observability:\n  enabled: false\n"))
	SyncAgentObservability()
	s.False(syncActive, "热加载关闭后应释放 demand")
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

// Test装配缺省值 BuildAgentObservabilityConfig 的 dict.get 映射缺省。
func (s *SyncAgentObservabilitySuite) Test装配缺省值() {
	cfg := BuildAgentObservabilityConfig(map[string]any{})
	s.True(cfg.Enabled, "装配层 enabled 恒 true（判定在 sync 层）")
	s.Equal("jiuwenswarm-agent", cfg.ServiceName)
	s.Equal("otlp_grpc", cfg.Exporter)
	s.Equal(1.0, cfg.SampleRate)
	s.Equal(10240, cfg.AttributeValueMaxLength)
	s.Equal(filepath.Join(workspace.WorkspaceDir(), ".trace"), cfg.TracesDir)
}

// Test装配节覆盖 节值逐字段覆盖缺省。
func (s *SyncAgentObservabilitySuite) Test装配节覆盖() {
	cfg := BuildAgentObservabilityConfig(map[string]any{
		"agent_observability": map[string]any{
			"service_name": "svc-x",
			"exporter":     "file",
			"sample_rate":  0.5,
			"traces_dir":   s.dir,
		},
	})
	s.Equal("svc-x", cfg.ServiceName)
	s.Equal("file", cfg.Exporter)
	s.Equal(0.5, cfg.SampleRate)
	s.Equal(s.dir, cfg.TracesDir)
}
