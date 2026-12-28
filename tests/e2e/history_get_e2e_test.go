//go:build e2e

// T-24 真实服务端到端：history.get 全链（拉起真实 uapclaw app 进程 + WS /ws）。
//
// 覆盖：subagent 历史读取、非流式 ok=false 协议、web 通道大记录 _part 切片与
// 前端重组、非 web 通道裁剪、首屏 todo.updated 快照、done 帧。
// 无需 LLM（不发 chat），只校验 history.get 读取/整形链路；缺构建环境时按惯例重试 mupdf ldflags。
//
// 运行：
//
//	CGO_ENABLED=1 go test -tags "sqlite_fts5 test e2e" ./tests/e2e/ -run TestHistoryGetE2E -count=1 -v
package e2e

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// histE2EBuildUapclaw 构建真实二进制（裸构建失败补 mupdf 伴生库重试）。
func histE2EBuildUapclaw(t *testing.T, binPath string) {
	t.Helper()
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/uapclaw/")
		cmd.Dir = repoRoot(t)
		if ldflags != "" {
			cmd.Env = append(os.Environ(),
				"CGO_ENABLED=1",
				"CGO_LDFLAGS_ALLOW=.*",
				"CGO_LDFLAGS="+ldflags,
			)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("go build 失败（ldflags=%q）: %v\n%s", ldflags, err, out)
		}
		return err
	}
	if err := build(""); err != nil {
		require.NoError(t, build("-lfreetype -lz -ljbig2dec -lopenjp2 -lgumbo -ljpeg -lharfbuzz -lmujs -lm"),
			"构建 uapclaw 失败")
	}
}

// histE2EWriteConfig 写隔离 config.yaml（模型占位，本用例不发 chat）。
func histE2EWriteConfig(t *testing.T, dataDir string) string {
	t.Helper()
	configYaml := "workspace:\n" +
		"  path: \"" + dataDir + "\"\n" +
		"preferred_language: zh\n" +
		"models:\n" +
		"  defaults:\n" +
		"    - model_id: \"mdl_e2e_hist\"\n" +
		"      name: \"dummy\"\n" +
		"      model_client_config:\n" +
		"        client_provider: \"OpenAI\"\n" +
		"        api_base: \"http://127.0.0.1:9/v1\"\n" +
		"        api_key: \"sk-e2e-dummy\"\n" +
		"        model_name: \"dummy-model\"\n" +
		"        verify_ssl: false\n" +
		"      model_config_obj:\n" +
		"        model_name: \"dummy-model\"\n" +
		"      is_default: true\n"
	cfgDir := filepath.Join(dataDir, "config")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
	cfgPath := filepath.Join(cfgDir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(configYaml), 0o600))
	return cfgPath
}

// histE2EFreePort 取空闲端口。
func histE2EFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// TestHistoryGetE2E 拉起真实 uapclaw 服务，经 /ws 端到端校验 history.get 全链。
func TestHistoryGetE2E(t *testing.T) {
	dataDir := t.TempDir()
	binPath := filepath.Join(t.TempDir(), "uapclaw")
	if bin := os.Getenv("UAPCLAW_E2E_BIN"); bin != "" {
		binPath = bin
	} else {
		histE2EBuildUapclaw(t, binPath)
	}
	cfgPath := histE2EWriteConfig(t, dataDir)
	port := histE2EFreePort(t)
	logPath := filepath.Join(dataDir, "app_e2e.log")
	logFile, err := os.Create(logPath)
	require.NoError(t, err)

	cmd := exec.Command(binPath, "app",
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(port),
		"--no-browser")
	cmd.Dir = repoRoot(t)
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+dataDir,
		"UAPCLAW_CONFIG_YAML="+cfgPath,
		"UAPCLAW_RESOURCES_DIR="+filepath.Join(repoRoot(t), "resources"),
		"UAPCLAW_NO_BROWSER=1",
	)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	require.NoError(t, cmd.Start(), "拉起 uapclaw app 失败")
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		_ = logFile.Close()
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if dialErr == nil {
			_ = conn.Close()
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	_, statErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	require.NoError(t, statErr, "uapclaw app 未监听端口 %d；日志见 %s", port, logPath)

	const sid = "e2e_hist_sess"
	sessionsDir := filepath.Join(dataDir, "agent", "sessions")
	bigContent := strings.Repeat("端到端回答内容🚀", 12000)
	writeJSONL := func(path string, records []map[string]any) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		var sb strings.Builder
		for _, rec := range records {
			b, mErr := json.Marshal(rec)
			require.NoError(t, mErr)
			sb.Write(b)
			sb.WriteByte('\n')
		}
		require.NoError(t, os.WriteFile(path, []byte(sb.String()), 0o644))
	}
	writeJSONL(filepath.Join(sessionsDir, sid, "history.jsonl"), []map[string]any{
		{"role": "user", "content": "端到端问题"},
		{"id": "e2e-big-final", "role": "assistant", "event_type": "chat.final", "content": bigContent},
		{
			"id": "e2e-big-tool", "role": "assistant", "event_type": "chat.tool_result",
			"content":    strings.Repeat("t", 30000),
			"raw_output": map[string]any{"mcp_app": map[string]any{"structuredContent": map[string]any{"ok": true}}},
		},
	})
	writeJSONL(filepath.Join(sessionsDir, sid, "subagents", "explore_1", "history.jsonl"), []map[string]any{
		{"role": "user", "content": "子代理问题"},
		{"role": "assistant", "event_type": "chat.final", "content": "子代理答复"},
	})
	todoDir := filepath.Join(dataDir, "agent", "workspace", "todo", sid)
	require.NoError(t, os.MkdirAll(todoDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(todoDir, "todo.json"),
		[]byte(`[{"id":"e2e-todo-1","content":"端到端待办","status":"in_progress"}]`), 0o644))

	// 连接 /ws 并等 connection.ack
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", port), nil)
	require.NoError(t, err, "WS 连接失败")
	defer conn.Close()
	waitAckDeadline := time.Now().Add(20 * time.Second)
	sawAck := false
	for time.Now().Before(waitAckDeadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			sawAck = true
			_ = conn.SetReadDeadline(time.Time{})
			break
		}
	}
	require.True(t, sawAck, "未收到 connection.ack")

	sendFrame := func(frame map[string]any) {
		t.Helper()
		raw, mErr := json.Marshal(frame)
		require.NoError(t, mErr)
		require.NoError(t, conn.WriteMessage(websocket.TextMessage, raw))
	}
	readFramesUntil := func(timeout time.Duration, stop func(map[string]any) bool) []map[string]any {
		t.Helper()
		var frames []map[string]any
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				break
			}
			var frame map[string]any
			if json.Unmarshal(data, &frame) != nil {
				continue
			}
			frames = append(frames, frame)
			if stop != nil && stop(frame) {
				break
			}
		}
		return frames
	}
	eventName := func(frame map[string]any) string {
		if evt, _ := frame["event"].(string); evt != "" {
			return evt
		}
		if payload, ok := frame["payload"].(map[string]any); ok {
			et, _ := payload["event_type"].(string)
			return et
		}
		return ""
	}

	// 1. 流式 history.get（web 通道，page_idx=1）：大 final 切片 + 裁剪 + 首屏 todo + done
	sendFrame(map[string]any{
		"type": "req", "id": "e2e-hist-stream", "method": "history.get", "is_stream": true,
		"params": map[string]any{"session_id": sid, "page_idx": 1},
	})
	frames := readFramesUntil(20*time.Second, func(frame map[string]any) bool {
		if eventName(frame) != "history.message" {
			return false
		}
		payload, _ := frame["payload"].(map[string]any)
		return payload != nil && payload["status"] == "done"
	})
	var rebuilt strings.Builder
	bigParts := 0
	sawTodo := false
	sawSanitizedTool := false
	sawDone := false
	for _, frame := range frames {
		if eventName(frame) == "todo.updated" {
			payload, _ := frame["payload"].(map[string]any)
			todos, _ := payload["todos"].([]any)
			if len(todos) == 1 {
				if item, ok := todos[0].(map[string]any); ok && item["id"] == "e2e-todo-1" {
					sawTodo = true
				}
			}
			continue
		}
		if eventName(frame) != "history.message" {
			continue
		}
		payload, _ := frame["payload"].(map[string]any)
		msg, _ := payload["message"].(map[string]any)
		if payload["status"] == "done" {
			sawDone = true
			continue
		}
		if msg == nil {
			continue
		}
		if msg["id"] == "e2e-big-final" {
			part, ok := msg["_part"].(map[string]any)
			require.True(t, ok, "web 大 chat.final 应带 _part: %v", msg)
			require.Equal(t, "e2e-big-final", part["record_id"])
			bigParts++
			content, _ := msg["content"].(string)
			rebuilt.WriteString(content)
		}
		if msg["id"] == "e2e-big-tool" {
			content, _ := msg["content"].(string)
			require.LessOrEqual(t, len(content), 16*1024+len(" [truncated]"), "工具结果应裁剪到 16KB")
			raw, _ := msg["raw_output"].(map[string]any)
			require.NotNil(t, raw)
			require.NotNil(t, raw["mcp_app"], "mcp_app 应原样保留")
			sawSanitizedTool = true
		}
	}
	require.GreaterOrEqual(t, bigParts, 2, "大 chat.final 应切片")
	require.Equal(t, bigContent, rebuilt.String(), "前端按 _part 重组后应与原文一致")
	require.True(t, sawTodo, "首屏应收到 todo.updated 快照")
	require.True(t, sawSanitizedTool, "应收到裁剪后的工具结果帧")
	require.True(t, sawDone, "应收到 history.message done 帧")

	// 2. 子代理 history.get：只读子代理目录并带 subagent_id
	sendFrame(map[string]any{
		"type": "req", "id": "e2e-hist-sub", "method": "history.get", "is_stream": true,
		"params": map[string]any{"session_id": sid, "page_idx": 1, "subagent_id": "explore_1"},
	})
	subFrames := readFramesUntil(20*time.Second, func(frame map[string]any) bool {
		if eventName(frame) != "history.message" {
			return false
		}
		payload, _ := frame["payload"].(map[string]any)
		return payload != nil && payload["status"] == "done"
	})
	sawSubReply := false
	for _, frame := range subFrames {
		if eventName(frame) != "history.message" {
			continue
		}
		payload, _ := frame["payload"].(map[string]any)
		if payload["status"] == "done" {
			require.Equal(t, "explore_1", payload["subagent_id"])
			continue
		}
		msg, _ := payload["message"].(map[string]any)
		if msg != nil && msg["content"] == "子代理答复" {
			sawSubReply = true
			require.Equal(t, "explore_1", payload["subagent_id"])
		}
	}
	require.True(t, sawSubReply, "子代理历史应返回子代理自己的记录")
	require.NotContains(t, fmt.Sprintf("%v", subFrames), bigContent, "子代理历史不应混入主会话记录")

	// 3. 非流式缺失会话：服务返回 ok=false + 协议错误串（经 gateway 归一化为 chat.error 事件）
	sendFrame(map[string]any{
		"type": "req", "id": "e2e-hist-404", "method": "history.get",
		"params": map[string]any{"session_id": "e2e_no_such_session", "page_idx": 1},
	})
	const notFoundMsg = "invalid page_idx or session history not found"
	frames = readFramesUntil(20*time.Second, func(frame map[string]any) bool {
		payload, _ := frame["payload"].(map[string]any)
		if payload == nil {
			return false
		}
		if eventName(frame) == "chat.error" && payload["error"] == notFoundMsg {
			return true
		}
		if frame["type"] == "res" && frame["id"] == "e2e-hist-404" {
			if payload["error"] == notFoundMsg {
				return true
			}
		}
		return false
	})
	sawNotFound := false
	for _, frame := range frames {
		payload, _ := frame["payload"].(map[string]any)
		if payload == nil {
			continue
		}
		if eventName(frame) == "chat.error" && payload["error"] == notFoundMsg {
			sawNotFound = true
			break
		}
		if frame["type"] == "res" && frame["id"] == "e2e-hist-404" && payload["error"] == notFoundMsg {
			sawNotFound = true
			break
		}
	}
	require.True(t, sawNotFound, "缺失会话应返回协议错误串，frames=%v", frames)
}
