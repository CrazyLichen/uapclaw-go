package server

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// TestGetKBDomain_不再隐式建库 迁移锚点（31.10 拍板 6 勘误版）：kbadmin 懒装配
// 不再内嵌系统库 upsert，触发权已迁诊断域装配（runtime.AssembleDiagnosisWorkflow）。
// 规则 8：旧触发点同改动删除；系统库就绪改由诊断装配入口保证。
func TestGetKBDomain_不再隐式建库(t *testing.T) {
	// 隔离数据目录：同进程内其它用例的 AgentServer.Start 会启动期预建系统库
	// （30.10 修复，31.5 拍板 3/12 语义），锚点须在干净域上验证「getKBDomain
	// 本身不隐式建库」这一契约，而非全局共享域的残留状态
	t.Setenv(pathutil.EnvDataDir, t.TempDir())
	pathutil.ResetCache()
	ResetKBDomainForTest()
	t.Cleanup(func() {
		pathutil.ResetCache()
		ResetKBDomainForTest()
	})
	d := getKBDomain()
	require.NotNil(t, d)
	_, err := d.KB.Get("sys-diagnosis-history")
	assert.Error(t, err, "懒装配不应再隐式创建系统库")
}
