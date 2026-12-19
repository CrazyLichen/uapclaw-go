package context

import (
	"testing"

	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// TestSessionModelContext_BuildReport_MeasurementCache 命中缓存不重量测。
// Python: build_context_usage_report 报表缓存命中路径（context.py L962-1027）。
func TestSessionModelContext_BuildReport_MeasurementCache(t *testing.T) {
	mc := newTestSessionModelContext()
	window := &iface.ContextWindow{
		ContextMessages: []llm_schema.BaseMessage{llm_schema.NewUserMessage("a")},
	}
	params := BuildReportParams{}
	r1, err := mc.BuildContextUsageReport(window, params)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := mc.BuildContextUsageReport(window, params)
	if err != nil {
		t.Fatal(err)
	}
	// 第二次命中报表缓存：计量结果全量复用，hit=full
	if r2.MeasurementCache["hit"] != "full" {
		t.Fatalf("cache info = %v", r2.MeasurementCache)
	}
	if len(r2.Parts) != len(r1.Parts) {
		t.Fatalf("parts 不一致")
	}
	// snapshot_id 每次请求独立
	if r1.ContextSnapshotID == r2.ContextSnapshotID {
		t.Fatalf("snapshot_id 应随请求重生成")
	}
	// lastUsageReport 更新
	if mc.lastUsageReport != r2 {
		t.Fatalf("lastUsageReport 未更新")
	}
}

// TestSessionModelContext_BuildReport_ContextChanges 消息变更产生 diff。
// Python: _usage_context_changes（context.py L1165-1188）。
func TestSessionModelContext_BuildReport_ContextChanges(t *testing.T) {
	mc := newTestSessionModelContext()
	// 经 SetMessages 走真实变更路径（markMessageChanged("replace")）
	mc.SetMessages([]llm_schema.BaseMessage{llm_schema.NewUserMessage("a")}, false)
	window1 := &iface.ContextWindow{
		ContextMessages: mc.messageBuffer.GetBack(0, true),
	}
	r1, err := mc.BuildContextUsageReport(window1, BuildReportParams{})
	if err != nil {
		t.Fatal(err)
	}
	if r1.ContextChanges["message_event"] != "initial" {
		t.Fatalf("首次应为 initial: %v", r1.ContextChanges)
	}
	revisionAfterFirst := mc.MessageRevision()
	mc.SetMessages([]llm_schema.BaseMessage{
		llm_schema.NewUserMessage("a"), llm_schema.NewUserMessage("b")}, false)
	window2 := &iface.ContextWindow{
		ContextMessages: mc.messageBuffer.GetBack(0, true),
	}
	r2, err := mc.BuildContextUsageReport(window2, BuildReportParams{})
	if err != nil {
		t.Fatal(err)
	}
	if r2.ContextSnapshotID == r1.ContextSnapshotID {
		t.Fatalf("窗口变了 snapshot_id 未变")
	}
	if r2.ContextChanges["message_event"] == "unchanged" {
		t.Fatalf("消息变了 event 不应 unchanged: %v", r2.ContextChanges)
	}
	// 修订号随变更自增（replace 已计入 messageRevision）
	if mc.MessageRevision() <= revisionAfterFirst {
		t.Fatalf("messageRevision 未自增: %d → %d", revisionAfterFirst, mc.MessageRevision())
	}
}

// TestSessionModelContext_ClearUsageCaches 清空/压缩/恢复后缓存失效
func TestSessionModelContext_ClearUsageCaches(t *testing.T) {
	mc := newTestSessionModelContext()
	window := &iface.ContextWindow{
		ContextMessages: []llm_schema.BaseMessage{llm_schema.NewUserMessage("a")},
	}
	if _, err := mc.BuildContextUsageReport(window, BuildReportParams{}); err != nil {
		t.Fatal(err)
	}
	if len(mc.usageReportCache) == 0 || len(mc.usageMeasurementCache) == 0 {
		t.Fatalf("缓存应已写入")
	}
	mc.ClearUsageCaches()
	if len(mc.usageReportCache) != 0 || len(mc.usageMeasurementCache) != 0 || mc.lastUsageReport != nil {
		t.Fatalf("缓存未清空")
	}
}
