package kbadmin

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestKBModelTableName 测试五张表表名注册正确
func TestKBModelTableName(t *testing.T) {
	require.Equal(t, "kb_info", (&KBInfo{}).TableName())
	require.Equal(t, "kb_doc", (&KBDoc{}).TableName())
	require.Equal(t, "kb_chunk_meta", (&KBChunkMeta{}).TableName())
	require.Equal(t, "kb_chunk_revision", (&KBChunkRevision{}).TableName())
	require.Equal(t, "kb_task", (&KBTask{}).TableName())
}

// TestKBDoc_EnhanceStateFields_默认值 30.4：三状态字段经真实 Store 落库读回默认 none
// （GORM default:none 为 DB 层默认；真实链路测试纪律——不走结构体字面量断言）
func TestKBDoc_EnhanceStateFields_默认值(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "kb.db"))
	require.NoError(t, err)
	defer st.Close()
	doc := &KBDoc{ID: "d1", KBID: "k1", FileName: "f.txt",
		ParseStatus: "pending", CreatedAt: 1, UpdatedAt: 1}
	require.NoError(t, st.Doc().Create(doc))
	got, err := st.Doc().Get("d1")
	require.NoError(t, err)
	require.Equal(t, "none", got.SummaryState)
	require.Equal(t, "none", got.TagsState)
	require.Equal(t, "none", got.QuestionsState)
}
