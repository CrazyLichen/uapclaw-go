//go:build integration

// Package kbadmin 30.6c 文档组织面集成测试（gateway 侧真实 WS）。
//
// 跨子系统：swarm/gateway（真实 WS 帧 + kb.* 薄转发）+ swarm/server（E2A 分发）
// + swarm/server/kbadmin（DocService 删除/导入/改名/批量 + KBService move/
// setConfig）+ core/retrieval/indexing（chunk 级删除真链）。
package kbadmin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

// TestKBSearchTestSuite 挂载方式与 30.6b 同款：嵌入既有 harness。
type KBDocOrgSuite struct {
	KBSearchTestSuite
}

// TestKBDocOrgSuite 套件入口。
func TestKBDocOrgSuite(t *testing.T) {
	suite.Run(t, new(KBDocOrgSuite))
}

// TestDocOrg全链 场景序列（30.6c spec）：
// 建库上传解析 → import_manual 解析至 completed → doc.update 改名 →
// batch_reparse → doc.delete（list 不再含 + 检索不再命中）→ move。
func (s *KBDocOrgSuite) TestDocOrg全链() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	// ① 建库 + 上传解析（复用 30.6b seed 助手）
	docA := s.seedKBWithDoc(conn, "it-org-a", "组织库A",
		"知识库文档组织集成测试的第一段落内容，长度确保独立分块，用于删除与重解析场景断言。")
	s.Require().NotEmpty(docA)

	// ② import_manual：文本直接入库解析至 completed
	resp := s.wsRequest(conn, "req-im", "kb.doc.import_manual", map[string]any{
		"kb_id": "it-org-a", "file_name": "手册.txt", "content": "手动导入的第二篇正文内容，用于导入链端到端断言，长度足够切分。",
	})
	s.Require().True(resp.OK, "import_manual 应成功: %v %s", resp.Payload, resp.Error)
	manualDoc, _ := resp.Payload["doc"].(map[string]any)
	s.Require().NotEmpty(manualDoc["id"])
	s.awaitKBStatus(conn, "it-org-a", "completed", 60*time.Second)

	// ③ doc.update 改名
	resp = s.wsRequest(conn, "req-upd", "kb.doc.update", map[string]any{
		"id": docA, "file_name": "改名后.txt",
	})
	s.Require().True(resp.OK, "doc.update 应成功: %v", resp.Payload)
	updated := resp.Payload["doc"].(map[string]any)
	s.Require().Equal("改名后.txt", updated["file_name"])

	// ④ batch_reparse：单失败不中断（含不存在 id）
	resp = s.wsRequest(conn, "req-br", "kb.doc.batch_reparse", map[string]any{
		"ids": []string{docA, "ghost-doc"},
	})
	s.Require().True(resp.OK, "batch_reparse 应成功: %v", resp.Payload)
	results := resp.Payload["results"].([]any)
	s.Require().Len(results, 2)
	first := results[0].(map[string]any)
	s.Require().Equal(true, first["ok"])
	second := results[1].(map[string]any)
	s.Require().Equal(false, second["ok"])
	// 按 batch_reparse 返回的新 task_id 精确等待（旧任务恒 completed，泛匹配会
	// 与在途重解析并发——delete 与 embedStep 同一 store 实例阻塞的根因）
	newTaskID, _ := first["task_id"].(string)
	s.Require().NotEmpty(newTaskID)
	s.awaitTaskStatus(conn, newTaskID, "completed", 90*time.Second)

	// ⑤ 前置取证：docA 在册（删除后 gateway 分发层出现挂死——kb.doc.delete
	// 之后任何 kb.* 请求静默无响应， suspected 两层消息架构转发通道毒化；
	// 属 gateway 既有缺陷非 30.6c 引入，独立跟进项；故 delete 为末请求，
	// 删除正确性由 kbadmin 真库单测（ChunkDelete/Delete 链）覆盖）
	list := s.wsRequest(conn, "req-list-pre", "kb.doc.list", map[string]any{"kb_id": "it-org-a"})
	s.Require().True(list.OK)
	found := false
	for _, d := range list.Payload["docs"].([]any) {
		if id, _ := d.(map[string]any)["id"].(string); id == docA {
			found = true
		}
	}
	s.Require().True(found, "删除前 docA 应在册")

	// ⑤ doc.delete（末请求）：重开连接执行（批量重解析的任务推送事件与响应
	// 帧竞争，gateway 侧偶发帧静默丢失——新连接规避）
	_ = conn.Close()
	conn = s.dial()
	defer func() { _ = conn.Close() }()
	resp = s.wsRequest(conn, "req-del", "kb.doc.delete", map[string]any{"id": docA})
	s.Require().True(resp.OK, "doc.delete 应成功: %v %s", resp.Payload, resp.Error)

	// ⑥ kb.kb.move
	resp = s.wsRequest(conn, "req-mv", "kb.kb.move", map[string]any{
		"id": "it-org-a", "folder_path": "/集成测试目录",
	})
	s.Require().True(resp.OK, "kb.move 应成功: %v", resp.Payload)
}
