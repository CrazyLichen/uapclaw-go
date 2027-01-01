package runtime

import (
	"os"
	"testing"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ──────────────────────────── 枚举 ────────────────────────────

// ──────────────────────────── 常量 ────────────────────────────

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// TestPayloadExtras_ToolCall 防 D5 回归：工具调用记录必须携带 tool_call 嵌套对象。
// 对齐 Python interface.py:1063（extra = payload 去掉 event_type/content）。
func TestPayloadExtras_ToolCall(t *testing.T) {
	payload := map[string]any{
		"event_type": "chat.tool_call",
		"tool_call":  map[string]any{"name": "read_file", "arguments": "{}", "tool_call_id": "call_x"},
	}
	extra := payloadExtras(payload)

	tc, ok := extra["tool_call"].(map[string]any)
	if !ok {
		t.Fatalf("extra 应含 tool_call 嵌套对象，实际: %+v", extra)
	}
	if tc["tool_call_id"] != "call_x" {
		t.Fatalf("tool_call_id 丢失: %+v", tc)
	}
	if _, exists := extra["event_type"]; exists {
		t.Fatal("event_type 不应进入 extra")
	}
}

// TestPayloadExtras_ToolResult 防 D5 回归：工具结果字段平铺到顶层。
func TestPayloadExtras_ToolResult(t *testing.T) {
	payload := map[string]any{
		"event_type":   "chat.tool_result",
		"content":      "",
		"result":       "文件内容",
		"tool_name":    "read_file",
		"tool_call_id": "call_x",
		"success":      true,
	}
	extra := payloadExtras(payload)
	for _, key := range []string{"result", "tool_name", "tool_call_id", "success"} {
		if _, ok := extra[key]; !ok {
			t.Fatalf("extra 缺少 %s: %+v", key, extra)
		}
	}
	if _, exists := extra["content"]; exists {
		t.Fatal("content 不应进入 extra")
	}
}

// TestPayloadExtras_TeamMessageKeepsEvent 防 team 记录形状回归：
// 既保留嵌套 event，又展平其子字段，且不覆盖 type/timestamp/content。
func TestPayloadExtras_TeamMessageKeepsEvent(t *testing.T) {
	payload := map[string]any{
		"event_type": "team.message",
		"event": map[string]any{
			"type":      "member_added",
			"timestamp": 1.5,
			"content":   "hi",
			"member_id": "m1",
		},
	}
	extra := payloadExtras(payload)
	extra = mergeTeamEventExtras(extra, payload)

	ev, ok := extra["event"].(map[string]any)
	if !ok {
		t.Fatalf("extra 应保留嵌套 event，实际: %+v", extra)
	}
	if ev["member_id"] != "m1" {
		t.Fatalf("嵌套 event 内容被破坏: %+v", ev)
	}
	if extra["member_id"] != "m1" {
		t.Fatalf("event 子字段应展平到顶层: %+v", extra)
	}
	for _, key := range []string{"type", "timestamp", "content"} {
		if _, exists := extra[key]; exists {
			t.Fatalf("展平不得写入 %s: %+v", key, extra)
		}
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// TestAppendHistoryRecord_ChannelMetadata 防 D7 回归：user 记录必须把
// channel_metadata 落到会话元数据（Python interface.py:920 传 request.metadata）。
// 说明：本用例锁定 AppendHistoryRecord 的落盘/元数据联动；调用点是否传参见
// ProcessMessageStream 的 user 记录（本次改为 request.Metadata）。
func TestAppendHistoryRecord_ChannelMetadata(t *testing.T) {
	// 用 UAPCLAW_DATA_DIR + ResetCache 隔离数据根（与本包既有测试一致的路径覆盖方式；
	// workspace.SetUserHome 不足以覆盖 AgentSessionsDir 的解析结果）
	origDataDir, hadDataDir := os.LookupEnv(pathutil.EnvDataDir)
	// 先建临时目录：t.Cleanup 是 LIFO，TempDir 的 RemoveAll 要先注册，
	// 后注册的 flush 清理才会在它之前执行（否则异步队列可能在 RemoveAll
	// 之后写文件，报 "directory not empty" 假红）。
	dataDir := t.TempDir()
	t.Cleanup(func() {
		session.FlushMetadataQueue(5.0)
		session.FlushHistoryQueue(5.0)
		if hadDataDir {
			_ = os.Setenv(pathutil.EnvDataDir, origDataDir)
		} else {
			_ = os.Unsetenv(pathutil.EnvDataDir)
		}
		pathutil.ResetCache()
	})
	if err := os.Setenv(pathutil.EnvDataDir, dataDir); err != nil {
		t.Fatalf("设置数据目录失败: %v", err)
	}
	pathutil.ResetCache()

	sid := "sess-meta-test"
	session.AppendHistoryRecord(sid, "req-1", "web", "user", "你好", 1.0,
		"", nil, map[string]any{"chat_id": "c1"}, "agent")
	session.FlushHistoryQueue(5.0)

	records, err := session.ReadHistoryRecords(sid)
	if err != nil {
		t.Fatalf("读取历史失败: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("应写入 1 条记录，实际 %d: %+v", len(records), records)
	}
	if records[0]["content"] != "你好" {
		t.Fatalf("content 不符: %+v", records[0])
	}

	meta := session.ReadSessionMetadataWithCache(sid)
	if meta == nil {
		t.Fatal("会话元数据应已创建")
	}
	cm, ok := meta["channel_metadata"].(map[string]any)
	if !ok {
		t.Fatalf("元数据应含 channel_metadata，实际: %+v", meta)
	}
	if cm["chat_id"] != "c1" {
		t.Fatalf("channel_metadata 内容不符: %+v", cm)
	}
}

// withHistoryTestDir 把数据目录隔离到临时目录并返回清理后的历史读取入口。
func withHistoryTestDir(t *testing.T, sid string) func() []map[string]any {
	t.Helper()
	origDataDir, hadDataDir := os.LookupEnv(pathutil.EnvDataDir)
	dataDir := t.TempDir()
	t.Cleanup(func() {
		session.FlushMetadataQueue(5.0)
		session.FlushHistoryQueue(5.0)
		if hadDataDir {
			_ = os.Setenv(pathutil.EnvDataDir, origDataDir)
		} else {
			_ = os.Unsetenv(pathutil.EnvDataDir)
		}
		pathutil.ResetCache()
	})
	if err := os.Setenv(pathutil.EnvDataDir, dataDir); err != nil {
		t.Fatalf("设置数据目录失败: %v", err)
	}
	pathutil.ResetCache()
	_ = sid
	return func() []map[string]any {
		session.FlushHistoryQueue(5.0)
		records, err := session.ReadHistoryRecords(sid)
		if err != nil {
			t.Fatalf("读取历史失败: %v", err)
		}
		return records
	}
}

// newRecorderTestRequest 构造默认 stream 请求（mode=agent.work.normal）。
func newRecorderTestRequest(params string) *schema.AgentRequest {
	return &schema.AgentRequest{
		RequestID: "req-origin",
		ChannelID: "web",
		Params:    []byte(params),
	}
}

// phaseMarker 构造流内相位标记 payload（模拟 gate 盖章后字段）。
func phaseMarker(phaseID string, applied []any) map[string]any {
	return map[string]any{
		"event_type":        "chat.output_phase",
		"output_phase_id":   phaseID,
		"applied_input_ids": applied,
		"output_order":      map[string]any{"request_id": "req-origin", "sequence": 1},
		"timestamp":         float64(1800000000001),
	}
}

// chunkPayload 构造普通 chat.* payload（带相位盖章/可选抑制）。
func chunkPayload(et, content string, phaseID string, seq int, suppressed bool) map[string]any {
	p := map[string]any{
		"event_type":      et,
		"content":         content,
		"output_phase_id": phaseID,
		"output_order":    map[string]any{"request_id": "req-origin", "sequence": seq},
		"timestamp":       float64(1800000000000 + seq),
	}
	if suppressed {
		p["output_suppressed"] = true
	}
	return p
}

// TestStreamHistoryRecorder_补充输入边界与抑制尾 对齐 Python
// test_supplement_boundary_persists_visible_prefix_before_user_and_hides_old_tail。
func TestStreamHistoryRecorder_补充输入边界与抑制尾(t *testing.T) {
	sid := "sess-rec-boundary"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")

	boundaryTS := float64(1800000000004)
	rec.handlePayload(phaseMarker("ph-1", []any{}))
	rec.handlePayload(chunkPayload("chat.reasoning", "first thought", "ph-1", 2, false))
	rec.handlePayload(chunkPayload("chat.delta", "already visible", "ph-1", 3, false))
	inputPayload := chunkPayload("chat.input_received", "new instruction", "ph-1", 4, false)
	inputPayload["input_request_id"] = "input-1"
	inputPayload["timestamp"] = boundaryTS
	rec.handlePayload(inputPayload)
	rec.handlePayload(chunkPayload("chat.delta", "old tail", "ph-1", 5, true))
	rec.handlePayload(chunkPayload("chat.reasoning", "old thought", "ph-1", 6, true))
	rec.handlePayload(phaseMarker("ph-2", []any{"input-1"}))
	rec.handlePayload(chunkPayload("chat.reasoning", "second thought", "ph-2", 8, false))
	rec.handlePayload(chunkPayload("chat.delta", "new answer", "ph-2", 9, false))
	finalPayload := chunkPayload("chat.final", "new answer", "ph-2", 10, false)
	rec.handlePayload(finalPayload)
	rec.finish()

	records := readHistory()
	visible := make([]map[string]any, 0)
	hidden := make([]map[string]any, 0)
	for _, r := range records {
		if suppressed, _ := r["output_suppressed"].(bool); suppressed {
			hidden = append(hidden, r)
			continue
		}
		if c, _ := r["content"].(string); c != "" {
			visible = append(visible, r)
		}
	}
	if len(visible) != 3 {
		t.Fatalf("可见记录应为 3 条（前缀/补充输入/新答），实际 %d: %+v", len(visible), records)
	}
	prefix, user, answer := visible[0], visible[1], visible[2]
	if prefix["role"] != "assistant" || prefix["content"] != "already visible" ||
		prefix["event_type"] != "chat.final" {
		t.Fatalf("前缀记录不符: %+v", prefix)
	}
	if got, _ := prefix["reasoning_content"].(string); got != "first thought" {
		t.Fatalf("前缀应附着 first thought，实际 %q", got)
	}
	if got, _ := prefix["completed_at"].(float64); got != boundaryTS/1000.0 {
		t.Fatalf("前缀 completed_at=%v, want %v", prefix["completed_at"], boundaryTS/1000.0)
	}
	if got, _ := prefix["output_order"].(map[string]any)["sequence"].(float64); got != 3 {
		t.Fatalf("前缀 output_order.sequence=%v, want 3", got)
	}
	if user["role"] != "user" || user["request_id"] != "input-1" ||
		user["content"] != "new instruction" || user["is_supplemental_input"] != true {
		t.Fatalf("补充输入记录不符: %+v", user)
	}
	if got, _ := user["output_order"].(map[string]any)["sequence"].(float64); got != 4 {
		t.Fatalf("补充输入 output_order.sequence=%v, want 4", got)
	}
	if answer["event_type"] != "chat.final" || answer["content"] != "new answer" ||
		answer["output_phase_id"] != "ph-2" {
		t.Fatalf("新答记录不符: %+v", answer)
	}
	if got, _ := answer["reasoning_content"].(string); got != "second thought" {
		t.Fatalf("新答应附着 second thought，实际 %q", got)
	}
	if got, _ := answer["output_order"].(map[string]any)["sequence"].(float64); got != 9 {
		t.Fatalf("新答 output_order.sequence=%v, want 9（取首个 delta 序）", got)
	}
	if got, _ := answer["completed_at"].(float64); got != (1800000000000+10)/1000.0 {
		t.Fatalf("新答 completed_at=%v, want %v", answer["completed_at"], (1800000000000+10)/1000.0)
	}
	if ts, _ := answer["timestamp"].(float64); ts <= 0 || ts >= 1e11 {
		t.Fatalf("历史 timestamp 应为秒级（不能是流内毫秒）: %v", answer["timestamp"])
	}
	if len(hidden) == 0 {
		t.Fatalf("应存在被抑制的旧尾记录，实际 %+v", records)
	}
	foundOldTail := false
	for _, r := range hidden {
		if r["content"] == "old tail" {
			foundOldTail = true
			if r["event_type"] != "chat.final" {
				t.Fatalf("隐藏尾应聚合为 chat.final: %+v", r)
			}
		}
	}
	if !foundOldTail {
		t.Fatalf("隐藏记录缺少 old tail: %+v", hidden)
	}
	if got, _ := user["timestamp"].(float64); got != boundaryTS/1000.0 {
		t.Fatalf("user timestamp 应换算为秒: %v", user["timestamp"])
	}
	if got := user["mode"]; got != "agent.work.normal" {
		t.Fatalf("mode=%v", got)
	}
}

// TestStreamHistoryRecorder_媒体记录归一 media_items 按 Python 形状落
// {items, scope:"current_turn"}，非法项丢弃、字段归一。
func TestStreamHistoryRecorder_媒体记录归一(t *testing.T) {
	sid := "sess-rec-media"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")
	rec.handlePayload(phaseMarker("ph-1", []any{}))
	rec.handlePayload(map[string]any{
		"event_type":       "chat.input_received",
		"input_request_id": "req-img-steer",
		"content":          "看图",
		"timestamp":        float64(1800000000002),
		"output_phase_id":  "ph-1",
		"output_order":     map[string]any{"request_id": "req-origin", "sequence": 2},
		"media_items": []any{
			map[string]any{
				"type":       "image",
				"filename":   "a.png",
				"path":       "/x/a.png",
				"mime_type":  "image/png",
				"size_bytes": float64(123),
				"clientId":   "cid-1",
			},
			map[string]any{"invalid": true},
		},
	})
	rec.finish()
	records := readHistory()
	if len(records) != 1 {
		t.Fatalf("应写入 1 条记录，实际 %d: %+v", len(records), records)
	}
	media, ok := records[0]["media_items"].(map[string]any)
	if !ok {
		t.Fatalf("media_items 应为 scoped 对象，实际 %#v", records[0]["media_items"])
	}
	if media["scope"] != "current_turn" {
		t.Fatalf("scope=%v, want current_turn", media["scope"])
	}
	items, ok := media["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("items 归一数量不符: %#v", media["items"])
	}
	item, _ := items[0].(map[string]any)
	if item["filename"] != "a.png" || item["type"] != "image" ||
		item["mime_type"] != "image/png" || item["client_id"] != "cid-1" ||
		item["path"] != "/x/a.png" {
		t.Fatalf("媒体项字段不符: %+v", item)
	}
}

// TestStreamHistoryRecorder_普通对话聚合 delta 缓冲到 final 聚合为单条记录；
// 非 Goal 流无 final 不落半截正文。
func TestStreamHistoryRecorder_普通对话聚合(t *testing.T) {
	sid := "sess-rec-normal"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")
	rec.handlePayload(phaseMarker("ph-1", []any{}))
	rec.handlePayload(chunkPayload("chat.delta", "你", "ph-1", 2, false))
	rec.handlePayload(chunkPayload("chat.delta", "好", "ph-1", 3, false))
	rec.handlePayload(chunkPayload("chat.final", "你好", "ph-1", 4, false))
	rec.finish()
	records := readHistory()
	if len(records) != 1 {
		t.Fatalf("delta+final 应聚合为 1 条记录，实际 %d: %+v", len(records), records)
	}
	rec0 := records[0]
	if rec0["event_type"] != "chat.final" || rec0["content"] != "你好" {
		t.Fatalf("聚合记录不符: %+v", rec0)
	}
	if _, exists := rec0["output_phase_id"]; !exists {
		t.Fatalf("聚合 final 应保留 output_phase_id: %+v", rec0)
	}

	// 非 Goal 流只有 delta 无 final：finish 只落推理，不落半截正文
	sid2 := "sess-rec-incomplete"
	readHistory2 := withHistoryTestDir(t, sid2)
	rec2 := newStreamHistoryRecorder(sid2, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")
	rec2.handlePayload(phaseMarker("ph-1", []any{}))
	rec2.handlePayload(chunkPayload("chat.delta", "半截", "ph-1", 2, false))
	rec2.finish()
	if recs := readHistory2(); len(recs) != 0 {
		t.Fatalf("非 Goal 流无 final 不应落正文，实际 %+v", recs)
	}

	// Goal 流：finish 补落待落盘正文为 chat.final
	sid3 := "sess-rec-goal"
	readHistory3 := withHistoryTestDir(t, sid3)
	rec3 := newStreamHistoryRecorder(sid3, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")
	rec3.handlePayload(phaseMarker("ph-1", []any{}))
	rec3.handlePayload(map[string]any{
		"event_type":      "goal.updated",
		"goal":            map[string]any{"status": "active"},
		"output_phase_id": "ph-1",
		"timestamp":       float64(1800000000003),
	})
	rec3.handlePayload(chunkPayload("chat.delta", "Goal 正文", "ph-1", 3, false))
	rec3.finish()
	recs3 := readHistory3()
	if len(recs3) != 1 || recs3[0]["event_type"] != "chat.final" || recs3[0]["content"] != "Goal 正文" {
		t.Fatalf("Goal 流结束应补落 chat.final，实际 %+v", recs3)
	}
}

// TestStreamHistoryRecorder_空final与交互边界 空 final 冲刷待落盘正文；
// 工具/交互边界冲刷正文；交互边界额外把残留推理单独落盘。
func TestStreamHistoryRecorder_空final与交互边界(t *testing.T) {
	sid := "sess-rec-boundary-events"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")
	rec.handlePayload(phaseMarker("ph-1", []any{}))
	rec.handlePayload(chunkPayload("chat.delta", "前段", "ph-1", 2, false))
	rec.handlePayload(chunkPayload("chat.final", "", "ph-1", 3, false))
	rec.handlePayload(chunkPayload("chat.delta", "工具前正文", "ph-1", 4, false))
	rec.handlePayload(chunkPayload("chat.reasoning", "思考中", "ph-1", 5, false))
	toolCall := chunkPayload("chat.tool_call", "", "ph-1", 6, false)
	toolCall["tool_call"] = map[string]any{"tool_call_id": "c1", "name": "read"}
	rec.handlePayload(toolCall)
	ask := chunkPayload("chat.ask_user_question", "", "ph-1", 7, false)
	ask["questions"] = []any{map[string]any{"question": "继续吗"}}
	rec.handlePayload(ask)
	rec.handlePayload(chunkPayload("chat.delta", "后段", "ph-1", 8, false))
	rec.handlePayload(chunkPayload("chat.final", "后段", "ph-1", 9, false))
	rec.finish()
	records := readHistory()
	contents := make([]string, 0, len(records))
	for _, r := range records {
		c, _ := r["content"].(string)
		contents = append(contents, c)
	}
	// 期望顺序：前段(空final 冲刷) → 工具前正文(工具边界冲刷) → tool_call(附着推理)
	// → ask_user_question → 后段
	if len(records) != 5 {
		t.Fatalf("记录条数应为 5，实际 %d: %v", len(records), contents)
	}
	if records[0]["content"] != "前段" || records[0]["event_type"] != "chat.final" {
		t.Fatalf("空 final 应冲刷前段: %+v", records[0])
	}
	if records[1]["content"] != "工具前正文" || records[1]["event_type"] != "chat.final" {
		t.Fatalf("工具边界应冲刷正文: %+v", records[1])
	}
	if records[2]["event_type"] != "chat.tool_call" || records[3]["event_type"] != "chat.ask_user_question" {
		t.Fatalf("中间记录类型不符: %+v", records)
	}
	if got, _ := records[1]["reasoning_content"].(string); got != "思考中" {
		t.Fatalf("工具边界冲刷的 final 应附着缓冲推理，实际 %+v", records[1])
	}
	if _, exists := records[2]["reasoning_content"]; exists {
		t.Fatalf("推理已被冲刷 final 消费，tool_call 不应再带: %+v", records[2])
	}
	if records[4]["content"] != "后段" || records[4]["event_type"] != "chat.final" {
		t.Fatalf("后段 final 不符: %+v", records[4])
	}
}

// TestStreamHistoryRecorder_团队分桶 teammate 与 leader 交错到达时按成员分桶，
// 互不污染；成员空 final 冲刷成员正文并带身份。
func TestStreamHistoryRecorder_团队分桶(t *testing.T) {
	sid := "sess-rec-team"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"team.normal"}`), "team.normal")
	rec.handlePayload(phaseMarker("ph-1", []any{}))
	rec.handlePayload(chunkPayload("chat.delta", "leader ", "ph-1", 2, false))
	memberDelta := chunkPayload("chat.delta", "member ", "ph-1", 3, false)
	memberDelta["role"] = "teammate"
	memberDelta["member_name"] = "m1"
	rec.handlePayload(memberDelta)
	rec.handlePayload(chunkPayload("chat.delta", "answer", "ph-1", 4, false))
	memberFinal := chunkPayload("chat.final", "member answer", "ph-1", 5, false)
	memberFinal["role"] = "teammate"
	memberFinal["member_name"] = "m1"
	rec.handlePayload(memberFinal)
	rec.handlePayload(chunkPayload("chat.final", "leader answer", "ph-1", 6, false))
	rec.finish()
	records := readHistory()
	if len(records) != 2 {
		t.Fatalf("团队应落 2 条（成员 final + leader final），实际 %d: %+v", len(records), records)
	}
	if records[0]["content"] != "member answer" || records[0]["role"] != "teammate" ||
		records[0]["member_name"] != "m1" {
		t.Fatalf("成员 final 身份/内容不符: %+v", records[0])
	}
	if records[1]["content"] != "leader answer" {
		t.Fatalf("leader final 内容不符: %+v", records[1])
	}

	// 成员空 final：冲刷成员缓冲正文并带身份
	sid2 := "sess-rec-team-empty-final"
	readHistory2 := withHistoryTestDir(t, sid2)
	rec2 := newStreamHistoryRecorder(sid2, newRecorderTestRequest(`{"mode":"team.normal"}`), "team.normal")
	rec2.handlePayload(phaseMarker("ph-1", []any{}))
	md := chunkPayload("chat.delta", "member text", "ph-1", 2, false)
	md["role"] = "teammate"
	md["member_name"] = "m2"
	rec2.handlePayload(md)
	mf := chunkPayload("chat.final", "", "ph-1", 3, false)
	mf["role"] = "teammate"
	mf["member_name"] = "m2"
	rec2.handlePayload(mf)
	rec2.finish()
	records2 := readHistory2()
	if len(records2) != 1 || records2[0]["content"] != "member text" ||
		records2[0]["role"] != "teammate" || records2[0]["member_name"] != "m2" {
		t.Fatalf("成员空 final 冲刷记录不符: %+v", records2)
	}
}

// TestStreamHistoryRecorder_可见收尾final先冲刷隐藏尾 对齐 Python
// test_goal_stream_end_does_not_reveal_unconsumed_steering_tail 的可见切换。
func TestStreamHistoryRecorder_可见收尾final先冲刷隐藏尾(t *testing.T) {
	sid := "sess-rec-visible-final"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")
	rec.handlePayload(phaseMarker("ph-1", []any{}))
	rec.handlePayload(chunkPayload("chat.delta", "visible prefix", "ph-1", 2, false))
	in := chunkPayload("chat.input_received", "new instruction", "ph-1", 3, false)
	in["input_request_id"] = "input-1"
	rec.handlePayload(in)
	rec.handlePayload(chunkPayload("chat.delta", "hidden tail", "ph-1", 4, true))
	rec.handlePayload(chunkPayload("chat.reasoning", "hidden thought", "ph-1", 5, true))
	// 流末可见 final（无 output_suppressed）应先冲刷隐藏尾，再落可见 final
	rec.handlePayload(chunkPayload("chat.final", "", "ph-1", 6, false))
	rec.finish()
	records := readHistory()
	hidden, visibleFinal := false, false
	for _, r := range records {
		if r["content"] == "hidden tail" {
			if suppressed, _ := r["output_suppressed"].(bool); !suppressed {
				t.Fatalf("hidden tail 应标记 output_suppressed: %+v", r)
			}
			hidden = true
		}
		if r["event_type"] == "chat.final" && r["content"] == "" {
			if suppressed, _ := r["output_suppressed"].(bool); suppressed {
				t.Fatalf("可见收尾 final 不应被抑制: %+v", r)
			}
			visibleFinal = true
		}
	}
	if !hidden {
		t.Fatalf("应保留隐藏尾记录: %+v", records)
	}
	// 空可见 final 本体可能被空壳过滤，但隐藏尾必须已落盘且不可见正文不含 hidden thought
	for _, r := range records {
		if c, _ := r["content"].(string); c == "visible prefix" {
			continue
		}
		if c, _ := r["content"].(string); c == "new instruction" {
			continue
		}
		if reasoning, _ := r["reasoning_content"].(string); reasoning == "hidden thought" {
			if suppressed, _ := r["output_suppressed"].(bool); !suppressed {
				t.Fatalf("hidden thought 不得进入可见记录: %+v", r)
			}
		}
	}
	_ = visibleFinal
}

// TestStreamHistoryRecorder_成员推理分桶与独立落盘 teammate 推理按成员桶缓冲，
// 工具边界冲刷时附着到成员 final；交互边界独立落成带成员身份的 chat.reasoning。
func TestStreamHistoryRecorder_成员推理分桶与独立落盘(t *testing.T) {
	sid := "sess-rec-team-reasoning"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"team.normal"}`), "team.normal")
	rec.handlePayload(phaseMarker("ph-1", []any{}))

	// 成员推理 + 成员正文 + 成员工具边界 → 成员 final 带推理
	mr := chunkPayload("chat.reasoning", "成员思考", "ph-1", 2, false)
	mr["role"] = "teammate"
	mr["member_name"] = "m1"
	mr["output_order"] = map[string]any{"request_id": "req-origin", "sequence": 2}
	rec.handlePayload(mr)
	md := chunkPayload("chat.delta", "成员正文", "ph-1", 3, false)
	md["role"] = "teammate"
	md["member_name"] = "m1"
	rec.handlePayload(md)
	tc := chunkPayload("chat.tool_call", "", "ph-1", 4, false)
	tc["role"] = "teammate"
	tc["member_name"] = "m1"
	tc["tool_call"] = map[string]any{"tool_call_id": "c1", "name": "read"}
	rec.handlePayload(tc)
	// 成员交互事件：残留推理应独立落盘
	mr2 := chunkPayload("chat.reasoning", "成员二次思考", "ph-1", 5, false)
	mr2["role"] = "teammate"
	mr2["member_name"] = "m2"
	rec.handlePayload(mr2)
	ask := chunkPayload("chat.ask_user_question", "", "ph-1", 6, false)
	ask["role"] = "teammate"
	ask["member_name"] = "m2"
	ask["questions"] = []any{map[string]any{"question": "?"}}
	rec.handlePayload(ask)
	rec.finish()

	records := readHistory()
	var memberFinal, standaloneReasoning, memberToolCall bool
	for _, r := range records {
		if r["event_type"] == "chat.final" && r["content"] == "成员正文" &&
			r["member_name"] == "m1" && r["reasoning_content"] == "成员思考" {
			memberFinal = true
		}
		if r["event_type"] == "chat.reasoning" && r["content"] == "" &&
			r["member_name"] == "m2" && r["reasoning_content"] == "成员二次思考" {
			standaloneReasoning = true
		}
		if r["event_type"] == "chat.tool_call" && r["member_name"] == "m1" {
			memberToolCall = true
		}
	}
	if !memberFinal || !standaloneReasoning || !memberToolCall {
		t.Fatalf("成员推理/正文记录不符 final=%v reasoning=%v tool=%v: %+v",
			memberFinal, standaloneReasoning, memberToolCall, records)
	}
}

// TestStreamHistoryRecorder_工具结果与空壳过滤 覆盖 persistable 过滤分支：
// 合法 tool_result 落盘、非法 tool_result / 空 final 被过滤；结构化事件放行。
func TestStreamHistoryRecorder_工具结果与空壳过滤(t *testing.T) {
	sid := "sess-rec-filter"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")
	rec.handlePayload(phaseMarker("ph-1", []any{}))

	valid := chunkPayload("chat.tool_result", "", "ph-1", 2, false)
	valid["tool_call_id"] = "c1"
	valid["result"] = "ok"
	rec.handlePayload(valid)
	invalid := chunkPayload("chat.tool_result", "", "ph-1", 3, false)
	invalid["tool_call_id"] = "c1"
	rec.handlePayload(invalid)                                          // 缺终态字段 → 过滤
	rec.handlePayload(chunkPayload("chat.final", "", "ph-1", 4, false)) // 空 final 壳 → 过滤

	usage := chunkPayload("chat.usage_summary", "", "ph-1", 5, false)
	usage["usage"] = map[string]any{"total_tokens": float64(10)}
	rec.handlePayload(usage)
	fileEv := chunkPayload("chat.file", "", "ph-1", 6, false)
	fileEv["files"] = []any{map[string]any{"path": "/a"}}
	rec.handlePayload(fileEv)
	subtask := chunkPayload("chat.subtask_update", "", "ph-1", 7, false)
	subtask["subagent_id"] = "s1"
	rec.handlePayload(subtask)
	ask := chunkPayload("chat.ask_user_question", "", "ph-1", 8, false)
	ask["questions"] = []any{map[string]any{"question": "q"}}
	rec.handlePayload(ask)
	answer := chunkPayload("chat.ask_user_answer", "", "ph-1", 9, false)
	answer["answers"] = []any{"a"}
	rec.handlePayload(answer)
	llmStart := chunkPayload("chat.llm_call_start", "", "ph-1", 10, false)
	llmStart["prompt"] = "p"
	llmStart["llm_start_ts"] = float64(1800000000)
	rec.handlePayload(llmStart)
	llmEnd := chunkPayload("chat.llm_call_end", "", "ph-1", 11, false)
	rec.handlePayload(llmEnd)
	ctxUsage := chunkPayload("context.usage", "", "ph-1", 12, false)
	ctxUsage["context_window"] = map[string]any{"total": 100}
	ctxUsage["parts"] = map[string]any{"used": 10}
	rec.handlePayload(ctxUsage)
	rec.finish()

	records := readHistory()
	byType := map[string]int{}
	for _, r := range records {
		et, _ := r["event_type"].(string)
		byType[et]++
	}
	if byType["chat.tool_result"] != 1 {
		t.Fatalf("仅合法 tool_result 应落盘，实际 %d: %+v", byType["chat.tool_result"], records)
	}
	if byType["chat.usage_summary"] != 1 || byType["chat.file"] != 1 ||
		byType["chat.subtask_update"] != 1 || byType["chat.ask_user_question"] != 1 ||
		byType["chat.ask_user_answer"] != 1 || byType["chat.llm_call_start"] != 1 ||
		byType["chat.llm_call_end"] != 1 || byType["context.usage"] != 1 {
		t.Fatalf("结构化事件记录缺失: %v", byType)
	}
	if byType["chat.final"] != 0 {
		t.Fatalf("空 final 壳不应落盘: %+v", records)
	}
}

// TestIsStructurallyValidToolResult 表驱动覆盖结构性校验与候选 id 判定。
func TestIsStructurallyValidToolResult(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]any
		want bool
	}{
		{"flat_ok", map[string]any{"tool_call_id": "c1", "result": "ok"}, true},
		{"flat_missing_id", map[string]any{"result": "ok"}, false},
		{"flat_blank_id", map[string]any{"tool_call_id": " ", "result": "ok"}, false},
		{"flat_no_terminal", map[string]any{"tool_call_id": "c1"}, false},
		{"nested_ok", map[string]any{
			"tool_call_id": "c1",
			"tool_result":  map[string]any{"tool_call_id": "c1", "status": "done"},
		}, true},
		{"nested_id_mismatch", map[string]any{
			"tool_call_id": "c1",
			"tool_result":  map[string]any{"tool_call_id": "c2", "result": "ok"},
		}, false},
		{"nested_wrong_type", map[string]any{
			"tool_call_id": "c1",
			"tool_result":  "oops",
		}, false},
		{"nested_incomplete", map[string]any{
			"tool_call_id": "c1",
			"tool_result":  map[string]any{"tool_call_id": "c1"},
		}, false},
	}
	for _, tc := range cases {
		if got := isStructurallyValidToolResult(tc.in); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// TestStreamHistoryMetadataHelpers 覆盖心跳/Web agent_template/跨会话元数据与
// 最终记录时间解析。
func TestStreamHistoryMetadataHelpers(t *testing.T) {
	// heartbeat 元数据
	params := map[string]any{"automation": map[string]any{"kind": "heartbeat"}}
	extra := withHeartbeatHistoryMetadata(map[string]any{}, params)
	meta, _ := extra["metadata"].(map[string]any)
	if meta == nil || meta["automation"] == nil {
		t.Fatalf("heartbeat metadata 缺失: %+v", extra)
	}
	if got := withHeartbeatHistoryMetadata(map[string]any{"k": 1}, map[string]any{"automation": "x"}); got["k"] != 1 {
		t.Fatalf("非 heartbeat automation 应原样返回: %+v", got)
	}

	// Web agent_template
	webParams := map[string]any{"mode": "agent.work.normal", "agent_template_name": "tpl-1"}
	extra = withWebAgentTemplateMetadata(map[string]any{}, webParams, "web", "chat.final", nil, false)
	if extra["agent_template_name"] != "tpl-1" {
		t.Fatalf("web agent_template 未写入: %+v", extra)
	}
	if got := withWebAgentTemplateMetadata(map[string]any{}, webParams, "tui", "chat.final", nil, false); got["agent_template_name"] != nil {
		t.Fatalf("非 web 不应写入: %+v", got)
	}
	if got := withWebAgentTemplateMetadata(map[string]any{}, map[string]any{"mode": "agent.work.normal", "agent_template_name": "t", "source": "proactive_recommendation"}, "web", "chat.final", nil, false); got["agent_template_name"] != nil {
		t.Fatalf("proactive source 不应写入: %+v", got)
	}
	if got := withWebAgentTemplateMetadata(map[string]any{}, map[string]any{"mode": "agent.work.normal", "agent_template_name": "t", "automation": map[string]any{"kind": "heartbeat"}}, "web", "chat.final", nil, false); got["agent_template_name"] != nil {
		t.Fatalf("heartbeat 不应写入: %+v", got)
	}
	if got := webAgentTemplateName(map[string]any{"mode": "auto_harness", "agent_template_name": "t"}, "web", false); got != "" {
		t.Fatalf("auto_harness 不应出现 agent_template_name: %q", got)
	}
	if got := webAgentTemplateName(map[string]any{"mode": "team", "agent_template_name": "t"}, "web", true); got != "" {
		t.Fatalf("team 不应出现 agent_template_name: %q", got)
	}

	// 跨会话元数据
	crossParams := map[string]any{
		schema.CrossSessionInternalKey: map[string]any{
			"message_id": "sm-1", "source_session_id": "src", "language": "zh", "ignored": "x",
		},
	}
	extra = withCrossSessionHistoryMetadata(map[string]any{}, crossParams)
	if extra["message_origin"] != "cross_session_agent" || extra["session_message_id"] != "sm-1" {
		t.Fatalf("跨会话元数据不符: %+v", extra)
	}
	cs, _ := extra["cross_session"].(map[string]any)
	if cs["source_session_id"] != "src" || cs["ignored"] != nil {
		t.Fatalf("跨会话字段过滤不符: %+v", cs)
	}

	// 最终记录时间解析
	extra = map[string]any{}
	ts := resolveFinalRecordTimestamp("chat.final", 100, extra)
	if ts != 100 {
		t.Fatalf("chat.final 应取段起始时刻: %v", ts)
	}
	if _, ok := extra["completed_at"]; !ok {
		t.Fatalf("应写 completed_at: %+v", extra)
	}
	if ts := resolveFinalRecordTimestamp("chat.llm_call_start", 0, map[string]any{"llm_start_ts": float64(50)}); ts != 50 {
		t.Fatalf("llm_call_start 应取 llm_start_ts: %v", ts)
	}
	if ts := resolveFinalRecordTimestamp("chat.final", 0, nil); ts <= 0 {
		t.Fatalf("无段起始应返回当前时间: %v", ts)
	}
}

// TestStreamHistoryValueHelpers 表驱动覆盖动态值辅助函数分支。
func TestStreamHistoryValueHelpers(t *testing.T) {
	if !truthyAny(true) || !truthyAny("x") || !truthyAny(1) || !truthyAny(float64(1)) {
		t.Fatal("truthyAny 真值分支不符")
	}
	if truthyAny(nil) || truthyAny(false) || truthyAny("") || truthyAny(0) || truthyAny(int64(0)) {
		t.Fatal("truthyAny 假值分支不符")
	}
	if f, ok := floatValue(int(2)); !ok || f != 2 {
		t.Fatal("floatValue int")
	}
	if f, ok := floatValue(int32(3)); !ok || f != 3 {
		t.Fatal("floatValue int32")
	}
	if _, ok := floatValue("1"); ok {
		t.Fatal("floatValue 字符串应失败")
	}
	if !nonEmptyValue([]any{1}) || !nonEmptyValue([]string{"a"}) || !nonEmptyValue([]map[string]any{{}}) || !nonEmptyValue(map[string]any{"a": 1}) {
		t.Fatal("nonEmptyValue 非空分支")
	}
	if nonEmptyValue(" ") || nonEmptyValue(nil) || nonEmptyValue([]any{}) {
		t.Fatal("nonEmptyValue 空分支")
	}
	if !nonEmptyList([]any{1}) || !nonEmptyList([]string{"a"}) || !nonEmptyList([]map[string]any{{}}) {
		t.Fatal("nonEmptyList 非空分支")
	}
	if nonEmptyList("x") || nonEmptyList([]any{}) {
		t.Fatal("nonEmptyList 空分支")
	}
	if applied := appliedInputIDsOf([]any{"a", 1, "b"}); len(applied) != 2 || applied[0] != "a" || applied[1] != "b" {
		t.Fatalf("appliedInputIDsOf []any: %v", applied)
	}
	if applied := appliedInputIDsOf("x"); len(applied) != 1 || applied[0] != "x" {
		t.Fatalf("appliedInputIDsOf string: %v", applied)
	}
	if applied := appliedInputIDsOf(12); applied != nil {
		t.Fatalf("appliedInputIDsOf 非法应 nil: %v", applied)
	}
	if s := asAnySlice([]map[string]any{{"a": 1}}); len(s) != 1 {
		t.Fatalf("asAnySlice []map: %v", s)
	}
	if asAnySlice("x") != nil {
		t.Fatal("asAnySlice 非切片应 nil")
	}
	if got := firstPositiveFloat(0, 0, 5); got != 5 {
		t.Fatalf("firstPositiveFloat=%v", got)
	}
}

func TestStreamHistoryRecorder_补充输入缺request_id不落盘(t *testing.T) {
	sid := "sess-rec-boundary-missing-id"
	readHistory := withHistoryTestDir(t, sid)
	rec := newStreamHistoryRecorder(sid, newRecorderTestRequest(`{"mode":"agent.work.normal"}`), "agent.work.normal")
	rec.handlePayload(phaseMarker("ph-1", []any{}))
	rec.handlePayload(chunkPayload("chat.delta", "visible prefix", "ph-1", 2, false))
	in := chunkPayload("chat.input_received", "missing id input", "ph-1", 3, false)
	rec.handlePayload(in)
	rec.handlePayload(chunkPayload("chat.final", "final answer", "ph-1", 4, false))
	rec.finish()
	records := readHistory()
	for _, r := range records {
		if r["role"] == "user" {
			t.Fatalf("缺 input_request_id 的 chat.input_received 不应落 user 记录: %+v", r)
		}
		if v, _ := r["is_supplemental_input"].(bool); v {
			t.Fatalf("缺 input_request_id 不应写补充输入标记: %+v", r)
		}
	}
}

func TestTeamMemberStreamHistory_output_order空map不写入(t *testing.T) {
	h := newTeamMemberStreamHistory()
	payload := map[string]any{
		"role": "teammate", "member_name": "m1",
		"output_order": map[string]any{},
	}
	key := teamMemberStreamKey(payload)
	h.noteDelta(key, "member text", payload)
	item := h.takePendingFinal(key, nil)
	if item == nil {
		t.Fatal("应取出待落盘成员 final")
	}
	if _, exists := item.extra["output_order"]; exists {
		t.Fatalf("空 output_order 不应写入 extra: %+v", item.extra)
	}

	h2 := newTeamMemberStreamHistory()
	payload2 := map[string]any{
		"role": "teammate", "member_name": "m2",
		"output_order": map[string]any{"request_id": "r", "sequence": 2},
	}
	key2 := teamMemberStreamKey(payload2)
	h2.noteDelta(key2, "member text 2", payload2)
	item2 := h2.takePendingFinal(key2, nil)
	if item2 == nil {
		t.Fatal("应取出待落盘成员 final 2")
	}
	if _, exists := item2.extra["output_order"]; !exists {
		t.Fatalf("非空 output_order 应保留: %+v", item2.extra)
	}
}
