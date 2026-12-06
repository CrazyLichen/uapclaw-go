package kbadmin

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// mustParams map → json.RawMessage（AgentRequest.Params 形态）
func mustParams(t *testing.T, m map[string]any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(m)
	require.NoError(t, err)
	return data
}

// seedLockedKB 建一个库级锁库（Readonly）与一个全锁库（Sealed），返回其 ID
func seedLockedKB(t *testing.T, d *Domain, name string, readonly, sealed bool) string {
	t.Helper()
	kb, err := d.KB.Create(t.Context(), "kb-"+name, name, "document", "{}", "")
	require.NoError(t, err)
	kb.Readonly = readonly
	kb.Sealed = sealed
	_, err = d.KB.Update(kb)
	require.NoError(t, err)
	return kb.ID
}

// kbRespErrCode 从错误响应取 error_code
func kbRespErrCode(t *testing.T, resp *schema.AgentResponse) string {
	t.Helper()
	require.False(t, resp.OK)
	code, _ := resp.Payload["error_code"].(string)
	return code
}

// TestHandleKBRequest_Readonly库级护栏 readonly 库拒 KB 级写操作（31.5 拍板 4/5）
func TestHandleKBRequest_Readonly库级护栏(t *testing.T) {
	d := newTestDomain(t)
	id := seedLockedKB(t, d, "locked", true, false)

	denyCases := []struct {
		method schema.ReqMethod
		params map[string]any
	}{
		{schema.ReqMethodKBKBUpdate, map[string]any{"id": id, "name": "改名"}},
		{schema.ReqMethodKBKBDelete, map[string]any{"id": id}},
		{schema.ReqMethodKBKBPin, map[string]any{"id": id, "pinned": false}},
		{schema.ReqMethodKBKBMove, map[string]any{"id": id, "folder_path": "/x"}},
		{schema.ReqMethodKBKBSetConfig, map[string]any{"id": id, "config_json": "{}"}},
		{schema.ReqMethodKBKBGenerateProfile, map[string]any{"id": id}},
	}
	for _, c := range denyCases {
		req := &schema.AgentRequest{ReqMethod: c.method, Params: mustParams(t, c.params)}
		resp := HandleKBRequest(d, req)
		require.Equal(t, ErrCodeKBReadonly, kbRespErrCode(t, resp), string(c.method))
	}

	// 放行清单：get/list/statistics/document 查看类 + 库内文档操作（31.5b 反馈：
	// 业务库 readonly 只锁库级写，上传/导入/重解析等文档操作放行）
	allowCases := []struct {
		method schema.ReqMethod
		params map[string]any
	}{
		{schema.ReqMethodKBKBGet, map[string]any{"id": id}},
		{schema.ReqMethodKBKBList, nil},
		{schema.ReqMethodKBDocList, map[string]any{"kb_id": id}},
		{schema.ReqMethodKBDocUpload, map[string]any{"kb_id": id, "file_name": "a.txt", "size": 1, "file_hash": "h"}},
		{schema.ReqMethodKBDocImportManual, map[string]any{"kb_id": id, "text": "x"}},
		{schema.ReqMethodKBDocReparse, map[string]any{"kb_id": id, "doc_id": "d1"}},
	}
	for _, c := range allowCases {
		req := &schema.AgentRequest{ReqMethod: c.method, Params: mustParams(t, c.params)}
		resp := HandleKBRequest(d, req)
		if !resp.OK {
			code := kbRespErrCode(t, resp)
			require.NotEqual(t, ErrCodeKBReadonly, code, string(c.method))
			require.NotEqual(t, ErrCodeKBSealed, code, string(c.method))
		}
	}
}

// TestHandleKBRequest_Sealed全锁护栏 sealed（历史库形态）额外拒文档/分块写（拍板 4）
func TestHandleKBRequest_Sealed全锁护栏(t *testing.T) {
	d := newTestDomain(t)
	id := seedLockedKB(t, d, "sealed", true, true)

	denyCases := []struct {
		method schema.ReqMethod
		params map[string]any
	}{
		{schema.ReqMethodKBDocUpload, map[string]any{"kb_id": id, "file_name": "a.txt", "size": 1, "file_hash": "h"}},
		{schema.ReqMethodKBDocImportManual, map[string]any{"kb_id": id, "text": "x"}},
		{schema.ReqMethodKBDocDelete, map[string]any{"kb_id": id, "doc_id": "d1"}},
		{schema.ReqMethodKBDocReparse, map[string]any{"kb_id": id, "doc_id": "d1"}},
		{schema.ReqMethodKBChunkUpdate, map[string]any{"kb_id": id}},
		{schema.ReqMethodKBChunkDelete, map[string]any{"kb_id": id, "chunk_id": "c1"}},
	}
	for _, c := range denyCases {
		req := &schema.AgentRequest{ReqMethod: c.method, Params: mustParams(t, c.params)}
		resp := HandleKBRequest(d, req)
		require.Equal(t, ErrCodeKBSealed, kbRespErrCode(t, resp), string(c.method))
	}

	// 放行：分块查看/检索测试（只要不因护栏拒绝即可）
	allowCases := []struct {
		method schema.ReqMethod
		params map[string]any
	}{
		{schema.ReqMethodKBChunkList, map[string]any{"kb_id": id}},
		{schema.ReqMethodKBSearchStream, map[string]any{"kb_id": id, "query": "q"}},
	}
	for _, c := range allowCases {
		req := &schema.AgentRequest{ReqMethod: c.method, Params: mustParams(t, c.params)}
		resp := HandleKBRequest(d, req)
		if !resp.OK {
			code := kbRespErrCode(t, resp)
			require.NotEqual(t, ErrCodeKBReadonly, code, string(c.method))
			require.NotEqual(t, ErrCodeKBSealed, code, string(c.method))
		}
	}
}

// TestHandleKBRequest_普通库不受护栏 未锁库写操作不误伤
func TestHandleKBRequest_普通库不受护栏(t *testing.T) {
	d := newTestDomain(t)
	id := seedLockedKB(t, d, "normal", false, false)
	req := &schema.AgentRequest{ReqMethod: schema.ReqMethodKBKBPin, Params: mustParams(t, map[string]any{"id": id, "pinned": true})}
	resp := HandleKBRequest(d, req)
	require.True(t, resp.OK)
}
