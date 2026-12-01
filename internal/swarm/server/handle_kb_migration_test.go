package server

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGetKBDomain_不再隐式建库 迁移锚点（31.10 拍板 6 勘误版）：kbadmin 懒装配
// 不再内嵌系统库 upsert，触发权已迁诊断域装配（runtime.AssembleDiagnosisWorkflow）。
// 规则 8：旧触发点同改动删除；系统库就绪改由诊断装配入口保证。
func TestGetKBDomain_不再隐式建库(t *testing.T) {
	d := getKBDomain()
	require.NotNil(t, d)
	_, err := d.KB.Get("sys-diagnosis-history")
	assert.Error(t, err, "懒装配不应再隐式创建系统库")
}
