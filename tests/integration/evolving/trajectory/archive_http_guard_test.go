//go:build integration

// 22.11 归档 export-only 守卫：POST archive 拒写 405 + SQLite 零变更；
// 查询参数校验 400 矩阵。Python 对照：
//   - test_trajectory_http.py:1315 test_archive_route_is_export_only_
//     and_cannot_import_into_sqlite（405 + 两表 COUNT 零变更）
//   - test_trajectory_http.py test_route_query_validation_keeps_no_store_
//     header（非法 revision / 巨串 → 400 + no-store）
//
// 运行方式: go test -tags "sqlite_fts5 test integration" ./tests/integration/evolving/trajectory/ -run TestArchiveHTTPGuardSuite
package trajectory

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/web"
	obsstore "github.com/uapclaw/uapclaw-go/internal/swarm/observability/store"
)

// ArchiveHTTPGuardSuite 归档守卫套件。
type ArchiveHTTPGuardSuite struct {
	suite.Suite
	dbPath string
}

// TestArchiveHTTPGuardSuite 入口。
func TestArchiveHTTPGuardSuite(t *testing.T) {
	suite.Run(t, new(ArchiveHTTPGuardSuite))
}

// guardHandler 装配真实路由（种子 1 条记录的 store 只做零变更对照物；
// gateway 不持有 store——POST 若误达派发面也无法写库，断言其 405 且库零变更）。
func (s *ArchiveHTTPGuardSuite) guardHandler() http.Handler {
	wc := web.NewWebChannel(web.WebChannelConfig{}, nil, nil)
	router := chi.NewRouter()
	web.RegisterTrajectoryHTTPRoutes(router, wc)
	return router
}

// seedGuardStore 建库并写 1 条记录，返回库路径。
func (s *ArchiveHTTPGuardSuite) seedGuardStore() {
	s.dbPath = s.T().TempDir() + "/trajectory-guard.db"
	store := obsstore.NewTrajectoryStore(s.dbPath, 7, true)
	s.Require().NoError(store.Initialize())
	seed := newRoundTripRecord(
		"abcd"+replicate("0000", 7),
		"bbbb000000000001",
		[]byte(`{"resourceSpans":[{"resource":{"attributes":[]},"scopeSpans":[{"spans":[{"traceId":"abcd","spanId":"01"}]}]}]}`),
	)
	result, err := store.WriteRecords([]obsstore.TraceRecordData{seed}, nil)
	s.Require().NoError(err)
	s.Require().Equal(1, result.Inserted)
	s.Require().NoError(store.Close())
}

// guardTableCount 直查两表行数（Python 对照物逐表 COUNT）。
func (s *ArchiveHTTPGuardSuite) guardTableCount(table string) int {
	s.T().Helper()
	connection, err := sql.Open("sqlite3", s.dbPath+"?mode=ro")
	s.Require().NoError(err)
	defer func() { _ = connection.Close() }()
	var count int
	s.Require().NoError(connection.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count))
	return count
}

// TestArchive_Post405零变更 POST archive 必 405 METHOD_NOT_ALLOWED + no-store
// + 两表 COUNT 与基线一致（无导入突变路径）。
func (s *ArchiveHTTPGuardSuite) TestArchive_Post405零变更() {
	s.seedGuardStore()
	handler := s.guardHandler()

	body, err := json.Marshal(map[string]any{
		"format":          "openjiuwen.trajectory.archive",
		"archive_version": 2,
		"records":         []any{map[string]any{"record_id": "attacker:record"}},
	})
	s.Require().NoError(err)
	req := httptest.NewRequest(http.MethodPost, "/api/trajectory/sessions/session-1/archive", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	s.Require().Equal(http.StatusMethodNotAllowed, rec.Code, "归档路由必须 export-only")
	s.Require().Equal("no-store", rec.Header().Get("Cache-Control"))
	var resp map[string]any
	s.Require().NoError(json.Unmarshal(rec.Body.Bytes(), &resp))
	s.Require().Equal("METHOD_NOT_ALLOWED", resp["code"])

	// 零变更：两表 COUNT 与基线一致
	s.Require().Equal(1, s.guardTableCount("trajectory_current_records"),
		"POST archive 不得改动 trajectory_current_records")
	s.Require().Equal(1, s.guardTableCount("otlp_span_records"),
		"POST archive 不得改动 otlp_span_records")
}

// TestArchive_QueryParam400矩阵 查询参数校验逐例 400 + no-store。
func (s *ArchiveHTTPGuardSuite) TestArchive_QueryParam400矩阵() {
	handler := s.guardHandler()
	cases := []struct {
		path string
		note string
	}{
		{"/api/trajectory/sessions/session-1/subjects?after_revision=invalid", "after_revision 非法"},
		{"/api/trajectory/sessions/session-1/subjects/main/records?since_revision=invalid", "since_revision 非法"},
		{"/api/trajectory/sessions/session-1/stream-frames?since_frame_seq=invalid", "since_frame_seq 非法"},
		{"/api/trajectory/sessions/session-1/stream-frames?limit=invalid", "limit 非法"},
		{"/api/trajectory/sessions/session-1/subjects?after_revision=" + strings.Repeat("9", 5000), "after_revision 巨串"},
		{"/api/trajectory/sessions/session-1/subjects/main/records?since_revision=" + strings.Repeat("9", 5000), "since_revision 巨串"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		s.Require().Equal(http.StatusBadRequest, rec.Code, "%s: %s", c.note, c.path)
		s.Require().Equal("no-store", rec.Header().Get("Cache-Control"), "%s 应带 no-store", c.note)
	}
}
