//go:build integration

package web_test

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	gatewayweb "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/web"
)

// TrajectorySubjectsURL/TrajectoryArchiveURL 引 gatewayweb 常量。
var (
	_ = gatewayweb.TrajectoryHTTPAPIPrefix
)

func TrajectorySubjectsURL(sessionID string) string { // 前向声明占位，真实实现见文件尾
	return gatewayweb.TrajectoryHTTPAPIPrefix + "/sessions/" + sessionID + "/subjects?after_revision=0"
}

func TrajectoryArchiveURL(sessionID string) string {
	return gatewayweb.TrajectoryHTTPAPIPrefix + "/sessions/" + sessionID + "/archive"
}

// TrajectoryArchiveE2ESuite 22.7 真实服务 e2e：真实网关 + AgentServer + mockllm
// 全链跑会话，轨迹库真实拉起（SyncTrajectoryRuntime），然后经 WS RPC 断言
// subjects.list → subject.get → usage.get → checkpoints.get → archive.open +
// blob.read 分块重组 zip（解包校验 trajectory.jsonl）。禁 mock 被测子系统。
type TrajectoryArchiveE2ESuite struct {
	HTTPDispatchE2ESuite
	tracesDir string
	wsConn    *websocket.Conn
}

// TestTrajectoryArchiveE2ESuite 套件入口。
func TestTrajectoryArchiveE2ESuite(t *testing.T) {
	suite.Run(t, new(TrajectoryArchiveE2ESuite))
}

// SetupSuite 装配后真实拉起轨迹 runtime。
func (s *TrajectoryArchiveE2ESuite) SetupSuite() {
	// 先 acquire 观测 provider（22.2/22.6 e2e 同款）：SpanRecordProcessor 仅在
	// InitObservability 时挂进 SDK provider，不 acquire 则 span 永不进 processor。
	s.tracesDir = s.T().TempDir()
	obsCfg := obs.DefaultObservabilityConfig()
	obsCfg.Exporter = "file"
	obsCfg.TracesDir = s.tracesDir
	existed, acqErr := harnessobs.AcquireObservability(obsCfg)
	s.Require().NoError(acqErr, "AcquireObservability(file) 不应失败")
	s.T().Logf("observability provider existed=%v traces_dir=%s", existed, s.tracesDir)

	s.HTTPDispatchE2ESuite.SetupSuite()

	// 开启 trajectory_ui（根因修复：模板末行无换行符，直接 append 会拼出
	// "is_default: truetrajectory_ui:" 使整个 config.yaml 解析失败——22.7 留观
	// 两挂点（accepted=0 + TRAJECTORY_DISABLED）的真因即此，spec §8.4/8.5 误判
	// 为 Config.Save 覆写竞态）。
	cfgPath := filepath.Join(s.dataDir, "config", "config.yaml")
	raw, err := os.ReadFile(cfgPath)
	s.Require().NoError(err, "读取 config.yaml 不应失败")
	if !strings.Contains(string(raw), "trajectory_ui:") {
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			raw = append(raw, '\n')
		}
		s.Require().NoError(os.WriteFile(cfgPath,
			append(raw, []byte("trajectory_ui:\n  enabled: true\n")...), 0o644))
	}
}

// TearDownSuite 关停轨迹 runtime 并释放装配。
func (s *TrajectoryArchiveE2ESuite) TearDownSuite() {
	// 本套件 chat 链经 SyncAgentObservability（trajectory_ui enabled）置位了
	// syncActive——收口必须走 sync 层关停（Python shutdown_agent_observability）
	// 复位标志，仅 ReleaseObservability 会残留 stale syncActive，误关下一套件
	// 持有的 provider（TrajectoryPipeline e2e 实证）。
	harnessobs.ShutdownAgentObservability()
	harnessobs.ReleaseObservability()
	s.HTTPDispatchE2ESuite.TearDownSuite()
}

// wsRequest 发一元 WS 请求帧并等同 id 响应（media e2e 同款读法）。
func (s *TrajectoryArchiveE2ESuite) wsRequest(conn *websocket.Conn, id, method string, params map[string]any) *wsFrame {
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.FailNow("WS 读连接失败: " + err.Error())
		}
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue
		}
		if envelope["id"] != id {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		return frame
	}
}

// callTrajectory 拨号一次并调用轨迹 RPC。
func (s *TrajectoryArchiveE2ESuite) callTrajectory(method string, params map[string]any) *wsFrame {
	s.T().Helper()
	if s.wsConn == nil {
		conn, _, err := websocket.DefaultDialer.Dial(
			fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
		s.Require().NoError(err, "WS 拨号失败")
		s.wsConn = conn
	}
	return s.wsRequest(s.wsConn, fmt.Sprintf("traj-%d", time.Now().UnixNano()), method, params)
}

// Test真实WS全链查询与zip导出 会话轮 → subjects.list → subject.get →
// usage.get → checkpoints.get → archive.open + blob.read 重组 zip。
func (s *TrajectoryArchiveE2ESuite) TestA真实WS全链查询与zip导出() {
	// 22.7 留观两挂点已闭合：真因是 SetupSuite 追加 trajectory_ui 时未补换行
	// 导致 config.yaml 整体解析失败（见 SetupSuite 注释），非 runtime 重启阻塞
	// 或 processor→sink 断链。runtime 由 chat 轮的 SyncAgentObservability 依
	// 有效配置真实拉起，host 读活配置（Python host.py:114-121 同语义）。
	base := s.baseURL()

	// ① 建会话 + SSE 聊天（真实网关 → AgentServer → mockllm 全链）。
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)

	sseStatus, frames := s.postSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"你好","mode":"agent","enable_streaming":true}`, sid)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)

	// ② subjects.list（轮询收敛：sink 经事件队列落库，批窗口后可见）。
	var subjects []any
	s.Require().Eventually(func() bool {
		// 观测路由器统计（落库经 sink 批窗口，轮询收敛可见）。
		if rs := harnessobs.GetTrajectoryRuntimeSink(); rs != nil {
			st := rs.Stats()
			s.T().Logf("router: accepted=%d committed=%d dropped=%d failed=%d queued=%d",
				st.Accepted, st.Committed, st.Dropped, st.Failed, st.Queued)
		} else {
			s.T().Log("router nil")
		}
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		if !frame.OK {
			s.T().Logf("subjects.list 失败: err=%q code=%q payload=%+v", frame.Error, frame.Code, frame.Payload)
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		if len(items) == 0 {
			return false
		}
		subjects = items
		return true
	}, 40*time.Second, 1*time.Second, "subjects.list 应返回非空主体")

	first, _ := subjects[0].(map[string]any)
	subjectID, _ := first["subject_id"].(string)
	s.Require().NotEmpty(subjectID)
	s.T().Logf("主体: %+v", first)

	// ③ subject.get 详情页。
	frame := s.callTrajectory("trajectory.subject.get", map[string]any{
		"session_id": sid, "subject_id": subjectID,
		"since_revision": 0, "limit": 100,
	})
	s.Require().True(frame.OK, "subject.get 应成功: %+v", frame.Payload)
	result, _ := frame.Payload["result"].(map[string]any)
	s.Require().NotNil(result)
	records, _ := result["records"].([]any)
	s.Require().NotEmpty(records, "详情页应含记录")

	// ④ usage.get（可空 items，但结构必须成立且 epoch 非 absent）。
	frame = s.callTrajectory("trajectory.usage.get", map[string]any{"session_id": sid})
	s.Require().True(frame.OK, "usage.get 应成功")
	usageResult, _ := frame.Payload["result"].(map[string]any)
	s.Require().NotNil(usageResult)
	s.Require().Equal("session", usageResult["scope"])
	s.Require().NotNil(usageResult["store_epoch"])

	// ⑤ checkpoints.get（无退役时为空集形状）。
	frame = s.callTrajectory("trajectory.checkpoints.get", map[string]any{"session_id": sid})
	s.Require().True(frame.OK, "checkpoints.get 应成功")
	ckptResult, _ := frame.Payload["result"].(map[string]any)
	s.Require().NotNil(ckptResult)
	s.Require().NotNil(ckptResult["store_epoch"])

	// ⑥ archive.open + blob.read 分块重组 zip → 解包校验 trajectory.jsonl。
	frame = s.callTrajectory("trajectory.archive.open", map[string]any{"session_id": sid})
	s.Require().True(frame.OK, "archive.open 应成功: %+v", frame.Payload)
	// Python _archive 恒走 _hold 裸信封（host.py:387-398），不经 _json_body 的
	// result 包装；chunked/export_id/size 直在 payload 顶层。
	openResult := frame.Payload
	s.Require().NotNil(openResult)
	chunked, _ := openResult["chunked"].(bool)
	if !chunked {
		s.T().Log("归档小于单块上限，直含 result")
		return
	}
	exportID, _ := openResult["export_id"].(string)
	s.Require().NotEmpty(exportID)
	size, _ := openResult["size"].(float64)
	s.Require().Greater(size, float64(0), "导出应有字节量")

	var assembled []byte
	offset := 0
	for {
		blobFrame := s.callTrajectory("trajectory.blob.read",
			map[string]any{"export_id": exportID, "offset": offset})
		s.Require().True(blobFrame.OK, "blob.read 应成功")
		// Python _read_blob 返回裸 {data,next_offset,done}（host.py:411-424）。
		blobResult := blobFrame.Payload
		s.Require().NotNil(blobResult)
		data, _ := blobResult["data"].(string)
		decoded, decErr := base64.StdEncoding.DecodeString(data)
		s.Require().NoError(decErr)
		assembled = append(assembled, decoded...)
		done, _ := blobResult["done"].(bool)
		offset = int(blobResult["next_offset"].(float64))
		if done {
			break
		}
	}
	closeFrame := s.callTrajectory("trajectory.blob.close", map[string]any{"export_id": exportID})
	s.Require().True(closeFrame.OK, "blob.close 应成功")

	s.Require().Greater(int64(len(assembled)), int64(0), "重组 zip 应非空")
	reader, err := zip.NewReader(bytes.NewReader(assembled), int64(len(assembled)))
	s.Require().NoError(err, "重组字节应为合法 zip")
	s.Require().Len(reader.File, 1, "zip 应恰一个条目")
	s.Require().Equal("trajectory.jsonl", reader.File[0].Name)
	entry, err := reader.File[0].Open()
	s.Require().NoError(err)
	var jsonl nonEmptyBuffer
	count := 0
	buf := make([]byte, 64*1024)
	for {
		n, readErr := entry.Read(buf)
		jsonl.Write(buf[:n])
		count += bytes.Count(buf[:n], []byte("\n"))
		if readErr != nil {
			break
		}
	}
	_ = entry.Close()
	content := jsonl.Bytes()
	s.Require().Contains(string(content), `"type":"header"`, "归档应含 header 行")
	s.Require().Contains(string(content), `"type":"end"`, "归档应含 end 行")
	s.Require().Contains(string(content), `"type":"record"`, "归档应含 record 行")
	s.T().Logf("归档 jsonl 行数≈%d，字节数=%d", count, len(content))
}

// nonEmptyBuffer 极简 bytes 缓冲（避免再引 bytes.Buffer 名冲突）。
type nonEmptyBuffer struct{ data []byte }

// Write 追加。
func (b *nonEmptyBuffer) Write(p []byte) { b.data = append(b.data, p...) }

// Bytes 返回内容。
func (b *nonEmptyBuffer) Bytes() []byte { return b.data }

// TestB轨迹HTTP读面 HTTP 面：/api/trajectory subjects 查询 + archive zip 下载。
// Python trajectory_http.py attach_trajectory_routes 八条 GET 路由的冒烟对齐。
func (s *TrajectoryArchiveE2ESuite) TestB轨迹HTTP读面() {
	base := s.baseURL()

	// 建会话 + SSE 聊天产生轨迹。
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	sseStatus, frames := s.postSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"你好","mode":"agent","enable_streaming":true}`, sid)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)

	// ① HTTP subjects 查询（Python _json_query：剥 result 后 200 JSON）。
	s.Require().Eventually(func() bool {
		resp, err := http.Get(base + TrajectorySubjectsURL(sid))
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			rawBody, _ := io.ReadAll(resp.Body)
			s.T().Logf("HTTP subjects status=%d body=%s", resp.StatusCode, string(rawBody))
			return false
		}
		var payload struct {
			Items []any `json:"items"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			s.T().Logf("HTTP subjects decode err=%v", err)
			return false
		}
		return len(payload.Items) > 0
	}, 40*time.Second, 1*time.Second, "HTTP subjects 应返回非空主体")

	// ② HTTP archive zip 下载（Python export_archive：application/zip + attachment）。
	resp, err := http.Get(base + TrajectoryArchiveURL(sid))
	s.Require().NoError(err, "HTTP archive 下载不应失败")
	defer resp.Body.Close()
	s.Require().Equal(200, resp.StatusCode, "HTTP archive 应 200")
	s.Require().Equal("application/zip", resp.Header.Get("Content-Type"))
	s.Require().Contains(resp.Header.Get("Content-Disposition"),
		fmt.Sprintf("attachment; filename=\"trajectory-%s.trajectory.zip\"", sid))
	zipBytes, readErr := io.ReadAll(resp.Body)
	s.Require().NoError(readErr)
	s.Require().Greater(len(zipBytes), 0, "HTTP zip 应非空")
	zipReader, zipErr := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	s.Require().NoError(zipErr, "HTTP 下载应为合法 zip")
	s.Require().Len(zipReader.File, 1, "zip 应恰一个条目")
	s.Require().Equal("trajectory.jsonl", zipReader.File[0].Name)
}
