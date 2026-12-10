//go:build integration

// system_kb_startup_test.go 领域 31 系统库启动自动创建回归（2026-12 用户实测缺口）：
// AgentServer.Start 启动期幂等 upsert sys-diagnosis-business/history（31.5 拍板 3/12
// 启动接线语义；此前触发权迁诊断域后仅首个诊断请求才懒建，工单首问前库未就绪）。
// 直查台账断言（不经 kb.* 请求面），并验证第二次 Start 幂等跳过不重复建。
//
// 跨子系统：swarm/server（AgentServer.Start 启动装配）+ swarm/server/kbadmin
// （UpsertSystemKBs + KBService/DAO）+ core/retrieval（真实 collection 创建）。
// suite 形态（双层审计文件级门禁要求 suite.Run 入口；2026-12-02 补齐，原直测
// 函数语义一比一迁入，归属 883dc803a 引入）。
package kbadmin

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	kbadminserver "github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SystemKBStartupSuite 系统库启动自动创建套件。
type SystemKBStartupSuite struct {
	suite.Suite
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSystemKBStartupSuite suite.Run 入口。
func TestSystemKBStartupSuite(t *testing.T) {
	suite.Run(t, new(SystemKBStartupSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// TestStartAutoCreateAndIdempotent Start 即建两系统库 + 二次启动幂等跳过。
func (s *SystemKBStartupSuite) TestStartAutoCreateAndIdempotent() {
	t := s.T()
	t.Setenv(pathutil.EnvDataDir, t.TempDir())
	pathutil.ResetCache()
	server.ResetKBDomainForTest()
	t.Cleanup(func() {
		pathutil.ResetCache()
		server.ResetKBDomainForTest()
	})

	cfg, err := config.New("")
	require.NoError(t, err)
	// Start 同步路径即 upsert：不需要任何 kb.* 请求，台账直查即应命中
	_ = testhelpers.NewServerEnv(t, cfg, nil)

	store, err := kbadminserver.OpenStore(filepath.Join(pathutil.WorkspaceDir(), "kbadmin", "kbadmin.db"))
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	// 业务库：graph + pinned + readonly（非 sealed）
	biz, err := store.KB().Get(kbadminserver.SystemBusinessKBID)
	require.NoError(t, err, "启动后业务系统库应存在")
	require.Equal(t, "document", biz.Type)
	require.True(t, biz.Pinned)
	require.True(t, biz.Readonly)
	require.False(t, biz.Sealed)

	// 历史工单库：graph + pinned + readonly + sealed（SettleNode 唯一写方全锁）
	hist, err := store.KB().Get(kbadminserver.SystemHistoryKBID)
	require.NoError(t, err, "启动后历史工单系统库应存在")
	require.Equal(t, "document", hist.Type)
	require.True(t, hist.Pinned)
	require.True(t, hist.Readonly)
	require.True(t, hist.Sealed)

	// 二次 Start（同数据目录）：指纹一致幂等跳过，台账不重复
	cfg2, err := config.New("")
	require.NoError(t, err)
	_ = testhelpers.NewServerEnv(t, cfg2, nil)

	list, err := store.KB().List()
	require.NoError(t, err)
	ids := map[string]bool{}
	for _, kb := range list {
		ids[kb.ID] = true
	}
	require.Len(t, list, 2, "二次启动不应重复建库: %v", ids)
	require.True(t, ids[kbadminserver.SystemBusinessKBID] && ids[kbadminserver.SystemHistoryKBID])
}
