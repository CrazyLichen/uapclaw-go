package kbadmin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestStubServices_未实现 测试骨架方法返回 ErrNotImplemented
// （30.6a 已摘 ChunkService 桩；SearchService ⤵️30.6b 回填）
func TestStubServices_未实现(t *testing.T) {
	st := newTestStore(t)
	require.ErrorIs(t, NewSearchService(st).Test(), ErrNotImplemented)
}
