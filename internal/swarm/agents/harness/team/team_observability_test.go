package team

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	extdemand "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/observability/demand"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
)

// TeamObservabilitySuite 团队观测 lifecycle（对齐 Python team_manager.py:137-245）。
type TeamObservabilitySuite struct {
	suite.Suite
	dir     string
	cfgPath string
}

// TestTeamObservabilitySuite 套件入口。
func TestTeamObservabilitySuite(t *testing.T) {
	suite.Run(t, new(TeamObservabilitySuite))
}

// SetupSuite 注册临时 config.yaml 全局配置读取缝。
func (s *TeamObservabilitySuite) SetupSuite() {
	s.dir = s.T().TempDir()
	s.cfgPath = filepath.Join(s.dir, "config.yaml")
	s.write("team_observability:\n  enabled: false\n")
	cfgSvc, err := config.New(s.cfgPath)
	s.Require().NoError(err)
	hookscfg.RegisterConfig(cfgSvc)
}

// TearDownSuite 释放全局状态（provider/trajectory/global config）。
func (s *TeamObservabilitySuite) TearDownSuite() {
	ShutdownTeamObservability()
	ShutdownTrajectoryRuntimeForTest()
	obs.ShutdownObservability()
	hookscfg.ResetGlobalConfigForTest()
}

// SetupTest 每个用例前确保关闭态。
func (s *TeamObservabilitySuite) SetupTest() {
	s.write("team_observability:\n  enabled: false\n")
	s.Require().NoError(SyncTeamObservability())
}

// write 覆写 config.yaml。
func (s *TeamObservabilitySuite) write(content string) {
	s.Require().NoError(os.WriteFile(s.cfgPath, []byte(content), 0o644))
}

// ShutdownTrajectoryRuntimeForTest 清掉可能的 trajectory sink 状态。
func ShutdownTrajectoryRuntimeForTest() {
	_ = harnessobs.ShutdownTrajectoryRuntime(15*time.Second, "team")
}

// Test关闭态不拉起 默认 disabled：sync 后不持有 demand/provider。
func (s *TeamObservabilitySuite) Test关闭态不拉起() {
	s.write("team_observability:\n  enabled: false\n")
	s.Require().NoError(SyncTeamObservability())
	s.False(teamObservabilityActive)
	s.False(extdemand.IsInitialized())
	s.False(obs.IsInitialized())
}

// Test开启态拉起与热加载关闭 enabled 热改写：sync 拉起 -> 改 false -> sync 释放。
func (s *TeamObservabilitySuite) Test开启态拉起与热加载关闭() {
	s.write("team_observability:\n  enabled: true\n  exporter: file\n  traces_dir: " + s.dir + "\n")
	s.Require().NoError(SyncTeamObservability())
	s.True(teamObservabilityActive)
	s.True(extdemand.IsInitialized())
	s.True(obs.IsInitialized())
	s.Equal("jiuwenswarm", obs.ActiveConfig().ServiceName)

	s.write("team_observability:\n  enabled: false\n")
	s.Require().NoError(SyncTeamObservability())
	s.False(teamObservabilityActive)
	s.False(extdemand.IsInitialized())
	s.False(obs.IsInitialized())
}

// TestSymphony演进开关兜底拉起 symphony.evolution.flow.enabled=true 单独拉起。
func (s *TeamObservabilitySuite) TestSymphony演进开关兜底拉起() {
	s.write("team_observability:\n  enabled: false\nsymphony:\n  enabled: true\n  evolution:\n    flow:\n      enabled: true\n")
	s.Require().NoError(SyncTeamObservability())
	s.True(teamObservabilityActive, "symphony evolution 开应兜底拉起")
	s.True(extdemand.IsInitialized())

	s.write("team_observability:\n  enabled: false\n")
	s.Require().NoError(SyncTeamObservability())
	s.False(teamObservabilityActive)
}

// TestTrajectoryUI拉起 trajectory_ui.enabled=true 拉起 provider 与 sink。
func (s *TeamObservabilitySuite) TestTrajectoryUI拉起() {
	s.write("team_observability:\n  enabled: false\ntrajectory_ui:\n  enabled: true\n  db_path: " + filepath.Join(s.dir, "sessions") + "\n")
	s.Require().NoError(SyncTeamObservability())
	s.True(teamObservabilityActive)
	s.NotNil(harnessobs.GetTrajectoryRuntimeSink(), "trajectory_ui 开应建 sink")

	s.write("team_observability:\n  enabled: false\n")
	s.Require().NoError(SyncTeamObservability())
	s.False(teamObservabilityActive)
}

// Test演化初始化失败返回错误 evolutionRequested 时 init 失败向上返回 error。
func (s *TeamObservabilitySuite) Test演化初始化失败返回错误() {
	s.write("team_observability:\n  enabled: true\n  exporter: invalid-exporter\nsymphony:\n  enabled: true\n  evolution:\n    flow:\n      enabled: true\n")
	err := SyncTeamObservability()
	s.Require().Error(err)
	s.Contains(err.Error(), "Team evolution observability initialization failed")
	s.False(teamObservabilityActive)
	obs.ShutdownObservability()
}
