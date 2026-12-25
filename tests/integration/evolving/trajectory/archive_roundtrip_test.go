//go:build integration

// 22.11 归档 round-trip 集成：raw-first 混批写入→读回逐字节等价。
// Python 对照: test_trace_store.py:1640
// test_raw_first_mixed_batch_preserves_unprojectable_blobs——合法载荷、
// 超深嵌套、超长整数、非法 UTF-8 四种 blob 同批写入全部逐字节存活，
// 投影面 raw_valid 如实标注。
// 运行方式: go test -tags "sqlite_fts5 test integration" ./tests/integration/evolving/trajectory/ -run TestArchiveRoundTripSuite
package trajectory

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	obsstore "github.com/uapclaw/uapclaw-go/internal/swarm/observability/store"
)

// ArchiveRoundTripSuite 归档 round-trip 套件。
type ArchiveRoundTripSuite struct {
	suite.Suite
}

// TestArchiveRoundTripSuite 入口。
func TestArchiveRoundTripSuite(t *testing.T) {
	suite.Run(t, new(ArchiveRoundTripSuite))
}

// sha256Hex 摘要（对齐 store_write_test.go sha256Hex 助手）。
func sha256Hex(raw []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// newRoundTripRecord 构造最小合法记录（形态对齐 store 包 newTestRecord）。
func newRoundTripRecord(traceID, spanID string, raw []byte) obsstore.TraceRecordData {
	sessionID := "session-1"
	agentMode := "agent.work.normal" // canonical 模式（eligible 闭集不含 agent.fast 别名）
	return obsstore.TraceRecordData{
		SessionID:            &sessionID,
		AgentMode:            &agentMode,
		RawJSON:              raw,
		RawSha256:            sha256Hex(raw),
		TraceID:              traceID,
		SpanID:               spanID,
		StartTimeUnixNano:    1000,
		EndTimeUnixNano:      2000,
		SchemaVersion:        "2",
		Source:               "processor",
		CreatedAt:            1,
		ExecutionSubjectID:   "main",
		Lifecycle:            "final",
		RecordRevision:       1,
		ObservedTimeUnixNano: 2000,
		UpdateKind:           "completed",
		LogicalSizeBytes:     int64(len(raw)),
	}
}

// TestArchive_RawFirst混批逐字节存活 四种 blob 同批写入→GetRawRecord 原样读回。
func (s *ArchiveRoundTripSuite) TestArchive_RawFirst混批逐字节存活() {
	traceID := "abcd" + replicate("0000", 7) // 32 位小写 hex
	rawBySpanID := map[string][]byte{
		"aaaa000000000001": []byte(`{"resourceSpans":[{"resource":{"attributes":[]},"scopeSpans":[{"spans":[{"traceId":"abcd","spanId":"01"}]}]}]}`),
		"aaaa000000000002": []byte(`{"resourceSpans":` + replicate("[", 2000) + replicate("]", 2000) + `}`), // 超深嵌套
		"aaaa000000000003": []byte(`{"resourceSpans":[],"value":` + replicate("9", 10000) + `}`),            // 超长整数
		"aaaa000000000004": {'{', '"', 'r', '"', ':', '"', 0xff, '"', '}'},                                  // 非法 UTF-8
	}

	dbPath := s.T().TempDir() + "/trajectory.db"
	store := obsstore.NewTrajectoryStore(dbPath, 7, true)
	s.Require().NoError(store.Initialize())
	var records []obsstore.TraceRecordData
	for spanID, raw := range rawBySpanID {
		records = append(records, newRoundTripRecord(traceID, spanID, raw))
	}
	result, err := store.WriteRecords(records, nil)
	s.Require().NoError(err, "WriteRecords 失败")
	s.Require().Equal(len(rawBySpanID), result.Inserted, "四种 blob 应全部落库")
	s.Require().Equal(0, result.Conflicts)
	// 调试：直查两表行数与 span_id
	connection, connErr := store.RequireConnection()
	s.Require().NoError(connErr)
	rows, _ := connection.Query("SELECT span_id, length(raw_json) FROM otlp_span_records")
	for rows.Next() {
		var sid string
		var ln int
		_ = rows.Scan(&sid, &ln)
		s.T().Logf("[dbg] otlp row span=%s len=%d", sid, ln)
	}
	rows.Close()
	rows2, _ := connection.Query("SELECT trace_id, span_id, agent_mode FROM trajectory_current_records")
	for rows2.Next() {
		var tid, sid string
		var mode sql.NullString
		_ = rows2.Scan(&tid, &sid, &mode)
		s.T().Logf("[dbg] current row trace=%s span=%s mode=%v", tid, sid, mode)
	}
	rows2.Close()
	userVersion := 0
	_ = connection.QueryRow("PRAGMA user_version").Scan(&userVersion)
	s.T().Logf("[dbg] user_version=%d", userVersion)
	probe := connection.QueryRow(
		"SELECT length(raw_json) FROM otlp_span_records WHERE session_id=? AND trace_id=? AND span_id=?",
		"session-1", traceID, "aaaa000000000001")
	var probeLen int
	probeErr := probe.Scan(&probeLen)
	s.T().Logf("[dbg] direct probe len=%d err=%v", probeLen, probeErr)

	s.Require().NoError(store.Close())

	// 读回：逐条原样字节（raw-first 保真，不经压缩/投影改写）
	reader := obsstore.NewAsyncTrajectoryReader(dbPath, false)
	// reader 无 Close 面（连接按 session 惰性打开，进程内复用）
	for spanID, raw := range rawBySpanID {
		got, err := reader.GetRawRecord("session-1", traceID, spanID)
		s.Require().NoError(err, "GetRawRecord %s 失败", spanID)
		s.Require().NotNil(got, "span %s 必须可读回", spanID)
		s.Require().Equal(raw, got, "span %s 读回字节必须与写入逐字节一致", spanID)
	}
}

// replicate 重复字符串 n 次。
func replicate(text string, n int) string {
	out := make([]byte, 0, len(text)*n)
	for i := 0; i < n; i++ {
		out = append(out, text...)
	}
	return string(out)
}
