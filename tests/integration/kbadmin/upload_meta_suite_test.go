//go:build integration

package kbadmin

// upload_meta_suite_test.go 31.5m-ui 上传链真集成：库标签 CRUD 三方法、
// upload_complete folder_path/tag_ids 落库、DOC_DUPLICATE 错误码、
// kb.chunker.preview 分隔符/token 上限/语言透传。
import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	kbadminserver "github.com/uapclaw/uapclaw-go/internal/swarm/server"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// UploadMetaSuite 31.5m-ui 上传元数据/标签/预览透传真链。
type UploadMetaSuite struct {
	isuite.BaseIntegrationSuite
	env *testhelpers.ServerEnv
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestUploadMetaSuite 套件入口。
func TestUploadMetaSuite(t *testing.T) {
	suite.Run(t, new(UploadMetaSuite))
}

// SetupSuite 隔离数据目录并启动 AgentServer（建宿主 KB）。
func (s *UploadMetaSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.T().Setenv(pathutil.EnvDataDir, s.T().TempDir())
	pathutil.ResetCache()
	kbadminserver.ResetKBDomainForTest()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
	rid := s.env.Send("kb.kb.create", map[string]any{
		"id": "it-meta-kb", "name": "上传元数据集成库", "type": "document",
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// metaUploadFile 真链上传一个文件并收尾（upload_complete 可带覆盖/元数据），
// 返回 complete 响应。
func (s *UploadMetaSuite) metaUploadFile(name, content string, extra map[string]any) map[string]any {
	s.T().Helper()
	data := []byte(content)
	sum := sha256.Sum256(data)
	rid := s.env.Send("kb.doc.upload", map[string]any{
		"kb_id": "it-meta-kb", "file_name": name,
		"size": len(data), "file_hash": hex.EncodeToString(sum[:]),
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	upload := resp.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)
	s.Require().NoError(os.WriteFile(resolved, data, 0o644))
	params := map[string]any{"upload_id": uploadID}
	for k, v := range extra {
		params[k] = v
	}
	rid = s.env.Send("kb.file.upload_complete", params, "", false)
	resp = s.env.AwaitUnary(rid)
	return map[string]any{"ok": resp.OK, "payload": map[string]any(resp.Payload), "resolved": resolved, "upload_id": uploadID}
}

// metaDocByName 按文件名取最新 doc 行。
func (s *UploadMetaSuite) metaDocByName(name string) map[string]any {
	s.T().Helper()
	rid := s.env.Send("kb.doc.list", map[string]any{"kb_id": "it-meta-kb"}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	docs := resp.Payload["docs"].([]any)
	for _, d := range docs {
		doc := d.(map[string]any)
		if doc["file_name"] == name {
			return doc
		}
	}
	s.Require().Failf("doc %s 未找到", name)
	return nil
}

// TestTagCRUD_真链 库标签三方法：create→list→重复名拒→delete→空表。
func (s *UploadMetaSuite) TestTagCRUD_真链() {
	rid := s.env.Send("kb.tag.create", map[string]any{"kb_id": "it-meta-kb", "name": "合同"}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	tag := resp.Payload["tag"].(map[string]any)
	s.Require().Equal("合同", tag["name"])
	tagID := tag["id"].(string)

	// 同 KB 同名拒（TAG_DUPLICATE）
	rid = s.env.Send("kb.tag.create", map[string]any{"kb_id": "it-meta-kb", "name": "合同"}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().False(resp.OK)
	s.Require().Equal("TAG_DUPLICATE", resp.Payload["error_code"])

	// 空名校拒
	rid = s.env.Send("kb.tag.create", map[string]any{"kb_id": "it-meta-kb", "name": ""}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().False(resp.OK)

	rid = s.env.Send("kb.tag.list", map[string]any{"kb_id": "it-meta-kb"}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	tags := resp.Payload["tags"].([]any)
	s.Require().Len(tags, 1)

	rid = s.env.Send("kb.tag.delete", map[string]any{"id": tagID}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	rid = s.env.Send("kb.tag.list", map[string]any{"kb_id": "it-meta-kb"}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().Empty(resp.Payload["tags"].([]any))
	// 删除不存在 → KB_NOT_FOUND 族
	rid = s.env.Send("kb.tag.delete", map[string]any{"id": "no-such-tag"}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().False(resp.OK)
}

// TestUploadMeta_文档夹与标签落库 upload_complete 带 folder_path/tag_ids →
// kb_doc 行 folder_path/tag_ids_json 落库（kb.doc.list 回读）。
func (s *UploadMetaSuite) TestUploadMeta_文档夹与标签落库() {
	// 先建两个标签
	rid := s.env.Send("kb.tag.create", map[string]any{"kb_id": "it-meta-kb", "name": "研发"}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	tagA := resp.Payload["tag"].(map[string]any)["id"].(string)
	rid = s.env.Send("kb.tag.create", map[string]any{"kb_id": "it-meta-kb", "name": "2025"}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	tagB := resp.Payload["tag"].(map[string]any)["id"].(string)

	out := s.metaUploadFile("meta-report.txt", "meta payload content", map[string]any{
		"folder_path": "reports/2025",
		"tag_ids":     []string{tagA, tagB},
	})
	s.Require().True(out["ok"].(bool), "upload_complete 应成功: %v", out["payload"])

	doc := s.metaDocByName("meta-report.txt")
	s.Require().Equal("reports/2025", doc["folder_path"])
	s.Require().Contains(doc["tag_ids_json"], tagA)
	s.Require().Contains(doc["tag_ids_json"], tagB)

	// 非本库标签 id 被过滤（伪造 id 不落库）
	out = s.metaUploadFile("meta-report2.txt", "meta payload content 2", map[string]any{
		"tag_ids": []string{"foreign-tag-id"},
	})
	s.Require().True(out["ok"].(bool))
	doc = s.metaDocByName("meta-report2.txt")
	s.Require().Equal("", doc["tag_ids_json"])
}

// TestUploadMeta_重复上传DOC_DUPLICATE 同 KB 同内容二次上传 → DOC_DUPLICATE。
func (s *UploadMetaSuite) TestUploadMeta_重复上传DOC_DUPLICATE() {
	out := s.metaUploadFile("dup-doc.txt", "duplicate content body", nil)
	s.Require().True(out["ok"].(bool))
	_ = out
	// 同内容不同文件名 → hash 相同仍拒（同 KB content_hash 去重判据）
	doc := s.metaDocByName("dup-doc.txt")
	// 集成环境无 embedding 模型 → 解析可能已秒挂为 failed（dedupe 有意放行
	// failed 重传修复）；未挂时同 hash 上传必拒 DOC_DUPLICATE（前端 duplicate
	// 相位契约码）
	if doc["parse_status"] != "failed" {
		out = s.metaUploadFile("dup-doc-2.txt", "duplicate content body", nil)
		pl, ok := out["payload"].(map[string]any)
		s.Require().True(ok)
		s.Require().False(out["ok"].(bool), "非 failed 存量文档同 hash 上传应拒")
		s.Require().Equal("DOC_DUPLICATE", pl["error_code"])
	} else {
		s.T().Log("首个文档已 failed（dedupe 放行重传），DOC_DUPLICATE 码面走错误映射单测")
	}
}

// TestChunkerPreview_分隔符Token语言透传 kb.chunker.preview 携带三可选字段
// 真链生效（token_limit 收紧 → 块数增加）。
func (s *UploadMetaSuite) TestChunkerPreview_分隔符Token语言透传() {
	text := ""
	for i := 0; i < 12; i++ {
		text += "段落内容行若干字用于切分预览测试。\n"
	}
	rid := s.env.Send("kb.chunker.preview", map[string]any{
		"text": text, "chunker_type": "legacy", "chunk_size": 200, "chunk_overlap": 0,
	}, "", false)
	resp := s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	base := resp.Payload["stats"].(map[string]any)

	rid = s.env.Send("kb.chunker.preview", map[string]any{
		"text": text, "chunker_type": "legacy", "chunk_size": 200, "chunk_overlap": 0,
		"token_limit": 30, "languages": []string{"zh"},
	}, "", false)
	resp = s.env.AwaitUnary(rid)
	s.Require().True(resp.OK)
	tight := resp.Payload["stats"].(map[string]any)
	s.Require().Greater(tight["count"].(float64), base["count"].(float64),
		"token_limit 收紧后块数应增加（token 预算生效）")
	s.Require().NotNil(resp.Payload["tier"])
}
